// Replaces @tauri-apps/plugin-updater: the backend finds, downloads, verifies and
// installs the update (internal/updates).
import { invoke } from './core';
import { listen } from './event';

export type DownloadEvent =
  | { event: 'Started'; data: { contentLength?: number } }
  | { event: 'Progress'; data: { chunkLength: number } }
  | { event: 'Finished' };

export interface CheckOptions {
  target?: string;
  timeout?: number;
}

export class Update {
  constructor(private readonly id: number, readonly version: string, readonly body?: string) {}

  async download(onEvent?: (event: DownloadEvent) => void, options: { timeout?: number } = {}): Promise<void> {
    let received = 0;
    const stop = await listen<{ id: number; received: number; total: number }>('update:progress', ({ payload }) => {
      if (payload.id !== this.id) return;
      if (payload.received === 0) onEvent?.({ event: 'Started', data: { contentLength: payload.total || undefined } });
      else onEvent?.({ event: 'Progress', data: { chunkLength: payload.received - received } });
      received = payload.received;
    });
    try {
      await invoke('update_download', { id: this.id, timeout: options.timeout ?? 0 });
    } finally {
      stop();
    }
    onEvent?.({ event: 'Finished' });
  }

  /** On Windows LowNotes ends here, and its installer opens the new version. */
  async install(): Promise<void> {
    if (await invoke<boolean>('update_install', { id: this.id })) await new Promise(() => {});
  }

  async downloadAndInstall(onEvent?: (event: DownloadEvent) => void): Promise<void> {
    await this.download(onEvent);
    await this.install();
  }

  async close(): Promise<void> {
    await invoke('update_close', { id: this.id });
  }
}

export async function check(options: CheckOptions = {}): Promise<Update | null> {
  // The backend knows the target: it is the one of the update policy.
  const found = await invoke<{ id: number; version: string; body: string } | null>('update_check', { timeout: options.timeout ?? 0 });
  return found ? new Update(found.id, found.version, found.body) : null;
}
