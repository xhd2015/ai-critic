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
        hosting?.rootView = TCCGateDialogView(
            state: state,
            onClose: { [weak self] in self?.hide() },
            onContentSizeChange: { [weak self] in self?.fit() }
        )
        guard let panel else { return }

        if previousPolicy == nil { previousPolicy = NSApp.activationPolicy() }
        NSApp.setActivationPolicy(.regular)
        NSApp.activate(ignoringOtherApps: true)

        fit()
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
            contentRect: NSRect(x: 0, y: 0, width: 440, height: 470),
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

    /// Size the window to the SwiftUI content instead of guessing a height.
    ///
    /// A fixed 430×400 contentRect was smaller than the content's natural height
    /// (~540), so the VStack was compressed and multiline text got clipped. The
    /// view constrains width only; height follows whatever is currently shown
    /// (choices, waiting state, long subtitle).
    private func fit() {
        guard let panel, let host = hosting else { return }
        host.layoutSubtreeIfNeeded()
        let height = max(host.fittingSize.height, 1)
        panel.setContentSize(NSSize(width: TCCGateDialogView.width, height: height))
        if panel.isVisible { position(panel) }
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
    static let width: CGFloat = 440

    @ObservedObject var state: AppState
    let onClose: () -> Void
    let onContentSizeChange: () -> Void

    private var status: TCCGateStatus? { state.gateStatus }

    init(state: AppState, onClose: @escaping () -> Void, onContentSizeChange: @escaping () -> Void = {}) {
        self.state = state
        self.onClose = onClose
        self.onContentSizeChange = onContentSizeChange
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            // No second "Permission needed" here: the window title already says
            // it, and the duplicate was one of the layout faults.
            Text(TCCGateFormatter.dialogTitle)
                .font(.system(size: 17, weight: .semibold))
                .multilineTextAlignment(.leading)
                .fixedSize(horizontal: false, vertical: true)

            if status?.isPending == true {
                waiting.padding(.top, 10)
            } else {
                choices.padding(.top, 8)
            }

            Divider().padding(.top, 12)
            HStack {
                Spacer()
                Button(TCCGateFormatter.manageSettingsTitle) {
                    state.openGateSettings()
                }
                .buttonStyle(.link)
                .font(.system(size: 12))
                .accessibilityIdentifier("tcc-gate-manage-settings")
            }
            .padding(.top, 10)
        }
        .padding(EdgeInsets(top: 16, leading: 20, bottom: 14, trailing: 20))
        .frame(width: Self.width, alignment: .leading)
        .onChange(of: status?.decision) { _, newValue in
            guard let newValue else { return }
            if newValue != TCCGateFormatter.decisionNone { onClose() }
        }
        .onChange(of: status?.isPending) { _, _ in onContentSizeChange() }
        .onAppear { onContentSizeChange() }
    }

    private var waiting: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(spacing: 8) {
                ProgressView().controlSize(.small)
                Text(TCCGateFormatter.dialogWaitingTitle)
                    .font(.system(size: 13, weight: .semibold))
            }
            Text(TCCGateFormatter.dialogWaitingDetail)
                .font(.system(size: 12))
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
        .accessibilityIdentifier("tcc-gate-waiting")
    }

    private var choices: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(TCCGateFormatter.dialogSubtitle)
                .font(.system(size: 13))
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)

            folderBox

            VStack(spacing: 8) {
                ForEach(TCCGateChoice.allCases, id: \.self) { choice in
                    GateChoiceRow(choice: choice, isPrimary: choice == .allow) {
                        state.handleGateChoice(choice)
                    }
                }
            }
        }
    }

    /// Gated folders in one inset box (previously six loose lines).
    private var folderBox: some View {
        VStack(alignment: .leading, spacing: 3) {
            Text(TCCGateFormatter.dialogDirsNote)
                .font(.system(size: 11.5))
                .foregroundStyle(.secondary)
            ForEach(TCCGateFormatter.dialogDirectories(status), id: \.self) { dir in
                Text(dir)
                    .font(.system(size: 11, design: .monospaced))
                    .foregroundStyle(.secondary)
            }
        }
        .padding(.vertical, 9)
        .padding(.horizontal, 11)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 8))
        .overlay(
            RoundedRectangle(cornerRadius: 8)
                .stroke(Color(nsColor: .separatorColor).opacity(0.6), lineWidth: 1)
        )
    }
}

/// One option row: title + detail in a single rounded card that is clickable
/// across its full width.
///
/// `.buttonStyle(.bordered)` cannot host a two-line label — the AppKit control
/// height is fixed and chopped the detail line in half. `.plain` + an explicit
/// background and `contentShape` is what makes the two-line row work.
@available(macOS 15.0, *)
private struct GateChoiceRow: View {
    let choice: TCCGateChoice
    let isPrimary: Bool
    let action: () -> Void

    @State private var hovering = false

    var body: some View {
        Button(action: action) {
            VStack(alignment: .leading, spacing: 2) {
                Text(TCCGateFormatter.choiceTitle(choice))
                    .font(.system(size: 13, weight: .semibold))
                    .foregroundStyle(.primary)
                Text(TCCGateFormatter.choiceDetail(choice))
                    .font(.system(size: 11.5))
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.leading)
                    .fixedSize(horizontal: false, vertical: true)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.vertical, 9)
            .padding(.horizontal, 12)
            .background(
                RoundedRectangle(cornerRadius: 9)
                    .fill(hovering ? Color(nsColor: .quaternaryLabelColor).opacity(0.25) : Color.clear)
            )
            .overlay(
                RoundedRectangle(cornerRadius: 9)
                    .stroke(borderColor, lineWidth: 1)
            )
            .contentShape(RoundedRectangle(cornerRadius: 9))
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
        .accessibilityIdentifier("tcc-gate-choice-\(choice.rawValue)")
    }

    private var borderColor: Color {
        isPrimary ? Color.accentColor : Color(nsColor: .separatorColor)
    }
}
