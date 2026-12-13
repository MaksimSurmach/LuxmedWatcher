// Runs a command the way tini does: default signal dispositions (a background
// job of a non-interactive shell would ignore SIGINT), its PID and exit code in files.
import { spawn } from 'node:child_process';
import { writeFileSync } from 'node:fs';
import { constants } from 'node:os';

const [pidFile, codeFile, command, ...args] = process.argv.slice(2);
const child = spawn(command, args, { stdio: 'inherit' });
writeFileSync(pidFile, String(child.pid));
child.on('exit', (code, signal) => {
  writeFileSync(codeFile, String(code ?? 128 + constants.signals[signal]));
});
