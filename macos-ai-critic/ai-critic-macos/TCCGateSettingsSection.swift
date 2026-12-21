import SwiftUI
import AICriticMacShared

/// Settings row for the macOS app-data gate: shows the current decision and
/// re-opens the same global dialog the startup flow uses.
@available(macOS 15.0, *)
struct TCCGateSettingsSection: View {
    @ObservedObject var state: AppState

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("Other-app data")
                .font(.headline)
            Text(TCCGateFormatter.settingsSummary(state.gateStatus))
                .font(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)

            if let dirs = state.gateStatus.map(TCCGateFormatter.dialogDirectories), !dirs.isEmpty {
                Text(dirs.joined(separator: "   "))
                    .font(.system(.caption2, design: .monospaced))
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }

            HStack(spacing: 10) {
                Button("Show permission dialog") {
                    state.openGateDialog()
                }
                .accessibilityIdentifier("tcc-gate-settings-dialog")

                Button("Manage in System Settings…") {
                    state.openGateSettings()
                }
                .accessibilityIdentifier("tcc-gate-settings-settings")
            }
        }
        .accessibilityIdentifier("tcc-gate-settings-section")
    }
}
