import { listen, type UnlistenFn } from '@tauri-apps/api/event';
import { mcpStatus } from '$lib/api';
import type { McpClient } from '$lib/types';

/** AI apps that connected and wait for the user to allow them. */
export function createMcpAccess() {
  const state = $state({ asking: [] as McpClient[] });
  let unlisten: UnlistenFn | undefined;

  async function start() {
    unlisten = await listen<McpClient[]>('mcp:asking', (event) => (state.asking = event.payload));
    try {
      state.asking = (await mcpStatus()).asking ?? [];
    } catch (error) {
      console.error('Failed to read which AI apps are waiting:', error);
    }
  }

  function stop() {
    unlisten?.();
  }

  return { state, start, stop };
}
