import { useEffect, useRef, useState, useCallback } from 'react';
import { useNavigate, useLocation, Outlet } from 'react-router-dom';
import { useCurrent } from '../hooks/useCurrent';
import type { ProjectInfo } from '../api/projects';
import { useV2Context } from './V2Context';
import { useProjectDir } from '../hooks/project/useProjectDir';
import { NavTabs } from './mcc/types';
import type { NavTab } from './mcc/types';
import { MenuIcon } from '../pure-view/icons/MenuIcon';
import { SettingsIcon } from '../pure-view/icons/SettingsIcon';
import { HomeIcon } from '../pure-view/icons/HomeIcon';
import { AgentIcon } from '../pure-view/icons/AgentIcon';
import { TerminalIcon } from '../pure-view/icons/TerminalIcon';
import { PortsIcon } from '../pure-view/icons/PortsIcon';
import { FilesIcon } from '../pure-view/icons/FilesIcon';
import { LogsIcon } from '../pure-view/icons/LogsIcon';
import { BeakerIcon } from '../pure-view/icons/BeakerIcon';
import { MonitorIcon } from '../pure-view/icons/MonitorIcon';
import { GlobeIcon } from '../pure-view/icons/GlobeIcon';
import { ProjectDetailIcon } from '../pure-view/icons/ProjectDetailIcon';
import { LayoutIcon } from '../pure-view/icons/LayoutIcon';
import { ServerIcon } from '../pure-view/icons/ServerIcon';
import { ActivityIcon } from '../pure-view/icons/ActivityIcon';
import { UploadIcon } from '../pure-view/icons/UploadIcon';
import { NavButton } from '../pure-view/buttons/NavButton';
import { ProjectDropdown } from './mcc/ProjectDropdown';
import { TerminalWorkbench } from './mcc/cmd/TerminalWorkbench';
import type { TerminalManagerHandle } from './mcc/terminal/TerminalManager';
import { WorktreeProvider, useWorktreeContext } from '../hooks/project/WorktreeContext';
import { useWorktreeRoute } from '../hooks/project/useWorktreeRoute';
import { listWorktrees } from '../api/review';
import { projectPath, buildWorktreeProjectName, buildProjectNavPath } from '../route/route';
import './MobileCodingConnector.css';

// Inner component that uses worktree context
function MobileCodingConnectorInner() {
    const navigate = useNavigate();
    const location = useLocation();

    // Parse worktree info from URL
    const { 
        projectName, 
        worktreeId, 
        fullProjectName,
        navigateToWorktree
    } = useWorktreeRoute();

    // Derive active tab and view from URL pathname
    const pathPrefix = fullProjectName
        ? `${projectPath(fullProjectName)}/`
        : '/';
    const pathRest = location.pathname.startsWith(pathPrefix)
        ? location.pathname.slice(pathPrefix.length)
        : '';
    const slashIdx = pathRest.indexOf('/');
    const activeTab = ((slashIdx < 0 ? pathRest : pathRest.slice(0, slashIdx)) as NavTab) || NavTabs.Home;
    const viewFromUrl = slashIdx < 0 ? '' : pathRest.slice(slashIdx + 1);

    // Shared state from V2Context
    const {
        projectsList, projectsLoading,
        currentProject, setCurrentProject,
        serverConfig,
    } = useV2Context();
    const { projectDir: resolvedProjectDir } = useProjectDir();

    const {
        currentWorktree,
        worktrees,
        setWorktrees,
        setCurrentWorktree,
        getWorktreeById,
    } = useWorktreeContext();

    const terminalManagerRef = useRef<TerminalManagerHandle>(null);

    // Restore project from URL on mount
    useEffect(() => {
        if (!projectName || projectsLoading || currentProject) return;
        const project = projectsList.find(p => p.name === projectName);
        if (project) {
            setCurrentProject(project);
        }
    // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [projectName, projectsLoading, projectsList]);

    // Load worktrees when project changes
    useEffect(() => {
        if (!currentProject) return;
        listWorktrees(currentProject.dir).then((gitWorktrees) => {
            const mapped = gitWorktrees.map(wt => ({
                id: wt.worktreeId,
                path: wt.path,
                branch: wt.branch,
                isMain: wt.isMain,
            }));
            setWorktrees(mapped);

            const target = worktreeId !== undefined
                ? mapped.find(w => w.id === worktreeId)
                : mapped.find(w => w.id === 0);
            if (target) {
                setCurrentWorktree(target);
            }
        });
    // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [currentProject?.id]);

    // Handle worktree navigation
    const handleSelectWorktree = useCallback((selectedWorktreeId: number) => {
        if (selectedWorktreeId === currentWorktree?.id) return;
        
        const targetWorktree = getWorktreeById(selectedWorktreeId);
        if (!targetWorktree) return;
        
        setCurrentWorktree(targetWorktree);
        navigateToWorktree(selectedWorktreeId);
    }, [currentWorktree, getWorktreeById, setCurrentWorktree, navigateToWorktree]);

    // Handle SSH connection from navigation state
    useEffect(() => {
        const state = location.state as { sshConnect?: boolean; command?: string; serverName?: string } | null;
        if (state?.sshConnect && state?.command && terminalManagerRef.current) {
            // Switch to terminal tab
            if (activeTab !== NavTabs.Terminal) {
                navigate(buildPath(NavTabs.Terminal));
            }
            // Create new terminal tab with SSH command
            setTimeout(() => {
                terminalManagerRef.current?.openTab(
                    state.serverName || 'SSH Connection',
                    undefined,
                    state.command
                );
            }, 100);
            // Clear the navigation state
            navigate(location.pathname, { replace: true, state: {} });
        }
    // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [location.state, activeTab]);

    const currentProjectRef = useCurrent(currentProject);
    const currentWorktreeRef = useCurrent(currentWorktree);
    const buildPath = (tab: NavTab, view?: string): string => {
        const proj = currentProjectRef.current;
        const wt = currentWorktreeRef.current;
        const fullName = fullProjectName
            || (proj ? buildWorktreeProjectName(proj.name, wt?.id ?? 0) : undefined);
        return buildProjectNavPath(fullName, tab, view);
    };

    // Preserve route history per tab
    type TabRouteHistory = {
        view: string;
        search: string;
    };
    const tabViewHistoryRef = useRef<Record<string, TabRouteHistory>>({});
    const activeTabRef = useCurrent(activeTab);
    const viewFromUrlRef = useCurrent(viewFromUrl);
    const searchRef = useCurrent(location.search);

    // Keep tab history in sync with current URL view
    useEffect(() => {
        if (viewFromUrl || location.search) {
            tabViewHistoryRef.current[activeTab] = {
                view: viewFromUrl,
                search: location.search,
            };
        }
    }, [activeTab, location.search, viewFromUrl]);

    const handleSelectProject = (project: ProjectInfo) => {
        setCurrentProject(project);
        const savedRoute = tabViewHistoryRef.current[activeTab];
        const savedView = savedRoute?.view || '';
        const savedSearch = savedRoute?.search || '';
        const path = buildProjectNavPath(project.name, activeTab, savedView || undefined);
        navigate(`${path}${savedSearch}`);
    };

    const handleTabChange = (tab: NavTab) => {
        // Save current view for the current tab before leaving
        const currentView = viewFromUrlRef.current;
        tabViewHistoryRef.current[activeTabRef.current] = {
            view: currentView,
            search: searchRef.current,
        };
        // Restore saved view for the target tab
        const savedRoute = tabViewHistoryRef.current[tab];
        const targetPath = buildPath(tab, savedRoute?.view || undefined);
        navigate(`${targetPath}${savedRoute?.search || ''}`);
    };

    const [menuOpen, setMenuOpen] = useState(false);

    const handleMenuNavigate = (path: string) => {
        setMenuOpen(false);
        navigate(path);
    };

    // Build outlet context with worktree info
    const outletContext = {
        onSelectProject: handleSelectProject,
        projectName: currentProject?.name || null,
        projectDir: resolvedProjectDir || null,
        worktreeId: currentWorktree?.id || null,
        worktreeBranch: currentWorktree?.branch || null,
        isWorktree: !!currentWorktree && !currentWorktree.isMain,
    };

    return (
        <div className="mcc">
            {/* Top Bar */}
            <div className="mcc-topbar">
                <button className="mcc-menu-btn" onClick={() => setMenuOpen(!menuOpen)}>
                    <MenuIcon />
                </button>
                <div className="mcc-project-section">
                    <ProjectDropdown
                        projects={projectsList}
                        currentProject={currentProject}
                        onProjectSelect={handleSelectProject}
                        worktreeBranch={currentWorktree && !currentWorktree.isMain ? currentWorktree.branch : null}
                        worktrees={worktrees}
                        currentWorktree={currentWorktree}
                        onSelectWorktree={handleSelectWorktree}
                    />
                </div>
                <button className="mcc-profile-btn" onClick={() => {
                    const name = fullProjectName || currentProject?.name;
                    if (name) navigate(projectPath(name));
                }}>
                    <ProjectDetailIcon />
                </button>
            </div>

            {/* Sidebar Drawer */}
            <div className={`mcc-drawer-overlay${menuOpen ? ' mcc-drawer-overlay--open' : ''}`} onClick={() => setMenuOpen(false)} />
            <div className={`mcc-drawer${menuOpen ? ' mcc-drawer--open' : ''}`}>
                <div className="mcc-drawer-header">
                    <span className="mcc-drawer-title">Menu</span>
                    <button className="mcc-drawer-close" onClick={() => setMenuOpen(false)}>
                        <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
                            <line x1="18" y1="6" x2="6" y2="18" /><line x1="6" y1="6" x2="18" y2="18" />
                        </svg>
                    </button>
                </div>
                <nav className="mcc-drawer-nav">
                    <button className="mcc-drawer-item" onClick={() => handleMenuNavigate(buildPath(NavTabs.Home, 'settings'))}>
                        <SettingsIcon />
                        <span>Settings</span>
                    </button>
                    <button className="mcc-drawer-item" onClick={() => handleMenuNavigate(buildPath(NavTabs.Home, 'manage-server'))}>
                        <ServerIcon />
                        <span>Manage Server</span>
                    </button>
                    <button className="mcc-drawer-item" onClick={() => handleMenuNavigate(buildPath(NavTabs.Home, 'system'))}>
                        <ActivityIcon />
                        <span>System Monitor</span>
                    </button>
                    <button className="mcc-drawer-item" onClick={() => handleMenuNavigate(buildPath(NavTabs.Home, 'file-transfer'))}>
                        <UploadIcon />
                        <span>File Transfer</span>
                    </button>
                    <button className="mcc-drawer-item" onClick={() => handleMenuNavigate(buildPath(NavTabs.Home, 'settings/logs'))}>
                        <LogsIcon />
                        <span>Logs</span>
                    </button>
                    <button className="mcc-drawer-item" onClick={() => handleMenuNavigate('/screen')}>
                        <MonitorIcon />
                        <span>Screen</span>
                    </button>
                    <button className="mcc-drawer-item" onClick={() => handleMenuNavigate('/browser')}>
                        <GlobeIcon />
                        <span>Browser</span>
                    </button>
                    <button className="mcc-drawer-item" onClick={() => handleMenuNavigate(buildPath(NavTabs.Home, 'experimental'))}>
                        <BeakerIcon />
                        <span>Experimental</span>
                    </button>
                    {serverConfig?.enableMockupInMenu && (
                        <button className="mcc-drawer-item" onClick={() => handleMenuNavigate('/mockups')}>
                            <LayoutIcon />
                            <span>Mockups</span>
                        </button>
                    )}

                </nav>
            </div>

            {/* Main Content */}
            <div className="mcc-content">
                <div className="mcc-content-inner">
                    {/* Terminal - rendered persistently so sessions survive tab switches */}
                    <div 
                        className="mcc-terminal-wrapper" 
                        style={{ 
                            display: activeTab === NavTabs.Terminal ? 'flex' : 'none',
                            flex: 1,
                            height: '100%',
                            overflow: 'hidden'
                        }}
                    >
                        <TerminalWorkbench
                            ref={terminalManagerRef}
                            isVisible={activeTab === NavTabs.Terminal}
                            dir={resolvedProjectDir || ''}
                        />
                    </div>
                    {/* Other tab content — not rendered when terminal tab is active
                        to prevent a duplicate terminal (TerminalPage via Outlet would
                        create its own WebSocket alongside TerminalManager). */}
                    {activeTab !== NavTabs.Terminal && (
                        <div 
                            className="mcc-tab-content"
                            style={{ 
                                display: 'flex',
                                flexDirection: 'column',
                                flex: 1,
                                minHeight: 0,
                                overflow: 'auto'
                            }}
                        >
                            <Outlet context={outletContext} />
                        </div>
                    )}
                </div>
            </div>

            {/* Bottom Navigation */}
            <div className="mcc-bottomnav">
                <NavButton
                    icon={<HomeIcon />}
                    label="Home"
                    active={activeTab === NavTabs.Home}
                    onClick={() => handleTabChange(NavTabs.Home)}
                />
                <NavButton
                    icon={<AgentIcon />}
                    label="Agent"
                    active={activeTab === NavTabs.Agent}
                    onClick={() => handleTabChange(NavTabs.Agent)}
                />
                <NavButton
                    icon={<TerminalIcon />}
                    label="Terminal"
                    active={activeTab === NavTabs.Terminal}
                    onClick={() => handleTabChange(NavTabs.Terminal)}
                />
                <NavButton
                    icon={<PortsIcon />}
                    label="Services"
                    active={activeTab === NavTabs.Service}
                    onClick={() => handleTabChange(NavTabs.Service)}
                />
                <NavButton
                    icon={<FilesIcon />}
                    label="Files"
                    active={activeTab === NavTabs.Files}
                    onClick={() => handleTabChange(NavTabs.Files)}
                />

            </div>
        </div>
    );
}

// Wrapper component that provides WorktreeContext
export function MobileCodingConnector() {
    return (
        <WorktreeProvider>
            <MobileCodingConnectorInner />
        </WorktreeProvider>
    );
}
