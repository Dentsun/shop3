import { APIRequestContext, Page, expect } from '@playwright/test';

/** Adds a goods product to the bag from its page and lands on the Bag page. */
export async function addToBag(page: Page, productId: string): Promise<void> {
  await page.goto(`/products/${productId}`);
  await page.getByRole('button', { name: 'Add to bag' }).click();
  await expect(page).toHaveURL(/\/bag$/);
}

/** A made-up address, in the field names of the Bag form and of ACP's fulfillment address. */
export const shipTo = { name: 'Ada Lovelace', line_one: '1 Main St', city: 'Springfield', state: 'IL', postal_code: '62701', country: 'US' };

/** Fills the Bag page's address form and saves it; the card form shows once the bag has an address. */
export async function fillAddress(page: Page): Promise<void> {
  const form = page.locator('form[action="/bag/address"]');
  for (const [name, value] of Object.entries(shipTo)) await form.locator(`input[name="${name}"]`).fill(value);
  await form.getByRole('button', { name: 'Save address' }).click();
  await expect(page).toHaveURL(/\/bag$/);
  await expect(page.locator('#pay')).toBeVisible();
}

/** Types a card into the Bag page and clicks Pay. The caller waits for what comes next. */
export async function payWith(page: Page, card: string, expiry = '12/30'): Promise<void> {
  await page.locator('#card-number').fill(card);
  await page.locator('#card-expiry').fill(expiry);
  await page.locator('#pay').click();
}

/**
 * Watches a page's requests. `leaks` collects every request to the shop that carries one of `secrets` in its URL, body or
 * headers. `tokenizerCalls` collects the calls to the acquirer's payment_tokens route that carry `secrets[0]`, which shows
 * the watch can see the card where it is meant to go. In mock mode the acquirer is on the shop's origin and takes the card
 * by design, so /mock-acquirer/ is not a leak.
 */
export function watchForCard(page: Page, shopOrigin: string, secrets: string[]): { leaks: string[]; tokenizerCalls: string[] } {
  const watch = { leaks: [] as string[], tokenizerCalls: [] as string[] };
  page.on('request', (r) => {
    const url = new URL(r.url());
    const seen = [r.url(), r.postData() ?? '', JSON.stringify(r.headers())].join('\n');
    if (url.pathname.endsWith('/v1/acquirer/payment_tokens') && seen.includes(secrets[0])) {
      watch.tokenizerCalls.push(`${r.method()} ${url.origin}${url.pathname}`);
    }
    if (url.origin !== shopOrigin || url.pathname.startsWith('/mock-acquirer/')) return;
    if (secrets.some((s) => seen.includes(s))) watch.leaks.push(`${r.method()} ${url.pathname}`);
  });
  return watch;
}

// Development values of the Compose stack, as the Go end-to-end tests use them. Not secrets.
const adminKey = process.env.SHOP3_UI_ADMIN_KEY ?? 'dev-admin-key-not-a-secret-0000';
const testCard = '4000000000000002'; // approved by the shop's built-in mock acquirer

const acpVersion = { 'API-Version': '2026-04-17' };

function key(): string {
  return crypto.randomUUID();
}

/** Buys `quantity` of a goods product through the API, as an agent would, and returns the order's ID. */
export async function buyGoods(request: APIRequestContext, productId = 'tee-black-m', quantity = 2): Promise<string> {
  const created = await request.post('/checkout_sessions', {
    headers: { ...acpVersion, 'Idempotency-Key': key() },
    data: { line_items: [{ id: productId, quantity }] },
  });
  expect(created.status(), 'create the checkout session').toBe(201);
  const { id } = await created.json();
  const shipped = await request.post(`/checkout_sessions/${id}`, {
    headers: { ...acpVersion, 'Idempotency-Key': key() },
    data: { fulfillment_details: { address: shipTo } },
  });
  expect(shipped.status(), 'give the session its address').toBe(200);
  const session = await shipped.json();
  expect(session.status, 'a goods session with an address').toBe('ready_for_payment');
  const handler = session.capabilities.payment.handlers[0];
  const total = session.totals.at(-1).amount;

  const expiresAt = new Date(Date.now() + 4 * 60_000).toISOString().replace(/\.\d+Z$/, 'Z');
  const tokenized = await request.post('/mock-acquirer/v1/acquirer/payment_tokens', {
    headers: { 'Idempotency-Key': key() },
    data: {
      card: { number: testCard, expiry: '2812' },
      allowance: {
        merchant_id: handler.config.merchant_id,
        checkout_session_id: session.id,
        max_amount_minor: total,
        currency: session.currency.toUpperCase(),
        expires_at: expiresAt,
      },
    },
  });
  expect(tokenized.status(), 'tokenize the test card').toBe(201);
  const { token } = await tokenized.json();

  const paid = await request.post(`/checkout_sessions/${session.id}/complete`, {
    headers: { ...acpVersion, 'Idempotency-Key': key() },
    data: { payment_data: { handler_id: 'card_tokenized', instrument: { type: 'card', credential: { type: 'spt', token } } } },
  });
  expect(paid.status(), 'complete the checkout session').toBe(200);
  const done = await paid.json();
  expect(done.order?.id, 'the order of a paid session').toBeTruthy();
  return done.order.id;
}

/** Ships a paid order now instead of waiting for the shop's ship delay. A 409 means the shop got there first. */
export async function shipOrder(request: APIRequestContext, orderId: string): Promise<void> {
  const shipped = await request.post(`/v1/orders/${orderId}/ship`, {
    headers: { Authorization: `Bearer ${adminKey}`, 'Idempotency-Key': key() },
  });
  expect([200, 409], 'ship the order').toContain(shipped.status());
}
