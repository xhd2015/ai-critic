import { CmdPanelHost } from './CmdPanelHost.tsx';
import type { CmdTabState } from './cmdTabsState.ts';
import './CmdWorkspace.css';

/** Dedicated Cmd workspace: its own tab strip, never mixed with Terminal tabs. */
export function CmdWorkspace({ dir, tabs, visible, onSelectTab, onAddTab, onCloseTab, onBackToTerminal }: {
    dir: string;
    tabs: CmdTabState;
    visible: boolean;
    onSelectTab: (serial: number) => void;
    onAddTab: () => void;
    onCloseTab: (serial: number) => void;
    onBackToTerminal: () => void;
}) {
    return <div className="ai-cmd-workspace">
        <div className="ai-cmd-header">
            <div className="ai-cmd-tabs">
                {tabs.serials.map((serial) => (
                    <div key={serial}
                        className={`ai-cmd-tab${tabs.active === serial ? ' active' : ''}`}
                        onClick={() => onSelectTab(serial)}>
                        <span className="ai-cmd-tab-name">Cmd {serial}</span>
                        {tabs.serials.length > 1 && (
                            <button type="button" className="ai-cmd-tab-close"
                                aria-label={`Close Cmd ${serial}`}
                                onClick={(event) => {
                                    event.stopPropagation();
                                    onCloseTab(serial);
                                }}>×</button>
                        )}
                    </div>
                ))}
                <button type="button" className="ai-cmd-tab-add" aria-label="New Cmd tab" onClick={onAddTab}>+</button>
            </div>
            <button type="button" className="ai-cmd-terminal-btn" onClick={onBackToTerminal}>Terminal</button>
        </div>
        <div className="ai-cmd-panes">
            {tabs.serials.map((serial) => (
                <CmdPanelHost key={serial} dir={dir} tab={`cmd:${serial}`} active={visible && tabs.active === serial} />
            ))}
        </div>
    </div>;
}
