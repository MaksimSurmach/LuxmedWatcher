import { test } from 'node:test';
import assert from 'node:assert/strict';
import { dashboardPage, locales } from './dashboard-fixture.mjs';
import { emptySelection, groupSlots, neighbours, remainingInDay, requestBody, warsawDate } from './web/features/schedule-model.js';

const day = '2038-01-01';
const slot = (ID, minute, fields = {}) => ({
  ID, WatchID: 4, DoctorID: 7, FacilityID: 12, Service: 'Echo', Doctor: 'Anna Nowak', Facility: 'Centrum',
  Address: 'ul. Postępu 21C', DateTime: day + 'T08:' + String(minute).padStart(2, '0') + ':00+01:00', ...fields,
});

test('Calendar uses Warsaw even on a device in another zone', () => {
  assert.equal(warsawDate('2037-12-31T23:15:00Z'), day);
  assert.equal(warsawDate('2026-03-29T22:15:00Z'), '2026-03-30');
  assert.equal(warsawDate('2026-10-25T22:15:00Z'), '2026-10-25');
});

test('Dates and rows preserve IDs across page boundaries and ambiguous addresses', () => {
  const slots = [slot(3, 10), slot(1, 0), slot(2, 5, { DoctorID: 8 }), slot(3, 10),
    slot(4, 20, { Address: 'Prosta 51' }), slot(5, 25, { DoctorID: 0 }), slot(6, 30, { DoctorID: 0 })];
  const [first] = groupSlots(slots);
  assert.deepEqual(first.rows.map(row => row.slots.map(s => s.ID)), [[1, 3], [2], [4], [5], [6]]);
  assert.equal(remainingInDay([{ Date: day, Count: 29 }], slots), 23);
  assert.deepEqual(neighbours([...slots.slice(0, 3), slot(12, 4, { WatchID: 9 })], slots[2], 3, 0).map(s => s.ID), [1, 3]);
});

test('Omitted filters differ from unnamed providers and cursor repeats the selection', () => {
  assert.deepEqual(requestBody(emptySelection()), {});
  const After = { View: 'case', Offset: 24 };
  const filter = { WatchID: 4, DoctorID: 0, FacilityID: 0, Day: day, Period: 'am' };
  assert.deepEqual(requestBody(filter, After), { ...filter, After });
});

const otherDay = '2038-01-03';
const appointment = slot(1, 15);
const another = slot(2, 30);
const next = { View: 'case', Offset: 1 };

function schedule(Slots = [appointment], properties = {}) {
  return {
    AsOf: day + 'T07:30:00+01:00', SelectedWatchID: 4, TotalUnique: 2,
    WatchCounts: [{ WatchID: 4, Count: 2 }, { WatchID: 5, Count: 0 }],
    Days: [{ Date: day, Count: 2 }], Matched: { Slots: 2, Days: 1, Doctors: 1, Facilities: 1 },
    Doctors: [{ ID: 7, Name: appointment.Doctor }],
    Facilities: [{ ID: 12, Name: appointment.Facility, Address: appointment.Address }],
    Slots, More: false, ...properties,
  };
}

async function setup(t, { locale = 'en', telegram = false, start = '', service = 'Echo' } = {}) {
  const ctx = await dashboardPage(t, locale, telegram, start);
  const watch = {
    ID: 4, ConfigVersion: 3, ServiceName: service, ServiceID: 7, CityName: 'Warszawa', CityID: 1, NextDays: 14,
    Status: 'active', LastSuccessAt: day + 'T07:28:00+01:00', CheckIntervalSeconds: 600, TimeWindows: [],
  };
  ctx.handlers.load = () => ({
    Locale: locale, CityID: 1, AccountStatus: 'connected', Booking: true, Bookings: [],
    Watches: [watch, { ...watch, ID: 5, Status: 'paused', ServiceName: 'USG' }],
  });
  ctx.handlers.schedule = () => schedule([appointment, another]);
  ctx.page.setDefaultTimeout(4500);
  ctx.open = async (path = telegram ? '/mini' : '/app') => {
    await ctx.page.goto('https://watcher.test' + path);
    await ctx.page.locator('[data-slot="1"]').waitFor();
  };
  return ctx;
}

for (const locale of locales) test('Schedule fits compact and wide layouts in ' + locale, async t => {
  const { page, open } = await setup(t, { locale, service: 'Konsultacja kardiologiczna z badaniem echokardiograficznym' });
  await open();
  for (const width of [320, 360, 390, 759, 760, 761, 768, 929, 930, 931, 1149, 1150, 1151, 1440]) {
    await page.setViewportSize({ width, height: 844 });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'overflow at ' + width);
    assert.equal(await page.locator('[data-watch-select]').isVisible(), width <= 930);
    if (width <= 390) {
      const picker = page.locator('[data-watch-select]');
      const title = await page.locator('#watch-title').boundingBox();
      const bounds = await picker.boundingBox();
      assert.ok(bounds.height >= 44 && bounds.y <= title.y && bounds.y + bounds.height >= title.y + title.height,
        'the service heading is the selector at ' + width);
      assert.equal(await page.locator('.filter').evaluateAll(filters => filters.every(filter => {
        const label = filter.querySelector('span');
        return label.textContent === filter.querySelector('select').selectedOptions[0].textContent &&
          label.scrollWidth <= label.clientWidth && label.scrollHeight <= label.clientHeight;
      })), true, 'clipped filter at ' + width);
    }
    const box = await page.locator('[data-slot="1"]').boundingBox();
    assert.ok(box.width >= 44 && box.height >= 44, 'small time button at ' + width);
    const pause = await page.locator('[data-pause]').boundingBox();
    const settings = await page.locator('[data-settings]').boundingBox();
    assert.ok(pause && pause.height >= 44 && settings.width >= 44 && settings.height >= 44, 'small search command at ' + width);
    if (width <= 760) {
      const heading = await page.locator('.watch-heading').boundingBox();
      assert.ok(pause.y >= heading.y + heading.height, 'pause collides with the service name at ' + width);
      assert.equal(await page.locator('.page-meta .wide').isVisible(), false, 'unlabelled snapshot time at ' + width);
    }
  }
  await page.emulateMedia({ colorScheme: 'dark', reducedMotion: 'reduce' });
  const button = page.locator('[data-slot="1"]');
  assert.match(await button.getAttribute('aria-label'), /Anna Nowak/);
  await button.focus();
  await page.keyboard.press('Enter');
  await page.locator('#booking[open]').waitFor();
  assert.match(await page.locator('#booking').innerText(), /Postępu/);
  await page.keyboard.press('Escape');
  await page.locator('#booking[open]').waitFor({ state: 'detached' });
  assert.equal(await button.evaluate(el => document.activeElement === el), true);
});

test('Same-day continuation, next days and back keep the original selection', async t => {
  const { page, handlers, open, calls } = await setup(t);
  const later = slot(3, 10, { DateTime: otherDay + 'T08:10:00+01:00' });
  const Days = [{ Date: day, Count: 2 }, { Date: otherDay, Count: 1 }];
  handlers.schedule = ({ After }) => {
    if (!After) return schedule([appointment], { Days, More: true, Next: next });
    if (After.Offset === 1) return schedule([another], { Days, More: true, Next: { ...next, Offset: 2 } });
    return schedule([later], { Days });
  };
  await open();
  await page.locator('[data-page=day]').click();
  await page.locator('[data-slot="2"]').waitFor();
  assert.deepEqual(calls.filter(c => c.action === 'schedule').at(-1).payload, { WatchID: 4, After: next });
  assert.equal(await page.locator('[data-slot]').count(), 2);
  await page.locator('[data-page=next]').click();
  await page.locator('[data-slot="3"]').waitFor();
  assert.equal(await page.locator('[data-slot]').count(), 1);
  await page.locator('[data-page=prev]').click();
  await page.locator('[data-slot="1"]').waitFor();
  assert.equal(await page.locator('[data-slot]').count(), 2);
});

test('A denied continuation clears previously rendered appointments', async t => {
  const { page, handlers, open } = await setup(t);
  handlers.schedule = ({ After }) => After ? 403 : schedule([appointment], { More: true, Next: next });
  await open();
  await page.locator('[data-page=day]').click();
  await page.locator('[data-retry]').first().waitFor();
  assert.equal(await page.locator('[data-slot]').count(), 0);
});

test('A stale cursor restarts with the current filters. Switching searches clears them', async t => {
  const { page, handlers, open, calls } = await setup(t);
  let expired = false;
  handlers.schedule = ({ WatchID, DoctorID, After }) => {
    if (WatchID === 5) return schedule([], { SelectedWatchID: 5, Days: [], Doctors: [], Facilities: [] });
    if (After) { expired = true; return 404; }
    if (expired) return schedule([another]);
    return schedule([appointment], { More: !!DoctorID, Next: next });
  };
  await open();
  await page.locator('[data-filter=doctor]').selectOption('7');
  await page.locator('[data-page=day]').click();
  await page.locator('[data-slot="2"]').waitFor();
  assert.deepEqual(calls.filter(c => c.action === 'schedule').at(-1).payload, { WatchID: 4, DoctorID: 7 });
  await page.locator('[data-watch-select]').selectOption('5');
  await page.locator('[data-resume]').waitFor();
  assert.deepEqual(calls.filter(c => c.action === 'schedule').at(-1).payload, { WatchID: 5 });
  assert.equal(await page.locator('[data-slot]').count(), 0);
});

for (const path of ['/app', '/mini']) test('Telegram opens only the verified linked time on ' + path, async t => {
  const { page, open, handlers, calls } = await setup(t, { telegram: true, start: 'slot-2-' + day });
  handlers.history = () => ({ Linked: another, Slots: [appointment] });
  await open(path);
  const dialog = page.locator('#booking[open]');
  await dialog.waitFor();
  assert.match(await dialog.innerText(), /08:30/);
  assert.deepEqual(calls.find(c => c.action === 'history').payload, { Day: day, SlotID: 2 });
  assert.ok(!calls.some(c => c.action === 'web/session'));
  await page.evaluate(() => window.tgBack());
  await dialog.waitFor({ state: 'detached' });
});

test('Missing Telegram time never substitutes the nearest one', async t => {
  const { page, handlers, open } = await setup(t, { telegram: true, start: 'slot-9-' + day });
  handlers.history = () => ({ Slots: [appointment] });
  await open();
  await page.locator('[data-notices] > *').first().waitFor();
  assert.equal(await page.locator('#booking[open]').count(), 0);
});

test('Unsigned /mini cannot silently use a browser session', async t => {
  const { page, calls } = await dashboardPage(t);
  await page.goto('https://watcher.test/mini');
  await page.locator('#boot').waitFor({ state: 'hidden' });
  assert.deepEqual(calls, []);
});

test('A later filter wins even if the previous response arrives last', async t => {
  const { page, handlers, open } = await setup(t);
  const old = Promise.withResolvers();
  const started = Promise.withResolvers();
  handlers.schedule = ({ Period }) => {
    if (Period === 'am') {
      started.resolve();
      return old.promise;
    }
    return Period ? schedule([], { Days: [], Matched: { Slots: 0, Days: 0, Doctors: 0, Facilities: 0 } }) : schedule();
  };
  await open();
  const period = page.locator('[data-filter=period]');
  await period.selectOption('am');
  await started.promise;
  await period.selectOption('eve');
  await page.locator('#schedule [data-reset]').waitFor();
  old.resolve(schedule([another]));
  await page.locator('#schedule [data-reset]').click();
  await page.locator('[data-slot="1"]').waitFor();
  assert.equal(await page.locator('[data-slot="2"]').count(), 0);
});

test('A failed filter never presents the previous results under the new selection', async t => {
  const { page, open, handlers } = await setup(t, { telegram: true });
  await open();
  handlers.schedule = () => 503;
  await page.locator('[data-filter=period]').selectOption('eve');
  await page.locator('[data-retry]').first().waitFor();
  assert.equal(await page.locator('[data-slot]').count(), 0);
  assert.equal(await page.locator('[data-matched]').textContent(), '');
  assert.equal(await page.locator('[data-filter=period]').inputValue(), 'eve');
});

test('Failed refresh keeps the last snapshot but blocks booking until recovery', async t => {
  const { page, handlers, open } = await setup(t);
  await open();
  handlers.schedule = () => 503;
  await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
  await page.locator('[data-retry]').first().waitFor();
  assert.equal(await page.locator('[data-slot="1"]').isDisabled(), true);
  handlers.schedule = () => schedule([another]);
  await page.locator('[data-retry]').first().click();
  await page.locator('[data-slot="2"]:enabled').waitFor();
  assert.equal(await page.locator('[data-slot="1"]').count(), 0);
});

test('A successful pause followed by a failed snapshot disables the previous times and commands', async t => {
  const { page, handlers, open } = await setup(t);
  await page.setViewportSize({ width: 1440, height: 900 });
  await open();
  handlers.status = () => 204;
  handlers.load = () => 503;
  await Promise.all([
    page.waitForResponse(r => r.url().endsWith('/load')),
    page.locator('[data-pause]').click(),
  ]);
  await page.locator('[data-retry]').first().waitFor();
  assert.equal(await page.locator('[data-slot="1"]').isDisabled(), true);
  assert.equal(await page.locator('[data-pause]').isDisabled(), true);
  assert.equal(await page.locator('[data-settings]').isDisabled(), true);
});

test('A stale pause reloads the watch, never retries the mutation', async t => {
  const { page, handlers, open, calls } = await setup(t);
  await page.setViewportSize({ width: 1440, height: 900 });
  handlers.status = () => 412;
  await open();
  await Promise.all([
    page.waitForResponse(r => r.url().endsWith('/schedule')),
    page.locator('[data-pause]').click(),
  ]);
  assert.deepEqual(calls.filter(c => c.action === 'status').map(c => c.payload), [{ ID: 4, ConfigVersion: 3, Status: 'paused' }]);
  assert.equal(calls.filter(c => c.action === 'load').length, 2);
});

test('Switching searches during the read after a pause still applies the paused state', async t => {
  const { page, handlers, open, calls } = await setup(t);
  await page.setViewportSize({ width: 1440, height: 900 });
  const original = handlers.load;
  let paused = false;
  let blocked = false;
  const started = Promise.withResolvers();
  const hold = Promise.withResolvers();
  handlers.status = () => { paused = true; return 204; };
  handlers.load = () => {
    const state = original();
    if (!paused) return state;
    state.Watches[0].Status = 'paused';
    if (blocked) return state;
    blocked = true;
    started.resolve();
    return hold.promise;
  };
  handlers.schedule = ({ WatchID }) => WatchID === 5 ? schedule([], { SelectedWatchID: 5, Days: [], Doctors: [], Facilities: [] }) : schedule();
  await open();
  await page.locator('[data-pause]').click();
  await started.promise;
  await page.locator('[data-watch-id="5"]').click();
  await page.locator('[data-watch-id="4"] b[data-state="paused"]').waitFor();
  hold.resolve(original());
  assert.equal(calls.filter(c => c.action === 'status').length, 1);
  assert.equal(calls.filter(c => c.action === 'load').length, 3);
  assert.deepEqual(calls.filter(c => c.action === 'schedule').at(-1).payload, { WatchID: 5 });
});

test('Auto-booking consent names the exact search conditions', async t => {
  const { page, open, calls } = await setup(t);
  await open();
  await page.locator('[data-settings]').click();
  await page.locator('.watch-sheet [data-autobook]').click();
  const dialog = page.locator('#booking[open]');
  await dialog.waitFor();
  const shown = await dialog.innerText();
  assert.match(shown, /Echo/);
  assert.match(shown, /Warszawa · .*14/);
  assert.equal(calls.some(c => c.action === 'autobook'), false);
  assert.equal(await dialog.locator('.sheet-facts dd').count(), 4);
  await page.keyboard.press('Escape');
  await page.locator('[data-slot="1"]').click();
  await dialog.locator('.booking-facts').waitFor();
  assert.match(await dialog.innerText(), /08:15/);
});

test('A lost booking response reads the committed status exactly once without a second submission', async t => {
  const { page, handlers, open, calls } = await setup(t);
  handlers.book = () => 503;
  handlers['booking-status'] = () => ({ ID: 82, Status: 'confirmed', Reminders: false });
  await open();
  await page.locator('[data-slot="1"]').click();
  await page.locator('#booking-open').click();
  await page.locator('#booking-note[data-kind="confirmed"]').waitFor();
  assert.deepEqual(calls.filter(c => c.action.startsWith('book')).map(c => [c.action, c.payload]),
    [['book', { ID: 1 }], ['booking-status', { ID: 1 }]]);
});

for (const result of ['unknown', 'taken', 'pending', 503]) test('Double booking click and outcome ' + result, async t => {
  const { page, handlers, open, calls } = await setup(t);
  handlers['booking-status'] = () => 404;
  handlers.book = () => typeof result === 'number' ? result : { Status: result };
  await open();
  await page.locator('[data-slot="1"]').click();
  await page.locator('#booking-open').evaluate(button => { button.click(); button.click(); });
  if (result === 'taken') {
    await page.locator('[data-near="2"]').waitFor();
    await page.locator('[data-near="2"]').click();
    assert.match(await page.locator('#booking').innerText(), /08:30/);
  } else {
    await page.locator('#booking-note.outcome').waitFor();
    assert.equal(await page.locator('#booking-reminders').isVisible(), false);
  }
  assert.deepEqual(calls.filter(c => c.action === 'book').map(c => c.payload), [{ ID: 1 }]);
});

test('Revoking a Telegram session clears rendered appointments and closes confirmation', async t => {
  const { page, handlers, open } = await setup(t, { telegram: true });
  await open();
  handlers.load = () => 403;
  await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
  await page.locator('[data-slot]').first().waitFor({ state: 'detached' });
  assert.equal(await page.locator('#topbar').isVisible(), false);
  assert.doesNotMatch(await page.locator('body').innerText(), /Anna Nowak|Postępu/);
});

test('A failed state read cannot leave a previous snapshot bookable', async t => {
  const { page, open, handlers } = await setup(t);
  await open();
  handlers.load = () => 503;
  await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
  await page.locator('[data-retry]').first().waitFor();
  assert.equal(await page.locator('[data-slot="1"]').isDisabled(), true);
});

test('No slot from a failed filter survives under a different search', async t => {
  const { page, open, handlers } = await setup(t);
  await open();
  handlers.schedule = () => 503;
  await page.locator('[data-watch-select]').selectOption('5');
  await page.locator('[data-retry]').first().waitFor();
  assert.equal(await page.locator('[data-slot]').count(), 0);
});

test('An unavailable schedule cannot open a linked confirmation', async t => {
  const { page, handlers } = await setup(t, { telegram: true, start: 'slot-2-' + day });
  handlers.history = () => ({ Linked: another });
  handlers.schedule = () => 503;
  await page.goto('https://watcher.test/mini');
  await page.locator('[data-retry]').first().waitFor();
  assert.equal(await page.locator('#booking[open]').count(), 0);
});

test('Switching services disables commands until the new selection loads', async t => {
  const { page, open, handlers, calls } = await setup(t);
  const original = handlers.load;
  handlers.load = () => {
    const state = original();
    state.Watches[1].Status = 'active';
    return state;
  };
  const delayed = Promise.withResolvers();
  handlers.schedule = ({ WatchID }) => WatchID === 5 ? delayed.promise : schedule();
  await page.setViewportSize({ width: 1440, height: 900 });
  await open();
  await page.locator('[data-watch-id="5"]').click();
  assert.equal(await page.locator('#watch-title').textContent(), 'USG');
  assert.equal(await page.locator('[data-pause]').isDisabled(), true);
  assert.equal(await page.locator('[data-settings]').isDisabled(), true);
  assert.equal(await page.locator('[data-slot]').count(), 0);
  assert.equal(calls.some(c => c.action === 'status'), false);
  delayed.resolve(schedule([], { SelectedWatchID: 5 }));
  await page.locator('[data-pause]:enabled').waitFor();
});

for (const status of ['needs_login', 'search_paused']) test('Blocked account ' + status + ' disables visible slots', async t => {
  const { page, handlers, open } = await setup(t);
  const original = handlers.load;
  handlers.load = () => ({ ...original(), AccountStatus: status });
  await open();
  assert.equal(await page.locator('[data-slot="1"]').isDisabled(), true);
});

test('A revision change invalidates a continuation even with the same count and first page', async t => {
  const { page, handlers, open } = await setup(t);
  const load = handlers.load;
  let version = 3;
  let revision = 'original';
  handlers.load = () => {
    const state = load();
    state.Watches[0].ConfigVersion = version;
    return state;
  };
  handlers.schedule = ({ After }) => schedule([After ? another : appointment], {
    ConfigVersion: version, Revision: revision, More: !After, Next: After ? null : next,
  });
  await open();
  await page.locator('[data-page=day]').click();
  await page.locator('[data-slot="2"]').waitFor();
  revision = 'replacement';
  await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
  await page.locator('[data-updates]').waitFor();
  assert.equal(await page.locator('[data-slot="2"]').isDisabled(), true);
  version++;
  await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
  await page.locator('[data-slot="2"]').waitFor({ state: 'detached' });
  assert.equal(await page.locator('[data-slot="1"]').isEnabled(), true);
});

test('Two taken times cannot suggest each other again', async t => {
  const { page, handlers, open } = await setup(t);
  handlers.book = () => ({ Status: 'taken' });
  await open();
  await page.locator('[data-slot="1"]').click();
  await page.locator('#booking-open').click();
  await page.locator('[data-near="2"]').click();
  await page.locator('#booking-open').click();
  await page.locator('#booking-open').waitFor({ state: 'hidden' });
  assert.equal(await page.locator('[data-near]').count(), 0);
});

for (const action of ['check', 'watch', 'status']) test('Conflict closes stale ' + action + ' controls and loads the new version', async t => {
  const { page, open, handlers, calls } = await setup(t);
  const load = handlers.load;
  let version = 3;
  handlers.load = () => {
    const state = load();
    state.Watches[0].ConfigVersion = version;
    return { ...state, MinimumMinutes: 2, DefaultMinutes: 10 };
  };
  handlers.providers = () => ({ Doctors: [], Facilities: [] });
  handlers[action] = () => { version = 4; return action === 'status' ? 428 : 412; };
  await open();
  await page.locator('[data-settings]').click();
  if (action === 'check') {
    await page.locator('[data-check]').click();
  } else {
    await page.locator('.watch-sheet [data-edit]').click();
    if (action === 'status') page.once('dialog', dialog => dialog.accept());
    await page.locator(action === 'watch' ? '#save' : '#delete').click();
  }
  await page.locator('.watch-sheet, .wizard').first().waitFor({ state: 'detached' });
  await page.locator('[data-settings]:enabled').waitFor();
  await page.locator('#announcement:not(:empty)').waitFor();
  assert.deepEqual(calls.filter(c => c.action === action).map(c => c.payload.ConfigVersion), [3]);
  assert.equal(calls.filter(c => c.action === 'load').length, 2);
});

test('A late session warning also blocks an already open booking sheet', async t => {
  const { page, open, handlers, calls } = await setup(t);
  await open();
  const original = handlers.load;
  const refresh = Promise.withResolvers();
  handlers.load = () => refresh.promise;
  await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
  await page.locator('[data-slot="1"]').click();
  await page.locator('#booking[open]').waitFor();
  refresh.resolve({ ...original(), AccountStatus: 'needs_login' });
  await page.locator('[data-slot="1"]:disabled').waitFor();
  await page.locator('#booking-open').click();
  await page.locator('#booking[open]').waitFor({ state: 'detached' });
  assert.equal(calls.some(c => c.action === 'book'), false);
});

async function openAppearance(page) {
  await page.locator('[data-tab=settings]:visible').first().click();
  await page.locator('.appearance').waitFor();
}

async function expectScheme(page, mode, scheme) {
  await page.locator(`html[data-appearance="${mode}"][data-theme="${scheme}"]`).waitFor();
  const actual = await page.evaluate(() => {
    const css = getComputedStyle(document.documentElement);
    return [css.colorScheme, css.getPropertyValue('--paper').trim(), document.querySelector('meta[name=theme-color]').content];
  });
  const color = scheme === 'dark' ? '#0d1b20' : '#f3faf9';
  assert.deepEqual(actual, [scheme, color, color]);
}

test('Theme is immediate, keyboard accessible, local and restored before dashboard data', async t => {
  const { page, open, calls, handlers } = await setup(t, { locale: 'pl' });
  await page.emulateMedia({ colorScheme: 'dark' });
  await open();
  await expectScheme(page, 'auto', 'dark');
  await openAppearance(page);
  await page.getByRole('radio', { name: 'Auto' }).focus();
  await page.keyboard.press('ArrowRight');
  await expectScheme(page, 'light', 'light');
  await page.getByRole('radio', { name: 'Ciemny' }).check();
  await page.emulateMedia({ colorScheme: 'light' });
  await expectScheme(page, 'dark', 'dark');
  assert.equal(calls.some(c => c.action === 'settings'), false);
  const load = handlers.load;
  let schemeAtLoad;
  handlers.load = async () => {
    schemeAtLoad = await page.evaluate(() => document.documentElement.dataset.theme);
    return load();
  };
  await page.reload({ waitUntil: 'domcontentloaded' });
  await expectScheme(page, 'dark', 'dark');
  await openAppearance(page);
  assert.equal(schemeAtLoad, 'dark');
  assert.ok(await page.getByRole('radio', { name: 'Ciemny' }).isChecked());
  await page.getByRole('radio', { name: 'Auto' }).check();
  await expectScheme(page, 'auto', 'light');
  await page.emulateMedia({ colorScheme: 'dark' });
  await expectScheme(page, 'auto', 'dark');
});

test('Auto follows Telegram, a manual choice also colors its bars', async t => {
  const { page, open } = await setup(t, { telegram: true });
  await page.emulateMedia({ colorScheme: 'light' });
  await open();
  await expectScheme(page, 'auto', 'dark');
  await openAppearance(page);
  await page.getByRole('radio', { name: 'Light' }).check();
  await page.evaluate(() => window.changeTheme());
  await expectScheme(page, 'light', 'light');
  assert.deepEqual(await page.evaluate(() => [window.headerColor, window.backgroundColor, window.barColor]),
    ['#f3faf9', '#f3faf9', '#f3faf9']);
  await page.getByRole('radio', { name: 'Auto' }).check();
  await expectScheme(page, 'auto', 'dark');
  await page.evaluate(() => { window.Telegram.WebApp.colorScheme = 'light'; window.changeTheme(); });
  await expectScheme(page, 'auto', 'light');
});

test('Disabled storage leaves a usable theme picker', async t => {
  const { page, open } = await setup(t);
  await page.addInitScript(() => Object.defineProperty(window, 'localStorage', {
    get() { throw new DOMException('Unavailable', 'SecurityError'); },
  }));
  await open();
  await openAppearance(page);
  await page.getByRole('radio', { name: 'Dark' }).check();
  await expectScheme(page, 'dark', 'dark');
});

test('Embedded sign-in inherits the live Telegram scheme before loading the viewer', async t => {
  const { page, open } = await setup(t, { telegram: true });
  await page.emulateMedia({ colorScheme: 'light' });
  await open();
  // Only serve the viewer shell. No sign-in session or provider is needed.
  await page.route('**/boot.js', route => route.fulfill({ contentType: 'text/javascript', body: '' }));
  await page.evaluate(() => {
    const frame = document.createElement('iframe');
    frame.loginSession = {};
    frame.src = '/index.html';
    document.body.append(frame);
  });
  const viewer = page.frameLocator('iframe');
  await viewer.locator('html[data-theme=dark]').waitFor();
  await page.evaluate(() => { window.Telegram.WebApp.colorScheme = 'light'; window.changeTheme(); });
  await viewer.locator('html[data-theme=light]').waitFor();
});

test('Telegram loading screen uses a valid background hint before SDK startup', async t => {
  const { page } = await setup(t);
  await page.emulateMedia({ colorScheme: 'light' });
  await page.route('**/boot.js', route => route.fulfill({ contentType: 'text/javascript', body: '' }));
  for (const [hint, mode] of [['{"bg_color":"#121212"}', 'dark'], ['invalid', 'light']]) {
    const hash = new URLSearchParams({ tgWebAppData: 'fixture', tgWebAppThemeParams: hint });
    await page.goto('https://watcher.test/mini?case=' + mode + '#' + hash);
    await expectScheme(page, 'auto', mode);
  }
});

test('Standalone viewer restores the choice before boot and follows another tab', async t => {
  const { page, open } = await setup(t);
  await open();
  await openAppearance(page);
  await page.getByRole('radio', { name: 'Dark' }).check();
  const viewer = await page.context().newPage();
  await viewer.emulateMedia({ colorScheme: 'light' });
  await viewer.route('**/boot.js', route => route.fulfill({ contentType: 'text/javascript',
    body: 'window.initialTheme = document.documentElement.dataset.theme;' }));
  await viewer.goto('https://watcher.test/');
  assert.equal(await viewer.evaluate(() => window.initialTheme), 'dark');
  await page.getByRole('radio', { name: 'Light' }).check();
  await viewer.locator('html[data-theme=light]').waitFor({ timeout: 3000 });
  await viewer.evaluate(() => localStorage.clear());
  await page.locator('.appearance input[value=auto]:checked').waitFor();
});

test('Unreadable search filters allow deletion only', async t => {
  const { page, handlers } = await setup(t);
  const state = handlers.load();
  Object.assign(state.Watches[0], { Status: 'paused', LastError: 'invalid_filters' });
  handlers.load = () => state;
  handlers.schedule = () => schedule([], { TotalUnique: 0, Days: [] });
  await page.goto('https://watcher.test/app');
  await page.getByText(/saved filters cannot be read/).first().waitFor();
  assert.equal(await page.locator('[data-pause]').isDisabled(), true);
  assert.equal(await page.locator('[data-resume]').count(), 0);
  await page.locator('[data-settings]').click();
  await page.locator('.watch-sheet [data-delete]').waitFor();
  assert.equal(await page.locator('.watch-sheet button').count(), 2);
});

test('Idle Telegram viewer requires a click before creating another session', async t => {
  const { page, handlers, calls } = await dashboardPage(t, 'en', true);
  await page.route('**/vendor/core/**', route => route.fulfill({ contentType: 'text/javascript',
    body: 'export default {}; export function initLogging() {}' }));
  handlers['resume-viewer'] = () => ({ ticket: 'f'.repeat(64) });
  await page.route('**/api/session', route => route.fulfill({ json: { transport: 'cdp', viewerToken: 'fixture' } }));
  let connections = 0;
  await page.routeWebSocket('**/vnc', socket => {
    connections++;
    socket.close({ code: 4001, reason: 'idle' });
  });
  await page.clock.install();
  await page.goto('https://watcher.test/');
  await page.locator('#retry').waitFor();
  await page.clock.fastForward(120_000);
  assert.equal(connections, 1);
  assert.equal(calls.filter(c => c.action === 'resume-viewer').length, 1);
  await page.locator('#retry').click();
  await page.locator('#retry').waitFor();
  assert.equal(connections, 2);
});

test('Clinic location is opt-in and doctor restrictions survive a versioned edit', async t => {
  const { page, open, handlers, calls } = await setup(t, { locale: 'pl' });
  const load = handlers.load;
  handlers.load = () => ({ ...load(), MinimumMinutes: 2, DefaultMinutes: 10 });
  handlers.place = ({ LookupPL }) => ({
    Address: 'Warszawa, Puławska 15',
    Maps: { osm: 'https://www.openstreetmap.org/' },
    Directories: { RankingLekarzy: 'https://www.rankinglekarzy.pl/lekarze/?q=Anna+Nowak', 'Kliniki.pl': 'https://www.kliniki.pl/opinie/?q=Anna+Nowak' },
    Destination: LookupPL ? { Lat: 52.210454, Lon: 21.021491 } : undefined,
  });
  handlers.providers = () => ({ Doctors: [{ ID: 7, LastName: 'A' }, { ID: 8, LastName: 'B' }], Facilities: [] });
  handlers.watch = () => ({ ID: 4, ConfigVersion: 4 });
  await open();
  await page.setViewportSize({ width: 320, height: 800 });
  await page.locator('[data-slot="1"]').click();
  assert.ok(!calls.some(c => c.action === 'place'));
  await page.locator('.place-details summary').click();
  await page.locator('.place-details .geo button').click();
  await page.locator('.place-details input').fill('52.231915, 21.006775');
  assert.match(await page.locator('[data-disclosure]').innerText(), /Anna Nowak/);
  assert.equal(await page.locator('.place-details [href]').count(), 0);
  assert.match(await page.locator('.place-details output').innerText(), /2,59 km/);
  assert.deepEqual(calls.filter(c => c.action === 'place').map(c => c.payload), [{ ID: 1 }, { ID: 1, LookupPL: true }]);
  assert.ok(await page.locator('#booking').evaluate(el => el.scrollWidth <= el.clientWidth));
  await page.keyboard.press('Escape');
  await page.locator('[data-settings]').click();
  await page.locator('.watch-sheet [data-edit]').click();
  await page.locator('[data-goto="doctor"]').click();
  await page.locator('select[name=doctor]').selectOption('7');
  await page.locator('[data-favorite]').click();
  await page.locator('[data-only]').check();
  await page.locator('select[name=doctor]').selectOption('8');
  await page.locator('[data-exclude]').click();
  await page.locator('#save').click();
  await page.locator('.wizard').waitFor({ state: 'detached' });
  const saved = calls.find(c => c.action === 'watch').payload;
  assert.equal(saved.ConfigVersion, 3);
  assert.deepEqual(saved.DoctorRules, { Favorites: [7], Excluded: [8], OnlyFavorites: true });
});

for (const telegram of [false, true]) test('Auto-booking needs the saved doctor filters and version in ' + (telegram ? 'Mini App' : 'Web'), async t => {
  const { page, open, handlers, calls } = await setup(t, { telegram });
  const load = handlers.load;
  let saved;
  handlers.load = () => {
    const data = load();
    Object.assign(data.Watches[0], saved ?? { AutoBook: true, DoctorRules: { Favorites: [7], OnlyFavorites: true } });
    return { ...data, MinimumMinutes: 2, DefaultMinutes: 10 };
  };
  handlers.providers = () => ({ Doctors: [{ ID: 7, LastName: 'A' }, { ID: 8, LastName: 'B' }], Facilities: [] });
  handlers.watch = payload => {
    saved = { DoctorRules: payload.DoctorRules, AutoBook: false, ConfigVersion: 4 };
    return { ID: 4, ConfigVersion: 4 };
  };
  handlers.schedule = () => schedule([appointment], { ConfigVersion: saved?.ConfigVersion ?? 3 });
  handlers.autobook = () => 204;
  await open();
  await page.locator('[data-settings]').click();
  await page.locator('.watch-sheet [data-edit]').click();
  assert.equal(await page.locator('.wizard [name=autoBook]').count(), 0);
  await page.locator('[data-goto=doctor]').click();
  await page.locator('[data-selected] button').click();
  await page.locator('select[name=doctor]').selectOption('8');
  await page.locator('[data-exclude]').click();
  await page.locator('#save').click();
  await page.locator('.wizard').waitFor({ state: 'detached' });
  assert.equal(calls.find(c => c.action === 'watch').payload.AutoBook, undefined);
  const review = async () => {
    await page.locator('[data-settings]').click();
    await page.locator('.watch-sheet [data-autobook]').click();
    const dialog = page.locator('#booking[open]');
    assert.match(await dialog.innerText(), /Excluded.*#8/);
  };
  await review();
  await page.locator('#booking-cancel').click();
  await review();
  assert.equal(calls.some(c => c.action === 'autobook'), false);
  await Promise.all([page.waitForRequest('**/api/dashboard/autobook'), page.locator('#booking-open').click()]);
  assert.deepEqual(calls.filter(c => c.action === 'autobook').map(c => c.payload), [{ ID: 4, ConfigVersion: 4, Enabled: true }]);
});
