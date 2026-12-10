import { test, expect } from '@playwright/test';

const cents = (text: string) => Number(text.replace(/\D/g, ''));

test.describe('ui: shop switches between goods and NFTs and shows more', () => {
  test('the grid shows eight tiles, then more on request', async ({ page, request }) => {
    const all = (await (await request.get('/v1/products?kind=goods')).json()).products.length;
    expect(all, 'the catalog needs more than two pages of goods for this test').toBeGreaterThan(16);

    await page.goto('/shop');
    const tiles = page.locator('.tile');
    const footer = page.locator('.foot-row span');
    await expect(tiles).toHaveCount(8);
    await expect(footer).toHaveText(`${all} items. Showing 8.`);

    await page.getByRole('link', { name: 'Show more' }).click();
    await expect(tiles).toHaveCount(16);
    await expect(footer).toHaveText(`${all} items. Showing 16.`);
    await expect(page).toHaveURL(/show=16/);

    for (let shown = 16; shown < all;) {
      await page.getByRole('link', { name: 'Show more' }).click();
      shown = Math.min(shown + 8, all);
      await expect(tiles).toHaveCount(shown);
    }
    await expect(footer).toHaveText(`${all} items.`);
    await expect(page.getByRole('link', { name: 'Show more' })).toHaveCount(0);
  });

  test('the Goods and NFTs switch swaps the page, moves the current mark and keeps history', async ({ page }) => {
    await page.goto('/shop');
    const nav = page.locator('nav.nav');
    await expect(nav.getByRole('link', { name: 'Goods' })).toHaveAttribute('aria-current', 'page');
    await expect(page.locator('.art-goods').first()).toBeVisible();

    await page.evaluate(() => { (window as any).stayedOnPage = true; });
    await nav.getByRole('link', { name: 'NFTs' }).click();
    await expect(page).toHaveURL(/kind=nfts/);
    await expect(nav.getByRole('link', { name: 'NFTs' })).toHaveAttribute('aria-current', 'page');
    await expect(nav.getByRole('link', { name: 'Goods' })).not.toHaveAttribute('aria-current', 'page');
    await expect(page.locator('.art-nft').first()).toBeVisible();
    await expect(page.locator('.art-goods')).toHaveCount(0);
    expect(await page.evaluate(() => (window as any).stayedOnPage), 'the switch swapped content, not the page').toBe(true);

    await page.goBack();
    await expect(page).toHaveURL(/\/shop$/);
    await expect(page.locator('.art-goods').first()).toBeVisible();
    await expect(nav.getByRole('link', { name: 'Goods' })).toHaveAttribute('aria-current', 'page');
  });

  test('the sort menu opens without script and orders the tiles by price', async ({ page }) => {
    await page.goto('/shop');
    await page.locator('details.sort summary').click();
    await page.getByRole('link', { name: 'Price, low to high' }).click();
    await expect(page).toHaveURL(/sort=low/);
    await expect(page.locator('details.sort')).not.toHaveAttribute('open', '');
    const low = (await page.locator('.tile .caption .muted').allTextContents()).map(cents);
    expect(low).toHaveLength(8);
    expect(low).toEqual([...low].sort((a, b) => a - b));

    await page.locator('details.sort summary').click();
    await page.getByRole('link', { name: 'Price, high to low' }).click();
    await expect(page).toHaveURL(/sort=high/);
    const high = (await page.locator('.tile .caption .muted').allTextContents()).map(cents);
    expect(high).toEqual([...high].sort((a, b) => b - a));
  });
});
