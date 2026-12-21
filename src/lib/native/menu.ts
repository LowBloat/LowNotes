// Replaces @tauri-apps/api/menu: the native macOS menu bar is not ported.
/* eslint-disable @typescript-eslint/no-explicit-any */
const notPorted = { new: async (..._args: any[]): Promise<any> => { throw 'not ported'; } };
export const Menu = notPorted;
export const Submenu = notPorted;
export const MenuItem = notPorted;
export const CheckMenuItem = notPorted;
export const PredefinedMenuItem = notPorted;
