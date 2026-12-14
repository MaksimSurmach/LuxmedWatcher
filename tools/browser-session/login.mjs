// One authenticated Go viewer owns this private socket and this process.
import { lstat } from 'node:fs/promises';
import { createServer } from 'node:http';
import { dirname, isAbsolute } from 'node:path';
import { WebSocket, WebSocketServer } from 'ws';
import { createChromiumProvider } from './chromium-provider.mjs';
import { startScreencast, watchViewer } from './screencast-server.mjs';
import { checkPortal, portalOrigin } from './session.mjs';

export async function runLogin(origin = portalOrigin, stage = () => {}) {
  const { LUXMED_PROFILE_DIR: profileDir, LUXMED_PROFILE_ID: id, LUXMED_LOGIN_SOCKET: path } = process.env;
  if (!isAbsolute(profileDir ?? '') || !/^[1-9]\d*$/.test(id) || !isAbsolute(path ?? '')) {
    throw new Error('Invalid login settings');
  }
  const directory = await lstat(dirname(path));
  if (!directory.isDirectory() || (directory.mode & 0o077)) throw new Error('Login socket directory must be private');
  process.umask(0o077);
  const server = createServer((_req, res) => res.writeHead(404, { Connection: 'close' }).end());
  let socket, disconnected;
  const viewers = new WebSocketServer({
    server, maxPayload: 8192,
    verifyClient: ({ req }) => !socket && req.method === 'GET' && req.url === '/vnc' &&
      req.headers['sec-websocket-protocol'] === 'binary',
  });

  const { promise, resolve, reject } = Promise.withResolvers();
  viewers.once('error', reject);
  viewers.once('connection', client => {
    socket = client;
    disconnected = watchViewer(client);
    resolve();
  });
  const stop = () => {
    socket?.terminate();
    resolve();
  };
  process.once('SIGTERM', stop);
  process.once('SIGINT', stop);
  const deadline = setTimeout(stop, 45_000);
  try {
    server.listen(path, () => console.log('ready'));
    await promise;
  } finally {
    clearTimeout(deadline);
    server.close();
    server.closeAllConnections();
  }
  if (socket?.readyState !== WebSocket.OPEN) return;

  // Fixed failure codes for the host. Never forward provider errors or page contents.
  stage(10);
  const provider = await createChromiumProvider({ profileDir, executablePath: process.env.LUXMED_CHROMIUM_PATH || undefined });
  let handle, detach;
  try {
    handle = await provider.open(id);
    handle.page.once('close', stop);
    handle.page.once('crash', stop);
    stage(11);
    if (socket.readyState === WebSocket.OPEN) await Promise.race([checkPortal(handle.page, origin), disconnected]);
    stage(12);
    if (socket.readyState === WebSocket.OPEN) detach = await startScreencast(handle.page, socket);
    await disconnected;
  } finally {
    socket.terminate();
    await detach?.().catch(() => {});
    try {
      await handle?.save().catch(error => { stage(13); throw error; });
    } finally {
      await provider.close();
    }
  }
}

if (import.meta.filename === process.argv[1]) {
  let code = 1;
  runLogin(portalOrigin, value => { code = value; }).catch(() => {
    console.error('Interactive login failed');
    process.exitCode = code;
  });
}
