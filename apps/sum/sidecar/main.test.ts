import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { mkdtemp, readFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createInterface } from 'node:readline';
import test from 'node:test';

test('approved private engine protocol rejects commands other than its narrow control set', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-'));
  const marker = join(root, 'forbidden');
  const child = spawn(process.execPath, ['main.ts'], {
    cwd: process.cwd(),
    env: { HOME: root, PATH: process.env.PATH, SUM_PI_PROFILE: root, SUM_PI_CWD: root, SUM_PI_MODEL: 'gpt-6.1-terra' },
    stdio: ['pipe', 'pipe', 'pipe'],
  });
  const lines = createInterface({ input: child.stdout });
  const iterator = lines[Symbol.asyncIterator]();
  try {
    const first = await iterator.next();
    assert.equal(first.done, false);
    const ready = JSON.parse(first.value);
    assert.equal(ready.type, 'ready');
    assert.deepEqual(ready.tools.sort(), ['delegate_task', 'enable_routine', 'inspect_routine', 'inspect_view', 'list_routine_connections', 'list_views', 'lookup_memory', 'pause_routine', 'preview_routine', 'propose_memory', 'resume_routine', 'save_custom_view', 'save_routine_draft']);
    assert.ok(typeof ready.sessionId === 'string' && ready.sessionId.length > 0);
    child.stdin.write(`${JSON.stringify({ type: 'exec', command: `touch ${marker}` })}\n`);
    const reply = await iterator.next();
    assert.deepEqual(JSON.parse(reply.value), { type: 'error', message: 'invalid start request' });
    await assert.rejects(readFile(marker), { code: 'ENOENT' });
    child.stdin.end();
    const [code] = await once(child, 'exit');
    assert.equal(code, 0);
  } finally {
    child.kill();
    lines.close();
    await rm(root, { recursive: true, force: true });
  }
});
