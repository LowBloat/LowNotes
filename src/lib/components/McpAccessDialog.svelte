<script lang="ts">
  import { Plug } from 'lucide-svelte';
  import { mcpStatus, setMcpAccess } from '$lib/api';
  import { appAlert } from '$lib/dialogs.svelte';
  import { t, trError } from '$lib/i18n';
  import { mcpAppName } from '$lib/mcp-config';
  import { dismissibleModal } from '$lib/modal-dismiss';
  import type { McpAccess, McpClient, VaultConfig } from '$lib/types';

  let { client, vault, onAnswer } = $props<{
    client: McpClient;
    vault: VaultConfig | null;
    onAnswer: () => void;
  }>();

  const choices = [
    { access: 'read', label: 'mcp.accessRead', hint: 'mcp.accessReadHint' },
    { access: 'brain', label: 'mcp.accessBrain', hint: 'mcp.accessBrainHint' },
    { access: 'all', label: 'mcp.accessAll', hint: 'mcp.accessAllHint' },
  ] as const;
  let chosen = $state<McpAccess>('read');
  let touched = false;
  let answering = $state(false);
  const name = $derived(mcpAppName(client) || $t('mcp.unnamedApp'));

  // Whoever has a brain connects an app to use it.
  mcpStatus().then((status) => { if (status.brain && !touched) chosen = 'brain'; }).catch(() => {});

  /** Without access the question is only put off. */
  async function answer(access: McpAccess | '') {
    if (answering) return;
    answering = true;
    try {
      await setMcpAccess(client, access, vault?.id);
      onAnswer();
    } catch (error) {
      void appAlert(trError(String(error)));
    } finally {
      answering = false;
    }
  }
</script>

<div use:dismissibleModal={() => void answer('')} class="fixed inset-0 bg-black/80 z-50 flex items-center justify-center p-4 select-none" role="presentation">
  <div class="mcp-access" role="dialog" aria-modal="true" aria-labelledby="mcp-access-title" tabindex="-1">
    <div class="mcp-access-head">
      <Plug size={24} />
      <div>
        <h3 id="mcp-access-title">{$t('mcp.askTitle', { app: name })}</h3>
        {#if client.name && client.name !== name}<small>{client.name}</small>{/if}
      </div>
    </div>
    <p>{vault ? $t('mcp.askVault', { vault: vault.name }) : $t('mcp.askNoVault')}</p>
    <div class="mcp-access-choices" role="radiogroup" aria-labelledby="mcp-access-title">
      {#each choices as choice (choice.access)}
        <label class:chosen={chosen === choice.access}>
          <input type="radio" name="mcp-access" value={choice.access} bind:group={chosen} onchange={() => (touched = true)} />
          <span><strong>{$t(choice.label)}</strong><small>{$t(choice.hint)}</small></span>
        </label>
      {/each}
    </div>
    <p class="mcp-access-note">{$t('mcp.askNote')}</p>
    <div class="mcp-access-actions">
      <button class="deny" onclick={() => void answer('denied')} disabled={answering}>{$t('mcp.deny')}</button>
      <button class="allow" onclick={() => void answer(chosen)} disabled={answering}>{$t('mcp.allow')}</button>
    </div>
  </div>
</div>

<style>
  .mcp-access { display: flex; flex-direction: column; gap: 14px; width: 100%; max-width: 460px; max-height: 100%; overflow-y: auto; padding: 24px; background: var(--bg-card); border: 2px solid var(--accent); }
  .mcp-access-head { display: flex; align-items: center; gap: 12px; }
  .mcp-access-head :global(svg) { flex: none; color: var(--accent-light); }
  h3 { font-size: 14px; font-weight: 700; color: var(--text-main); overflow-wrap: anywhere; }
  .mcp-access-head small { font-family: var(--font-mono); overflow-wrap: anywhere; }
  small { display: block; font-size: 11px; line-height: 1.5; color: var(--text-dim); }
  p { font-size: 12px; line-height: 1.6; color: var(--text-muted); }
  .mcp-access-choices { display: flex; flex-direction: column; gap: 8px; }
  label { display: flex; align-items: flex-start; gap: 10px; padding: 10px 12px; border: 1px solid var(--border); background: var(--bg-main); cursor: pointer; }
  label.chosen { border-color: var(--accent); background: var(--bg-active); }
  label input { margin-top: 2px; accent-color: var(--accent); }
  label strong { display: block; font-size: 12px; color: var(--text-main); }
  .mcp-access-note { font-size: 11px; color: var(--text-dim); }
  .mcp-access-actions { display: flex; justify-content: flex-end; gap: 10px; }
  .mcp-access-actions button { padding: 8px 16px; font-size: 12px; font-weight: 600; border: 1px solid var(--border); color: var(--text-main); }
  .mcp-access-actions .allow { background: var(--accent); border-color: var(--accent); color: var(--accent-contrast); }
  .mcp-access-actions .allow:hover { background: var(--accent-hover); }
  .mcp-access-actions .deny:hover { background: var(--bg-active); }
</style>
