import OrchKit
import SwiftUI

/// The Claude tab: Claude Code's hooks, permission rules and plugins from
/// ~/.claude/settings.json, cc-safety-net's rules, and orch's instruction
/// modules (the pieces of CLAUDE.md, GEMINI.md and Codex's AGENTS.md that
/// orch manages), each with a toggle.
/// A change is written to the file at once and kept in this machine's
/// orch.db; edits made to the files elsewhere show up within seconds.
struct ClaudeView: View {
    let model: SettingsModel

    /// One section of the tab: a provider's kind.
    enum Section: String, CaseIterable, Identifiable {
        case hooks, permissions, plugins, rules, instructions, agents, skills

        var id: String { rawValue }

        var title: String {
            switch self {
            case .hooks: "Hooks"
            case .permissions: "Permissions"
            case .plugins: "Plugins"
            case .rules: "Safety Net rules"
            case .instructions: "Instructions"
            case .agents: "Subagents"
            case .skills: "Skills"
            }
        }

        var provider: String {
            switch self {
            case .rules: "cc-safety-net"
            case .instructions, .agents, .skills: "orch-instructions"
            default: "claude-code"
            }
        }

        var kind: String {
            switch self {
            case .hooks: "hook"
            case .permissions: "permission"
            case .plugins: "plugin"
            case .rules: "rule"
            case .instructions: "module"
            case .agents: "agent"
            case .skills: "skill"
            }
        }

        /// How wide the list may be. Instruction rows are a title and a
        /// sentence, so they cede room to the module text beside them.
        var listWidth: (min: CGFloat, ideal: CGFloat) {
            showsText ? (340, 420) : (420, 560)
        }

        /// How wide the detail pane may be. A module's rendered text needs
        /// room to read; other items show a command and a few fields.
        var detailWidth: (min: CGFloat, ideal: CGFloat, max: CGFloat) {
            showsText ? (400, 560, 960) : (280, 340, 520)
        }

        /// Sections whose items are text orch ships, shown in full.
        var showsText: Bool { [.instructions, .agents, .skills].contains(self) }

        var emptyText: String {
            switch self {
            case .hooks: "No hooks in ~/.claude/settings.json."
            case .permissions: "No permission rules in ~/.claude/settings.json."
            case .plugins: "No plugins in enabledPlugins."
            case .rules: "No cc-safety-net rulebooks are listed in rule.json."
            case .instructions: "No instruction modules. Run orch install --apply to wire your agents."
            case .agents: "No subagents ship with this orch."
            case .skills: "No skills ship with this orch."
            }
        }
    }

    @AppStorage("claudeSection") private var section: Section = .hooks
    @Environment(HarnessIntegrationModel.self) private var harness
    @State private var adding: SettingDraft?
    @State private var query = ""

    var body: some View {
        VStack(spacing: 0) {
            HarnessIntegrationRow(model: harness)
                .padding([.horizontal, .top])
            ClaudeHeader(model: model, section: $section)
                .padding([.horizontal, .top])
                .padding(.bottom, 8)
            Divider()
            AdaptiveSplit(primaryWidth: .init(min: section.listWidth.min, ideal: section.listWidth.ideal),
                          secondaryWidth: .init(min: section.detailWidth.min, ideal: section.detailWidth.ideal,
                                                max: section.detailWidth.max),
                          stacking: .detail(shown: model.selection != nil, backTitle: section.title,
                                            back: { model.selection = nil })) {
                SettingsKindList(model: model, provider: section.provider, kind: section.kind, emptyText: section.emptyText,
                                 query: query)
            } secondary: {
                SettingDetail(model: model)
            }
        }
        .navigationTitle("Claude")
        .searchable(text: $query, placement: .toolbar, prompt: "Filter \(section.title.lowercased())")
        .toolbar {
            ToolbarItem {
                Button {
                    if let kind = addableKind { adding = SettingDraft(provider: section.provider, kind: kind) }
                } label: { Label("Add", systemImage: "plus") }
                    .disabled(addableKind == nil)
                    .help(addableKind == nil ? "\(section.title) are not added here" : "Add to \(section.title)")
            }
            ToolbarItem {
                Button { Task { await model.load() } } label: { Label("Reload", systemImage: "arrow.clockwise") }
                    .help("Read the settings files again")
            }
        }
        .sheet(item: Binding(get: { adding.map(DraftBox.init) }, set: { adding = $0?.draft })) { box in
            SettingAddForm(model: model, draft: box.draft)
        }
        .onChange(of: section) { model.selection = nil }
        .task { await model.follow() }
    }

    private var addableKind: SettingKind? {
        guard let kind = model.listing?.provider(section.provider)?.kind(section.kind), kind.addable else { return nil }
        return kind
    }
}

/// Makes a draft presentable as a sheet item.
private struct DraftBox: Identifiable {
    let draft: SettingDraft
    var id: String { draft.provider + "/" + draft.kind.name }
}

private struct ClaudeHeader: View {
    let model: SettingsModel
    @Binding var section: ClaudeView.Section

    private var sectionPicker: some View {
        Picker("Section", selection: $section) {
            ForEach(ClaudeView.Section.allCases) { s in
                Text(model.countLabel(s.title, provider: s.provider, kind: s.kind)).tag(s)
            }
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            // Every section as a segment while they fit, otherwise a menu,
            // so the row never pushes the pane past the window's edge.
            ViewThatFits(in: .horizontal) {
                sectionPicker.pickerStyle(.segmented)
                sectionPicker.pickerStyle(.menu).fixedSize()
            }
            .labelsHidden()
            if let provider = model.listing?.provider(section.provider) {
                HStack(spacing: 6) {
                    Text(verbatim: displaySafe(provider.files.first ?? "")).textStyle(.codeCaption)
                        .lineLimit(1).truncationMode(.middle)
                    Spacer()
                    Label("This Mac only", systemImage: "desktopcomputer").textStyle(.caption)
                        .help("Choices are kept in this machine's orch.db and are not shared with other machines.")
                }
                if !provider.error.isEmpty {
                    Label { Text(verbatim: displaySafe(provider.error)) } icon: { Image(systemName: "exclamationmark.triangle") }
                        .foregroundStyle(.red)
                        .font(.callout)
                        .textSelection(.enabled)
                        .help("Nothing is written until the file can be read again")
                }
            }
            if let error = model.lastError {
                Label { Text(verbatim: displaySafe(error)) } icon: { Image(systemName: "exclamationmark.triangle") }
                    .foregroundStyle(.red)
                    .font(.callout)
            } else if let message = model.message {
                Text(verbatim: message).textStyle(.supporting).lineLimit(2)
            }
        }
    }
}
