import Foundation
import Observation

/// The harness integration switch (`harness.mode`): whether agent sessions
/// get anything back from orch. Disabled, every harness stays wired.
public enum HarnessMode: String, Sendable, CaseIterable, Identifiable {
    case on
    /// Sessions get nothing back, but are still recorded into memory.
    case recordOnly = "record_only"
    /// Sessions get nothing back and nothing is recorded.
    case off

    public var id: String { rawValue }
    public var isDisabled: Bool { self != .on }

    public var title: String {
        switch self {
        case .on: "On"
        case .recordOnly: "Disabled, keep recording"
        case .off: "Fully disabled"
        }
    }

    /// What the mode means for sessions, in one sentence.
    public var summary: String {
        switch self {
        case .on: "Sessions get memory, digests and tasks from orch."
        case .recordOnly: "Sessions get nothing back from orch, but are still recorded into memory."
        case .off: "Sessions get nothing back from orch, nothing is recorded and new tasks are refused."
        }
    }
}

/// What disabled integration does to CLAUDE.md, GEMINI.md and Codex's
/// AGENTS.md (`harness.disabled_instructions`).
public enum HarnessInstructions: String, Sendable, CaseIterable, Identifiable {
    /// Every import stays; orch's instruction files load nothing.
    case ignore
    /// orch's imports are also taken out of its managed block.
    case remove

    public var id: String { rawValue }

    public var title: String {
        switch self {
        case .ignore: "Keep imports, load nothing"
        case .remove: "Remove orch's imports"
        }
    }

    public var summary: String {
        switch self {
        case .ignore: "Imports stay in your instruction files; orch's files they point at load nothing."
        case .remove: "orch's imports are taken out of its block in CLAUDE.md, GEMINI.md and Codex's AGENTS.md."
        }
    }
}

/// The switch as orchd stores it.
public struct HarnessIntegration: Sendable, Equatable {
    public static let modeKey = "harness.mode"
    public static let instructionsKey = "harness.disabled_instructions"

    public var mode: HarnessMode
    public var instructions: HarnessInstructions

    public init(mode: HarnessMode, instructions: HarnessInstructions = .ignore) {
        self.mode = mode
        self.instructions = instructions
    }

    /// The switch in a config read; nil from an orchd that predates it.
    public static func from(_ state: ConfigState) -> HarnessIntegration? {
        guard let field = state.fields.first(where: { $0.key == modeKey }),
              let mode = HarnessMode(rawValue: field.text) else { return nil }
        let how = state.fields.first(where: { $0.key == instructionsKey }).flatMap { HarnessInstructions(rawValue: $0.text) }
        return HarnessIntegration(mode: mode, instructions: how ?? .ignore)
    }
}

/// A disable waiting for the user to confirm: the chosen mode and
/// instructions, and the headless tasks it would interrupt.
public struct HarnessDisableDraft: Sendable, Equatable, Identifiable {
    public var id: String { "harness-disable" }
    public var mode: HarnessMode
    public var instructions: HarnessInstructions
    /// Tasks running or waiting when the draft was made.
    public let tasks: [TaskRecord]
    /// Why the tasks could not be listed; disabling is still allowed.
    public let tasksError: String?

    public init(mode: HarnessMode, instructions: HarnessInstructions, tasks: [TaskRecord] = [], tasksError: String? = nil) {
        self.mode = mode
        self.instructions = instructions
        self.tasks = tasks
        self.tasksError = tasksError
    }

    /// What disabling does to the listed tasks.
    public var taskWarning: String? {
        guard !tasks.isEmpty else { return nil }
        let count = tasks.count == 1 ? "1 headless task is running or waiting" : "\(tasks.count) headless tasks are running or waiting"
        switch mode {
        case .off:
            return "\(count). Disabling now will interrupt their work: they keep running, but orch stops tracking them, "
                + "so their session records and summaries are lost and completion and verification may not land. Waiting tasks still start."
        default:
            return "\(count). Disabling now will interrupt their work: they keep running but stop receiving memory and updates "
                + "from orch. Their sessions are still recorded. Waiting tasks still start."
        }
    }
}

/// What the harness integration UI needs from orchd.
public protocol HarnessIntegrationAPI: Sendable {
    func config() async throws -> ConfigState
    func setConfig(_ values: [String: String], confirmSensitive: Bool) async throws -> ConfigState
    func listTasks(status: TaskStatusFilter, limit: Int) async throws -> [TaskRecord]
}

extension DaemonClient: HarnessIntegrationAPI {}

/// Drives the "harness integration is disabled" banner and the disable
/// sheet: reads the switch, keeps it current, and changes it only after the
/// user confirms a disable with the tasks it would interrupt in front of
/// them. orchd decides; its refusal (for example, fully off while a spaces
/// policy is applied) shows in the sheet.
@MainActor
@Observable
public final class HarnessIntegrationModel {
    public private(set) var current: HarnessIntegration?
    public private(set) var lastError: String?
    public private(set) var isSwitching = false
    /// A disable waiting for confirmation.
    public var draft: HarnessDisableDraft?
    /// orchd's refusal of the last change.
    public private(set) var changeError: String?

    private let api: any HarnessIntegrationAPI
    private let interval: Duration
    private var poll: Task<Void, Never>?
    private var generation = 0

    public init(api: any HarnessIntegrationAPI, interval: Duration = .seconds(10)) {
        self.api = api
        self.interval = interval
    }

    /// Whether sessions get nothing back from orch now.
    public var isDisabled: Bool { current?.mode.isDisabled ?? false }

    public func load() async {
        generation += 1
        let mine = generation
        do {
            let state = try await api.config()
            guard mine == generation else { return }
            current = HarnessIntegration.from(state)
            lastError = nil
        } catch {
            guard mine == generation else { return }
            lastError = displaySafe(DocsModel.refusal(error))
        }
    }

    /// Reads the switch now and then every `interval`, so a change made
    /// with `orch harness` shows without the user opening anything.
    public func start() {
        guard poll == nil else { return }
        poll = Task { [weak self, interval] in
            while !Task.isCancelled {
                await self?.load()
                try? await Task.sleep(for: interval)
            }
        }
    }

    public func stop() {
        poll?.cancel()
        poll = nil
    }

    /// Opens the disable sheet with mode preselected and the headless tasks
    /// it would interrupt.
    public func prepareDisable(mode: HarnessMode = .recordOnly) async {
        changeError = nil
        var tasks: [TaskRecord] = []
        var tasksError: String?
        do {
            for status in [TaskStatusFilter.inProgress, .pending] {
                tasks += try await api.listTasks(status: status, limit: 100)
            }
        } catch {
            tasksError = displaySafe(DocsModel.refusal(error))
        }
        draft = HarnessDisableDraft(mode: mode == .on ? .recordOnly : mode,
                                    instructions: current?.instructions ?? .ignore, tasks: tasks, tasksError: tasksError)
    }

    public func cancelDisable() {
        draft = nil
        changeError = nil
    }

    /// Applies the confirmed draft: the instructions choice first, so the
    /// instruction files go straight to it, then the mode. The sheet stays
    /// open with orchd's reason when it refuses; a refused mode puts the
    /// instructions choice back, since the user confirmed the two together.
    public func confirmDisable() async {
        guard let draft, draft.mode.isDisabled else { return }
        let previous = current?.instructions
        var values: [[String: String]] = []
        if let previous, draft.instructions != previous {
            values.append([HarnessIntegration.instructionsKey: json(draft.instructions.rawValue)])
        }
        values.append([HarnessIntegration.modeKey: json(draft.mode.rawValue)])
        if await write(values) {
            self.draft = nil
        } else if values.count == 2, let previous {
            _ = try? await api.setConfig([HarnessIntegration.instructionsKey: json(previous.rawValue)], confirmSensitive: true)
            await load()
        }
    }

    /// Turns integration back on.
    public func turnOn() async {
        _ = await write([[HarnessIntegration.modeKey: json(HarnessMode.on.rawValue)]])
    }

    private func write(_ changes: [[String: String]]) async -> Bool {
        isSwitching = true
        defer { isSwitching = false }
        changeError = nil
        generation += 1
        do {
            var state: ConfigState?
            for change in changes {
                state = try await api.setConfig(change, confirmSensitive: true)
            }
            if let state { current = HarnessIntegration.from(state) ?? current }
            return true
        } catch {
            changeError = displaySafe(DocsModel.refusal(error))
            await load()
            return false
        }
    }

    private func json(_ s: String) -> String { "\"" + s + "\"" }
}
