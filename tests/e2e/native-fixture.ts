import { expect, type Page } from '@playwright/test';
import * as Y from 'yjs';
import { createHash } from 'node:crypto';
import type { LinkEdge, VaultItem } from '../../src/lib/types';

// From @wailsio/runtime: objects and the window methods the interface uses.
const WINDOW = 6;
const WINDOW_METHODS: Record<number, string> = { 2: 'close', 14: 'isMaximised', 17: 'minimise', 35: 'setZoom', 39: 'toggleMaximise' };

/** Exercise the real frontend and IPC arguments against an isolated native adapter.
 * Native persistence/protocol behavior is covered by the Go tests.
 */
export async function openVault(page: Page, options: {
  source?: string; theme?: 'light' | 'dark'; palette?: string;
  credentialError?: string;
  notices?: Array<{ path: string; recovered: boolean }>;
  notePath?: string; otherNotes?: VaultItem[];
  extraVaults?: Array<{ id: string; name: string; path: string; peers: never[]; missing?: boolean }>;
  /** Sidebar folders the settings file remembers as collapsed. */
  collapsedFolders?: string[];
  history?: { versionContent?: string; comparison?: { path: string; content: string }; trashContent?: string; folderTrash?: boolean };
  /** An update offered by the native updater when the app starts. */
  update?: { version: string; body: string };
  links?: LinkEdge[];
  /** AI apps that connected before the window was there. */
  mcpAsking?: Array<{ name: string; title: string; access: string }>;
  /** Whether the platform offers "Open with LowNotes". */
  contextMenu?: boolean;
} = {}) {
  const source = options.source ?? '# Search\n\n[Title](https://visible.example)\n\n**hello** world\n\n- [ ] needle task\n\n'
    + Array.from({ length: 12 }, (_, i) => `## Section ${i + 1}\n\n${'Long filler text for scrolling. '.repeat(8)}\n\nneedle checkpoint ${i + 1}\n\n`).join('') + 'needles plural';
  const doc = new Y.Doc();
  const text = doc.getText('content');
  text.insert(0, source);
  const errors: string[] = [];
  const openedUrls: string[] = [];
  const saves: Array<Record<string, any>> = [];
  const reads: string[] = [];
  const historyActions: Array<{ command: string; args: Record<string, any> }> = [];
  let deleted = false;
  let brain = false;
  let asking = options.mcpAsking ?? [];
  let links = options.links ?? [];
  const recovered: string[] = [];
  const forgotten: string[] = [];
  const calls: Array<{ command: string; args: Record<string, any> }> = [];
  let notices = options.notices ?? [];
  let openRequest: { vault_path: string; note_path: string | null; known_vault: boolean } | null = null;
  let history = { version: 1, activeConversationId: null, conversations: [], memory: '' };
  const vault = { id: 'fixture', name: 'Test vault', path: 'fixture', peers: [], collapsed_folders: options.collapsedFolders ?? [] };
  const notePath = options.notePath ?? 'Lista.md';
  const item = { path: notePath, name: 'Lista', title: 'Lista', is_dir: false, size: source.length, modified_ms: 1 };
  const items = [item, ...(options.otherNotes ?? [])];
  const documents = new Map<string, Y.Doc>([[notePath, doc]]);
  if (options.history?.comparison) {
    const comparison = options.history.comparison;
    const extra = new Y.Doc(); extra.getText('content').insert(0, comparison.content); documents.set(comparison.path, extra);
    items.push({ path: comparison.path, name: comparison.path, title: comparison.path, is_dir: false, size: comparison.content.length, modified_ms: 1 });
  }
  const version = { id: '1'.repeat(64), note_id: 'fixture-note-id', path: notePath, created_ms: 1791396352000,
    hash: 'a'.repeat(64), characters: options.history?.versionContent?.length ?? 0 };
  let trash = options.history?.trashContent !== undefined ? [{ record_id: '2'.repeat(64), note_id: '3'.repeat(64),
    path: options.history.folderTrash ? 'removed-folder' : 'removed.md', is_dir: options.history.folderTrash ?? false, deleted_ms: 1791396352000, items: options.history.folderTrash ? 3 : 1 }] : [];
  let retention = { versions_days: null as number | null, trash_days: null as number | null };
  const fingerprint = () => createHash('sha256').update(text.toString()).digest('hex');
  const settings = {
    credential_error: options.credentialError ?? '',
    device_name: 'Test device', theme: options.theme ?? 'light',
    theme_palettes: { active_palette_id: options.palette ?? 'lownotes', custom_palettes: [] },
    view_mode: 'split', line_wrapping: true, language: 'en-US', update_check: options.update !== undefined, close_to_tray: true, context_menu: false,
    skipped_version: '', active_vault_id: vault.id as string | null, vaults: [vault, ...(options.extraVaults ?? [])] as Array<Record<string, any>>, has_seen_welcome: true,
    ai: { active_provider_id: 'ollama', providers: [{ id: 'ollama', name: 'Ollama', base_url: 'http://localhost:11434/v1', selected_model: 'fixture', api_key: '', is_custom: false }], auto_link_notes: false },
    web_search: { sources: [] }, image_upload: { provider: 'local', imgur_client_id: '', local_default_applied: true },
    mcp: { enabled: false, vault_ids: [] as string[], clients: [] as { name: string; title: string; access: string }[] },
  };
  page.on('pageerror', error => errors.push(error.message));
  const emit = (event: string, payload: Record<string, unknown> | unknown[]) => page.evaluate(({ event, payload }) => {
    (window as typeof window & Record<string, any>)._wails.dispatchWailsEvent({ name: event, data: payload });
  }, { event, payload });
  const invoke = async (command: string, args: Record<string, any>): Promise<unknown> => {
    calls.push({ command, args });
    if (command.startsWith('history_')) historyActions.push({ command, args });
    switch (command) {
      case 'get_app_state': return { settings, active_vault: vault, items, pair_info: null };
      case 'list_notes': return items;
      case 'select_vault': {
        let target = settings.vaults.find((entry) => entry.path === args.pathStr);
        if (!target) settings.vaults.push(target = { id: `vault-${settings.vaults.length}`, name: args.pathStr, path: args.pathStr, peers: [] });
        settings.active_vault_id = target.id;
        return { settings, active_vault: target, items, pair_info: null };
      }
      case 'take_open_request': { const result = openRequest; openRequest = null; return result; }
      case 'context_menu_supported': return options.contextMenu ?? false;
      case 'save_context_menu': settings.context_menu = args.enabled; return null;
      case 'mcp_status': return { brain, asking, running: settings.mcp.enabled, requests: settings.mcp.enabled ? 2 : 0,
        bridge_path: String.raw`C:\Program Files\LowNotes\lownotes-mcp.exe`, bridge_path_temporary: false };
      case 'save_mcp_settings': settings.mcp = { ...settings.mcp, enabled: args.enabled, vault_ids: args.vaultIds }; return null;
      case 'mcp_create_brain': brain = true; settings.mcp = { ...settings.mcp, enabled: true, vault_ids: [args.vaultId] }; return null;
      case 'mcp_set_access': {
        const clients = settings.mcp.clients.filter(client => client.name !== args.name);
        if (args.access) clients.push({ name: args.name, title: args.title, access: args.access });
        settings.mcp = { ...settings.mcp, clients, vault_ids: args.vaultId && !['', 'denied'].includes(args.access) ? [args.vaultId] : settings.mcp.vault_ids };
        asking = asking.filter(client => client.name !== args.name);
        await emit('mcp:asking', asking); return null;
      }
      case 'duplicate_note': {
        const created = /\.(?:md|markdown)$/.test(args.newPath) ? args.newPath : `${args.newPath}.md`;
        const copy = new Y.Doc(); copy.getText('content').insert(0, (documents.get(args.path) ?? doc).getText('content').toString());
        documents.set(created, copy);
        items.push({ path: created, name: created, title: created.replace(/\.md$/, ''), is_dir: false, size: 1, modified_ms: 1 });
        return created;
      }
      case 'forget_vault': {
        forgotten.push(args.vaultId);
        settings.vaults = settings.vaults.filter((entry) => entry.id !== args.vaultId);
        if (settings.active_vault_id === args.vaultId) settings.active_vault_id = settings.vaults[0]?.id ?? null;
        const active = settings.vaults.find((entry) => entry.id === settings.active_vault_id) ?? null;
        return { settings, active_vault: active, items: active ? items : [], pair_info: null };
      }
      case 'read_note': {
        reads.push(args.path); const selected = documents.get(args.path) ?? doc;
        return { content: selected.getText('content').toString(), crdt_update_base64: Buffer.from(Y.encodeStateAsUpdate(selected)).toString('base64url'), note_id: 'fixture-note-id' };
      }
      case 'history_list': return {
        note: args.path === notePath ? { note_id: 'fixture-note-id', path: notePath, content: text.toString(), hash: fingerprint() } : null,
        versions: args.path === notePath && options.history?.versionContent !== undefined ? [version] : [], trash, retention,
      };
      case 'history_version': return { summary: version, content: options.history?.versionContent ?? '' };
      case 'history_apply': {
        if (args.expectedHash !== fingerprint()) throw 'history.noteChanged';
        const replacement = args.versionId ? options.history?.versionContent ?? '' : args.content;
        doc.transact(() => { text.delete(0, text.length); text.insert(0, replacement); });
        await emit('p2p:crdt-update', { type: 'RemoteCrdtUpdate', note_path: notePath, update: Array.from(Y.encodeStateAsUpdate(doc)), vault_id: 'fixture' });
        return notePath;
      }
      case 'history_trash_read': return options.history?.trashContent ?? '';
      case 'history_trash_restore': {
        const entry = trash[0]; if (!entry) throw 'history.unavailable';
        trash = [];
        const restored = entry.is_dir ? 'restored-folder' : 'removed (restored).md';
        if (!entry.is_dir) {
          const extra = new Y.Doc(); extra.getText('content').insert(0, options.history?.trashContent ?? ''); documents.set(restored, extra);
        }
        items.push({ path: restored, name: restored, title: restored, is_dir: entry.is_dir, size: 1, modified_ms: 1 });
        return { path: restored, is_dir: entry.is_dir };
      }
      case 'history_retention_save': retention = args.policy; return null;
      case 'history_cleanup': return retention.versions_days || retention.trash_days
        ? { versions: 2, archives: 1, protected: 3 } : { versions: 0, archives: 0, protected: 0 };
      case 'crdt_apply_client_update': {
        saves.push(args);
        if (deleted) {
          if (!args.recoveryUpdate) throw 'errors.noteDeleted';
          const copy = new Y.Doc(); Y.applyUpdate(copy, Buffer.from(args.updateBase64, 'base64url'));
          recovered.push(copy.getText('content').toString()); copy.destroy();
        } else Y.applyUpdate(doc, Buffer.from(args.updateBase64, 'base64url'));
        return null;
      }
      case 'save_view_mode': settings.view_mode = args.viewMode; return null;
      case 'save_theme': settings.theme = args.theme; return null;
      case 'chat_history_get': return history;
      case 'chat_history_save': history = args.history; return null;
      case 'take_recovery_notices': { const result = notices; notices = []; return result; }
      case 'links_get': return links;
      case 'links_apply':
        for (const { source, target, action } of args.operations) {
          links = links.filter((edge) => edge.source !== source || edge.target !== target);
          if (action === 'add') links.push({ source, target, origin: args.origin ?? 'manual' });
        }
        return null;
      case 'retry_credentials': settings.credential_error = ''; return settings;
      case 'get_update_policy': return { channel: 'windows', can_install: true, updater_target: null };
      case 'update_check': return options.update ? { id: 1, ...options.update } : null;
      case 'bench_config': throw 'bench disabled';
      case 'export_choose_destination': return 'export-token';
      case 'open_url': openedUrls.push(args.url); return null;
      default: return null;
    }
  };
  // Every native call is one request of the Wails runtime: an object, one of
  // its methods and the arguments. Object 0 is the bound Go service.
  await page.route('**/wails/runtime', async (route) => {
    const { object, method, args } = route.request().postDataJSON();
    const answer = (value: unknown, status = 200) =>
      route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(value ?? null) });
    if (object === WINDOW) {
      calls.push({ command: `window:${WINDOW_METHODS[method] ?? method}`, args: args ?? {} });
      return answer(method === 14 ? false : null);
    }
    if (object !== 0) return answer(null);
    try {
      const [command, commandArgs] = args.args;
      await answer(await invoke(command, commandArgs));
    } catch (error) {
      await answer({ kind: 'RuntimeError', message: String(error) }, 422);
    }
  });
  await page.route('**/wails/custom.js', (route) => route.fulfill({ status: 404 }));
  await page.goto('/');
  await expect(page.locator('.cm-content')).toBeVisible();
  return {
    source, errors, openedUrls, saves, recovered, reads, historyActions, forgotten, calls, items,
    deleteWhileEditing() { deleted = true; },
    content: () => text.toString(),
    async remoteAppend(content: string) {
      await this.remoteEdit(() => text.insert(text.length, content));
    },
    /** Change the note as another device would and deliver the result. */
    async remoteEdit(change: (text: Y.Text) => void) {
      change(text);
      await emit('p2p:crdt-update', { type: 'RemoteCrdtUpdate', note_path: 'Lista.md', update: Array.from(Y.encodeStateAsUpdate(doc)) });
    },
    /** Launch LowNotes again with a folder or note, as "Open with LowNotes" does. */
    async requestOpen(request: { vault_path: string; note_path: string | null; known_vault: boolean }) {
      openRequest = request;
      await emit('app:open-request', {});
    },
    /** Deliver a native event to the page, as the Go side would. */
    emit,
    destroy() { doc.destroy(); },
  };
}
