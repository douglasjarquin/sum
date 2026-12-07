import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createInterface } from 'node:readline';
import test from 'node:test';

test('approved cancellation before prompt dispatch does not start inference', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-cancel-'));
  const child = spawn(process.execPath, ['main.ts'], { cwd: process.cwd(), env: { HOME: root, PATH: process.env.PATH, SUM_PI_PROFILE: root, SUM_PI_CWD: root, SUM_PI_MODEL: 'gpt-6.1-terra' }, stdio: ['pipe', 'pipe', 'pipe'] });
  const lines = createInterface({ input: child.stdout }); const iterator = lines[Symbol.asyncIterator]();
  try {
    const first = await iterator.next(); assert.equal(JSON.parse(first.value).type, 'ready');
    child.stdin.write(`${JSON.stringify({type:'cancel'})}\n${JSON.stringify({type:'start',text:'Inspect the build',history:[]})}\n`);
    const reply = await iterator.next(); assert.deepEqual(JSON.parse(reply.value), {type:'finished',status:'canceled'});
    child.stdin.end(); const [code] = await once(child, 'exit'); assert.equal(code, 0);
  } finally { child.kill(); lines.close(); await rm(root, {recursive:true,force:true}); }
});
