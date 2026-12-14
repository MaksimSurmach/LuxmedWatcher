#!/usr/bin/env python3
"""Design preview for the Mini App: serves tools/miniapp/web with canned API data.

    python3 tools/miniapp/preview/server.py [port] [host]

Listens on 127.0.0.1 unless a host is given.

Open /mini (Telegram) or /app (browser), optionally with ?scenario=empty|session|long|booking
(booking: the server offers booking; the 08:30 time answers "taken", others "confirmed") and &lang=pl|en|ru|uk|be.
No Telegram, database or LUX MED account is needed."""
import hashlib, json, sys, pathlib, secrets
from functools import lru_cache
from threading import Lock
from zoneinfo import ZoneInfo
from datetime import datetime, timedelta, timezone
from html import escape
from http.cookies import SimpleCookie
from collections import Counter
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlparse, parse_qs

ROOT = pathlib.Path(__file__).resolve().parents[3]
WEB = ROOT / 'tools/miniapp/web'
I18N = ROOT / 'internal/i18n/web'
STUB = '<script>window.Telegram={WebApp:{initDataUnsafe:{user:{first_name:"Anna",last_name:"Kowalska"}},initData:%s,ready(){},expand(){},openLink(u){window.__opened=u}}}</script>'
SCENARIOS = {'', 'empty', 'session', 'long', 'booking'}
LANGS = {'pl', 'en', 'ru', 'uk', 'be'}

TYPES = {'.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.html': 'text/html', '.woff2': 'font/woff2'}

WARSAW = ZoneInfo("Europe/Warsaw")

def day(offset, hh, mm):
    d = (datetime.now(WARSAW) + timedelta(days=offset)).replace(hour=hh, minute=mm, second=0, microsecond=0)
    return d.isoformat().replace('+00:00', 'Z')

# One small, disposable sandbox per browser and scenario.
@lru_cache(maxsize=64)
def session(browser, scenario):
    return dict(watches=watches(scenario), next_id=3, visits={}, taken=set(), login=scenario == 'session',
                settings=dict(CityID=1, CityName='Warszawa', Ratings={}))

lock = Lock()

def slots(scenario, state):
    if scenario == 'empty' or 1 not in state['watches'] or state.get('edited'):
        return []
    long = scenario == 'long'
    f1 = 'Centrum Medyczne Warszawa' if not long else 'Centrum Medyczne Warszawa-Śródmieście Specjalistyczne Poradnie Kardiologiczne'
    a1 = 'ul. Postępu 21C' if not long else 'ul. Marszałkowska-Wspólna im. Generała Władysława Sikorskiego 121/123 lok. 4'
    d1 = 'Anna Nowak' if not long else 'dr hab. n. med. Małgorzata Wierzchowska-Przybyszewska'
    svc = 'Echo serca (USG serca)' if not long else 'Konsultacja kardiologiczna z zaleceniami po badaniu echokardiograficznym'
    row = lambda i, t, doc, fac, adr, st='new': dict(ID=i, WatchID=1, DateTime=t, Service=svc, Doctor=doc, Facility=fac, Address=adr, Status=st)
    rows = [row(1, day(5, 8, 15), d1, f1, a1), row(2, day(5, 8, 30), d1, f1, a1),
            row(3, day(5, 9, 40), 'Jan Mazur', f1, a1),
            row(6, day(5, 11, 0), 'Jan Mazur', f1, 'ul. Prosta 51'),
            row(4, day(6, 12, 5), 'Jan Mazur', f1, 'ul. Prosta 51'),
            row(5, day(-1, 10, 0), d1, f1, a1, 'expired')]
    now = datetime.now(timezone.utc)
    return [r for r in rows if r['ID'] not in state['taken'] and r['ID'] not in state['visits']
            and r['Status'] != 'expired' and datetime.fromisoformat(r['DateTime']) > now]

def schedule(state, available, query):
    saved = state['watches']
    watch = query.get('WatchID') or next(iter(saved), 0)
    if watch and watch not in saved:
        raise KeyError(watch)
    doctors, facilities, days, matches = {}, {}, Counter(), []
    for row in available:
        if row['WatchID'] != watch:
            continue
        doctor = 2 if row['Doctor'] == 'Jan Mazur' else 1
        facility = 2 if row['Address'] == 'ul. Prosta 51' else 1
        doctors[doctor] = dict(ID=doctor, Name=row['Doctor'])
        facilities[facility] = dict(ID=facility, Name=row['Facility'], Address=row['Address'])
        if query.get('DoctorID', doctor) != doctor or query.get('FacilityID', facility) != facility:
            continue
        dt = datetime.fromisoformat(row['DateTime']).astimezone(WARSAW)
        period = 'am' if dt.hour < 12 else 'pm' if dt.hour < 17 else 'eve'
        if query.get('Period', 'all') not in ('all', period):
            continue
        date = dt.date().isoformat()
        days[date] += 1
        if not query.get('Day') or query['Day'] == date:
            matches.append(dict(row, DoctorID=doctor, FacilityID=facility, City='Warszawa', CityID=1, ServiceID=11))
    def distinct(key):
        return len({r[key] for r in matches})
    revision = hashlib.sha256(json.dumps(matches, sort_keys=True).encode()).hexdigest()
    return dict(AsOf=datetime.now(WARSAW).isoformat(), SelectedWatchID=watch, TotalUnique=len(available), Revision=revision,
                ConfigVersion=saved.get(watch, {}).get('ConfigVersion', 0),
                WatchCounts=[dict(WatchID=i, Count=len(available) if i == 1 else 0) for i in saved],
                Matched=dict(Slots=len(matches), Days=int(bool(matches)) if query.get('Day') else len(days),
                             Doctors=distinct('DoctorID'), Facilities=distinct('FacilityID')),
                Days=[dict(Date=d, Count=c) for d, c in days.items()], Doctors=list(doctors.values()),
                Facilities=list(facilities.values()), Slots=matches, More=False)

def history(state, available, params):
    groups = {}
    for row in available:
        day = datetime.fromisoformat(row['DateTime']).astimezone(WARSAW).date().isoformat()
        groups.setdefault(day, []).append(row)
    requested = params.get('Day', '')
    day = requested if requested in groups else next(iter(groups), '')
    linked = next((row for row in groups.get(day, []) if row['ID'] == params.get('SlotID')), None)
    return dict(Day=day, Linked=linked, Bookings=list(state['visits'].values()), Days=[dict(Date=k, Count=len(v)) for k,v in groups.items()],
                Slots=groups.get(day, []) if requested else available, More=False)

def watches(scenario):
    checked = (datetime.now(WARSAW) - timedelta(minutes=1)).isoformat()
    base = dict(ID=1, ConfigVersion=1, Name='Echo serca', ServiceID=11, ServiceName='Echo serca (USG serca)', CityID=1, CityName='Warszawa', Status='active',
                NextDays=14, DateFrom=None, DateTo=None, DoctorName='', TimeWindows=[], CheckIntervalSeconds=600,
                LastCheckedAt=checked, LastSuccessAt=checked, LastError='')
    if scenario == 'long':
        base.update(ServiceName='Konsultacja kardiologiczna z zaleceniami po badaniu echokardiograficznym', CityName='Warszawa-Śródmieście',
                    DoctorName='dr hab. n. med. Małgorzata Wierzchowska-Przybyszewska')
    second = dict(base, ID=2, ServiceID=13, Name='Ortopeda', DoctorName='', ServiceName='Konsultacja ortopedyczna', Status='paused', LastSuccessAt=None, LastCheckedAt=None)
    if scenario == 'session':
        base.update(LastError='luxmed_authentication', LastSuccessAt=day(-1, 9, 42))
    if scenario == 'booking':
        second['AutoBook'] = True
    return {1: base, 2: second}

def book(state, available, sid):
    visits = state['visits']
    if sid in visits:
        return visits[sid]
    slot = next((item for item in available if item['ID'] == sid), None)
    if sid == 2 or slot is None:
        if sid == 2:
            state['taken'].add(sid)
        return {'Status': 'taken'}
    visits[sid] = dict(slot, Status='confirmed', Place=slot['Address'], Automatic=False, Reminders=False)
    return visits[sid]

def reminders(state, data):
    visit = state['visits'][data['ID']]
    visit['Reminders'] = bool(data['Enabled'])
    return visit

def change(state, action, data):
    saved = state['watches']
    key = data.get('ID')
    if action == 'watch' and not key:
        key = state['next_id']
        state['next_id'] += 1
        watch = dict(ID=key, ConfigVersion=0, CityName='Warszawa', Status='active')
    else:
        watch = saved[key]
        if watch['ConfigVersion'] != data.get('ConfigVersion'):
            return 412, {}
    if action == 'status':
        if data['Status'] == 'deleted':
            del saved[key]
            return 200, {}
        if data['Status'] not in ('active', 'paused'):
            return 400, {}
        watch['Status'] = data['Status']
    elif action == 'autobook':
        watch['AutoBook'] = data['Enabled']
    else:
        name = {11: 'Echo serca (USG serca)', 12: 'Konsultacja dermatologiczna', 13: 'Konsultacja ortopedyczna'}[data['ServiceID']]
        fields = ('CityID', 'ServiceID', 'DoctorID', 'FacilityIDs', 'DateFrom', 'DateTo', 'NextDays', 'TimeWindows')
        watch.update({field: data.get(field) for field in fields}, AutoBook=False, Name=name, ServiceName=name,
                     CheckIntervalSeconds=data['CheckMinutes'] * 60)
        saved[key] = watch
        # The canned times only describe the original search.
        if key == 1:
            state['edited'] = True
    watch['ConfigVersion'] += 1
    return 200, dict(ID=key, ConfigVersion=watch['ConfigVersion'])

def pick(params, key, allowed, default):
    value = params.get(key, [default])[0]
    return value if value in allowed else default

def choose(q):
    values = [(k, pick(q, k, allowed, '')) for k, allowed in (('scenario', SCENARIOS), ('lang', LANGS))]
    return '&'.join(f'{k}={v}' for k, v in values if v) or 'preview'

class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def send(self, body, ctype, code=200):
        self.send_response(code)
        u = urlparse(self.path)
        if u.path in ('/', '/app', '/mini') and 'sandbox' not in SimpleCookie(self.headers.get('Cookie', '')):
            self.send_header('Set-Cookie', 'sandbox=' + secrets.token_hex(16) + '; Path=/; HttpOnly; SameSite=Strict')
        if u.path == '/app':
            self.send_header('Set-Cookie', 'preview=' + choose(parse_qs(u.query)) + '; Path=/api; SameSite=Strict')
        self.send_header('Content-Type', ctype); self.send_header('Content-Length', str(len(body))); self.end_headers(); self.wfile.write(body)
    def do_GET(self):
        u = urlparse(self.path); q = parse_qs(u.query)
        if u.path == '/i18n.js':
            dictionaries = {lang: json.loads((I18N / f'{lang}.json').read_bytes()) for lang in sorted(LANGS)}
            return self.send(('export default ' + json.dumps(dictionaries)).encode(), TYPES['.js'])
        if u.path.startswith('/i18n/'):
            locale = u.path[6:]
            if locale not in LANGS: return self.send(b'', 'text/plain', 404)
            return self.send((I18N / f'{locale}.json').read_bytes(), 'application/json')
        if u.path == '/' and q.get('embedded') == ['1']:
            locale = pick(q, 'lang', LANGS, 'pl')
            labels = json.loads((I18N / f'{locale}.json').read_bytes())
            html = ('<main><h1>LUX MED · Preview</h1><button>' + escape(labels['viewer.finish']) +
                    '</button></main><script>document.querySelector("button").onclick=async()=>{'
                    'await frameElement.loginSession.issueTicket();frameElement.loginSession.finish()}</script>')
            return self.send(html.encode(), 'text/html; charset=utf-8')
        name = 'dashboard.html' if u.path in ('/', '/mini', '/app') else u.path.lstrip('/')
        f = (WEB / name).resolve()
        if WEB not in f.parents or not f.is_file(): return self.send(b'', 'text/plain', 404)
        body = f.read_bytes()
        if name in ('dashboard.html', 'index.html'):
            locale = pick(q, 'lang', LANGS, 'pl')
            labels = json.loads((I18N / f'{locale}.json').read_bytes())
            for field, value in {
                'Locale': locale, 'JavaScript': labels['common.javascript_required'],
                'Loading': labels['dashboard.loading'], 'Unavailable': labels['error.unavailable'],
            }.items():
                body = body.replace(('{{.' + field + '}}').encode(), escape(value).encode())
            # Scenario and language travel in initData, then in the session token, because the page
            # sends no Referer and the API calls carry no query string.
            # Only allow-listed values reach the inline script, and '<' is escaped for the HTML context.
            params = json.dumps(choose(q)).replace('<', '\\u003c')
            if u.path != '/app':
                body = body.replace(b'</head>', (STUB % params).encode() + b'</head>')
        self.send(body, TYPES.get(f.suffix, 'application/octet-stream'))
    def do_POST(self):
        try:
            n = int(self.headers.get('Content-Length') or 0)
        except ValueError:
            return self.send(b'{}', 'application/json', 400)
        if not 0 <= n <= 32768:
            return self.send(b'{}', 'application/json', 413)
        body = self.rfile.read(n)
        action = self.path.rsplit('/', 1)[-1]
        raw = self.headers.get('X-Telegram-Init-Data') if action == 'auth' else self.headers.get('Authorization', '').removeprefix('Bearer ')
        cookie = SimpleCookie(self.headers.get('Cookie', ''))
        if not raw:
            raw = cookie['preview'].value if 'preview' in cookie else ''
        params = parse_qs(raw or '')
        scenario, lang = pick(params, 'scenario', SCENARIOS, ''), pick(params, 'lang', LANGS, 'pl')
        if 'sandbox' not in cookie:
            return self.send(b'{}', 'application/json', 401)
        try:
            with lock:
                state = session(cookie['sandbox'].value, scenario)
                code, result = dispatch(self.headers, action, json.loads(body or b'{}'), raw, scenario, lang, state)
                response = json.dumps(result).encode()
        except (ValueError, KeyError, TypeError):
            return self.send(b'{}', 'application/json', 400)
        self.send(response, 'application/json', code)


def dispatch(headers, action, data, raw, scenario, lang, state):
    booking = scenario == 'booking'
    if not isinstance(data, dict):
        return 400, {}
    if action in ('status', 'autobook', 'watch'):
        return change(state, action, data)
    if action in ('connect', 'resume-viewer'):
        state['login'] = False
        if 1 in state['watches']:
            state['watches'][1]['LastError'] = ''
        return 200, {'ticket': secrets.token_hex(32)}
    settings = state['settings']
    if action == 'settings':
        if data['Locale'] not in LANGS or data['CityID'] not in (0, 1) or not isinstance(data.get('Ratings', {}), dict):
            return 400, {}
        settings.update(Locale=data['Locale'], CityID=data['CityID'], CityName='Warszawa' if data['CityID'] else '')
        settings['Ratings'].update(data.get('Ratings', {}))
        return 200, {}
    if not booking and action in ('book', 'booking-status', 'reminders'):
        return 404, {}
    available = slots(scenario, state)
    account = 'needs_login' if state['login'] else 'connected'
    handler = {'auth': lambda: {'token': raw or ''},
            'booking-status': lambda: state['visits'].get(data['ID'], {'Status': 'unknown'}),
            'book': lambda: book(state, available, data['ID']),
            'check': lambda: dict(Count=len(available) if data['ID'] == 1 else 0, Partial=False),
            'reminders': lambda: reminders(state, data),
            'load': lambda: dict(Watches=list(state['watches'].values()), AvailableSlots=len(available), AccountStatus=account,
                                 Booking=booking, Bookings=list(state['visits'].values()), MinimumMinutes=2,
                                 DefaultMinutes=10, **{'Locale': lang, **settings}),
            'session': lambda: dict(authenticated=True, telegram=False, binding='a' * 64),
            'channels': lambda: dict(destinations=[], telegramEnabled=False, canLink=False),
            'schedule': lambda: schedule(state, available, data),
            'history': lambda: history(state, available, data),
            'account': lambda: dict(state=account),
            'cities': lambda: [dict(ID=1, Name='Warszawa')],
            'procedures': lambda: dict(Items=[dict(ID=11, Name='Echo serca (USG serca)'), dict(ID=12, Name='Konsultacja dermatologiczna')], More=False),
            'procedure-picks': lambda: dict(Recent=[dict(ID=11, Name='Echo serca (USG serca)')], Popular=[dict(ID=12, Name='Konsultacja dermatologiczna'), dict(ID=13, Name='Konsultacja ortopedyczna')]),
            'providers': lambda: dict(Doctors=[dict(ID=1, FirstName='Anna', LastName='Nowak')], Facilities=[dict(ID=1, Name='Centrum Medyczne Warszawa', Address='ul. Postępu 21C')])}.get(action)
    return (200, handler()) if handler else (404, {})

if __name__ == '__main__':
    port = int(sys.argv[1]) if len(sys.argv) > 1 else 8765
    host = sys.argv[2] if len(sys.argv) > 2 else '127.0.0.1'
    ThreadingHTTPServer((host, port), H).serve_forever()
