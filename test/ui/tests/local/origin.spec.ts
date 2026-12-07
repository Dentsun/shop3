import { test, expect } from '@playwright/test';
import { buyGoods } from '../support';

test.describe("ui: a page makes no request off the shop's origin", () => {
  test('every page loads only from the shop and the browser reports no policy violation', async ({ page, request, baseURL }) => {
    const origin = new URL(baseURL!).origin;
    const orderId = await buyGoods(request);
    const seen: string[] = [];
    const problems: string[] = [];
    page.on('request', (r) => seen.push(r.url()));
    page.on('console', (m) => {
      if (m.type() === 'error' || m.type() === 'warning') problems.push(m.text());
    });
    page.on('pageerror', (e) => problems.push(e.message));

    for (const path of ['/', '/shop', '/shop?kind=nfts', '/products/tee-black-m', '/products/stamp-01', `/orders/${orderId}`]) {
      const res = await page.goto(path);
      expect(res!.status(), path).toBe(200);
      expect(res!.headers()['content-security-policy'], path).toContain("default-src 'none'");
      // Fonts and styles are loaded, and the front page and the order page have made their first refresh.
      await page.evaluate(() => document.fonts.ready);
      await page.waitForTimeout(2_500);
    }

    expect(seen.length).toBeGreaterThan(20);
    expect(seen.filter((u) => new URL(u).origin !== origin), 'requests off the shop origin').toEqual([]);
    expect(problems, 'console errors and warnings').toEqual([]);
  });

  test('the browser enforces the policy: an inline script and a foreign fetch are blocked', async ({ page }) => {
    await page.goto('/');
    const violations = await page.evaluate(
      () =>
        new Promise<string[]>((resolve) => {
          const got: string[] = [];
          document.addEventListener('securitypolicyviolation', (e) => got.push(e.violatedDirective));
          const s = document.createElement('script');
          s.textContent = 'window.inlineRan = true';
          document.head.append(s);
          fetch('https://example.com/').catch(() => {});
          setTimeout(() => resolve(got), 500);
        }),
    );
    expect(violations.some((d) => d.startsWith('script-src'))).toBe(true);
    expect(violations.some((d) => d.startsWith('connect-src'))).toBe(true);
    expect(await page.evaluate(() => (window as any).inlineRan)).toBeUndefined();
  });
});
