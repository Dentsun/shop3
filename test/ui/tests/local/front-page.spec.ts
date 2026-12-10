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
    const rows = page.locator('#orders tbody tr');
    const top = (await rows.count()) ? await rows.first().innerText() : '';
    const id = await buyGoods(request);
    // The list is anonymous (ADR 0053): the new order is the new top row, and no row names or links an order.
    await expect.poll(async () => (await rows.count()) > 0 && (await rows.first().innerText()) !== top, { timeout: 10_000 }).toBe(true);
    await expect(rows.first()).toContainText('Goods');
    await expect(rows.first()).toContainText('$70.00');
    await expect(page.locator('#orders')).not.toContainText(id);
    await expect(page.locator('#orders a')).toHaveCount(0);
    expect(await page.evaluate(() => (window as any).stayedOnPage)).toBe(true);
  });

  test('the top bar links to the bag', async ({ page }) => {
    await page.goto('/shop');
    await expect(page.locator('.bar-end a')).toHaveText('Bag (0)');
    await page.locator('.bar-end a').click();
    await expect(page).toHaveURL(/\/bag$/);
    await expect(page.getByRole('heading', { level: 1 })).toHaveText('Bag');
  });
});
