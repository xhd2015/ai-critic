import Foundation
import AICriticMacShared

struct DebugLogSettings: Codable {
    let enabled: Bool
    let path: String
}

// ServiceStatus / ServiceActionResponse / CronTaskStatus / LogStreamEvent live in AICriticMacShared.
// UsageItemView / UsageItemsResponse live in AICriticMacShared.

// MARK: - Bookmarks (GET /api/bookmarks)

struct BookmarkNode: Decodable, Identifiable {
    var id: String { nodeID }
    let type: String
    let nodeID: String
    let name: String
    let url: String?
    let browser: String?
    let children: [BookmarkNode]?

    enum CodingKeys: String, CodingKey {
        case type, name, url, browser, children
        case nodeID = "id"
    }

    var isFolder: Bool { type == "folder" }
    var isURL: Bool { type == "url" }
}

struct BookmarksDocument: Decodable {
    let version: Int
    let roots: [BookmarkNode]
}


enum ServerClientError: LocalizedError {
    case unreachable(String)

    var errorDescription: String? {
        switch self {
        case .unreachable(let detail):
            return detail
        }
    }
}

final class ServerClient {
    static let shared = ServerClient()

    // Main server business plane listens on 23712 by default.
    private let serverPort = 23712
    private let session: URLSession
    /// Resolved Bearer token (config → credentials → empty). Applied on all API requests.
    private var authToken: String

    init(session: URLSession = .shared) {
        self.session = session
        self.authToken = LocalAuth.resolveLocalServerToken().token
    }

    /// Re-read token from disk (e.g. after credentials change).
    func refreshAuthToken() {
        authToken = LocalAuth.resolveLocalServerToken().token
    }

    private var baseURL: String { "http://127.0.0.1:\(serverPort)" }

    /// Apply Authorization: Bearer <token> when token is non-empty; omit when empty.
    private func applyAuth(_ request: inout URLRequest) {
        let header = LocalAuth.authorizationHeader(token: authToken)
        if !header.isEmpty {
            request.setValue(header, forHTTPHeaderField: "Authorization")
        }
    }

    func usageItems() async throws -> UsageItemsResponse {
        let (data, response) = try await get(path: "/api/usage/items")
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable("usage items request failed")
        }
        return try JSONDecoder().decode(UsageItemsResponse.self, from: data)
    }

    func listServices() async throws -> [ServiceStatus] {
        let (data, response) = try await get(path: "/api/services?all=1")
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable("services list request failed")
        }
        return try JSONDecoder().decode([ServiceStatus].self, from: data)
    }

    /// List cron tasks via GET /api/cron-tasks (no all=1).
    func listCronTasks() async throws -> [CronTaskStatus] {
        let (data, response) = try await get(path: "/api/cron-tasks")
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable("cron tasks list request failed")
        }
        return try JSONDecoder().decode([CronTaskStatus].self, from: data)
    }

    /// Full bookmarks tree via GET /api/bookmarks.
    func listBookmarks() async throws -> BookmarksDocument {
        let (data, response) = try await get(path: "/api/bookmarks")
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable("bookmarks list request failed")
        }
        return try JSONDecoder().decode(BookmarksDocument.self, from: data)
    }

    // MARK: - macOS app-data gate (TCC)

    /// GET /api/tcc-gate/status — one record for every spawn site.
    func tccGateStatus() async throws -> TCCGateStatus {
        let (data, response) = try await get(path: "/api/tcc-gate/status")
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable("gate status request failed")
        }
        return try JSONDecoder().decode(TCCGateStatus.self, from: data)
    }

    /// POST /api/tcc-gate/authorize — runs the long-lived helper, then re-probes.
    func tccGateAuthorize() async throws -> TCCGateStatus {
        let (data, response) = try await postEmpty(path: "/api/tcc-gate/authorize")
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable("gate authorize request failed")
        }
        return try JSONDecoder().decode(TCCGateStatus.self, from: data)
    }

    /// POST /api/tcc-gate/decision — records an explicit answer from the
    /// one-time startup dialog: "denied" | "later" | "none".
    func tccGateDecide(_ decision: String) async throws -> TCCGateStatus {
        let (data, response) = try await postJSON(
            path: "/api/tcc-gate/decision",
            body: ["decision": decision]
        )
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable("gate decision request failed")
        }
        return try JSONDecoder().decode(TCCGateStatus.self, from: data)
    }

    /// POST /api/tcc-gate/settings — opens the Full Disk Access pane.
    func tccGateOpenSettings() async throws {
        _ = try await postEmpty(path: "/api/tcc-gate/settings")
    }

    func runCronTask(id: String) async throws {
        _ = try await postCronActionWithResponse(path: "/api/cron-tasks/run", id: id)
    }

    func enableCronTask(id: String) async throws -> CronTaskActionResponse {
        try await postCronActionWithResponse(path: "/api/cron-tasks/enable", id: id)
    }

    func disableCronTask(id: String) async throws -> CronTaskActionResponse {
        try await postCronActionWithResponse(path: "/api/cron-tasks/disable", id: id)
    }

    /// POST /api/cron-tasks — createCronTask.
    func createCronTask(_ def: CronTaskDefinition) async throws -> CronTaskStatus {
        try await saveCronTask(method: "POST", def: def)
    }

    /// PUT /api/cron-tasks — updateCronTask (id required in body).
    func updateCronTask(_ def: CronTaskDefinition) async throws -> CronTaskStatus {
        guard let id = def.id?.trimmingCharacters(in: .whitespacesAndNewlines), !id.isEmpty else {
            throw ServerClientError.unreachable("task id is required")
        }
        return try await saveCronTask(method: "PUT", def: def)
    }

    /// DELETE /api/cron-tasks?id=
    func deleteCronTask(id: String) async throws {
        let trimmed = id.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            throw ServerClientError.unreachable("task id is required")
        }
        guard let encoded = trimmed.addingPercentEncoding(withAllowedCharacters: .urlQueryAllowed),
              let url = URL(string: baseURL + "/api/cron-tasks?id=" + encoded) else {
            throw ServerClientError.unreachable("invalid url")
        }
        var request = URLRequest(url: url)
        request.httpMethod = "DELETE"
        applyAuth(&request)
        let (_, response) = try await session.data(for: request)
        guard let http = response as? HTTPURLResponse, (200..<300).contains(http.statusCode) else {
            throw ServerClientError.unreachable("delete cron task failed")
        }
    }

    private func saveCronTask(method: String, def: CronTaskDefinition) async throws -> CronTaskStatus {
        guard let url = URL(string: baseURL + "/api/cron-tasks") else {
            throw ServerClientError.unreachable("invalid url")
        }
        var request = URLRequest(url: url)
        request.httpMethod = method
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        applyAuth(&request)
        request.httpBody = try JSONEncoder().encode(def)
        let (data, response) = try await session.data(for: request)
        guard let http = response as? HTTPURLResponse, (200..<300).contains(http.statusCode) else {
            throw ServerClientError.unreachable("save cron task failed")
        }
        return try JSONDecoder().decode(CronTaskStatus.self, from: data)
    }

    /// List terminal sessions via GET /api/terminal/sessions (paginated; all pages).
    func listTerminalSessions() async throws -> [TerminalSession] {
        var page = 1
        var sessions: [TerminalSession] = []
        while true {
            let path = "/api/terminal/sessions?page=\(page)&page_size=100"
            let (data, response) = try await get(path: path)
            guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
                throw ServerClientError.unreachable("terminal sessions list request failed")
            }
            let decoded = try JSONDecoder().decode(TerminalSessionsPage.self, from: data)
            sessions.append(contentsOf: decoded.sessions)
            if decoded.totalPages <= page || decoded.sessions.isEmpty {
                break
            }
            page += 1
        }
        return sessions
    }

    /// List wrk projects via GET /api/wrk/projects.
    func listWrkProjects() async throws -> [WrkProjectStatus] {
        let (data, response) = try await get(path: "/api/wrk/projects")
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable("wrk projects list request failed")
        }
        let decoded = try JSONDecoder().decode(WrkListProjectsResponse.self, from: data)
        return decoded.projects
    }

    /// Fetch one project's git state via GET /api/wrk/projects/status?path=…
    /// Called on demand (menu opened / Projects page visible), never by the poll loop.
    func wrkProjectStatus(path: String) async throws -> WrkProjectStatus {
        var components = URLComponents(string: baseURL + "/api/wrk/projects/status")
        components?.queryItems = [URLQueryItem(name: "path", value: path)]
        guard let url = components?.url else {
            throw ServerClientError.unreachable("invalid wrk project status url")
        }
        var request = URLRequest(url: url)
        request.httpMethod = "GET"
        applyAuth(&request)
        let (data, response) = try await session.data(for: request)
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable("wrk project status request failed")
        }
        return try JSONDecoder().decode(WrkProjectStatus.self, from: data)
    }

    /// Create a worktree via POST /api/wrk/worktrees.
    /// Empty/whitespace task is sent as omitted (no slug).
    func createWrkWorktree(projectPath: String, task: String? = nil) async throws -> WrkCreateWorktreeResponse {
        guard let url = URL(string: baseURL + "/api/wrk/worktrees") else {
            throw ServerClientError.unreachable("invalid url")
        }
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        applyAuth(&request)
        let trimmedTask = task?.trimmingCharacters(in: .whitespacesAndNewlines)
        let body = WrkCreateWorktreeRequest(
            projectPath: projectPath,
            task: (trimmedTask?.isEmpty == false) ? trimmedTask : nil
        )
        request.httpBody = try JSONEncoder().encode(body)
        let (data, response) = try await session.data(for: request)
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable("wrk create worktree request failed")
        }
        return try JSONDecoder().decode(WrkCreateWorktreeResponse.self, from: data)
    }

    /// Ranked skills for the ⌘⇧; picker via GET /api/local/skills.
    /// Non-empty query is sent as `?q=` (server fuzzy + highlight spans).
    func listSkills(query: String = "") async throws -> SkillsListResponse {
        var path = "/api/local/skills"
        let q = query.trimmingCharacters(in: .whitespacesAndNewlines)
        if !q.isEmpty, var comps = URLComponents(string: path) {
            comps.queryItems = [URLQueryItem(name: "q", value: q)]
            path = comps.string ?? path
        }
        let (data, response) = try await get(path: path)
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable(jsonError(data, fallback: "skills list request failed"))
        }
        return try JSONDecoder().decode(SkillsListResponse.self, from: data)
    }

    /// Increment usage for a SKILL.md path via POST /api/local/skills/use.
    func recordSkillUse(path: String) async throws {
        let (data, response) = try await postJSON(
            path: "/api/local/skills/use",
            body: ["path": path]
        )
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable(jsonError(data, fallback: "skills use request failed"))
        }
    }

    /// Ranked templates for the ⌘⇧; picker via GET /api/local/templates.
    func listTemplates(query: String = "") async throws -> TemplatesListResponse {
        var path = "/api/local/templates"
        let q = query.trimmingCharacters(in: .whitespacesAndNewlines)
        if !q.isEmpty, var comps = URLComponents(string: path) {
            comps.queryItems = [URLQueryItem(name: "q", value: q)]
            path = comps.string ?? path
        }
        let (data, response) = try await get(path: path)
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable(jsonError(data, fallback: "templates list request failed"))
        }
        return try JSONDecoder().decode(TemplatesListResponse.self, from: data)
    }

    /// Increment usage for a template .md path via POST /api/local/templates/use.
    func recordTemplateUse(path: String) async throws {
        let (data, response) = try await postJSON(
            path: "/api/local/templates/use",
            body: ["path": path]
        )
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable(jsonError(data, fallback: "templates use request failed"))
        }
    }

    /// Register a template root directory via POST /api/local/templates/add-dir.
    func addTemplateDir(path: String, note: String? = nil) async throws -> TemplatesAddDirResponse {
        var body: [String: Any] = ["path": path]
        if let note {
            body["note"] = note
            body["note_set"] = true
        }
        let (data, response) = try await postJSON(path: "/api/local/templates/add-dir", body: body)
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable(jsonError(data, fallback: "templates add-dir request failed"))
        }
        return try JSONDecoder().decode(TemplatesAddDirResponse.self, from: data)
    }

    /// Create a new .md template under a registered root via POST /api/local/templates/create.
    func createTemplate(
        name: String,
        body: String,
        description: String = "",
        tags: [String] = [],
        root: String? = nil,
        filename: String? = nil
    ) async throws -> TemplatesCreateResponse {
        var payload: [String: Any] = [
            "name": name,
            "body": body,
        ]
        let desc = description.trimmingCharacters(in: .whitespacesAndNewlines)
        if !desc.isEmpty {
            payload["description"] = desc
        }
        if !tags.isEmpty {
            payload["tags"] = tags
        }
        if let root, !root.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            payload["root"] = root
        }
        if let filename, !filename.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            payload["filename"] = filename
        }
        let (data, response) = try await postJSON(path: "/api/local/templates/create", body: payload)
        guard let http = response as? HTTPURLResponse else {
            throw ServerClientError.unreachable(jsonError(data, fallback: "templates create request failed"))
        }
        if http.statusCode == 200 {
            return try JSONDecoder().decode(TemplatesCreateResponse.self, from: data)
        }
        throw ServerClientError.unreachable(jsonError(data, fallback: "templates create request failed"))
    }

    /// Ranked path bookmarks for the ⌘⇧; picker via GET /api/local/files.
    func listFiles(query: String = "") async throws -> FilesListResponse {
        var path = "/api/local/files"
        let q = query.trimmingCharacters(in: .whitespacesAndNewlines)
        if !q.isEmpty, var comps = URLComponents(string: path) {
            comps.queryItems = [URLQueryItem(name: "q", value: q)]
            path = comps.string ?? path
        }
        let (data, response) = try await get(path: path)
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable(jsonError(data, fallback: "files list request failed"))
        }
        return try JSONDecoder().decode(FilesListResponse.self, from: data)
    }

    /// Increment usage for a registered path via POST /api/local/files/use.
    func recordFileUse(path: String) async throws {
        let (data, response) = try await postJSON(
            path: "/api/local/files/use",
            body: ["path": path]
        )
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable(jsonError(data, fallback: "files use request failed"))
        }
    }

    /// Register a path bookmark via POST /api/local/files/add.
    func addFile(path: String, note: String? = nil) async throws -> FilesAddResponse {
        var body: [String: Any] = ["path": path]
        if let note {
            body["note"] = note
            body["note_set"] = true
        }
        let (data, response) = try await postJSON(path: "/api/local/files/add", body: body)
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable(jsonError(data, fallback: "files add request failed"))
        }
        return try JSONDecoder().decode(FilesAddResponse.self, from: data)
    }

    /// Ranked command bookmarks for the ⌘⇧; picker via GET /api/local/commands.
    func listCommands(query: String = "") async throws -> CommandsListResponse {
        var path = "/api/local/commands"
        let q = query.trimmingCharacters(in: .whitespacesAndNewlines)
        if !q.isEmpty, var comps = URLComponents(string: path) {
            comps.queryItems = [URLQueryItem(name: "q", value: q)]
            path = comps.string ?? path
        }
        let (data, response) = try await get(path: path)
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable(jsonError(data, fallback: "commands list request failed"))
        }
        return try JSONDecoder().decode(CommandsListResponse.self, from: data)
    }

    /// Increment usage for a registered command via POST /api/local/commands/use.
    func recordCommandUse(command: String) async throws {
        let (data, response) = try await postJSON(
            path: "/api/local/commands/use",
            body: ["command": command]
        )
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable(jsonError(data, fallback: "commands use request failed"))
        }
    }

    /// Register a command bookmark via POST /api/local/commands/add.
    func addCommand(command: String, note: String? = nil) async throws -> CommandsAddResponse {
        var body: [String: Any] = ["command": command]
        if let note {
            body["note"] = note
            body["note_set"] = true
        }
        let (data, response) = try await postJSON(path: "/api/local/commands/add", body: body)
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable(jsonError(data, fallback: "commands add request failed"))
        }
        return try JSONDecoder().decode(CommandsAddResponse.self, from: data)
    }

    /// Non-destructive clipboard summary via GET /api/local/clipboard/peek.
    func peekClipboard() async throws -> ClipboardPeekResponse {
        let (data, response) = try await get(path: "/api/local/clipboard/peek")
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable(jsonError(data, fallback: "clipboard peek failed"))
        }
        return try JSONDecoder().decode(ClipboardPeekResponse.self, from: data)
    }

    /// Dump clipboard to a temp file via POST /api/local/clipboard/dump.
    func dumpClipboard() async throws -> ClipboardDumpResponse {
        let (data, response) = try await postJSON(path: "/api/local/clipboard/dump", body: [:])
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable(jsonError(data, fallback: "clipboard dump failed"))
        }
        return try JSONDecoder().decode(ClipboardDumpResponse.self, from: data)
    }

    /// Load adhoc text via GET /api/local/adhoc.
    func getAdhocText() async throws -> AdhocTextResponse {
        let (data, response) = try await get(path: "/api/local/adhoc")
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable(jsonError(data, fallback: "adhoc get failed"))
        }
        return try JSONDecoder().decode(AdhocTextResponse.self, from: data)
    }

    /// Persist adhoc text via PUT /api/local/adhoc.
    func putAdhocText(content: String) async throws -> AdhocTextResponse {
        let (data, response) = try await putJSON(path: "/api/local/adhoc", body: ["content": content])
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable(jsonError(data, fallback: "adhoc put failed"))
        }
        return try JSONDecoder().decode(AdhocTextResponse.self, from: data)
    }

    /// Convert adhoc text via POST /api/local/text/convert.
    func convertText(
        text: String,
        converter: String = TextConvertConverter.shellSingleLine
    ) async throws -> TextConvertResponse {
        let (data, response) = try await postJSON(
            path: "/api/local/text/convert",
            body: ["text": text, "converter": converter]
        )
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable(jsonError(data, fallback: "text convert failed"))
        }
        return try JSONDecoder().decode(TextConvertResponse.self, from: data)
    }

    /// Live Desktops + iTerm sessions + notes via GET /api/local/iterm2/inventory.
    /// Pass refresh=true to wait for a smart recapture (`?refresh=1`).
    /// Pass spaceID to recapture that Desktop only (`space_id=`).
    func itermInventory(refresh: Bool = false, spaceID: UInt64 = 0) async throws -> ITermInventory {
        var path = "/api/local/iterm2/inventory"
        var qs: [String] = []
        if refresh {
            qs.append("refresh=1")
        }
        if spaceID != 0 {
            qs.append("space_id=\(spaceID)")
        }
        if !qs.isEmpty {
            path += "?" + qs.joined(separator: "&")
        }
        let (data, response) = try await get(path: path)
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable(jsonError(data, fallback: "iterm inventory request failed"))
        }
        return try JSONDecoder().decode(ITermInventory.self, from: data)
    }

    /// SSE: cache inventory first (if any), then one coalesced refresh result.
    func itermInventoryStream() -> AsyncThrowingStream<ITermInventory, Error> {
        AsyncThrowingStream { continuation in
            let task = Task {
                do {
                    guard let url = URL(string: baseURL + "/api/local/iterm2/inventory/stream") else {
                        throw ServerClientError.unreachable("invalid url")
                    }
                    var request = URLRequest(url: url)
                    request.setValue("text/event-stream", forHTTPHeaderField: "Accept")
                    applyAuth(&request)
                    let (bytes, response) = try await session.bytes(for: request)
                    guard let http = response as? HTTPURLResponse, (200..<300).contains(http.statusCode) else {
                        throw ServerClientError.unreachable("iterm inventory stream failed")
                    }
                    for try await line in bytes.lines {
                        try Task.checkCancellation()
                        let trimmed = line.trimmingCharacters(in: .whitespacesAndNewlines)
                        guard trimmed.hasPrefix("data: ") else { continue }
                        let payload = String(trimmed.dropFirst("data: ".count))
                        let frame = try JSONDecoder().decode(ITermInventoryStreamFrame.self, from: Data(payload.utf8))
                        if frame.type == "error" {
                            throw ServerClientError.unreachable(frame.message ?? "inventory stream failed")
                        }
                        if frame.type == "inventory", let inv = frame.inventory {
                            continuation.yield(inv)
                        }
                        if frame.type == "done" {
                            break
                        }
                    }
                    continuation.finish()
                } catch {
                    continuation.finish(throwing: error)
                }
            }
            continuation.onTermination = { _ in task.cancel() }
        }
    }

    /// Activate a Mission Control Space by CGS id (daemon process, not this app).
    func switchITermSpace(spaceID: UInt64) async throws {
        guard spaceID != 0 else {
            throw ServerClientError.unreachable(ITermSwitcherFormatter.formatSwitchSpaceMissingID())
        }
        let (data, response) = try await postJSON(
            path: "/api/local/iterm2/switch-space",
            body: ["space_id": NSNumber(value: spaceID)]
        )
        guard let http = response as? HTTPURLResponse else {
            throw ServerClientError.unreachable(ITermSwitcherFormatter.formatSwitchSpaceFailed())
        }
        if http.statusCode == 200 { return }
        throw ServerClientError.unreachable(jsonError(data, fallback: ITermSwitcherFormatter.formatSwitchSpaceFailed()))
    }

    /// Switch Desktop then focus an iTerm window/tab/session.
    func focusITermSession(sessionID: String) async throws {
        let (data, response) = try await postJSON(
            path: "/api/local/iterm2/focus",
            body: ["session_id": sessionID]
        )
        guard let http = response as? HTTPURLResponse else {
            throw ServerClientError.unreachable("iterm focus request failed")
        }
        if http.statusCode == 200 { return }
        throw ServerClientError.unreachable(jsonError(data, fallback: "iterm focus request failed"))
    }

    /// Patch a session note and/or bookmark. Omitted fields are left unchanged.
    /// Empty note + bookmarked false deletes the record.
    func setITermNote(sessionID: String, note: String? = nil, bookmarked: Bool? = nil) async throws {
        guard let url = URL(string: baseURL + "/api/local/iterm2/notes") else {
            throw ServerClientError.unreachable("invalid url")
        }
        var request = URLRequest(url: url)
        request.httpMethod = "PUT"
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        applyAuth(&request)
        let body = ITermNoteBody(sessionID: sessionID, note: note, bookmarked: bookmarked)
        request.httpBody = try JSONEncoder().encode(body)
        let (data, response) = try await session.data(for: request)
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable(jsonError(data, fallback: "iterm note request failed"))
        }
    }

    private struct ITermNoteBody: Encodable {
        let sessionID: String
        let note: String?
        let bookmarked: Bool?

        enum CodingKeys: String, CodingKey {
            case sessionID = "session_id"
            case note
            case bookmarked
        }
    }

    /// Set or clear a Mission Control Space label. Empty label deletes it.
    func setITermSpaceLabel(spaceID: UInt64, uuid: String = "", label: String) async throws {
        guard spaceID != 0 || !uuid.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else {
            throw ServerClientError.unreachable("space_id is required")
        }
        guard let url = URL(string: baseURL + "/api/local/iterm2/space-labels") else {
            throw ServerClientError.unreachable("invalid url")
        }
        var request = URLRequest(url: url)
        request.httpMethod = "PUT"
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        applyAuth(&request)
        let body = ITermSpaceLabelBody(spaceID: spaceID, uuid: uuid, label: label)
        request.httpBody = try JSONEncoder().encode(body)
        let (data, response) = try await session.data(for: request)
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable(jsonError(data, fallback: "iterm space label request failed"))
        }
    }

    private struct ITermSpaceLabelBody: Encodable {
        let spaceID: UInt64
        let uuid: String
        let label: String

        enum CodingKeys: String, CodingKey {
            case spaceID = "space_id"
            case uuid
            case label
        }
    }

    private func postJSON(path: String, body: [String: Any]) async throws -> (Data, URLResponse) {
        guard let url = URL(string: baseURL + path) else {
            throw ServerClientError.unreachable("invalid url")
        }
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        applyAuth(&request)
        request.httpBody = try JSONSerialization.data(withJSONObject: body)
        return try await session.data(for: request)
    }

    private func putJSON(path: String, body: [String: Any]) async throws -> (Data, URLResponse) {
        guard let url = URL(string: baseURL + path) else {
            throw ServerClientError.unreachable("invalid url")
        }
        var request = URLRequest(url: url)
        request.httpMethod = "PUT"
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        applyAuth(&request)
        request.httpBody = try JSONSerialization.data(withJSONObject: body)
        return try await session.data(for: request)
    }

    private func jsonError(_ data: Data, fallback: String) -> String {
        if let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
           let msg = obj["error"] as? String, !msg.isEmpty {
            return msg
        }
        return fallback
    }

    /// Open a directory in iTerm2 via POST /api/local/iterm2/open.
    /// - Parameters:
    ///   - dir: Absolute path to open (required on server).
    ///   - mode: Optional `"reuse"` | `"new"` | `"smart"`; omit for server default reuse.
    ///   - send: Optional follow-up shell commands after `cd`.
    func openITerm2(dir: String, mode: String? = nil, send: [String]? = nil) async throws {
        guard let url = URL(string: baseURL + "/api/local/iterm2/open") else {
            throw ServerClientError.unreachable("invalid url")
        }
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        applyAuth(&request)
        var body: [String: Any] = ["dir": dir]
        if let mode, !mode.isEmpty {
            body["mode"] = mode
        }
        if let send {
            body["send"] = send
        }
        request.httpBody = try JSONSerialization.data(withJSONObject: body)
        let (_, response) = try await session.data(for: request)
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable("iterm2 open request failed")
        }
    }

    func startService(id: String) async throws {
        try await postServiceAction(path: "/api/services/start", id: id)
    }

    func stopService(id: String) async throws {
        try await postServiceAction(path: "/api/services/stop", id: id)
    }

    func restartService(id: String) async throws {
        try await postServiceAction(path: "/api/services/restart", id: id)
    }

    func disableService(id: String) async throws -> ServiceActionResponse {
        try await postServiceActionWithResponse(path: "/api/services/disable", id: id)
    }

    func enableService(id: String) async throws -> ServiceActionResponse {
        try await postServiceActionWithResponse(path: "/api/services/enable", id: id)
    }

    func debugLogSettings() async throws -> DebugLogSettings {
        let (data, response) = try await get(path: "/api/debug/log")
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable("debug settings request failed")
        }
        return try JSONDecoder().decode(DebugLogSettings.self, from: data)
    }

    func setDebugLog(enabled: Bool) async throws -> DebugLogSettings {
        var request = URLRequest(url: URL(string: baseURL + "/api/debug/log")!)
        request.httpMethod = "PUT"
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        applyAuth(&request)
        request.httpBody = try JSONEncoder().encode(["enabled": enabled])
        let (data, response) = try await session.data(for: request)
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable("debug settings update failed")
        }
        return try JSONDecoder().decode(DebugLogSettings.self, from: data)
    }

    func isHealthy() async -> Bool {
        do {
            let (_, response) = try await get(path: "/ping")
            guard let http = response as? HTTPURLResponse else { return false }
            return http.statusCode == 200
        } catch {
            return false
        }
    }

    func streamLog(path: String, lines: Int = 1000) -> AsyncThrowingStream<LogStreamEvent, Error> {
        AsyncThrowingStream { continuation in
            let task = Task {
                do {
                    let trimmed = path.trimmingCharacters(in: .whitespacesAndNewlines)
                    guard !trimmed.isEmpty else {
                        throw ServerClientError.unreachable("log path is required")
                    }

                    var components = URLComponents(string: baseURL + "/api/logs/stream")!
                    components.queryItems = [
                        URLQueryItem(name: "path", value: trimmed),
                        URLQueryItem(name: "lines", value: String(lines > 0 ? lines : 1000)),
                    ]
                    guard let url = components.url else {
                        throw ServerClientError.unreachable("invalid url")
                    }

                    var request = URLRequest(url: url)
                    request.setValue("text/event-stream", forHTTPHeaderField: "Accept")
                    self.applyAuth(&request)

                    let (bytes, response) = try await session.bytes(for: request)
                    guard let http = response as? HTTPURLResponse, (200..<300).contains(http.statusCode) else {
                        throw ServerClientError.unreachable("log stream request failed")
                    }

                    for try await line in bytes.lines {
                        try Task.checkCancellation()
                        let trimmedLine = line.trimmingCharacters(in: .whitespacesAndNewlines)
                        guard !trimmedLine.isEmpty, trimmedLine.hasPrefix("data: ") else { continue }

                        let payload = String(trimmedLine.dropFirst("data: ".count))
                        let data = Data(payload.utf8)
                        let event = try JSONDecoder().decode(LogStreamEvent.self, from: data)
                        continuation.yield(event)
                        if event.type == "error" {
                            throw ServerClientError.unreachable(event.message ?? "log stream failed")
                        }
                    }
                    continuation.finish()
                } catch {
                    continuation.finish(throwing: error)
                }
            }
            continuation.onTermination = { _ in
                task.cancel()
            }
        }
    }

    private func get(path: String) async throws -> (Data, URLResponse) {
        guard let url = URL(string: baseURL + path) else {
            throw ServerClientError.unreachable("invalid url")
        }
        var request = URLRequest(url: url)
        request.httpMethod = "GET"
        applyAuth(&request)
        return try await session.data(for: request)
    }

    /// POST without a body or query, for endpoints that act on whole-machine state.
    private func postEmpty(path: String) async throws -> (Data, URLResponse) {
        guard let url = URL(string: baseURL + path) else {
            throw ServerClientError.unreachable("invalid url")
        }
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        applyAuth(&request)
        return try await session.data(for: request)
    }

    private func postServiceAction(path: String, id: String) async throws {
        _ = try await postServiceActionWithResponse(path: path, id: id)
    }

    private func postServiceActionWithResponse(path: String, id: String) async throws -> ServiceActionResponse {
        guard let url = URL(string: baseURL + path + "?id=" + id.addingPercentEncoding(withAllowedCharacters: .urlQueryAllowed)!) else {
            throw ServerClientError.unreachable("invalid url")
        }
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        applyAuth(&request)
        let (data, response) = try await session.data(for: request)
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable("service action failed")
        }
        return try JSONDecoder().decode(ServiceActionResponse.self, from: data)
    }

    private func postCronActionWithResponse(path: String, id: String) async throws -> CronTaskActionResponse {
        guard let url = URL(string: baseURL + path + "?id=" + id.addingPercentEncoding(withAllowedCharacters: .urlQueryAllowed)!) else {
            throw ServerClientError.unreachable("invalid url")
        }
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        let (data, response) = try await session.data(for: request)
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            throw ServerClientError.unreachable("cron action failed")
        }
        return try ServiceClient.decodeCronActionBody(data)
    }
}