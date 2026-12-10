import { test, expect } from '@playwright/test';
import { addToBag, fillAddress, payWith, watchForCard } from '../support';

// Test cards of the shop's built-in mock acquirer. The browser sends them to /mock-acquirer only.
const approved = '4000000000000002';
const declined = '4000000000000010';
const expiry = '12/30'; // payWith's default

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
    await expect(page.locator('#pay')).toHaveCount(0); // no card form until the bag has an address
    await fillAddress(page);
    await expect(page.locator('#pay')).toBeEnabled();

    await payWith(page, approved);
    await expect(page).toHaveURL(/\/orders\/ord_[0-9a-f]{32}$/);
    await expect(page.locator('.steps')).toContainText('Paid');
    await expect(page.locator('.ship-to')).toContainText('Ada Lovelace');
    await expect(page.locator('.ship-to')).toContainText('Springfield, IL 62701');
    await expect(page.locator('.bar-end a')).toHaveText('Bag (0)');
  });
});

test.describe('ui: requests from the Bag page to the shop carry no card number', () => {
  test('only the acquirer sees the card, and the inputs are empty once Pay is clicked', async ({ page, baseURL }) => {
    const origin = new URL(baseURL!).origin;
    const watch = watchForCard(page, origin, [approved, expiry, encodeURIComponent(expiry)]);
    let inputsAtTokenCall: string[] = [];
    await page.route('**/v1/acquirer/payment_tokens', async (route) => {
      inputsAtTokenCall = [await page.inputValue('#card-number'), await page.inputValue('#card-expiry')];
      await route.continue();
    });

    await addToBag(page, 'tee-black-m');
    await fillAddress(page);
    await payWith(page, approved);
    await expect(page).toHaveURL(/\/orders\/ord_/);
    expect(inputsAtTokenCall, 'the card inputs when the card left the page').toEqual(['', '']);
    expect(watch.leaks, 'shop requests that carried the card').toEqual([]);
    expect(watch.tokenizerCalls, 'the card went to the tokenizer').not.toEqual([]);
  });
});

test.describe('ui: a declined test card keeps the bag and shows a plain sentence', () => {
  test('a decline, then another card from the same page', async ({ page }) => {
    await addToBag(page, 'tee-black-m');
    await fillAddress(page);
    await payWith(page, declined);
    await expect(page).toHaveURL(/\/bag\/pay$/);
    await expect(page.locator('.notice')).toHaveText('Your card was declined. Your bag is still here; try another card.');
    await expect(page.locator('.bag-line')).toContainText('Black Tee (M)');

    await payWith(page, approved);
    await expect(page).toHaveURL(/\/orders\/ord_/);
  });
});

test.describe('ui: the Bag address form keeps what was typed when a field is refused', () => {
  test('a refused country, then a good one', async ({ page }) => {
    await addToBag(page, 'tee-black-m');
    const form = page.locator('form[action="/bag/address"]');
    await form.locator('input[name="name"]').fill('Ada Lovelace');
    await form.locator('input[name="line_one"]').fill('1 Main St');
    await form.locator('input[name="city"]').fill('Springfield');
    await form.locator('input[name="state"]').fill('IL');
    await form.locator('input[name="postal_code"]').fill('62701');
    await form.locator('input[name="country"]').fill('1A');
    await form.getByRole('button', { name: 'Save address' }).click();
    await expect(page.locator('.notice')).toHaveText('Country must be a two-letter code, for example US.');
    await expect(form.locator('input[name="line_one"]')).toHaveValue('1 Main St');
    await expect(page.locator('#pay')).toHaveCount(0);

    await fillAddress(page);
  });
});
