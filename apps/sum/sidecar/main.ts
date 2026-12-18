import { isAbsolute } from 'node:path';
import { createInterface } from 'node:readline';
import { SessionManager } from '@earendil-works/pi-coding-agent';
import { allowedTools, createPolicySession, validateExecutionBinding, validExecutionBindingShape, type Invoke, type VerifiedOAuthCredential } from './policy.ts';
import { restoreHistory } from './history.ts';
import { outcome } from './outcome.ts';
import { attachEvents, isToolResult } from './events.ts';

process.umask(0o077);
const profile = process.env.SUM_PI_PROFILE;
const cwd = process.env.SUM_PI_CWD;
const modelId = process.env.SUM_PI_MODEL;
if (!profile || !cwd || !modelId || !isAbsolute(profile) || !isAbsolute(cwd)) {
  throw new Error('isolated profile, working directory, and pinned model are required');
}

const send = (message: unknown): boolean => process.stdout.write(`${JSON.stringify(message)}\n`);
const pending = new Map<string, (text: string) => void>();
const canceledCalls = new Set<string>();
const invoked = new Set<string>();
let active = false;
let starting = false;
let completed = false;
let cancelPending = false;
const invoke: Invoke = (name, callId, params, signal) => new Promise((resolve, reject) => {
  invoked.add(callId);
  if (pending.has(callId)) { reject(new Error('duplicate active tool call')); return; }
  const abort = () => { pending.delete(callId); canceledCalls.add(callId); reject(new Error('tool call canceled')); };
  if (signal?.aborted) { abort(); return; }
  signal?.addEventListener('abort', abort, { once: true });
  pending.set(callId, (text) => { signal?.removeEventListener('abort', abort); resolve(text); });
  send({ type: 'tool_call', name, callId, params: params ?? null });
});

type PolicySession = Awaited<ReturnType<typeof createPolicySession>>;
type BoundCredential = { provider: string; credential: VerifiedOAuthCredential; credentialSHA256: string };
const sessionManager = SessionManager.inMemory(cwd);
let session: PolicySession | undefined;
let sessionPromise: Promise<PolicySession> | undefined;
let sessionBindingKey: string | null | undefined;

function bindingKey(boundCredential?: BoundCredential): string | null {
  return boundCredential ? `${boundCredential.provider}\0${boundCredential.credentialSHA256}` : null;
}

async function ensureSession(boundCredential?: BoundCredential): Promise<PolicySession> {
  const requestedBinding = bindingKey(boundCredential);
  if (sessionBindingKey !== undefined && sessionBindingKey !== requestedBinding) throw new Error('execution binding cannot change after runtime initialization');
  if (session) return session;
  if (!sessionPromise) {
    sessionBindingKey = requestedBinding;
    // This is the first ModelRuntime construction in the process. For an
    // admitted synthesis turn the caller has already validated auth.json and
    // passes only the resulting in-memory snapshot here; no file-backed auth
    // storage is created on the bound path.
    sessionPromise = createPolicySession({ profile: profile!, cwd: cwd!, modelId, invoke, sessionManager, boundCredential });
  }
  const created = await sessionPromise;
  session = created;
  return created;
}

const lines = createInterface({ input: process.stdin, crlfDelay: Infinity });
lines.on('line', (line) => {
  if (line.length > 1024 * 1024) { send({ type: 'error', message: 'request too large' }); return; }
  let request: { type?: unknown; callId?: unknown; text?: unknown; history?: unknown; execution?: unknown };
  try { request = JSON.parse(line); } catch { send({ type: 'error', message: 'invalid request' }); return; }
  if (request?.type === 'tool_result') {
    if (!isToolResult(request)) { send({ type: 'error', message: 'invalid tool result' }); return; }
    const resolve = pending.get(request.callId);
    if (!resolve && canceledCalls.delete(request.callId)) return;
    if (!resolve) { send({ type: 'error', message: 'unknown tool call' }); return; }
    pending.delete(request.callId);
    resolve(request.text);
    return;
  }
  if (request?.type === 'cancel') {
    if (active) void session?.agent.abort();
    else if (!completed) cancelPending = true;
    return;
  }
  if (request?.type !== 'start' || active || starting || completed || typeof request.text !== 'string' || request.text.length === 0 || request.text.length > 65536) {
    send({ type: 'error', message: 'invalid start request' });
    return;
  }
  let boundCredential: BoundCredential | undefined;
  if (request.execution !== undefined) {
    // An admitted synthesis turn must prove the exact credential it was bound
    // to before any inference and before ModelRuntime initialization. The
    // digest comparison is synchronous and fail-closed: a missing, unreadable,
    // unresolved, or replaced credential never reaches the model, and no
    // second turn can interleave with the check.
    if (!validExecutionBindingShape(request.execution)) {
      send({ type: 'refused' });
      completed = true;
      return;
    }
    const validated = validateExecutionBinding(profile, request.execution, modelId);
    if (validated.error !== null || validated.credential === null) {
      send({ type: 'refused' });
      completed = true;
      return;
    }
    boundCredential = { provider: request.execution.provider, credential: validated.credential, credentialSHA256: request.execution.credential_sha256 };
  }
  starting = true;
  void startTurn(request.text, request.history, boundCredential);
});

async function startTurn(text: string, history: unknown, boundCredential?: BoundCredential) {
  let created: PolicySession;
  try {
    created = await ensureSession(boundCredential);
  } catch {
    starting = false;
    completed = true;
    if (boundCredential) send({ type: 'refused' });
    else send({ type: 'finished', status: 'uncertain' });
    return;
  }
  attachEvents(created, send, invoke, invoked);
  try { restoreHistory(created, history); } catch { starting = false; send({ type: 'error', message: 'invalid thread history' }); return; }
  if (cancelPending) { starting = false; completed = true; send({ type: 'finished', status: 'canceled' }); return; }
  starting = false;
  active = true;
  const priorCount = created.agent.state.messages.length;
  void created.agent.prompt(text).then(() => {
    send({ type: 'finished', status: outcome(created.agent.state.messages, priorCount) });
  }, () => send({ type: 'finished', status: 'uncertain' })).finally(() => {
    active = false;
    completed = true;
  });
}

function disposeSession(created: PolicySession) {
  created.agent.abort();
  void created.agent.waitForIdle().finally(() => created.dispose());
}

lines.on('close', () => {
  if (session) disposeSession(session);
  else if (sessionPromise) void sessionPromise.then(disposeSession, () => {});
});
send({ type: 'ready', tools: allowedTools, sessionId: sessionManager.getSessionId() });
