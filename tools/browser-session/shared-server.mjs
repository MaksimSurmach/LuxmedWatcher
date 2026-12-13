import { randomBytes, timingSafeEqual } from 'node:crypto';
import { createServer } from 'node:http';
import { WebSocket, WebSocketServer } from 'ws';
import { allowedPortalResources, isBookingRequest, readBookingBody } from './portal-api.mjs';
import { requestPortalResource } from './direct-session.mjs';
import { checkPortal, observeSession, portalOrigin } from './session.mjs';
import { startScreencast } from './screencast-server.mjs';
import { loadWorkerConfig } from './worker-config.mjs';

const idleTime = { chromium: 15 * 60_000, steel: 15_000 };
// Stay below the supervisor's and Compose's stop grace periods.
const stopTimeout = 25_000;
let config;
try {
  config = loadWorkerConfig();
} catch (error) {
  console.error(`browser worker: ${error.message}`);
  process.exit(78);
}
const { viewerOrigin, profileDir, backend: mode } = config;
const authorization = Buffer.from(`Bearer ${config.key}`);
let provider;
if (mode === 'chromium') {
  const { createChromiumProvider } = await import('./chromium-provider.mjs');
  provider = await createChromiumProvider({ profileDir, executablePath: config.chromiumPath });
} else {
  const { createSteelProvider } = await import('./steel-provider.mjs');
  provider = await createSteelProvider({ profileDir, baseURL: config.steelBaseURL, cdpURL: config.steelCdpURL });
}

const profiles = new Map();
const views = new Set();
const wss = new WebSocketServer({ noServer: true, maxPayload: 8192, handleProtocols: () => 'binary' });
let stopping = false;

function reply(res, status, body = '', retryAfter, bookingNotSent) {
  res.writeHead(status, {
    'Content-Type': 'application/json',
    'Cache-Control': 'no-store',
    ...(retryAfter && { 'Retry-After': retryAfter }),
    ...(bookingNotSent && { 'X-Luxmed-Booking-Not-Sent': '1' }),
  }).end(body);
}

function authorized(req) {
  const presented = Buffer.from(req.headers.authorization ?? '');
  return authorization.byteLength === presented.byteLength && timingSafeEqual(authorization, presented);
}

function target(req) {
  if (!authorized(req) || stopping) return;
  const url = new URL(req.url, viewerOrigin);
  const match = /^\/accounts\/([1-9]\d{0,15})(\/.*)$/.exec(url.pathname);
  if (!match || !Number.isSafeInteger(Number(match[1])) || url.search.length > 4096) return;
  return { id: match[1], route: match[2], search: url.search };
}

function entryFor(id) {
  let entry = profiles.get(id);
  if (entry) return entry;
  if (profiles.size >= 12) return;
  entry = { busy: false, viewer: null, ticket: '', expires: 0, needsLogin: false };
  profiles.set(id, entry);
  return entry;
}

function deferCleanup(id, entry) {
  clearTimeout(entry.idle);
  entry.idle = setTimeout(() => {
    if (!entry.busy && !entry.viewer && !entry.parked) profiles.delete(id);
  }, Math.max(idleTime[mode], entry.expires - Date.now()));
  entry.idle.unref();
}

// Shutdown waits for portal and booking requests that already reached LuxMed.
const inflight = new Set();
const api = createServer((req, res) => {
  const task = handleApi(req, res).catch(() => {
    if (!res.headersSent) reply(res, 503);
  });
  inflight.add(task);
  void task.finally(() => inflight.delete(task));
});

async function handleApi(req, res) {
  if (req.method === 'GET' && req.url === '/healthz') return reply(res, stopping ? 503 : 200);
  const address = target(req);
  if (!address) return reply(res, 403);
  const { id, route, search } = address;
  const isViewer = req.method === 'POST' && route === '/viewer' && !search;
  const booking = isBookingRequest(req.method, route, search);
  if (!isViewer && !booking && (req.method !== 'GET' || route !== '/session' && !allowedPortalResources.has(route))) return reply(res, 404);
  const entry = entryFor(id);
  if (!entry || entry.busy || entry.viewer || !isViewer && (entry.parked || Date.now() < entry.expires)) return reply(res, 409);
  if (isViewer) {
    entry.ticket = randomBytes(32).toString('hex');
    entry.expires = Date.now() + 45_000;
    deferCleanup(id, entry);
    return reply(res, 200, JSON.stringify({ ticket: entry.ticket }));
  }

  entry.busy = true;
  try {
    if (entry.needsLogin) return reply(res, 401);
    const payload = booking ? await readBookingBody(req) : undefined;
    if (booking && !payload) return reply(res, 400, '', undefined, true);
    const { status, body, retryAfter, bookingNotSent } = await requestPortalResource(profileDir, id, route + search, { payload });
    entry.needsLogin = status === 401;
    return reply(res, status, body, retryAfter, bookingNotSent);
  } catch (error) {
    reply(res, error?.code === 'BROWSER_BUSY' ? 409 : 503);
  } finally {
    entry.busy = false;
    if (!stopping) deferCleanup(id, entry);
  }
}

const web = createServer((_req, res) => reply(res, 404));
web.on('upgrade', (req, socket, head) => {
  const address = target(req);
  const entry = address && profiles.get(address.id);
  const protocols = (req.headers['sec-websocket-protocol'] ?? '').split(',').map(value => value.trim());
  if (!address || req.headers.origin !== viewerOrigin || address.route !== '/vnc' || address.search ||
    !entry || entry.busy || entry.viewer || Date.now() >= entry.expires ||
    !protocols.includes('binary') || !protocols.includes(`ticket-${entry.ticket}`)) {
    socket.end('HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n');
    return;
  }
  entry.ticket = '';
  entry.expires = 0;
  wss.handleUpgrade(req, socket, head, (client) => {
    const task = view(address.id, entry, client);
    views.add(task);
    void task.finally(() => views.delete(task));
  });
});

async function view(id, entry, socket) {
  entry.viewer = socket;
  const timeout = setTimeout(() => socket.close(1012), 10 * 60_000);
  socket.on('message', () => timeout.refresh());
  // A sleeping Telegram client may leave a half-open TCP connection.
  let alive = true;
  socket.on('pong', () => { alive = true; });
  const heartbeat = setInterval(() => {
    if (!alive) return socket.terminate();
    alive = false;
    socket.ping();
  }, 12_000);
  const disconnected = new Promise(resolve => socket.once('close', (code, reason) => resolve(code === 1000 && reason.toString() === 'finished')));
  socket.once('error', () => socket.terminate());
  const resumed = entry.parked;
  clearTimeout(entry.parkTimer);
  entry.parked = null;
  let handle = resumed;
  let cleanup;
  let finished = false;

  try {
    handle ??= await provider.open(id);
    if (socket.readyState === WebSocket.OPEN) {
      if (!resumed) {
        const report = observeSession(handle.page.context());
        report(await checkPortal(handle.page));
      }
      if (socket.readyState === WebSocket.OPEN) cleanup = await startScreencast(handle.page, socket);
    }
    finished = await disconnected;
  } catch (error) {
    socket.close(error?.code === 'BROWSER_BUSY' ? 1013 : 1011);
    await disconnected;
  } finally {
    clearTimeout(timeout);
    clearInterval(heartbeat);
    await cleanup?.().catch(() => {});
    if (handle && !stopping && !finished && cleanup && mode === 'chromium') {
      entry.parked = handle;
      entry.parkTimer = setTimeout(() => {
        entry.parked = null;
        entry.busy = true;
        const task = release(entry, handle).finally(() => {
          entry.busy = false;
          deferCleanup(id, entry);
        });
        views.add(task);
        void task.finally(() => views.delete(task));
      }, 120_000);
    } else if (handle) {
      await release(entry, handle);
    }
    entry.viewer = null;
    if (!stopping) deferCleanup(id, entry);
  }
}

async function release(entry, handle) {
  try {
    await handle.save();
    entry.needsLogin = false;
  } catch {
    console.warn('Could not save the LuxMed login profile');
  } finally {
    await handle.close().catch(() => {});
  }
}

function listen(server, name, port) {
  return new Promise((resolve, reject) => {
    server.once('error', reject);
    server.listen(port, config.host, () => {
      server.off('error', reject);
      const { address, port: bound } = server.address();
      console.log(`browser worker ${name} listening on ${address.includes(':') ? `[${address}]` : address}:${bound}`);
      resolve();
    });
  });
}

try {
  await listen(api, 'api', config.apiPort);
  await listen(web, 'viewer', config.viewerPort);
} catch (error) {
  console.error(`browser worker: cannot listen: ${error.message}`);
  api.close();
  web.close();
  await provider.close().catch(() => {});
  process.exit(1);
}

async function stop(signal) {
  if (stopping) {
    // A second signal means the operator does not want to wait for profile saves.
    console.warn(`browser worker: ${signal} during shutdown, exiting now`);
    process.exit(1);
  }
  stopping = true;
  console.log(`browser worker: ${signal} received, saving profiles and stopping`);
  setTimeout(() => {
    console.warn('browser worker: shutdown timed out');
    process.exit(1);
  }, stopTimeout).unref();
  for (const entry of profiles.values()) {
    clearTimeout(entry.idle);
    clearTimeout(entry.parkTimer);
    if (entry.parked) views.add(release(entry, entry.parked));
    entry.viewer?.terminate();
  }
  api.close();
  web.close();
  api.closeIdleConnections();
  await Promise.allSettled([...views, ...inflight]);
  await provider.close().catch(() => {
    console.warn('Could not close the browser provider cleanly');
  });
  api.closeAllConnections();
  web.closeAllConnections();
  console.log('browser worker: stopped');
  process.exit(0);
}
process.on('SIGTERM', () => void stop('SIGTERM'));
process.on('SIGINT', () => void stop('SIGINT'));
