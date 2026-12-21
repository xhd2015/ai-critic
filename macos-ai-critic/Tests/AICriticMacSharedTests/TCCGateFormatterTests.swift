import XCTest
@testable import AICriticMacShared

/// Pins the startup-dialog trigger, the menubar copy and the three-choice copy.
final class TCCGateFormatterTests: XCTestCase {
    private func status(
        _ value: String = "unknown",
        decision: String? = nil,
        pending: Bool = false,
        blocked: [String] = []
    ) -> TCCGateStatus {
        TCCGateStatus(status: value, decision: decision, pending: pending, blocked: blocked)
    }

    func testDecisionFromStatusMapsLegacyServer() {
        XCTAssertEqual(TCCGateFormatter.decisionFromStatus("granted"), TCCGateFormatter.decisionGranted)
        XCTAssertEqual(TCCGateFormatter.decisionFromStatus("declined"), TCCGateFormatter.decisionDenied)
        XCTAssertEqual(TCCGateFormatter.decisionFromStatus("later"), TCCGateFormatter.decisionLater)
        XCTAssertEqual(TCCGateFormatter.decisionFromStatus("unknown"), TCCGateFormatter.decisionNone)
        XCTAssertEqual(TCCGateFormatter.decisionFromStatus("needs_auth"), TCCGateFormatter.decisionNone)
    }

    func testStartupDialogOnlyForUndecided() {
        XCTAssertTrue(TCCGateFormatter.shouldShowStartupDialog(status(decision: "none")))
        XCTAssertFalse(TCCGateFormatter.shouldShowStartupDialog(status(decision: "granted")))
        XCTAssertFalse(TCCGateFormatter.shouldShowStartupDialog(status(decision: "denied")))
        XCTAssertFalse(TCCGateFormatter.shouldShowStartupDialog(status(decision: "later")))
        // In flight: the dialog is already showing its waiting state.
        XCTAssertFalse(TCCGateFormatter.shouldShowStartupDialog(status(decision: "none", pending: true)))
        XCTAssertFalse(TCCGateFormatter.shouldShowStartupDialog(nil))
    }

    func testMenuLineShowsOnlyWhenNotGranted() {
        XCTAssertNil(TCCGateFormatter.menuLine(status(decision: "granted")))
        XCTAssertNil(TCCGateFormatter.menuLine(nil))
        XCTAssertEqual(
            TCCGateFormatter.menuLine(status(decision: "none")),
            "Other-app data — Not decided…"
        )
        XCTAssertEqual(TCCGateFormatter.menuLine(status(decision: "denied")), "Other-app data — Not allowed")
        XCTAssertEqual(TCCGateFormatter.menuLine(status(decision: "later")), "Other-app data — Not decided")
        XCTAssertEqual(
            TCCGateFormatter.menuLine(status(decision: "none", pending: true)),
            "Waiting for macOS…"
        )
    }

    func testOnlyUndecidedAndRefusedStatesAreActionable() {
        XCTAssertTrue(TCCGateFormatter.isActionable(status(decision: "none")))
        XCTAssertTrue(TCCGateFormatter.isActionable(status(decision: "denied")))
        XCTAssertTrue(TCCGateFormatter.isActionable(status(decision: "later")))
        XCTAssertFalse(TCCGateFormatter.isActionable(status(decision: "granted")))
        XCTAssertFalse(TCCGateFormatter.isActionable(status(decision: "none", pending: true)))
        XCTAssertFalse(TCCGateFormatter.isActionable(nil))
    }

    func testThreeChoicesHaveDistinctTitlesAndDetails() {
        let titles = TCCGateChoice.allCases.map(TCCGateFormatter.choiceTitle)
        XCTAssertEqual(Set(titles).count, 3)
        XCTAssertEqual(TCCGateFormatter.choiceTitle(.allow), "Allow…")
        XCTAssertEqual(TCCGateFormatter.choiceTitle(.deny), "Don't allow")
        XCTAssertEqual(TCCGateFormatter.choiceTitle(.later), "Later")

        let details = TCCGateChoice.allCases.map(TCCGateFormatter.choiceDetail)
        XCTAssertEqual(Set(details).count, 3)
        XCTAssertTrue(details.contains { $0.contains("Never ask again") })
    }

    func testSettingsSummaryReflectsDecision() {
        XCTAssertEqual(
            TCCGateFormatter.settingsSummary(status(decision: "granted")),
            "Granted · disk scan reads these folders"
        )
        XCTAssertEqual(
            TCCGateFormatter.settingsSummary(status(decision: "denied")),
            "Not allowed · disk scan skips these folders"
        )
        XCTAssertEqual(
            TCCGateFormatter.settingsSummary(status(decision: "none", pending: true)),
            "Waiting for macOS…"
        )
    }

    func testDialogDirectoriesComeFromTargets() {
        let s = TCCGateStatus(
            status: "unknown",
            decision: "none",
            targets: [
                TCCGateTarget(path: "/Users/me/Library/Mail", label: "~/Library/Mail"),
                TCCGateTarget(path: "/Users/me/Library/Containers", label: "~/Library/Containers"),
            ]
        )
        XCTAssertEqual(
            TCCGateFormatter.dialogDirectories(s),
            ["~/Library/Mail", "~/Library/Containers"]
        )
    }

    func testDecodesServerPayloadWithDecisionAndPending() throws {
        let json = """
        {
          "status": "needs_auth",
          "decision": "none",
          "pending": false,
          "blocked": ["/Users/me/Library/Mail"],
          "targets": [{"path": "/Users/me/Library/Mail", "label": "~/Library/Mail"}],
          "prompt_possible": true,
          "updated_at": "2026-12-21T10:00:00+08:00",
          "declined_at": "",
          "error": ""
        }
        """
        let decoded = try JSONDecoder().decode(TCCGateStatus.self, from: Data(json.utf8))
        XCTAssertEqual(decoded.decision, "none")
        XCTAssertFalse(decoded.pending)
        XCTAssertEqual(decoded.blocked, ["/Users/me/Library/Mail"])
        XCTAssertEqual(decoded.targets.first?.label, "~/Library/Mail")
    }

    func testDecodesLegacyServerPayloadWithoutDecision() throws {
        // An older server only sends status; the decision must be derived so the
        // startup dialog still triggers (or stays hidden) sensibly.
        let json = """
        {"status": "declined", "blocked": []}
        """
        let decoded = try JSONDecoder().decode(TCCGateStatus.self, from: Data(json.utf8))
        XCTAssertEqual(decoded.decision, "denied")
        XCTAssertFalse(decoded.pending)
    }
}
