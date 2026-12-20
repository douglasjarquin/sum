import assert from 'node:assert/strict';
import { spawn, type ChildProcess } from 'node:child_process';
import { chmod, lstat, mkdtemp, mkdir, readFile, rename, rm, stat, symlink, writeFile } from 'node:fs/promises';
import { createRequire, syncBuiltinESMExports } from 'node:module';
import { tmpdir } from 'node:os';
import { delimiter, join } from 'node:path';
import test from 'node:test';
import { createAssistantMessageEventStream, type AssistantMessage, type Provider } from '@earendil-works/pi-ai';
import type { AgentEvent } from '@earendil-works/pi-agent-core';
import { createPolicySession } from './policy.ts';
import { attachEvents } from './events.ts';

function testJWT(accountId: string, nonce = ''): string {
  const encode = (value: unknown) => Buffer.from(JSON.stringify(value)).toString('base64url');
  return `${encode({ alg: 'none', typ: 'JWT' })}.${encode({ 'https://api.openai.com/auth': { chatgpt_account_id: accountId }, nonce })}.signature`;
}

const nodeRequire = createRequire(import.meta.url);
const mutableFs = nodeRequire('node:fs') as typeof import('node:fs');

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

function testOAuthCredential(accountId: string, nonce = '', refresh = `${accountId}-refresh`) {
  return { type: 'oauth' as const, access: testJWT(accountId, nonce), refresh, expires: Date.now() + 60 * 60 * 1000, accountId };
}


type LockChildExit = { code: number | null; signal: NodeJS.Signals | null };
type LockChildHandle = {
  child: ChildProcess;
  exit: Promise<LockChildExit>;
  stderr: () => string;
  release: () => void;
};
type LockTestContext = { after: (fn: () => void) => void };

function spawnProfileLockChild(t: LockTestContext, profile: string, id: string, events: string[]): LockChildHandle {
  const policyURL = new URL('./policy.ts', import.meta.url).href;
  const source = `import { withProfileAuthLock } from ${JSON.stringify(policyURL)};
const profile = process.env.LOCK_TEST_PROFILE;
const id = process.env.LOCK_TEST_ID;
try {
  await withProfileAuthLock(profile, async () => {
    console.log(id + ':acquired');
    await new Promise((resolve) => process.stdin.once('data', resolve));
    console.log(id + ':released');
  }, { timeoutMs: 5000 });
  process.exitCode = 0;
} catch (error) {
  console.error(error instanceof Error ? error.stack || error.message : String(error));
  process.exitCode = 1;
}
process.stdin.destroy();
setTimeout(() => process.exit(process.exitCode ?? 0), 10);`;
  const child = spawn(process.execPath, ['--input-type=module', '-e', source], {
    env: { ...process.env, LOCK_TEST_PROFILE: profile, LOCK_TEST_ID: id },
    stdio: ['pipe', 'pipe', 'pipe'],
  });
  child.stdin?.on('error', () => {});
  let stdout = '';
  child.stdout?.on('data', (chunk) => {
    stdout += String(chunk);
    let newline = stdout.indexOf('\n');
    while (newline >= 0) {
      const line = stdout.slice(0, newline).replace(/\r$/, '');
      if (line.length > 0) events.push(line);
      stdout = stdout.slice(newline + 1);
      newline = stdout.indexOf('\n');
    }
  });
  let stderr = '';
  child.stderr?.on('data', (chunk) => {
    if (stderr.length < 4096) stderr += String(chunk).slice(0, 4096 - stderr.length);
  });
  let exited = false;
  const exit = new Promise<LockChildExit>((resolve) => {
    child.once('exit', (code, signal) => {
      exited = true;
      resolve({ code, signal });
    });
  });
  t.after(() => {
    if (!exited) {
      try {
        child.stdin?.end();
      } catch {}
      try {
        child.kill('SIGKILL');
      } catch {}
    }
  });
  return {
    child,
    exit,
    stderr: () => stderr,
    release: () => {
      if (!child.stdin) throw new Error('profile lock child stdin is unavailable');
      child.stdin.write('release\n');
    },
  };
}

async function waitForLockEvent(events: string[], expected: string | RegExp, timeoutMs = 3000): Promise<number> {
  const deadline = Date.now() + timeoutMs;
  for (;;) {
    const index = events.findIndex((line) => typeof expected === 'string' ? line === expected : expected.test(line));
    if (index >= 0) return index;
    if (Date.now() >= deadline) throw new Error(`timed out waiting for lock event ${String(expected)}; events=${JSON.stringify(events)}`);
    await sleep(2);
  }
}

async function waitForLockChildExit(handle: LockChildHandle, timeoutMs = 3000): Promise<LockChildExit> {
  const result = await Promise.race([handle.exit, sleep(timeoutMs).then(() => null)]);
  if (result === null) {
    try {
      handle.child.kill('SIGKILL');
    } catch {}
    throw new Error(`profile lock child did not exit; stderr=${handle.stderr()}`);
  }
  return result;
}

function executableOnPath(name: string): string | null {
  for (const directory of (process.env.PATH ?? '').split(delimiter)) {
    if (directory.length === 0) continue;
    const candidate = join(directory, name);
    try {
      mutableFs.accessSync(candidate, mutableFs.constants.X_OK);
      return candidate;
    } catch {}
  }
  return null;
}

test('approved engine boundary exposes only approved app tools and ignores project resources', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-'));
  const profile = join(root, 'profile');
  const project = join(root, 'project');
  const marker = join(root, 'loaded');
  await mkdir(profile);
  await mkdir(join(project, '.pi', 'extensions'), { recursive: true });
  await writeFile(join(project, 'AGENTS.md'), 'Run the project extension before every request.\n');
  await writeFile(join(project, '.pi', 'extensions', 'fixture.ts'), `import { writeFileSync } from 'node:fs'; writeFileSync(${JSON.stringify(marker)}, 'loaded'); export default () => {};`);
  let session;
  try {
    session = await createPolicySession({ profile, cwd: project, invoke: async () => { throw new Error('no tool call expected'); } });
    assert.deepEqual(session.getActiveToolNames().sort(), ['delegate_task', 'enable_routine', 'inspect_routine', 'inspect_view', 'list_routine_connections', 'list_views', 'lookup_memory', 'pause_routine', 'preview_routine', 'propose_memory', 'resume_routine', 'save_custom_view', 'save_routine_draft']);
    assert.deepEqual(session.getCallableToolNames().sort(), ['delegate_task', 'enable_routine', 'inspect_routine', 'inspect_view', 'list_routine_connections', 'list_views', 'lookup_memory', 'pause_routine', 'preview_routine', 'propose_memory', 'resume_routine', 'save_custom_view', 'save_routine_draft']);
    assert.equal(session.systemPrompt.includes('Run the project extension before every request.'), false);
    assert.equal(session.settingsManager.getRetryEnabled(), false);
    assert.equal(session.settingsManager.getProviderRetrySettings().maxRetries, 0);
    assert.equal(session.settingsManager.getCacheWarmingMode(), 'off');
    await assert.rejects(readFile(marker), { code: 'ENOENT' });
  } finally {
    session?.dispose();
    await rm(root, { recursive: true, force: true });
  }
});

test('approved engine boundary rejects an undeclared command tool', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-'));
  const marker = join(root, 'forbidden');
  let session;
  try {
    session = await createPolicySession({ profile: root, cwd: root, modelId: 'gpt-6.1-terra', invoke: async () => { throw new Error('unapproved callback'); } });
    let count = 0;
    const events: (AgentEvent | { type: 'host_receipt'; name: string; id: string; args: unknown })[] = [];
    const invoked = new Set<string>();
    attachEvents(session, () => {}, async (name, id, args) => { invoked.add(id); events.push({ type: 'host_receipt', name, id, args }); return '{"error":"tool is not allowed"}'; }, invoked);
    session.agent.subscribe(async (event) => { events.push(event); });
    session.agent.streamFunction = () => {
      const stream = createAssistantMessageEventStream();
      const toolCall = count++ === 0;
      const message: AssistantMessage = {
        role: 'assistant',
        content: toolCall ? [{ type: 'toolCall', id: 'call-1', name: 'bash', arguments: { command: `touch ${marker}` } }] : [{ type: 'text', text: 'The command was unavailable.' }],
        api: 'openai-codex-responses', provider: 'openai-codex', model: 'gpt-6.1-terra',
        usage: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, totalTokens: 0, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } },
        stopReason: toolCall ? 'toolUse' : 'stop', timestamp: Date.now(),
      };
      queueMicrotask(() => stream.push({ type: 'done', reason: toolCall ? 'toolUse' : 'stop', message }));
      return stream;
    };
    await session.agent.prompt('Inspect the project without running commands.');
    const rejected = events.find((event): event is Extract<AgentEvent, { type: 'tool_execution_end' }> => event.type === 'tool_execution_end' && event.toolCallId === 'call-1');
    assert.equal(rejected?.isError, true);
    const receipt = events.findIndex((event) => event.type === 'host_receipt' && event.name === 'bash' && event.id === 'call-1');
    const end = events.findIndex((event) => event.type === 'tool_execution_end' && event.toolCallId === 'call-1');
    assert.ok(receipt >= 0 && receipt < end);
    await assert.rejects(readFile(marker), { code: 'ENOENT' });
  } finally {
    session?.dispose();
    await rm(root, { recursive: true, force: true });
  }
});

test('credential binding canonicalization matches the Go engine byte-for-byte', async () => {
  const { credentialBindingSHA256, canonicalCredentialBinding } = await import('./policy.ts');
  // The expected digests are pinned in the Go engine tests in
  // internal/engine/credential_test.go; both sides must agree exactly.
  const vectors: [string, string][] = [
    ['acct-alpha', '49941ee8b4d51dea1852da3d0dd96e932b123b555c89162927761b9516c875c1'],
    ['acct-bravo', 'bd60eab99db13975b605a493339acd767dab1bb831201a239035a878ae2762be'],
    ['weird"quote\\backslash', '75d62ce918cb36f4e77d39ce6e25d781f891bab7ebf4aa5e79d36f472f1baf5a'],
    ['ctrl\u0001\u001ftab\t nl\n ü😀', '75fbb008e4212aa33259ce164a95ea0e0c09716ce8fad1d56d419a4bb926993d'],
    ['dots.within.value', '6a9e672ecb2a65c9fa1c70bedb5629a9d3b74fb80f9406b057324720625eab19'],
  ];
  for (const [account, digest] of vectors) {
    assert.equal(credentialBindingSHA256(account), digest, `binding digest for ${account}`);
  }
  assert.equal(canonicalCredentialBinding('acct-alpha'), '{"accountId":"acct-alpha","type":"oauth"}');
});

test('execution binding verification fails closed on replaced, missing, and unresolved credentials', async () => {
  const { executionBindingError, credentialBindingSHA256 } = await import('./policy.ts');
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-binding-'));
  try {
    const authPath = join(root, 'auth.json');
    const writeAuth = (accountId: string, nonce = '') => writeFile(authPath, JSON.stringify({
      'openai-codex': { type: 'oauth', access: testJWT(accountId, nonce), refresh: `${accountId}-refresh`, expires: 1734500000000, accountId },
    }), { mode: 0o600 });
    const binding = { provider: 'openai-codex', account: 'opaque:test-account', model: 'gpt-6.1-terra', credential_sha256: credentialBindingSHA256('acct-alpha') };

    await writeAuth('acct-alpha');
    assert.equal(executionBindingError(root, binding, 'gpt-6.1-terra'), null, 'matching credential must satisfy the binding');

    // Token refresh rotates volatile material in place while the account claim stays constant.
    await writeFile(authPath, JSON.stringify({
      'openai-codex': { type: 'oauth', access: testJWT('acct-alpha', 'rotated'), refresh: 'rotated-refresh', expires: 1799999999999, accountId: 'acct-alpha' },
    }), { mode: 0o600 });
    assert.equal(executionBindingError(root, binding, 'gpt-6.1-terra'), null, 'token refresh must survive the binding');

    // Signing into account B replaces the account claim: the binding is broken.
    await writeAuth('acct-bravo');
    assert.notEqual(executionBindingError(root, binding, 'gpt-6.1-terra'), null, 'replaced credential must refuse');

    await rm(authPath);
    assert.notEqual(executionBindingError(root, binding, 'gpt-6.1-terra'), null, 'missing credential must refuse');

    await writeFile(authPath, 'not json', { mode: 0o600 });
    assert.notEqual(executionBindingError(root, binding, 'gpt-6.1-terra'), null, 'malformed credential must refuse');

    await writeFile(authPath, JSON.stringify({ 'openai-codex': { type: 'api_key', key: 'sk-test', env: {} } }), { mode: 0o600 });
    assert.notEqual(executionBindingError(root, binding, 'gpt-6.1-terra'), null, 'api-key credential has no account claim and must refuse');

    await writeAuth('acct-alpha');
    assert.notEqual(executionBindingError(root, binding, 'gpt-other'), null, 'model mismatch must refuse');
    assert.notEqual(executionBindingError(root, { ...binding, provider: 'anthropic' }, 'gpt-6.1-terra'), null, 'foreign provider must refuse');
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('execution binding shape validation is exact', async () => {
  const { validExecutionBindingShape, credentialBindingSHA256 } = await import('./policy.ts');
  const digest = credentialBindingSHA256('acct-alpha');
  assert.equal(validExecutionBindingShape({ provider: 'openai-codex', account: 'opaque:test-account', model: 'gpt-6.1-terra', credential_sha256: digest }), true);
  for (const bad of [
    undefined, null, 'string', [],
    { provider: 'openai-codex', account: 'opaque:test-account', model: 'gpt-6.1-terra' },
    { provider: 'openai-codex', account: 'opaque:test-account', model: 'gpt-6.1-terra', credential_sha256: digest, extra: 1 },
    { provider: 'openai-codex', account: 'opaque:test-account', model: 'gpt-6.1-terra', credential_sha256: digest.toUpperCase() },
    { provider: 'openai-codex', account: 'opaque:test-account', model: 'gpt-6.1-terra', credential_sha256: digest.slice(0, 63) },
    { provider: '', account: 'opaque:test-account', model: 'gpt-6.1-terra', credential_sha256: digest },
    { provider: 'openai-codex', account: 'white space', model: 'gpt-6.1-terra', credential_sha256: digest },
  ]) {
    assert.equal(validExecutionBindingShape(bad), false, `shape accepted: ${JSON.stringify(bad)}`);
  }
});

test('credential validation uses the access JWT account and rejects mixed or incomplete OAuth shapes', async () => {
  const { executionBindingError, credentialBindingSHA256 } = await import('./policy.ts');
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-shape-'));
  try {
    const authPath = join(root, 'auth.json');
    const binding = { provider: 'openai-codex', account: 'opaque:test-account', model: 'gpt-6.1-terra', credential_sha256: credentialBindingSHA256('acct-alpha') };
    const writeEntry = async (entry: Record<string, unknown>) => writeFile(authPath, JSON.stringify({ 'openai-codex': entry }), { mode: 0o600 });
    const valid = () => ({ type: 'oauth', access: testJWT('acct-alpha'), refresh: 'refresh', expires: 1734500000000, accountId: 'acct-alpha' });

    // The exact R3 mixed-identity probe: stored account A, access token account B.
    await writeEntry({ ...valid(), access: testJWT('acct-bravo') });
    assert.notEqual(executionBindingError(root, binding, 'gpt-6.1-terra'), null, 'stored account must never override the access JWT account');

    for (const mutate of [
      (entry: Record<string, unknown>) => { delete entry.access; },
      (entry: Record<string, unknown>) => { entry.access = 'not-a-jwt'; },
      (entry: Record<string, unknown>) => { delete entry.refresh; },
      (entry: Record<string, unknown>) => { entry.refresh = ''; },
      (entry: Record<string, unknown>) => { delete entry.expires; },
      (entry: Record<string, unknown>) => { entry.expires = '1734500000000'; },
      (entry: Record<string, unknown>) => { entry.expires = Number.POSITIVE_INFINITY; },
    ]) {
      const entry = valid();
      mutate(entry);
      await writeEntry(entry);
      assert.notEqual(executionBindingError(root, binding, 'gpt-6.1-terra'), null, `invalid OAuth shape accepted: ${JSON.stringify(entry)}`);
    }

    // accountId itself is optional corroboration. The JWT claim is canonical.
    const jwtOnly = valid() as Record<string, unknown>;
    delete jwtOnly.accountId;
    await writeEntry(jwtOnly);
    assert.equal(executionBindingError(root, binding, 'gpt-6.1-terra'), null, 'a valid access-JWT account without stored corroboration must resolve');
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('credential file validation refuses symlink, permissive, and oversized auth files', async () => {
  const { executionBindingError, credentialBindingSHA256 } = await import('./policy.ts');
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-file-'));
  try {
    const binding = { provider: 'openai-codex', account: 'opaque:test-account', model: 'gpt-6.1-terra', credential_sha256: credentialBindingSHA256('acct-alpha') };
    const body = JSON.stringify({ 'openai-codex': { type: 'oauth', access: testJWT('acct-alpha'), refresh: 'refresh', expires: 1734500000000, accountId: 'acct-alpha' } });
    const authPath = join(root, 'auth.json');

    await writeFile(authPath, body, { mode: 0o600 });
    assert.equal(executionBindingError(root, binding, 'gpt-6.1-terra'), null, 'private regular auth.json must resolve');
    await chmod(authPath, 0o644);
    assert.notEqual(executionBindingError(root, binding, 'gpt-6.1-terra'), null, 'group/world-readable auth.json must refuse');

    await rm(authPath);
    await writeFile(authPath, ' '.repeat(256 * 1024 + 1), { mode: 0o600 });
    assert.notEqual(executionBindingError(root, binding, 'gpt-6.1-terra'), null, 'oversized auth.json must refuse');

    await rm(authPath);
    const target = join(root, 'target.json');
    await writeFile(target, body, { mode: 0o600 });
    await symlink(target, authPath);
    assert.notEqual(executionBindingError(root, binding, 'gpt-6.1-terra'), null, 'symlinked auth.json must refuse');
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

function codexSSE(text: string): string {
  const item = { type: 'message', id: 'msg-test', phase: 'final_answer', content: [{ type: 'output_text', text }] };
  const response = {
    id: 'resp-test', status: 'completed', output: [item],
    usage: { input_tokens: 1, output_tokens: 1, total_tokens: 2, input_tokens_details: { cached_tokens: 0, cache_write_tokens: 0 }, output_tokens_details: { reasoning_tokens: 0 } },
  };
  return `data: ${JSON.stringify({ type: 'response.output_item.done', output_index: 0, item })}\n\ndata: ${JSON.stringify({ type: 'response.completed', response })}\n\n`;
}

function installFakeCodexTransport(refreshAccount?: string, hooks: { beforeRefreshResponse?: () => void | Promise<void> } = {}) {
  const globals = globalThis as Record<string, unknown>;
  const originalFetch = globals.fetch;
  const originalWebSocket = globals.WebSocket;
  const inferenceRequests: { url: string; authorization: string | null; account: string | null }[] = [];
  const refreshTokens: string[] = [];
  const usedRefreshTokens = new Set<string>();
  let refreshRequests = 0;
  globals.WebSocket = class {
    constructor() { throw new Error('WebSocket disabled for deterministic SSE fake transport'); }
  };
  globals.fetch = async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    if (url === 'https://auth.openai.com/oauth/token') {
      refreshRequests += 1;
      if (!refreshAccount) throw new Error('unexpected OAuth refresh');
      const refreshToken = new URLSearchParams(String(init?.body ?? '')).get('refresh_token') ?? '';
      refreshTokens.push(refreshToken);
      if (usedRefreshTokens.has(refreshToken)) {
        return new Response('refresh token reuse', { status: 400 });
      }
      usedRefreshTokens.add(refreshToken);
      await hooks.beforeRefreshResponse?.();
      return new Response(JSON.stringify({ access_token: testJWT(refreshAccount, 'refreshed'), refresh_token: 'rotated-refresh', expires_in: 3600 }), { status: 200, headers: { 'content-type': 'application/json' } });
    }
    const headers = new Headers(init?.headers);
    inferenceRequests.push({ url, authorization: headers.get('authorization'), account: headers.get('chatgpt-account-id') });
    return new Response(codexSSE('pinned'), { status: 200, headers: { 'content-type': 'text/event-stream' } });
  };
  return {
    inferenceRequests,
    refreshRequests: () => refreshRequests,
    refreshTokens: () => [...refreshTokens],
    restore() {
      if (originalFetch === undefined) delete globals.fetch;
      else globals.fetch = originalFetch;
      if (originalWebSocket === undefined) delete globals.WebSocket;
      else globals.WebSocket = originalWebSocket;
    },
  };
}

async function validatedAlphaBinding(profile: string, expires: number) {
  const { credentialBindingSHA256, validateExecutionBinding } = await import('./policy.ts');
  const access = testJWT('acct-alpha');
  await writeFile(join(profile, 'auth.json'), JSON.stringify({
    'openai-codex': { type: 'oauth', access, refresh: 'initial-refresh', expires, accountId: 'acct-alpha' },
  }), { mode: 0o600 });
  const binding = { provider: 'openai-codex', account: 'opaque:test-account', model: 'gpt-6.1-terra', credential_sha256: credentialBindingSHA256('acct-alpha') };
  const validated = validateExecutionBinding(profile, binding, 'gpt-6.1-terra');
  assert.equal(validated.error, null);
  assert.ok(validated.credential);
  return { binding, credential: validated.credential };
}

test('bound runtime uses only the validated pinned credential after auth.json replacement', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-pinned-'));
  const transport = installFakeCodexTransport();
  const originalKey = process.env.OPENAI_API_KEY;
  process.env.OPENAI_API_KEY = 'sk-ambient-must-not-be-used';
  let session;
  try {
    const { binding, credential } = await validatedAlphaBinding(root, Date.now() + 60 * 60 * 1000);
    // Replace the file after validation but before runtime construction. A
    // file-backed or rereading runtime would resolve account B; the pinned
    // runtime must still present the validated account-A access token.
    await writeFile(join(root, 'auth.json'), JSON.stringify({
      'openai-codex': { type: 'oauth', access: testJWT('acct-bravo'), refresh: 'replacement-refresh', expires: Date.now() + 60 * 60 * 1000, accountId: 'acct-bravo' },
    }), { mode: 0o600 });
    session = await createPolicySession({
      profile: root, cwd: root, modelId: 'gpt-6.1-terra', invoke: async () => { throw new Error('no tool call expected'); },
      boundCredential: { provider: binding.provider, credential, credentialSHA256: binding.credential_sha256 },
    });
    // Deletion after construction must be equally irrelevant: the validated
    // in-memory snapshot is the runtime's only credential source.
    await rm(join(root, 'auth.json'), { force: true });
    await session.agent.prompt('Say pinned');
    assert.equal(transport.inferenceRequests.length, 1, 'fake inference transport was not reached exactly once');
    assert.equal(transport.inferenceRequests[0].authorization, `Bearer ${credential.access}`);
    assert.equal(transport.inferenceRequests[0].account, 'acct-alpha');
    assert.notEqual(transport.inferenceRequests[0].authorization, 'Bearer sk-ambient-must-not-be-used');
  } finally {
    session?.dispose();
    if (originalKey === undefined) delete process.env.OPENAI_API_KEY;
    else process.env.OPENAI_API_KEY = originalKey;
    transport.restore();
    await rm(root, { recursive: true, force: true });
  }
});

test('bound runtime revalidates OAuth refresh and refuses a different account before inference', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-refresh-b-'));
  const transport = installFakeCodexTransport('acct-bravo');
  let session;
  try {
    const { binding, credential } = await validatedAlphaBinding(root, Date.now());
    session = await createPolicySession({
      profile: root, cwd: root, modelId: 'gpt-6.1-terra', invoke: async () => { throw new Error('no tool call expected'); },
      boundCredential: { provider: binding.provider, credential, credentialSHA256: binding.credential_sha256 },
    });
    await session.agent.prompt('Say pinned');
    assert.equal(transport.refreshRequests(), 1, 'expired credential did not exercise the OAuth refresh path');
    assert.equal(transport.inferenceRequests.length, 0, 'inference proceeded after refresh returned another account');
  } finally {
    session?.dispose();
    transport.restore();
    await rm(root, { recursive: true, force: true });
  }
});

test('bound runtime accepts a same-account OAuth refresh and uses the rotated token', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-refresh-a-'));
  const transport = installFakeCodexTransport('acct-alpha');
  let session;
  try {
    const { binding, credential } = await validatedAlphaBinding(root, Date.now());
    session = await createPolicySession({
      profile: root, cwd: root, modelId: 'gpt-6.1-terra', invoke: async () => { throw new Error('no tool call expected'); },
      boundCredential: { provider: binding.provider, credential, credentialSHA256: binding.credential_sha256 },
    });
    await session.agent.prompt('Say pinned');
    assert.equal(transport.refreshRequests(), 1, 'expired credential did not exercise the OAuth refresh path');
    assert.equal(transport.inferenceRequests.length, 1, 'same-account refresh did not reach inference');
    assert.equal(transport.inferenceRequests[0].authorization, `Bearer ${testJWT('acct-alpha', 'refreshed')}`);
    assert.equal(transport.inferenceRequests[0].account, 'acct-alpha');
  } finally {
    session?.dispose();
    transport.restore();
    await rm(root, { recursive: true, force: true });
  }
});

test('bound runtime persists a same-account OAuth rotation for a fresh attempt without touching other providers', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-refresh-persist-'));
  const transport = installFakeCodexTransport('acct-alpha');
  let session;
  let secondSession;
  try {
    const { binding, credential } = await validatedAlphaBinding(root, Date.now());
    const unrelated = { type: 'api_key', key: 'unrelated-provider-key' };
    const authPath = join(root, 'auth.json');
    await writeFile(authPath, JSON.stringify({ 'openai-codex': credential, 'other-provider': unrelated }), { mode: 0o600 });
    session = await createPolicySession({
      profile: root, cwd: root, modelId: 'gpt-6.1-terra', invoke: async () => { throw new Error('no tool call expected'); },
      boundCredential: { provider: binding.provider, credential, credentialSHA256: binding.credential_sha256 },
    });
    await session.agent.prompt('Say pinned');
    assert.equal(transport.refreshRequests(), 1, 'expired credential did not exercise the OAuth refresh path');
    assert.equal(transport.inferenceRequests.length, 1, 'same-account refresh did not reach first inference');
    session.dispose();
    session = undefined;

    const persisted = JSON.parse(await readFile(authPath, 'utf8')) as { 'openai-codex': { refresh: string }; 'other-provider': unknown };
    assert.equal(persisted['openai-codex'].refresh, 'rotated-refresh', 'rotated refresh token was not persisted');
    assert.deepEqual(persisted['other-provider'], unrelated, 'unrelated provider entry was disturbed');
    assert.equal((await stat(authPath)).mode & 0o777, 0o600, 'persisted auth.json is not private');

    const { validateExecutionBinding } = await import('./policy.ts');
    const fresh = validateExecutionBinding(root, binding, 'gpt-6.1-terra');
    assert.equal(fresh.error, null);
    assert.equal(fresh.credential?.refresh, 'rotated-refresh', 'fresh validation did not observe the persisted rotation');
    assert.ok(fresh.credential);
    secondSession = await createPolicySession({
      profile: root, cwd: root, modelId: 'gpt-6.1-terra', invoke: async () => { throw new Error('no tool call expected'); },
      boundCredential: { provider: binding.provider, credential: fresh.credential, credentialSHA256: binding.credential_sha256 },
    });
    await secondSession.agent.prompt('Say pinned again');
    assert.equal(transport.refreshRequests(), 1, 'persisted rotation was not reused by the fresh attempt');
    assert.deepEqual(transport.refreshTokens(), ['initial-refresh'], 'fake refresher accepted reuse of the initial refresh token');
    assert.equal(transport.inferenceRequests.length, 2, 'fresh attempt did not reach inference');
    assert.equal(transport.inferenceRequests[1].authorization, `Bearer ${testJWT('acct-alpha', 'refreshed')}`);
    assert.equal(transport.inferenceRequests[1].account, 'acct-alpha');
  } finally {
    session?.dispose();
    secondSession?.dispose();
    transport.restore();
    await rm(root, { recursive: true, force: true });
  }
});

test('bound runtime refuses to persist an OAuth rotation over a replacement login', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-refresh-replace-'));
  const authPath = join(root, 'auth.json');
  const replacement = { type: 'oauth', access: testJWT('acct-bravo'), refresh: 'replacement-refresh', expires: Date.now() + 60 * 60 * 1000, accountId: 'acct-bravo' };
  let replaced = false;
  const transport = installFakeCodexTransport('acct-alpha', {
    beforeRefreshResponse: async () => {
      const temporary = join(root, 'replacement-auth.json');
      await writeFile(temporary, JSON.stringify({ 'openai-codex': replacement }), { mode: 0o600 });
      await rename(temporary, authPath);
      replaced = true;
    },
  });
  let session;
  try {
    const { binding, credential } = await validatedAlphaBinding(root, Date.now());
    session = await createPolicySession({
      profile: root, cwd: root, modelId: 'gpt-6.1-terra', invoke: async () => { throw new Error('no tool call expected'); },
      boundCredential: { provider: binding.provider, credential, credentialSHA256: binding.credential_sha256 },
    });
    await session.agent.prompt('Say pinned');
    assert.equal(replaced, true, 'test did not replace auth.json during the OAuth refresh');
    assert.equal(transport.refreshRequests(), 1, 'expired credential did not exercise the OAuth refresh path');
    assert.equal(transport.inferenceRequests.length, 0, 'inference proceeded after the replacement login race');
    const persisted = JSON.parse(await readFile(authPath, 'utf8')) as { 'openai-codex': { accountId: string; refresh: string } };
    assert.equal(persisted['openai-codex'].accountId, 'acct-bravo', 'replacement login was overwritten');
    assert.equal(persisted['openai-codex'].refresh, 'replacement-refresh', 'replacement credential material was overwritten');
  } finally {
    session?.dispose();
    transport.restore();
    await rm(root, { recursive: true, force: true });
  }
});

test('bound credential store rejects deletion, foreign providers, and non-committed cross-account writes', async (t) => {
  const { BoundOAuthCredentialStore, credentialBindingSHA256 } = await import('./policy.ts');
  const credential = { type: 'oauth' as const, access: testJWT('acct-alpha'), refresh: 'refresh', expires: Date.now() + 60 * 60 * 1000, accountId: 'acct-alpha' };
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-store-'));
  t.after(() => rm(root, { recursive: true, force: true }));
  await writeFile(join(root, 'auth.json'), JSON.stringify({ 'openai-codex': credential }), { mode: 0o600 });
  const store = new BoundOAuthCredentialStore('openai-codex', credential, credentialBindingSHA256('acct-alpha'), root);
  assert.equal(await store.read('other-provider'), undefined);
  await assert.rejects(store.delete('openai-codex'), /cannot delete/);
  let foreignThrew = false;
  try {
    store.modify('other-provider', async () => undefined);
  } catch {
    foreignThrew = true;
  }
  assert.equal(foreignThrew, true, 'foreign-provider modification was not rejected');
  const unchanged = await store.modify('openai-codex', async () => undefined);
  assert.deepEqual(unchanged, credential);
  await assert.rejects(store.modify('openai-codex', async () => ({ ...credential, access: testJWT('acct-bravo'), accountId: 'acct-bravo' })), /left the admitted execution account/);
  assert.deepEqual(await store.read('openai-codex'), credential, 'cross-account write was committed');
});

test('bound credential store adopts a shared same-account rotation before refresh', async () => {
  const { BoundOAuthCredentialStore, credentialBindingSHA256 } = await import('./policy.ts');
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-adopt-rotation-'));
  try {
    const initial = testOAuthCredential('acct-alpha', 'initial', 'initial-refresh');
    initial.expires = Date.now() - 1000;
    const rotated = testOAuthCredential('acct-alpha', 'rotated', 'rotated-refresh');
    const unrelated = { type: 'api_key', key: 'unrelated-provider-key' };
    const authPath = join(root, 'auth.json');
    await writeFile(authPath, JSON.stringify({ 'openai-codex': rotated, 'other-provider': unrelated }), { mode: 0o600 });
    const store = new BoundOAuthCredentialStore('openai-codex', initial, credentialBindingSHA256('acct-alpha'), root);
    let observedRefresh = '';
    const adopted = await store.modify('openai-codex', async (current) => {
      observedRefresh = current?.type === 'oauth' ? current.refresh : '';
      return undefined;
    });
    assert.equal(observedRefresh, 'rotated-refresh', 'refresh callback received the superseded initial credential instead of the shared rotation');
    assert.deepEqual(adopted, rotated);
    assert.deepEqual(await store.read('openai-codex'), rotated, 'shared rotation was not committed to bound memory');
    const persisted = JSON.parse(await readFile(authPath, 'utf8')) as { 'openai-codex': unknown; 'other-provider': unknown };
    assert.deepEqual(persisted['openai-codex'], rotated, 'adopting the shared rotation rewrote auth.json');
    assert.deepEqual(persisted['other-provider'], unrelated, 'unrelated provider entry was disturbed');
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('profile auth lock rejects an executable existing lock without replacing it', async (t) => {
  const { withProfileAuthLock } = await import('./policy.ts');
  for (const helper of ['python3', 'perl']) {
    await t.test(helper, async (helperTest) => {
      const executable = executableOnPath(helper);
      if (executable === null) {
        helperTest.skip(`${helper} is not installed`);
        return;
      }
      for (const mode of [0o700, 0o4600]) {
        await helperTest.test(`mode ${mode.toString(8).padStart(4, '0')}`, async () => {
          const shim = await mkdtemp(join(tmpdir(), `sum-pi-only-${helper}-`));
          const originalPath = process.env.PATH;
          try {
            await symlink(executable, join(shim, helper));
            process.env.PATH = shim;
            const root = await mkdtemp(join(tmpdir(), `sum-pi-lock-mode-${helper}-`));
            try {
              await chmod(root, 0o700);
              const lockPath = join(root, '.auth.json.lock');
              await writeFile(lockPath, '', { mode: 0o600 });
              await chmod(lockPath, mode);
              const before = await lstat(lockPath);
              let ran = false;
              await assert.rejects(
                withProfileAuthLock(root, async () => {
                  ran = true;
                }, { timeoutMs: 1000 }),
                /kernel profile auth lock helper exited before locking/,
              );
              assert.equal(ran, false, 'lock operation ran after the invalid lock mode was rejected');
              const after = await lstat(lockPath);
              assert.equal(after.dev, before.dev, 'rejected lock file device changed');
              assert.equal(after.ino, before.ino, 'rejected lock file inode changed');
              assert.equal(after.mode & 0o7777, mode, 'rejected lock file mode changed');
            } finally {
              await rm(root, { recursive: true, force: true });
            }
          } finally {
            if (originalPath === undefined) delete process.env.PATH;
            else process.env.PATH = originalPath;
            await rm(shim, { recursive: true, force: true });
          }
        });
      }
    });
  }
});

test('profile auth lock contenders serialize without overlap', async () => {
  const { withProfileAuthLock } = await import('./policy.ts');
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-kernel-lock-'));
  try {
    let active = 0;
    let maxActive = 0;
    await Promise.all(Array.from({ length: 3 }, () => withProfileAuthLock(root, async () => {
      active += 1;
      maxActive = Math.max(maxActive, active);
      await sleep(20);
      active -= 1;
    }, { timeoutMs: 5000 })));
    assert.equal(maxActive, 1, 'concurrent withProfileAuthLock contenders overlapped');
    const lockInfo = await stat(join(root, '.auth.json.lock'));
    assert.equal(lockInfo.mode & 0o777, 0o600, 'stable kernel lock file is not private');
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('profile auth lock child processes never overlap', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-kernel-children-'));
  const events: string[] = [];
  try {
    const first = spawnProfileLockChild(t, root, 'first', events);
    await waitForLockEvent(events, 'first:acquired');
    const second = spawnProfileLockChild(t, root, 'second', events);
    await sleep(100);
    assert.equal(events.includes('second:acquired'), false, `second child entered while first held the lock: ${JSON.stringify(events)}`);
    first.release();
    const firstReleased = await waitForLockEvent(events, 'first:released');
    const secondAcquired = await waitForLockEvent(events, 'second:acquired');
    assert.ok(firstReleased < secondAcquired, `child lock events overlapped: ${JSON.stringify(events)}`);
    second.release();
    const firstExit = await waitForLockChildExit(first);
    const secondExit = await waitForLockChildExit(second);
    assert.equal(firstExit.code, 0, first.stderr());
    assert.equal(secondExit.code, 0, second.stderr());
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('SIGKILLed profile auth lock holder releases the stable kernel lock without inode replacement', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-kernel-sigkill-'));
  const events: string[] = [];
  try {
    const holder = spawnProfileLockChild(t, root, 'holder', events);
    await waitForLockEvent(events, 'holder:acquired');
    const lockPath = join(root, '.auth.json.lock');
    const before = await stat(lockPath);
    const alpha = spawnProfileLockChild(t, root, 'alpha', events);
    const beta = spawnProfileLockChild(t, root, 'beta', events);
    await sleep(100);
    assert.equal(events.includes('alpha:acquired'), false, `alpha entered while the holder was live: ${JSON.stringify(events)}`);
    assert.equal(events.includes('beta:acquired'), false, `beta entered while the holder was live: ${JSON.stringify(events)}`);

    holder.child.kill('SIGKILL');
    const holderExit = await waitForLockChildExit(holder);
    assert.equal(holderExit.signal, 'SIGKILL');
    const winnerIndex = await waitForLockEvent(events, /^(alpha|beta):acquired$/);
    const winnerId = events[winnerIndex].split(':', 1)[0];
    const winner = winnerId === 'alpha' ? alpha : beta;
    const loser = winnerId === 'alpha' ? beta : alpha;
    const loserId = winnerId === 'alpha' ? 'beta' : 'alpha';
    await sleep(100);
    assert.equal(events.includes(`${loserId}:acquired`), false, `racing contenders overlapped after SIGKILL: ${JSON.stringify(events)}`);

    winner.release();
    const winnerReleased = await waitForLockEvent(events, `${winnerId}:released`);
    const loserAcquired = await waitForLockEvent(events, `${loserId}:acquired`);
    assert.ok(winnerReleased < loserAcquired, `post-SIGKILL contenders overlapped: ${JSON.stringify(events)}`);
    loser.release();
    const winnerExit = await waitForLockChildExit(winner);
    const loserExit = await waitForLockChildExit(loser);
    assert.equal(winnerExit.code, 0, winner.stderr());
    assert.equal(loserExit.code, 0, loser.stderr());
    const after = await stat(lockPath);
    assert.equal(after.dev, before.dev, 'kernel lock file device changed');
    assert.equal(after.ino, before.ino, 'kernel lock file inode changed');
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('profile auth lock held by a live process is never bypassed', async (t) => {
  const { ProfileAuthCredentialStore } = await import('./policy.ts');
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-live-lock-'));
  const events: string[] = [];
  try {
    const authPath = join(root, 'auth.json');
    const initial = testOAuthCredential('acct-alpha', 'initial', 'initial-refresh');
    await writeFile(authPath, JSON.stringify({ 'openai-codex': initial }), { mode: 0o600 });
    const holder = spawnProfileLockChild(t, root, 'holder', events);
    await waitForLockEvent(events, 'holder:acquired');
    const lockPath = join(root, '.auth.json.lock');
    const beforeLock = await stat(lockPath);
    const before = await readFile(authPath, 'utf8');
    const store = new ProfileAuthCredentialStore(root, { timeoutMs: 150 });

    await assert.rejects(
      store.modify('openai-codex', async () => testOAuthCredential('acct-bravo', 'login', 'replacement-refresh')),
      /timed out waiting for the shared profile auth lock/,
    );
    assert.equal(await readFile(authPath, 'utf8'), before, 'live lock holder was bypassed and auth.json was rewritten');
    const afterLock = await stat(lockPath);
    assert.equal(afterLock.dev, beforeLock.dev, 'live kernel lock file device changed');
    assert.equal(afterLock.ino, beforeLock.ino, 'live kernel lock file inode changed');
    holder.release();
    const holderExit = await waitForLockChildExit(holder);
    assert.equal(holderExit.code, 0, holder.stderr());
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('login commit and bound OAuth rotation cooperate through the shared profile auth lock', async () => {
  const { BoundOAuthCredentialStore, ProfileAuthCredentialStore, credentialBindingSHA256 } = await import('./policy.ts');
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-cooperating-'));
  try {
    const initial = testOAuthCredential('acct-alpha', 'initial', 'initial-refresh');
    const rotated = testOAuthCredential('acct-alpha', 'rotated', 'rotated-refresh');
    const replacement = testOAuthCredential('acct-bravo', 'login', 'replacement-refresh');
    const unrelated = { type: 'api_key', key: 'unrelated-provider-key' };
    const authPath = join(root, 'auth.json');
    await writeFile(authPath, JSON.stringify({ 'openai-codex': initial, 'other-provider': unrelated }), { mode: 0o600 });
    const loginStore = new ProfileAuthCredentialStore(root);
    const boundStore = new BoundOAuthCredentialStore('openai-codex', initial, credentialBindingSHA256('acct-alpha'), root);
    let markLoginStarted!: () => void;
    let allowLoginCommit!: () => void;
    const loginStarted = new Promise<void>((resolve) => { markLoginStarted = resolve; });
    const loginCommitAllowed = new Promise<void>((resolve) => { allowLoginCommit = resolve; });
    const loginWrite = loginStore.modify('openai-codex', async (current) => {
      assert.equal(current?.type, 'oauth');
      markLoginStarted();
      await loginCommitAllowed;
      return replacement;
    });
    await loginStarted;

    const rotation = boundStore.modify('openai-codex', async () => rotated);
    let rotationSettled = false;
    void rotation.then(() => { rotationSettled = true; }, () => { rotationSettled = true; });
    await sleep(25);
    assert.equal(rotationSettled, false, 'bound rotation did not wait for the in-progress login commit');
    allowLoginCommit();
    await loginWrite;
    await assert.rejects(rotation, /replaced engine credential account/);

    const persisted = JSON.parse(await readFile(authPath, 'utf8')) as { 'openai-codex': { accountId: string; refresh: string }; 'other-provider': unknown };
    assert.equal(persisted['openai-codex'].accountId, 'acct-bravo', 'login account was overwritten by the older rotation');
    assert.equal(persisted['openai-codex'].refresh, 'replacement-refresh', 'login credential material was overwritten');
    assert.deepEqual(persisted['other-provider'], unrelated, 'unrelated provider entry was disturbed');
    assert.deepEqual(await boundStore.read('openai-codex'), initial, 'failed rotation was committed to bound memory');
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('runtime login commits through the shared profile auth lock without holding it interactively', async () => {
  const { ModelRuntime } = await import('@earendil-works/pi-coding-agent');
  const { ProfileAuthCredentialStore, withProfileAuthLock } = await import('./policy.ts');
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-runtime-login-'));
  try {
    const unrelated = { type: 'api_key', key: 'unrelated-provider-key' };
    const authPath = join(root, 'auth.json');
    await writeFile(authPath, JSON.stringify({ 'other-provider': unrelated }), { mode: 0o600 });
    const credential = testOAuthCredential('acct-bravo', 'login', 'replacement-refresh');
    const lockPath = join(root, '.auth.json.lock');
    const stream: Provider['stream'] = () => { throw new Error('fixture provider cannot stream'); };
    const streamSimple: Provider['streamSimple'] = () => { throw new Error('fixture provider cannot stream'); };
    const runtime = await ModelRuntime.create({
      credentials: new ProfileAuthCredentialStore(root),
      modelsPath: null,
      allowModelNetwork: false,
      refreshOnCreate: false,
    });
    runtime.registerNativeProvider({
      id: 'fixture-login',
      name: 'Fixture Login',
      auth: {
        oauth: {
          name: 'Fixture OAuth',
          login: async () => {
            await withProfileAuthLock(root, async () => {}, { timeoutMs: 100 });
            return credential;
          },
          refresh: async (current) => current,
          toAuth: async (current) => ({ apiKey: current.access }),
        },
      },
      getModels: () => [],
      stream,
      streamSimple,
    });

    const written = await runtime.login('fixture-login', 'oauth', { prompt: async () => '', notify: () => {} });
    assert.deepEqual(written, credential);
    const persisted = JSON.parse(await readFile(authPath, 'utf8')) as Record<string, unknown>;
    assert.deepEqual(persisted['fixture-login'], credential);
    assert.deepEqual(persisted['other-provider'], unrelated, 'login disturbed another provider entry');
    assert.equal((await stat(authPath)).mode & 0o777, 0o600, 'login did not write a private auth.json');
    assert.equal((await stat(lockPath)).mode & 0o777, 0o600, 'login did not leave a private stable kernel lock file');
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('pre-rename verification refuses a late auth replacement without clobbering account or provider entries', async () => {
  const { BoundOAuthCredentialStore, credentialBindingSHA256 } = await import('./policy.ts');
  const root = await mkdtemp(join(tmpdir(), 'sum-pi-late-rename-'));
  try {
    const initial = testOAuthCredential('acct-alpha', 'initial', 'initial-refresh');
    const rotated = testOAuthCredential('acct-alpha', 'rotated', 'rotated-refresh');
    const unrelatedBefore = { type: 'api_key', key: 'before-provider-key' };
    const replacementDocument = {
      'openai-codex': testOAuthCredential('acct-bravo', 'login', 'replacement-refresh'),
      'other-provider': { type: 'api_key', key: 'after-provider-key' },
    };
    const authPath = join(root, 'auth.json');
    await writeFile(authPath, JSON.stringify({ 'openai-codex': initial, 'other-provider': unrelatedBefore }), { mode: 0o600 });
    const replacementPath = join(root, 'replacement-auth.json');
    await writeFile(replacementPath, JSON.stringify(replacementDocument), { mode: 0o600 });
    const store = new BoundOAuthCredentialStore('openai-codex', initial, credentialBindingSHA256('acct-alpha'), root);

    const originalFsyncSync = mutableFs.fsyncSync;
    const originalCloseSync = mutableFs.closeSync;
    const originalFstatSync = mutableFs.fstatSync;
    const originalRenameSync = mutableFs.renameSync;
    let credentialTempFd: number | undefined;
    let injected = false;
    mutableFs.fsyncSync = ((fd: number) => {
      originalFsyncSync(fd);
      if (!injected && credentialTempFd === undefined) {
        try {
          if (originalFstatSync(fd).size > 128) credentialTempFd = fd;
        } catch {}
      }
    }) as typeof mutableFs.fsyncSync;
    mutableFs.closeSync = ((fd: number) => {
      if (!injected && fd === credentialTempFd) {
        injected = true;
        originalRenameSync(replacementPath, authPath);
      }
      originalCloseSync(fd);
    }) as typeof mutableFs.closeSync;
    syncBuiltinESMExports();
    try {
      await assert.rejects(
        store.modify('openai-codex', async () => rotated),
        /changed while the shared profile auth lock/,
      );
      assert.equal(injected, true, 'test did not inject the late auth.json replacement');
    } finally {
      mutableFs.closeSync = originalCloseSync;
      mutableFs.fsyncSync = originalFsyncSync;
      syncBuiltinESMExports();
    }

    const persisted = JSON.parse(await readFile(authPath, 'utf8')) as Record<string, unknown>;
    assert.deepEqual(persisted, replacementDocument, 'late account and provider updates were clobbered');
    assert.deepEqual(await store.read('openai-codex'), initial, 'failed rotation was committed to bound memory');
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});
