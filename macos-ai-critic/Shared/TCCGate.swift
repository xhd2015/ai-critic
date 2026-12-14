import Foundation

/// The macOS app-data gate (TCC) state, as served by GET /api/tcc-gate/status.
///
/// One status serves every surface. The grant itself is per-bundle, so there is
/// no per-spawn-point variant to model: a terminal, a cron task and a detached
/// service all report through this same record.
public struct TCCGateStatus: Decodable, Equatable {
    public var status: String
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
        case blocked
        case targets
        case promptPossible = "prompt_possible"
        case updatedAt = "updated_at"
        case declinedAt = "declined_at"
        case error
    }

    /// Tolerant decode: an older server omits prompt_possible, and defaulting it
    /// to false would wrongly send the user to Settings.
    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        status = try c.decode(String.self, forKey: .status)
        blocked = try c.decodeIfPresent([String].self, forKey: .blocked) ?? []
        targets = try c.decodeIfPresent([TCCGateTarget].self, forKey: .targets) ?? []
        promptPossible = try c.decodeIfPresent(Bool.self, forKey: .promptPossible) ?? true
        updatedAt = try c.decodeIfPresent(String.self, forKey: .updatedAt)
        declinedAt = try c.decodeIfPresent(String.self, forKey: .declinedAt)
        error = try c.decodeIfPresent(String.self, forKey: .error)
    }

    public init(
        status: String,
        blocked: [String] = [],
        targets: [TCCGateTarget] = [],
        promptPossible: Bool = true,
        updatedAt: String? = nil,
        declinedAt: String? = nil,
        error: String? = nil
    ) {
        self.status = status
        self.blocked = blocked
        self.targets = targets
        self.promptPossible = promptPossible
        self.updatedAt = updatedAt
        self.declinedAt = declinedAt
        self.error = error
    }
}

/// One gated directory with its display label.
public struct TCCGateTarget: Decodable, Equatable {
    public var path: String
    public var label: String
}

/// Labels for the menubar line. Kept in Shared so a unit test can pin the copy
/// without launching the app.
public enum TCCGateFormatter {
    /// The line shown under the daemon status. Nil means "show nothing" — the
    /// steady state must not add noise to the menu.
    public static func statusLine(_ status: TCCGateStatus?) -> String? {
        guard let status else { return nil }
        switch status.status {
        case "needs_auth":
            return "⚠ Other-app data blocked (\(status.blocked.count) folders)"
        case "pending":
            return "Waiting for macOS…"
        case "declined":
            return "Other-app data blocked — declined"
        case "failed":
            return "Other-app data blocked — authorization failed"
        default:
            // "unknown" and "granted" both mean "nothing to report": an open
            // gate is the desired steady state, not a badge to display.
            return nil
        }
    }

    /// Whether the menu row should be clickable (opens the authorize sheet).
    public static func isActionable(_ status: TCCGateStatus?) -> Bool {
        guard let status else { return false }
        return status.status == "needs_auth" || status.status == "declined" || status.status == "failed"
    }

    /// Whether the row should open System Settings instead of running a helper.
    ///
    /// Two independent reasons: the user already refused, or macOS has recorded
    /// a decision so no helper can produce a prompt anymore.
    public static func prefersSettingsFallback(_ status: TCCGateStatus?) -> Bool {
        guard let status else { return false }
        if !status.promptPossible { return true }
        return status.status == "declined" || status.status == "failed"
    }

    /// The button title on the terminal strip.
    public static func actionTitle(_ status: TCCGateStatus?) -> String {
        guard let status else { return "Authorize once" }
        switch status.status {
        case "pending":
            return "Waiting for macOS…"
        case "declined", "failed":
            return "Open Full Disk Access"
        default:
            return "Authorize once"
        }
    }

    /// One-line explanation for the terminal strip: why the errors appeared.
    public static func inlineDetail(_ status: TCCGateStatus?) -> String {
        guard let status else { return "Some folders are blocked by macOS" }
        let n = status.blocked.count
        switch status.status {
        case "needs_auth":
            return "\(n) folder\(n == 1 ? "" : "s") blocked by macOS — the scan itself did not fail"
        case "pending":
            return "Hold on — answer the macOS prompt to grant access"
        case "declined":
            return "Access declined; asking again in 7 days"
        case "failed":
            return "The macOS prompt never appeared — grant it in Settings instead"
        case "granted":
            return "Access granted"
        default:
            return "Some folders are blocked by macOS"
        }
    }
}
