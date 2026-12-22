// Replaces @tauri-apps/plugin-opener.
import { invoke } from './core';

export async function openUrl(url: string | URL): Promise<void> {
  await invoke('open_url', { url: String(url) });
}
