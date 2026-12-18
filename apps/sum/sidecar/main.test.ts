import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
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

test('admitted synthesis turn is refused before inference when the credential is replaced', async () => {
  const { credentialBindingSHA256 } = await import('./policy.ts');
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-'));
  // auth.json holds account B while the admission is bound to account A: the
  // exact replacement probe. The turn must be refused with zero inference.
  await writeFile(join(root, 'auth.json'), JSON.stringify({
    'openai-codex': { type: 'oauth', access: 'b-access', refresh: 'b-refresh', expires: 1734500000000, accountId: 'acct-bravo' },
  }), { mode: 0o600 });
  const child = spawn(process.execPath, ['main.ts'], {
    cwd: process.cwd(),
    env: { HOME: root, PATH: process.env.PATH, SUM_PI_PROFILE: root, SUM_PI_CWD: root, SUM_PI_MODEL: 'gpt-6.1-terra' },
    stdio: ['pipe', 'pipe', 'pipe'],
  });
  const lines = createInterface({ input: child.stdout });
  const iterator = lines[Symbol.asyncIterator]();
  try {
    const first = await iterator.next();
    assert.equal(JSON.parse(first.value).type, 'ready');
    const start = {
      type: 'start',
      text: 'Synthesize the brief',
      execution: { provider: 'openai-codex', account: 'opaque:test-account', model: 'gpt-6.1-terra', credential_sha256: credentialBindingSHA256('acct-alpha') },
    };
    child.stdin.write(`${JSON.stringify(start)}\n`);
    const reply = await iterator.next();
    assert.deepEqual(JSON.parse(reply.value), { type: 'refused' });
    // After the refusal the turn is complete: no delta, tool call, or finish
    // may ever appear because inference never started.
    child.stdin.end();
    const [code] = await once(child, 'exit');
    assert.equal(code, 0);
  } finally {
    child.kill();
    lines.close();
    await rm(root, { recursive: true, force: true });
  }
});

test('admitted synthesis turn is refused when the credential file is missing or the binding is malformed', async () => {
  const { credentialBindingSHA256 } = await import('./policy.ts');
  for (const execution of [
    // Well-formed but unresolvable: no auth.json exists in this profile.
    { provider: 'openai-codex', account: 'opaque:test-account', model: 'gpt-6.1-terra', credential_sha256: credentialBindingSHA256('acct-alpha') },
    // Missing the digest entirely.
    { provider: 'openai-codex', account: 'opaque:test-account', model: 'gpt-6.1-terra' },
    // Uppercase digest violates the exact lowercase hex shape, with an unknown member.
    { provider: 'openai-codex', account: 'opaque:test-account', model: 'gpt-6.1-terra', credential_sha256: 'A'.repeat(64), extra: 1 },
  ]) {
    const root = await mkdtemp(join(tmpdir(), 'sum-pi-'));
    const child = spawn(process.execPath, ['main.ts'], {
      cwd: process.cwd(),
      env: { HOME: root, PATH: process.env.PATH, SUM_PI_PROFILE: root, SUM_PI_CWD: root, SUM_PI_MODEL: 'gpt-6.1-terra' },
      stdio: ['pipe', 'pipe', 'pipe'],
    });
    const lines = createInterface({ input: child.stdout });
    const iterator = lines[Symbol.asyncIterator]();
    try {
      const first = await iterator.next();
      assert.equal(JSON.parse(first.value).type, 'ready');
      child.stdin.write(`${JSON.stringify({ type: 'start', text: 'Synthesize the brief', execution })}\n`);
      const reply = await iterator.next();
      assert.deepEqual(JSON.parse(reply.value), { type: 'refused' });
      child.stdin.end();
      const [code] = await once(child, 'exit');
      assert.equal(code, 0);
    } finally {
      child.kill();
      lines.close();
      await rm(root, { recursive: true, force: true });
    }
  }
});

test('admitted synthesis turn with a matching credential passes verification before inference', async () => {
  const { credentialBindingSHA256 } = await import('./policy.ts');
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-'));
  await writeFile(join(root, 'auth.json'), JSON.stringify({
    'openai-codex': { type: 'oauth', access: 'a-access', refresh: 'a-refresh', expires: 1734500000000, accountId: 'acct-alpha' },
  }), { mode: 0o600 });
  const child = spawn(process.execPath, ['main.ts'], {
    cwd: process.cwd(),
    env: { HOME: root, PATH: process.env.PATH, SUM_PI_PROFILE: root, SUM_PI_CWD: root, SUM_PI_MODEL: 'gpt-6.1-terra' },
    stdio: ['pipe', 'pipe', 'pipe'],
  });
  const lines = createInterface({ input: child.stdout });
  const iterator = lines[Symbol.asyncIterator]();
  try {
    const first = await iterator.next();
    assert.equal(JSON.parse(first.value).type, 'ready');
    // Cancel first so the turn never reaches a provider call: a finished
    // cancellation proves the binding was accepted, because a refused binding
    // short-circuits before the cancellation check.
    child.stdin.write(`${JSON.stringify({ type: 'cancel' })}\n`);
    const start = {
      type: 'start',
      text: 'Synthesize the brief',
      execution: { provider: 'openai-codex', account: 'opaque:test-account', model: 'gpt-6.1-terra', credential_sha256: credentialBindingSHA256('acct-alpha') },
    };
    child.stdin.write(`${JSON.stringify(start)}\n`);
    const reply = await iterator.next();
    assert.deepEqual(JSON.parse(reply.value), { type: 'finished', status: 'canceled' });
    child.stdin.end();
    const [code] = await once(child, 'exit');
    assert.equal(code, 0);
  } finally {
    child.kill();
    lines.close();
    await rm(root, { recursive: true, force: true });
  }
});
