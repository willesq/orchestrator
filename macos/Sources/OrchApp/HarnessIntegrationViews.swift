import OrchKit
import SwiftUI

/// Shown across the top of the main window and the menu bar panel while
/// harness integration is disabled: what sessions get, and a way back on.
struct HarnessDisabledBanner: View {
    let model: HarnessIntegrationModel
    /// The menu bar panel's narrower form: no mode menu.
    var compact = false

    var body: some View {
        if let current = model.current, current.mode.isDisabled {
            VStack(alignment: .leading, spacing: 8) {
                HStack(alignment: .top, spacing: 10) {
                    Image(systemName: "powersleep")
                        .font(compact ? .title3 : .title2)
                        .foregroundStyle(.white)
                        .accessibilityHidden(true)
                    VStack(alignment: .leading, spacing: 3) {
                        Text(current.mode == .off ? "Harness integration is fully disabled" : "Harness integration is disabled")
                            .font(compact ? .callout.weight(.semibold) : .title3.weight(.semibold))
                        Text(verbatim: detail(current))
                            .font(compact ? .caption : .callout)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    .foregroundStyle(.white)
                    Spacer(minLength: 8)
                    if !compact { actions(current) }
                }
                if compact { actions(current) }
                if let error = model.changeError {
                    Text(verbatim: error).font(.caption).foregroundStyle(.white)
                }
            }
            .padding(compact ? 10 : 14)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(current.mode == .off ? Color.red.gradient : Color.orange.gradient,
                        in: RoundedRectangle(cornerRadius: compact ? 8 : 0, style: .continuous))
            .accessibilityElement(children: .contain)
            .accessibilityLabel("Harness integration is disabled")
        }
    }

    private func detail(_ current: HarnessIntegration) -> String {
        let files = current.instructions == .remove
            ? "orch's imports are out of your instruction files."
            : "orch's instruction files load nothing."
        return current.mode.summary + " " + files
    }

    @ViewBuilder
    private func actions(_ current: HarnessIntegration) -> some View {
        HStack(spacing: 8) {
            Button("Turn Back On") { Task { await model.turnOn() } }
                .disabled(model.isSwitching)
            if !compact {
                let other: HarnessMode = current.mode == .off ? .recordOnly : .off
                Button(other == .off ? "Stop Recording…" : "Keep Recording…") {
                    Task { await model.prepareDisable(mode: other) }
                }
                .disabled(model.isSwitching)
            }
        }
        .controlSize(compact ? .small : .regular)
    }
}

/// Confirms a disable: which mode, what happens to the instruction files,
/// and the headless tasks it would interrupt.
struct HarnessDisableSheet: View {
    @Bindable var model: HarnessIntegrationModel

    var body: some View {
        if let draft = model.draft {
            VStack(alignment: .leading, spacing: 14) {
                Text("Disable harness integration?").font(.title2.weight(.semibold))
                Text("Every harness stays wired: hooks, MCP servers and plugins stay installed, but sessions get nothing back from orch.")
                    .fixedSize(horizontal: false, vertical: true)
                Picker("Mode", selection: modeBinding) {
                    ForEach([HarnessMode.recordOnly, .off]) { mode in
                        VStack(alignment: .leading) {
                            Text(mode == .recordOnly ? "Keep recording to memory (recommended)" : mode.title)
                            Text(mode.summary).font(.caption).foregroundStyle(.secondary)
                        }
                        .tag(mode)
                    }
                }
                .pickerStyle(.radioGroup)
                if draft.mode == .off {
                    Label("Fully disabled stops session records and summaries, session pins and the command log, and refuses new tasks. "
                          + "It cannot be chosen while a spaces policy is applied.", systemImage: "exclamationmark.triangle.fill")
                        .font(.callout).foregroundStyle(.orange)
                        .fixedSize(horizontal: false, vertical: true)
                }
                Picker("Instruction files", selection: instructionsBinding) {
                    ForEach(HarnessInstructions.allCases) { how in
                        VStack(alignment: .leading) {
                            Text(how.title)
                            Text(how.summary).font(.caption).foregroundStyle(.secondary)
                        }
                        .tag(how)
                    }
                }
                .pickerStyle(.radioGroup)
                Text("Your security and credential instruction modules stop loading too. Instruction changes reach new sessions; hooks change at once.")
                    .font(.caption).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                if let warning = draft.taskWarning {
                    HarnessTaskWarning(warning: warning, tasks: draft.tasks)
                }
                if let error = draft.tasksError {
                    Text(verbatim: "Could not list running tasks: " + error).font(.caption).foregroundStyle(.secondary)
                }
                if let error = model.changeError {
                    Text(verbatim: error).font(.callout).foregroundStyle(.red)
                        .fixedSize(horizontal: false, vertical: true)
                }
                HStack {
                    Spacer()
                    Button("Cancel", role: .cancel) { model.cancelDisable() }
                        .keyboardShortcut(.cancelAction)
                    // Reason: no default shortcut, so Return never confirms
                    // what the sheet exists to warn about.
                    Button(draft.tasks.isEmpty ? "Disable" : "Disable Anyway", role: .destructive) {
                        Task { await model.confirmDisable() }
                    }
                    .disabled(model.isSwitching)
                }
            }
            .padding(20)
            .frame(width: 520)
        }
    }

    private var modeBinding: Binding<HarnessMode> {
        Binding(get: { model.draft?.mode ?? .recordOnly }, set: { model.draft?.mode = $0 })
    }

    private var instructionsBinding: Binding<HarnessInstructions> {
        Binding(get: { model.draft?.instructions ?? .ignore }, set: { model.draft?.instructions = $0 })
    }
}

/// The headless tasks a disable would interrupt.
private struct HarnessTaskWarning: View {
    let warning: String
    let tasks: [TaskRecord]

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            Label(warning, systemImage: "exclamationmark.triangle.fill")
                .font(.callout).foregroundStyle(.orange)
                .fixedSize(horizontal: false, vertical: true)
            ForEach(tasks.prefix(8)) { task in
                HStack(spacing: 8) {
                    Text(verbatim: displaySafe(task.id)).textStyle(.codeCaption).lineLimit(1).truncationMode(.middle)
                    Text(verbatim: displaySafe(task.agent)).font(.caption)
                    Text(verbatim: task.status == "pending" ? "waiting" : "running").font(.caption).foregroundStyle(.secondary)
                }
            }
            if tasks.count > 8 {
                Text("and \(tasks.count - 8) more").font(.caption).foregroundStyle(.secondary)
            }
        }
        .padding(10)
        .background(Color.orange.opacity(0.12), in: RoundedRectangle(cornerRadius: 8, style: .continuous))
    }
}

/// The switch in the Claude tab: its state and the way to change it.
struct HarnessIntegrationRow: View {
    let model: HarnessIntegrationModel

    var body: some View {
        HStack(spacing: 8) {
            Image(systemName: model.isDisabled ? "powersleep" : "bolt.horizontal.circle")
                .foregroundStyle(model.isDisabled ? .orange : .secondary)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 1) {
                Text("Harness integration: " + (model.current?.mode.title ?? "unknown")).font(.callout.weight(.medium))
                Text(verbatim: model.current?.mode.summary ?? (model.lastError ?? "Reading…"))
                    .font(.caption).foregroundStyle(.secondary).lineLimit(2)
            }
            Spacer(minLength: 8)
            if model.isDisabled {
                Button("Turn On") { Task { await model.turnOn() } }.disabled(model.isSwitching)
            } else if model.current != nil {
                Button("Disable…") { Task { await model.prepareDisable() } }.disabled(model.isSwitching)
            }
        }
    }
}
