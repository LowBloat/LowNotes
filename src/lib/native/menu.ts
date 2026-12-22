// Replaces @tauri-apps/api/menu for the macOS menu bar: the entries go to the
// backend as they are, and it tells which one was chosen.
import { invoke } from './core';
import { listen } from './event';

interface Entry {
  id?: string;
  label?: string;
  /** A standard entry, which macOS runs. */
  role?: string;
  shortcut?: string;
  disabled?: boolean;
  checked?: boolean;
  entries?: Entry[];
}

interface Options {
  text: string;
  enabled?: boolean;
  accelerator?: string;
  checked?: boolean;
  action?: () => void;
}

class Item {
  constructor(readonly entry: Entry, readonly action?: () => void, readonly items: Item[] = []) {}
  async append(items: Item[]) { this.items.push(...items); }
}

const actions = new Map<string, () => void>();
let listening: Promise<unknown> | undefined;
let sent: Promise<unknown> = Promise.resolve();

function described(items: Item[], parent = ''): Entry[] {
  return items.map((item, index) => {
    const id = `${parent}${index}`;
    if (item.action) actions.set(id, item.action);
    return {
      ...item.entry,
      ...(item.action && { id }),
      ...(item.items.length > 0 && { entries: described(item.items, `${id}.`) }),
    };
  });
}

class MenuBar extends Item {
  async setAsAppMenu(): Promise<{ close(): Promise<void> } | null> {
    listening ??= listen<string>('app:menu', ({ payload }) => actions.get(payload)?.());
    await listening;
    actions.clear();
    const menus = described(this.items);
    // One at a time, so that the last one stays.
    sent = sent.catch(() => {}).then(() => invoke('set_menu_bar', { menus }));
    await sent;
    return null;
  }
}

const item = async ({ text, enabled = true, accelerator, checked, action }: Options) =>
  new Item({ label: text, shortcut: accelerator, disabled: !enabled, checked }, action);

export const MenuItem = { new: item };
export const CheckMenuItem = { new: item };
export const PredefinedMenuItem = {
  new: async ({ item, text }: { item: string; text?: string }) => new Item({ role: item, label: text }),
};
export const Submenu = {
  new: async ({ text, items }: { text: string; items: Item[] }) => new Item({ label: text }, undefined, items),
};
export const Menu = { new: async ({ items }: { items: Item[] }) => new MenuBar({}, undefined, items) };
