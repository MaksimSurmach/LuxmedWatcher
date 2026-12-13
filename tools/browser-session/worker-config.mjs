import { isIP } from 'node:net';

// The Mini App gateway sends this Origin unless LUXMED_VIEWER_URL says otherwise.
export const DEFAULT_VIEWER_URL = 'http://localhost:18769';
// A separate browser container must accept connections from other containers.
export const DEFAULT_LISTEN_HOST = '0.0.0.0';
export const DEFAULT_API_PORT = 8091;
export const DEFAULT_VIEWER_PORT = 8092;
const backends = new Set(['chromium', 'steel']);

function text(value) {
  return typeof value === 'string' ? value.trim() : '';
}

function port(raw, fallback, name) {
  const value = text(raw);
  if (value === '') return fallback;
  // Port 0 lets tests bind an ephemeral port.
  if (!/^\d{1,5}$/.test(value) || Number(value) > 65535) throw new Error(`${name} must be a TCP port between 0 and 65535`);
  return Number(value);
}

function listenHost(raw) {
  const value = text(raw);
  if (value === '') return DEFAULT_LISTEN_HOST;
  if (isIP(value) || value === 'localhost') return value;
  throw new Error('LUXMED_BROWSER_LISTEN_HOST must be an IP address or localhost');
}

export function isLoopbackHost(host) {
  if (host === 'localhost' || host === '::1') return true;
  return isIP(host) === 4 && host.startsWith('127.');
}

export function loadWorkerConfig(env = process.env) {
  const host = listenHost(env.LUXMED_BROWSER_LISTEN_HOST);
  const apiPort = port(env.LUXMED_BROWSER_API_PORT, DEFAULT_API_PORT, 'LUXMED_BROWSER_API_PORT');
  const viewerPort = port(env.LUXMED_BROWSER_VIEWER_PORT, DEFAULT_VIEWER_PORT, 'LUXMED_BROWSER_VIEWER_PORT');
  if (apiPort !== 0 && apiPort === viewerPort) throw new Error('LUXMED_BROWSER_API_PORT and LUXMED_BROWSER_VIEWER_PORT must differ');

  const key = text(env.LUXMED_WORKER_KEY);
  if (!/^[a-f0-9]{64}$/i.test(key)) {
    throw new Error(isLoopbackHost(host)
      ? 'LUXMED_WORKER_KEY must be a 32-byte hex secret'
      : `LUXMED_BROWSER_LISTEN_HOST=${host} exposes the worker beyond loopback and requires a fixed 32-byte hex LUXMED_WORKER_KEY`);
  }

  let viewerOrigin;
  try {
    const url = new URL(text(env.LUXMED_VIEWER_URL) || DEFAULT_VIEWER_URL);
    if (url.protocol !== 'http:' && url.protocol !== 'https:') throw new Error('scheme');
    viewerOrigin = url.origin;
  } catch {
    throw new Error('LUXMED_VIEWER_URL must be an http or https URL');
  }

  const backend = text(env.LUXMED_BROWSER_BACKEND) || 'chromium';
  if (!backends.has(backend)) throw new Error('LUXMED_BROWSER_BACKEND must be chromium or steel');

  return {
    host,
    apiPort,
    viewerPort,
    key,
    viewerOrigin,
    backend,
    profileDir: text(env.LUXMED_PROFILE_DIR) || '/profiles',
    chromiumPath: text(env.LUXMED_CHROMIUM_PATH) || undefined,
    steelBaseURL: env.STEEL_BASE_URL,
    steelCdpURL: text(env.STEEL_CDP_URL) || undefined,
  };
}
