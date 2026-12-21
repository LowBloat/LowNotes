// Replaces @tauri-apps/plugin-dialog: only the vault folder picker is used.
import { invoke } from './core';

export interface OpenDialogOptions {
  directory?: boolean;
  multiple?: boolean;
  title?: string;
}

export async function open(options: OpenDialogOptions = {}): Promise<string | string[] | null> {
  if (!options.directory) throw 'not ported';
  return (await invoke<string | null>('dialog_pick_folder', { title: options.title ?? '' })) ?? null;
}
