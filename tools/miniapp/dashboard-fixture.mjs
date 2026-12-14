import { before, after } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';

const { chromium } = createRequire(new URL('../browser-session/package.json', import.meta.url))('playwright');
export const locales = ['en', 'pl', 'ru', 'be', 'uk'];
const read = path => readFileSync(new URL(path, import.meta.url));
export const words = Object.fromEntries(locales.map(lang => [lang, JSON.parse(read('../../internal/i18n/web/' + lang + '.json'))]));
const binding = 'a'.repeat(64);
export const proof = 'A'.repeat(26);
export const kinds = ['slots_found', 'confirmed', 'confirmed_watch_kept', 'unknown', 'day', 'two_hours', 'reconnect_required'];
let browser;
before(async () => { browser = await chromium.launch({ chromiumSandbox: true }); });
after(async () => { await browser?.close(); });

export async function dashboardPage(t, locale = 'en', telegram = false, start = '') {
  const context = await browser.newContext({ viewport: { width: 320, height: 720 } });
  const page = await context.newPage();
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
    schedule: () => ({ AsOf: new Date().toISOString(), SelectedWatchID: 0, TotalUnique: 0, WatchCounts: [],
      Matched: { Slots: 0, Days: 0, Doctors: 0, Facilities: 0 }, Days: [], Doctors: [], Facilities: [], Slots: [], More: false }),
    load: () => ({ Watches: [], Bookings: [], Locale: locale, CityID: 1, AccountStatus: 'connected' }),
    channels: () => channels,
    'link-telegram': () => ({ proof }),
  };
  t.after(async () => {
    await context.close();
    assert.deepEqual(errors, []);
  });
  page.on('pageerror', e => errors.push(e.message));
  await page.addInitScript(([tg, start]) => {
    if (tg) window.Telegram = { WebApp: { initData: 'fixture', initDataUnsafe: { start_param: start },
      BackButton: { show() {}, hide() {}, onClick(fn) { window.tgBack = fn; }, offClick() { delete window.tgBack; } },
      colorScheme: 'dark',
      onEvent(name, fn) { if (name === 'themeChanged') window.changeTheme = fn; },
      setHeaderColor(color) { window.headerColor = color; },
      setBackgroundColor(color) { window.backgroundColor = color; },
      setBottomBarColor(color) { window.barColor = color; },
      ready() {}, expand() {} } };
    Object.defineProperty(navigator, 'clipboard', { value: { writeText: value => { window.copied = value; } } });
  }, [telegram, start]);
  await context.route('**/*', async route => {
    const req = route.request();
    const url = new URL(req.url());
    if (url.origin !== 'https://watcher.test' || /\/id\b|\/link\b(?!-telegram)|A{26}/.test(decodeURIComponent(url.href))) {
      errors.push('invalid request URL');
      return route.abort();
    }
    const path = url.pathname;
    if (path === '/i18n.js') return route.fulfill({ contentType: 'text/javascript', body: 'export default ' + JSON.stringify(words) });
    if (!path.startsWith('/api/dashboard/')) {
      const file = path === '/app' || path === '/mini' ? '/dashboard.html' : path === '/' ? '/index.html' : path;
      return route.fulfill({ path: new URL('./web' + file, import.meta.url).pathname });
    }
    const action = path.slice('/api/dashboard/'.length);
    if (!handlers[action] || req.method() !== 'POST' ||
        (telegram && (action === 'auth' ? req.headers()['x-telegram-init-data'] !== 'fixture' : req.headers().authorization !== 'Bearer fixture')) ||
        (!telegram && action !== 'web/session' && req.headers()['x-watcher-web-session'] !== binding)) {
      errors.push(action);
      return route.abort();
    }
    const payload = req.postDataJSON();
    calls.push({ action, payload });
    const data = await handlers[action](payload);
    return route.fulfill(typeof data === 'number' ? { status: data } : { json: data });
  });
  return { page, channels, handlers, calls };
}
