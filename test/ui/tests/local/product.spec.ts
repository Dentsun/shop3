import { test, expect } from '@playwright/test';

test.describe('ui: product page shows the sizes from the catalog', () => {
  test('a product sold in two sizes offers both and switches between them', async ({ page }) => {
    await page.goto('/products/tee-black-m');
    const sizes = page.locator('.sizes a');
    await expect(page.locator('.buy .label', { hasText: 'Size' })).toBeVisible();
    await expect(sizes).toHaveText(['M', 'L']);
    await expect(page.locator('.sizes a[aria-current="page"]')).toHaveText('M');
    await expect(page.getByRole('heading', { level: 1 })).toHaveText('Black Tee');
    await expect(page.locator('.buy code')).toHaveText('tee-black-m');
    const picture = page.locator('.product-art img');
    await expect(picture).toHaveAttribute('alt', 'Black Tee (M)');
    expect(await picture.evaluate((img: HTMLImageElement) => img.complete && img.naturalWidth > 0), 'the picture loads under the page policy').toBe(true);

    await page.evaluate(() => { (window as any).stayedOnPage = true; });
    await sizes.filter({ hasText: 'L' }).click();
    await expect(page).toHaveURL(/\/products\/tee-black-l$/);
    await expect(page.locator('.sizes a[aria-current="page"]')).toHaveText('L');
    await expect(page.locator('.buy code')).toHaveText('tee-black-l');
    await expect(page.getByRole('heading', { level: 1 })).toHaveText('Black Tee');
    expect(await page.evaluate(() => (window as any).stayedOnPage), 'the size tile swapped content, not the page').toBe(true);
  });

  test('a product with no sizes shows no size choice', async ({ page }) => {
    await page.goto('/products/cap-black');
    await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
    await expect(page.locator('.sizes')).toHaveCount(0);
    await expect(page.locator('.buy .label', { hasText: 'Size' })).toHaveCount(0);
  });

  test('an NFT names how it is sold and has no size', async ({ page }) => {
    await page.goto('/products/cat-02');
    const picture = page.locator('.product-art img.pixel');
    await expect(picture).toHaveAttribute('alt', 'Neon Visor Cat');
    await expect(picture).toHaveCSS('image-rendering', 'pixelated');
    await expect(page.locator('.buy')).toContainText('USDC');
    await expect(page.locator('.sizes')).toHaveCount(0);
    await expect(page.locator('.back')).toHaveAttribute('href', /kind=nfts/);
  });
});
