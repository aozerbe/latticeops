#!/usr/bin/env node
// Exercise English-only script behavior and disposable command stubs, never a real install/reset.
import assert from 'node:assert/strict';
import { readFileSync, writeFileSync, mkdtempSync, mkdirSync, rmSync, existsSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { resolve, dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { spawn, spawnSync } from 'node:child_process';
import { SUPPORTED_LANGUAGES } from '../adapters/agent/src/client.js';

const repo = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const scripts = ['install.sh', 'build.sh', 'start.sh', 'update.sh', 'reset-password.sh', 'dev.sh'];
const languages = JSON.parse(readFileSync(join(repo, 'locale/definitions.json'))).locales;
assert.deepEqual([...SUPPORTED_LANGUAGES], languages.map(language => language.id), 'standalone adapter must agree with the shipped registry');
assert.deepEqual([...SUPPORTED_LANGUAGES], ['en']);

const env = { ...process.env };
const text = name => readFileSync(join(repo, name), 'utf8');
const success = result => assert.equal(result.status, 0, result.stderr || result.stdout);

for (const name of scripts) {
  const source = text(name);
  assert.ok(!source.includes('normalize_language'), `${name}: unexpected normalize_language helper`);
  assert.ok(!source.includes('LANG_SEL'), `${name}: unexpected LANG_SEL`);
}

const fixture = mkdtempSync(join(tmpdir(), 'latticeops-script-locales-'));
const executable = (name, body) => writeFileSync(join(fixture, name), body, { mode: 0o755 });
try {
  mkdirSync(join(fixture, 'bin'));
  executable('start.sh', text('start.sh'));
  executable('reset-password.sh', text('reset-password.sh'));
  executable('update.sh', text('update.sh'));
  executable('bin/sleep', '#!/bin/sh\nprintf "%s\\n" "$1" >> "$FIXTURE/sleeps"\n');
  executable('bin/psql', '#!/bin/sh\nprintf "%s\\n" "$@" > "$FIXTURE/psql-args"\nprintf "%s" "$LATTICEOPS_RESET_NEWPASS" > "$FIXTURE/password"\ncat > "$FIXTURE/sql"\n');
  executable('bin/docker', '#!/bin/sh\nprintf "%s\\n" "$*" >> "$FIXTURE/docker"\n');
  const fixtureEnv = { ...env, FIXTURE: fixture, PATH: `${join(fixture, 'bin')}:${process.env.PATH}` };
  const execute = (name, args = [], input = '') => spawnSync(name === 'start.sh' ? 'sh' : 'bash', [join(fixture, name), ...args], {
    cwd: fixture, env: fixtureEnv, input, encoding: 'utf8', timeout: 10000,
  });
  const clean = (...names) => { for (const name of names) rmSync(join(fixture, name), { force: true }); };
  const contents = name => readFileSync(join(fixture, name), 'utf8');
  const expectedSleeps = '1\n2\n4\n8\n16\n32\n60\n60\n1\n';

  clean('latticeops', 'count', 'sleeps');
  const missing = execute('start.sh', [], '');
  assert.equal(missing.status, 1, missing.stderr);
  assert.ok(missing.stderr.includes('./latticeops'));
  executable('latticeops', `#!/bin/sh\nn=0\n[ ! -f "$FIXTURE/count" ] || n=$(cat "$FIXTURE/count")\nn=$((n+1))\nprintf '%s' "$n" > "$FIXTURE/count"\nprintf '%s\\n' "$@" > "$FIXTURE/argv"\ncase "$n" in 1|10) exit 75 ;; 2|3|4|5|6|7|8|9|11) exit 7 ;; *) exit 0 ;; esac\n`);
  const result = execute('start.sh', ['argument with spaces', '--literal=*'], '');
  success(result);
  assert.equal(contents('count'), '12');
  assert.equal(contents('sleeps'), expectedSleeps);
  assert.equal(contents('argv'), 'argument with spaces\n--literal=*\n');
  // The reset is executed only against a stub psql; no database is contacted.
  for (const answer of ['\n', 'n\n']) {
    clean('sql');
    const cancelled = execute('reset-password.sh', ['--dsn', 'fixture-only', '-p', 'fixture-password'], answer);
    assert.equal(cancelled.status, 1, cancelled.stderr);
    assert.ok(!existsSync(join(fixture, 'sql')), 'cancellation reached psql');
  }
  for (const answer of ['y\n', 'Y\n']) {
    const reset = execute('reset-password.sh', ['--dsn', 'fixture-only', '-p', 'fixture-password'], answer);
    success(reset);
    assert.equal(contents('password'), 'fixture-password');
    assert.ok(!contents('psql-args').includes('fixture-password'));
    assert.ok(contents('sql').includes("crypt(:'newpw', gen_salt('bf', 10))"));
    assert.ok(contents('sql').includes('\\getenv newpw LATTICEOPS_RESET_NEWPASS'));
  }
  clean('sql');
  const mismatch = execute('reset-password.sh', ['--dsn', 'fixture-only'], 'first\nsecond\n');
  assert.equal(mismatch.status, 1, mismatch.stderr);
  assert.ok(!existsSync(join(fixture, 'sql')), 'password mismatch reached psql');
  const empty = execute('reset-password.sh', ['--dsn', 'fixture-only'], '\n');
  assert.equal(empty.status, 1, empty.stderr);
  assert.ok(!existsSync(join(fixture, 'sql')), 'empty password reached psql');
  writeFileSync(join(fixture, '.env'), 'POSTGRES_PASSWORD=fixture-existing\n');
  clean('docker');
  const updated = execute('update.sh', [], '\n');
  success(updated);
  assert.equal(contents('docker'), 'compose version\ncompose build latticeops\ncompose up -d latticeops\n');
  assert.equal(contents('.env'), 'POSTGRES_PASSWORD=fixture-existing\n');
  const invalid = execute('update.sh', [], 'invalid\n');
  assert.equal(invalid.status, 1, invalid.stderr);
  const help = execute('reset-password.sh', ['--help'], '');
  success(help);
  assert.ok(help.stdout.includes('-p/--new-password PASSWORD; -y/--yes; -h/--help'));
  const buildHelp = spawnSync('bash', [join(repo, 'build.sh'), '--help'], { env, encoding: 'utf8' });
  success(buildHelp);
  for (const token of ['--target OS/ARCH', '--release', '--upx', '--no-compress', 'LATTICEOPS_TARGETS=linux/amd64,windows/amd64 ./build.sh --release']) assert.ok(buildHelp.stdout.includes(token));
  console.log('PASS: English-only supervisor exits/restarts/capped backoff/argument forwarding; stubbed reset confirmation/cancellation/password safety; update default/config preservation and help');

  clean('ready', 'forwarded');
  executable('latticeops', `#!/bin/sh\ntrap 'printf forwarded > "$FIXTURE/forwarded"; exit 0' TERM\nprintf ready > "$FIXTURE/ready"\nwhile :; do /bin/sleep 0.05; done\n`);
  const child = spawn('sh', [join(fixture, 'start.sh')], { cwd: fixture, env: fixtureEnv, stdio: ['ignore', 'pipe', 'pipe'] });
  let output = '';
  child.stdout.on('data', data => { output += data; });
  const completion = new Promise(resolve => child.on('exit', (code, signal) => resolve({ code, signal })));
  const deadline = Date.now() + 5000;
  while (!existsSync(join(fixture, 'ready')) && Date.now() < deadline) await new Promise(resolve => setTimeout(resolve, 20));
  assert.ok(existsSync(join(fixture, 'ready')), 'stub child did not become ready');
  child.kill('SIGTERM');
  const timer = setTimeout(() => child.kill('SIGKILL'), 5000);
  const stopped = await completion;
  clearTimeout(timer);
  assert.deepEqual(stopped, { code: 0, signal: null });
  assert.equal(contents('forwarded'), 'forwarded');
  assert.ok(output.includes('Stopped'));
  console.log('PASS: POSIX supervisor forwards termination and waits for graceful child shutdown');

  const batch = text('start.bat');
  assert.ok(batch.includes('chcp 65001'));
  for (const message of ['Executable not found: !BIN!', 'Exited normally', 'Restart requested; applying update...', 'Exited with code !code!; restarting in !delay!s']) {
    assert.ok(batch.includes(message), `missing Windows message: ${message}`);
  }
  for (const line of ['"%BIN%" %*', 'set "code=!ERRORLEVEL!"', 'set "RESTART_CODE=75"', 'set "MAX_DELAY=60"', 'ping -n !pings! 127.0.0.1 >nul 2>&1', 'set /a delay=!delay!*2']) assert.ok(batch.includes(line));
  console.log('PASS: Windows UTF-8, English-only messages and supervisor control-flow inspection (native execution unverified)');
} finally {
  rmSync(fixture, { recursive: true, force: true });
}
