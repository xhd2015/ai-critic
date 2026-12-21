import SwiftUI
import ServiceManagement
import AppKit
import AICriticMacShared

@MainActor
final class AppState: ObservableObject {
    @Published var menuLabel = UsageMenuBar.fallbackTitle
    /// Registered usage items with server-rendered title and dropdown text.
    @Published var usageItems: UsageItemsResponse?
    @Published var services: [ServiceStatus] = []
    @Published var cronTasks: [CronTaskStatus] = []
    @Published var terminals: [TerminalSession] = []
    @Published var projects: [WrkProjectStatus] = []
    /// Per-project git state, fetched on demand only (menu opened / Projects page shown).
    /// GET /api/wrk/projects is registry-only, so a row without an entry renders as
    /// "status unknown" instead of guessing clean/dirty.
    @Published var projectDetails: [String: WrkProjectStatus] = [:]
    /// Top-level bookmark children under the fixed root (folders + urls).
    @Published var bookmarkRoots: [BookmarkNode] = []
    /// True while `listWrkProjects` is in flight (stale-while-revalidate; never clear projects).
    @Published var projectsLoading = false
    /// Last projects load error; nil on success. Kept for empty-area status labels.
    @Published var projectsLoadError: String? = nil
    @Published var daemonStatus: KeepAliveStatus?
    /// macOS app-data gate state. Global on purpose: the grant is per-bundle, so
    /// one record covers terminal, cron and detached services alike.
    @Published var gateStatus: TCCGateStatus?
    @Published var statusLine = "Connecting..."
    @Published var rotatingIndex = 0

    private let isRemoteApp = false

    func refresh() async {
        async let usageTask: UsageItemsResponse? = {
            do {
                return try await ServerClient.shared.usageItems()
            } catch {
                return nil
            }
        }()
        async let servicesTask: [ServiceStatus]? = {
            do {
                return try await ServerClient.shared.listServices()
            } catch {
                return nil
            }
        }()
        async let cronTasksTask: [CronTaskStatus]? = {
            do {
                return try await ServerClient.shared.listCronTasks()
            } catch {
                return nil
            }
        }()
        async let terminalsTask: [TerminalSession]? = {
            do {
                return try await ServerClient.shared.listTerminalSessions()
            } catch {
                return nil
            }
        }()
        async let gateTask: TCCGateStatus? = {
            do {
                return try await ServerClient.shared.tccGateStatus()
            } catch {
                return nil
            }
        }()
        async let bookmarksTask: [BookmarkNode]? = {
            do {
                let doc = try await ServerClient.shared.listBookmarks()
                if let root = doc.roots.first {
                    return root.children ?? []
                }
                return []
            } catch {
                return nil
            }
        }()

        // Projects are deliberately absent: the registry list plus per-project git
        // state is loaded on demand (menu open / Projects page) so the 30s loop
        // never triggers a git fan-out.

        usageItems = await usageTask
        // Menu-bar label follows the usage payload; do not wait on the slower
        // service/project refreshes below.
        updateMenuLabel()
        if let listed = await servicesTask {
            services = listed
        }
        if let listed = await cronTasksTask {
            cronTasks = listed
        }
        if let listed = await terminalsTask {
            terminals = listed
        }
        if let listed = await bookmarksTask {
            bookmarkRoots = listed
        }
        gateStatus = await gateTask
        do {
            let status = try await DaemonClient.shared.keepAliveStatus()
            daemonStatus = status
            if status.running {
                statusLine = "Server running on :\(status.serverPort) (pid \(status.serverPID))"
            } else {
                statusLine = "Keep-alive up; server starting..."
            }
        } catch {
            daemonStatus = nil
            statusLine = "Daemon unreachable on :23312"
        }
    }

    func updateMenuLabel() {
        menuLabel = UsageMenuBar.title(usageItems, rotatingIndex: rotatingIndex)
    }

    func advanceRotation() {
        guard usageItems?.rotate == true else { return }
        rotatingIndex = UsageMenuBar.nextRotatingIndex(usageItems, current: rotatingIndex)
        updateMenuLabel()
    }

    func refreshServices() async {
        do {
            services = try await ServerClient.shared.listServices()
        } catch {
            // Keep prior list when server is temporarily unreachable.
        }
    }

    func refreshCronTasks() async {
        do {
            cronTasks = try await ServerClient.shared.listCronTasks()
        } catch {
            // Keep prior list when server is temporarily unreachable.
        }
    }

    func refreshTerminals() async {
        do {
            terminals = try await ServerClient.shared.listTerminalSessions()
        } catch {
            // Keep prior list when server is temporarily unreachable.
        }
    }

    func refreshProjects() async {
        // Stale-while-revalidate: mark loading without clearing projects.
        projectsLoading = true
        do {
            let listed = try await ServerClient.shared.listWrkProjects()
            projects = listed
            // Drop cached git state for projects that left the registry.
            let live = Set(listed.map(\.path))
            projectDetails = projectDetails.filter { live.contains($0.key) }
            projectsLoadError = nil
            projectsLoading = false
        } catch {
            // Keep prior list when server is temporarily unreachable.
            projectsLoadError = error.localizedDescription
            projectsLoading = false
        }
    }

    /// Row as rendered: cached git state when present, otherwise the bare list entry.
    func displayProject(_ project: WrkProjectStatus) -> WrkProjectStatus {
        projectDetails[project.path] ?? project
    }

    /// On-demand entry point: refresh the (git-free) registry list, then fill in
    /// git state for each row. Cancelled when the menu closes / page disappears.
    func loadProjectsOnDemand() async {
        await refreshProjects()
        await refreshProjectDetails()
    }

    /// Fetch git state for listed projects that have no cached entry yet.
    /// Bounded concurrency keeps a menu open from firing hundreds of git children,
    /// and closing the menu (SwiftUI cancels `.task`) cancels in-flight requests so
    /// the server stops its git children too.
    func refreshProjectDetails() async {
        // Only rows that still need git state: registry-only entries without an error.
        // Rows already carrying `clean` (older servers return full rows in the list)
        // and rows with a list-level error (missing path) need no extra request.
        let pending = projects
            .filter { $0.clean == nil && ($0.error ?? "").isEmpty }
            .map(\.path)
            .filter { projectDetails[$0] == nil }
        guard !pending.isEmpty else { return }
        await withTaskGroup(of: (String, WrkProjectStatus?).self) { group in
            var next = 0
            let initial = min(Self.maxConcurrentProjectStatusRequests, pending.count)
            while next < initial {
                let path = pending[next]
                next += 1
                group.addTask { (path, await AppState.fetchProjectStatus(path)) }
            }
            while let (path, detail) = await group.next() {
                if let detail {
                    projectDetails[path] = detail
                }
                if Task.isCancelled {
                    group.cancelAll()
                } else if next < pending.count {
                    let path = pending[next]
                    next += 1
                    group.addTask { (path, await AppState.fetchProjectStatus(path)) }
                }
            }
        }
    }

    /// Fetch one project's git state, caching the result.
    func loadProjectDetail(path: String) async {
        guard projectDetails[path] == nil else { return }
        if let detail = await AppState.fetchProjectStatus(path) {
            projectDetails[path] = detail
        }
    }

    private static let maxConcurrentProjectStatusRequests = 4

    nonisolated private static func fetchProjectStatus(_ path: String) async -> WrkProjectStatus? {
        try? await ServerClient.shared.wrkProjectStatus(path: path)
    }

    func createWorktree(for project: WrkProjectStatus, task: String?) async {
        do {
            let created = try await ServerClient.shared.createWrkWorktree(projectPath: project.path, task: task)
            // Open returned worktree path with reuse, then refresh list + this row.
            try? await ServerClient.shared.openITerm2(dir: created.path, mode: "reuse")
            await refreshProjects()
            projectDetails[project.path] = nil
            await loadProjectDetail(path: project.path)
        } catch {
            // Leave list as-is; optional: surface alert later.
        }
    }

    /// Open a project/worktree directory in iTerm2 via local server API (reuse mode).
    func openProjectInITerm2(path: String) {
        Task {
            try? await ServerClient.shared.openITerm2(dir: path, mode: "reuse")
        }
    }

    func openAttachTerminal(sessionID: String) {
        let binary = TerminalMenuFormatter.agentBinaryForApp(isRemote: isRemoteApp)
        let cmd = TerminalMenuFormatter.buildTerminalAttachCommand(
            agentBinary: binary,
            sessionID: sessionID
        )
        let home = FileManager.default.homeDirectoryForCurrentUser.path
        Task {
            try? await ServerClient.shared.openITerm2(dir: home, mode: "new", send: [cmd])
        }
    }

    func openNewTerminal() {
        let binary = TerminalMenuFormatter.agentBinaryForApp(isRemote: isRemoteApp)
        let cmd = TerminalMenuFormatter.buildTerminalNewCommand(agentBinary: binary)
        let home = FileManager.default.homeDirectoryForCurrentUser.path
        Task {
            try? await ServerClient.shared.openITerm2(dir: home, mode: "new", send: [cmd])
        }
    }

    /// Show the one-time global dialog if nothing has been decided yet. Called
    /// once at launch (applicationDidFinishLaunching), never from the refresh
    /// loop: re-showing on a timer is the nagging this design removes.
    @available(macOS 15.0, *)
    func presentGateDialogIfNeeded() {
        guard TCCGateFormatter.shouldShowStartupDialog(gateStatus) else { return }
        TCCGateDialogController.shared.show(state: self)
    }

    /// Re-open the global dialog on demand (menubar row, Settings section).
    func openGateDialog() {
        if #available(macOS 15.0, *) {
            TCCGateDialogController.shared.show(state: self)
        }
    }

    /// Apply the user's answer from the dialog.
    @available(macOS 15.0, *)
    func handleGateChoice(_ choice: TCCGateChoice) {
        Task { @MainActor in
            switch choice {
            case .allow:
                // Starts the long-lived helper; the response already carries
                // pending=true, which switches the dialog to its waiting state.
                do {
                    gateStatus = try await ServerClient.shared.tccGateAuthorize()
                } catch {
                    gateStatus = try? await ServerClient.shared.tccGateStatus()
                }
                await waitForGateSettle()
            case .deny:
                gateStatus = try? await ServerClient.shared.tccGateDecide("denied")
            case .later:
                gateStatus = try? await ServerClient.shared.tccGateDecide("later")
            }
        }
    }

    /// Poll until the authorize run settles (helper answered or timed out).
    private func waitForGateSettle() async {
        for _ in 0..<60 {
            if let s = try? await ServerClient.shared.tccGateStatus() {
                gateStatus = s
                if !s.isPending { return }
            }
            try? await Task.sleep(nanoseconds: 700_000_000)
        }
    }

    /// Fallback when the prompt never appears: open the exact System Settings
    /// pane. macOS has no "App Data" row on this build, so Full Disk Access —
    /// a superset — is the only settings route.
    func openGateSettings() {
        Task { try? await ServerClient.shared.tccGateOpenSettings() }
    }
}

class AppDelegate: NSObject, NSApplicationDelegate {
    weak var state: AppState?

    func applicationDidFinishLaunching(_ notification: Notification) {
        Task { @MainActor in
            await DaemonManager.shared.ensureRunning()
            await state?.refresh()
            startRefreshLoop()
            startRotationLoop()
            if #available(macOS 15.0, *) {
                ITermSwitcherHotKeyMonitor.shared.start()
                SpaceLabelOverlayController.shared.start()
                // One-time global dialog: only when nothing has been decided yet.
                // Deliberately here, not inside the refresh loop that re-arms the
                // question every 30s.
                state?.presentGateDialogIfNeeded()
            }
        }
    }

    func applicationWillTerminate(_ notification: Notification) {
        Task { @MainActor in
            DaemonManager.shared.terminateIfSpawned()
        }
    }

    /// Periodic services + cron + terminals (+ usage) refresh using PeriodicRefreshInterval (30s).
    @MainActor
    private func startRefreshLoop() {
        Task { @MainActor in
            while !Task.isCancelled {
                try? await Task.sleep(nanoseconds: TerminalMenuFormatter.periodicRefreshIntervalNanoseconds)
                await state?.refresh() // includes listCronTasks / refreshCronTasks path
            }
        }
    }

    @MainActor
    private func startRotationLoop() {
        Task { @MainActor in
            while !Task.isCancelled {
                try? await Task.sleep(nanoseconds: 60_000_000_000)
                state?.advanceRotation()
            }
        }
    }
}

@available(macOS 15.0, *)
@main
struct AICriticApp: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) var appDelegate
    @StateObject private var state = AppState()
    @AppStorage("autoStart") private var autoStart = false

    init() {
        let state = AppState()
        _state = StateObject(wrappedValue: state)
        appDelegate.state = state
        _autoStart.wrappedValue = SMAppService.mainApp.status == .enabled
    }

    var body: some Scene {
        Window("AI Critic", id: MainWindowController.windowID) {
            LocalMainWindow(state: state)
        }
        .defaultSize(width: 820, height: 600)
        .defaultLaunchBehavior(.suppressed)

        MenuBarExtra {
            MenuBarDropdownContent(
                state: state,
                autoStart: $autoStart
            )
            .modifier(RegisterMainWindowOpener())
        } label: {
            Text(state.menuLabel)
        }
    }
}

@available(macOS 15.0, *)
private struct MenuBarDropdownContent: View {
    @ObservedObject var state: AppState
    @Binding var autoStart: Bool
    @AppStorage("defaultBrowser") private var defaultBrowser = BrowserPreference.default.rawValue
    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            ForEach(Array(UsageMenuBar.dropdownLines(state.usageItems).enumerated()), id: \.offset) { _, line in
                Text(line)
            }

            Text(state.statusLine)
                .font(.caption)
                .foregroundStyle(.secondary)

            // macOS app-data gate. Deliberately source-agnostic: a block hit by a
            // terminal, a cron task or a detached service surfaces here, because
            // the grant itself is per-bundle and this is the only place a user
            // who is not watching a terminal will notice it.
            if let gateLine = TCCGateFormatter.menuLine(state.gateStatus) {
                Button(gateLine) { state.openGateDialog() }
                    .disabled(!TCCGateFormatter.isActionable(state.gateStatus))
                    .accessibilityIdentifier("tcc-gate-menu-row")
            }

            Divider()

            Button(MainWindowFormatter.formatShowAppLabel()) {
                MainWindowController.open()
            }
            .keyboardShortcut("o", modifiers: [.command])
            .accessibilityIdentifier("show-app-menu-button")

            Divider()

            Button("Restart Daemon") {
                Task {
                    try? await DaemonClient.shared.restartDaemon()
                    for _ in 0..<10 {
                        await state.refresh()
                        if state.daemonStatus?.running == true {
                            break
                        }
                        try? await Task.sleep(nanoseconds: 500_000_000)
                    }
                }
            }

            Menu("Services") {
                if state.services.isEmpty {
                    Text(ServiceMenuFormatter.formatServicesEmptyLabel())
                } else {
                    ForEach(state.services) { service in
                        Menu(ServiceMenuFormatter.formatServiceTitle(
                            name: service.name,
                            status: service.status,
                            enabled: service.enabled
                        )) {
                            Button("Start") {
                                Task { await runServiceAction(service.id) { try await ServerClient.shared.startService(id: service.id) } }
                            }
                            Button("Restart") {
                                Task { await runServiceAction(service.id) { try await ServerClient.shared.restartService(id: service.id) } }
                            }
                            Button("Stop") {
                                Task { await runServiceAction(service.id) { try await ServerClient.shared.stopService(id: service.id) } }
                            }
                            .disabled(!ServiceMenuFormatter.canStopService(pid: service.pid, desiredRunning: service.desiredRunning))

                            if ServiceMenuFormatter.showEnableAction(enabled: service.enabled) {
                                Button("Enable") {
                                    Task { await runToggleEnable(service: service, enable: true) }
                                }
                            } else {
                                Button("Disable") {
                                    Task { await runToggleEnable(service: service, enable: false) }
                                }
                            }

                            Button("View Logs…") {
                                LogTailWindow.open(logPath: service.logPath)
                            }
                        }
                    }
                }
            }

            Menu("Cron") {
                if state.cronTasks.isEmpty {
                    Text(CronMenuFormatter.formatCronTasksEmptyLabel())
                } else {
                    ForEach(state.cronTasks) { task in
                        Menu(CronMenuFormatter.formatCronTaskTitle(
                            name: task.name,
                            status: task.status,
                            enabled: task.enabled,
                            scheduleMode: task.scheduleMode,
                            interval: task.interval,
                            cronExpr: task.cronExpr
                        )) {
                            Button("Run Now") {
                                Task { await runCronAction { try await ServerClient.shared.runCronTask(id: task.id) } }
                            }
                            .disabled(!CronMenuFormatter.canRunCronTask(status: task.status))

                            if CronMenuFormatter.showEnableCronAction(enabled: task.enabled) {
                                Button("Enable") {
                                    Task { await runCronToggleEnable(task: task, enable: true) }
                                }
                            } else {
                                Button("Disable") {
                                    Task { await runCronToggleEnable(task: task, enable: false) }
                                }
                            }

                            Button("View Logs…") {
                                LogStreamWindow.open(
                                    logPath: task.logPath,
                                    stream: ServerClient.shared.streamLog(path: task.logPath, lines: 1000)
                                )
                            }

                            Button("History…") {}
                                .disabled(true)

                            Divider()

                            Button("Edit…") {
                                openEditCronTask(task)
                            }

                            Button("Delete…") {
                                Task { await confirmAndDeleteCronTask(task) }
                            }
                            .disabled(!CronMenuFormatter.canDeleteCronTask(status: task.status))
                        }
                    }
                }
                Divider()
                Button("New Cron Task…") {
                    openNewCronTask()
                }
            }
            .accessibilityIdentifier("cron-menu")

            // Terminals submenu (local — no domain/Server switcher)
            Menu("Terminals") {
                if state.terminals.isEmpty {
                    Text(TerminalMenuFormatter.formatTerminalsEmptyLabel())
                } else {
                    ForEach(state.terminals) { session in
                        Button(TerminalMenuFormatter.formatTerminalTitle(name: session.name, id: session.id, status: session.status)) {
                            state.openAttachTerminal(sessionID: session.id)
                        }
                    }
                }
                Divider()
                Button("New Terminal…") {
                    state.openNewTerminal()
                }
            }
            .accessibilityIdentifier("terminals-menu")

            Button("iTerm Switcher…") {
                ITermSwitcherController.shared.toggle()
            }
            .accessibilityIdentifier("iterm-switcher-menu")

            // Projects submenu (wrk registry + linked worktrees)
            Menu("Projects") {
                // Empty-area status: Loading… when projectsLoading && isEmpty; else empty/failed labels.
                let statusLabel = ProjectsMenuFormatter.formatProjectsListStatusLabel(
                    loading: state.projectsLoading,
                    count: state.projects.count,
                    err: state.projectsLoadError ?? ""
                )
                if state.projects.isEmpty {
                    // Shows Loading… / No wrk projects / Failed to load projects via status helper.
                    Text(statusLabel.isEmpty ? ProjectsMenuFormatter.formatProjectsEmptyLabel() : statusLabel)
                } else {
                    // Optional top cue while refreshing non-empty list (count>0 → statusLabel "").
                    if state.projectsLoading {
                        Text(ProjectsMenuFormatter.formatProjectsLoadingLabel())
                    }
                    ForEach(state.projects) { project in
                        // Registry row + git state only once the detail call landed.
                        let detail = state.displayProject(project)
                        let titleParts = ProjectsMenuFormatter.formatProjectTitleParts(
                            name: detail.name,
                            branch: detail.branch ?? "",
                            clean: detail.clean,
                            errMsg: detail.error ?? ""
                        )
                        Menu {
                            if let err = detail.error, !err.isEmpty {
                                Text(err)
                                    .foregroundStyle(.secondary)
                            } else if detail.clean == nil {
                                Text(ProjectsMenuFormatter.formatCleanPendingLabel())
                                    .foregroundStyle(.secondary)
                            } else {
                                Text("Branch: \(detail.branch ?? "")")
                                    .foregroundStyle(.secondary)
                                Text(ProjectsMenuFormatter.formatCleanLabel(clean: detail.clean))
                                    .foregroundStyle(.secondary)
                            }
                            Button("Open in iTerm2") {
                                state.openProjectInITerm2(path: project.path)
                            }
                            let worktrees = detail.worktrees ?? []
                            if !worktrees.isEmpty {
                                Divider()
                                ForEach(worktrees) { wt in
                                    let wtParts = ProjectsMenuFormatter.formatWorktreeTitleParts(
                                        name: wt.name,
                                        clean: wt.clean
                                    )
                                    Button {
                                        state.openProjectInITerm2(path: wt.path)
                                    } label: {
                                        HStack {
                                            Text(wtParts.leading)
                                            Spacer()
                                            Text(wtParts.trailing)
                                        }
                                    }
                                }
                            }
                            Divider()
                            Button("New Worktree…") {
                                Task {
                                    // nil = cancelled; empty string = create with no task slug
                                    guard let taskText = promptNewWorktree() else { return }
                                    let task: String? = taskText.isEmpty ? nil : taskText
                                    await state.createWorktree(for: project, task: task)
                                }
                            }
                        } label: {
                            HStack {
                                Text(titleParts.leading)
                                Spacer()
                                Text(titleParts.trailing)
                            }
                        }
                    }
                }
            }
            .accessibilityIdentifier("projects-menu")

            // Bookmarks submenu (Chrome-style tree; open with resolved browser)
            Menu("Bookmarks") {
                if state.bookmarkRoots.isEmpty {
                    Text(BookmarkMenuFormatter.formatEmptyBookmarksLabel())
                } else {
                    BookmarkMenuItems(
                        nodes: state.bookmarkRoots,
                        defaultBrowser: defaultBrowser
                    )
                }
            }
            .accessibilityIdentifier("bookmarks-menu")

            Divider()

            Button(OpenInBrowserLabelFormatter.format(browser: defaultBrowser)) {
                if let port = state.daemonStatus?.serverPort,
                   let url = URL(string: "http://127.0.0.1:\(port)") {
                    BrowserOpener.open(
                        url: url,
                        browser: BrowserPreference.fromStored(defaultBrowser)
                    )
                }
            }
            .disabled(state.daemonStatus?.serverPort == nil)

            Toggle("Auto Start", isOn: $autoStart)
                .onChange(of: autoStart) { enabled in
                    do {
                        if enabled {
                            try SMAppService.mainApp.register()
                        } else {
                            try SMAppService.mainApp.unregister()
                        }
                    } catch {
                        autoStart = !enabled
                    }
                }

            Button("Refresh") {
                Task {
                    await state.refresh()
                    await state.refreshProjects()
                    await state.refreshProjectDetails()
                }
            }

            Divider()

            Button("Settings…") {
                MainWindowController.open(page: .settings)
            }
            .accessibilityIdentifier("settings-menu-button")

            Button("Quit") {
                Task { @MainActor in
                    DaemonManager.shared.terminateIfSpawned()
                    NSApp.terminate(nil)
                }
            }
        }
        .padding(8)
        .task {
            // Runs on every menu open and is cancelled on close: this is the only
            // trigger for the wrk project list + per-project git state.
            await state.refresh()
        }
        .task {
            await state.loadProjectsOnDemand()
        }
    }

    private func runServiceAction(_ id: String, action: @escaping () async throws -> Void) async {
        do {
            try await action()
            await state.refreshServices()
        } catch {
            // Ignore transient server errors; user can retry from the menu.
        }
    }

    private func runToggleEnable(service: ServiceStatus, enable: Bool) async {
        do {
            let response: ServiceActionResponse
            if enable {
                response = try await ServerClient.shared.enableService(id: service.id)
            } else {
                response = try await ServerClient.shared.disableService(id: service.id)
            }
            let alert = NSAlert()
            alert.messageText = enable ? "Enable Service" : "Disable Service"
            alert.informativeText = response.displayMessage
            alert.alertStyle = .informational
            alert.addButton(withTitle: "OK")
            alert.runModal()
            await state.refreshServices()
        } catch {
            // Ignore transient server errors.
        }
    }

    /// Prompt for optional task. Returns `nil` on Cancel; non-nil string is the
    /// trimmed task (empty string means create with no task slug).
    private func promptNewWorktree() -> String? {
        let alert = NSAlert()
        alert.messageText = "New Worktree"
        alert.informativeText = "Optional task description (used as a path/branch slug)."
        alert.alertStyle = .informational
        alert.addButton(withTitle: "Create")
        alert.addButton(withTitle: "Cancel")
        let field = NSTextField(frame: NSRect(x: 0, y: 0, width: 260, height: 24))
        field.placeholderString = "e.g. Fix Login"
        alert.accessoryView = field
        let response = alert.runModal()
        if response != .alertFirstButtonReturn {
            return nil
        }
        return field.stringValue.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    private func runCronAction(_ action: @escaping () async throws -> Void) async {
        do {
            try await action()
            await state.refreshCronTasks()
        } catch {
            // Ignore transient server errors; user can retry from the menu.
        }
    }

    private func runCronToggleEnable(task: CronTaskStatus, enable: Bool) async {
        do {
            let response: CronTaskActionResponse
            if enable {
                response = try await ServerClient.shared.enableCronTask(id: task.id)
            } else {
                response = try await ServerClient.shared.disableCronTask(id: task.id)
            }
            let alert = NSAlert()
            alert.messageText = enable ? "Enable Cron Task" : "Disable Cron Task"
            alert.informativeText = response.displayMessage
            alert.alertStyle = .informational
            alert.addButton(withTitle: "OK")
            alert.runModal()
            await state.refreshCronTasks()
        } catch {
            // Ignore transient server errors.
        }
    }

    private func openNewCronTask() {
        CronEditorWindow.openCreate(
            onSave: { def in
                _ = try await ServerClient.shared.createCronTask(def)
            },
            onSaved: {
                Task { await state.refreshCronTasks() }
            }
        )
    }

    private func openEditCronTask(_ task: CronTaskStatus) {
        CronEditorWindow.openEdit(
            task: task,
            onSave: { def in
                _ = try await ServerClient.shared.updateCronTask(def)
            },
            onSaved: {
                Task { await state.refreshCronTasks() }
            }
        )
    }

    private func confirmAndDeleteCronTask(_ task: CronTaskStatus) async {
        let alert = NSAlert()
        alert.messageText = "Delete Cron Task"
        alert.informativeText = CronMenuFormatter.formatDeleteCronConfirm(name: task.name)
        alert.alertStyle = .warning
        alert.addButton(withTitle: "Delete")
        alert.addButton(withTitle: "Cancel")
        guard alert.runModal() == .alertFirstButtonReturn else { return }
        do {
            try await ServerClient.shared.deleteCronTask(id: task.id)
            await state.refreshCronTasks()
        } catch {
            let err = NSAlert()
            err.messageText = "Delete Failed"
            err.informativeText = error.localizedDescription
            err.alertStyle = .warning
            err.addButton(withTitle: "OK")
            err.runModal()
        }
    }
}

/// Recursive Bookmarks menu: folders nest; URL items open with resolved browser.
@available(macOS 15.0, *)
private struct BookmarkMenuItems: View {
    let nodes: [BookmarkNode]
    let defaultBrowser: String

    var body: some View {
        ForEach(nodes) { node in
            if node.isFolder {
                Menu(BookmarkMenuFormatter.formatBookmarkMenuTitle(name: node.name)) {
                    let kids = node.children ?? []
                    if kids.isEmpty {
                        Text(BookmarkMenuFormatter.formatEmptyBookmarksLabel())
                    } else {
                        BookmarkMenuItems(nodes: kids, defaultBrowser: defaultBrowser)
                    }
                }
            } else if node.isURL, let raw = node.url, let url = URL(string: raw) {
                Button(BookmarkMenuFormatter.formatBookmarkMenuTitle(name: node.name)) {
                    let effective = BookmarkMenuFormatter.resolveBrowser(
                        bookmarkBrowser: node.browser,
                        globalDefault: defaultBrowser
                    )
                    BrowserOpener.open(
                        url: url,
                        browser: BrowserPreference.fromStored(effective)
                    )
                }
            }
        }
    }
}
