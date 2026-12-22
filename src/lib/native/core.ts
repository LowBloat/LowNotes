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
    return (await sendBytes(cmd, args, options?.headers ?? {})) as T;
  }
  if (cmd === 'load_export_image') return (await loadExportImage(args)) as T;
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

/** What is made of bytes goes to and from the backend as it is, not as JSON. */
async function post(path: string, query: Record<string, string>, failure: string, body?: BodyInit): Promise<Response> {
  let response: Response, reason = failure;
  try {
    response = await fetch(`${path}?${new URLSearchParams(query)}`, { method: 'POST', body });
    if (!response.ok) reason = (await response.text()) || failure;
  } catch {
    throw failure;
  }
  if (!response.ok) throw reason;
  return response;
}

async function sendBytes(cmd: string, bytes: number[] | ArrayBuffer | Uint8Array, headers: Record<string, string>): Promise<string> {
  const body = bytes instanceof ArrayBuffer ? bytes : new Uint8Array(bytes);
  const response = cmd === 'export_document'
    ? await post('/lownotes-export', { token: headers['x-export-token'] ?? '' }, 'export.invalidFile', body)
    : await post('/lownotes-image', { provider: headers['x-upload-provider'] ?? '', vault: headers['x-vault-id'] ?? '' }, 'errors.imageInvalid', body);
  return response.text();
}

async function loadExportImage(args: Record<string, unknown>): Promise<{ bytes: Uint8Array; mime_type: string }> {
  const query = { notePath: String(args.notePath ?? ''), src: String(args.src ?? '') };
  const response = await post('/lownotes-export/image', query, 'export.imageFailed');
  return { bytes: new Uint8Array(await response.arrayBuffer()), mime_type: response.headers.get('X-Image-Type') ?? '' };
}

export function isTauri(): boolean {
  return true;
}
