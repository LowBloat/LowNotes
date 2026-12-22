// Replaces @tauri-apps/plugin-process.
import { invoke } from './core';

export async function exit(_code = 0): Promise<void> {
  await invoke('app_exit');
}

export async function relaunch(): Promise<void> {
  await invoke('app_relaunch');
}
