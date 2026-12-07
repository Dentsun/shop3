// The Bag page's card step (ADR 0038). The card goes from this page to the acquirer's payment_tokens route, and only
// the token it returns goes to the shop, in the pay form. The card inputs have no name and sit in no form, so the
// browser never submits them to the shop.
(function () {
  'use strict';
  var box = document.getElementById('card');
  if (!box) return;
  var pay = document.getElementById('pay');
  var number = document.getElementById('card-number');
  var expiry = document.getElementById('card-expiry');
  var error = document.getElementById('card-error');
  var form = document.getElementById('pay-form');

  var unavailable = 'The card service did not answer. Try again in a moment.';

  function say(text) {
    error.textContent = text;
    error.hidden = false;
    pay.disabled = false;
  }

  // crypto.randomUUID exists only in secure contexts, and a plain-http LAN address is not one.
  function newKey() {
    var bytes = new Uint8Array(16);
    crypto.getRandomValues(bytes);
    return Array.from(bytes, function (b) { return b.toString(16).padStart(2, '0'); }).join('');
  }

  async function payOnce() {
    pay.disabled = true;
    error.hidden = true;
    // The card leaves the inputs before any request is sent, so a failure never leaves it on the page.
    var card = number.value.replace(/\D/g, '');
    var mmyy = expiry.value.replace(/\D/g, '');
    number.value = '';
    expiry.value = '';
    var yymm = mmyy.length === 4 ? mmyy.slice(2) + mmyy.slice(0, 2) : mmyy;

    var quote;
    try {
      var q = await fetch('/bag/quote', { credentials: 'same-origin', cache: 'no-store' });
      if (q.status === 409) return say('Your bag changed or is empty. Reload the page.');
      if (!q.ok) return say(unavailable);
      quote = await q.json();
    } catch (e) {
      return say(unavailable);
    }
    // The buyer pays what the page showed, or nothing.
    if (quote.checkout_session_id !== box.dataset.session || String(quote.amount_minor) !== box.dataset.amountMinor) {
      return say('Your bag changed. Reload the page.');
    }

    var res;
    try {
      res = await fetch(box.dataset.acquirerBase + '/v1/acquirer/payment_tokens', {
        method: 'POST',
        credentials: 'omit',
        cache: 'no-store',
        headers: { 'Content-Type': 'application/json', 'Idempotency-Key': newKey() },
        body: JSON.stringify({
          card: { number: card, expiry: yymm },
          allowance: {
            merchant_id: quote.merchant_id,
            checkout_session_id: quote.checkout_session_id,
            max_amount_minor: quote.amount_minor,
            currency: quote.currency,
            expires_at: quote.expires_at,
          },
        }),
      });
    } catch (e) {
      return say(unavailable);
    }
    if (res.status === 201) {
      var token;
      try {
        token = (await res.json()).token;
      } catch (e) {
        return say(unavailable);
      }
      form.querySelector('input[name="token"]').value = token;
      form.requestSubmit();
      return;
    }
    if (res.status === 429) return say('Too many tries. Wait a moment, then try again.');
    if (res.status === 400 || res.status === 422) return say('That card was not accepted. Check the number and expiry.');
    return say(unavailable);
  }

  pay.addEventListener('click', payOnce);
  pay.disabled = false;
})();
