import { language, t } from '/language.js';

const providers = { osm: 'OpenStreetMap', apple: 'Apple Maps', google: 'Google Maps', waze: 'Waze' };

// The origin exists only in this open sheet. No URL, storage or API call includes it.
function distance(lat, lon, destination) {
  const rad = Math.PI / 180;
  const h = Math.sin((destination.Lat - lat) * rad / 2) ** 2 +
    Math.cos(lat * rad) * Math.cos(destination.Lat * rad) * Math.sin((destination.Lon - lon) * rad / 2) ** 2;
  return 12742 * Math.asin(Math.sqrt(Math.min(1, h)));
}

function links(parent, items) {
  parent.replaceChildren();
  for (const [name, url] of Object.entries(items)) {
    if (!url.startsWith('https://')) continue;
    // Keep URLs out of href attributes so link previews cannot disclose a query.
    const link = document.createElement('button');
    link.type = 'button';
    link.className = 'flat';
    link.textContent = providers[name] ?? name;
    link.onclick = () => {
      const telegram = window.Telegram?.WebApp;
      if (telegram?.initData && telegram.openLink) telegram.openLink(url);
      else window.open(url, '_blank', 'noopener,noreferrer');
    };
    parent.append(link);
  }
}

export function mountPlace(dialog, slot, api, errorText) {
  dialog.querySelector('.place-details')?.remove();
  const panel = document.createElement('details');
  panel.className = 'place-details';
  panel.innerHTML = '<summary></summary><section></section>';
  panel.querySelector('summary').textContent = t('place.title');
  dialog.querySelector('dl').after(panel);
  const body = panel.querySelector('section');
  dialog.addEventListener('close', () => panel.remove(), { once: true });
  let loaded = false;
  panel.ontoggle = async () => {
    if (!panel.open || loaded) return;
    loaded = true;
    body.textContent = t('schedule.loading');
    try {
      const place = await api('place', { ID: slot.ID });
      if (!panel.isConnected) return;
      body.innerHTML = '<nav></nav><div class="geo"></div><strong></strong><p class="muted" data-disclosure></p><nav></nav>';
      const [maps, directories] = body.querySelectorAll('nav');
      links(maps, place.Maps);
      links(directories, place.Directories);
      body.querySelector('strong').textContent = t('place.directories');
      const directory = place.Directories.RankingLekarzy;
      const name = directory && new URL(directory).searchParams.get('q');
      if (name) body.querySelector('[data-disclosure]').textContent = t('place.share', { name });
      if (!place.Address) return;
      const geo = body.querySelector('.geo');
      geo.innerHTML = '<p class="muted"></p><button class="secondary" type="button"></button><p role="status"></p>';
      geo.firstElementChild.textContent = t('place.notice');
      const lookup = geo.querySelector('button');
      lookup.textContent = t('place.lookup');
      lookup.onclick = async () => {
        lookup.disabled = true;
        geo.lastElementChild.textContent = t('schedule.loading');
        try {
          const result = await api('place', { ID: slot.ID, LookupPL: true });
          if (!panel.isConnected) return;
          links(maps, result.Maps);
          distanceForm(geo, result.Destination);
        } catch (error) {
          geo.lastElementChild.textContent = error.status === 422 ? t('place.unknown') : errorText(error);
          lookup.disabled = false;
        }
      };
    } catch (error) {
      body.textContent = errorText(error);
      loaded = false;
    }
  };
}

function distanceForm(geo, destination) {
  geo.innerHTML = '<button type="button" class="secondary"></button><label class="field"><span></span><input type="text" autocomplete="off" placeholder="52.2319, 21.0068"></label><output role="status"></output>';
  const gps = geo.querySelector('button');
  const input = geo.querySelector('input');
  const output = geo.querySelector('output');
  geo.querySelector('span').textContent = t('place.coordinates');
  gps.textContent = t('place.gps');
  function show(lat, lon) {
    if (!(Math.abs(lat) <= 90 && Math.abs(lon) <= 180)) {
      output.textContent = t('error.invalid_fields');
      return;
    }
    const km = distance(lat, lon, destination).toLocaleString(language, { maximumFractionDigits: 2 });
    output.textContent = t('place.distance', { km });
  }
  input.oninput = () => {
    const values = input.value.trim().split(/[,;\s]+/);
    if (!input.value.trim()) output.textContent = '';
    else if (values.length === 2 && values.every(Boolean)) show(Number(values[0]), Number(values[1]));
    else output.textContent = t('error.invalid_fields');
  };
  gps.onclick = () => {
    const fail = () => { output.textContent = t('place.denied'); };
    if (!navigator.geolocation) return fail();
    input.value = '';
    output.textContent = t('schedule.loading');
    navigator.geolocation.getCurrentPosition(({ coords }) => {
      if (geo.isConnected && !input.value) show(coords.latitude, coords.longitude);
    }, fail, { timeout: 10000 });
  };
}
