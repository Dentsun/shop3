import { test, expect } from '@playwright/test';
import { mkdtempSync, readFileSync, statSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { ctl, expiryForForm, parseCloseDay, parseFields, recordsOf, scrub, writeSecretFile } from '../cross-app/drizzle';

// These need no stack and no browser: they check the journey's helpers, so a parser bug shows up before a Compose run does.

// A made-up number and file in network-sim's clearing-file shape.
const card = '5555444433332222';
const file = [
  '{"type":"header","file_id":"f1","business_date":"2026-12-07","version":1}',
  `{"type":"record","seq":1,"lifecycle_id":"202612070000001","kind":"purchase","pan":"${card}","amount_minor":3500,"final":true}`,
  `{"type":"record","seq":2,"lifecycle_id":"202612070000002","kind":"purchase","pan":"${card}","amount_minor":900,"final":true}`,
  `{"type":"record","seq":3,"lifecycle_id":"202612070000001","kind":"refund","pan":"${card}","amount_minor":3500,"final":false}`,
  '{"type":"trailer","record_count":3}',
  '',
].join('\n');

test.describe('unit: the cross-app journey helpers', () => {
  test('parseFields reads the name value lines drizzlectl prints', () => {
    expect(parseFields(`card_id c_1\nnumber ${card}\nexpiry 2812\n`)).toEqual({ card_id: 'c_1', number: card, expiry: '2812' });
  });

  test('parseCloseDay returns the last date a run closed', () => {
    const out = 'business_date 2026-12-07 status settled records 1 net 3400\nbusiness_date 2026-12-08 status settled records 0 net 0\n';
    expect(parseCloseDay(out)).toEqual({ date: '2026-12-08', status: 'settled', records: 0, net: 0 });
    expect(parseCloseDay('business_date 2026-12-07 status receivable records 1 net -50\n').net).toBe(-50);
    expect(() => parseCloseDay('nothing here')).toThrow('no business_date line');
  });

  test('recordsOf counts one lifecycle by kind and ignores header, trailer and other lifecycles', () => {
    expect(recordsOf(file, '202612070000001')).toEqual({ purchase: 1, refund: 1 });
    expect(recordsOf(file, '202612079999999')).toEqual({});
    const framing = '{"type":"header","lifecycle_id":"L","kind":"purchase"}\n{"type":"trailer","lifecycle_id":"L","kind":"purchase"}\n';
    expect(recordsOf(framing, 'L')).toEqual({});
  });

  test('recordsOf does not quote a line it cannot read: a record line carries a card number', () => {
    let message = '';
    try {
      recordsOf(`{"type":"record","pan":"${card}"\n`, 'L');
    } catch (e) {
      message = (e as Error).message;
    }
    expect(message).toContain('line 1 is not JSON');
    expect(message).not.toContain(card);
  });

  test('scrub removes anything the length of a card number', () => {
    expect(scrub(`failed for ${card} twice, code 42`)).toBe('failed for [digits] twice, code 42');
  });

  test('expiryForForm turns the YYMM drizzlectl prints into the MM/YY the form takes', () => {
    expect(expiryForForm('2812')).toBe('12/28');
    expect(() => expiryForForm('12/28')).toThrow();
  });

  test('writeSecretFile writes one line, owner-only', () => {
    const path = join(mkdtempSync(join(tmpdir(), 'shop3-ui-')), 'card');
    writeSecretFile(path, card);
    expect(readFileSync(path, 'utf8')).toBe(`${card}\n`);
    // Windows keeps no Unix permission bits, so the mode is checked elsewhere only.
    if (process.platform !== 'win32') expect(statSync(path).mode & 0o777).toBe(0o600);
  });

  test('ctl runs the command and, on a failure, reports neither its arguments nor a card number', () => {
    // `node` from PATH: the command is split on spaces, so a path with spaces would not survive.
    expect(ctl('node -e console.log("ok")', []).trim()).toBe('ok');
    let message = '';
    try {
      ctl('node', ['-e', `console.error('boom ${card}'); process.exit(3)`]);
    } catch (e) {
      message = (e as Error).message;
    }
    expect(message).toContain('exit 3');
    expect(message).toContain('boom [digits]');
    expect(message).not.toContain(card);
  });
});
