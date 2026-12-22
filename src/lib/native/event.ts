// Replaces @tauri-apps/api/event: backend events arrive as Wails custom events.
import { Events } from '@wailsio/runtime';

export type UnlistenFn = () => void;
export type EventCallback<T> = (event: { event: string; id: number; payload: T }) => void;

export async function listen<T>(event: string, handler: EventCallback<T>): Promise<UnlistenFn> {
  return Events.On(event, (message: { data: unknown }) => {
    handler({ event, id: 0, payload: message.data as T });
  });
}
