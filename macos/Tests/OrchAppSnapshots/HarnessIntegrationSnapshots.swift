import AppKit
import Foundation
import OrchKit
import SwiftUI
import Testing
@testable import OrchApp

// Renders the "harness integration is disabled" banner (window and menu bar
// forms, record-only and fully off) and the disable sheet with headless
// tasks, in light and dark, from sample data and without orchd, to the
// folder ORCH_SNAPSHOT_DIR names:
//
//   ORCH_SNAPSHOT_DIR=/tmp/orch-shots swift test --package-path macos --filter HarnessIntegrationSnapshots
//
// Skipped without ORCH_SNAPSHOT_DIR.

private let harnessSnapshotDir = ProcessInfo.processInfo.environment["ORCH_SNAPSHOT_DIR"]

private struct SampleHarness: HarnessIntegrationAPI {
    let mode: String
    let instructions: String

    func config() async throws -> ConfigState {
        ConfigState(fields: [
            ConfigField(key: HarnessIntegration.modeKey, type: .enum, value: "\"\(mode)\""),
            ConfigField(key: HarnessIntegration.instructionsKey, type: .enum, value: "\"\(instructions)\""),
        ])
    }

    func setConfig(_ values: [String: String], confirmSensitive: Bool) async throws -> ConfigState { try await config() }

    func listTasks(status: TaskStatusFilter, limit: Int) async throws -> [TaskRecord] {
        switch status {
        case .inProgress: [TaskRecord(id: "task-example-1", agent: "dev", status: "in_progress")]
        case .pending: [TaskRecord(id: "task-example-2", agent: "research")]
        default: []
        }
    }
}

@MainActor
@Suite(.enabled(if: harnessSnapshotDir != nil, "set ORCH_SNAPSHOT_DIR to render snapshots"), .serialized)
struct HarnessIntegrationSnapshots {
    @Test func banners() async throws {
        let dir = URL(fileURLWithPath: try #require(harnessSnapshotDir))
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        _ = NSApplication.shared
        for (mode, instructions) in [("record_only", "ignore"), ("off", "remove")] {
            let model = HarnessIntegrationModel(api: SampleHarness(mode: mode, instructions: instructions))
            await model.load()
            for (name, appearance) in [("light", NSAppearance.Name.aqua), ("dark", .darkAqua)] {
                try render(
                    VStack(spacing: 0) {
                        HarnessDisabledBanner(model: model)
                        Color(nsColor: .windowBackgroundColor)
                    }
                    .frame(width: 900, height: 160, alignment: .top),
                    size: NSSize(width: 900, height: 160), appearance: appearance,
                    to: dir.appendingPathComponent("harness-banner-\(mode)-\(name).png"))
                try render(
                    HarnessDisabledBanner(model: model, compact: true)
                        .padding(12).frame(width: 320, height: 170, alignment: .top)
                        .background(Color(nsColor: .windowBackgroundColor)),
                    size: NSSize(width: 320, height: 170), appearance: appearance,
                    to: dir.appendingPathComponent("harness-banner-menu-\(mode)-\(name).png"))
            }
        }
    }

    @Test func disableSheet() async throws {
        let dir = URL(fileURLWithPath: try #require(harnessSnapshotDir))
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        _ = NSApplication.shared
        let model = HarnessIntegrationModel(api: SampleHarness(mode: "on", instructions: "ignore"))
        await model.load()
        await model.prepareDisable()
        for (name, appearance) in [("light", NSAppearance.Name.aqua), ("dark", .darkAqua)] {
            try render(
                HarnessDisableSheet(model: model).background(Color(nsColor: .windowBackgroundColor)),
                size: NSSize(width: 520, height: 640), appearance: appearance,
                to: dir.appendingPathComponent("harness-disable-sheet-\(name).png"))
        }
        model.draft?.mode = .off
        try render(
            HarnessDisableSheet(model: model).background(Color(nsColor: .windowBackgroundColor)),
            size: NSSize(width: 520, height: 700), appearance: .aqua,
            to: dir.appendingPathComponent("harness-disable-sheet-off-light.png"))
        let row = HarnessIntegrationModel(api: SampleHarness(mode: "on", instructions: "ignore"))
        await row.load()
        try render(
            HarnessIntegrationRow(model: row).padding().frame(width: 700).background(Color(nsColor: .windowBackgroundColor)),
            size: NSSize(width: 700, height: 70), appearance: .aqua,
            to: dir.appendingPathComponent("harness-row-light.png"))
    }

    /// Draws `view` in an offscreen window and writes it as a PNG.
    private func render(_ view: some View, size: NSSize, appearance: NSAppearance.Name, to url: URL) throws {
        let hosting = NSHostingView(rootView: view)
        hosting.frame = NSRect(origin: .zero, size: size)
        let window = NSWindow(contentRect: hosting.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.appearance = NSAppearance(named: appearance)
        window.contentView = hosting
        hosting.layoutSubtreeIfNeeded()
        RunLoop.main.run(until: Date().addingTimeInterval(0.5))
        hosting.layoutSubtreeIfNeeded()
        let rep = try #require(hosting.bitmapImageRepForCachingDisplay(in: hosting.bounds))
        hosting.cacheDisplay(in: hosting.bounds, to: rep)
        try #require(rep.representation(using: .png, properties: [:])).write(to: url)
        print("SNAPSHOT \(url.path)")
    }
}
