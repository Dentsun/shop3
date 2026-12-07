import { test, expect } from '@playwright/test';

test.describe('ui: an unknown product or order gets a plain message', () => {
  const cases = [
    { path: '/products/no-such-product', status: 404, text: 'No such product. Pick one from the shop.' },
    { path: '/orders/ord_nosuchorder', status: 404, text: 'No such order. Check the order ID on the front page.' },
    { path: '/shop?kind=toys', status: 400, text: 'That shop address is not valid. Open the shop from its menu.' },
  ];
  for (const { path, status, text } of cases) {
    test(`${path} answers ${status} with a sentence and no page`, async ({ page }) => {
      const res = await page.goto(path);
      expect(res!.status()).toBe(status);
      await expect(page.locator('body')).toHaveText(text);
      await expect(page.locator('header.bar')).toHaveCount(0);
    });
  }
});
