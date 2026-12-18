import { isAbsolute } from 'node:path';
import { createInterface } from 'node:readline';
import { createPolicySession, executionBindingError, validExecutionBindingShape, type Invoke } from './policy.ts';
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

const session = await createPolicySession({ profile, cwd, modelId, invoke });
attachEvents(session, send, invoke, invoked);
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
    if (active) void session.agent.abort();
    else if (!completed) cancelPending = true;
    return;
  }
  if (request?.type !== 'start' || active || completed || typeof request.text !== 'string' || request.text.length === 0 || request.text.length > 65536) {
    send({ type: 'error', message: 'invalid start request' });
    return;
  }
  if (request.execution !== undefined) {
    // An admitted synthesis turn must prove the exact credential it was bound
    // to before any inference. The digest comparison is synchronous and
    // fail-closed: a missing, unreadable, unresolved, or replaced credential
    // never reaches the model, and no second turn can interleave with the check.
    if (!validExecutionBindingShape(request.execution) || executionBindingError(profile, request.execution, modelId) !== null) {
      send({ type: 'refused' });
      completed = true;
      return;
    }
  }
  startTurn(request.text, request.history);
});

function startTurn(text: string, history: unknown) {
  try { restoreHistory(session, history); } catch { send({ type: 'error', message: 'invalid thread history' }); return; }
  if (cancelPending) { completed = true; send({ type: 'finished', status: 'canceled' }); return; }
  active = true;
  const priorCount = session.agent.state.messages.length;
  void session.agent.prompt(text).then(() => {
    send({ type: 'finished', status: outcome(session.agent.state.messages, priorCount) });
  }, () => send({ type: 'finished', status: 'uncertain' })).finally(() => {
    active = false;
    completed = true;
  });
}
lines.on('close', () => { session.agent.abort(); void session.agent.waitForIdle().finally(() => session.dispose()); });
send({ type: 'ready', tools: session.getActiveToolNames(), sessionId: session.sessionManager.getSessionId() });
