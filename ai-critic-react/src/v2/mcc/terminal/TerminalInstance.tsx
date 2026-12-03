import { useState, useRef, useEffect, forwardRef, useImperativeHandle } from 'react';
import { PureTerminalView, type PureTerminalViewHandle } from '../../../components/pure-terminal/PureTerminalView';
import type { TerminalConnectionState } from '../../../hooks/usePureTerminal';
import { terminalPageTheme } from './terminalThemes';
import './TerminalManager.css';

export interface TerminalInstanceHandle {
    fit: () => void;
    focus: () => void;
    reconnect: () => void;
}

// Ctrl mode state ref to share between component and callbacks
const useCtrlMode = () => {
    const ctrlModeRef = useRef(false);
    const [ctrlActive, setCtrlActive] = useState(false);
    
    const setCtrlMode = (active: boolean) => {
        ctrlModeRef.current = active;
        setCtrlActive(active);
    };
    
    return { ctrlModeRef, ctrlActive, setCtrlMode };
};

// Individual terminal instance component - uses PureTerminalView for the core terminal
export const TerminalInstance = forwardRef<TerminalInstanceHandle, {
    id: string;
    isActive: boolean;
    cwd?: string;
    name?: string;
    initialCommand?: string;
    sessionId?: string;
    sendInitialCommandOnAttach?: boolean;
    autoFocus?: boolean;
    onConnectionChange: (connected: boolean) => void;
    onStateChange: (state: TerminalConnectionState) => void;
    onSessionId: (sessionId: string) => void;
    onCloseTab: () => void;
    onAutoFocusHandled: () => void;
}>(function TerminalInstance({
    id,
    isActive,
    cwd,
    name,
    initialCommand,
    sessionId,
    sendInitialCommandOnAttach,
    autoFocus,
    onConnectionChange,
    onStateChange,
    onSessionId,
    onCloseTab,
    onAutoFocusHandled,
}, ref) {
    const { ctrlModeRef, ctrlActive, setCtrlMode } = useCtrlMode();
    const autoFocusHandledRef = useRef(false);
    const shortcutsRef = useRef<HTMLDivElement>(null);
    const pureTerminalRef = useRef<PureTerminalViewHandle>(null);

    // iOS Safari keyboard detection using visualViewport API
    useEffect(() => {
        const visualViewport = window.visualViewport;
        if (!visualViewport) {
            console.log('[iOS] No visualViewport API');
            return;
        }

        const handleResize = () => {
            const viewport = visualViewport;
            const windowHeight = window.innerHeight;
            const viewportHeight = viewport.height;
            const keyboardHeight = windowHeight - viewportHeight;
            
            console.log('[iOS] viewport resize:', { windowHeight, viewportHeight, keyboardHeight });
            
            // Update shortcuts position
            if (shortcutsRef.current) {
                if (keyboardHeight > 100) {
                    console.log('[iOS] Moving shortcuts up by:', keyboardHeight);
                    shortcutsRef.current.style.position = 'fixed';
                    shortcutsRef.current.style.bottom = `${keyboardHeight + (window.innerHeight > 700 ? 8 : 20)}px`;
                    shortcutsRef.current.style.left = '0';
                    shortcutsRef.current.style.right = '0';
                    shortcutsRef.current.style.zIndex = '9999';
                } else {
                    console.log('[iOS] Resetting shortcuts position');
                    shortcutsRef.current.style.position = '';
                    shortcutsRef.current.style.bottom = '';
                    shortcutsRef.current.style.left = '';
                    shortcutsRef.current.style.right = '';
                    shortcutsRef.current.style.zIndex = '';
                }
            }
            
            // Scroll terminal to keep cursor visible above keyboard
            if (keyboardHeight > 100) {
                const xtermViewport = document.querySelector('.terminal-instance.active .xterm-viewport') as HTMLElement;
                if (xtermViewport) {
                    console.log('[iOS] Scrolling terminal to bottom, scrollHeight:', xtermViewport.scrollHeight);
                    setTimeout(() => {
                        xtermViewport.scrollTop = xtermViewport.scrollHeight;
                        console.log('[iOS] After scroll, scrollTop:', xtermViewport.scrollTop);
                    }, 100);
                } else {
                    console.log('[iOS] No xtermViewport found');
                }
            }
        };

        visualViewport.addEventListener('resize', handleResize);
        // Also trigger once on mount
        setTimeout(handleResize, 500);
        return () => visualViewport.removeEventListener('resize', handleResize);
    }, []);

    // Handle connection changes
    const handleConnectionChange = (connected: boolean) => {
        onConnectionChange(connected);
        // Auto-focus when connection is established and autoFocus is requested
        if (connected && autoFocus && !autoFocusHandledRef.current) {
            autoFocusHandledRef.current = true;
            pureTerminalRef.current?.focus();
            onAutoFocusHandled();
        }
    };

    // Expose fit and focus methods to parent
    useImperativeHandle(ref, () => ({
        fit: () => setTimeout(() => pureTerminalRef.current?.fit(), 50),
        focus: () => pureTerminalRef.current?.focus(),
        reconnect: () => pureTerminalRef.current?.reconnect(),
    }));

    const ctrlInputRef = useRef<HTMLInputElement | null>(null);
    const handleCtrl = () => {
        const next = !ctrlModeRef.current;
        setCtrlMode(next);
        // Focus the ctrl input field so user can type the next character
        if (next) {
            setTimeout(() => ctrlInputRef.current?.focus(), 0);
        }
    };
    const handleCtrlInput = (char: string) => {
        setCtrlMode(false);
        const charCode = char.toLowerCase().charCodeAt(0);
        if (charCode >= 97 && charCode <= 122) {
            // a-z → Ctrl+A (0x01) through Ctrl+Z (0x1A)
            pureTerminalRef.current?.sendKey(String.fromCharCode(charCode - 96));
        }
        pureTerminalRef.current?.focus();
    };
    const handleEsc = () => pureTerminalRef.current?.sendKey('\x1b');
    const handleCtrlC = () => pureTerminalRef.current?.sendKey('\x03');
    const handleCtrlA = () => pureTerminalRef.current?.sendKey('\x01');
    const handleCtrlR = () => pureTerminalRef.current?.sendKey('\x12');
    const handleCtrlL = () => pureTerminalRef.current?.sendKey('\x0c');
    const handleTab = () => pureTerminalRef.current?.sendKey('\t');
    const handleArrowUp = () => pureTerminalRef.current?.sendKey('\x1b[A');
    const handleArrowDown = () => pureTerminalRef.current?.sendKey('\x1b[B');
    const handleArrowLeft = () => pureTerminalRef.current?.sendKey('\x1b[D');
    const handleArrowRight = () => pureTerminalRef.current?.sendKey('\x1b[C');
    const handlePaste = async () => {
        try {
            const text = await navigator.clipboard.readText();
            if (text) pureTerminalRef.current?.sendKey(text);
        } catch (err) {
            console.error('Failed to paste from clipboard:', err);
        }
    };

    return (
        <div
            className={`terminal-instance ${isActive ? 'active' : ''}`}
            data-terminal-id={id}
        >
            <div className="terminal-instance-content">
                <PureTerminalView
                    ref={pureTerminalRef}
                    theme={terminalPageTheme}
                    cwd={cwd}
                    name={name}
                    initialCommand={initialCommand}
                    sessionId={sessionId}
                    sendInitialCommandOnAttach={sendInitialCommandOnAttach}
                    onSessionId={onSessionId}
                    onConnectionChange={handleConnectionChange}
                    onStateChange={onStateChange}
                    onCloseRequest={onCloseTab}
                    autoFocus={autoFocus}
                />
                <div className="terminal-instance-shortcuts" ref={shortcutsRef}>
                    <button className="term-shortcut-btn" onClick={handleTab}>Tab</button>
                    <button className="term-shortcut-btn" onClick={handleArrowLeft}>←</button>
                    <button className="term-shortcut-btn" onClick={handleArrowRight}>→</button>
                    <button className="term-shortcut-btn" onClick={handleArrowUp}>↑</button>
                    <button className="term-shortcut-btn" onClick={handleArrowDown}>↓</button>
                    <button className={`term-shortcut-btn ${ctrlActive ? 'active' : ''}`} onClick={handleCtrl}>Ctrl</button>
                    {/* Hidden input to capture the next character when Ctrl mode is active */}
                    <input
                        ref={ctrlInputRef}
                        className="term-ctrl-hidden-input"
                        type="text"
                        maxLength={1}
                        autoCapitalize="none"
                        autoCorrect="off"
                        autoComplete="off"
                        onInput={(e) => {
                            const val = (e.target as HTMLInputElement).value;
                            if (val.length > 0) {
                                handleCtrlInput(val);
                                (e.target as HTMLInputElement).value = '';
                            }
                        }}
                        onBlur={() => {
                            setCtrlMode(false);
                        }}
                    />
                    <button className="term-shortcut-btn" onClick={handleEsc}>Esc</button>
                    <button className="term-shortcut-btn" onClick={handleCtrlC}>^C</button>
                    <button className="term-shortcut-btn" onClick={handleCtrlA}>^A</button>
                    <button className="term-shortcut-btn" onClick={handleCtrlR}>^R</button>
                    <button className="term-shortcut-btn" onClick={handleCtrlL}>^L</button>
                    <button className="term-shortcut-btn" onClick={handlePaste}>Paste</button>
                </div>
            </div>
        </div>
    );
});
