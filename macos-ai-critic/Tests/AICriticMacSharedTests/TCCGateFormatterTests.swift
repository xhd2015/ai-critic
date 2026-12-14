import XCTest
@testable import AICriticMacShared

/// Pins the menubar copy and the "don't nag on the steady state" rule.
final class TCCGateFormatterTests: XCTestCase {
    private func status(_ value: String, blocked: [String] = []) -> TCCGateStatus {
        TCCGateStatus(status: value, blocked: blocked)
    }

    func testGrantedAndUnknownShowNothing() {
        XCTAssertNil(TCCGateFormatter.statusLine(status("granted")))
        XCTAssertNil(TCCGateFormatter.statusLine(status("unknown")))
        XCTAssertNil(TCCGateFormatter.statusLine(nil))
    }

    func testNeedsAuthNamesTheCount() {
        let line = TCCGateFormatter.statusLine(status("needs_auth", blocked: ["/a", "/b"]))
        XCTAssertEqual(line, "⚠ Other-app data blocked (2 folders)")
    }

    func testPendingAndDeclinedAreVisible() {
        XCTAssertEqual(TCCGateFormatter.statusLine(status("pending")), "Waiting for macOS…")
        XCTAssertEqual(
            TCCGateFormatter.statusLine(status("declined")),
            "Other-app data blocked — declined"
        )
        XCTAssertEqual(
            TCCGateFormatter.statusLine(status("failed")),
            "Other-app data blocked — authorization failed"
        )
    }

    func testOnlyBlockedStatesAreActionable() {
        XCTAssertTrue(TCCGateFormatter.isActionable(status("needs_auth", blocked: ["/a"])))
        XCTAssertTrue(TCCGateFormatter.isActionable(status("declined")))
        XCTAssertTrue(TCCGateFormatter.isActionable(status("failed")))
        // Pending is in flight; clicking again would only produce ErrBusy.
        XCTAssertFalse(TCCGateFormatter.isActionable(status("pending")))
        XCTAssertFalse(TCCGateFormatter.isActionable(status("granted")))
        XCTAssertFalse(TCCGateFormatter.isActionable(nil))
    }

    func testRefusedStatesFallBackToSettings() {
        XCTAssertTrue(TCCGateFormatter.prefersSettingsFallback(status("declined")))
        XCTAssertTrue(TCCGateFormatter.prefersSettingsFallback(status("failed")))
        XCTAssertFalse(TCCGateFormatter.prefersSettingsFallback(status("needs_auth", blocked: ["/a"])))
        XCTAssertFalse(TCCGateFormatter.prefersSettingsFallback(nil))
    }

    /// Measured on macOS 26.7.3: once a decision exists, tccd answers with
    /// authReason=5 and no prompt at all. A helper then cannot succeed, so the
    /// UI has to route to Settings even while the status still reads needs_auth.
    func testSettingsFallbackWhenMacOSWillNotPrompt() {
        var blocked = status("needs_auth", blocked: ["/a"])
        XCTAssertFalse(TCCGateFormatter.prefersSettingsFallback(blocked))

        blocked.promptPossible = false
        XCTAssertTrue(TCCGateFormatter.prefersSettingsFallback(blocked))
    }

    func testActionTitleTracksState() {
        XCTAssertEqual(TCCGateFormatter.actionTitle(nil), "Authorize once")
        XCTAssertEqual(TCCGateFormatter.actionTitle(status("needs_auth", blocked: ["/a"])), "Authorize once")
        XCTAssertEqual(TCCGateFormatter.actionTitle(status("pending")), "Waiting for macOS…")
        XCTAssertEqual(TCCGateFormatter.actionTitle(status("declined")), "Open Full Disk Access")
        XCTAssertEqual(TCCGateFormatter.actionTitle(status("failed")), "Open Full Disk Access")
    }

    func testInlineDetailIsSingularAware() {
        XCTAssertEqual(
            TCCGateFormatter.inlineDetail(status("needs_auth", blocked: ["/a"])),
            "1 folder blocked by macOS — the scan itself did not fail"
        )
        XCTAssertEqual(
            TCCGateFormatter.inlineDetail(status("needs_auth", blocked: ["/a", "/b"])),
            "2 folders blocked by macOS — the scan itself did not fail"
        )
        XCTAssertEqual(TCCGateFormatter.inlineDetail(status("granted")), "Access granted")
    }

    func testDecodesServerPayload() throws {
        let json = """
        {
          "status": "needs_auth",
          "blocked": ["/Users/me/Library/Mail"],
          "targets": [{"path": "/Users/me/Library/Mail", "label": "~/Library/Mail"}],
          "updated_at": "2026-12-14T17:00:00+08:00",
          "declined_at": "",
          "error": ""
        }
        """
        let decoded = try JSONDecoder().decode(TCCGateStatus.self, from: Data(json.utf8))
        XCTAssertEqual(decoded.status, "needs_auth")
        XCTAssertEqual(decoded.blocked, ["/Users/me/Library/Mail"])
        XCTAssertEqual(decoded.targets.first?.label, "~/Library/Mail")
        XCTAssertEqual(decoded.updatedAt, "2026-12-14T17:00:00+08:00")
    }
}
