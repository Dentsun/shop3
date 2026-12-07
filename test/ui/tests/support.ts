import { APIRequestContext, expect } from '@playwright/test';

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
  const session = await created.json();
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
