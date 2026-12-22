// Replaces @tauri-apps/api/webview: zoom goes to the WebView2 zoom factor.
import { Window } from '@wailsio/runtime';

export function getCurrentWebview() {
  return { setZoom: async (factor: number) => { await Window.SetZoom(factor); } };
}
