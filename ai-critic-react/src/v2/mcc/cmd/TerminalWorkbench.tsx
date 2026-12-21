import { forwardRef, useEffect, useImperativeHandle, useRef, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { fetchTerminalSessions } from '../../../api/terminal';
import { TerminalManager, type TerminalManagerHandle } from '../terminal/TerminalManager';
import { CmdWorkspace } from './CmdWorkspace';
import {
    addCmdTab,
    closeCmdTab,
    readCmdTabs,
    selectCmdTab,
    writeCmdTabs,
    type CmdTabState,
} from './cmdTabsState';
import { terminalModeFromSearch, withTerminalMode, type TerminalTabMode } from './terminalMode';

type PendingOpen = { name: string; cwd?: string; initialCommand?: string };

/**
 * The Terminal bottom-nav tab: default Terminal, or a dedicated Cmd workspace
 * when `?tab=cmd`. The two views never mix their tabs or header controls.
 */
export const TerminalWorkbench = forwardRef<TerminalManagerHandle, {
    dir: string;
    isVisible: boolean;
}> (function TerminalWorkbench({ dir, isVisible }, ref) {
    const [searchParams, setSearchParams] = useSearchParams();
    const mode = terminalModeFromSearch(searchParams);
    const storage = typeof window !== 'undefined' ? window.localStorage : undefined;
    const [cmdTabs, setCmdTabs] = useState<CmdTabState>(() => readCmdTabs(storage, dir));
    const terminalRef = useRef<TerminalManagerHandle>(null);
    const pendingOpenRef = useRef<PendingOpen | null>(null);
    const pendingCreateRef = useRef<Parameters<TerminalManagerHandle['createTab']>[0] | undefined | null>(null);

    useEffect(() => {
        setCmdTabs(readCmdTabs(storage, dir));
    }, [dir, storage]);

    useEffect(() => {
        if (mode !== 'terminal') return;
        if (pendingCreateRef.current !== null) {
            const options = pendingCreateRef.current;
            pendingCreateRef.current = null;
            const timer = window.setTimeout(() => {
                terminalRef.current?.createTab(options);
            }, 0);
            return () => window.clearTimeout(timer);
        }
        if (!pendingOpenRef.current) return;
        const pending = pendingOpenRef.current;
        pendingOpenRef.current = null;
        const timer = window.setTimeout(() => {
            terminalRef.current?.openTab(pending.name, pending.cwd, pending.initialCommand);
        }, 0);
        return () => window.clearTimeout(timer);
    }, [mode]);

    function setMode(next: TerminalTabMode) {
        setSearchParams(withTerminalMode(searchParams, next), { replace: true });
    }

    function openCmd() {
        if (cmdTabs.serials.length === 0) {
            const restored = readCmdTabs(storage, dir);
            setCmdTabs(restored);
            writeCmdTabs(storage, dir, restored);
        }
        setMode('cmd');
    }

    function selectTab(serial: number) {
        const next = selectCmdTab(cmdTabs, serial);
        setCmdTabs(next);
        writeCmdTabs(storage, dir, next);
    }

    function addTab() {
        const next = addCmdTab(cmdTabs);
        setCmdTabs(next);
        writeCmdTabs(storage, dir, next);
    }

    function closeTab(serial: number) {
        const next = closeCmdTab(cmdTabs, serial);
        setCmdTabs(next);
        writeCmdTabs(storage, dir, next);
        if (next.serials.length === 0) setMode('terminal');
    }

    useImperativeHandle(ref, () => ({
        createTab: (options) => {
            if (mode !== 'terminal') {
                pendingCreateRef.current = options;
                setSearchParams(withTerminalMode(searchParams, 'terminal'), { replace: true });
                return;
            }
            terminalRef.current?.createTab(options);
        },
        openTab: (name, cwd, initialCommand) => {
            if (mode !== 'terminal') {
                pendingOpenRef.current = { name, cwd, initialCommand };
                setSearchParams(withTerminalMode(searchParams, 'terminal'), { replace: true });
                return;
            }
            terminalRef.current?.openTab(name, cwd, initialCommand);
        },
        fitActive: () => terminalRef.current?.fitActive(),
    }), [mode, searchParams, setSearchParams]);

    if (mode === 'cmd') {
        if (cmdTabs.serials.length === 0) return null;
        return <CmdWorkspace
            dir={dir}
            tabs={cmdTabs}
            visible={isVisible}
            onSelectTab={selectTab}
            onAddTab={addTab}
            onCloseTab={closeTab}
            onBackToTerminal={() => setMode('terminal')}
        />;
    }

    return <TerminalManager
        ref={terminalRef}
        isVisible={isVisible}
        loadSessions={fetchTerminalSessions}
        defaultCwd={dir}
        onOpenCmd={dir ? openCmd : undefined}
    />;
});
