import { test, expect } from '@playwright/test';
import { openVault } from './native-fixture';
import en from '../../src/lib/i18n/locales/en-US';

test('a failed export explains why in a dialog', async ({ page }) => {
  const vault = await openVault(page, { source: '# Export\n\n![x](nothing.png)\n' });
  try {
    await page.getByRole('button', { name: 'PDF', exact: true }).click();
    const dialog = page.getByRole('alertdialog');
    await expect(dialog).toContainText(en.export.imageFailed);
    expect(vault.calls.some(({ command }) => command === 'export_document')).toBe(false);
    await dialog.getByRole('button', { name: en.dialog.ok }).click();
    await expect(dialog).toHaveCount(0);
    await expect(page.getByRole('button', { name: 'PDF', exact: true })).toBeEnabled();
    expect(vault.errors).toEqual([]);
  } finally { vault.destroy(); }
});
