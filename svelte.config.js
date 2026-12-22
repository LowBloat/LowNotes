// Tauri doesn't have a Node.js server to do proper SSR
// so we use adapter-static with a fallback to index.html to put the site in SPA mode
// See: https://svelte.dev/docs/kit/single-page-apps
// See: https://v2.tauri.app/start/frontend/sveltekit/ for more info
import adapter from "@sveltejs/adapter-static";
import { vitePreprocess } from "@sveltejs/vite-plugin-svelte";

/** @type {import('@sveltejs/kit').Config} */
const config = {
  preprocess: vitePreprocess(),
  kit: {
    adapter: adapter({
      fallback: "index.html",
    }),
    // In the page itself, with the hash of its inline script. Wails sets none.
    csp: {
      mode: "hash",
      directives: {
        "default-src": ["self"],
        "script-src": ["self"],
        "style-src": ["self", "unsafe-inline"],
        "img-src": ["self", "data:", "blob:", "https:"],
        "font-src": ["self", "data:"],
        "connect-src": ["self"],
        "media-src": ["self"],
        "object-src": ["none"],
        "frame-src": ["none"],
        "base-uri": ["self"],
        "form-action": ["none"],
      },
    },
    // v6 experiment: the interface keeps its @tauri-apps imports; these
    // modules implement them on the Wails v3 runtime (Go backend).
    alias: {
      "@tauri-apps/api/core": "src/lib/native/core.ts",
      "@tauri-apps/api/event": "src/lib/native/event.ts",
      "@tauri-apps/api/window": "src/lib/native/window.ts",
      "@tauri-apps/api/webview": "src/lib/native/webview.ts",
      "@tauri-apps/api/app": "src/lib/native/app.ts",
      "@tauri-apps/api/menu": "src/lib/native/menu.ts",
      "@tauri-apps/plugin-dialog": "src/lib/native/plugin-dialog.ts",
      "@tauri-apps/plugin-opener": "src/lib/native/plugin-opener.ts",
      "@tauri-apps/plugin-process": "src/lib/native/plugin-process.ts",
      "@tauri-apps/plugin-updater": "src/lib/native/plugin-updater.ts",
    },
  },
};

export default config;
