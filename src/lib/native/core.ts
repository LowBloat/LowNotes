// Replaces @tauri-apps/api/core (aliased in vite.config.js) with the Wails v3 bridge.
// Every command goes to the single bound Go method main.Bridge.Invoke.
import { Call } from '@wailsio/runtime';
import './drag-region';

export type InvokeArgs = Record<string, unknown> | number[] | ArrayBuffer | Uint8Array;

export interface InvokeOptions {
  headers?: Record<string, string>;
}

export async function invoke<T>(cmd: string, args: InvokeArgs = {}, _options?: InvokeOptions): Promise<T> {
  if (args instanceof Uint8Array || args instanceof ArrayBuffer || Array.isArray(args)) {
    // Raw-body commands (clipboard image upload) are not ported.
    throw 'not ported';
  }
  try {
    return (await Call.ByName('main.Bridge.Invoke', cmd, args)) as T;
  } catch (error) {
    // The interface compares the plain strings the Rust commands returned.
    throw error instanceof Error ? error.message : String(error);
  }
}

/** Local images are served by a protocol that is not ported. */
export function convertFileSrc(filePath: string, protocol = 'asset'): string {
  return `/${protocol}/${encodeURI(filePath)}`;
}

export function isTauri(): boolean {
  return true;
}
