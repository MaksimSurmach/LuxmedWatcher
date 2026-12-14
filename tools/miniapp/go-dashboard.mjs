// Run only from TestWebOwnerBooksThenLinksAndRevokesTelegram with a disposable session.
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import assert from 'node:assert/strict';

const { chromium } = createRequire(new URL('../browser-session/package.json', import.meta.url))('playwright');
const [server, origin] = process.argv.slice(2);
assert.equal(new URL(server).hostname, '127.0.0.1');
const cookie = readFileSync(0, 'utf8');
const browser = await chromium.launch({ chromiumSandbox: true });
try {
  const page = await browser.newPage({ viewport: { width: 390, height: 844 }, locale: 'pl-PL' });
  page.setDefaultTimeout(9000);
  await page.route('**/*', async route => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.origin !== origin) return route.abort();
    const response = await fetch(server + url.pathname + url.search, {
      method: request.method(), redirect: 'manual', body: request.postDataBuffer(),
      headers: { ...request.headers(), origin, cookie, 'sec-fetch-site': 'same-origin' },
    });
    await route.fulfill({ status: response.status, headers: Object.fromEntries(response.headers),
      body: Buffer.from(await response.arrayBuffer()) });
  });
  await page.goto(origin + '/app');
  await page.locator('[data-slot]').first().click();
  await page.locator('#booking-open').waitFor();
  assert.equal(await page.locator('[data-slot]').count(), 1);
} finally {
  await browser.close();
}
