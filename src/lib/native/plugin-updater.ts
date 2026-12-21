// Replaces @tauri-apps/plugin-updater: the in-app updater is not ported.
export type DownloadEvent =
  | { event: 'Started'; data: { contentLength?: number } }
  | { event: 'Progress'; data: { chunkLength: number } }
  | { event: 'Finished' };

export interface Update {
  version: string;
  body?: string;
  contentLength?: number;
  download(onEvent?: (event: DownloadEvent) => void, options?: { timeout?: number }): Promise<void>;
  install(): Promise<void>;
  downloadAndInstall(onEvent?: (event: DownloadEvent) => void): Promise<void>;
  close(): Promise<void>;
}

export interface CheckOptions {
  target?: string;
  timeout?: number;
}

export async function check(_options?: CheckOptions): Promise<Update | null> {
  return null;
}
