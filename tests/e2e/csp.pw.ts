import { test, expect } from '@playwright/test';
import { openVault } from './native-fixture';

test('the app runs under the production CSP without violations', async ({ page }) => {
  await page.addInitScript(() => {
    (window as any).__cspViolations = [];
    document.addEventListener('securitypolicyviolation', (event) => {
      (window as any).__cspViolations.push(`${event.violatedDirective} ${event.blockedURI}`);
    });
  });
  const vault = await openVault(page, {
    source: '# CSP\n\n```mermaid\ngraph TD\n  A[Start] --> B{Choice}\n  B --> C[Done]\n```\n\n'
      + '```js\nconst answer = 42;\n```\n\n![remote](https://tracker.example/pixel.png)\n\n- [ ] task\n\n'
      + '```excalidraw\n{"elements": [{"id": "t", "type": "text", "x": 0, "y": 0, "text": "Hand-drawn", "originalText": "Hand-drawn", "fontSize": 20, "fontFamily": 5, "width": 110, "height": 25, "lineHeight": 1.25}]}\n```\n',
  });
  try {
    await expect(page.locator('.mermaid-svg svg')).toBeVisible();
    await expect(page.locator('.drawing-image img')).toBeVisible();
    await page.locator('article .drawing-block').click();
    await expect(page.locator('.excalidraw canvas.interactive')).toBeVisible();
    await page.getByRole('button', { name: 'Done' }).click();
    await expect(page.locator('article .remote-image-blocked')).toBeVisible();
    await page.locator('.cm-content').focus();
    await page.keyboard.type(' more text');
    await expect(page.locator('article')).toContainText('more text');
    const violations = await page.evaluate(() => (window as any).__cspViolations as string[]);
    expect(violations).toEqual([]);

    // The policy, from svelte.config.js, is in force.
    const blocked = await page.evaluate(async () => {
      const script = document.createElement('script');
      script.textContent = 'window.__injected = true';
      document.body.append(script);
      const reached = await fetch('https://tracker.example/').then(() => true, () => false);
      await new Promise((done) => setTimeout(done, 50));
      return { ran: '__injected' in window, reached, violations: (window as any).__cspViolations as string[] };
    });
    expect(blocked).toEqual({ ran: false, reached: false, violations: expect.arrayContaining(['script-src-elem inline', 'connect-src https://tracker.example/']) });
    expect(vault.errors).toEqual([]);
  } finally { vault.destroy(); }
});

test('blocked remote images load only after a click', async ({ page }) => {
  const requested: string[] = [];
  await page.route('https://tracker.example/**', (route) => { requested.push(route.request().url()); return route.fulfill({ status: 204 }); });
  const vault = await openVault(page, { source: '# Images\n\n![pixel](https://tracker.example/pixel.png)\n' });
  try {
    const placeholder = page.locator('article .remote-image-blocked');
    await expect(placeholder).toContainText('pixel');
    await page.waitForTimeout(300);
    expect(requested).toEqual([]);
    await placeholder.click();
    await expect(page.locator('article img[src="https://tracker.example/pixel.png"]')).toHaveCount(1);
    await expect.poll(() => requested).toEqual(['https://tracker.example/pixel.png']);
    expect(vault.content()).toBe(vault.source);
    expect(vault.errors).toEqual([]);
  } finally { vault.destroy(); }
});
