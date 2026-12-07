import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import test from 'node:test';

test('approved isolated engine keeps credentials private under a standard umask', () => {
  for (const entry of ['login.ts', 'main.ts']) {
    const code = `process.umask(0o022); await import(${JSON.stringify('./' + entry)}).catch(() => {}); process.stdout.write(process.umask().toString(8));`;
    const child = spawnSync(process.execPath, ['--input-type=module', '-e', code], { cwd: process.cwd(), env: { PATH: process.env.PATH }, encoding: 'utf8' });
    assert.equal(child.status, 0, child.stderr);
    assert.equal(child.stdout, '77', `${entry} did not protect new credential files`);
  }
});
