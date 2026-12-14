import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { mkdtemp, readdir, rm, stat } from 'node:fs/promises';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { WebSocket } from 'ws';
import { readProfile } from './profile-store.mjs';

async function launch(t, origin) {
  const dir = await mkdtemp(join(tmpdir(), 'login-'));
  const path = join(dir, 'viewer.sock');
  const args = origin ? ['--input-type=module', '-e',
    `import { runLogin } from './login.mjs'; await runLogin(${JSON.stringify(origin)});`] : ['login.mjs'];
  const child = spawn(process.execPath, args, {
    cwd: import.meta.dirname,
    env: { ...process.env, LUXMED_PROFILE_DIR: dir, LUXMED_PROFILE_ID: '19', LUXMED_LOGIN_SOCKET: path },
  });
  const exited = once(child, 'close');
  t.after(async () => {
    if (child.exitCode === null && !child.signalCode) child.kill();
    await exited;
    await rm(dir, { recursive: true, force: true });
  });
  const [line] = await Promise.race([once(child.stdout, 'data'), exited]);
  assert.equal(String(line), 'ready\n');
  assert.equal((await stat(path)).mode & 0o077, 0);
  return { dir, child, exited, url: `ws+unix://${path}:` };
}

test('Invalid upgrades never open a browser, SIGTERM removes the unused socket', { timeout: 10_000 }, async t => {
  const { dir, child, exited, url } = await launch(t);
  for (const [route, protocol] of [['/vnc?extra', 'binary'], ['/vnc', 'other'], ['/vnc', ['binary', 'extra']]]) {
    const ws = new WebSocket(url + route, protocol);
    await assert.rejects(once(ws, 'open'), /Unexpected server response: 401/);
  }
  assert.deepEqual(await readdir(dir), ['viewer.sock']);
  child.kill();
  assert.deepEqual(await exited, [0, null]);
  assert.deepEqual(await readdir(dir), []);
});

for (const stop of ['disconnect', 'SIGTERM']) {
  test('One Chromium viewer saves and exits on ' + stop, { timeout: 220_000 }, async t => {
    const portal = createServer((_req, res) => {
      res.writeHead(200, { 'Content-Type': 'text/html' });
      res.end('<input placeholder="Wpisz lub wybierz z listy"><script>localStorage.setItem("fixture","saved")</script>');
    });
    portal.listen(0, '127.0.0.1');
    await once(portal, 'listening');
    t.after(() => portal.close());
    const origin = 'http://127.0.0.1:' + portal.address().port;
    const { dir, child, exited, url } = await launch(t, origin);
    const ws = new WebSocket(url + '/vnc', 'binary');
    const [frame, binary] = await Promise.race([once(ws, 'message'), exited]);
    assert.equal(ws.protocol, 'binary');
    assert.ok(binary && frame[0] === 0xff && frame[1] === 0xd8);
    assert.deepEqual(await readdir(dir), ['19']);
    if (stop === 'SIGTERM') child.kill();
    else ws.close();
    assert.deepEqual(await exited, [0, null]);
    const state = await readProfile(dir, '19');
    assert.deepEqual(state.origins, [{ origin, indexedDB: [], localStorage: [{ name: 'fixture', value: 'saved' }] }]);
  });
}

test('Disconnect while the portal is loading cancels navigation before the Go kill deadline', { timeout: 220_000 }, async t => {
  const portal = createServer(() => {}); // no response
  portal.listen(0, '127.0.0.1');
  await once(portal, 'listening');
  t.after(() => portal.close());
  const { url, exited } = await launch(t, 'http://127.0.0.1:' + portal.address().port);
  const request = once(portal, 'request');
  const ws = new WebSocket(url + '/vnc', 'binary');
  assert.equal((await Promise.race([request, exited]))[0]?.method, 'GET');
  const start = Date.now();
  ws.close();
  assert.deepEqual(await exited, [0, null]);
  assert.ok(Date.now() - start < 10_000);
});
