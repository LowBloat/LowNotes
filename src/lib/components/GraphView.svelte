<script lang="ts">
  import { ArrowLeft, Link2Off, Minus, Plus, Scan } from 'lucide-svelte';
  import { onMount } from 'svelte';
  import { linksGet, linksApply } from '../api';
  import { GraphCanvas } from '../graph-canvas';
  import type { Point } from '../graph-layout';
  import type { LinkEdge, VaultItem } from '../types';
  import { t, trError } from '$lib/i18n';
  import { appAlert } from '../dialogs.svelte';

  let { items, vaultId, onClose, onOpenNote } = $props<{
    items: VaultItem[];
    vaultId: string;
    onClose: () => void;
    onOpenNote: (path: string) => void;
  }>();

  let links = $state<LinkEdge[] | null>(null);
  let pins: Record<string, Point> = {};
  let selectedPath = $state<string | null>(null);
  let searchQuery = $state('');
  let linkMode = $state(false);
  let linkSource = $state<string | null>(null);
  let zoom = $state(100);
  let canvas = $state<HTMLCanvasElement | null>(null);
  let map = $state.raw<GraphCanvas | null>(null);
  const storageKey = $derived(`lownotes:graph-places:${vaultId}`);

  const notes = $derived<VaultItem[]>(items.filter((item: VaultItem) => !item.is_dir));
  const selected = $derived(notes.find((note: VaultItem) => note.path === selectedPath) ?? null);
  // Two notes that link to each other are one line in the map, and here.
  const pairs = $derived(new Set((links ?? []).map((link) => JSON.stringify([link.source, link.target].sort()))));
  const selectedLinks = $derived.by(() => {
    const found = new Map<string, LinkEdge[]>();
    for (const link of links ?? []) {
      const path = link.source === selectedPath ? link.target : link.target === selectedPath ? link.source : null;
      if (path) found.set(path, [...(found.get(path) ?? []), link]);
    }
    return [...found].map(([path, edges]) => ({ path, edges }));
  });
  const searchResults = $derived.by(() => {
    const query = searchQuery.trim().toLocaleLowerCase();
    return query ? notes.filter((note: VaultItem) => `${note.title} ${note.name} ${note.path}`.toLocaleLowerCase().includes(query)) : null;
  });

  onMount(() => {
    // Places are from a map with other measures: the one before v6 is not read.
    try {
      const saved = JSON.parse(localStorage.getItem(storageKey) ?? '{}') as Record<string, Point>;
      pins = Object.fromEntries(Object.entries(saved).filter(([, point]) =>
        point && Number.isFinite(point.x) && Number.isFinite(point.y)
      ));
    } catch {
      pins = {};
    }
  });

  $effect(() => {
    items;
    void loadLinks();
  });

  $effect(() => {
    if (!canvas) return;
    const drawn = new GraphCanvas(canvas, {
      onSelect: choose,
      onOpen: (path) => onOpenNote(path),
      onZoom: (percent) => { zoom = percent; },
      onMoved: (path, point) => {
        pins = { ...pins, [path]: point };
        localStorage.setItem(storageKey, JSON.stringify(pins));
      },
    });
    map = drawn;
    return () => { map = null; drawn.destroy(); };
  });
  // The links come after the notes: drawing without them would move everything twice.
  $effect(() => { if (map && links) map.update(notes, links, pins); });
  $effect(() => { map?.select(selectedPath); });
  $effect(() => { map?.search(searchResults && new Set(searchResults.map((note) => note.path))); });
  $effect(() => { map?.link(linkMode, linkSource); });

  async function loadLinks() {
    try {
      links = await linksGet();
    } catch (error) {
      links ??= [];
      console.error('Failed to load graph links:', error);
    }
  }

  function rearrange() {
    pins = {};
    localStorage.removeItem(storageKey);
    map?.rearrange(notes, links ?? [], pins);
  }

  function focusNote(path: string) {
    selectedPath = path;
    searchQuery = '';
    map?.show(path);
  }

  function choose(path: string | null) {
    if (!linkMode) { selectedPath = path; return; }
    if (!path) { linkMode = false; linkSource = null; return; }
    if (!linkSource) { linkSource = path; return; }
    if (linkSource !== path) void addLink(linkSource, path);
  }

  async function addLink(source: string, target: string) {
    try {
      await linksApply([{ source, target, action: 'add' }]);
      await loadLinks();
      selectedPath = source;
    } catch (error) {
      void appAlert(trError(String(error)));
    } finally {
      linkMode = false;
      linkSource = null;
    }
  }

  const drawn = (edge: LinkEdge) => edge.origin !== 'wikilink';

  async function removeLinks(edges: LinkEdge[]) {
    try {
      await linksApply(edges.map(({ source, target }) => ({ source, target, action: 'remove' })));
      await loadLinks();
    } catch (error) {
      void appAlert(trError(String(error)));
    }
  }

  function folderOf(path: string): string { return path.split('/').slice(0, -1).join(' / '); }

  function titleFor(path: string): string {
    const note = notes.find((item: VaultItem) => item.path === path);
    return note ? note.title || note.name : path;
  }
</script>

<section class="flex flex-col h-full min-h-0 w-full bg-[var(--bg-main)]" aria-label={$t('graph.title')}>
  <header class="app-topbar flex items-center gap-3 px-4 border-b border-[var(--border)] bg-[var(--bg-sidebar)] select-none">
    <button onclick={onClose} class="graph-button" title={$t('graph.back')} aria-label={$t('graph.back')}><ArrowLeft size={16} /></button>
    <div class="min-w-0 mr-auto">
      <h2 class="font-semibold text-sm text-[var(--text-main)]">{$t('graph.title')}</h2>
      <p class="text-[10px] text-[var(--text-dim)]">{$t('graph.notes', { count: notes.length })} · {$t('graph.links', { count: pairs.size })}</p>
    </div>
    <button
      onclick={() => { linkMode = !linkMode; linkSource = null; }}
      class="graph-button text-xs {linkMode ? 'graph-button-active' : ''}"
      aria-pressed={linkMode}
    >{$t('graph.startLink')}</button>
    <button onclick={rearrange} class="graph-button text-xs" title={$t('graph.resetPositions')}>{$t('graph.resetPositions')}</button>
  </header>

  <div class="flex-1 flex min-h-0 overflow-hidden">
    <div class="graph-area relative flex-1 min-w-0 overflow-hidden">
      <div class="absolute top-4 left-4 z-10 w-60 max-w-[calc(100%-2rem)]">
        <input
          bind:value={searchQuery}
          aria-label={$t('graph.search')}
          placeholder={$t('graph.search')}
          class="w-full bg-[var(--bg-card)] border border-[var(--border)] rounded-md px-3 py-2 text-xs text-[var(--text-main)] placeholder:text-[var(--text-dim)] focus:outline-none focus:border-[var(--accent)] shadow-sm"
        />
        {#if searchResults}
          <div class="mt-1 border border-[var(--border)] bg-[var(--bg-card)] shadow-lg max-h-64 overflow-y-auto" role="status">
            {#each searchResults.slice(0, 8) as result (result.path)}
              <button onclick={() => focusNote(result.path)} class="block w-full text-left px-3 py-2 hover:bg-[var(--bg-hover)] focus-visible:bg-[var(--bg-hover)]">
                <span class="block text-xs truncate text-[var(--text-main)]">{result.title || result.name}</span>
                {#if folderOf(result.path)}<span class="block text-[10px] truncate text-[var(--text-dim)]">{folderOf(result.path)}</span>{/if}
              </button>
            {:else}
              <p class="px-3 py-2 text-xs text-[var(--text-dim)]">{$t('graph.notFound')}</p>
            {/each}
          </div>
        {/if}
      </div>

      {#if linkMode}
        <div class="absolute top-4 left-1/2 -translate-x-1/2 z-10 px-3 py-1.5 rounded-full bg-[var(--bg-card)] border border-[var(--accent)] text-xs text-[var(--accent-light)] shadow">
          {linkSource ? $t('graph.linkMode') : $t('graph.chooseSource')}
        </div>
      {/if}

      {#if notes.length === 0}
        <div class="absolute inset-0 flex items-center justify-center p-8 text-sm text-[var(--text-dim)] text-center">{$t('graph.empty')}</div>
      {:else}
        <!-- Without a pointer: search a note, then follow the links in the panel. -->
        <!-- svelte-ignore a11y_no_noninteractive_tabindex, a11y_no_interactive_element_to_noninteractive_role -->
        <canvas
          bind:this={canvas}
          class="graph-canvas block w-full h-full touch-none select-none"
          tabindex="0"
          role="img"
          aria-label={$t('graph.title')}
        ></canvas>
      {/if}

      <div class="absolute bottom-4 right-4 z-10 flex items-center gap-1 rounded-lg border border-[var(--border)] bg-[var(--bg-card)] p-1 shadow">
        <button class="graph-button" onclick={() => map?.zoom(1.25)} title={$t('graph.zoomIn')} aria-label={$t('graph.zoomIn')}><Plus size={16} /></button>
        <span class="text-[11px] text-[var(--text-muted)] tabular-nums min-w-10 text-center">{zoom}%</span>
        <button class="graph-button" onclick={() => map?.zoom(0.8)} title={$t('graph.zoomOut')} aria-label={$t('graph.zoomOut')}><Minus size={16} /></button>
        <button class="graph-button" onclick={() => map?.showAll()} title={$t('graph.resetView')} aria-label={$t('graph.resetView')}><Scan size={16} /></button>
      </div>
      <p class="absolute bottom-4 left-4 z-10 max-w-[55%] text-[11px] text-[var(--text-dim)] bg-[var(--bg-main)] px-1 pointer-events-none">{$t('graph.hint')}</p>
    </div>

    {#if selected}
      <aside class="w-64 shrink-0 border-l border-[var(--border)] bg-[var(--bg-sidebar)] flex flex-col overflow-y-auto p-4 gap-4">
        <div>
          <h3 class="text-sm font-semibold text-[var(--text-main)] break-words">{selected.title || selected.name}</h3>
          <p class="text-xs text-[var(--text-dim)] break-all mt-1">{selected.path}</p>
        </div>
        <button onclick={() => onOpenNote(selected.path)} class="px-3 py-1.5 text-xs rounded-md border border-[var(--accent)] bg-[var(--bg-active)] text-[var(--accent-light)] font-medium self-start">{$t('graph.open')}</button>
        <div class="flex flex-col gap-2">
          <p class="text-xs font-medium text-[var(--text-muted)]">{$t('graph.linksOf', { note: selected.title || selected.name })}</p>
          {#if selectedLinks.length === 0}
            <p class="text-xs text-[var(--text-dim)]">{$t('graph.noLinksNote')}</p>
          {:else}
            {#each selectedLinks as { path, edges } (path)}
              <div class="flex items-center justify-between gap-2 px-2 py-1.5 rounded-md bg-[var(--bg-card)] border border-[var(--border)]">
                <button onclick={() => focusNote(path)} title={path} class="min-w-0 flex-1 flex text-left hover:underline focus-visible:underline"><span class="text-xs text-[var(--text-main)] truncate">{titleFor(path)}</span></button>
                <!-- A link written in a note goes away there. -->
                {#if edges.some(drawn)}<button onclick={() => void removeLinks(edges.filter(drawn))} class="inline-flex items-center justify-center text-[10px] text-[var(--text-dim)] hover:text-[var(--danger)]" title={$t('graph.unlink')} aria-label={$t('graph.unlink')}><Link2Off size={14} /></button>{/if}
              </div>
            {/each}
          {/if}
        </div>
      </aside>
    {/if}
  </div>
</section>

<style>
  .graph-area { background-color: var(--bg-main); }
  .graph-canvas:focus-visible { outline: 2px solid var(--accent-light); outline-offset: -2px; }
  .graph-button { display: inline-flex; align-items: center; justify-content: center; min-width: 28px; min-height: 28px; padding: 0 7px; border-radius: 0; color: var(--text-muted); }
  .graph-button:hover, .graph-button:focus-visible { background: var(--bg-hover); color: var(--text-main); outline: none; }
  .graph-button-active { background: var(--bg-active); color: var(--accent-light); }
</style>
