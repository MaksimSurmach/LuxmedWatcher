// Run with node --test tools/miniapp/channels.test.mjs after installing
// tools/browser-session dependencies and its Playwright Chromium.
import { before, after, test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';

const { chromium } = createRequire(new URL('../browser-session/package.json', import.meta.url))('playwright');
const locales = ['en', 'pl', 'ru', 'be', 'uk'];
const read = path => readFileSync(new URL(path, import.meta.url));
const words = Object.fromEntries(locales.map(lang => [lang, JSON.parse(read('../../internal/i18n/web/' + lang + '.json'))]));
const binding = 'a'.repeat(64);
const proof = 'A'.repeat(26);
const kinds = ['slots_found', 'confirmed', 'confirmed_watch_kept', 'unknown', 'day', 'two_hours', 'reconnect_required'];
let browser;
before(async () => { browser = await chromium.launch({ chromiumSandbox: true }); });
after(async () => { await browser?.close(); });

async function dashboard(t, locale = 'en', telegram = false) {
  const page = await browser.newPage({ viewport: { width: 320, height: 720 } });
  page.setDefaultTimeout(3000);
  const errors = [];
  const calls = [];
  const channels = {
    telegramEnabled: true, canLink: true, telegramID: '',
    destinations: [{ id: 7, channel: 'webhook', instance: 'default', enabled: Object.fromEntries(kinds.map(kind => [kind, true])) }],
  };
  const handlers = {
    'web/session': () => ({ authenticated: true, telegram: false, binding }),
    'web/logout': () => 503,
    auth: () => ({ token: 'fixture' }),
    cities: () => [{ ID: 1, Name: 'Warszawa' }],
    load: () => ({ Watches: [], Bookings: [], Locale: locale, CityID: 1, AccountStatus: 'connected' }),
    channels: () => channels,
    'link-telegram': () => ({ proof }),
  };
  t.after(async () => {
    await page.close();
    assert.deepEqual(errors, []);
  });
  page.on('pageerror', e => errors.push(e.message));
  await page.addInitScript(tg => {
    if (tg) window.Telegram = { WebApp: { initData: 'fixture', ready() {}, expand() {} } };
    Object.defineProperty(navigator, 'clipboard', { value: { writeText: value => { window.copied = value; } } });
  }, telegram);
  await page.route('**/*', async route => {
    const req = route.request();
    const url = new URL(req.url());
    if (url.origin !== 'https://watcher.test' || /\/id\b|\/link\b(?!-telegram)|A{26}/.test(decodeURIComponent(url.href))) {
      errors.push('invalid request URL');
      return route.abort();
    }
    const path = url.pathname;
    if (path === '/i18n.js') return route.fulfill({ contentType: 'text/javascript', body: 'export default ' + JSON.stringify(words) });
    if (!path.startsWith('/api/dashboard/')) {
      const file = path === '/app' ? '/dashboard.html' : path;
      return route.fulfill({ path: new URL('./web' + file, import.meta.url).pathname });
    }
    const action = path.slice('/api/dashboard/'.length);
    if (!handlers[action] || req.method() !== 'POST' ||
        (!telegram && action !== 'web/session' && req.headers()['x-watcher-web-session'] !== binding)) {
      errors.push(action);
      return route.abort();
    }
    const payload = req.postDataJSON();
    calls.push({ action, payload });
    const data = await handlers[action](payload);
    return route.fulfill(typeof data === 'number' ? { status: data } : { json: data });
  });
  await page.goto('https://watcher.test/app?tab=settings');
  await page.locator('#preferences').waitFor();
  if (!telegram) await page.locator('#channels form').waitFor();
  const refresh = () => page.locator('#channels [data-refresh]').click();
  const link = async () => {
    await page.locator('#channels form input').fill('123');
    await page.locator('#channels form button').click();
  };
  return { page, channels, handlers, calls, refresh, link };
}

for (const locale of locales) test('Web settings in ' + locale + ' at 320px', async t => {
  const { page, link, calls } = await dashboard(t, locale);
  const panel = page.locator('#channels');
  for (const kind of kinds) {
    assert.equal(await panel.getByRole('checkbox', { name: words[locale]['channels.' + kind], exact: true }).count(), 1);
  }
  await link();
  const dialog = page.locator('#telegram-proof');
  await dialog.waitFor();
  assert.deepEqual(calls.at(-1), { action: 'link-telegram', payload: { telegramID: '123' } });
  assert.equal(await dialog.locator('code').textContent(), '/link ' + proof);
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
  assert.equal(await dialog.evaluate(el => el.scrollWidth <= el.clientWidth), true);
  await dialog.locator('[data-copy]').click();
  assert.equal(await page.evaluate(() => window.copied), '/link ' + proof);
  assert.equal(await page.evaluate(() => JSON.stringify([localStorage, sessionStorage, location.href]).includes(window.copied.slice(6))), false);
  await dialog.locator('[data-close]').click();
  assert.equal(await dialog.locator('code').textContent(), '');
});

test('Subscriptions are scoped to one destination, roll back on failure, and reload on success', async t => {
  const { page, channels, handlers, calls, refresh } = await dashboard(t);
  const input = page.locator('#channel-7-day');
  handlers.subscription = () => 403;
  await input.click();
  await page.locator('#channels .error').waitFor();
  assert.equal(await input.isChecked(), true);
  channels.destinations.push({ id: 8, channel: 'telegram', instance: 'default', enabled: { day: true } });
  handlers.subscription = () => {
    channels.destinations[0].enabled.day = false;
    return { ok: true };
  };
  await input.click();
  await page.locator('#channel-8-day').waitFor();
  assert.deepEqual(calls.at(-2), { action: 'subscription', payload: { id: 7, kind: 'day', enabled: false } });
  assert.equal(await input.isChecked(), false);
  assert.equal(await page.locator('#channel-8-day').isChecked(), true);
  channels.telegramEnabled = false;
  await refresh();
  await page.locator('#channels form').waitFor({ state: 'detached' });
  assert.equal(await input.count(), 1);
});

test('Only a secondary account can be unlinked, with explicit confirmation', async t => {
  const { page, channels, handlers, calls, refresh } = await dashboard(t);
  channels.telegramID = '123';
  channels.canLink = false;
  await refresh();
  await page.getByText(words.en['channels.primary']).waitFor();
  const button = page.locator('#channels [data-unlink]');
  assert.equal(await button.count(), 0);
  channels.canLink = true;
  await refresh();
  page.once('dialog', dialog => dialog.dismiss());
  await button.click();
  assert.equal(calls.some(c => c.action === 'unlink-telegram'), false);
  handlers['unlink-telegram'] = () => {
    channels.telegramID = '';
    return { ok: true };
  };
  page.once('dialog', dialog => dialog.accept());
  await button.click();
  await page.locator('#channels form').waitFor();
  assert.deepEqual(calls.at(-2), { action: 'unlink-telegram', payload: { telegramID: '123' } });
});

test('Back navigation hides the proof and logout invalidates an in-flight reply', async t => {
  const { page, handlers, link } = await dashboard(t);
  const dialog = page.locator('#telegram-proof');
  await link();
  await dialog.waitFor();
  await page.evaluate(() => {
    dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true }));
    dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true }));
  });
  assert.equal(await dialog.locator('code').textContent(), '');
  const deferred = Promise.withResolvers();
  handlers['link-telegram'] = () => deferred.promise;
  await link();
  await page.locator('[data-sign-out]').click();
  deferred.resolve({ proof });
  await page.locator('#channels form button:enabled').waitFor();
  assert.equal(await dialog.locator('code').textContent(), '');
  assert.equal(await dialog.isVisible(), false);
});

test('Telegram Mini App never requests channels or renders a link command', async t => {
  const { page, calls } = await dashboard(t, 'en', true);
  assert.equal(await page.locator('#channels').count(), 0);
  assert.equal(calls.some(c => c.action === 'channels'), false);
});

test('Escape and expiry erase the command, and refresh failures preserve saved choices', async t => {
  const { page, handlers, link } = await dashboard(t);
  const dialog = page.locator('#telegram-proof');
  await page.clock.install();
  await link();
  await dialog.waitFor();
  await page.keyboard.press('Escape');
  assert.equal(await dialog.locator('code').textContent(), '');
  await link();
  await dialog.waitFor();
  await page.clock.fastForward(300_001);
  assert.equal(await dialog.locator('code').textContent(), '');
  assert.equal(await dialog.isVisible(), false);
  handlers.subscription = () => ({ ok: true });
  handlers.channels = () => 503;
  const input = page.locator('#channel-7-day');
  await input.click();
  await page.locator('#channels .error').waitFor();
  assert.equal(await input.isChecked(), false);
});

test('Link refusals give recovery instructions and never reveal an old command', async t => {
  const { page, handlers, link } = await dashboard(t);
  const dialog = page.locator('#telegram-proof');
  await link();
  await dialog.waitFor();
  await dialog.evaluate(el => el.close());
  handlers['link-telegram'] = () => 403;
  await link();
  await page.getByText(words.en['channels.rejected']).waitFor();
  assert.equal(await dialog.locator('code').textContent(), '');
  assert.equal(await dialog.isVisible(), false);
});
