import { test, expect } from '@playwright/test';
import { openVault } from './native-fixture';

test('a diagram fits its frame when the system asks for reduced motion', async ({ page }) => {
  await page.emulateMedia({ reducedMotion: 'reduce' });
  const vault = await openVault(page, { source: '# Diagram\n\n```mermaid\nflowchart LR\n  A[First] --> B[Second] --> C[Third]\n```\n' });
  try {
    await expect(page.locator('.mermaid-svg svg .node')).toHaveCount(3);
    const outside = await page.locator('.mermaid-svg svg').evaluate((svg) => {
      const frame = svg.getBoundingClientRect();
      return [...svg.querySelectorAll('.node')].map((node) => node.getBoundingClientRect())
        .filter((box) => box.left < frame.left || box.top < frame.top || box.right > frame.right || box.bottom > frame.bottom).length;
    });
    expect(outside).toBe(0);
  } finally { vault.destroy(); }
});

test('a document goes to the chosen file, and a failure can be read', async ({ page }) => {
  const sent: string[] = [];
  await page.route('**/lownotes-export?**', (route) => {
    sent.push(`${new URL(route.request().url()).searchParams.get('token')} ${route.request().postDataBuffer()?.subarray(0, 5).toString('latin1')}`);
    return route.fulfill({ status: 200, body: '' });
  });
  await page.route('**/lownotes-export/image?**', (route) => route.fulfill({ status: 400, body: 'export.imageFailed' }));
  const vault = await openVault(page, { source: '# Report\n\nText.\n' });
  try {
    await page.getByRole('button', { name: 'PDF', exact: true }).click();
    await expect(page.getByRole('status', { name: 'File exported' })).toBeVisible();
    await page.getByRole('button', { name: 'Word', exact: true }).click();
    await expect.poll(() => sent).toEqual(['export-token %PDF-', 'export-token PK\u0003\u0004\n']);

    await page.locator('.cm-content').focus();
    await page.keyboard.press('Control+End');
    await page.keyboard.insertText('\n![missing](nothing.png)\n');
    await page.getByRole('button', { name: 'PDF', exact: true }).click();
    await expect(page.getByRole('alertdialog')).toContainText('Could not load an image for export');
    expect(sent).toHaveLength(2);
  } finally { vault.destroy(); }
});
