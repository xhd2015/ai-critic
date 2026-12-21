import Foundation

/// The macOS app-data gate (TCC) state, as served by GET /api/tcc-gate/status.
///
/// One status serves every surface. The grant itself is per-bundle, so there is
/// no per-spawn-point variant to model: a terminal, a cron task and a detached
/// service all report through this same record.
public struct TCCGateStatus: Decodable, Equatable {
    public var status: String
    /// What the user decided in the one-time dialog: none | granted | denied | later.
    /// `none` is the one value that makes the startup dialog appear.
    public var decision: String
    /// True while the long-lived helper waits for the macOS prompt to be answered.
    public var pending: Bool
    public var blocked: [String]
    public var targets: [TCCGateTarget]
    /// False once macOS has recorded a decision: later helpers are denied
    /// silently, so the UI must offer Settings instead of a dead button.
    public var promptPossible: Bool
    public var updatedAt: String?
    public var declinedAt: String?
    public var error: String?

    enum CodingKeys: String, CodingKey {
        case status
        case decision
        case pending
        case blocked
        case targets
        case promptPossible = "prompt_possible"
        case updatedAt = "updated_at"
        case declinedAt = "declined_at"
        case error
    }

    /// Tolerant decode: an older server omits decision/pending/prompt_possible,
    /// and defaulting prompt_possible to false would wrongly send the user to
    /// Settings. A missing decision is derived from status so an old server
    /// still produces a sane dialog trigger.
    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        status = try c.decode(String.self, forKey: .status)
        decision = try c.decodeIfPresent(String.self, forKey: .decision) ?? TCCGateFormatter.decisionFromStatus(status)
        pending = try c.decodeIfPresent(Bool.self, forKey: .pending) ?? (status == "pending")
        blocked = try c.decodeIfPresent([String].self, forKey: .blocked) ?? []
        targets = try c.decodeIfPresent([TCCGateTarget].self, forKey: .targets) ?? []
        promptPossible = try c.decodeIfPresent(Bool.self, forKey: .promptPossible) ?? true
        updatedAt = try c.decodeIfPresent(String.self, forKey: .updatedAt)
        declinedAt = try c.decodeIfPresent(String.self, forKey: .declinedAt)
        error = try c.decodeIfPresent(String.self, forKey: .error)
    }

    public init(
        status: String,
        decision: String? = nil,
        pending: Bool = false,
        blocked: [String] = [],
        targets: [TCCGateTarget] = [],
        promptPossible: Bool = true,
        updatedAt: String? = nil,
        declinedAt: String? = nil,
        error: String? = nil
    ) {
        self.status = status
        self.decision = decision ?? TCCGateFormatter.decisionFromStatus(status)
        self.pending = pending
        self.blocked = blocked
        self.targets = targets
        self.promptPossible = promptPossible
        self.updatedAt = updatedAt
        self.declinedAt = declinedAt
        self.error = error
    }

    /// True while an authorize run is awaiting the macOS prompt.
    public var isPending: Bool { pending || status == "pending" }
}

/// One gated directory with its display label.
public struct TCCGateTarget: Decodable, Equatable {
    public var path: String
    public var label: String
}

/// The three answers offered by the one-time startup dialog.
public enum TCCGateChoice: String, CaseIterable {
    case allow
    case deny
    case later
}

/// Labels for the startup dialog and the menubar row. Kept in Shared so a unit
/// test can pin the copy without launching the app or firing a real prompt.
public enum TCCGateFormatter {
    public static let decisionNone = "none"
    public static let decisionGranted = "granted"
    public static let decisionDenied = "denied"
    public static let decisionLater = "later"

    /// Map a legacy status string to the decision vocabulary.
    public static func decisionFromStatus(_ status: String) -> String {
        switch status {
        case "granted": return decisionGranted
        case "declined": return decisionDenied
        case "later": return decisionLater
        default: return decisionNone
        }
    }

    /// Whether the one-time startup dialog must be shown now.
    ///
    /// Only `decision == none` asks; a grant, a refusal and an explicit "later"
    /// are all answers — showing the dialog again would be the nagging this
    /// design exists to remove. Pending is in flight, so the dialog is already up.
    public static func shouldShowStartupDialog(_ status: TCCGateStatus?) -> Bool {
        guard let status else { return false }
        return !status.isPending && status.decision == decisionNone
    }

    /// The menubar row. Nil means the steady state: no row at all.
    public static func menuLine(_ status: TCCGateStatus?) -> String? {
        guard let status else { return nil }
        if status.isPending { return "Waiting for macOS…" }
        switch status.decision {
        case decisionNone: return "Other-app data — Not decided…"
        case decisionDenied: return "Other-app data — Not allowed"
        case decisionLater: return "Other-app data — Not decided"
        default: return nil // granted: nothing to report
        }
    }

    /// Whether a menu click should open the dialog (granted is terminal).
    public static func isActionable(_ status: TCCGateStatus?) -> Bool {
        guard let status else { return false }
        return !status.isPending && status.decision != decisionGranted
    }

    // MARK: - Startup dialog copy

    public static let dialogTitle = "Allow ai-critic to read other apps' data?"
    public static let dialogSubtitle =
        "macOS will ask you to confirm once. Once you decide, it won't ask you again."
    public static let dialogDirsNote = "These folders are gated by macOS:"
    public static let dialogWaitingTitle = "Waiting for macOS…"
    public static let dialogWaitingDetail =
        "Click Allow in the system dialog. If you don't answer within 30 seconds, we treat it as Later."
    public static let dialogFailedDetail =
        "The macOS prompt never appeared. Grant it in System Settings instead."
    public static let manageSettingsTitle = "Manage in System Settings…"
    public static let dialogRecheckTitle = "macOS no longer has a record"
    public static let dialogRecheckDetail =
        "It was reset (tccutil reset) or the app was re-signed. Allow again?"

    public static func choiceTitle(_ choice: TCCGateChoice) -> String {
        switch choice {
        case .allow: return "Allow…"
        case .deny: return "Don't allow"
        case .later: return "Later"
        }
    }

    public static func choiceDetail(_ choice: TCCGateChoice) -> String {
        switch choice {
        case .allow: return "macOS will ask once. Allow, and it won't ask again."
        case .deny: return "Never ask again; the disk scan skips these folders."
        case .later: return "Keep the current behaviour: macOS still asks when an app needs the data."
        }
    }

    /// One short line for the Settings section.
    public static func settingsSummary(_ status: TCCGateStatus?) -> String {
        guard let status else { return "Not connected" }
        if status.isPending { return "Waiting for macOS…" }
        switch status.decision {
        case decisionGranted: return "Granted · disk scan reads these folders"
        case decisionDenied: return "Not allowed · disk scan skips these folders"
        case decisionLater: return "Not decided · macOS may still ask"
        default: return "Not decided"
        }
    }

    /// The list of directories the dialog shows, from the server's targets.
    public static func dialogDirectories(_ status: TCCGateStatus?) -> [String] {
        guard let status else { return [] }
        return status.targets.map(\.label)
    }
}
