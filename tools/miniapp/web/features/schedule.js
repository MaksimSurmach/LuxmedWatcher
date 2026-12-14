// "My searches": one saved search at a time, its filters and a paged schedule.
// The server owns ownership, filtering, counts and paging; this view only keeps
// the current selection, cancels outdated reads and renders the answer.
import { language, t } from '/language.js';
import {
  emptySelection, filtersActive, groupSlots, neighbours, periods, remainingInDay, requestBody, timeZone, warsawDate,
} from '/features/schedule-model.js';

const clock = new Intl.DateTimeFormat('en', { timeZone, hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });
const escape = (value) => String(value ?? '').replace(/[&<>"']/g, (char) => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
})[char]);
const text = (key, values) => escape(t(key, values));
const list = (key) => t(key).split(',');
const accessErrors = ['luxmed_authentication', 'luxmed_account_missing'];
const needsSignIn = (account) => ['needs_login', 'search_paused'].includes(account);

export function count(base, n) {
  const value = Number(n) || 0;
  return t(`${base}.${new Intl.PluralRules(language).select(value)}`, { count: value }) || t(`${base}.other`, { count: value });
}

function calendarParts(date) {
  const [year, month, day] = date.split('-').map(Number);
  return { month, day, weekday: (new Date(Date.UTC(year, month - 1, day)).getUTCDay() + 6) % 7 };
}

export function longDay(date) {
  const { month, day, weekday } = calendarParts(date);
  const label = t('schedule.long_date', { weekday: list('calendar.weekdays_long')[weekday], day, month: list('calendar.months_long')[month - 1] });
  return label.charAt(0).toLocaleUpperCase(language) + label.slice(1);
}

export function shortDay(date) {
  const { month, day, weekday } = calendarParts(date);
  return `${list('calendar.weekdays')[weekday]}, ${t('calendar.short_date', { day, month: list('calendar.months')[month - 1] })}`;
}

const shortDate = (instant) => {
  const { month, day } = calendarParts(warsawDate(instant));
  return t('calendar.short_date', { day, month: list('calendar.months')[month - 1] });
};
const clockText = (instant) => clock.format(new Date(instant));
const today = (instant) => warsawDate(instant) === warsawDate(Date.now());
const moment = (instant) => (today(instant) ? clockText(instant) : `${shortDate(instant)}, ${clockText(instant)}`);

export function successLine(watch) {
  if (!watch?.LastSuccessAt) return t('watches.never_succeeded');
  return today(watch.LastSuccessAt) ? t('schedule.success_at', { time: clockText(watch.LastSuccessAt) })
    : t('schedule.success_on', { date: moment(watch.LastSuccessAt) });
}

export function conditions(watch) {
  const days = [t('editor.every_day'), ...list('calendar.weekdays')];
  return [
    watch.CityName,
    watch.DateFrom && watch.DateTo ? `${shortDate(watch.DateFrom)} — ${shortDate(watch.DateTo)}` : t('watches.period_days', { days: watch.NextDays }),
    (watch.TimeWindows ?? []).map(window => `${days[window.weekday]} ${window.from}–${window.to}`).join(', '),
    watch.DoctorName,
    watch.DoctorRules?.Favorites?.length && (t(watch.DoctorRules.OnlyFavorites ? 'doctor.only' : 'doctor.favorites') + ' (' + watch.DoctorRules.Favorites.length + ')'),
    watch.DoctorRules?.Excluded?.length && (t('doctor.excluded') + ' (' + watch.DoctorRules.Excluded.length + ')'),
    (watch.FacilityNames ?? []).join(', '),
  ].filter(Boolean).join(' · ');
}

export function watchState(watch, account) {
  if (watch.Status !== 'active') return 'paused';
  if (needsSignIn(account)) return 'login';
  if (watch.LastError === 'luxmed_partial') return 'partial';
  if (watch.LastError && !accessErrors.includes(watch.LastError)) return 'error';
  return 'active';
}

const stateLabels = {
  active: 'schedule.state_active', paused: 'watches.paused', login: 'watches.state_login',
  partial: 'schedule.state_partial', error: 'schedule.state_error',
};

// Several searches for one service are told apart by city and short conditions.
function watchTitles(watches) {
  const titles = new Map();
  const repeats = new Map();
  for (const watch of watches) {
    const title = watch.ServiceName || watch.Name || '';
    repeats.set(title, (repeats.get(title) ?? 0) + 1);
    titles.set(watch.ID, { title });
  }
  for (const watch of watches) {
    const entry = titles.get(watch.ID);
    if (repeats.get(entry.title) > 1) {
      entry.detail = conditions(watch);
    }
  }
  return titles;
}

// The tab keeps its selection between screens; a reload of the page starts over.
let selection = emptySelection();

// A saved or deleted search decides what the next schedule shows; 0 lets the server choose.
export function selectWatch(id) {
  selection = emptySelection(Number(id) || 0);
}

/**
 * Mounts the schedule into root. ctx supplies the authenticated transport and
 * shell actions: api, state, alive, syncState, book, newWatch, editWatch,
 * watchSettings, setStatus, signIn, flash, errorText, ratingLink, pending, icon
 * and an optional verified chat link {ID, Day}.
 */
export function mountSchedule(root, ctx) {
  const icon = ctx.icon;
  const filter = (name, label) => `<label class="filter"><span aria-hidden="true"></span><select aria-label="${text(label)}" data-filter="${name}"></select></label>`;
  root.innerHTML = `<div class="schedule-page">
    <header class="page-head">
      <div class="page-intro"><h1 class="page-title">${text('schedule.title')}</h1><p class="page-meta" data-context></p></div>
      <button type="button" class="primary new-search" data-new aria-label="${text('watches.new')}">${icon('plus')}<span>${text('watches.new')}</span></button>
    </header>
    <div class="alerts" data-alerts></div>
    <div class="schedule-empty" data-empty hidden></div>
    <div class="schedule-layout" data-layout>
      <aside class="services" aria-labelledby="services-title">
        <h2 class="services-title" id="services-title"></h2>
        <ul data-watch-list></ul>
      </aside>
      <section class="watch-panel" aria-labelledby="watch-title">
        <div class="watch-head">
          <div class="watch-heading">
            <div class="service-picker"><h2 id="watch-title"></h2><select aria-label="${text('schedule.service')}" data-watch-select></select></div>
            <p class="watch-detail" data-watch-detail></p><p class="state" data-watch-state></p>
          </div>
          <div class="watch-actions">
            <button type="button" class="secondary pause" data-pause></button>
            <button type="button" class="icon-button" data-settings aria-haspopup="dialog" aria-label="${text('schedule.search_settings')}" title="${text('schedule.search_settings')}">${icon('more')}</button>
          </div>
        </div>
        <div class="filters" role="group" aria-label="${text('schedule.filters')}">
          ${filter('doctor', 'schedule.filter_doctor')}${filter('facility', 'schedule.filter_clinic')}
          ${filter('period', 'schedule.filter_period')}${filter('day', 'schedule.filter_day')}
        </div>
        <div class="matched"><p data-matched aria-live="polite"></p><button type="button" class="flat" data-reset hidden>${text('schedule.reset')}</button></div>
        <div class="notices" data-notices role="status"></div>
        <div class="schedule" id="schedule" tabindex="-1" data-schedule></div>
        <div class="pager" data-pager></div>
      </section>
    </div>
  </div>`;
  const $ = (selector) => root.querySelector(selector);
  const parts = {
    context: $('[data-context]'), alerts: $('[data-alerts]'), empty: $('[data-empty]'),
    layout: $('[data-layout]'), servicesTitle: $('#services-title'), watchList: $('[data-watch-list]'),
    watchSelect: $('[data-watch-select]'), title: $('#watch-title'), detail: $('[data-watch-detail]'),
    state: $('[data-watch-state]'), pause: $('[data-pause]'), settings: $('[data-settings]'),
    filters: $('.filters'), matched: $('[data-matched]'), reset: $('[data-reset]'), notices: $('[data-notices]'),
    schedule: $('[data-schedule]'), pager: $('[data-pager]'),
  };
  const markup = new WeakMap();
  const setHTML = (element, html) => {
    if (markup.get(element) === html) return;
    markup.set(element, html);
    element.innerHTML = html;
  };

  let data = null; // first page of the current selection: context, options and counts
  let chunks = []; // pages fetched for the current selection
  let screens = [0]; // first chunk of every "next days" screen; the last one is shown
  let failure = null;
  let stale = false;
  let updates = false;
  let linkedMissing = false;
  let busy = false;
  let queued = false;
  // A requested state read stays owed until one is applied by a live request,
  // so a newer selection cannot skip the read a command asked for.
  let syncOwed = false;
  let generation = 0;
  let abort;

  const live = (request) => request === generation && ctx.alive();
  const state = () => ctx.state();
  const watches = () => state().Watches ?? [];
  const selectedWatch = () => watches().find(watch => watch.ID === selection.WatchID);
  const current = () => Boolean(data) && data.SelectedWatchID === selection.WatchID;
  const bookable = () => current() && !stale && !updates && selectedWatch()?.Status === 'active' && !needsSignIn(state().AccountStatus);
  const displayed = () => chunks.slice(screens.at(-1)).flatMap(chunk => chunk.Slots);

  function begin(background) {
    abort?.abort();
    abort = new AbortController();
    busy = true;
    parts.schedule.setAttribute('aria-busy', 'true');
    if (!background) {
      parts.schedule.inert = parts.notices.inert = true;
      parts.layout.dataset.loading = '';
    }
    return { request: ++generation, signal: abort.signal };
  }

  function finish(request) {
    if (!live(request)) return;
    busy = false;
    parts.schedule.inert = parts.notices.inert = false;
    parts.schedule.removeAttribute('aria-busy');
    delete parts.layout.dataset.loading;
    if (queued) refresh(true);
  }

  function showFailure(error) {
    if (error.status === 401 || error.status === 403 || !current()) {
      data = null;
      chunks = [];
      updates = false;
    }
    failure = error;
    stale = Boolean(data);
    render();
  }

  async function load(background = false, sync = false) {
    const { request, signal } = begin(background);
    syncOwed ||= sync;
    sync = syncOwed;
    if (sync && !background) parts.pause.disabled = parts.settings.disabled = true;
    const keep = background && current() && (chunks.length > 1 || screens.length > 1);
    try {
      if (sync) {
        await ctx.syncState(signal);
        if (!live(request)) return;
        syncOwed = false;
      }
      if (!live(request)) return;
      const page = await ctx.api('schedule', requestBody(selection), { signal });
      if (!live(request)) return;
      const watch = watches().find(w => w.ID === page.SelectedWatchID);
      if (page.SelectedWatchID && (!watch || (page.ConfigVersion && page.ConfigVersion !== watch.ConfigVersion))) {
        // A mutation committed between load and schedule. Retry the pair once.
        if (!sync) return void load(false, true);
        throw new Error('inconsistent snapshot');
      }
      failure = null;
      stale = false;
      if (keep && data.ConfigVersion === page.ConfigVersion && page.Matched.Slots > 0) {
        // The user is reading a continuation: update context, offer the new start.
        const ids = (slots) => (slots ?? []).map(slot => slot.ID).join();
        updates ||= page.Revision !== data.Revision || page.Matched.Slots !== data.Matched.Slots || ids(page.Slots) !== ids(chunks[0].Slots);
        data = page;
      } else {
        data = page;
        selection.WatchID = Number(page.SelectedWatchID) || 0;
        chunks = [{ Slots: page.Slots ?? [], More: Boolean(page.More), Next: page.Next }];
        screens = [0];
        updates = false;
      }
      render();
    } catch (error) {
      if (!live(request)) return;
      if (error.status === 404 && selection.WatchID) {
        // The search was deleted or never belonged to this account.
        selection = emptySelection();
        ctx.flash(t('error.stale'));
        return void load();
      }
      if (error.status === 400 && filtersActive(selection)) {
        selection = emptySelection(selection.WatchID);
        ctx.flash(ctx.errorText(error));
        return void load();
      }
      showFailure(error);
    } finally {
      finish(request);
    }
  }

  async function page(kind) {
    if (busy || stale || updates) return;
    if (kind === 'prev') {
      if (screens.length < 2) return;
      chunks.length = screens.pop();
      render();
      showTop();
      return;
    }
    const last = chunks.at(-1);
    if (!last?.More || !last.Next) return;
    const { request, signal } = begin(true);
    const before = new Set(displayed().map(slot => slot.ID));
    try {
      const fetched = [];
      let after = last.Next;
      // Skip pages emptied by withdrawn times instead of showing a false gap.
      for (let i = 0; i < 5; i++) {
        const next = await ctx.api('schedule', requestBody(selection, after), { signal });
        if (!live(request)) return;
        if (next.ConfigVersion !== data.ConfigVersion || next.Revision !== data.Revision) {
          ctx.flash(t('schedule.expired'));
          return void load(false, true);
        }
        fetched.push({ Slots: next.Slots ?? [], More: Boolean(next.More && next.Next), Next: next.Next });
        if (fetched.at(-1).Slots.length || !fetched.at(-1).More) break;
        after = next.Next;
      }
      const start = chunks.length;
      chunks.push(...fetched);
      if (kind === 'next' && fetched.some(chunk => chunk.Slots.length)) screens.push(start);
      render();
      const fresh = displayed().find(slot => !before.has(slot.ID));
      if (kind === 'next') showTop();
      else (fresh && parts.schedule.querySelector(`[data-slot="${fresh.ID}"]`) || parts.schedule).focus();
    } catch (error) {
      if (!live(request)) return;
      if (error.status === 404) {
        ctx.flash(t('schedule.expired'));
        return void load(false, true);
      }
      showFailure(error);
    } finally {
      finish(request);
    }
  }

  function showTop() {
    parts.schedule.focus({ preventScroll: true });
    parts.schedule.scrollIntoView({ block: 'start' });
  }

  function refresh(force = false) {
    if (!ctx.alive() || document.hidden) return;
    queued ||= force;
    if (busy || document.querySelector('dialog[open]')) return;
    const preservePage = !queued;
    queued = false;
    void load(preservePage, true);
  }

  function choose(changes) {
    const previous = selection.WatchID;
    selection = { ...selection, ...changes };
    // A failed request can only keep a snapshot for the same filters.
    data = failure = null;
    chunks = [];
    updates = stale = linkedMissing = false;
    if (previous !== selection.WatchID) render();
    void load();
  }

  // ----- rendering -----

  function contextMarkup() {
    const cities = new Set(watches().map(watch => watch.CityName).filter(Boolean));
    const items = [];
    if (cities.size === 1) items.push(escape([...cities][0]));
    if (data) {
      items.push(escape(count('schedule.places', data.TotalUnique)));
    }
    // The snapshot time is labelled on wide screens only; phones show the last successful check per search.
    const updated = data ? `<span class="wide"> · ${text('schedule.updated', { time: moment(data.AsOf) })}</span>` : '';
    return items.length ? `${cities.size === 1 ? icon('pin') : ''}<span>${items.join(' · ')}${updated}</span>` : '';
  }

  function stateMarkup(watch) {
    const kind = watchState(watch, state().AccountStatus);
    return `<span class="mark" data-state="${kind}" aria-hidden="true"></span><b data-state="${kind}">${text(stateLabels[kind])}</b><span class="success"> · ${escape(successLine(watch))}</span>`;
  }

  function renderWatches(titles, counts) {
    parts.servicesTitle.textContent = t('schedule.services', { count: watches().length });
    setHTML(parts.watchList, watches().map(watch => {
      const { title, detail } = titles.get(watch.ID);
      const n = counts.get(watch.ID);
      return `<li><button type="button" class="service" data-watch-id="${Number(watch.ID)}" aria-current="${watch.ID === selection.WatchID}">
        <span class="service-line"><span class="service-name">${escape(title)}</span>${n === undefined ? '' :
          `<span class="service-count"><span aria-hidden="true">${Number(n)}</span><span class="sr-only">${escape(count('schedule.places', n))}</span></span>`}</span>
        ${detail ? `<span class="service-detail">${escape(detail)}</span>` : ''}
        <span class="state">${stateMarkup(watch)}</span>
      </button></li>`;
    }).join(''));
    setHTML(parts.watchSelect, watches().map(watch => {
      const { title, detail } = titles.get(watch.ID);
      const n = counts.get(watch.ID);
      return `<option value="${Number(watch.ID)}">${escape([detail ? `${title} (${detail})` : title, n === undefined ? '' : count('schedule.places', n)].filter(Boolean).join(' · '))}</option>`;
    }).join(''));
    parts.watchSelect.value = String(selection.WatchID);
  }

  function renderPanel(watch, titles) {
    parts.title.textContent = watch ? titles.get(watch.ID).title : t('schedule.service');
    parts.detail.textContent = watch ? titles.get(watch.ID).detail ?? '' : '';
    parts.detail.hidden = !parts.detail.textContent;
    setHTML(parts.state, watch ? stateMarkup(watch) : '');
    const active = watch?.Status === 'active';
    setHTML(parts.pause, `${icon(active ? 'pause' : 'play')}<span>${text(active ? 'watches.pause' : 'schedule.resume')}</span>`);
    parts.pause.dataset.status = active ? 'paused' : 'active';
    parts.settings.disabled = !watch || !current() || stale;
    parts.pause.disabled = parts.settings.disabled || watch.LastError === 'invalid_filters';
  }

  function options(select, items, value) {
    const html = items.map(([id, label]) => `<option value="${escape(id)}">${escape(label)}</option>`).join('');
    setHTML(select, html);
    select.value = value;
    select.previousElementSibling.textContent = select.selectedOptions[0]?.textContent ?? '';
  }

  function renderFilters() {
    const ready = current();
    const named = (items, fallback) => (items ?? []).map(item => [String(item.ID), item.ID ? item.Name || fallback : fallback]);
    const doctors = [['', t('schedule.all_doctors')], ...named(data?.Doctors, t('history.no_doctor'))];
    const facilities = [['', t('schedule.all_clinics')], ...(data?.Facilities ?? []).map(item =>
      [String(item.ID), item.ID ? [item.Name, item.Address].filter(Boolean).join(', ') : t('schedule.no_facility')])];
    const days = [['', t('schedule.all_dates')], ...(data?.Days ?? []).map(day => [day.Date, `${shortDay(day.Date)} · ${day.Count}`])];
    // Keep an explicit choice visible even when nothing matches it any more.
    const keep = (items, value, label) => (value === '' || items.some(([id]) => id === value) ? items : [...items, [value, label()]]);
    const doctor = selection.DoctorID === undefined ? '' : String(selection.DoctorID);
    const facility = selection.FacilityID === undefined ? '' : String(selection.FacilityID);
    const select = (name) => parts.filters.querySelector(`[data-filter="${name}"]`);
    options(select('doctor'), keep(ready ? doctors : doctors.slice(0, 1), doctor, () => (doctor === '0' ? t('history.no_doctor') : selection.doctorName ?? '—')), doctor);
    options(select('facility'), keep(ready ? facilities : facilities.slice(0, 1), facility, () => (facility === '0' ? t('schedule.no_facility') : selection.facilityName ?? '—')), facility);
    options(select('period'), periods.map(period => [period, t(`schedule.period_${period}`)]), selection.Period);
    options(select('day'), keep(ready ? days : days.slice(0, 1), selection.Day, () => `${shortDay(selection.Day)} · 0`), selection.Day);
    for (const element of parts.filters.querySelectorAll('select')) element.disabled = !selection.WatchID;
  }

  function renderMatched() {
    const matched = current() ? data.Matched : null;
    parts.matched.textContent = matched ? [
      count('schedule.places', matched.Slots), count('schedule.days', matched.Days),
      count('schedule.doctors', matched.Doctors), count('schedule.clinics', matched.Facilities),
    ].join(' · ') : '';
    parts.reset.hidden = !filtersActive(selection);
  }

  function notice(kind, message, action = '') {
    return `<div class="notice" data-kind="${kind}"><span class="mark" data-state="${kind === 'warn' ? 'partial' : 'info'}" aria-hidden="true"></span><p>${escape(message)}</p>${action}</div>`;
  }

  function renderNotices(watch) {
    const items = [];
    if (linkedMissing) items.push(notice('warn', t('history.unavailable')));
    if (watch) {
      const kind = watchState(watch, state().AccountStatus);
      if (watch.LastError === 'invalid_filters') items.push(notice('warn', t('watch.invalid_filters')));
      else if (kind === 'paused' && current() && !stale) items.push(notice('info', t('schedule.paused'), `<button type="button" class="primary" data-resume>${text('schedule.resume')}</button>`));
      if (kind === 'partial') items.push(notice('warn', `${t('watches.check_partial')} ${successLine(watch)}`));
      if (kind === 'error') items.push(notice('warn', `${t(watch.LastError === 'luxmed_unavailable' ? 'error.luxmed_unavailable' : 'watches.check_error')} ${successLine(watch)}`));
    }
    if (stale && data) {
      items.push(notice('warn', `${ctx.errorText(failure)} ${t('schedule.stale', { time: moment(data.AsOf) })}`,
        `<button type="button" class="secondary" data-retry>${text('common.retry')}</button>`));
    }
    if (updates) items.push(notice('info', t('schedule.updates'), `<button type="button" class="secondary" data-updates>${text('schedule.show_updates')}</button>`));
    setHTML(parts.notices, items.join(''));
  }

  function timeButton(slot, doctor, day) {
    const time = clockText(slot.DateTime);
    const label = `${longDay(day)}. ${t('history.row_label', { time, doctor, address: [slot.Facility, slot.Address].filter(Boolean).join(', ') })}`;
    return `<button type="button" class="time" data-slot="${Number(slot.ID)}" aria-label="${escape(label)}"${bookable() ? '' : ' disabled'}><time datetime="${escape(slot.DateTime)}">${escape(time)}</time></button>`;
  }

  function dayMarkup(day, totals, watch) {
    const total = totals.get(day.date) ?? day.rows.reduce((sum, row) => sum + row.slots.length, 0);
    return `<section class="day" aria-labelledby="day-${day.date}">
      <h3 class="day-head" id="day-${day.date}"><span>${escape(longDay(day.date))}</span><span class="day-count">${escape(count('schedule.places', total))}</span></h3>
      <ul class="rows">${day.rows.map(row => {
        const doctor = (watch.DoctorRules?.Favorites?.includes(row.slot.DoctorID) ? '★ ' : '') + (row.slot.Doctor || t('history.no_doctor'));
        const place = row.slot.Address || row.slot.Facility || t('schedule.no_facility');
        return `<li class="row"><div class="who"><p class="doctor">${escape(doctor)}</p><p class="place">${escape(place)}</p>${ctx.ratingLink(row.slot.Rating)}</div>
          <div class="times">${row.slots.map(slot => timeButton(slot, doctor, day.date)).join('')}</div></li>`;
      }).join('')}</ul>
    </section>`;
  }

  function bodyMarkup(watch) {
    if (failure && !data) {
      return `<div class="empty"><p class="error">${escape(ctx.errorText(failure))}</p><button type="button" class="secondary" data-retry>${text('common.retry')}</button></div>`;
    }
    if (!current()) return ctx.pending('schedule.loading');
    const slots = displayed();
    if (slots.length) {
      const totals = new Map((data.Days ?? []).map(day => [day.Date, day.Count]));
      return groupSlots(slots).map(day => dayMarkup(day, totals, watch)).join('');
    }
    if (filtersActive(selection)) {
      return `<div class="empty"><h3>${text('schedule.filtered_empty')}</h3><button type="button" class="secondary" data-reset>${text('schedule.reset_filters')}</button></div>`;
    }
    if (!watch || watch.Status !== 'active') return '';
    return `<div class="empty"><h3>${text('schedule.empty')}</h3><p>${escape(successLine(watch))}</p><p>${escape(conditions(watch))}</p>
      <button type="button" class="secondary" data-edit>${text('watches.edit')}</button></div>`;
  }

  function pagerMarkup() {
    if (!current() || stale || updates) return '';
    const items = [];
    if (screens.length > 1) items.push(`<button type="button" class="secondary" data-page="prev">${ctx.icon('back')}${text('schedule.prev_days')}</button>`);
    if (chunks.at(-1)?.More) {
      const rest = remainingInDay(data.Days ?? [], displayed());
      items.push(rest ? `<button type="button" class="secondary" data-page="day">${text('schedule.more_day', { count: rest })}</button>`
        : `<button type="button" class="secondary" data-page="next">${text('schedule.next_days')}</button>`);
    }
    return items.join('');
  }

  function focusKey(element) {
    if (!root.contains(element)) return '';
    for (const name of ['data-slot', 'data-watch-id', 'data-page', 'data-retry', 'data-resume', 'data-updates', 'data-edit', 'data-reset']) {
      if (element.hasAttribute(name)) return `[${name}="${CSS.escape(element.getAttribute(name))}"]`;
    }
    return '';
  }

  function render() {
    if (!ctx.alive()) return;
    const key = focusKey(document.activeElement);
    const hadFocus = Boolean(key);
    const items = watches();
    const titles = watchTitles(items);
    const counts = new Map((data?.WatchCounts ?? []).map(item => [item.WatchID, item.Count]));
    const watch = selectedWatch();
    setHTML(parts.context, contextMarkup());
    const account = state().AccountStatus;
    setHTML(parts.alerts, needsSignIn(account) ? `<div class="alert" role="status"><p>${text(`account.${account}`)}</p>
      <button type="button" class="primary" data-sign-in>${text('account.sign_in')}</button></div>` : '');
    const none = !items.length && (current() || !selection.WatchID);
    parts.empty.hidden = !none;
    parts.layout.hidden = none;
    if (none) {
      setHTML(parts.empty, `<div class="empty card"><h2>${text('watches.empty')}</h2><p>${text('watches.empty_hint')}</p>
        <button type="button" class="primary" data-new>${icon('plus')}${text('watches.new')}</button>
        ${account === 'connected' ? '' : `<button type="button" class="secondary" data-sign-in>${text('account.connect_luxmed')}</button>`}</div>`);
      return;
    }
    renderWatches(titles, counts);
    renderPanel(watch, titles);
    renderFilters();
    renderMatched();
    renderNotices(watch);
    setHTML(parts.schedule, bodyMarkup(watch));
    setHTML(parts.pager, pagerMarkup());
    if (hadFocus && !root.contains(document.activeElement)) (root.querySelector(key) ?? parts.schedule).focus({ preventScroll: true });
  }

  // ----- events -----

  root.addEventListener('change', (event) => {
    const target = event.target;
    if (target.matches('[data-watch-select]')) {
      const id = Number(target.value);
      if (id !== selection.WatchID) choose(emptySelection(id));
      return;
    }
    const name = target.dataset.filter;
    if (!name) return;
    const label = target.selectedOptions[0]?.textContent;
    target.previousElementSibling.textContent = label;
    const id = target.value === '' ? undefined : Number(target.value);
    if (name === 'doctor') choose({ DoctorID: id, doctorName: label });
    if (name === 'facility') choose({ FacilityID: id, facilityName: label });
    if (name === 'period') choose({ Period: periods.includes(target.value) ? target.value : 'all' });
    if (name === 'day') choose({ Day: target.value });
  });

  root.addEventListener('click', (event) => {
    const button = event.target.closest('button');
    if (!button || button.disabled) return;
    const watch = selectedWatch();
    if (button.hasAttribute('data-slot')) {
      const slot = displayed().find(item => String(item.ID) === button.dataset.slot);
      if (slot && bookable()) openTime(slot, button);
    } else if (button.dataset.watchId) {
      const id = Number(button.dataset.watchId);
      if (id !== selection.WatchID) choose(emptySelection(id));
    } else if (button.hasAttribute('data-page')) void page(button.dataset.page);
    else if (button.hasAttribute('data-reset')) {
      choose(emptySelection(selection.WatchID));
      parts.filters.querySelector('select')?.focus();
    } else if (button.hasAttribute('data-retry') || button.hasAttribute('data-updates')) void load(false, true);
    else if (button.hasAttribute('data-new')) ctx.newWatch();
    else if (button.hasAttribute('data-sign-in')) ctx.signIn();
    else if (button.hasAttribute('data-edit') && watch) ctx.editWatch(watch);
    else if (button.hasAttribute('data-settings') && watch) ctx.watchSettings(watch, button);
    else if (button.hasAttribute('data-pause') && watch) void ctx.setStatus(watch, button.dataset.status, button);
    else if (button.hasAttribute('data-resume') && watch) void ctx.setStatus(watch, 'active', button);
  });

  function openTime(slot, button) {
    const taken = new Set();
    const { ConfigVersion, Revision } = data;
    ctx.book(slot, {
      opener: button,
      canSubmit: () => ctx.alive() && !busy && bookable() && slot.WatchID === selection.WatchID &&
        data.ConfigVersion === ConfigVersion && data.Revision === Revision,
      nearby(previous) {
        taken.add(previous.ID);
        return neighbours(displayed().filter(item => !taken.has(item.ID)), previous);
      },
    });
  }

  async function start() {
    render();
    let linked;
    if (ctx.linked) {
      // A chat link opens exactly the verified time; a vanished one is never replaced.
      const { ID, Day } = ctx.linked;
      try {
        const answer = await ctx.api('history', { Day, SlotID: ID });
        if (!ctx.alive()) return;
        if (answer.Linked?.ID === ID && Date.parse(answer.Linked.DateTime) > Date.now()) {
          linked = answer.Linked;
          selection = emptySelection(Number(linked.WatchID) || 0);
        } else linkedMissing = true;
      } catch {
        linkedMissing = true;
      }
    }
    await load();
    if (linked && ctx.alive() && bookable() && linked.WatchID === selection.WatchID && data.Matched.Slots) {
      openTime(linked, root.querySelector(`[data-slot="${linked.ID}"]`));
    }
  }
  void start();

  return {
    refresh,
    reload: () => load(false, true),
    destroy() {
      generation++;
      abort?.abort();
    },
  };
}
