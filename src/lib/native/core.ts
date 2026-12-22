// Replaces @tauri-apps/api/core (aliased in vite.config.js) with the Wails v3 bridge.
// Every command goes to the single bound Go method main.Bridge.Invoke.
import { Call } from '@wailsio/runtime';
import './drag-region';

export type InvokeArgs = Record<string, unknown> | number[] | ArrayBuffer | Uint8Array;

export interface InvokeOptions {
  headers?: Record<string, string>;
}

export async function invoke<T>(cmd: string, args: InvokeArgs = {}, options?: InvokeOptions): Promise<T> {
  if (args instanceof Uint8Array || args instanceof ArrayBuffer || Array.isArray(args)) {
    return (await postImage(args, options)) as T;
  }
  try {
    return (await Call.ByName('main.Bridge.Invoke', cmd, args)) as T;
  } catch (error) {
    // The interface compares the plain strings the Rust commands returned.
    throw error instanceof Error ? error.message : String(error);
  }
}

/** Local images are served by the backend, on the address of the page. */
export function convertFileSrc(filePath: string, protocol = 'asset'): string {
  return `/${protocol}/${encodeURI(filePath)}`;
}

/** upload_clipboard_image, the only command that takes bytes. They go as they are, not as JSON. */
async function postImage(bytes: number[] | ArrayBuffer | Uint8Array, options?: InvokeOptions): Promise<string> {
  const query = new URLSearchParams({
    provider: options?.headers?.['x-upload-provider'] ?? '',
    vault: options?.headers?.['x-vault-id'] ?? '',
  });
  let response: Response, text: string;
  try {
    const body = bytes instanceof ArrayBuffer ? bytes : new Uint8Array(bytes);
    response = await fetch(`/lownotes-image?${query}`, { method: 'POST', body });
    text = await response.text();
  } catch {
    throw 'errors.imageInvalid';
  }
  if (!response.ok) throw text.startsWith('errors.') ? text : 'errors.imageInvalid';
  return text;
}

export function isTauri(): boolean {
  return true;
}
