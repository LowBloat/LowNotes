import { test, expect } from '@playwright/test';
import { openVault } from './native-fixture';
import type { VaultItem } from '../../src/lib/types';

const note = (path: string, title: string): VaultItem => ({ path, name: title, title, is_dir: false, size: 1, modified_ms: 1 });
const otherNotes = [note('Sky/Moon.md', 'Moon'), note('Sky/Sun.md', 'Sun'), note('Kitchen/Bread.md', 'Bread'), note('Kitchen/Soup.md', 'Soup')];

test('the map finds a note, shows its links once and follows them', async ({ page }) => {
  const vault = await openVault(page, { otherNotes, links: [
    { source: 'Sky/Moon.md', target: 'Sky/Sun.md', origin: 'wikilink' },
    { source: 'Sky/Sun.md', target: 'Sky/Moon.md', origin: 'wikilink' },
    { source: 'Sky/Moon.md', target: 'Kitchen/Soup.md', origin: 'manual' },
  ] });
  try {
    await page.getByTitle('Open Link Map').click();
    await expect(page.getByRole('img', { name: 'Link Map' })).toBeVisible();
    await expect(page.getByText('5 notes · 2 links')).toBeVisible();
    await page.getByRole('textbox', { name: 'Find a note in the map...' }).fill('zzz');
    await expect(page.getByText('No notes found.')).toBeVisible();
    await page.getByRole('textbox', { name: 'Find a note in the map...' }).fill('moon');
    await page.getByRole('status').getByRole('button', { name: 'Moon Sky' }).click();

    const panel = page.locator('aside').filter({ hasText: 'Links of Moon' });
    await expect(panel.getByRole('button', { name: 'Sun' })).toHaveCount(1);
    // Only the link made in the map can be removed in it.
    await expect(panel.getByRole('button', { name: 'Remove link' })).toHaveCount(1);
    await panel.getByRole('button', { name: 'Remove link' }).click();
    await expect(panel.getByRole('button', { name: 'Soup' })).toHaveCount(0);
    expect(vault.calls.filter(({ command }) => command === 'links_apply').at(-1)!.args.operations)
      .toEqual([{ source: 'Sky/Moon.md', target: 'Kitchen/Soup.md', action: 'remove' }]);
    await panel.getByRole('button', { name: 'Sun' }).click();
    await expect(page.locator('aside').filter({ hasText: 'Links of Sun' })).toBeVisible();
    expect(vault.errors).toEqual([]);
  } finally { vault.destroy(); }
});

test('the map takes clicks, double clicks and new links on its notes', async ({ page }) => {
  const vault = await openVault(page, { otherNotes });
  try {
    await page.getByTitle('Open Link Map').click();
    const canvas = page.getByRole('img', { name: 'Link Map' });
    const search = page.getByRole('textbox', { name: 'Find a note in the map...' });
    // A note that was searched comes to the middle.
    const bring = async (title: string) => {
      await search.fill(title);
      await page.getByRole('status').getByRole('button', { name: title }).click();
      await expect(page.locator('aside').filter({ hasText: `Links of ${title}` })).toBeVisible();
      await page.waitForTimeout(900);
    };
    await bring('Moon');
    await canvas.press('Escape');
    await expect(page.locator('aside').filter({ hasText: 'Links of' })).toHaveCount(0);
    await page.waitForTimeout(100);
    await canvas.click();
    await expect(page.locator('aside').filter({ hasText: 'Links of Moon' })).toBeVisible();

    await page.getByRole('button', { name: 'Create link' }).click();
    await canvas.click();
    await expect(page.getByText('Link mode: click the target note')).toBeVisible();
    await bring('Bread');
    await canvas.click();
    await expect.poll(() => vault.calls.filter(({ command }) => command === 'links_apply').at(-1)?.args.operations)
      .toEqual([{ source: 'Sky/Moon.md', target: 'Kitchen/Bread.md', action: 'add' }]);

    await bring('Soup');
    await canvas.dblclick();
    await expect(canvas).toHaveCount(0);
    await expect.poll(() => vault.reads.at(-1)).toBe('Kitchen/Soup.md');
    expect(vault.errors).toEqual([]);
  } finally { vault.destroy(); }
});

test('what another program changes in the folder appears without opening it again', async ({ page }) => {
  const vault = await openVault(page);
  try {
    await expect(page.getByRole('button', { name: 'Comet' })).toHaveCount(0);
    vault.items.push(note('Comet.md', 'Comet'));
    await vault.emit('vault:changed', {});
    await expect(page.getByRole('button', { name: 'Comet' })).toBeVisible();
    expect(vault.errors).toEqual([]);
  } finally { vault.destroy(); }
});
