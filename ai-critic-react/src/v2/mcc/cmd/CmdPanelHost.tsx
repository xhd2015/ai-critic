import { CmdPanel, createHttpCmdClient } from '@xhd2015/dot-pkgs-react-cmd';
import './CmdPanelHost.css';

const client = createHttpCmdClient();

/** One Cmd tab's body: the shared Cmd panel scoped to this checkout/worktree. */
export function CmdPanelHost({ dir, tab, active }: {
    dir: string;
    tab: string;
    active: boolean;
}) {
    return <CmdPanel
        runner="ai-critic"
        sessionId={dir}
        internalSessionId={0}
        dir={dir}
        tab={tab}
        active={active}
        client={client}
        className="cmd-panel-host"
    />;
}
