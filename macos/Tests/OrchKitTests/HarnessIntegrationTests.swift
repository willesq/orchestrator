import Foundation
import Testing
@testable import OrchKit

private struct Refused: Error, CustomStringConvertible {
    var description: String {
        #"RPCError(code: failedPrecondition, message: "harness integration cannot be fully off while a spaces policy is applied")"#
    }
}

private final class FakeHarness: HarnessIntegrationAPI, @unchecked Sendable {
    private let lock = NSLock()
    var state: ConfigState
    var tasks: [TaskStatusFilter: [TaskRecord]] = [:]
    var failTasks: (any Error)?
    var failSet: (any Error)?
    var failLoad: (any Error)?
    /// Refuses only writes of the mode, as orchd refuses fully off under a policy.
    var refuseMode = false
    var writes: [[String: String]] = []
    var confirmed: [Bool] = []

    init(mode: String = "on", instructions: String? = "ignore") {
        var fields = [ConfigField(key: HarnessIntegration.modeKey, type: .enum, value: "\"\(mode)\"", defaultValue: "\"on\"",
                                  options: ["on", "record_only", "off"], sensitive: true)]
        if let instructions {
            fields.append(ConfigField(key: HarnessIntegration.instructionsKey, type: .enum, value: "\"\(instructions)\"",
                                      defaultValue: "\"ignore\"", options: ["ignore", "remove"], sensitive: true))
        }
        state = ConfigState(fields: fields)
    }

    func config() async throws -> ConfigState {
        try lock.withLock {
            if let failLoad { throw failLoad }
            return state
        }
    }

    func setConfig(_ values: [String: String], confirmSensitive: Bool) async throws -> ConfigState {
        try lock.withLock {
            if let failSet { throw failSet }
            if refuseMode, values[HarnessIntegration.modeKey] != nil { throw Refused() }
            writes.append(values)
            confirmed.append(confirmSensitive)
            for (k, v) in values {
                if let i = state.fields.firstIndex(where: { $0.key == k }) { state.fields[i].value = v }
            }
            return state
        }
    }

    func listTasks(status: TaskStatusFilter, limit: Int) async throws -> [TaskRecord] {
        try lock.withLock {
            if let failTasks { throw failTasks }
            return tasks[status] ?? []
        }
    }
}

@MainActor
@Suite struct HarnessIntegrationTests {
    @Test func readsTheSwitch() async {
        let model = HarnessIntegrationModel(api: FakeHarness(mode: "record_only", instructions: "remove"))
        await model.load()
        #expect(model.current == HarnessIntegration(mode: .recordOnly, instructions: .remove))
        #expect(model.isDisabled)
    }

    @Test func olderOrchdHasNoSwitch() async {
        let model = HarnessIntegrationModel(api: FakeHarness(mode: "sideways"))
        await model.load()
        #expect(model.current == nil)
        #expect(!model.isDisabled)
        // No instructions field reads as ignore.
        let state = FakeHarness(mode: "off", instructions: nil).state
        #expect(HarnessIntegration.from(state) == HarnessIntegration(mode: .off, instructions: .ignore))
    }

    @Test func loadFailureIsShown() async {
        let api = FakeHarness()
        api.failLoad = Refused()
        let model = HarnessIntegrationModel(api: api)
        await model.load()
        #expect(model.current == nil)
        #expect(model.lastError?.contains("spaces policy") == true)
    }

    @Test func disableListsTasksThenWritesInstructionsFirst() async {
        let api = FakeHarness()
        api.tasks = [.inProgress: [TaskRecord(id: "task-a", status: "in_progress")], .pending: [TaskRecord(id: "task-b")]]
        let model = HarnessIntegrationModel(api: api)
        await model.load()
        await model.prepareDisable()
        let draft = try! #require(model.draft)
        #expect(draft.mode == .recordOnly)
        #expect(draft.instructions == .ignore)
        #expect(draft.tasks.map(\.id) == ["task-a", "task-b"])
        #expect(draft.taskWarning?.contains("2 headless tasks") == true)
        #expect(draft.taskWarning?.contains("still recorded") == true)
        model.draft?.mode = .off
        model.draft?.instructions = .remove
        #expect(model.draft?.taskWarning?.contains("stops tracking them") == true)
        await model.confirmDisable()
        #expect(api.writes == [[HarnessIntegration.instructionsKey: "\"remove\""], [HarnessIntegration.modeKey: "\"off\""]])
        #expect(api.confirmed == [true, true])
        #expect(model.draft == nil)
        #expect(model.current == HarnessIntegration(mode: .off, instructions: .remove))
    }

    @Test func unchangedInstructionsAreNotWritten() async {
        let api = FakeHarness()
        let model = HarnessIntegrationModel(api: api)
        await model.load()
        await model.prepareDisable(mode: .on)
        #expect(model.draft?.mode == .recordOnly)
        #expect(model.draft?.taskWarning == nil)
        await model.confirmDisable()
        #expect(api.writes == [[HarnessIntegration.modeKey: "\"record_only\""]])
    }

    @Test func refusalKeepsTheSheetOpen() async {
        let api = FakeHarness()
        let model = HarnessIntegrationModel(api: api)
        await model.load()
        await model.prepareDisable(mode: .off)
        api.failSet = Refused()
        await model.confirmDisable()
        #expect(model.draft != nil)
        #expect(model.changeError?.contains("spaces policy") == true)
        #expect(model.current?.mode == .on)
        model.cancelDisable()
        #expect(model.draft == nil)
        #expect(model.changeError == nil)
    }

    @Test func refusedModePutsTheInstructionsBack() async {
        let api = FakeHarness()
        api.refuseMode = true
        let model = HarnessIntegrationModel(api: api)
        await model.load()
        await model.prepareDisable(mode: .off)
        model.draft?.instructions = .remove
        await model.confirmDisable()
        #expect(api.writes == [[HarnessIntegration.instructionsKey: "\"remove\""],
                               [HarnessIntegration.instructionsKey: "\"ignore\""]])
        #expect(model.current == HarnessIntegration(mode: .on, instructions: .ignore))
        #expect(model.draft != nil)
        #expect(model.changeError?.contains("spaces policy") == true)
    }

    @Test func taskListFailureStillAllowsDisabling() async {
        let api = FakeHarness()
        api.failTasks = Refused()
        let model = HarnessIntegrationModel(api: api)
        await model.load()
        await model.prepareDisable()
        #expect(model.draft?.tasks.isEmpty == true)
        #expect(model.draft?.tasksError != nil)
    }

    @Test func turnOn() async {
        let api = FakeHarness(mode: "off")
        let model = HarnessIntegrationModel(api: api)
        await model.load()
        await model.turnOn()
        #expect(api.writes == [[HarnessIntegration.modeKey: "\"on\""]])
        #expect(!model.isDisabled)
        // Nothing to confirm without a draft.
        await model.confirmDisable()
        #expect(api.writes.count == 1)
    }

    @Test func pollingFollowsChangesMadeElsewhere() async throws {
        let api = FakeHarness()
        let model = HarnessIntegrationModel(api: api, interval: .milliseconds(20))
        model.start()
        model.start()
        defer { model.stop() }
        try await Task.sleep(for: .milliseconds(60))
        #expect(model.current?.mode == .on)
        api.state.fields[0].value = "\"record_only\""
        var seen = false
        for _ in 0..<50 where !seen {
            try await Task.sleep(for: .milliseconds(20))
            seen = model.current?.mode == .recordOnly
        }
        #expect(seen)
    }

    @Test func labels() {
        for mode in HarnessMode.allCases {
            #expect(!mode.title.isEmpty && !mode.summary.isEmpty && mode.id == mode.rawValue)
        }
        for how in HarnessInstructions.allCases {
            #expect(!how.title.isEmpty && !how.summary.isEmpty && how.id == how.rawValue)
        }
        #expect(HarnessDisableDraft(mode: .off, instructions: .ignore, tasks: [TaskRecord(id: "a")]).taskWarning?.hasPrefix("1 headless task is") == true)
    }
}
