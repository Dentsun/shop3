import { execFileSync } from 'node:child_process';
import { chmodSync, writeFileSync } from 'node:fs';

// Helpers of the cross-app journey for Drizzle's side: drizzlectl as a child process, the clearing file, and the file the
// issued card is written to. Nothing here prints a card number: a failure message is scrubbed of long digit runs.

/** Replaces every run of 13 or more digits, the length of a card number, so no message can carry one. */
export function scrub(text: string): string {
  return text.replace(/\d{13,}/g, '[digits]');
}

/** drizzlectl prints `name value` lines; this returns them by name. */
export function parseFields(out: string): Record<string, string> {
  const fields: Record<string, string> = {};
  for (const line of out.split('\n')) {
    const m = /^(\S+) (.+)$/.exec(line.trim());
    if (m) fields[m[1]] = m[2];
  }
  return fields;
}

export interface ClosedDay {
  date: string;
  status: string;
  records: number;
  net: number;
}

/** The last `business_date D status S records R net N` line of a close-day run: the date it closed last. */
export function parseCloseDay(out: string): ClosedDay {
  const lines = [...out.matchAll(/^business_date (\d{4}-\d{2}-\d{2}) status (\S+) records (\d+) net (-?\d+)/gm)];
  if (lines.length === 0) throw new Error('close-day printed no business_date line');
  const [, date, status, records, net] = lines[lines.length - 1];
  return { date, status, records: Number(records), net: Number(net) };
}

/**
 * Counts the record lines of one lifecycle in a network-sim clearing file (NDJSON), by kind. Never a global count: other
 * runs leave records in the same file. A record line carries a card number, so an error never quotes the file.
 */
export function recordsOf(file: string, lifecycle: string): Record<string, number> {
  const kinds: Record<string, number> = {};
  file.split('\n').forEach((line, i) => {
    if (line.trim() === '') return;
    let rec: { type?: string; lifecycle_id?: string; kind?: string };
    try {
      rec = JSON.parse(line);
    } catch {
      throw new Error(`clearing file line ${i + 1} is not JSON`);
    }
    if (rec.type === 'record' && rec.lifecycle_id === lifecycle && rec.kind) kinds[rec.kind] = (kinds[rec.kind] ?? 0) + 1;
  });
  return kinds;
}

/** The card's expiry as the Bag page asks for it: drizzlectl prints YYMM, the form takes MM/YY. */
export function expiryForForm(yymm: string): string {
  if (!/^\d{4}$/.test(yymm)) throw new Error('the card expiry is not YYMM');
  return `${yymm.slice(2)}/${yymm.slice(0, 2)}`;
}

/** Writes the issued card number where the Go P4 scan reads it (SHOP3_UI_SECRET_FILE): owner-only, one line. */
export function writeSecretFile(path: string, card: string): void {
  writeFileSync(path, `${card}\n`, { mode: 0o600 });
  chmodSync(path, 0o600); // the mode above applies only to a new file
}

/**
 * Runs drizzlectl. `command` is DRIZZLE_CTL: a program and optional leading arguments, split on spaces and run without a
 * shell, so the path must have no spaces (put a wrapper script around one that does). The child inherits the
 * environment, which is how drizzlectl finds the stack (DRIZZLE_ACCOUNTS_URL, DRIZZLE_NETWORK_SIM_URL, ...).
 */
export function ctl(command: string, args: string[], env: NodeJS.ProcessEnv = {}): string {
  const [program, ...lead] = command.trim().split(/\s+/);
  try {
    return execFileSync(program, [...lead, ...args], {
      encoding: 'utf8',
      // close-day waits up to 2 minutes for a day to settle, and the stack can be slow: the command's own limit comes first.
      timeout: 3 * 60_000,
      env: { ...process.env, ...env },
      stdio: ['ignore', 'pipe', 'pipe'],
    });
  } catch (e) {
    const err = e as { stdout?: string; stderr?: string; status?: number | null; code?: string };
    // The arguments can carry a password, so the message names the command, never the line Node built from it.
    const detail = `${err.stderr ?? ''}${err.stdout ?? ''}`.trim() || err.code || 'no output';
    throw new Error(scrub(`drizzlectl ${args[0]} failed (exit ${err.status ?? 'none'}): ${detail}`));
  }
}
