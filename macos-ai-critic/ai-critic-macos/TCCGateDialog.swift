import AppKit
import SwiftUI
import AICriticMacShared

/// The one-time startup permission dialog.
///
/// It is a standalone floating `NSPanel` — NOT a sheet on the main window — so it
/// appears on screen even when the main window was never opened. The same
/// `NSPanel` + `.floating` + `canJoinAllSpaces` recipe the iTerm switcher uses;
/// the app is a menu-bar app (LSUIElement), so activating it here is what makes
/// the panel come to the front.
@available(macOS 15.0, *)
@MainActor
final class TCCGateDialogController: NSObject, NSWindowDelegate {
    static let shared = TCCGateDialogController()

    private var panel: NSPanel?
    private var hosting: NSHostingView<TCCGateDialogView>?
    private var previousPolicy: NSApplication.ActivationPolicy?
    private weak var state: AppState?

    /// Show the global dialog for `state`.
    func show(state: AppState) {
        self.state = state
        if panel == nil { makePanel(state: state) }
        hosting?.rootView = TCCGateDialogView(state: state, onClose: { [weak self] in
            self?.hide()
        })
        guard let panel else { return }

        if previousPolicy == nil { previousPolicy = NSApp.activationPolicy() }
        NSApp.setActivationPolicy(.regular)
        NSApp.activate(ignoringOtherApps: true)

        position(panel)
        panel.makeKeyAndOrderFront(nil)
    }

    func hide() {
        panel?.orderOut(nil)
        // Restore the accessory policy so the menu-bar app keeps no Dock icon.
        if let previousPolicy {
            NSApp.setActivationPolicy(previousPolicy)
            self.previousPolicy = nil
        }
    }

    private func makePanel(state: AppState) {
        let view = TCCGateDialogView(state: state, onClose: {})
        let host = NSHostingView(rootView: view)
        let panel = NSPanel(
            contentRect: NSRect(x: 0, y: 0, width: 430, height: 400),
            styleMask: [.titled, .closable],
            backing: .buffered,
            defer: false
        )
        panel.title = "Permission needed"
        panel.isFloatingPanel = true
        panel.level = .floating
        panel.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary]
        // Deliberately NOT hidesOnDeactivate: switching apps while the question is
        // open must not dismiss it (the user has not answered yet).
        panel.hidesOnDeactivate = false
        panel.isReleasedWhenClosed = false
        panel.delegate = self
        panel.contentView = host
        hosting = host
        self.panel = panel
    }

    private func position(_ panel: NSPanel) {
        guard let screen = NSScreen.main else { return }
        let f = screen.visibleFrame
        let size = panel.frame.size
        panel.setFrameOrigin(NSPoint(x: f.midX - size.width / 2, y: f.midY - size.height / 2))
    }

    /// Closing the window is the "later" answer — the user dismissed the question
    /// without deciding; it must not silently count as "don't allow" either.
    func windowWillClose(_ notification: Notification) {
        Task { @MainActor in
            state?.handleGateChoice(.later)
        }
    }
}

@available(macOS 15.0, *)
struct TCCGateDialogView: View {
    @ObservedObject var state: AppState
    let onClose: () -> Void

    private var status: TCCGateStatus? { state.gateStatus }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Permission needed")
                .font(.caption.weight(.bold))
                .foregroundStyle(.secondary)
            Text(TCCGateFormatter.dialogTitle)
                .font(.headline)
                .fixedSize(horizontal: false, vertical: true)

            if status?.isPending == true {
                waiting
            } else {
                choices
            }

            Divider()
            HStack {
                Spacer()
                Button(TCCGateFormatter.manageSettingsTitle) {
                    state.openGateSettings()
                }
                .buttonStyle(.link)
                .font(.caption)
                .accessibilityIdentifier("tcc-gate-manage-settings")
            }
        }
        .padding(18)
        .frame(width: 430, alignment: .leading)
        .onChange(of: status?.decision) { _, newValue in
            guard let newValue else { return }
            if newValue != TCCGateFormatter.decisionNone { onClose() }
        }
    }

    private var waiting: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(spacing: 8) {
                ProgressView().controlSize(.small)
                Text(TCCGateFormatter.dialogWaitingTitle)
                    .font(.subheadline.weight(.semibold))
            }
            Text(TCCGateFormatter.dialogWaitingDetail)
                .font(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
        .accessibilityIdentifier("tcc-gate-waiting")
    }

    private var choices: some View {
        VStack(alignment: .leading, spacing: 10) {
            Text(TCCGateFormatter.dialogSubtitle)
                .font(.callout)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)

            VStack(alignment: .leading, spacing: 3) {
                Text(TCCGateFormatter.dialogDirsNote)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                ForEach(TCCGateFormatter.dialogDirectories(status), id: \.self) { dir in
                    Text(dir)
                        .font(.system(.caption, design: .monospaced))
                        .foregroundStyle(.secondary)
                }
            }

            ForEach(TCCGateChoice.allCases, id: \.self) { choice in
                Button {
                    state.handleGateChoice(choice)
                } label: {
                    VStack(alignment: .leading, spacing: 2) {
                        Text(TCCGateFormatter.choiceTitle(choice))
                            .font(.callout.weight(.semibold))
                        Text(TCCGateFormatter.choiceDetail(choice))
                            .font(.caption)
                            .foregroundStyle(.secondary)
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                }
                .buttonStyle(.bordered)
                .accessibilityIdentifier("tcc-gate-choice-\(choice.rawValue)")
            }
        }
    }
}
