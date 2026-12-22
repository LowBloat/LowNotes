// Replaces @tauri-apps/api/window for the custom title bar.
import { Window } from '@wailsio/runtime';
import type { UnlistenFn } from './event';

function on(type: string, listener: () => void): UnlistenFn {
  window.addEventListener(type, listener);
  return () => window.removeEventListener(type, listener);
}

const current = {
  isMaximized: (): Promise<boolean> => Window.IsMaximised(),
  minimize: async () => { await Window.Minimise(); },
  toggleMaximize: async () => { await Window.ToggleMaximise(); },
  close: async () => { await Window.Close(); },
  onResized: async (handler: () => void): Promise<UnlistenFn> => on('resize', handler),
  onFocusChanged: async (handler: (event: { payload: boolean }) => void): Promise<UnlistenFn> => {
    const focus = on('focus', () => handler({ payload: true }));
    const blur = on('blur', () => handler({ payload: false }));
    return () => { focus(); blur(); };
  },
};

export function getCurrentWindow() {
  return current;
}
