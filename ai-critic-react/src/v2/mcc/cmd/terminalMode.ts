export type TerminalTabMode = 'terminal' | 'cmd';

export const terminalTabParam = 'tab';
export const terminalCmdValue = 'cmd';

/** URL is the single source of truth for which mode the Terminal tab shows. */
export function terminalModeFromSearch(search: { get(name: string): string | null }): TerminalTabMode {
    return search.get(terminalTabParam) === terminalCmdValue ? 'cmd' : 'terminal';
}

/** Copy the current query and encode/remove the mode without losing other params. */
export function withTerminalMode(search: URLSearchParams, mode: TerminalTabMode): URLSearchParams {
    const next = new URLSearchParams(search);
    if (mode === 'cmd') {
        next.set(terminalTabParam, terminalCmdValue);
    } else {
        next.delete(terminalTabParam);
    }
    return next;
}

/** A project/worktree dir wins; without a project, Terminal and Cmd run in home. */
export function terminalWorkDir(projectDir: string, homeDir: string): string {
    return projectDir.trim() || homeDir.trim();
}
