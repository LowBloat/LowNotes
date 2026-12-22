import { test, expect } from '@playwright/test';
import { openVault } from './native-fixture';

for (const reducedMotion of ['no-preference', 'reduce'] as const) {
  test(`Mermaid diagrams are not cropped (prefers-reduced-motion: ${reducedMotion})`, async ({ page }) => {
    await page.emulateMedia({ reducedMotion });
    const vault = await openVault(page, {
      source: '# Diagram\n\n```mermaid\nflowchart LR; A[First] --> B[Second] --> C[Third]\n```\n',
    });
    try {
      const svg = page.locator('article .mermaid-svg svg');
      await expect(svg.locator('.node')).toHaveCount(3);
      const outside = await svg.evaluate((element) => {
        const frame = element.getBoundingClientRect();
        return [...element.querySelectorAll('.node')].filter((node) => {
          const box = node.getBoundingClientRect();
          return box.left < frame.left - 1 || box.top < frame.top - 1 || box.right > frame.right + 1 || box.bottom > frame.bottom + 1;
        }).map((node) => node.textContent?.trim());
      });
      expect(outside).toEqual([]);
      expect(vault.errors).toEqual([]);
    } finally { vault.destroy(); }
  });
}
