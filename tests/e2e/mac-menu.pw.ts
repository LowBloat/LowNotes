import { expect, test } from '@playwright/test';
import { openVault } from './native-fixture';

interface Entry { id?: string; label?: string; role?: string; shortcut?: string; disabled?: boolean; checked?: boolean; entries?: Entry[] }

test('on macOS the menus go to the menu bar and act on the page', async ({ page }) => {
  await page.addInitScript(() => Object.defineProperty(navigator, 'platform', { get: () => 'MacIntel' }));
  const fixture = await openVault(page);
  try {
    const bar = (): Entry[] => fixture.calls.filter((call) => call.command === 'set_menu_bar').at(-1)?.args.menus ?? [];
    const choose = (label: string) => fixture.emit('app:menu', entry(label)!.id as never);
    const entry = (label: string) => bar().flatMap((menu) => menu.entries ?? []).find((item) => item.label === label);
    await expect(page.locator('header.mac')).toBeVisible();
    await expect(page.getByRole('menubar')).toHaveCount(0);
    await expect.poll(() => entry('Find in note')?.disabled).toBe(false);
    expect(bar().map((menu) => menu.label)).toEqual(['LowNotes', 'File', 'Edit', 'View', 'Help', 'Window']);
    expect(bar()[0].entries?.map((item) => item.role ?? item.label)).toEqual(
      ['About LowNotes', 'Separator', 'Settings', 'Separator', 'Services', 'Separator', 'Hide', 'HideOthers', 'ShowAll', 'Separator', 'Quit']);
    expect(entry('New Note')?.shortcut).toBe('CmdOrCtrl+N');
    expect(entry('Copy')).toEqual({ role: 'Copy', label: 'Copy' });
    expect(entry('Split')?.checked).toBe(true);

    await choose('Preview');
    await expect.poll(() => [entry('Preview')?.checked, entry('Split')?.checked]).toEqual([true, false]);
    await choose('Settings');
    await expect.poll(() => entry('New Note')?.disabled).toBe(true);
    expect(fixture.errors).toEqual([]);
  } finally { fixture.destroy(); }
});
