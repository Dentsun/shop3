import { test, expect, APIRequestContext } from '@playwright/test';
import { buyGoods } from '../support';

async function count(request: APIRequestContext, kind: string): Promise<number> {
  const res = await request.get(`/v1/products?kind=${kind}`);
  expect(res.status()).toBe(200);
  return (await res.json()).products.length;
}

test.describe('ui: front page lists the catalog and the recent orders', () => {
  test('the doors count the catalog and a new order joins the list without a reload', async ({ page, request }) => {
    const goods = await count(request, 'goods');
    const nfts = await count(request, 'nft');

    await page.goto('/');
    await expect(page).toHaveTitle('Shop3');
    await expect(page.getByRole('heading', { level: 1 })).toHaveText('Things you can hold. Things you can prove.');
    await expect(page.locator('.art .receipt')).toBeVisible();
    await expect(page.locator('.receipt-head')).toHaveText('SHOP3');
    await expect(page.locator('a.door-light')).toContainText(`${goods} items`);
    await expect(page.locator('a.door-dark')).toContainText(`${nfts} items`);

    // Made after the page loaded: the order can only appear through the panel's own 2-second refresh.
    await page.evaluate(() => { (window as any).stayedOnPage = true; });
    const id = await buyGoods(request);
    const row = page.locator('#orders tr', { has: page.locator('a.code', { hasText: id }) });
    await expect(row).toBeVisible({ timeout: 10_000 });
    await expect(row).toContainText('Goods');
    await expect(row).toContainText('$70.00');
    expect(await page.evaluate(() => (window as any).stayedOnPage)).toBe(true);

    await row.locator('a.code').click();
    await expect(page).toHaveURL(`/orders/${id}`);
  });

  test('the top bar links to the bag', async ({ page }) => {
    await page.goto('/shop');
    await expect(page.locator('.bar-end a')).toHaveText('Bag (0)');
    await page.locator('.bar-end a').click();
    await expect(page).toHaveURL(/\/bag$/);
    await expect(page.getByRole('heading', { level: 1 })).toHaveText('Bag');
  });
});
