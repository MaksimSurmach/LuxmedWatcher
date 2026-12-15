import { t } from '/language.js';

const channelNames = {
  discord: 'Discord', slack: 'Slack', matrix: 'Matrix', homeassistant: 'Home Assistant',
  ntfy: 'ntfy', gotify: 'Gotify', email: 'Email', telegram: 'Telegram', webpush: 'Web Push',
};

export function channelName(channel) {
  return Object.hasOwn(channelNames, channel) ? channelNames[channel] : channel;
}

async function browserSubscription(key) {
  if (await Notification.requestPermission() !== 'granted') throw new Error();
  await navigator.serviceWorker.register('/watcher-push.js');
  const registration = await Promise.race([
    navigator.serviceWorker.ready,
    new Promise((_, reject) => setTimeout(reject, 15000)),
  ]);
  const raw = atob(key.replaceAll('-', '+').replaceAll('_', '/'));
  const subscription = await registration.pushManager.subscribe({
    userVisibleOnly: true, applicationServerKey: Uint8Array.from(raw, c => c.charCodeAt(0)),
  });
  const { endpoint, keys } = subscription.toJSON();
  return { endpoint, keys };
}

async function currentBrowserSubscription() {
  const registration = await navigator.serviceWorker.getRegistration('/watcher-push.js');
  return registration?.pushManager.getSubscription();
}

const deviceKey = 'watcher.push.destination';

export function mountNotifications(routes, data, request, error) {
  function add(label, action) {
    const button = document.createElement('button');
    button.type = 'button';
    button.className = 'secondary';
    button.textContent = label;
    button.onclick = async () => {
      button.disabled = true;
      try { await action(); }
      catch { error.textContent = t('channels.push_error'); }
      finally { button.disabled = false; }
    };
    routes.prepend(button);
    return button;
  }

  const destinations = data.destinations ?? [];
  for (const channel of data.available ?? []) {
    if (destinations.some(d => d.channel === channel && d.instance === 'configured')) continue;
    add(t('channels.connect', { channel: channelName(channel) }), () => request('connect-notification', { channel }));
  }

  let device;
  try { device = Number(localStorage.getItem(deviceKey)); } catch {}
  if (data.pushKey) {
    if (window.isSecureContext && 'Notification' in window && 'PushManager' in window && navigator.serviceWorker) {
      const enable = add(t('channels.push'), async () => {
        const subscription = await browserSubscription(data.pushKey);
        await request('connect-notification', { channel: 'webpush', subscription }, ({ id }) => {
          try { localStorage.setItem(deviceKey, String(id)); } catch {}
        });
      });
      // Browser storage can outlive a subscription. Check without asking
      // permission and only update the button from this render.
      if (destinations.some(d => d.channel === 'webpush' && d.id === device)) {
        enable.hidden = true;
        currentBrowserSubscription().catch(() => null).then(sub => {
          if (sub) enable.remove();
          else enable.hidden = false;
        });
      }
    } else {
      const note = document.createElement('p');
      note.className = 'muted';
      note.textContent = t('channels.push_unavailable');
      routes.prepend(note);
    }
  }

  for (const button of routes.querySelectorAll('[data-disconnect]')) {
    const id = Number(button.dataset.disconnect);
    button.onclick = () => request('disconnect-notification', { id }, async () => {
      if (id !== device) return;
      try {
        const sub = await currentBrowserSubscription();
        await sub?.unsubscribe();
      } catch {
        error.textContent = t('channels.push_cleanup');
      }
      try { localStorage.removeItem(deviceKey); } catch {}
    });
  }
}

// Escape text before folding at 75 octets, including the continuation space.
function field(name, value) {
  const clean = String(value).replace(/[\\;,]/g, '\\$&').replace(/\r\n?|\n/g, '\\n');
  const encoder = new TextEncoder();
  let line = name + ':', size = line.length;
  for (const ch of clean) {
    const length = encoder.encode(ch).length;
    if (size + length > 75) { line += '\r\n '; size = 1; }
    line += ch;
    size += length;
  }
  return line;
}

function utc(date) {
  return date.toISOString().split('.')[0].replace(/[-:]/g, '') + 'Z';
}

// This is an explicit local download. No calendar provider receives visit data.
export function downloadVisit(visit) {
  if (!visit || visit.Status !== 'confirmed') return;
  const start = utc(new Date(visit.DateTime));
  const ics = [
    'BEGIN:VCALENDAR', 'VERSION:2.0', 'PRODID:-//LuxmedWatcher//Visits//EN', 'BEGIN:VEVENT',
    field('UID', Number(visit.ID) + '-' + start + '@' + location.hostname),
    'DTSTAMP:' + utc(new Date()), 'DTSTART:' + start, 'CLASS:PRIVATE',
    field('SUMMARY', visit.Service || 'LUX MED'), field('LOCATION', visit.Place || ''),
    field('DESCRIPTION', visit.Doctor || ''), 'END:VEVENT', 'END:VCALENDAR', '',
  ];
  const url = URL.createObjectURL(new Blob([ics.join('\r\n')], { type: 'text/calendar;charset=utf-8' }));
  const link = document.createElement('a');
  link.href = url;
  link.download = 'visit.ics';
  link.click();
  setTimeout(() => URL.revokeObjectURL(url), 30_000);
}
