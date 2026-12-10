import { test, expect, Page } from '@playwright/test';
import { randomBytes } from 'node:crypto';
import { addToBag, fillAddress, payWith, watchForCard } from '../support';
import { ctl, expiryForForm, parseCloseDay, parseFields, recordsOf, writeSecretFile } from './drizzle';

// The cross-app purchase journey: a person signs up at Drizzle, gets a card, buys from Shop3 with it, and the purchase
// shows on Drizzle's dashboard as a hold and then, after close-day, as a cleared and settled posting, and the shop's order ends settled with the
// acquirer's payout. Neither repo's own suite can show this: each one fakes the other side. Run it against a Drizzle stack (services, chain) and a Shop3 with
// SHOP3_ACQUIRER=network-sim; see "Tests and tools" in docs/development.md.

const dashboardURL = (process.env.DRIZZLE_DASHBOARD_URL ?? 'http://localhost:8092').replace(/\/$/, '');
// The browser-facing base of network-sim, where the shop's Bag page posts its card to be tokenized and where the clearing
// files are read. The drizzlectl child talks to the same sim unless DRIZZLE_NETWORK_SIM_URL says otherwise.
const simURL = (process.env.NETWORK_SIM_URL ?? 'http://localhost:8091').replace(/\/$/, '');
// accounts-api, for the customer's account ID, which the dashboard does not show. drizzlectl's own default and variable.
const accountsURL = (process.env.DRIZZLE_ACCOUNTS_URL ?? 'http://127.0.0.1:8090').replace(/\/$/, '');
const drizzlectl = process.env.DRIZZLE_CTL ?? 'drizzlectl';
const secretFile = process.env.SHOP3_UI_SECRET_FILE;
const ctlEnv = { DRIZZLE_NETWORK_SIM_URL: process.env.DRIZZLE_NETWORK_SIM_URL ?? simURL };

// The first test records what the second asserts; the two run in order in one worker.
const shop = { leaks: [] as string[], tokenizerCalls: [] as string[], seen: false };

test.describe.configure({ mode: 'serial' });
test.skip(process.env.SHOP3_CROSS_APP !== '1', 'set SHOP3_CROSS_APP=1 to run the journey against a Drizzle stack');

/** Opens a dashboard page, logging in first when the session is gone (it lasts 15 minutes). */
async function openDashboard(page: Page, path: string, who: { email: string; password: string }): Promise<void> {
  await page.goto(path);
  if (new URL(page.url()).pathname === '/login') {
    await page.locator('#email').fill(who.email);
    await page.locator('#password').fill(who.password);
    await page.getByRole('button', { name: 'Log in' }).click();
    await page.goto(path);
  }
}

test.describe('cross-app: Drizzle card, Shop3 bag, Drizzle hold and settlement', () => {
  test('journey: sign-up, card shown once, bag, approval, hold on the dashboard, close-day clears and settles', async ({
    page,
    browser,
    request,
    baseURL,
  }) => {
    const run = `${Date.now()}-${randomBytes(4).toString('hex')}`;
    const who = { email: `journey-${run}@example.test`, password: randomBytes(12).toString('hex') };
    const dashContext = await browser.newContext({ baseURL: dashboardURL }); // its own cookies: never the shop's
    const dash = await dashContext.newPage();
    let accountId = '';
    let card = '';
    let expiry = '';
    let total = '';
    let orderId = '';
    let lifecycle = '';
    let firstDay = '';

    await test.step('1. sign up on the dashboard with a per-run address', async () => {
      await dash.goto('/signup');
      await dash.locator('#email').fill(who.email);
      await dash.locator('#password').fill(who.password);
      await dash.getByRole('button', { name: 'Create account' }).click();
      await expect(dash).toHaveURL(/\/account$/);
      await expect(dash.locator('#hero')).toContainText('Available');
    });

    await test.step('2. issue a card (the dashboard has no card page yet, so drizzlectl does)', async () => {
      // drizzlectl needs the account ID, which no dashboard page shows: ask accounts-api as the customer.
      const session = await request.post(`${accountsURL}/v1/sessions`, { data: who });
      expect(session.status(), 'log in to accounts-api').toBe(200);
      const bearer = { Authorization: `Bearer ${(await session.json()).access_token}` };
      const me = await request.get(`${accountsURL}/v1/me`, { headers: bearer });
      expect(me.status(), 'read the customer').toBe(200);
      accountId = (await me.json()).account_ids?.[0] ?? '';
      expect(accountId, 'the customer has an account').not.toBe('');

      ctl(drizzlectl, ['login', '--email', who.email, '--password', who.password], ctlEnv);
      const issued = parseFields(ctl(drizzlectl, ['card', 'issue', '--account', accountId], ctlEnv));
      card = issued.number ?? '';
      const cardId = issued.card_id ?? '';
      expiry = expiryForForm(issued.expiry ?? '');
      expect(card, 'the issued card number').toMatch(/^\d{13,19}$/);
      // Before anything else uses it, so the Go P4 scan covers every log line this run causes.
      if (secretFile) writeSecretFile(secretFile, card);

      // Shown once: the issue reply held the number, and a later read of the same card does not.
      const again = await request.get(`${accountsURL}/v1/cards/${cardId}`, { headers: bearer });
      expect(again.status(), 'read the card back').toBe(200);
      // A boolean, so a failure never prints the number.
      expect(Boolean((await again.json()).number), 'the card number is on a later read').toBe(false);
    });

    await test.step('3. fund the card with drizzlectl fund (Add funds is not on the dashboard yet), and treasury with a top-up', async () => {
      ctl(drizzlectl, ['fund', '--account', accountId, '--amount', '100.00', '--key', `journey-${run}`], ctlEnv);
      // A positive net is paid on chain, so treasury needs USDC or the day blocks (liquidity_shortfall). Its balance counts
      // a mint only after about 10 blocks, so this goes first: the shopping and the ship wait give it time to land.
      ctl(drizzlectl, ['treasury', 'topup', '--amount', '500.00'], ctlEnv);
    });

    await test.step('4. on the shop: a sized product into the bag, then pay with the card', async () => {
      const shopOrigin = new URL(baseURL!).origin;
      const watch = watchForCard(page, shopOrigin, [card, expiry, encodeURIComponent(expiry)]);
      shop.leaks = watch.leaks;
      shop.tokenizerCalls = watch.tokenizerCalls;

      await page.goto('/products/tee-black-m');
      await page.locator('.sizes a', { hasText: 'L' }).click();
      await expect(page).toHaveURL(/\/products\/tee-black-l$/);
      await page.getByRole('button', { name: 'Add to bag' }).click();
      await expect(page).toHaveURL(/\/bag$/);
      await expect(page.locator('.bag-line')).toContainText('Black Tee (L)');
      total = (await page.locator('.bag-sum .sum span').last().innerText()).trim();
      expect(total).toMatch(/^\$\d+\.\d\d$/);
      await fillAddress(page);

      // The issuer can answer 14 (unknown card) until it has seen the new card and its money, which takes a moment: the
      // bag survives a decline, so try again from the same page for a minute.
      const giveUp = Date.now() + 90_000;
      for (;;) {
        await page.evaluate(() => { (window as unknown as { staleDocument: boolean }).staleDocument = true; });
        await payWith(page, card, expiry);
        // A new document means the shop answered: the order page, or the Bag page again with a notice.
        const answered = await page
          .waitForFunction(() => !(window as unknown as { staleDocument?: boolean }).staleDocument, null, { timeout: 30_000 })
          .then(() => true, () => false);
        if (!answered) throw new Error(`the Bag page stayed put: ${(await page.locator('#card-error').innerText().catch(() => 'no message')).trim()}`);
        if (/\/orders\/ord_/.test(page.url())) break;
        const notice = (await page.locator('.notice').first().innerText()).trim();
        expect(notice, 'the shop declined for a reason other than a card the issuer has not seen yet').toContain('declined');
        expect(Date.now(), `still declined after 90 s: ${notice}`).toBeLessThan(giveUp);
        await page.waitForTimeout(5_000); // network-sim's tokenizer allows a burst of 10, then one call every 3 s
      }
      shop.seen = true;
    });

    await test.step('5. the order page shows the payment approved and where it ships', async () => {
      await expect(page).toHaveURL(/\/orders\/ord_[0-9a-f]{32}$/);
      orderId = new URL(page.url()).pathname.split('/').pop()!;
      await expect(page.locator('.steps')).toContainText('Paid');
      await expect(page.locator('.lines .sum')).toContainText(total);
      await expect(page.locator('.ship-to')).toContainText('Springfield, IL 62701');
    });

    await test.step('6. the dashboard shows the hold on the card account', async () => {
      await openDashboard(dash, '/transactions?filter=hold', who);
      const hold = dash.locator('.row.is-hold');
      await expect(hold, 'one hold, for this card only').toHaveCount(1, { timeout: 60_000 });
      await expect(hold.locator('.amount')).toContainText(total);
      // Drizzle's name for this purchase, and the key into the clearing file below.
      lifecycle = (await hold.locator('.ref').innerText()).trim();
      expect(lifecycle).toMatch(/^\d{15}$/);
    });

    await test.step('7. the shop captures on shipping; close-day clears and settles that date', async () => {
      // The capture is queued when the order ships, which is after the shop's ship delay. A day closed before it would be
      // cut without this purchase.
      await expect(page.locator('.steps')).toContainText('Shipped', { timeout: 120_000 });

      const closed = parseCloseDay(ctl(drizzlectl, ['close-day'], ctlEnv));
      firstDay = closed.date;
      expect(closed.status, `close-day ended ${closed.status} on ${closed.date}`).toBe('settled');
    });

    await test.step('8. the clearing record shows once, the dashboard posts it once, and a second close-day posts nothing more', async () => {
      const recordsOn = async (date: string) => {
        const res = await request.get(`${simURL}/v1/clearing-files/${date}`);
        expect(res.status(), `read the clearing file of ${date}`).toBe(200);
        return recordsOf(await res.text(), lifecycle);
      };
      // This purchase only: other runs leave records in the same file, so no global count.
      expect(await recordsOn(firstDay), `records of this purchase on ${firstDay}`).toEqual({ purchase: 1 });

      const purchases = () => dash.locator('.row').filter({ hasText: 'Purchase' });
      await openDashboard(dash, '/transactions?filter=all', who);
      await expect(dash.locator('.row.is-hold')).toHaveCount(0, { timeout: 60_000 });
      await expect(purchases()).toHaveCount(1, { timeout: 60_000 });
      await expect(purchases()).toContainText(total);

      const second = parseCloseDay(ctl(drizzlectl, ['close-day'], ctlEnv));
      expect(second.date > firstDay, 'the second close-day closed a later date').toBe(true);
      expect(await recordsOn(firstDay), `records of this purchase on ${firstDay}, after a second close`).toEqual({ purchase: 1 });
      expect(await recordsOn(second.date), `records of this purchase on ${second.date}`).toEqual({});
      await dash.waitForTimeout(5_000); // two dashboard polls: a late second posting would show by now
      await expect(purchases()).toHaveCount(1);
      expect(orderId, 'the order this run paid').toMatch(/^ord_/);
    });

    await test.step('9. the acquirer pays the shop out, and the order settles with the payout on its page', async () => {
      // network-sim pays a closed day once its net is ten blocks deep, then the payout itself must be ten blocks deep
      // (Anvil makes a block a second), and the shop's reconciler polls every 5 seconds. A settled page does not refresh
      // itself, so it is reloaded until it shows the payout.
      await expect(async () => {
        await page.goto(`/orders/${orderId}`);
        await expect(page.locator('.steps')).toContainText('Paid out', { timeout: 2_000 });
      }, 'the order page reads "Paid out" after the day closes').toPass({ timeout: 180_000, intervals: [3_000] });
      // The amount is the whole day's payout, which other runs on this stack share, so only its shape is checked; the date is the
      // business date close-day closed and the order was captured on.
      await expect(page.locator('.payout p')).toHaveText(new RegExp(`^Paid out \\$\\d+\\.\\d\\d on ${firstDay}$`));
      await expect(page.locator('.payout code')).toHaveText(/^0x[0-9a-f]{64}$/);
    });

    await dashContext.close();
  });

  test('journey: no request from the Bag page to the shop carries the card number', async () => {
    expect(shop.seen, 'the journey reached the shop payment').toBe(true);
    expect(shop.tokenizerCalls, 'the card went to the tokenizer, so the watch could see it').not.toEqual([]);
    expect(shop.leaks, 'shop requests that carried the card').toEqual([]);
  });
});
