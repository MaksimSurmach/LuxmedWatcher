// Stands in for shared-server.mjs in entrypoint_test.sh.
import { appendFileSync, writeFileSync } from 'node:fs';
import { createServer } from 'node:http';

const env = process.env;
const dir = env.FAKE_DIR;
const event = message => appendFileSync(`${dir}/events`, `worker ${message}\n`);

writeFileSync(`${dir}/worker.env`, [
  `pid=${process.pid}`,
  `key=${env.LUXMED_WORKER_KEY ?? ''}`,
  `host=${env.LUXMED_BROWSER_LISTEN_HOST ?? ''}`,
  `profile=${env.LUXMED_PROFILE_DIR ?? ''}`,
  `viewer_origin=${env.LUXMED_VIEWER_URL ?? ''}`,
  `token=${env.TELEGRAM_BOT_TOKEN ?? ''}`,
  `master=${env.APP_MASTER_KEY ?? ''}`,
  '',
].join('\n'));
event('started');

const server = createServer((req, res) => res.writeHead(req.url === '/healthz' ? 200 : 404).end());
if (env.FAKE_WORKER_NO_LISTEN === '1') setInterval(() => {}, 60_000);
else server.listen(Number(env.LUXMED_BROWSER_API_PORT), env.LUXMED_BROWSER_LISTEN_HOST);

process.on('SIGTERM', () => {
  event('TERM');
  if (env.FAKE_WORKER_IGNORE_TERM === '1') return;
  server.close();
  process.exit(0);
});

if (env.FAKE_WORKER_EXIT_AFTER) {
  setTimeout(() => {
    event('exit');
    process.exit(Number(env.FAKE_WORKER_EXIT_CODE ?? 0));
  }, Number(env.FAKE_WORKER_EXIT_AFTER) * 1000);
}
