import assert from 'node:assert/strict';
import test from 'node:test';
import { DEFAULT_VIEWER_URL, isLoopbackHost, loadWorkerConfig } from './worker-config.mjs';

const key = 'ab'.repeat(32);

test('keeps the separate-container defaults', () => {
  const config = loadWorkerConfig({ LUXMED_WORKER_KEY: key, LUXMED_VIEWER_URL: 'http://localhost:18769/' });
  assert.equal(config.host, '0.0.0.0');
  assert.equal(config.apiPort, 8091);
  assert.equal(config.viewerPort, 8092);
  assert.equal(config.backend, 'chromium');
  assert.equal(config.profileDir, '/profiles');
  assert.equal(config.viewerOrigin, 'http://localhost:18769');
  assert.equal(config.chromiumPath, undefined);
});

test('uses the gateway viewer origin when LUXMED_VIEWER_URL is unset', () => {
  const config = loadWorkerConfig({ LUXMED_WORKER_KEY: key, LUXMED_BROWSER_LISTEN_HOST: '127.0.0.1' });
  assert.equal(config.viewerOrigin, new URL(DEFAULT_VIEWER_URL).origin);
  assert.equal(loadWorkerConfig({ LUXMED_WORKER_KEY: key, LUXMED_VIEWER_URL: '  ' }).viewerOrigin, 'http://localhost:18769');
});

test('reads the listen address, ports and profile directory', () => {
  const config = loadWorkerConfig({
    LUXMED_WORKER_KEY: ` ${key.toUpperCase()} `,
    LUXMED_BROWSER_LISTEN_HOST: '127.0.0.1',
    LUXMED_BROWSER_API_PORT: '9191',
    LUXMED_BROWSER_VIEWER_PORT: '9192',
    LUXMED_PROFILE_DIR: '/app/data/browser-profiles',
    LUXMED_BROWSER_BACKEND: 'steel',
    STEEL_CDP_URL: '',
  });
  assert.deepEqual(
    [config.host, config.apiPort, config.viewerPort, config.profileDir, config.backend, config.steelCdpURL],
    ['127.0.0.1', 9191, 9192, '/app/data/browser-profiles', 'steel', undefined],
  );
  assert.equal(config.key, key.toUpperCase());
  assert.equal(loadWorkerConfig({ LUXMED_WORKER_KEY: key, LUXMED_BROWSER_LISTEN_HOST: '::1' }).host, '::1');
  assert.equal(loadWorkerConfig({ LUXMED_WORKER_KEY: key, LUXMED_BROWSER_API_PORT: '0', LUXMED_BROWSER_VIEWER_PORT: '0' }).apiPort, 0);
});

test('rejects invalid ports, hosts and backends', () => {
  for (const [env, message] of [
    [{ LUXMED_BROWSER_API_PORT: '65536' }, /LUXMED_BROWSER_API_PORT/],
    [{ LUXMED_BROWSER_VIEWER_PORT: '80a' }, /LUXMED_BROWSER_VIEWER_PORT/],
    [{ LUXMED_BROWSER_API_PORT: '9000', LUXMED_BROWSER_VIEWER_PORT: '9000' }, /must differ/],
    [{ LUXMED_BROWSER_LISTEN_HOST: 'browser.example' }, /LUXMED_BROWSER_LISTEN_HOST/],
    [{ LUXMED_BROWSER_LISTEN_HOST: '0.0.0.0 ; rm' }, /LUXMED_BROWSER_LISTEN_HOST/],
    [{ LUXMED_BROWSER_BACKEND: 'firefox' }, /chromium or steel/],
    [{ LUXMED_VIEWER_URL: 'file:///etc/passwd' }, /LUXMED_VIEWER_URL/],
    [{ LUXMED_VIEWER_URL: 'not a url' }, /LUXMED_VIEWER_URL/],
  ]) {
    assert.throws(() => loadWorkerConfig({ LUXMED_WORKER_KEY: key, ...env }), message);
  }
});

test('requires a fixed worker key, with a clear error for non-loopback listeners', () => {
  assert.throws(() => loadWorkerConfig({ LUXMED_BROWSER_LISTEN_HOST: '127.0.0.1' }), /^Error: LUXMED_WORKER_KEY must be/);
  assert.throws(() => loadWorkerConfig({ LUXMED_BROWSER_LISTEN_HOST: '127.0.0.1', LUXMED_WORKER_KEY: 'short' }), /^Error: LUXMED_WORKER_KEY must be/);
  assert.throws(() => loadWorkerConfig({}), /exposes the worker beyond loopback/);
  assert.throws(() => loadWorkerConfig({ LUXMED_BROWSER_LISTEN_HOST: '0.0.0.0', LUXMED_WORKER_KEY: '' }), /exposes the worker beyond loopback/);
  assert.throws(() => loadWorkerConfig({ LUXMED_BROWSER_LISTEN_HOST: '::', LUXMED_WORKER_KEY: 'zz'.repeat(32) }), /exposes the worker beyond loopback/);
});

test('recognises loopback listeners', () => {
  assert.equal(isLoopbackHost('127.0.0.1'), true);
  assert.equal(isLoopbackHost('127.1.2.3'), true);
  assert.equal(isLoopbackHost('::1'), true);
  assert.equal(isLoopbackHost('localhost'), true);
  assert.equal(isLoopbackHost('0.0.0.0'), false);
  assert.equal(isLoopbackHost('::'), false);
  assert.equal(isLoopbackHost('10.0.0.5'), false);
});
