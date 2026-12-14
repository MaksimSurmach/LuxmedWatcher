// Run with node --test tools/miniapp/channels.test.mjs after installing
// tools/browser-session dependencies and its Playwright Chromium.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { dashboardPage, locales, proof, kinds, words } from './dashboard-fixture.mjs';

async function dashboard(t, locale = 'en', telegram = false) {
  const { page, channels, handlers, calls } = await dashboardPage(t, locale, telegram);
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

test('Connect a verified target, disconnect it and download only confirmed calendar events', async t => {
  const { page, channels, handlers, refresh } = await dashboard(t);
  channels.available = ['email'];
  handlers['connect-notification'] = ({ channel }) => {
    assert.equal(channel, 'email');
    channels.destinations.push({ id: 8, channel, instance: 'configured', enabled: { day: true } });
    return { id: 8 };
  };
  handlers['disconnect-notification'] = ({ id }) => {
    assert.equal(id, 8);
    channels.destinations.pop();
    return { ok: true };
  };
  await refresh();
  const connect = page.getByRole('button', { name: 'Connect Email' });
  await connect.click();
  await page.locator('#channels [data-disconnect]').click();
  await connect.waitFor();

  const load = handlers.load;
  const visit = { ID: 16, Status: 'confirmed', DateTime: '2034-05-01T10:00:00+02:00', Service: 'A,B',
    Doctor: 'line\r\nBEGIN:VEVENT', Place: 'Ł'.repeat(80) };
  handlers.load = () => ({ ...load(), Bookings: [visit, { ...visit, ID: 17, Status: 'unknown' }] });
  await page.goto('https://watcher.test/app?tab=visits');
  const download = page.waitForEvent('download');
  await page.locator('[data-calendar]').click();
  assert.equal(await page.locator('[data-calendar]').count(), 1);
  const stream = await (await download).createReadStream();
  let ics = '';
  stream.setEncoding('utf8');
  for await (const chunk of stream) ics += chunk;
  assert.ok(ics.includes('DTSTART:20340501T080000Z\r\n'));
  assert.ok(ics.includes('SUMMARY:A\\,B\r\n'));
  assert.ok(ics.includes('DESCRIPTION:line\\nBEGIN:VEVENT\r\n'));
  assert.ok(ics.split('\r\n').every(line => Buffer.byteLength(line) <= 75));
});

test('Web Push offers to reconnect a lost browser subscription without prompting on load', async t => {
  const { page, channels, handlers } = await dashboardPage(t);
  channels.pushKey = 'AQID';
  channels.destinations.push({ id: 8, channel: 'webpush', instance: 'browser', enabled: { day: true } });
  await page.addInitScript(() => {
    localStorage.setItem('watcher.push.destination', '8');
    window.prompts = 0;
    Notification.requestPermission = async () => { window.prompts++; return 'granted'; };
    let subscription = null;
    const registration = { pushManager: {
      getSubscription: async () => subscription,
      subscribe: async () => subscription = {
        toJSON: () => ({ endpoint: 'fixture', keys: {} }),
        options: { applicationServerKey: new Uint8Array([1, 2, 3]).buffer },
      },
    } };
    Object.defineProperty(navigator, 'serviceWorker', { value: {
      getRegistration: async () => registration, register: async () => registration, ready: Promise.resolve(registration),
    } });
  });
  handlers['connect-notification'] = ({ channel, subscription }) => {
    assert.equal(channel, 'webpush');
    assert.equal(subscription.endpoint, 'fixture');
    return { id: 8 };
  };
  await page.goto('https://watcher.test/app?tab=notifications');
  const enable = page.getByRole('button', { name: words.en['channels.push'], exact: true });
  await enable.waitFor();
  assert.equal(await page.evaluate(() => window.prompts), 0);
  await enable.click();
  await page.locator('#channel-8-day').waitFor();
  await enable.waitFor({ state: 'detached' });
  assert.equal(await page.evaluate(() => window.prompts), 1);
});
