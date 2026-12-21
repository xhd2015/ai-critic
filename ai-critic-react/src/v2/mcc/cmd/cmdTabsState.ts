export type CmdTabState = {
    serials: number[];
    active: number;
};

export const defaultCmdTabState: CmdTabState = { serials: [1], active: 1 };
const freshDefault = (): CmdTabState => ({ serials: [1], active: 1 });

function positiveSerial(value: unknown): number | null {
    return typeof value === 'number' && Number.isInteger(value) && value > 0 ? value : null;
}

/** Keep only unique positive serials and an active serial that exists. */
export function normalizeCmdTabState(raw: unknown): CmdTabState {
    const obj = raw && typeof raw === 'object' ? raw as { serials?: unknown; active?: unknown } : null;
    if (!obj || !Array.isArray(obj.serials)) return freshDefault();
    const seen = new Set<number>();
    const serials: number[] = [];
    for (const item of obj.serials) {
        const serial = positiveSerial(item);
        if (serial === null || seen.has(serial)) continue;
        seen.add(serial);
        serials.push(serial);
    }
    if (serials.length === 0) return freshDefault();
    serials.sort((left, right) => left - right);
    const active = positiveSerial(obj.active);
    return { serials, active: active !== null && seen.has(active) ? active : serials[0] };
}

export function addCmdTab(state: CmdTabState): CmdTabState {
    const current = normalizeCmdTabState(state);
    const serial = Math.max(0, ...current.serials) + 1;
    return { serials: current.serials.concat(serial), active: serial };
}

export function closeCmdTab(state: CmdTabState, serial: number): CmdTabState {
    const current = normalizeCmdTabState(state);
    const index = current.serials.indexOf(serial);
    if (index < 0) return current;
    const serials = current.serials.filter((item) => item !== serial);
    if (serials.length === 0) return { serials: [], active: 0 };
    const active = current.active === serial
        ? serials[Math.min(index, serials.length - 1)]
        : current.active;
    return { serials, active };
}

export function selectCmdTab(state: CmdTabState, serial: number): CmdTabState {
    const current = normalizeCmdTabState(state);
    return current.serials.includes(serial) ? { ...current, active: serial } : current;
}

export function parseCmdTabs(raw: string | null): CmdTabState {
    if (!raw) return freshDefault();
    try {
        return normalizeCmdTabState(JSON.parse(raw));
    } catch {
        return freshDefault();
    }
}

export function serializeCmdTabs(state: CmdTabState): string {
    const normalized = normalizeCmdTabState(state);
    return JSON.stringify(normalized);
}

export function cmdTabsStorageKey(dir: string): string {
    return `ai-critic.cmd.tabs:${dir}`;
}

type StorageLike = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;

export function readCmdTabs(storage: StorageLike | undefined, dir: string): CmdTabState {
    if (!storage || !dir) return freshDefault();
    try {
        return parseCmdTabs(storage.getItem(cmdTabsStorageKey(dir)));
    } catch {
        return freshDefault();
    }
}

export function writeCmdTabs(storage: StorageLike | undefined, dir: string, state: CmdTabState) {
    if (!storage || !dir) return;
    try {
        const key = cmdTabsStorageKey(dir);
        if (state.serials.length === 0) {
            storage.removeItem(key);
        } else {
            storage.setItem(key, serializeCmdTabs(state));
        }
    } catch {
        // Private mode can refuse storage; the in-memory workspace still works.
    }
}
