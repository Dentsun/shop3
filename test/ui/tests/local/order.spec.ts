import { test, expect } from '@playwright/test';
import { buyGoods, shipOrder } from '../support';

test.describe('ui: order page shows its status and keeps polling while it can move', () => {
  test('a paid order polls until it ships, then stops', async ({ page, request }) => {
    const id = await buyGoods(request, 'tee-black-m', 2);
    const polls: string[] = [];
    page.on('request', (r) => {
      if (r.resourceType() === 'xhr' && r.url().endsWith(`/orders/${id}`)) polls.push(r.url());
    });

    await page.goto(`/orders/${id}`);
    await expect(page.locator('code', { hasText: id })).toBeVisible();
    await expect(page.locator('.steps')).toContainText('Paid');
    await expect(page.locator('.steps')).toContainText('Shipping soon');
    await expect(page.locator('.lines')).toContainText('Black Tee (M) × 2');
    await expect(page.locator('.lines .sum')).toContainText('$70.00');
    await expect(page.locator('.ship-to')).toContainText('1 Main St');
    await expect(page.locator('#live')).toHaveAttribute('hx-trigger', 'every 2s');
    await page.evaluate(() => { (window as any).stayedOnPage = true; });

    // Still polling while it can move.
    await expect.poll(() => polls.length, { timeout: 6_000 }).toBeGreaterThan(0);

    await shipOrder(request, id);
    await expect(page.locator('.steps')).toContainText('Shipped', { timeout: 10_000 });
    await expect(page.locator('.steps')).not.toContainText('Shipping soon');
    expect(await page.evaluate(() => (window as any).stayedOnPage), 'the status changed without a reload').toBe(true);

    // A shipped order cannot move, so the swapped-in page carries no trigger and the polling ends.
    await expect(page.locator('#live')).not.toHaveAttribute('hx-trigger', /.+/);
    const settled = polls.length;
    await page.waitForTimeout(5_000);
    expect(polls.length, 'requests for the order after it shipped').toBe(settled);
  });

  test('the order page links back to the shop', async ({ page, request }) => {
    const id = await buyGoods(request, 'cap-black', 1);
    await page.goto(`/orders/${id}`);
    await page.getByRole('link', { name: 'Continue shopping' }).click();
    await expect(page).toHaveURL(/\/shop$/);
  });
});
