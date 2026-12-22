import { test, expect } from '@playwright/test';
import { openVault } from './native-fixture';

test('turning on the MCP server shares the open vault and shows how to connect clients', async ({ page }) => {
  const fixture = await openVault(page);
  try {
    await page.getByRole('button', { name: 'Settings', exact: true }).click();
    await page.getByRole('button', { name: 'MCP server', exact: true }).click();
    const toggle = page.getByRole('checkbox', { name: /Turn on the MCP server/ });
    await expect(toggle).not.toBeChecked();
    await toggle.check();
    await expect.poll(() => fixture.calls.find(call => call.command === 'save_mcp_settings')?.args)
      .toEqual({ enabled: true, vaultIds: ['fixture'] });
    await expect(toggle).toBeChecked();
    await expect(page.getByRole('checkbox', { name: /Test vault/ })).toBeChecked();
    await expect(page.getByText('Running', { exact: true })).toBeVisible();
    await expect(page.getByText('2 requests since LowNotes started')).toBeVisible();

    const bridge = String.raw`C:\Program Files\LowNotes\lownotes-mcp.exe`;
    await expect(page.getByText(`claude mcp add --scope user lownotes -- "${bridge}"`)).toBeVisible();
    await expect(page.locator('.mcp-snippet pre').first()).toContainText(JSON.stringify(bridge));

    await page.getByRole('checkbox', { name: /Test vault/ }).uncheck();
    await expect.poll(() => fixture.calls.filter(call => call.command === 'save_mcp_settings').at(-1)?.args)
      .toEqual({ enabled: true, vaultIds: [] });

    await page.getByRole('button', { name: 'Regenerate token' }).click();
    await page.getByRole('dialog').getByRole('button', { name: 'Regenerate token' }).click();
    await expect.poll(() => fixture.calls.some(call => call.command === 'mcp_regenerate_token')).toBe(true);
    expect(fixture.errors).toEqual([]);
  } finally { fixture.destroy(); }
});

test('an AI app is let in from the window, one after the other', async ({ page }) => {
  const fixture = await openVault(page, { mcpAsking: [{ name: 'claude-code', title: '', access: '' }, { name: 'other', title: 'Other app', access: '' }] });
  const decisions = () => fixture.calls.filter(call => call.command === 'mcp_set_access').map(call => call.args);
  try {
    const dialog = page.getByRole('dialog');
    await expect(dialog.getByRole('heading', { name: 'Claude Code wants to use your notes' })).toBeVisible();
    await expect(dialog.getByText('in the vault “Test vault”')).toBeVisible();
    await expect(dialog.getByRole('radio', { name: /^Only read/ })).toBeChecked();
    await dialog.getByRole('radio', { name: /write in the AI brain/ }).check();
    await dialog.getByRole('button', { name: 'Allow', exact: true }).click();
    await expect(dialog.getByRole('heading', { name: 'Other app wants to use your notes' })).toBeVisible();
    await dialog.getByRole('button', { name: 'Refuse' }).click();
    await expect(dialog).toBeHidden();
    expect(decisions()).toEqual([
      { name: 'claude-code', title: '', access: 'brain', vaultId: 'fixture' },
      { name: 'other', title: 'Other app', access: 'denied', vaultId: 'fixture' },
    ]);

    // Escape only puts the question off.
    await fixture.emit('mcp:asking', [{ name: 'later', title: '', access: '' }]);
    await expect(dialog).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(dialog).toBeHidden();
    expect(decisions().at(-1)).toEqual({ name: 'later', title: '', access: '', vaultId: 'fixture' });

    // The settings show the decisions and change them.
    await page.getByRole('button', { name: 'Settings', exact: true }).click();
    await page.getByRole('button', { name: 'MCP server', exact: true }).click();
    await expect(page.getByRole('checkbox', { name: /Test vault/ })).toBeChecked(); // allowing the app shared it
    const access = page.getByRole('combobox', { name: 'What Claude Code may do' });
    await expect(access).toHaveValue('brain');
    await expect(page.getByRole('combobox', { name: 'What Other app may do' })).toHaveValue('denied');
    await access.selectOption('all');
    await expect.poll(() => decisions().at(-1)).toMatchObject({ name: 'claude-code', access: 'all' });
    await expect(access).toHaveValue('all');
    await page.getByRole('button', { name: 'Forget Claude Code: it has to ask again' }).click();
    await expect(access).toHaveCount(0);
    expect(fixture.errors).toEqual([]);
  } finally { fixture.destroy(); }
});

test('an AI brain is made in the open vault', async ({ page }) => {
  const fixture = await openVault(page);
  try {
    await page.getByRole('button', { name: 'Settings', exact: true }).click();
    await page.getByRole('button', { name: 'MCP server', exact: true }).click();
    await page.getByRole('button', { name: 'Create AI brain in “Test vault”' }).click();
    await expect(page.getByText('The AI brain of “Test vault” is ready')).toBeVisible();
    await expect(page.getByRole('checkbox', { name: /Turn on the MCP server/ })).toBeChecked();
    await expect(page.getByRole('checkbox', { name: /Test vault/ })).toBeChecked();
    await expect(page.getByText('call open_brain in LowNotes')).toBeVisible();
    const made = fixture.calls.find(call => call.command === 'mcp_create_brain')!.args;
    expect(made.vaultId).toBe('fixture');
    expect(made.guide).toMatch(/^# Guide\n\n/);
    expect(made.index).toContain('[[AI Brain/Guide|Guide]]');

    // An app that connects now is offered the brain.
    await fixture.emit('mcp:asking', [{ name: 'claude-ai', title: '', access: '' }]);
    await expect(page.getByRole('dialog').getByRole('radio', { name: /write in the AI brain/ })).toBeChecked();
    expect(fixture.errors).toEqual([]);
  } finally { fixture.destroy(); }
});
