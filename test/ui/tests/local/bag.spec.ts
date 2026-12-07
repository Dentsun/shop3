import { test, expect, Page } from '@playwright/test';

// Test cards of the shop's built-in mock acquirer. The browser sends them to /mock-acquirer only.
const approved = '4000000000000002';
const declined = '4000000000000010';
const expiry = '12/30';

async function addToBag(page: Page, productId: string): Promise<void> {
  await page.goto(`/products/${productId}`);
  await page.getByRole('button', { name: 'Add to bag' }).click();
  await expect(page).toHaveURL(/\/bag$/);
}

async function payWith(page: Page, card: string): Promise<void> {
  await page.locator('#card-number').fill(card);
  await page.locator('#card-expiry').fill(expiry);
  await page.locator('#pay').click();
}

test.describe('ui: add to bag, remove, pay with the test card; the order page shows approved', () => {
  test('two products in, one out, paid by card', async ({ page }) => {
    await addToBag(page, 'tee-black-m');
    await addToBag(page, 'cap-black');
    await expect(page.locator('.bar-end a')).toHaveText('Bag (2)');
    await expect(page.locator('.bag-line')).toHaveCount(2);

    await page.locator('.bag-line', { hasText: 'Black Cap' }).getByRole('button', { name: 'Remove' }).click();
    await expect(page).toHaveURL(/\/bag$/);
    await expect(page.locator('.bag-line')).toHaveCount(1);
    await expect(page.locator('.bag-line')).toContainText('Black Tee (M)');
    await expect(page.locator('#pay')).toBeEnabled();

    await payWith(page, approved);
    await expect(page).toHaveURL(/\/orders\/ord_[0-9a-f]{32}$/);
    await expect(page.locator('.steps')).toContainText('Paid');
    await expect(page.locator('.bar-end a')).toHaveText('Bag (0)');
  });
});

test.describe('ui: requests from the Bag page to the shop carry no card number', () => {
  test('only the acquirer sees the card, and the inputs are empty once Pay is clicked', async ({ page, baseURL }) => {
    const origin = new URL(baseURL!).origin;
    const leaks: string[] = [];
    page.on('request', (r) => {
      const url = new URL(r.url());
      // In mock mode the acquirer is on the shop's origin and receives the card by design.
      if (url.origin !== origin || url.pathname.startsWith('/mock-acquirer/')) return;
      const seen = [r.url(), r.postData() ?? '', JSON.stringify(r.headers())].join('\n');
      for (const secret of [approved, expiry, encodeURIComponent(expiry)]) {
        if (seen.includes(secret)) leaks.push(`${r.method()} ${url.pathname}`);
      }
    });
    let inputsAtTokenCall: string[] = [];
    await page.route('**/v1/acquirer/payment_tokens', async (route) => {
      inputsAtTokenCall = [await page.inputValue('#card-number'), await page.inputValue('#card-expiry')];
      await route.continue();
    });

    await addToBag(page, 'tee-black-m');
    await payWith(page, approved);
    await expect(page).toHaveURL(/\/orders\/ord_/);
    expect(inputsAtTokenCall, 'the card inputs when the card left the page').toEqual(['', '']);
    expect(leaks, 'shop requests that carried the card').toEqual([]);
  });
});

test.describe('ui: a declined test card keeps the bag and shows a plain sentence', () => {
  test('a decline, then another card from the same page', async ({ page }) => {
    await addToBag(page, 'tee-black-m');
    await payWith(page, declined);
    await expect(page).toHaveURL(/\/bag\/pay$/);
    await expect(page.locator('.notice')).toHaveText('Your card was declined. Your bag is still here; try another card.');
    await expect(page.locator('.bag-line')).toContainText('Black Tee (M)');

    await payWith(page, approved);
    await expect(page).toHaveURL(/\/orders\/ord_/);
  });
});
