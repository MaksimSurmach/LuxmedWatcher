import { channelName, downloadVisit, mountNotifications } from '/features/channels.js';
import { initialLanguage, language, languages, setLanguage, t } from '/language.js';
import { mountPlace } from '/features/place.js';
import { conditions, mountSchedule, selectWatch } from '/features/schedule.js';

const telegram = window.Telegram?.WebApp;
const main = document.querySelector('#main');
const topbar = document.querySelector('#topbar');
const navigation = document.querySelector('#navigation');
const announcement = document.querySelector('#announcement');
// A messenger launch is verified with init data only, never by the browser cookie.
const telegramLaunch = document.documentElement.dataset.launch === 'telegram' || Boolean(telegram?.initData) ||
  location.pathname === '/mini';
document.documentElement.dataset.shell = telegramLaunch ? 'telegram' : 'browser';
const portal = 'https://portalpacjenta.luxmed.pl/PatientPortal/NewPortal/Page/Reservation';
const referralsPortal = 'https://portalpacjenta.luxmed.pl/PatientPortal/NewPortal/Page/Referrals';
const icons = {
  auto: '<circle cx="12" cy="12" r="9"/><path d="M12 3a9 9 0 0 0 0 18Z" fill="currentColor"/>',
  light: '<circle cx="12" cy="12" r="4"/><path d="M12 2v2m0 16v2M2 12h2m16 0h2M5 5l1.5 1.5m11 11L19 19M5 19l1.5-1.5m11-11L19 5"/>',
  dark: '<path d="M20.5 14A9 9 0 0 1 10 3.5 9 9 0 1 0 20.5 14Z"/>',
  plus: '<path d="M12 5v14M5 12h14"/>',
  link: '<path d="M7.5 16.5l9-9M9.5 7.5h7v7"/>',
  back: '<path d="M14.5 6 8.5 12l6 6"/>',
  brand: '<rect x="3.5" y="5" width="17" height="15.5" rx="2.5"/><path d="M3.5 10h17M8 3v4M16 3v4M9 15l2 2 4-4"/>',
  search: '<circle cx="11" cy="11" r="6.5"/><path d="m16 16 4.5 4.5"/>',
  calendar: '<rect x="4" y="5" width="16" height="15" rx="2.5"/><path d="M4 10h16M8.5 3v4M15.5 3v4"/>',
  bell: '<path d="M6 16.5V11a6 6 0 0 1 12 0v5.5l1.5 1.5h-15zM10 20.5h4"/>',
  sliders: '<path d="M4 7h9M17 7h3M4 12h3M11 12h9M4 17h11M19 17h1"/><circle cx="15" cy="7" r="2"/><circle cx="9" cy="12" r="2"/><circle cx="17" cy="17" r="2"/>',
  more: '<circle cx="12" cy="5.5" r="1.4" fill="currentColor"/><circle cx="12" cy="12" r="1.4" fill="currentColor"/><circle cx="12" cy="18.5" r="1.4" fill="currentColor"/>',
  pin: '<path d="M12 21s-6.5-6-6.5-11a6.5 6.5 0 0 1 13 0c0 5-6.5 11-6.5 11z"/><circle cx="12" cy="10" r="2.3"/>',
  pause: '<path d="M9 6v12M15 6v12"/>',
  play: '<path d="M8 5.5v13l10.5-6.5z"/>',
  check: '<circle cx="12" cy="12" r="8.5"/><path d="m8.5 12.2 2.3 2.3 4.7-4.9"/>',
  alert: '<path d="M12 4 3 19.5h18z"/><path d="M12 10v4.5M12 17.2v.3"/>',
};
const icon = (name) => `<span class="icon" aria-hidden="true"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round">${icons[name]}</svg></span>`;
const escape = (value) => String(value ?? '').replace(/[&<>"']/g, (char) => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
})[char]);
const timeZone = 'Europe/Warsaw';
const localDate = new Intl.DateTimeFormat('en', { timeZone, year: 'numeric', month: '2-digit', day: '2-digit' });
const clock = new Intl.DateTimeFormat('en', { timeZone, hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });

function dateParts(value) {
  const parts = localDate.formatToParts(new Date(value));
  const part = (type) => parts.find((item) => item.type === type).value;
  return { year: part('year'), month: part('month'), day: part('day') };
}

function dateOnly(value) {
  if (!value) return '';
  const { year, month, day } = dateParts(value);
  return `${year}-${month}-${day}`;
}

function shortDate(value) {
  const { month, day } = dateParts(value);
  return { day: Number(day), month: months[Number(month) - 1] };
}

const dateText = (value) => t('calendar.short_date', shortDate(value));
const text = (key, values) => escape(t(key, values));

class DashboardError extends Error {
  constructor(key, status = 0) {
    super(t(key));
    this.key = key;
    this.status = status;
  }
}

function errorText(error) {
  return error instanceof DashboardError ? t(error.key) : t('error.unavailable');
}
const tabs = ['searches', 'visits', 'notifications', 'settings'];
// Older bot links and bookmarks name the previous tabs.
const legacyTabs = { home: 'searches', history: 'searches', watches: 'searches' };
const tabKeys = {
  searches: ['tabs.watches', 'tabs.watches'], visits: ['tabs.visits', 'tabs.visits_short'],
  notifications: ['channels.title', 'tabs.notifications_short'], settings: ['tabs.settings', 'tabs.settings'],
};
const titleFor = (tab) => t(tabKeys[tab][0]);
let months;
let weekdays;
let state;
let apiToken;
// Browser sign-in (OIDC) uses an HttpOnly same-site cookie instead of Telegram init data.
let webSession = false;
let webBinding = '';
let webEvents;
const webHeader = 'X-Watcher-Web-Session';
const webLabels = {
  sign_in: { pl: 'Zaloguj się', en: 'Sign in', ru: 'Войти', be: 'Увайсці', uk: 'Увійти' },
  sign_out: { pl: 'Wyloguj się', en: 'Sign out', ru: 'Выйти', be: 'Выйсці', uk: 'Вийти' },
};
const webText = (key) => t(`web.${key}`) || webLabels[key][language] || webLabels[key].en;
let cities;
let cityRequest;
let tab = 'searches';
let editing = false;
let scheduleView;
// A coupon in a chat widget opens the app with startapp=slot-<id>-<Warsaw day>:
// the schedule verifies that exact time and opens its booking sheet once.
const [, wantedID, wantedDay] = /^slot-(\d+)-(\d{4}-\d{2}-\d{2})$/.exec(telegram?.initDataUnsafe?.start_param ?? '') ?? [];
let wantedSlot = Number(wantedID ?? 0);
let flashTimer;
let renderID = 0;
let passwordSave = null;
let mountedAccount;

for (const target of document.querySelectorAll('[data-icon]')) target.innerHTML = icon(target.dataset.icon);

function renderLanguage() {
  months = t('calendar.months').split(',');
  weekdays = [t('editor.every_day'), ...t('calendar.weekdays').split(',')];
  navigation.setAttribute('aria-label', t('dashboard.navigation'));
  for (const button of navigation.querySelectorAll('[data-tab]')) {
    const [long, short] = tabKeys[button.dataset.tab];
    button.querySelector('.long').textContent = t(long);
    button.querySelector('.short').textContent = t(short);
  }
  const shortcut = topbar.querySelector('#settings-shortcut');
  shortcut.setAttribute('aria-label', titleFor('settings'));
  shortcut.title = titleFor('settings');
  renderConnection();
}

function renderConnection() {
  const target = topbar.querySelector('#connection');
  const status = state?.AccountStatus;
  target.dataset.state = status ?? '';
  target.innerHTML = status ? `${icon(status === 'connected' ? 'check' : 'alert')}<span>${text(accountStatusKey(status))}</span>` : '';
}

function markTab(name) {
  for (const button of topbar.querySelectorAll('[data-tab]')) {
    if (button.dataset.tab === name) button.setAttribute('aria-current', 'page');
    else button.removeAttribute('aria-current');
  }
}

function flash(message) {
  clearTimeout(flashTimer);
  announcement.textContent = message;
  flashTimer = setTimeout(() => { announcement.textContent = ''; }, 4000);
}

async function api(action, data = {}, attemptID = '', { signal: cancel } = {}) {
  let response;
  const timeout = AbortSignal.timeout(action === 'book' ? 58_000 : 19_000);
  // A newer filter or screen cancels an older read; the timeout still applies.
  const signal = cancel && AbortSignal.any ? AbortSignal.any([timeout, cancel]) : timeout;
  const headers = { 'Content-Type': 'application/json' };
  if (webSession) {
    if (!webBinding) throw new DashboardError('error.reopen');
    headers[webHeader] = webBinding;
  }
  if (!webSession && ['auth', 'connect', 'resume-viewer'].includes(action)) headers['X-Telegram-Init-Data'] = telegram.initData;
  if (apiToken) headers.Authorization = `Bearer ${apiToken}`;
  if (attemptID) headers['X-LuxMed-Login-Attempt'] = attemptID;
  try {
    response = await fetch(`/api/dashboard/${action}`, {
      method: 'POST', redirect: 'error', cache: 'no-store',
      headers,
      body: JSON.stringify(data), signal,
    });
    if (response.status === 204) return;
    if (response.ok) return await response.json();
  } catch {
    throw new DashboardError('error.unavailable');
  }
  throw new DashboardError(await failureKey(action, response), response.status);
}

async function failureKey(action, response) {
  const status = response.status;
  if (status === 401 || (status === 403 && !webSession && apiToken)) {
    if (webSession) endWebTab();
    else if (apiToken) {
      apiToken = '';
      state = {};
      renderID++;
      leaveScreen();
      topbar.hidden = true;
      document.querySelectorAll('dialog[open]').forEach(dialog => dialog.close());
      screenError('Luxmed Watcher', new DashboardError('error.reopen'));
    }
    return 'error.reopen';
  }
  if (action === 'link-telegram' && [400, 403, 409].includes(status)) return 'channels.rejected';
  if (status === 400 && action === 'connect-notification') return 'channels.push_error';
  if (status === 403) return 'error.access_denied';
  if ([409, 429].includes(status) && ['link-telegram', 'unlink-telegram', 'subscription', 'channels'].includes(action)) {
    return status === 429 ? 'channels.retry' : 'channels.conflict';
  }
  if (status === 429 && action === 'check') {
    const reason = await response.json().catch(() => null);
    if (reason?.error === 'cooldown') return 'watches.check_cooldown';
  }
  if (status === 429) return 'error.browser_busy';
  if (status === 409 && action === 'credentials') return 'account.login_failed';
  if (status === 409) return 'error.connect_first';
  if (status === 400) return 'error.invalid_fields';
  if (status === 404 || status === 412 || status === 428) return 'error.stale';
  return 'error.unavailable';
}

async function run(button, action, errorTarget) {
  button.disabled = true;
  if (errorTarget) errorTarget.textContent = '';
  try {
    await action();
  } catch (error) {
    if (errorTarget) errorTarget.textContent = errorText(error);
    else flash(errorText(error));
  } finally {
    button.disabled = false;
  }
}

// The schedule renders its own visible heading; pass a null title for it.
function show(title, html, focus = true, screen = editing ? 'editor' : tab) {
  main.inert = false;
  main.dataset.screen = screen;
  main.innerHTML = `${title === null ? '' : `<h1 class="title">${escape(title)}</h1>`}${html}`;
  if (focus) {
    window.scrollTo(0, 0);
    main.focus({ preventScroll: true });
  }
}

const needsSignIn = (account) => ['needs_login', 'search_paused'].includes(account);
const accountStatusKey = (status) => needsSignIn(status) ? 'watches.state_login'
  : status === 'no_saved_searches' ? 'account.unchecked' : `account.${status}`;

function accountActivity() {
  const format = new Intl.DateTimeFormat(language, { timeZone, dateStyle: 'medium', timeStyle: 'short' });
  const lastSearch = Math.max(0, ...(state.Watches ?? []).map(w => Date.parse(w.LastCheckedAt) || 0));
  const confirmed = Math.max(state.ConfirmedUnix * 1000 || 0, ...(state.Watches ?? []).map(w => Date.parse(w.LastSuccessAt) || 0));
  return [['account.last_confirmed', confirmed], ['account.last_search', lastSearch]]
    .filter(([, date]) => date > 0)
    .map(([key, date]) => `<div><dt>${text(key)}</dt><dd><time datetime="${new Date(date).toISOString()}">${escape(format.format(date))}</time></dd></div>`).join('');
}

function accountSection() {
  const account = state.AccountStatus;
  const connected = account === 'connected';
  return `<section class="card stack account" data-state="${account}" aria-labelledby="account-heading">
    <h2 id="account-heading">${text('account.title')}</h2>
    <div class="account-panel" role="status"><p class="account-status" data-state="${account}">${text(accountStatusKey(account))}</p>
      <dl class="account-activity">${accountActivity()}</dl></div>
    <button class="secondary" id="relogin" aria-expanded="false" aria-controls="login-methods"${connected ? '' : ' hidden'}>${text('account.relogin')}</button>
    <div class="stack" id="login-methods"${connected ? ' hidden' : ''}>
      <button type="button" class="primary" id="connect"${state.BrowserOff ? ' hidden' : ''}>${text('account.without_password')}</button>
      <button type="button" class="secondary" id="password-mode" aria-expanded="false" aria-controls="credentials">${text('account.with_password')}</button>
      <form id="credentials" method="post" class="stack" hidden>
        <label class="field">${text('account.login')}<input name="login" autocomplete="username" autocapitalize="none" spellcheck="false" maxlength="254" required></label>
        <label class="field">${text('account.password')}<input name="password" type="password" autocomplete="current-password" maxlength="1024" required></label>
        <p class="muted">${text('account.encryption')}</p>
        <button type="submit" class="primary">${text('account.save_credentials')}</button>
      </form>
      ${state.HasCredentials ? `<button type="button" class="flat danger" id="forget-credentials">${text('account.delete_credentials')}</button>` : ''}
    </div>
    <p class="muted error" data-account-error role="status"></p>
  </section>`;
}

function openLoginViewer(issueTicket, finished) {
  const dialog = document.createElement('dialog');
  dialog.className = 'login-viewer';
  dialog.setAttribute('aria-label', t('viewer.title'));
  const frame = document.createElement('iframe');
  frame.title = t('viewer.title');
  frame.loginSession = webSession ? { web: true, binding: webBinding, issueTicket, finish: () => dialog.close() } :
    { initData: telegram.initData, authorization: `Bearer ${apiToken}`, issueTicket, finish: () => dialog.close() };
  frame.src = `/?embedded=1&lang=${language}`;
  dialog.append(frame);
  document.body.append(dialog);
  dialog.addEventListener('cancel', event => {
    const done = frame.contentDocument?.querySelector('#close');
    if (done) { event.preventDefault(); done.click(); }
  });
  dialog.addEventListener('close', () => {
    frame.loginSession = null;
    dialog.remove();
    void finished();
  }, { once: true });
  dialog.showModal();
}

function accountModeChanged(latest, displayed) {
  return latest.SavedLogin !== displayed.SavedLogin ||
    latest.HasCredentials !== displayed.HasCredentials ||
    latest.CredentialRevision !== displayed.CredentialRevision ||
    latest.CredentialSaveRevision !== displayed.CredentialSaveRevision;
}

function refreshMountedAccount() {
  if (!mountedAccount || mountedAccount.viewID !== renderID || !mountedAccount.section.isConnected) return;
  const { section, displayed } = mountedAccount;
  if (accountModeChanged(state, displayed)) {
    section.outerHTML = accountSection();
    bindAccount();
    return;
  }
  const account = state.AccountStatus;
  if (section.dataset.state !== account) {
    section.querySelector('#relogin').hidden = account !== 'connected';
    section.querySelector('#relogin').setAttribute('aria-expanded', 'false');
    section.querySelector('#login-methods').hidden = account === 'connected';
  }
  section.dataset.state = account;
  const status = section.querySelector('.account-status');
  status.dataset.state = account;
  status.textContent = t(accountStatusKey(account));
  section.querySelector('.account-activity').innerHTML = accountActivity();
}

function bindAccount() {
  const viewID = renderID;
  const section = main.querySelector('.account');
  const { SavedLogin, HasCredentials, CredentialRevision, CredentialSaveRevision } = state;
  const revisions = { CredentialRevision, CredentialSaveRevision };
  const displayed = { SavedLogin, HasCredentials, ...revisions };
  mountedAccount = { viewID, section, displayed };
  async function refreshAccount(error) {
    try {
      await showAccountSnapshot(await api('load'));
    } catch (refreshError) {
      if (!error && viewID === renderID) throw refreshError;
      flash(errorText(error ?? refreshError));
      return;
    }
    if (error) flash(errorText(error));
  }

  async function refreshStaleAction(error) {
    if (error.key !== 'error.stale') throw error;
    await refreshAccount(error);
  }

  function displayedAttempt() {
    if (passwordSave && passwordSave.revision === CredentialRevision && passwordSave.saveRevision === CredentialSaveRevision) {
      return passwordSave;
    }
    return null;
  }

  async function chooseChrome(action, attempt) {
    if (attempt) attempt.choosingChrome = true;
    try {
      await action(attempt?.id);
    } catch (error) {
      if (!['error.stale', 'error.unavailable', 'error.link'].includes(error.key)) throw error;
      await refreshAccount(error);
    } finally {
      if (attempt) {
        attempt.choosingChrome = false;
        if (!attempt.saving && passwordSave === attempt) passwordSave = null;
      }
    }
  }

  const failure = section.querySelector('[data-account-error]');
  const connect = section.querySelector('#connect');
  const methods = section.querySelector('#login-methods');
  const relogin = section.querySelector('#relogin');
  relogin.onclick = () => {
    methods.hidden = !methods.hidden;
    relogin.setAttribute('aria-expanded', String(!methods.hidden));
    if (!methods.hidden) (state.BrowserOff ? passwordMode : connect).focus();
  };
  connect.onclick = () => void run(connect, () => chooseChrome(async (id) => {
    let current = revisions;
    if (SavedLogin) {
      if (!window.confirm(t('account.forget'))) return;
      await api('forget-credentials', revisions, id);
      current = await api('load');
    }
    if (viewID !== renderID) return;
    let selected = false;
    async function issueTicket() {
      let link;
      if (selected) {
        link = await api('resume-viewer');
      } else {
        try {
          link = await api('connect', { CredentialRevision: current.CredentialRevision,
            CredentialSaveRevision: current.CredentialSaveRevision }, id);
          selected = true;
        } catch (error) {
          // Selecting Chromium commits before the agent can issue a viewer ticket.
          if (error.key === 'error.unavailable') {
            const latest = await api('load');
            selected = !latest.SavedLogin && latest.CredentialRevision === current.CredentialRevision &&
              latest.CredentialSaveRevision === current.CredentialSaveRevision + 1;
          }
          throw error;
        }
      }
      if (typeof link?.ticket !== 'string' || !/^[0-9a-f]{64}$/.test(link.ticket)) throw new DashboardError('error.link');
      return link.ticket;
    }
    openLoginViewer(issueTicket, async () => {
      try {
        for (let retry = 0; ; retry++) {
          try {
            const account = await api('account');
            if (account.state !== 'needs_login') refreshCitiesAfterLogin();
            break;
          }
          catch (err) {
            if (err.key !== 'error.browser_busy' || retry >= 5) throw err;
            await new Promise(resolve => setTimeout(resolve, 700));
          }
        }
        await refreshAccount();
      } catch (err) { await refreshAccount(err); }
    });
  }, displayedAttempt()), failure);

  const form = section.querySelector('#credentials');
  const passwordMode = section.querySelector('#password-mode');
  passwordMode.onclick = () => {
    form.hidden = !form.hidden;
    passwordMode.setAttribute('aria-expanded', String(!form.hidden));
    if (!form.hidden) form.elements.login.focus();
  };
  form.onsubmit = (event) => {
    event.preventDefault();
    if (passwordSave?.saving || passwordSave?.choosingChrome) return;
    const attempt = {
      id: crypto.randomUUID(), revision: CredentialRevision, saveRevision: CredentialSaveRevision,
      saving: true, choosingChrome: false,
    };
    passwordSave = attempt;
    void run(form.querySelector('button'), async () => {
      try {
        try {
          await api('credentials', {
            Login: form.elements.login.value, Password: form.elements.password.value,
            CredentialRevision, CredentialSaveRevision,
          }, attempt.id);
          refreshCitiesAfterLogin();
        } finally {
          form.elements.password.value = '';
        }
        if (!attempt.choosingChrome) await refreshAccount();
      } catch (error) {
        if (!attempt.choosingChrome) await refreshStaleAction(error);
      } finally {
        attempt.saving = false;
        if (!attempt.choosingChrome && passwordSave === attempt) passwordSave = null;
      }
    }, failure);
  };
  const forget = section.querySelector('#forget-credentials');
  if (forget) forget.onclick = () => void run(forget, () => chooseChrome(async (id) => {
    await api('forget-credentials', revisions, id);
    await refreshAccount();
  }, SavedLogin ? displayedAttempt() : null), failure);
  async function showAccountSnapshot(latest) {
    if (latest.CredentialRevision < state.CredentialRevision ||
        latest.CredentialSaveRevision < state.CredentialSaveRevision) return;
    if (viewID !== renderID) {
      const {
        SavedLogin, HasCredentials, CredentialRevision, CredentialSaveRevision,
        AccountStatus, ConfirmedUnix, ReconnectRequired, ReconnectEpisodeID,
      } = latest;
      Object.assign(state, {
        SavedLogin, HasCredentials, CredentialRevision, CredentialSaveRevision,
        AccountStatus, ConfirmedUnix, ReconnectRequired, ReconnectEpisodeID,
      });
      refreshMountedAccount();
      renderConnection();
      return;
    }
    applySnapshot(latest);
    if (tab === 'searches' || tab === 'visits') {
      await switchTab(tab, { reload: false });
      return;
    }
    const wasPending = section.dataset.state === 'verification_pending';
    refreshMountedAccount();
    if (!wasPending && state.AccountStatus === 'verification_pending' && section.isConnected) setTimeout(pollPending, 5000);
  }

  async function pollPending() {
    if (!section.isConnected || state.AccountStatus !== 'verification_pending') return;
    if (!document.hidden) await refreshAccount().catch(() => {});
    if (section.isConnected && state.AccountStatus === 'verification_pending') setTimeout(pollPending, 5000);
  }
  if (state.AccountStatus === 'verification_pending') setTimeout(pollPending, 5000);
}

function hoursLabel(windows) {
  return windows.map(window => `${weekdays[window.weekday]} ${window.from}–${window.to}`).join(' · ');
}

const watchErrors = new Map([
  ['luxmed_unavailable', 'error.luxmed_unavailable'],
  ['luxmed_partial', 'watches.check_partial'],
]);
const timeOf = (date) => `${dateText(date)}, ${clock.format(new Date(date))}`;

// Even a lost response may have changed the watch. Read back once, never replay the command.
async function setStatus(watch, status, button) {
  await run(button, async () => {
    await api('status', { ID: watch.ID, ConfigVersion: watch.ConfigVersion, Status: status });
    if (status === 'deleted') flash(t('watches.deleted'));
  });
  await scheduleView?.reload();
}

async function setAutoBook(button, watch, enabled) {
  await run(button, async () => {
    await api('autobook', { ID: watch.ID, ConfigVersion: watch.ConfigVersion, Enabled: enabled });
    flash(t(enabled ? 'watches.autobook_enabled' : 'watches.autobook_disabled'));
  });
  await scheduleView?.reload();
}

const accessErrors = ['luxmed_authentication', 'luxmed_account_missing'];

// Details and every command of one search.
function watchSheet(watch, opener) {
  const active = watch.Status === 'active';
  const problem = watch.LastError && !accessErrors.includes(watch.LastError)
    ? watchErrors.get(watch.LastError) ?? 'watches.check_error' : '';
  const broken = watch.LastError === 'invalid_filters';
  const facts = broken ? [[t('schedule.last_error'), t('watch.invalid_filters')]] : [
    [t('editor.service'), watch.ServiceName || watch.Name],
    [t('schedule.conditions'), conditions(watch)],
    [t('watches.checked'), watch.LastCheckedAt ? timeOf(watch.LastCheckedAt) : '—'],
    [t('watches.last_success'), watch.LastSuccessAt ? timeOf(watch.LastSuccessAt) : t('watches.never_succeeded')],
    [t('schedule.interval'), t('watches.interval_card', { minutes: Math.ceil(watch.CheckIntervalSeconds / 60) })],
    problem && [t('schedule.last_error'), t(problem)],
    state.Booking && [t('watches.autobook'), t(watch.AutoBook ? 'watches.autobook_on' : 'watches.autobook_off')],
  ].filter(Boolean);
  const dialog = document.createElement('dialog');
  dialog.className = 'watch-sheet';
  dialog.setAttribute('aria-labelledby', 'watch-sheet-title');
  dialog.innerHTML = `<h2 id="watch-sheet-title">${text('schedule.search_settings')}</h2>
    <dl class="sheet-facts">${facts.map(([name, value]) => `<div><dt>${escape(name)}</dt><dd>${escape(value)}</dd></div>`).join('')}</dl>
    <p class="error note" role="status" data-error></p>
    <div class="stack">
      ${active ? `<button type="button" class="secondary" data-check>${text('watches.check_now')}</button>` : ''}
      <button type="button" class="secondary" data-edit>${text('watches.edit')}</button>
      <button type="button" class="secondary" data-status="${active ? 'paused' : 'active'}">${icon(active ? 'pause' : 'play')}${text(active ? 'watches.pause' : 'schedule.resume')}</button>
      ${state.Booking ? `<button type="button" class="secondary" data-autobook aria-pressed="${Boolean(watch.AutoBook)}">${text(watch.AutoBook ? 'watches.autobook_disable' : 'watches.autobook_enable')}</button>` : ''}
      <button type="button" class="flat danger" data-delete>${text('editor.delete')}</button>
      <button type="button" class="secondary" data-close>${text('common.close')}</button>
    </div>`;
  if (broken) dialog.querySelectorAll('[data-edit], [data-autobook], [data-status], [data-check]').forEach(button => button.remove());
  document.body.append(dialog);
  const failure = dialog.querySelector('[data-error]');
  dialog.addEventListener('close', () => {
    dialog.remove();
    if (opener?.isConnected) opener.focus({ preventScroll: true });
  }, { once: true });
  dialog.onclick = (event) => {
    if (event.target === dialog) return dialog.close();
    const button = event.target.closest('button');
    if (!button) return;
    if (button.hasAttribute('data-close')) dialog.close();
    if (button.hasAttribute('data-edit')) {
      dialog.close();
      void editor(watch);
    }
    if (button.dataset.status) {
      dialog.close();
      void setStatus(watch, button.dataset.status, opener);
    }
    if (button.hasAttribute('data-autobook')) {
      dialog.close();
      if (watch.AutoBook) setAutoBook(opener, watch, false);
      else autoBookDialog(opener, watch);
    }
    if (button.hasAttribute('data-delete')) {
      if (!window.confirm(t('editor.confirm_delete'))) return;
      dialog.close();
      void setStatus(watch, 'deleted', opener);
    }
    if (button.hasAttribute('data-check')) {
      void run(button, async () => {
        button.textContent = t('watches.checking_now');
        try {
          const result = await api('check', { ID: watch.ID, ConfigVersion: watch.ConfigVersion });
          flash(result.Partial ? t('watches.check_partial') : t('watches.check_count', { count: result.Count }));
          dialog.close();
          await scheduleView?.reload();
        } catch (error) {
          if (error.key === 'error.stale') {
            dialog.close();
            await scheduleView?.reload();
            flash(errorText(error));
            return;
          }
          throw error;
        } finally {
          button.textContent = t('watches.check_now');
        }
      }, failure);
    }
  };
  dialog.showModal();
}

function doctorLists(favorites, excluded, onlyFavorites, names) {
  return [[favorites, onlyFavorites ? 'doctor.only' : 'doctor.favorites'], [excluded, 'doctor.excluded']]
    .map(([ids, label]) => {
      const entries = Array.from(ids ?? [], id => names?.get(id) || '#' + id);
      return entries.length ? t(label) + ' (' + entries.length + ') · ' + entries.join(', ') : '';
    })
    .filter(Boolean).join(' · ');
}

// Auto-booking acts on the user's behalf, so it needs an explicit confirmation of what it will do.
function autoBookDialog(button, watch) {
  const dialog = document.querySelector('#booking');
  openSession(dialog);
  showNeighbours(dialog, [], () => {});
  dialog.querySelector('#booking-reminders').hidden = true;
  dialog.querySelector('h2').textContent = t('watches.autobook_title');
  // Use the settings layout for conditions. Only a specific time needs large numerals.
  dialog.querySelector('dl').className = 'sheet-facts';
  const { DoctorName, DoctorID, DoctorRules, FacilityIDs, FacilityNames, ...schedule } = watch;
  const rules = doctorLists(DoctorRules?.Favorites, DoctorRules?.Excluded, DoctorRules?.OnlyFavorites);
  const doctor = DoctorID ? DoctorName || '#' + DoctorID : DoctorRules?.OnlyFavorites ? '' : t('editor.any_doctor');
  const clinics = FacilityIDs?.length ? FacilityIDs.map((id, i) => FacilityNames?.[i] || '#' + id).join(', ') : t('editor.all_clinics');
  const facts = [
    ['editor.service', watch.ServiceName || watch.Name],
    ['schedule.conditions', conditions(schedule)],
    ['editor.doctor', [doctor, rules].filter(Boolean).join(' · ')],
    ['editor.clinics', clinics],
  ];
  dialog.querySelector('dl').innerHTML = facts.map(([key, value]) =>
    `<div><dt>${text(key)}</dt><dd>${escape(value)}</dd></div>`).join('');
  const note = dialog.querySelector('#booking-note');
  note.className = 'muted note';
  note.removeAttribute('role');
  note.textContent = t('watches.autobook_note');
  const open = dialog.querySelector('#booking-open');
  open.hidden = false;
  open.lastElementChild.hidden = true;
  open.firstChild.textContent = t('watches.autobook_enable');
  open.onclick = () => { dialog.close(); setAutoBook(button, watch, true); };
  dialog.querySelector('#booking-cancel').textContent = t('common.cancel');
  dialog.querySelector('#booking-cancel').onclick = () => dialog.close();
  dialog.showModal();
}

function searchesScreen(id) {
  show(null, '<div class="schedule-root"></div>');
  const linked = wantedSlot ? { ID: wantedSlot, Day: wantedDay } : null;
  wantedSlot = 0;
  scheduleView = mountSchedule(main.firstElementChild, {
    api: (action, data, options) => api(action, data, '', options),
    state: () => state,
    alive: () => id === renderID,
    async syncState(signal) {
      const latest = await api('load', {}, '', { signal });
      if (id === renderID && !signal.aborted) applySnapshot(latest);
    },
    book: (slot, options) => {
      if (Date.parse(slot.DateTime) > Date.now()) bookingDialog(slot, options);
      else {
        flash(t('history.expired'));
        scheduleView?.refresh(true);
      }
    },
    newWatch: () => void editor(),
    editWatch: (watch) => void editor(watch),
    watchSettings: watchSheet,
    setStatus,
    signIn: () => void switchTab('settings'),
    flash, errorText, ratingLink, pending, icon, linked,
  });
}

function visitsScreen() {
  const visits = state.Bookings ?? [];
  show(titleFor('visits'), `<section class="stack visits" id="booked-visits" aria-label="${text('booking.title')}"></section>
    ${visits.length ? '' : `<div class="empty card"><h2>${text('visits.empty')}</h2><p>${text('visits.empty_hint')}</p>
      <a class="secondary button" href="${portal}" target="_blank" rel="noopener">${text('history.open_portal')} ${icon('link')}</a></div>`}`);
  renderBookings(main.querySelector('#booked-visits'));
}

// Day names come from the catalog: browsers lack some locales (Belarusian falls back to Russian).
const weekdayIndex = new Intl.DateTimeFormat('en', { timeZone, weekday: 'short' });
const dayNames = ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun'];
function dayLabel(value) {
  const label = `${weekdays[dayNames.indexOf(weekdayIndex.format(new Date(value))) + 1]}, ${dateText(value)}`;
  return label[0].toLocaleUpperCase(language) + label.slice(1);
}
function ratingLink(rating) {
  if (!rating || !/^https:\/\/www\.znanylekarz\.pl\/profil\/[a-z-]+$/.test(rating.URL)) return '';
  if (!(rating.Score >= 1 && rating.Score <= 5 && Number.isInteger(rating.Reviews) && rating.Reviews > 0)) return '';
  const score = Number(rating.Score).toLocaleString(language);
  return `<a class="doctor-rating" href="${escape(rating.URL)}" target="_blank" rel="noopener noreferrer">${text('rating.link', { score, reviews: rating.Reviews, source: rating.Source })}</a>`;
}

document.addEventListener('click', event => {
  const link = event.target.closest('a.doctor-rating');
  if (link && telegram?.openLink) {
    event.preventDefault();
    telegram.openLink(link.href);
  }
});

// The booking dialog is shared; each opening gets a session so late answers can tell
// whether the dialog still shows their request.
let dialogSession = 0;
function openSession(dialog) {
  dialog.dataset.session = String(++dialogSession);
  return dialog.dataset.session;
}
const current = (dialog, session) => dialog.open && dialog.dataset.session === session;

function openPortal() {
  if (telegram?.openLink) telegram.openLink(portal);
  else window.open(portal, '_blank', 'noopener');
}

// Do not offer a second submit in this tab while an attempt is pending
// or its result is unknown. The engine owns the durable booking claim.
const uncertainBookings = new Set();

function bindReminder(button, visit) {
  const render = () => {
    button.textContent = t(visit.Reminders ? 'booking.disable' : 'booking.enable');
    button.setAttribute('aria-pressed', String(visit.Reminders));
  };
  render();
  const toggle = () => void run(button, async () => {
    const changed = await api('reminders', { ID: visit.ID, Enabled: !visit.Reminders });
    visit.Reminders = changed.Reminders;
    const stored = state.Bookings?.find(item => item.ID === visit.ID);
    if (stored) stored.Reminders = changed.Reminders;
    if (button.isConnected && !button.hidden && button.onclick === toggle) render();
    flash(t(visit.Reminders ? 'booking.reminders_on' : 'booking.reminders_off'));
  });
  button.onclick = toggle;
}

function renderBookings(target) {
  const visits = state.Bookings ?? [];
  target.hidden = !visits.length;
  target.innerHTML = `${visits.map(visit => {
    const confirmed = visit.Status === 'confirmed';
    return `<article class="card stack">
      <p class="label">${text(confirmed ? 'booking.confirmed' : 'booking.unknown')}</p>
      <strong>${escape(visit.Service)}</strong>
      <time datetime="${escape(visit.DateTime)}">${escape(timeOf(visit.DateTime))}</time>
      <p class="muted">${escape([visit.Doctor, visit.Place].filter(Boolean).join(' · '))}</p>
      ${confirmed ? `<button type="button" class="secondary" data-reminders="${Number(visit.ID)}"></button>
        <button type="button" class="flat" data-calendar="${Number(visit.ID)}">${text('booking.calendar')}</button>` :
        `<a class="flat" href="${portal}">${text('history.confirm_open')}</a>`}
    </article>`;
  }).join('')}`;
  for (const button of target.querySelectorAll('[data-calendar]')) {
    button.onclick = () => downloadVisit(visits.find(item => item.ID === Number(button.dataset.calendar)));
  }
  for (const button of target.querySelectorAll('[data-reminders]')) {
    bindReminder(button, visits.find(item => item.ID === Number(button.dataset.reminders)));
  }
}

// Nearby times of the same search, offered after the chosen one was taken.
function showNeighbours(dialog, items, choose) {
  const box = dialog.querySelector('#booking-neighbours');
  box.hidden = !items.length;
  box.innerHTML = items.length ? `<p class="label">${text('schedule.neighbours')}</p><div class="times">${items.map(item =>
    `<button type="button" class="time wide" data-near="${Number(item.ID)}">${escape(`${dayLabel(item.DateTime)}, ${clock.format(new Date(item.DateTime))}`)}</button>`).join('')}</div>` : '';
  box.onclick = (event) => {
    const button = event.target.closest('[data-near]');
    const next = button && items.find(item => String(item.ID) === button.dataset.near);
    if (next) choose(next);
  };
}

function bookingDialog(slot, options) {
  const { opener, nearby, canSubmit } = options;
  const dialog = document.querySelector('#booking');
  const date = new Date(slot.DateTime);
  showNeighbours(dialog, [], () => {});
  dialog.querySelector('h2').textContent = t('history.confirm_title');
  dialog.querySelector('dl').className = 'booking-facts';
  dialog.querySelector('dl').innerHTML = [
    [t('history.appointment'), slot.Service || t('history.appointment')],
    [dayLabel(date), clock.format(date)],
    [slot.Doctor || t('history.no_doctor'), slot.Facility],
    [slot.Address, ''],
  ].filter(([a]) => a).map(([a, b]) => `<div><dt>${escape(a)}</dt>${b ? `<dd>${escape(b)}</dd>` : ''}</div>`).join('');
  mountPlace(dialog, slot, api, errorText);
  const rating = ratingLink(slot.Rating);
  if (rating) dialog.querySelector('dl').insertAdjacentHTML('beforeend',
    `<div><dt>${text('settings.ratings')}</dt><dd>${rating}</dd></div>`);
  const note = dialog.querySelector('#booking-note');
  const open = dialog.querySelector('#booking-open');
  note.textContent = t(state.Booking ? 'history.book_note' : 'history.confirm_note');
  note.className = 'muted note';
  note.setAttribute('role', 'status');
  open.hidden = false;
  dialog.querySelector('#booking-reminders').hidden = true;
  open.lastElementChild.hidden = Boolean(state.Booking);
  open.firstChild.textContent = `${t(state.Booking ? 'history.book_confirm' : 'history.confirm_open')} `;
  const session = openSession(dialog);
  const uncertain = uncertainBookings.has(slot.ID);
  if (uncertain) {
    note.textContent = t('booking.unknown');
    open.firstChild.textContent = t('history.confirm_open') + ' ';
    open.lastElementChild.hidden = false;
  }
  open.onclick = state.Booking && !uncertain ? () => void run(open, async () => {
    // A background response may have arrived after opening the sheet.
    if (!canSubmit() || Date.parse(slot.DateTime) <= Date.now()) {
      dialog.close();
      flash(t('error.stale'));
      scheduleView?.refresh(true);
      return;
    }
    note.textContent = t('booking.working');
    let visit;
    try {
      uncertainBookings.add(slot.ID);
      visit = await api('book', { ID: slot.ID });
    } catch (error) {
      if (error.status >= 400 && error.status < 500 && error.status !== 408) {
        uncertainBookings.delete(slot.ID);
        if (current(dialog, session)) note.textContent = errorText(error);
        else flash(errorText(error));
        return;
      }
      // A transport failure can happen after the portal received the request.
      visit = await api('booking-status', { ID: slot.ID }).catch(() => ({ Status: 'unknown' }));
    }
    if (!['pending', 'unknown'].includes(visit.Status)) uncertainBookings.delete(slot.ID);
    const confirmed = visit.Status === 'confirmed';
    const outcome = confirmed ? t('booking.confirmed') :
      t(visit.Status === 'taken' ? 'history.book_taken' :
        visit.Status === 'portal' ? 'booking.portal' : 'booking.unknown');
    if (!current(dialog, session)) {
      flash(outcome);
      if (dialog.open) dialog.addEventListener('close', () => scheduleView?.refresh(true), { once: true });
      else scheduleView?.refresh(true);
      return;
    }
    note.className = 'note outcome';
    note.dataset.kind = confirmed ? 'confirmed' : visit.Status;
    note.textContent = outcome;
    if (confirmed) dialog.querySelector('h2').textContent = t('booking.title');
    open.hidden = true;
    if (confirmed) {
      const reminders = dialog.querySelector('#booking-reminders');
      reminders.hidden = false;
      bindReminder(reminders, visit);
    }
    if (visit.Status === 'portal' || visit.Status === 'unknown' || visit.Status === 'pending') {
      open.hidden = false;
      open.firstChild.textContent = `${t('history.confirm_open')} `;
      open.lastElementChild.hidden = false;
      open.onclick = openPortal;
    }
    if (visit.Status === 'taken') {
      showNeighbours(dialog, nearby?.(slot) ?? [], next => {
        dialog.close();
        bookingDialog(next, options);
      });
    }
    dialog.querySelector('#booking-cancel').textContent = t('common.close');
    dialog.addEventListener('close', () => {
      scheduleView?.refresh(true);
    }, { once: true });
  }) : openPortal;
  dialog.querySelector('#booking-cancel').textContent = t('common.cancel');
  dialog.querySelector('#booking-cancel').onclick = () => dialog.close();
  // Closing returns focus to the chosen time, or to its replacement after a refresh.
  dialog.addEventListener('close', () => {
    const target = document.querySelector(`#main [data-slot="${Number(slot.ID)}"]`) ?? opener;
    if (target?.isConnected) target.focus({ preventScroll: true });
  }, { once: true });
  dialog.showModal();
}

function pending(label) {
  return `<div class="pending-mark" role="status"><span class="pending-label">${text(label)}</span></div>`;
}

// The visible schedule and its snapshot are read again every minute and on return.
window.setInterval(() => scheduleView?.refresh(), 60_000);
document.addEventListener('visibilitychange', () => scheduleView?.refresh());

async function getCities(refresh = false) {
  if (!refresh && cities) return cities;
  cityRequest ??= api('cities', { Refresh: true }).then(items => {
    cities = items ?? [];
    main.querySelector('#preferences [name="city"]')?.dispatchEvent(new Event('cities-loaded'));
    return cities;
  }).finally(() => { cityRequest = undefined; });
  return cityRequest;
}

function refreshCitiesAfterLogin() {
  // A launch-time request may still be finishing with the old account session.
  void Promise.resolve(cityRequest).catch(() => {}).then(() => getCities(true)).catch(() => {});
}

function preferredCity(items) {
  if (state.CityID) return items.find(city => city.ID === state.CityID) ?? { ID: state.CityID, Name: state.CityName };
  return items.find(city => city.Name.trim().toLowerCase() === 'warszawa');
}

const option = (id, name) => `<option value="${Number(id)}">${escape(name)}</option>`;
function cityOptions(items, selected, placeholder) {
  if (selected?.ID && !items.some(({ ID }) => ID === selected.ID)) items = [selected, ...items];
  return option(0, placeholder) + items.map(({ ID, Name }) => option(ID, Name)).join('');
}

function preferenceField(name, label, options = '') {
  return `<div class="field">
    <span id="${name}-label">${text(label)}</span>
    <button type="button" class="preference-value" data-field="${name}" aria-haspopup="dialog"
      aria-labelledby="${name}-label ${name}-value"><span id="${name}-value"></span></button>
    <select name="${name}" hidden>${options}</select>
  </div>`;
}

function bindPreferencePicker(form, sheet) {
  const choices = sheet.querySelector('.preference-options');
  let active;
  function sync(select, opening = false) {
    const display = form.querySelector(`#${select.name}-value`);
    const chosen = select.selectedOptions[0];
    display.textContent = chosen?.textContent ?? '';
    display.lang = chosen?.lang || document.documentElement.lang;
    if (active !== select || !sheet.open) return;
    const focusInList = choices.contains(document.activeElement);
    const focused = focusInList ? document.activeElement.value : select.value;
    choices.replaceChildren(...Array.from(select.options, option => {
      const row = document.createElement('button');
      row.type = 'button';
      row.tabIndex = -1;
      row.value = option.value;
      row.textContent = option.textContent;
      if (option.lang) row.lang = option.lang;
      row.setAttribute('aria-pressed', String(option.selected));
      return row;
    }));
    const rows = Array.from(choices.children);
    const target = rows.find(row => row.value === focused) ?? rows.find(row => row.value === select.value);
    if (target) {
      target.tabIndex = 0;
      if (opening || focusInList) target.focus();
    }
  }
  for (const trigger of form.querySelectorAll('[data-field]')) {
    trigger.onclick = () => {
      active = form.elements.namedItem(trigger.dataset.field);
      sheet.querySelector('h2').textContent = form.querySelector(`#${active.name}-label`).textContent;
      trigger.focus({ preventScroll: true });
      sheet.showModal();
      sync(active, true);
    };
  }
  choices.onclick = event => {
    const row = event.target.closest('button');
    if (!row) return;
    active.value = row.value;
    active.dispatchEvent(new Event('change', { bubbles: true }));
    sheet.close();
    sync(active);
  };
  let prefix = '', lastTyped = 0;
  choices.onkeydown = event => {
    const rows = Array.from(choices.children);
    const index = rows.indexOf(document.activeElement);
    let next;
    if (event.key === 'ArrowDown') next = rows[Math.min(index + 1, rows.length - 1)];
    else if (event.key === 'ArrowUp') next = rows[Math.max(index - 1, 0)];
    else if (event.key === 'Home') next = rows[0];
    else if (event.key === 'End') next = rows.at(-1);
    else if (event.key.length === 1 && event.key !== ' ' && !event.ctrlKey && !event.metaKey && !event.altKey) {
      const now = performance.now();
      prefix = (now - lastTyped < 700 ? prefix : '') + event.key.toLocaleLowerCase();
      lastTyped = now;
      next = rows.find(row => row.textContent.toLocaleLowerCase().startsWith(prefix));
    } else return;
    event.preventDefault();
    if (next) {
      rows[index].tabIndex = -1;
      next.tabIndex = 0;
      next.focus();
    }
  };
  sheet.querySelector('.preference-close').onclick = () => sheet.close();
  sheet.onclick = event => {
    if (event.target !== sheet) return;
    const { left, right, top, bottom } = sheet.getBoundingClientRect();
    if (event.clientX < left || event.clientX > right || event.clientY < top || event.clientY > bottom) sheet.close();
  };
  sheet.addEventListener('close', () => { prefix = ''; });
  return sync;
}

// The one-use command lives only in the open dialog. Invalidate pending replies
// too, including when a browser freezes this document for back navigation.
let proofGeneration = 0;
let proofTimer;
function clearLinkProof() {
  proofGeneration++;
  clearTimeout(proofTimer);
  const dialog = main.querySelector('#telegram-proof');
  if (dialog) {
    dialog.querySelector('code').textContent = '';
    if (dialog.open) dialog.close();
  }
}
window.addEventListener('pagehide', clearLinkProof);

function channelSection() {
  return `<section class="card stack" id="channels" aria-labelledby="channels-title">
    <div class="card-head"><h2 id="channels-title">${text('channels.title')}</h2>
      <button type="button" class="flat" data-refresh>${text('channels.refresh')}</button>
    </div>
    <p class="error" role="status"></p>
    <div class="stack" data-routes></div>
    <dialog id="telegram-proof" aria-labelledby="proof-title">
      <h2 id="proof-title">${text('channels.link')}</h2>
      <p class="note">${text('channels.instructions')}</p>
      <div class="stack">
        <code dir="ltr"></code>
        <button type="button" class="primary" data-copy>${text('channels.copy')}</button>
        <p role="status" class="muted"></p>
        <button type="button" class="secondary" data-close>${text('common.close')}</button>
      </div>
    </dialog>
  </section>`;
}

function telegramSettings({ telegramID, telegramEnabled, canLink }) {
  if (telegramID) {
    return `<div class="group">
      <h3>${text('channels.linked', { id: telegramID })}</h3>
      ${canLink ? `<button type="button" class="secondary danger" data-unlink>${text('channels.unlink')}</button>`
        : `<p class="muted">${text('channels.primary')}</p>`}
    </div>`;
  }
  if (!canLink) return `<p class="muted">${text('channels.primary')}</p>`;
  if (!telegramEnabled) return '';
  return `<form class="stack" autocomplete="off">
    <p class="muted" id="telegram-hint">${text('channels.hint')}</p>
    <label class="field">${text('channels.id')}
      <input type="text" inputmode="numeric" pattern="[1-9][0-9]{0,15}" required aria-describedby="telegram-hint">
    </label>
    <button class="secondary" type="submit">${text('channels.link')}</button>
  </form>`;
}

function subscriptions({ id, channel, instance, enabled }) {
  const events = ['slots_found', 'confirmed', 'confirmed_watch_kept', 'unknown', 'day', 'two_hours', 'reconnect_required'];
  return `<fieldset>
    <legend>${escape(channelName(channel))}${['configured', 'browser'].includes(instance) ? '' : ' · ' + escape(instance)} · #${escape(id)}</legend>
    ${events.filter(kind => typeof enabled[kind] === 'boolean').map(kind =>
      `<label class="option"><input type="checkbox" id="channel-${escape(id)}-${kind}" data-id="${escape(id)}" value="${kind}"
        ${enabled[kind] ? 'checked' : ''}>${text('channels.' + kind)}</label>`).join('')}
    ${['configured', 'browser'].includes(instance) ? `<button type="button" class="flat danger" data-disconnect="${Number(id)}">${text('channels.disconnect')}</button>` : ''}
  </fieldset>`;
}

function mountChannels(panel, id) {
  const routes = panel.querySelector('[data-routes]');
  const refresh = panel.querySelector('[data-refresh]');
  const error = panel.querySelector('.error');
  const dialog = panel.querySelector('dialog');
  const current = () => webSession && webBinding && !telegram?.initData && panel.isConnected && id === renderID;

  dialog.oncancel = clearLinkProof;
  dialog.onclose = () => {
    if (!dialog.open) dialog.querySelector('code').textContent = '';
  };
  dialog.querySelector('[data-close]').onclick = clearLinkProof;
  dialog.querySelector('[data-copy]').onclick = async () => {
    const status = dialog.querySelector('[role=status]');
    try {
      await navigator.clipboard.writeText(dialog.querySelector('code').textContent);
      status.textContent = t('channels.copied');
    } catch {
      status.textContent = t('channels.manual');
    }
  };

  async function request(action, payload, toggle, saved) {
    if (!current() || refresh.disabled) return;
    clearLinkProof();
    refresh.disabled = true;
    routes.inert = true;
    error.textContent = '';
    try {
      if (action) {
        const result = await api(action, payload);
        await saved?.(result);
        if (!current()) return;
        // A failed refresh must not offer a stale unlink or undo a saved choice.
        if (toggle) toggle.defaultChecked = payload.enabled;
        else routes.replaceChildren();
        flash(t('settings.saved'));
      }
      const data = await api('channels');
      if (!current()) return;
      const destinations = data.destinations ?? [];
      routes.innerHTML = telegramSettings(data) + (destinations.length ?
        `<p class="muted">${text('channels.auto')}</p>` + destinations.map(subscriptions).join('') :
        `<p class="muted">${text('channels.empty')}</p>`);
      mountNotifications(routes, data, (action, payload, saved) => request(action, payload, null, saved), error);
      const form = routes.querySelector('form');
      if (form) form.onsubmit = event => {
        event.preventDefault();
        void link(form.querySelector('input'));
      };
      const unlink = routes.querySelector('[data-unlink]');
      if (unlink) unlink.onclick = () => {
        if (window.confirm(t('channels.confirm', { id: data.telegramID }))) {
          void request('unlink-telegram', { telegramID: data.telegramID });
        }
      };
    } catch (failure) {
      if (toggle) toggle.checked = toggle.defaultChecked;
      error.textContent = errorText(failure);
    } finally {
      routes.inert = false;
      refresh.disabled = false;
      if (current() && toggle) document.getElementById(toggle.id)?.focus({ preventScroll: true });
    }
  }

  async function link(input) {
    if (!current() || input.readOnly) return;
    clearLinkProof();
    const generation = proofGeneration;
    const expires = Date.now() + 300_000;
    const button = routes.querySelector('button[type="submit"]');
    input.readOnly = true;
    await run(button, async () => {
      if (!Number.isSafeInteger(Number(input.value))) throw new DashboardError('channels.rejected');
      const result = await api('link-telegram', { telegramID: input.value });
      if (!current() || generation !== proofGeneration) return;
      if (typeof result.proof !== 'string' || !/^[A-Z2-7]{26,128}$/.test(result.proof)) throw new Error();
      dialog.querySelector('[role=status]').textContent = '';
      dialog.querySelector('code').textContent = `/link ${result.proof}`;
      dialog.showModal();
      proofTimer = setTimeout(clearLinkProof, Math.max(0, expires - Date.now()));
    }, error);
    input.readOnly = false;
  }
  routes.onchange = event => {
    const input = event.target;
    if (input.matches('input[type="checkbox"]')) {
      void request('subscription', { id: Number(input.dataset.id), kind: input.value, enabled: input.checked }, input);
    }
  };
  refresh.onclick = () => void request();
  void request();
}

// Browser-only: a Telegram session never requests channels or link commands.
function notificationsScreen(id) {
  if (!webSession || telegram?.initData) return settingsScreen(id);
  show(titleFor('notifications'), channelSection());
  mountChannels(main.querySelector('#channels'), id);
}

async function settingsScreen(id) {
  show(titleFor('settings'), `<div class="stack">
    ${accountSection()}
    <fieldset class="appearance">
      <legend>${text('settings.theme')}</legend>
      <div>${['auto', 'light', 'dark'].map(mode => `
        <label><input type="radio" name="theme" value="${mode}" ${document.documentElement.dataset.appearance === mode ? 'checked' : ''}>
          <span>${icon(mode)}${text('settings.theme_' + mode)}</span></label>`).join('')}</div>
    </fieldset>
    <form class="stack" id="preferences">
      <section class="card stack" aria-labelledby="preferences-heading">
        <h2 id="preferences-heading">${text('settings.preferences')}</h2>
        ${preferenceField('city', 'settings.default_city')}
        <button type="button" class="secondary" id="load-cities" hidden>${text('settings.load_cities')}</button>
        ${preferenceField('locale', 'settings.language', Object.entries(languages).map(([code, name]) =>
          `<option value="${code}" lang="${code}">${escape(name)}</option>`).join(''))}
      </section>
      <section class="card stack" aria-labelledby="ratings-heading">
        <h2 id="ratings-heading">${text('settings.ratings')}</h2>
        <label class="option"><input type="checkbox" name="ratings" ${state.Ratings?.Enabled ? 'checked' : ''}>${text('settings.show_ratings')}</label>
        <label class="option"><input type="checkbox" name="znany" ${state.Ratings?.ZnanyLekarz === false ? '' : 'checked'}>${text('settings.source', { source: 'ZnanyLekarz' })}</label>
        <p class="muted">${text('settings.ratings_note')}</p>
      </section>
      <p class="muted error" data-error role="status"></p>
      <button type="submit" class="primary">${text('common.save')}</button>
    </form>
    ${webSession && !telegram?.initData ? channelSection() : ''}
    <dialog class="preference-sheet" aria-labelledby="preference-title">
      <header><h2 id="preference-title"></h2><button type="button" class="preference-close" aria-label="${text('common.close')}">×</button></header>
      <div class="preference-options"></div>
    </dialog></div>`);
  const panel = main.querySelector('#channels');
  if (panel) mountChannels(panel, id);
  if (webSession) addSignOut(main.querySelector(':scope > .stack'));
  const appearance = main.querySelector('.appearance');
  if (window.watcherTheme) appearance.onchange = event => window.watcherTheme.choose(event.target.value);
  else appearance.hidden = true;
  const form = main.querySelector('#preferences');
  const ratingSwitches = { Enabled: form.elements.ratings, ZnanyLekarz: form.elements.znany };
  const syncRatings = () => { form.elements.znany.disabled = !form.elements.ratings.checked; };
  form.elements.ratings.onchange = syncRatings;
  syncRatings();
  const syncPreference = bindPreferencePicker(form, main.querySelector('.preference-sheet'));
  const error = form.querySelector('[data-error]');
  const loadCities = main.querySelector('#load-cities');
  const select = form.elements.city;
  let edited = false;
  select.onchange = () => { edited = true; };
  function fillCities(items) {
    if (id !== renderID) return;
    const selected = edited ? { ID: Number(select.value), Name: select.selectedOptions[0]?.textContent } : preferredCity(items);
    const available = selected?.ID && !items.some(city => city.ID === selected.ID) ? [selected, ...items] : items;
    select.innerHTML = available.map(city => option(city.ID, city.Name)).join('');
    if (selected?.ID) select.value = String(selected.ID);
    else {
      select.prepend(new Option(cities ? t('editor.choose_city') : 'Warszawa', '0'));
      select.value = '0';
    }
    syncPreference(select);
    loadCities.hidden = true;
  }
  fillCities(cities ?? []);
  // The same form may stay open while the LUX MED account reconnects.
  select.addEventListener('cities-loaded', () => fillCities(cities ?? []));
  const load = async () => {
    try { fillCities(await getCities()); }
    catch (failure) {
      if (id === renderID) {
        loadCities.hidden = false;
        error.textContent = errorText(failure);
      }
    }
  };
  if (!cities) void load();
  loadCities.onclick = () => void run(loadCities, load, error);
  form.elements.locale.value = Object.hasOwn(languages, state.Locale) ? state.Locale : language;
  syncPreference(form.elements.locale);
  form.onsubmit = (event) => {
    event.preventDefault();
    void run(form.querySelector('[type="submit"]'), async () => {
      // Preserve concurrent changes in Telegram, including a switch the
      // user toggled twice here before saving the language or city.
      const changes = {};
      for (const [key, input] of Object.entries(ratingSwitches)) {
        if (input.checked !== input.defaultChecked) changes[key] = input.checked;
      }
      form.inert = true;
      try {
        await api('settings', {
          Locale: form.elements.locale.value, CityID: Number(form.elements.city.value),
          Ratings: changes,
        });
        // The write succeeded even if the subsequent snapshot fails.
        for (const [key, value] of Object.entries(changes)) ratingSwitches[key].defaultChecked = value;
        await update('settings');
      } finally {
        form.inert = false;
      }
      flash(t('settings.saved'));
    }, error);
  };
  bindAccount();
}

async function editor(watch, focusPicks = false) {
  const id = ++renderID;
  leaveScreen();
  editing = true;
  markTab('searches');
  syncBack();
  const title = t(watch ? 'editor.edit' : 'watches.new');
  show(title, pending('editor.loading_cities'));
  let options;
  try {
    options = await getCities();
  } catch (error) {
    if (id === renderID) screenError(title, error, () => editor(watch));
    return;
  }
  if (id !== renderID) return;
  const city = watch ? { ID: watch.CityID, Name: watch.CityName } : preferredCity(options) ?? {};
  let service = watch ? { ID: watch.ServiceID, Name: watch.ServiceName } : null;
  let doctor = watch?.DoctorID ?? 0;
  let favorites = new Set(watch?.DoctorRules?.Favorites);
  let excluded = new Set(watch?.DoctorRules?.Excluded);
  let onlyFavorites = Boolean(watch?.DoctorRules?.OnlyFavorites);
  const doctorNames = new Map();
  const ruleSummary = () => doctorLists(favorites, excluded, onlyFavorites, doctorNames);
  let facilities = new Set(watch?.FacilityIDs);
  const existingHours = new Map((watch?.TimeWindows ?? []).map((window) => [window.weekday, window]));
  const presetDays = ['14', '30', '90'];
  const hourPresets = [['', 'editor.any_time'], ['07:00-12:00', 'editor.morning'], ['12:00-17:00', 'editor.afternoon'], ['17:00-21:00', 'editor.evening']];
  // Three short steps instead of one long form: what, when, then a review that saves.
  show(title, `<form class="stack wizard" novalidate>
    <div class="progress"><span class="dots" aria-hidden="true"><i></i><i></i><i></i></span><span id="step-label"></span></div>
    <section class="step" data-step="1">
      <h2 tabindex="-1">${text('editor.what')}</h2>
      <label class="field">${text('editor.city')}<select name="city" required>${cityOptions(options, city, t('editor.choose_city'))}</select></label>
      ${watch ? '' : `<section class="quick-services stack" tabindex="-1" aria-label="${text('editor.recommendations')}">
        <p class="muted" id="picks-status" role="status"></p>
        <div class="stack" id="picks-list"></div>
        <button type="button" class="secondary" id="retry-picks" hidden>${text('common.retry')}</button>
      </section>`}
      <div class="search-field">
        <label class="field">${text('editor.service')}<input type="search" name="query" placeholder="${text('editor.service_placeholder')}" maxlength="80" autocomplete="off"></label>
        <button type="button" class="secondary" id="search-services">${text('editor.find_service')}</button>
      </div>
      <div class="options" id="services" aria-live="polite"></div>
      <p class="selection" id="selected-service" tabindex="-1" data-set="false"></p>
      <a class="flat referrals" href="${referralsPortal}" target="_blank" rel="noopener">${text('editor.referrals')} ${icon('link')}</a>
    </section>
    <section class="step" data-step="2" hidden>
      <h2 tabindex="-1">${text('editor.when')}</h2>
      <div class="group" role="group" aria-labelledby="period-label"><p class="label" id="period-label">${text('editor.period')}</p>
        <div class="chips">${['editor.preset_2w', 'editor.preset_1m', 'editor.preset_3m'].map((key, i) =>
          `<button type="button" class="chip" data-days="${presetDays[i]}">${text(key)}</button>`).join('')}
          <button type="button" class="chip" data-range>${text('editor.date_range')}</button></div></div>
      <select name="dateMode" hidden><option value="days">${text('editor.upcoming')}</option><option value="range">${text('editor.date_range')}</option></select>
      <label class="field" id="days">${text('editor.days_ahead')}<input name="days" type="number" required min="1" max="90" value="${watch?.NextDays || 14}"></label>
      <div class="columns" id="range" hidden>
        <label class="field">${text('editor.from')}<input name="from" type="date" value="${dateOnly(watch?.DateFrom)}"></label>
        <label class="field">${text('editor.to')}<input name="to" type="date" value="${dateOnly(watch?.DateTo)}"></label>
      </div>
      <div class="group" role="group" aria-labelledby="hours-label"><p class="label" id="hours-label">${text('editor.time_of_day')}</p>
        <div class="chips">${hourPresets.map(([hours, key]) => `<button type="button" class="chip" data-hours="${hours}">${text(key)}</button>`).join('')}</div></div>
      <details><summary>${text('editor.days_and_hours')}</summary>
        <p class="muted">${text('editor.hours_hint')}</p>
        ${weekdays.map((day, index) => {
          const window = existingHours.get(index);
          return `<div class="time-row" data-day="${index}">
            <label class="option"><input type="checkbox" ${window ? 'checked' : ''}>${escape(day)}</label>
            <input type="time" aria-label="${text('editor.time_from', { day })}" value="${escape(window?.from || '00:00')}">
            <input type="time" aria-label="${text('editor.time_to', { day })}" value="${escape(window?.to || '23:59')}">
          </div>`;
        }).join('')}
      </details>
    </section>
    <section class="step" data-step="3" hidden>
      <h2 tabindex="-1" id="summary-heading">${text('editor.summary')}</h2>
      <dl id="summary" class="summary"></dl>
      ${state.Booking ? `<p class="muted">${text('watches.autobook_after_save')}</p>` : ''}
      <div class="advanced" id="advanced" hidden>
        <div class="stack">
          <button type="button" class="secondary" id="providers">${text('editor.choose_providers')}</button>
          <div class="stack" id="provider-options"></div>
          <label class="field">${text('editor.interval')}<input name="minutes" type="number" required min="${state.MinimumMinutes}" max="1440" value="${watch ? Math.ceil(watch.CheckIntervalSeconds / 60) : state.DefaultMinutes}"></label>
        </div>
      </div>
      ${watch ? `<button type="button" class="flat danger" id="delete">${text('editor.delete')}</button>` : ''}
    </section>
    <p class="muted error" data-error role="status"></p>
    <div class="dock step-nav">
      <button type="button" class="secondary" id="back"></button>
      <button type="button" class="primary" id="next">${text('common.next')}</button>
      <button type="submit" class="primary" id="save" hidden>${text('editor.save')}</button>
    </div>
  </form>`);
  const form = main.querySelector('form');
  const fields = form.elements;
  const results = form.querySelector('#services');
  const quickPicks = form.querySelector('.quick-services');
  const picksList = form.querySelector('#picks-list');
  const picksStatus = form.querySelector('#picks-status');
  const retryPicks = form.querySelector('#retry-picks');
  const picked = form.querySelector('#selected-service');
  const providers = form.querySelector('#providers');
  const providerOptions = form.querySelector('#provider-options');
  const summary = form.querySelector('#summary');
  const error = form.querySelector('[data-error]');
  let serviceSearch = 0;
  let serviceSearchOffset = 0;
  let picksRequest = 0;

  // A closed disclosure cannot show native validation; open it so the user sees the problem.
  form.addEventListener('invalid', (event) => {
    const details = event.target.closest('details');
    if (details) details.open = true;
  }, true);

  function providerSummary() {
    const select = providerOptions.querySelector('select');
    const doctorName = !doctor ? ruleSummary() || t('editor.any_doctor')
      : select ? select.selectedOptions[0]?.textContent : watch?.DoctorName;
    const boxes = [...providerOptions.querySelectorAll('[data-facility]:checked')];
    const clinics = !facilities.size ? t('editor.all_clinics')
      : (boxes.length ? boxes.map((box) => box.dataset.name) : watch?.FacilityNames ?? []).filter(Boolean).join(', ')
        || String(facilities.size);
    return { doctorName, clinics };
  }
  function selectedHours() {
    return [...form.querySelectorAll('[data-day]')].filter(row => row.querySelector('[type="checkbox"]').checked).map(row => {
      const [from, to] = row.querySelectorAll('input[type="time"]');
      return { weekday: Number(row.dataset.day), from: from.value, to: to.value };
    });
  }
  function summarize() {
    markChips();
    const range = fields.dateMode.value === 'range';
    const preset = form.querySelector(`[data-days="${fields.days.value}"]`);
    const dates = !range ? preset?.textContent ?? t('watches.period_days', { days: fields.days.value })
      : fields.from.value && fields.to.value ? `${dateText(fields.from.value)} — ${dateText(fields.to.value)}` : '—';
    const { doctorName, clinics } = providerSummary();
    const hours = selectedHours();
    const rows = [
      ['editor.service', service?.Name ?? t('editor.choose_service'), 1],
      ['editor.city', Number(fields.city.value) ? fields.city.selectedOptions[0]?.textContent : t('editor.choose_city'), 1],
      ['editor.period', dates, 2],
      ['editor.days_and_hours', form.querySelector('[data-hours][aria-pressed="true"]')?.textContent ?? hoursLabel(hours), 2],
      ['editor.doctor', doctorName, 'doctor'],
      ['editor.clinics', clinics, 'clinics'],
      ['editor.interval', fields.minutes.value || '—', 'minutes'],
    ];
    if (!summary.childElementCount) {
      summary.innerHTML = rows.map(([label, , destination]) => `<div><dt>${text(label)}</dt><dd></dd>
        <button type="button" class="flat change" data-goto="${destination}" aria-label="${escape(`${t('editor.change')}: ${t(label)}`)}">${text('editor.change')}</button></div>`).join('');
    }
    rows.forEach(([, value], index) => { summary.children[index].querySelector('dd').textContent = value ?? ''; });
  }
  function markSelection() {
    picked.textContent = service ? t('editor.selected_service', { service: service.Name }) : t('editor.choose_service');
    picked.dataset.set = String(Boolean(service));
    providers.disabled = !service;
    if (service && (doctor || favorites.size || excluded.size || facilities.size) && !providerOptions.querySelector('select')) {
      providerOptions.textContent = [ruleSummary(), watch?.DoctorName, ...(watch?.FacilityNames ?? [])].filter(Boolean).join(' · ');
    }
    for (const button of quickPicks?.querySelectorAll('[data-service]') ?? []) {
      button.setAttribute('aria-pressed', String(Number(button.dataset.service) === service?.ID));
    }
    summarize();
  }
  function resetProviders() {
    doctor = 0;
    favorites.clear();
    excluded.clear();
    doctorNames.clear();
    onlyFavorites = false;
    facilities = new Set();
    providerOptions.replaceChildren();
  }
  function selectService(item) {
    if (service?.ID !== item.ID) resetProviders();
    service = item;
    serviceSearch++;
    results.replaceChildren();
    markSelection();
    picked.focus();
  }
  async function loadQuickPicks() {
    if (!quickPicks) return;
    const request = ++picksRequest;
    const cityID = Number(fields.city.value);
    picksList.replaceChildren();
    quickPicks.hidden = false;
    retryPicks.hidden = true;
    picksStatus.hidden = false;
    picksStatus.textContent = t(cityID ? 'editor.loading_recommendations' : 'editor.choose_city');
    if (!cityID) return;
    try {
      const { Referred, Recent, Saved, Popular, PortalIncomplete } = await api('procedure-picks', { CityID: cityID });
      if (id !== renderID || request !== picksRequest) return;
      const groups = [
        ['editor.referred_services', Referred],
        ['editor.recent_services', Recent],
        ['editor.saved_services', Saved],
        ['editor.popular_services', Popular],
      ];
      for (const [label, items] of groups) {
        if (!items?.length) continue;
        const choices = items.map(({ ID, Name }) =>
          `<button type="button" class="secondary" data-service="${ID}" aria-pressed="false">${escape(Name)}</button>`);
        picksList.insertAdjacentHTML('beforeend', `<section><h3>${text(label)}</h3>
          <div class="actions">${choices.slice(0, 2).join('')}</div>
          ${choices.length > 2 ? `<details class="more-options"><summary>${text('common.more')}</summary>
            <div class="actions">${choices.slice(2).join('')}</div></details>` : ''}
        </section>`);
        const group = picksList.lastElementChild;
        for (const item of items) group.querySelector(`[data-service="${item.ID}"]`).onclick = () => selectService(item);
      }
      picksStatus.hidden = !PortalIncomplete && picksList.childElementCount > 0;
      if (!picksStatus.hidden) {
        picksStatus.textContent = t(PortalIncomplete ? 'error.luxmed_unavailable' : 'editor.no_recommendations');
      }
      retryPicks.hidden = !PortalIncomplete;
      // Nothing to recommend: drop the block instead of announcing its absence.
      const empty = !PortalIncomplete && !picksList.childElementCount;
      quickPicks.hidden = empty;
      markSelection();
    } catch (error) {
      if (id !== renderID || request !== picksRequest) return;
      picksStatus.textContent = errorText(error);
      retryPicks.hidden = false;
    }
  }
  if (retryPicks) retryPicks.onclick = () => void loadQuickPicks();
  fields.city.value = city.ID || 0;
  fields.city.onchange = () => {
    serviceSearch++;
    service = null;
    resetProviders();
    results.replaceChildren();
    markSelection();
    void loadQuickPicks();
  };
  function updateDates() {
    const range = fields.dateMode.value === 'range';
    form.querySelector('#range').hidden = !range;
    form.querySelector('#days').hidden = range;
    fields.from.disabled = fields.to.disabled = !range;
    fields.from.required = fields.to.required = range;
    fields.days.disabled = range;
  }
  fields.dateMode.value = watch?.DateFrom ? 'range' : 'days';
  fields.dateMode.onchange = updateDates;
  updateDates();
  markSelection();
  // Keep the summary current for every field change without extra state.
  form.addEventListener('input', summarize);
  form.addEventListener('change', summarize);
  if (focusPicks) (fields.city.value === '0' ? fields.city : quickPicks)?.focus();
  void loadQuickPicks();
  const search = form.querySelector('#search-services');
  async function findServices(append = false) {
    const cityID = Number(fields.city.value);
    if (!cityID) throw new DashboardError('error.city_first');
    if (!append) {
      serviceSearchOffset = 0;
      results.innerHTML = `<p class="muted">${text('editor.searching')}</p>`;
    }
    const seq = ++serviceSearch;
    let response;
    try {
      response = await api('procedures', { CityID: cityID, Query: fields.query.value.trim(), Offset: serviceSearchOffset });
    } catch (failure) {
      if (!append && seq === serviceSearch) results.replaceChildren();
      throw failure;
    }
    const { Items, More } = response;
    if (seq !== serviceSearch) return;
    results.querySelector('[data-more]')?.remove();
    const items = Items ?? [];
    serviceSearchOffset += items.length;
    const html = items.map(({ ID, Name }) => `<button type="button" class="secondary" data-service="${ID}">${escape(Name)}</button>`).join('');
    if (!append) results.replaceChildren();
    results.insertAdjacentHTML('beforeend', html || `<p class="muted">${text('editor.no_services')}</p>`);
    for (const item of items) {
      results.querySelector(`[data-service="${item.ID}"]`).onclick = () => selectService(item);
    }
    if (More) {
      results.insertAdjacentHTML('beforeend', `<button type="button" class="flat" data-more>${text('common.more')}</button>`);
      const next = results.lastElementChild;
      next.onclick = () => void run(next, () => findServices(true), error);
    }
  }
  fields.query.oninput = () => {
    serviceSearch++;
    results.replaceChildren();
  };
  fields.query.onkeydown = (event) => {
    if (event.key === 'Enter' && !event.isComposing) {
      event.preventDefault();
      search.click();
    }
  };
  search.onclick = () => void run(search, () => findServices(), error);
  providers.onclick = () => void loadProviders();

  function loadProviders() {
    return run(providers, async () => {
      const selectedCity = fields.city.value;
      const selectedService = service.ID;
      const { Doctors, Facilities } = await api('providers', { CityID: Number(selectedCity), ServiceID: selectedService });
      if (selectedCity !== fields.city.value || selectedService !== service?.ID) return;
      providerOptions.innerHTML = `<label class="field">${text('editor.doctor')}<select name="doctor">
        ${option(0, t('editor.any_doctor'))}${(Doctors ?? []).map((person) => option(person.ID, [person.AcademicTitle, person.FirstName, person.LastName].filter(Boolean).join(' '))).join('')}
        </select></label>
        <div data-rating aria-live="polite" hidden></div>
        <div class="doctor-lists" data-list>
          <div class="doctor-actions"><button type="button" class="secondary" data-favorite>☆ ${text('doctor.favorite')}</button>
            <button type="button" class="secondary" data-exclude>${text('doctor.exclude')}</button></div>
          <p class="muted">${text('doctor.hint')}</p>
          <div class="chips" data-selected></div>
          <label class="option"><input type="checkbox" data-only>${text('doctor.only')}</label>
        </div>
        <div><p class="muted">${text('editor.facilities_hint')}</p>
        <div class="options">${(Facilities ?? []).map(({ ID, Name, Address }) => `<label class="option">
          <input type="checkbox" data-facility="${ID}" data-name="${escape(Name)}" ${facilities.has(ID) ? 'checked' : ''}><span>${escape(Name)}${Address ? `<br><span class="muted">${escape(Address)}</span>` : ''}</span></label>`).join('')}</div></div>`;
      fields.doctor.value = doctor;
      const rating = providerOptions.querySelector('[data-rating]');
      let ratingRequest = 0;
      async function showRating(selected) {
        const request = ++ratingRequest;
        rating.hidden = true;
        rating.replaceChildren();
        if (!selected || !state.Ratings?.Enabled || !state.Ratings.ZnanyLekarz) return;
        const result = await api('doctor-rating', {
          CityID: Number(selectedCity), ServiceID: selectedService, DoctorID: selected,
        }).catch(() => null);
        if (request !== ratingRequest || !rating.isConnected || doctor !== selected) return;
        rating.innerHTML = ratingLink(result?.Rating);
        rating.hidden = !rating.firstChild;
      }
      for (const opt of fields.doctor.options) doctorNames.set(Number(opt.value), opt.textContent);
      const favorite = providerOptions.querySelector('[data-favorite]');
      const exclude = providerOptions.querySelector('[data-exclude]');
      const only = providerOptions.querySelector('[data-only]');
      const selected = providerOptions.querySelector('[data-selected]');
      function renderRules() {
        fields.doctor.value = doctor;
        if (!favorites.size) onlyFavorites = false;
        only.checked = onlyFavorites;
        only.disabled = !favorites.size;
        selected.replaceChildren();
        for (const set of [favorites, excluded]) {
          for (const id of set) {
            const button = document.createElement('button');
            button.type = 'button';
            button.className = 'chip';
            button.textContent = (set === favorites ? '★ ' : '− ') + (doctorNames.get(id) || '#' + id) + ' ×';
            button.setAttribute('aria-label', t('doctor.remove') + ' ' + button.textContent);
            button.onclick = () => { set.delete(id); renderRules(); };
            selected.append(button);
          }
        }
        // A selected individual cannot silently override an existing list.
        fields.doctor.setCustomValidity(doctor && (favorites.size || excluded.size) ? t('doctor.conflict') : '');
        favorite.disabled = exclude.disabled = !doctor ||
          (favorites.size + excluded.size >= 100 && !favorites.has(doctor) && !excluded.has(doctor));
        summarize();
      }
      function addToList(target) {
        favorites.delete(doctor);
        excluded.delete(doctor);
        target.add(doctor);
        doctor = 0;
        void showRating(doctor);
        renderRules();
        fields.doctor.focus();
      }
      favorite.onclick = () => addToList(favorites);
      exclude.onclick = () => addToList(excluded);
      only.onchange = () => { onlyFavorites = only.checked; renderRules(); };
      fields.doctor.onchange = () => {
        doctor = Number(fields.doctor.value);
        void showRating(doctor);
        renderRules();
      };
      renderRules();
      void showRating(doctor);
      for (const checkbox of providerOptions.querySelectorAll('[data-facility]')) {
        checkbox.onchange = () => {
          const facility = Number(checkbox.dataset.facility);
          if (checkbox.checked) facilities.add(facility);
          else facilities.delete(facility);
        };
      }
      summarize();
    }, error);
  }

  for (const row of form.querySelectorAll('[data-day]')) {
    const day = Number(row.dataset.day);
    const checkbox = row.querySelector('[type="checkbox"]');
    checkbox.onchange = () => {
      if (!checkbox.checked) return;
      for (const other of form.querySelectorAll('[data-day]')) {
        if (other !== row && (day === 0 || Number(other.dataset.day) === 0)) other.querySelector('[type="checkbox"]').checked = false;
      }
    };
  }
  function markChips() {
    const range = fields.dateMode.value === 'range';
    for (const chip of form.querySelectorAll('[data-days]')) chip.setAttribute('aria-pressed', String(!range && chip.dataset.days === fields.days.value));
    form.querySelector('[data-range]').setAttribute('aria-pressed', String(range));
    const hours = selectedHours();
    for (const chip of form.querySelectorAll('[data-hours]')) {
      const [from, to] = chip.dataset.hours.split('-');
      const on = chip.dataset.hours ? hours.length === 1 && hours[0].weekday === 0 && hours[0].from === from && hours[0].to === to : !hours.length;
      chip.setAttribute('aria-pressed', String(on));
    }
  }
  for (const chip of form.querySelectorAll('[data-days], [data-range]')) {
    chip.onclick = () => {
      fields.dateMode.value = chip.dataset.days ? 'days' : 'range';
      if (chip.dataset.days) fields.days.value = chip.dataset.days;
      updateDates();
      summarize();
      if (!chip.dataset.days) fields.from.focus();
    };
  }
  // A time-of-day chip writes the "Every day" row; specific days stay in the disclosure below.
  for (const chip of form.querySelectorAll('[data-hours]')) {
    chip.onclick = () => {
      for (const row of form.querySelectorAll('[data-day]')) row.querySelector('[type="checkbox"]').checked = false;
      if (chip.dataset.hours) {
        const every = form.querySelector('[data-day="0"]');
        const [from, to] = every.querySelectorAll('input[type="time"]');
        [from.value, to.value] = chip.dataset.hours.split('-');
        every.querySelector('[type="checkbox"]').checked = true;
      }
      summarize();
    };
  }

  const back = form.querySelector('#back');
  const next = form.querySelector('#next');
  const save = form.querySelector('#save');
  const stepLabel = form.querySelector('#step-label');
  let step = 1;
  function goTo(n, focus = true) {
    step = n;
    for (const section of form.querySelectorAll('.step')) section.hidden = Number(section.dataset.step) !== n;
    form.querySelectorAll('.dots i').forEach((dot, i) => { dot.dataset.on = String(i < n); });
    stepLabel.textContent = t('editor.step', { n });
    back.textContent = t(n === 1 ? 'common.cancel' : 'common.back');
    next.hidden = n === 3;
    save.hidden = n !== 3;
    error.textContent = '';
    if (n === 3) summarize();
    if (focus) {
      window.scrollTo(0, 0);
      form.querySelector(`[data-step="${n}"] h2`).focus({ preventScroll: true });
    }
  }
  function serviceMissing() {
    goTo(1, false);
    picked.dataset.set = 'error';
    picked.textContent = t('editor.choose_service');
    picked.focus();
  }
  function stepInvalid(n) {
    if (n === 2) {
      const today = dateOnly(new Date());
      const last = new Date(today + 'T00:00:00Z');
      last.setUTCDate(last.getUTCDate() + 90);
      fields.from.max = fields.to.max = last.toISOString().slice(0, 10);
      fields.to.min = fields.from.value > today ? fields.from.value : today;
      for (const row of form.querySelectorAll('[data-day]')) {
        const checked = row.querySelector('[type="checkbox"]').checked;
        const [from, to] = row.querySelectorAll('[type="time"]');
        from.required = to.required = checked;
        to.min = checked ? from.value : '';
      }
    }
    const inputs = form.querySelectorAll(`[data-step="${n}"] :is(input, select)`);
    const invalid = [...inputs].find((field) => field.willValidate && !field.validity.valid &&
      (field.type !== 'time' || field.closest('[data-day]').querySelector('[type="checkbox"]').checked));
    if (!invalid) return false;
    if (n !== step) goTo(n, false);
    invalid.closest('details')?.setAttribute('open', '');
    invalid.closest('#advanced')?.removeAttribute('hidden');
    invalid.focus();
    invalid.reportValidity();
    error.textContent = t('error.invalid_fields');
    return true;
  }
  next.onclick = () => {
    if (step === 1 && !service) return serviceMissing();
    if (stepInvalid(step)) return;
    goTo(step + 1);
  };
  back.onclick = () => (step === 1 ? void switchTab('searches') : goTo(step - 1));
  const advanced = form.querySelector('#advanced');
  summary.onclick = async (event) => {
    const target = event.target.closest('[data-goto]');
    if (!target) return;
    const destination = target.dataset.goto;
    if (destination === '1' || destination === '2') {
      goTo(Number(destination));
      return;
    }
    advanced.hidden = false;
    if (destination === 'minutes') {
      fields.minutes.focus();
      return;
    }
    const focused = document.activeElement;
    if (!fields.doctor && !providers.disabled) await loadProviders();
    if (step !== 3 || !form.isConnected || document.activeElement !== focused) return;
    const field = destination === 'doctor' ? fields.doctor : providerOptions.querySelector('[data-facility]');
    (field ?? providers).focus();
  };
  // Editing starts at the review: everything is already filled in.
  goTo(watch ? 3 : 1, false);

  async function recoverConflict(failure) {
    if (!watch || ![412, 428].includes(failure.status)) throw failure;
    if (id !== renderID) return;
    await switchTab('searches');
    flash(errorText(failure));
  }

  form.onsubmit = (event) => {
    event.preventDefault();
    if (step < 3) {
      next.click();
      return;
    }
    void run(save, async () => {
      if ([1, 2, 3].some(stepInvalid)) return;
      if (!service) return serviceMissing();
      const windows = selectedHours();
      const range = fields.dateMode.value === 'range';
      form.inert = true;
      try {
        const saved = await api('watch', { ID: watch?.ID ?? 0, ConfigVersion: watch?.ConfigVersion ?? 0, ReturnVersion: true, CityID: Number(fields.city.value), ServiceID: service.ID, DoctorID: doctor,
          DoctorRules: { Favorites: [...favorites], Excluded: [...excluded], OnlyFavorites: onlyFavorites },
          FacilityIDs: [...facilities], DateFrom: range ? fields.from.value : '', DateTo: range ? fields.to.value : '',
          NextDays: range ? 0 : Number(fields.days.value), TimeWindows: windows, CheckMinutes: Number(fields.minutes.value) });
        selectWatch(saved.ID);
      } catch (failure) {
        return recoverConflict(failure);
      } finally {
        form.inert = false;
      }
      if (id !== renderID) return;
      await switchTab('searches');
      if (tab === 'searches') flash(t('watches.saved'));
    }, error);
  };
  const remove = form.querySelector('#delete');
  if (remove) remove.onclick = () => {
    if (!window.confirm(t('editor.confirm_delete'))) return;
    void run(remove, async () => {
      try {
        await api('status', { ID: watch.ID, ConfigVersion: watch.ConfigVersion, Status: 'deleted' });
      } catch (failure) {
        return recoverConflict(failure);
      }
      selectWatch(0);
      await update('searches');
      flash(t('watches.deleted'));
    }, error);
  };
}

function screenError(title, error, retry) {
  show(title, `<div class="card stack"><p class="error">${escape(errorText(error))}</p>${retry ? `<button type="button" class="secondary">${text('common.retry')}</button>` : ''}</div>`);
  if (retry) main.querySelector('button').onclick = retry;
}

// Leaving a screen cancels its reads and timers before the next one renders.
function leaveScreen() {
  scheduleView?.destroy();
  scheduleView = null;
  editing = false;
}

async function switchTab(next, { reload = true } = {}) {
  clearLinkProof();
  clearTimeout(flashTimer);
  announcement.textContent = '';
  leaveScreen();
  tab = next;
  const id = ++renderID;
  markTab(tab);
  syncBack();
  try {
    if (reload) {
      main.inert = true;
      const indicator = setTimeout(() => {
        if (id === renderID) show(titleFor(next), pending('dashboard.loading'), false);
      }, 180);
      try {
        const latest = await api('load');
        if (id !== renderID) return;
        applySnapshot(latest);
      } finally {
        clearTimeout(indicator);
      }
    }
    if (tab === 'searches') searchesScreen(id);
    if (tab === 'visits') visitsScreen();
    if (tab === 'notifications') await notificationsScreen(id);
    if (tab === 'settings') await settingsScreen(id);
  } catch (error) {
    if (id === renderID) screenError(titleFor(next), error, () => switchTab(next, { reload }));
  }
}

function applySnapshot(latest) {
  state = latest;
  setLanguage(Object.hasOwn(languages, state.Locale) ? state.Locale : initialLanguage(telegram));
  renderLanguage();
}

async function update(next) {
  applySnapshot(await api('load'));
  topbar.hidden = false;
  await switchTab(next, { reload: false });
}

async function start() {
  const params = new URLSearchParams(location.search);
  setLanguage(initialLanguage(telegram, params.get('lang')));
  renderLanguage();
  if (telegramLaunch && !telegram?.initData) {
    // /mini or a messenger launch without verifiable init data: never fall back to cookies.
    screenError('Luxmed Watcher', new DashboardError('error.open_from_bot'));
    return;
  }
  if (!telegramLaunch && !await startWebSession()) return;
  const requested = legacyTabs[params.get('tab')] ?? params.get('tab');
  // A verified chat link wins over the requested tab.
  const initial = wantedSlot ? 'searches' : requested;
  try {
    if (!webSession) ({ token: apiToken } = await api('auth'));
    void getCities(true).catch(() => {});
    await update(tabs.includes(initial) ? initial : 'searches');
  } catch (error) {
    screenError('Luxmed Watcher', error, error?.key === 'error.access_denied' ? undefined : () => {
      show('Luxmed Watcher', pending('dashboard.loading'), false);
      void start();
    });
  }
}

// Keep the proof in this document only. Never silently adopt a later login.
function endWebTab() {
  clearLinkProof();
  leaveScreen();
  webBinding = '';
  topbar.hidden = true;
  document.querySelectorAll('dialog[open]').forEach(dialog => dialog.remove());
  main.replaceChildren();
  location.replace('/app?session=changed');
}

function codeLogin() {
  topbar.hidden = true;
  show('Luxmed Watcher', `<form id="code-login" class="card stack" method="post">
    <p>${text('web.code_hint')}</p>
    <code>docker compose exec luxmed-watcher luxmed-watcher ctl code</code>
    <label class="field">${text('web.code')}
      <input type="password" name="code" autocomplete="one-time-code" maxlength="128" required>
    </label>
    <p role="alert" class="error" hidden></p>
    <button class="primary" type="submit">${escape(webText('sign_in'))}</button>
  </form>`, true, 'login');
  const form = main.querySelector('#code-login');
  const error = form.querySelector('[role="alert"]');
  const button = form.querySelector('button');
  form.onsubmit = async event => {
    event.preventDefault();
    if (button.disabled) return;
    button.disabled = true;
    error.hidden = true;
    try {
      const response = await fetch('/api/dashboard/web/login', {
        method: 'POST', redirect: 'error', cache: 'no-store', signal: AbortSignal.timeout(10_000),
        body: form.elements.code.value.trim(),
      });
      if (response.status === 204) return location.reload();
      error.textContent = t(response.status === 401 ? 'web.code_invalid' : 'error.unavailable');
    } catch {
      error.textContent = t('error.unavailable');
    }
    error.hidden = false;
    button.disabled = false;
    form.elements.code.select();
  };
}

function webLogin(denied = false) {
  topbar.hidden = true;
  show('Luxmed Watcher', `<div class="card stack">
    ${denied ? `<p role="alert">${text('error.access_denied')}</p>` : ''}
    <a class="primary button" href="/api/dashboard/web/login">${escape(webText('sign_in'))}</a></div>`);
  if (denied && webBinding) addSignOut(main.querySelector('.card'));
}

async function startWebSession() {
  if (new URLSearchParams(location.search).get('session') === 'changed') {
    screenError('Luxmed Watcher', new DashboardError('error.reopen'), () => location.replace('/app'));
    return false;
  }
  try {
    const response = await fetch('/api/dashboard/web/session', {
      method: 'POST', redirect: 'error', cache: 'no-store', headers: {
        'Content-Type': 'application/json', ...(webBinding && { [webHeader]: webBinding }),
      },
      body: '{}', signal: AbortSignal.timeout(19_000),
    });
    if (response.status === 401) {
      if (webBinding) endWebTab();
      else if (response.headers.get('X-Watcher-Login') === 'code') codeLogin();
      else webLogin();
      return false;
    }
    if (response.status === 404 || response.status === 405) {
      screenError('Luxmed Watcher', new DashboardError('error.open_from_bot'));
      return false;
    }
    if (response.status !== 200 && response.status !== 403) throw new Error();
    const data = await response.json();
    if (typeof data.binding !== 'string' || !/^[0-9a-f]{64}$/.test(data.binding) ||
        (webBinding && webBinding !== data.binding)) throw new Error();
    webBinding = data.binding;
    if (!webEvents && typeof BroadcastChannel !== 'undefined') {
      webEvents = new BroadcastChannel('watcher-web-login');
      webEvents.onmessage = checkWebTab;
      webEvents.postMessage('check');
    }
    if (response.status === 403) {
      webLogin(true);
      return false;
    }
    if (data.authenticated !== true || data.telegram !== false) throw new Error();
    webSession = true;
    return true;
  } catch {
    screenError('Luxmed Watcher', new DashboardError('error.unavailable'), () => void start());
    return false;
  }
}

async function checkWebTab() {
  if (!webSession || !webBinding) return;
  try {
    const response = await fetch('/api/dashboard/web/session', {
      method: 'POST', redirect: 'error', cache: 'no-store', headers: { [webHeader]: webBinding },
      signal: AbortSignal.timeout(19_000),
    });
    if (!response.ok || (await response.json()).binding !== webBinding) endWebTab();
  } catch {
    endWebTab();
  }
}

window.addEventListener('pageshow', event => { if (event.persisted) void checkWebTab(); });

function addSignOut(parent) {
  if (parent.querySelector('[data-sign-out]')) return;
  const button = document.createElement('button');
  button.type = 'button';
  button.className = 'secondary sign-out';
  button.dataset.signOut = '';
  button.textContent = webText('sign_out');
  button.onclick = async () => {
    clearLinkProof();
    button.disabled = true;
    try {
      const response = await fetch('/api/dashboard/web/logout', {
        method: 'POST', redirect: 'error', cache: 'no-store', headers: { [webHeader]: webBinding },
        signal: AbortSignal.timeout(19_000),
      });
      if (response.status === 401) return endWebTab();
      if (response.status !== 204) throw new Error();
      webEvents?.postMessage('check');
      location.replace('/app');
    } catch {
      button.disabled = false;
      flash(t('error.unavailable'));
    }
  };
  parent.append(button);
}

telegram?.expand();
telegram?.enableVerticalSwipes?.();

// Back closes the topmost dialog first, then a nested screen, then returns to Searches.
function syncBack() {
  const button = telegram?.BackButton;
  if (!telegramLaunch || !button) return;
  if (document.querySelector('dialog[open]') || editing || tab !== 'searches') button.show?.();
  else button.hide?.();
}
telegram?.BackButton?.onClick?.(() => {
  const dialog = [...document.querySelectorAll('dialog[open]')].at(-1);
  if (dialog) {
    // Let each dialog run its own cancel handling, such as erasing a link command.
    if (dialog.dispatchEvent(new Event('cancel', { cancelable: true }))) dialog.close();
  } else if (editing || tab !== 'searches') void switchTab('searches');
});
new MutationObserver(syncBack).observe(document.body, { subtree: true, childList: true, attributes: true, attributeFilter: ['open'] });

main.addEventListener('click', (event) => {
  const link = event.target.closest('a');
  if (![portal, referralsPortal].includes(link?.href) || !telegram?.openLink) return;
  event.preventDefault();
  telegram.openLink(link.href);
});

topbar.onclick = (event) => {
  const button = event.target.closest('[data-tab]');
  if (button) void switchTab(button.dataset.tab);
};
export const ready = start();
