import { defineConfig } from '@playwright/test';

// The browser is the Chromium already installed for this Playwright version (ADR 0039); a run never downloads one.
export default defineConfig({
  testDir: './tests',
  workers: 1,
  retries: 0,
  reporter: 'list',
  use: {
    // Localhost, not 127.0.0.1: the acquirer's CORS allow-list names this origin.
    baseURL: process.env.SHOP3_UI_BASE_URL ?? 'http://localhost:8082',
    headless: process.env.PW_HEADED !== '1',
  },
  projects: [
    { name: 'local', testMatch: /local\/.*\.spec\.ts/ },
    // The helpers of the cross-app journey: no stack, no browser.
    { name: 'unit', testMatch: /unit\/.*\.spec\.ts/ },
    // The cross-app purchase journey. It skips itself unless SHOP3_CROSS_APP=1, and the lead runs it against a Drizzle stack.
    { name: 'cross-app', testMatch: /cross-app\/.*\.spec\.ts/, timeout: 10 * 60_000 },
  ],
});
