import { createHash, randomBytes } from 'node:crypto';
import { closeSync, constants, fchmodSync, fstatSync, fsyncSync, lstatSync, openSync, readSync, renameSync, unlinkSync, writeSync, type Stats } from 'node:fs';
import { join } from 'node:path';
import {
  createAgentSession,
  createExtensionRuntime,
  ModelRuntime,
  SessionManager,
  SettingsManager,
} from '@earendil-works/pi-coding-agent';
import type { AuthOperationOptions, Credential, CredentialInfo, CredentialStore } from '@earendil-works/pi-ai';
import { Type } from 'typebox';

export type Invoke = (name: string, callId: string, params: unknown, signal?: AbortSignal) => Promise<string>;
export type VerifiedOAuthCredential = { type: 'oauth'; access: string; refresh: string; expires: number; accountId: string };
type PolicyOptions = {
  profile: string;
  cwd: string;
  invoke: Invoke;
  modelId?: string;
  sessionManager?: SessionManager;
  boundCredential?: { provider: string; credential: VerifiedOAuthCredential; credentialSHA256: string };
};

export const allowedTools = ['lookup_memory', 'propose_memory', 'list_routine_connections', 'save_routine_draft', 'preview_routine', 'inspect_routine', 'enable_routine', 'resume_routine', 'pause_routine', 'list_views', 'save_custom_view', 'inspect_view', 'delegate_task'];
const systemPrompt = 'Use only the provided application tools. For routines, first inspect the connection catalog, save a draft, and preview its fire times. Never invent connection IDs, account epochs, grants, targets, view columns, view actions, policy paths, checkout paths, or admission coordination paths. Delegate work only when the user explicitly asks and provides or confirms the routing policy and checkout context. Routine templates and inputs use {{steps.step-id.text}} placeholders with dot-free step ids. Enable, resume, or pause a routine only when the user explicitly asks.';

const targetScope = Type.Object({
  workspace_id: Type.Optional(Type.String({ maxLength: 256 })),
  page_id: Type.Optional(Type.String({ maxLength: 256 })),
  parent_id: Type.Optional(Type.String({ maxLength: 256 })),
  document_id: Type.Optional(Type.String({ maxLength: 256 })),
  folder_id: Type.Optional(Type.String({ maxLength: 256 })),
  owner: Type.Optional(Type.String({ maxLength: 256 })),
  repo: Type.Optional(Type.String({ maxLength: 256 })),
}, { additionalProperties: false });
const routineInput = Type.Object({
  query: Type.Optional(Type.String({ maxLength: 4096 })),
  workspace_id: Type.Optional(Type.String({ maxLength: 256 })),
  page_id: Type.Optional(Type.String({ maxLength: 256 })),
  content: Type.Optional(Type.String({ maxLength: 64 * 1024 })),
  folder_id: Type.Optional(Type.String({ maxLength: 256 })),
  document_id: Type.Optional(Type.String({ maxLength: 256 })),
  doc_id: Type.Optional(Type.String({ maxLength: 256 })),
}, { additionalProperties: false });
const weekday = Type.Union(['mon', 'tue', 'wed', 'thu', 'fri', 'sat', 'sun'].map((day) => Type.Literal(day)));
const schedule = Type.Object({
  timezone: Type.String({ minLength: 1, maxLength: 128 }),
  weekdays: Type.Array(weekday, { maxItems: 7 }),
  hour: Type.Optional(Type.Integer({ minimum: 0, maximum: 23 })),
  minute: Type.Optional(Type.Integer({ minimum: 0, maximum: 59 })),
  interval_seconds: Type.Optional(Type.Integer({ minimum: 0, maximum: 7 * 24 * 60 * 60 })),
  once_at: Type.Optional(Type.Integer({ minimum: 0 })),
  anchor_at: Type.Optional(Type.Integer({ minimum: 0 })),
}, { additionalProperties: false });
const routineAction = Type.Union(['google.drive.search', 'google.docs.read', 'notion.search', 'notion.read_page', 'notion.update_page', 'notion.append_brief'].map((action) => Type.Literal(action)));
const routineStep = Type.Object({
  step_id: Type.String({ minLength: 1, maxLength: 64 }),
  kind: Type.Union([Type.Literal('gateway_call'), Type.Literal('engine_synthesize'), Type.Literal('format')]),
  connection_id: Type.Optional(Type.String({ maxLength: 128 })),
  action_id: Type.Optional(routineAction),
  input: Type.Optional(routineInput),
  template: Type.Optional(Type.String({ maxLength: 64 * 1024 })),
}, { additionalProperties: false });
const routineBinding = Type.Object({
  connection_id: Type.String({ minLength: 1, maxLength: 128 }),
  account_epoch: Type.String({ minLength: 1, maxLength: 128 }),
  action_id: routineAction,
  target_scope: targetScope,
  grant_id: Type.String({ minLength: 1, maxLength: 128 }),
}, { additionalProperties: false });
const spendPolicy = Type.Object({
  route: Type.Union([Type.Literal('included-allowance'), Type.Literal('none')]),
  paid_fallback: Type.Literal('denied'),
  max_engine_steps: Type.Optional(Type.Integer({ minimum: 0, maximum: 32 })),
  max_output_bytes: Type.Integer({ minimum: 1, maximum: 256 * 1024 }),
  admission_role: Type.Optional(Type.String({ minLength: 1, maxLength: 128 })),
  admission_policy_path: Type.Optional(Type.String({ minLength: 1, maxLength: 4096 })),
  admission_coordination: Type.Optional(Type.String({ maxLength: 4096 })),
  admission_preference: Type.Optional(Type.String({ maxLength: 128 })),
  admission_require: Type.Optional(Type.Array(Type.String({ minLength: 1, maxLength: 128 }), { maxItems: 32 })),
}, { additionalProperties: false });
const viewSource = Type.Union(['tasks', 'decisions', 'provider_questions', 'results', 'routines'].map((source) => Type.Literal(source)));
const viewAction = Type.Union(['queue_task', 'park_task', 'resume_task', 'cancel_task', 'attach_worker', 'answer_decision', 'answer_provider_question', 'inspect_result', 'run_routine', 'pause_routine', 'resume_routine'].map((action) => Type.Literal(action)));
const viewFilters = Type.Object({
  lifecycle: Type.Optional(Type.String({ maxLength: 64 })),
  lifecycles: Type.Optional(Type.Array(Type.String({ maxLength: 64 }), { maxItems: 16 })),
  activity: Type.Optional(Type.String({ maxLength: 64 })),
  group: Type.Optional(Type.String({ maxLength: 64 })),
  space: Type.Optional(Type.String({ maxLength: 128 })),
  kind: Type.Optional(Type.String({ maxLength: 64 })),
  evidence_class: Type.Optional(Type.String({ maxLength: 64 })),
  state: Type.Optional(Type.String({ maxLength: 64 })),
  states: Type.Optional(Type.Array(Type.String({ maxLength: 64 }), { maxItems: 16 })),
  pending_only: Type.Optional(Type.Boolean()),
  task_id: Type.Optional(Type.Integer({ minimum: 0 })),
  latest_brief: Type.Optional(Type.Boolean()),
}, { additionalProperties: false });
const viewSection = Type.Object({
  source: viewSource,
  title: Type.Optional(Type.String({ maxLength: 256 })),
  filters: Type.Optional(viewFilters),
  columns: Type.Optional(Type.Array(Type.String({ minLength: 1, maxLength: 128 }), { maxItems: 16 })),
  sort: Type.Optional(Type.String({ minLength: 1, maxLength: 128 })),
  limit: Type.Optional(Type.Integer({ minimum: 1, maximum: 100 })),
}, { additionalProperties: false });
const customViewSpec = Type.Object({
  name: Type.Optional(Type.String({ maxLength: 128 })),
  title: Type.Optional(Type.String({ maxLength: 256 })),
  description: Type.Optional(Type.String({ maxLength: 4096 })),
  sections: Type.Array(viewSection, { minItems: 1, maxItems: 8 }),
  actions: Type.Optional(Type.Array(viewAction, { maxItems: 8 })),
}, { additionalProperties: false });

const routineSpec = Type.Object({
  name: Type.String({ minLength: 1, maxLength: 128 }),
  schedule_kind: Type.Union([Type.Literal('once'), Type.Literal('interval'), Type.Literal('daily'), Type.Literal('weekdays')]),
  schedule,
  source_project: Type.Optional(Type.String({ maxLength: 256 })),
  cwd: Type.Optional(Type.String({ maxLength: 4096 })),
  prompt: Type.String({ maxLength: 64 * 1024 }),
  steps: Type.Array(routineStep, { minItems: 1, maxItems: 32 }),
  permitted_connections: Type.Array(routineBinding, { maxItems: 32 }),
  spend_policy: spendPolicy,
}, { additionalProperties: false });

function emptyResources() {
  const runtime = createExtensionRuntime();
  return {
    getExtensions: () => ({ extensions: [], errors: [], runtime }),
    getSkills: () => ({ skills: [], diagnostics: [] }),
    getPrompts: () => ({ prompts: [], diagnostics: [] }),
    getThemes: () => ({ themes: [], diagnostics: [] }),
    getAgentsFiles: () => ({ agentsFiles: [] }),
    getSystemPrompt: () => systemPrompt,
    getSystemPromptSource: () => undefined,
    getAppendSystemPrompt: () => [],
    getAppendSystemPromptSources: () => [],
    extendResources: () => { throw new Error('resource discovery is disabled'); },
    reload: async () => {},
  };
}

// Credential binding for admitted synthesis execution. The binding is the
// SHA-256 digest of the canonical serialization of the stable, non-secret
// identity projection of the active provider credential in auth.json. Volatile
// token material (access, refresh, expires) is deliberately excluded: pi-ai
// rotates those fields in place on every OAuth token refresh, while the
// ChatGPT account claim stays constant for one account and changes exactly
// when the user signs into a different account. The projection carries no
// secret material, so its digest is safe to store in execution.json and to
// compare here against the credential loaded at dispatch time. This mirrors
// the Go engine implementation byte-for-byte; any disagreement fails closed.

// escapeJSONString emits the exact JSON.stringify escaping of value without
// the surrounding quotes. Implemented explicitly so both sides of the engine
// boundary agree on control characters byte-for-byte.
export function escapeJSONString(value: string): string {
  let out = '';
  for (const ch of value) {
    const code = ch.codePointAt(0) as number;
    if (ch === '"') out += '\\"';
    else if (ch === '\\') out += '\\\\';
    else if (ch === '\b') out += '\\b';
    else if (ch === '\f') out += '\\f';
    else if (ch === '\n') out += '\\n';
    else if (ch === '\r') out += '\\r';
    else if (ch === '\t') out += '\\t';
    else if (code < 0x20) out += `\\u00${code.toString(16).padStart(2, '0')}`;
    else out += ch;
  }
  return out;
}

// canonicalCredentialBinding serializes the credential identity projection
// exactly as the Go engine does: keys in UTF-8 byte order, no whitespace, the
// fixed two-member shape of one OAuth account claim.
export function canonicalCredentialBinding(accountId: string): string {
  return `{"accountId":"${escapeJSONString(accountId)}","type":"oauth"}`;
}

export function credentialBindingSHA256(accountId: string): string {
  return createHash('sha256').update(canonicalCredentialBinding(accountId), 'utf8').digest('hex');
}

export type ExecutionBinding = { provider: string; account: string; model: string; credential_sha256: string };

// validExecutionBindingShape checks the exact wire shape of the binding the Go
// backend attaches to admitted synthesis turns.
export function validExecutionBindingShape(binding: unknown): binding is ExecutionBinding {
  if (typeof binding !== 'object' || binding === null || Array.isArray(binding)) return false;
  const candidate = binding as Record<string, unknown>;
  const keys = Object.keys(candidate).sort();
  if (keys.join(',') !== 'account,credential_sha256,model,provider') return false;
  const token = (value: unknown, max: number) => typeof value === 'string' && value.length > 0 && value.length <= max && !/[\s\x00-\x20\x7f]/.test(value);
  if (!token(candidate.provider, 128) || !token(candidate.account, 256) || !token(candidate.model, 128)) return false;
  return typeof candidate.credential_sha256 === 'string' && /^[0-9a-f]{64}$/.test(candidate.credential_sha256);
}

const credentialFileLimit = 256 * 1024;
const openAIAuthClaimPath = 'https://api.openai.com/auth';

// openAICodexAccountID mirrors pi-ai's request-time extraction for the Codex
// transport: decode the payload segment of the OAuth access JWT as base64url
// and read payload["https://api.openai.com/auth"].chatgpt_account_id. The
// token is authoritative because pi-ai derives the provider request account
// from the token itself, not from the stored accountId convenience field.
export function openAICodexAccountID(access: string): string | null {
  const parts = access.split('.');
  if (parts.length !== 3 || parts.some((part) => part.length === 0)) return null;
  if (!/^[A-Za-z0-9_-]+={0,2}$/.test(parts[1])) return null;
  let payload: unknown;
  try {
    payload = JSON.parse(Buffer.from(parts[1], 'base64url').toString('utf8'));
  } catch {
    return null;
  }
  if (typeof payload !== 'object' || payload === null || Array.isArray(payload)) return null;
  const auth = (payload as Record<string, unknown>)[openAIAuthClaimPath];
  if (typeof auth !== 'object' || auth === null || Array.isArray(auth)) return null;
  const account = (auth as Record<string, unknown>).chatgpt_account_id;
  return typeof account === 'string' && account.length > 0 ? account : null;
}

// validateOAuthCredential requires the complete shape pi-ai needs for OAuth
// resolution, then verifies the account carried by the access token itself.
// A stored accountId may corroborate that claim, but it can never replace or
// contradict it. The returned object is normalized so the pinned runtime never
// depends on unvalidated extra fields or on the mutable parsed JSON object.
export function validateOAuthCredential(entry: unknown): VerifiedOAuthCredential | null {
  if (typeof entry !== 'object' || entry === null || Array.isArray(entry)) return null;
  const credential = entry as Record<string, unknown>;
  if (credential.type !== 'oauth') return null;
  if (typeof credential.access !== 'string' || credential.access.length === 0) return null;
  if (typeof credential.refresh !== 'string' || credential.refresh.length === 0) return null;
  if (typeof credential.expires !== 'number' || !Number.isFinite(credential.expires)) return null;
  const account = openAICodexAccountID(credential.access);
  if (account === null) return null;
  if ('accountId' in credential && credential.accountId !== account) return null;
  return { type: 'oauth', access: credential.access, refresh: credential.refresh, expires: credential.expires, accountId: account };
}

type PrivateFileRead =
  | { kind: 'missing' }
  | { kind: 'present'; body: string; sha256: string; stat: Stats };

// readPrivateRegularFile opens a credential-related file without following a
// final symlink and validates the opened descriptor, not a separately checked
// path. It reads at most limit + 1 bytes: a growing file can never turn a
// size snapshot into an unbounded read, and overflow is refused before
// parsing.
function readPrivateRegularFile(path: string, limit: number): PrivateFileRead | null {
  if (constants.O_NOFOLLOW === undefined || constants.O_NONBLOCK === undefined) return null;
  let fd: number;
  try {
    fd = openSync(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
  } catch (error) {
    return errorCode(error) === 'ENOENT' ? { kind: 'missing' } : null;
  }
  try {
    const before = fstatSync(fd);
    if (!before.isFile() || (before.mode & 0o077) !== 0) return null;
    if (typeof process.getuid === 'function' && before.uid !== process.getuid()) return null;
    const chunks: Buffer[] = [];
    const scratch = Buffer.alloc(Math.min(64 * 1024, limit + 1));
    let total = 0;
    while (total <= limit) {
      const remaining = limit + 1 - total;
      if (remaining === 0) return null;
      const count = readSync(fd, scratch, 0, Math.min(scratch.length, remaining), null);
      if (count === 0) break;
      chunks.push(Buffer.from(scratch.subarray(0, count)));
      total += count;
    }
    if (total > limit) return null;
    const after = fstatSync(fd);
    if (before.size !== after.size || before.mtimeMs !== after.mtimeMs) return null;
    const bytes = Buffer.concat(chunks, total);
    return { kind: 'present', body: bytes.toString('utf8'), sha256: createHash('sha256').update(bytes).digest('hex'), stat: after };
  } catch {
    return null;
  } finally {
    closeSync(fd);
  }
}

type CredentialFileSnapshot =
  | { kind: 'missing' }
  | { kind: 'present'; body: string; sha256: string; stat: Stats };

function readCredentialFileSnapshot(path: string): CredentialFileSnapshot | null {
  return readPrivateRegularFile(path, credentialFileLimit);
}

function readCredentialFile(path: string): string | null {
  const snapshot = readCredentialFileSnapshot(path);
  return snapshot?.kind === 'present' ? snapshot.body : null;
}

function sameCredentialFileSnapshot(a: CredentialFileSnapshot | null, b: CredentialFileSnapshot | null): boolean {
  if (a === null || b === null || a.kind !== b.kind) return false;
  if (a.kind === 'missing' && b.kind === 'missing') return true;
  return a.kind === 'present' && b.kind === 'present' && a.sha256 === b.sha256;
}

type FileIdentity = { dev: number; ino: number };

function sameFileIdentity(a: FileIdentity, b: FileIdentity): boolean {
  return a.dev === b.dev && a.ino === b.ino;
}

function errorCode(error: unknown): string | undefined {
  return typeof error === 'object' && error !== null && 'code' in error ? String((error as { code?: unknown }).code) : undefined;
}

function verifyPrivateProfileDirectory(profile: string): void {
  let info;
  try {
    info = lstatSync(profile);
  } catch {
    throw new Error('engine credential profile is not resolvable');
  }
  if (!info.isDirectory() || info.isSymbolicLink() || (info.mode & 0o077) !== 0) {
    throw new Error('engine credential profile is not a private real directory');
  }
  if (typeof process.getuid === 'function' && info.uid !== process.getuid()) {
    throw new Error('engine credential profile is not owned by the current user');
  }
}

function writeAllSync(fd: number, data: Buffer): void {
  let offset = 0;
  while (offset < data.length) {
    const count = writeSync(fd, data, offset, data.length - offset, null);
    if (count === 0) throw new Error('engine credential write made no progress');
    offset += count;
  }
}

const credentialLockFile = '.auth.json.refresh.lock';
const credentialLockAttempts = 1200;
const credentialLockBackoffMs = 25;
const credentialLockOwnerLimit = 4096;

export type ProfileAuthLock = { fd: number; path: string; nonce: string };
export type ProfileAuthLockOptions = { attempts?: number; backoffMs?: number; signal?: AbortSignal };

function ownedPrivateLockInfo(info: Stats): boolean {
  if (!info.isFile() || info.isSymbolicLink() || (info.mode & 0o077) !== 0 || info.nlink !== 1) return false;
  return typeof process.getuid !== 'function' || info.uid === process.getuid();
}

type CredentialLockMetadata =
  | { state: 'missing' | 'invalid' }
  | { state: 'present'; pid: number; nonce?: string; identity: FileIdentity };

function readCredentialLockMetadata(lockPath: string): CredentialLockMetadata {
  const file = readPrivateRegularFile(lockPath, credentialLockOwnerLimit);
  if (file === null) return { state: 'invalid' };
  if (file.kind === 'missing') return { state: 'missing' };
  if (!ownedPrivateLockInfo(file.stat)) return { state: 'invalid' };
  let metadata: unknown;
  try {
    metadata = JSON.parse(file.body);
  } catch {
    return { state: 'invalid' };
  }
  if (typeof metadata !== 'object' || metadata === null || Array.isArray(metadata)) return { state: 'invalid' };
  const owner = metadata as Record<string, unknown>;
  const pid = owner.pid;
  if (typeof pid !== 'number' || !Number.isSafeInteger(pid) || pid <= 0) return { state: 'invalid' };
  if ('nonce' in owner && (typeof owner.nonce !== 'string' || !/^[0-9a-f]{8,128}$/.test(owner.nonce))) return { state: 'invalid' };
  return { state: 'present', pid, nonce: typeof owner.nonce === 'string' ? owner.nonce : undefined, identity: file.stat };
}

type CredentialLockOwner =
  | { state: 'missing' | 'invalid' }
  | { state: 'live' | 'dead'; identity: FileIdentity };

function readCredentialLockOwner(lockPath: string): CredentialLockOwner {
  const metadata = readCredentialLockMetadata(lockPath);
  if (metadata.state !== 'present') return { state: metadata.state };
  try {
    process.kill(metadata.pid, 0);
    return { state: 'live', identity: metadata.identity };
  } catch (error) {
    if (errorCode(error) === 'ESRCH') return { state: 'dead', identity: metadata.identity };
    if (errorCode(error) === 'EPERM') return { state: 'live', identity: metadata.identity };
    return { state: 'invalid' };
  }
}

function reclaimDeadCredentialLock(lockPath: string): boolean {
  const owner = readCredentialLockOwner(lockPath);
  if (owner.state === 'missing') return true;
  if (owner.state !== 'dead') return false;
  try {
    const current = lstatSync(lockPath);
    if (!sameFileIdentity(owner.identity, current) || !ownedPrivateLockInfo(current)) return false;
    unlinkSync(lockPath);
    return true;
  } catch (error) {
    return errorCode(error) === 'ENOENT';
  }
}

function sleep(ms: number, signal?: AbortSignal): Promise<void> {
  if (signal === undefined) return new Promise((resolve) => setTimeout(resolve, ms));
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => {
      signal.removeEventListener('abort', abort);
      resolve();
    }, ms);
    const abort = () => {
      clearTimeout(timer);
      signal.removeEventListener('abort', abort);
      reject(signal.reason);
    };
    signal.addEventListener('abort', abort, { once: true });
    if (signal.aborted) abort();
  });
}

// The exclusive-create lock coordinates trusted same-user writer processes;
// it is not a boundary against the user who owns the private profile. Age is
// never enough to reclaim one: only a provably dead owner may be replaced.
async function acquireProfileAuthLock(profile: string, options: ProfileAuthLockOptions = {}): Promise<ProfileAuthLock> {
  if (constants.O_NOFOLLOW === undefined) throw new Error('engine credential writes require no-follow file opens');
  verifyPrivateProfileDirectory(profile);
  const lockPath = join(profile, credentialLockFile);
  const attempts = Math.max(1, options.attempts ?? credentialLockAttempts);
  const backoffMs = Math.max(0, options.backoffMs ?? credentialLockBackoffMs);
  for (let attempt = 0; attempt < attempts; attempt += 1) {
    options.signal?.throwIfAborted();
    let fd: number;
    try {
      fd = openSync(lockPath, constants.O_WRONLY | constants.O_CREAT | constants.O_EXCL | constants.O_NOFOLLOW, 0o600);
    } catch (error) {
      if (errorCode(error) !== 'EEXIST') throw error;
      reclaimDeadCredentialLock(lockPath);
      await sleep(backoffMs, options.signal);
      continue;
    }
    try {
      fchmodSync(fd, 0o600);
      const nonce = randomBytes(16).toString('hex');
      writeAllSync(fd, Buffer.from(`${JSON.stringify({ pid: process.pid, nonce })}\n`, 'utf8'));
      fsyncSync(fd);
      options.signal?.throwIfAborted();
      return { fd, path: lockPath, nonce };
    } catch (error) {
      let opened: FileIdentity | null = null;
      try {
        opened = fstatSync(fd);
      } catch {}
      try {
        closeSync(fd);
      } catch {}
      if (opened !== null) {
        try {
          if (sameFileIdentity(opened, lstatSync(lockPath))) unlinkSync(lockPath);
        } catch {}
      }
      throw error;
    }
  }
  throw new Error('timed out waiting for the shared profile auth lock');
}

function releaseProfileAuthLock(lock: ProfileAuthLock): void {
  try {
    const opened = fstatSync(lock.fd);
    const current = lstatSync(lock.path);
    const metadata = readCredentialLockMetadata(lock.path);
    if (sameFileIdentity(opened, current) && metadata.state === 'present' && sameFileIdentity(opened, metadata.identity) && metadata.pid === process.pid && metadata.nonce === lock.nonce) {
      unlinkSync(lock.path);
    }
  } catch {
  } finally {
    try {
      closeSync(lock.fd);
    } catch {}
  }
}

function verifyProfileAuthLockHeld(lock: ProfileAuthLock): void {
  let opened: FileIdentity | null = null;
  let current: Stats | null = null;
  try {
    opened = fstatSync(lock.fd);
    current = lstatSync(lock.path);
  } catch {
    throw new Error('the shared profile auth lock was lost while credentials were being written');
  }
  const metadata = readCredentialLockMetadata(lock.path);
  if (opened === null || current === null || !sameFileIdentity(opened, current) || !ownedPrivateLockInfo(current) ||
    metadata.state !== 'present' || !sameFileIdentity(opened, metadata.identity) || metadata.pid !== process.pid || metadata.nonce !== lock.nonce) {
    throw new Error('the shared profile auth lock was lost while credentials were being written');
  }
}

// withProfileAuthLock serializes every sidecar-managed read-modify-write of a
// profile's auth.json. The operation may perform asynchronous credential
// work, but callers that interact with users must begin that interaction
// before entering this lock.
export async function withProfileAuthLock<T>(profile: string, operation: (lock: ProfileAuthLock) => Promise<T>, options: ProfileAuthLockOptions = {}): Promise<T> {
  const lock = await acquireProfileAuthLock(profile, options);
  try {
    return await operation(lock);
  } finally {
    releaseProfileAuthLock(lock);
  }
}

function writeCredentialFileAtomically(profile: string, path: string, body: string, lock: ProfileAuthLock, expected: CredentialFileSnapshot): void {
  if (constants.O_NOFOLLOW === undefined) throw new Error('engine credential writes require no-follow file writes');
  verifyPrivateProfileDirectory(profile);
  const data = Buffer.from(body, 'utf8');
  if (data.length > credentialFileLimit) throw new Error('engine credential document exceeds the bounded size');
  const temporary = join(profile, `.auth.json.${process.pid}.${randomBytes(12).toString('hex')}.tmp`);
  let fd: number | undefined;
  let created = false;
  try {
    fd = openSync(temporary, constants.O_WRONLY | constants.O_CREAT | constants.O_EXCL | constants.O_NOFOLLOW, 0o600);
    created = true;
    fchmodSync(fd, 0o600);
    writeAllSync(fd, data);
    fsyncSync(fd);
    closeSync(fd);
    fd = undefined;
    verifyProfileAuthLockHeld(lock);
    if (!sameCredentialFileSnapshot(expected, readCredentialFileSnapshot(path))) {
      throw new Error('engine credential file changed while the shared profile auth lock was held');
    }
    renameSync(temporary, path);
  } catch (error) {
    if (fd !== undefined) {
      try {
        closeSync(fd);
      } catch {}
    }
    if (created) {
      try {
        unlinkSync(temporary);
      } catch {}
    }
    throw error;
  }
}

function sameOAuthRotationFields(a: VerifiedOAuthCredential, b: VerifiedOAuthCredential): boolean {
  return a.access === b.access && a.refresh === b.refresh && a.expires === b.expires;
}

async function persistRotatedOAuthCredential(profile: string, providerId: string, prior: VerifiedOAuthCredential, rotated: VerifiedOAuthCredential, bindingSHA256: string): Promise<void> {
  await withProfileAuthLock(profile, async (lock) => {
    verifyPrivateProfileDirectory(profile);
    const authPath = join(profile, 'auth.json');
    const snapshot = readCredentialFileSnapshot(authPath);
    if (snapshot?.kind !== 'present') throw new Error('refusing to persist OAuth rotation because the engine credential file is not resolvable');
    let document: unknown;
    try {
      document = JSON.parse(snapshot.body);
    } catch {
      throw new Error('refusing to persist OAuth rotation because the engine credential file is not valid JSON');
    }
    if (typeof document !== 'object' || document === null || Array.isArray(document)) {
      throw new Error('refusing to persist OAuth rotation because the engine credential file is not a provider map');
    }
    const providers = document as Record<string, unknown>;
    const current = validateOAuthCredential(providers[providerId]);
    if (current === null || current.accountId !== rotated.accountId || credentialBindingSHA256(current.accountId) !== bindingSHA256) {
      throw new Error('refusing to overwrite a replaced engine credential account');
    }
    if (sameOAuthRotationFields(current, rotated)) return;
    if (!sameOAuthRotationFields(current, prior)) {
      throw new Error('engine credential changed while its OAuth refresh was rotating');
    }
    writeCredentialFileAtomically(profile, authPath, JSON.stringify({ ...providers, [providerId]: { ...rotated } }), lock, snapshot);
  });
}

export type ValidatedExecutionBinding = { error: string | null; credential: VerifiedOAuthCredential | null };

// validateExecutionBinding resolves the admitted execution binding against
// the exact auth.json bytes at dispatch time and returns the validated,
// normalized credential snapshot. The caller must supply that snapshot to the
// bound runtime; returning only a boolean would invite a second, independent
// credential lookup.
export function validateExecutionBinding(profile: string, binding: ExecutionBinding, modelId: string): ValidatedExecutionBinding {
  const fail = (error: string): ValidatedExecutionBinding => ({ error, credential: null });
  if (binding.provider !== 'openai-codex') return fail('the admitted execution provider is not usable by this runtime');
  if (binding.model !== modelId) return fail('the admitted execution model does not match the pinned runtime model');
  const body = readCredentialFile(join(profile, 'auth.json'));
  if (body === null) return fail('the engine credential file is not resolvable');
  let document: unknown;
  try {
    document = JSON.parse(body);
  } catch {
    return fail('the engine credential file is not valid JSON');
  }
  if (typeof document !== 'object' || document === null || Array.isArray(document)) return fail('the engine credential file is not a provider map');
  const credential = validateOAuthCredential((document as Record<string, unknown>)[binding.provider]);
  if (credential === null) return fail('the admitted provider credential is not a resolvable OAuth credential');
  if (credentialBindingSHA256(credential.accountId) !== binding.credential_sha256) {
    return fail('the engine credential does not match the admitted execution binding');
  }
  return { error: null, credential };
}

// executionBindingError is the non-secret refusal view of
// validateExecutionBinding. It remains exported for the narrow protocol tests
// that exercise refusal reasons without constructing a runtime.
export function executionBindingError(profile: string, binding: ExecutionBinding, modelId: string): string | null {
  return validateExecutionBinding(profile, binding, modelId).error;
}

// BoundOAuthCredentialStore is the entire credential universe visible to a
// bound runtime. It starts from the one validated snapshot, never rereads
// auth.json for inference, and persists every validated same-account rotation
// before committing it to memory. Because the openai-codex entry is always
// present or the operation throws, pi-ai's ambient environment fallback is
// never reached for the bound provider.
export class BoundOAuthCredentialStore implements CredentialStore {
  private readonly providerId: string;
  private readonly bindingSHA256: string;
  private readonly profile: string;
  private credential: VerifiedOAuthCredential;
  private chain: Promise<void> = Promise.resolve();

  constructor(providerId: string, credential: VerifiedOAuthCredential, bindingSHA256: string, profile: string) {
    this.providerId = providerId;
    this.bindingSHA256 = bindingSHA256;
    this.profile = profile;
    const verified = validateOAuthCredential(credential);
    if (verified === null || credentialBindingSHA256(verified.accountId) !== bindingSHA256) {
      throw new Error('bound OAuth credential does not match the admitted execution binding');
    }
    this.credential = verified;
  }

  private snapshot(): VerifiedOAuthCredential {
    return { ...this.credential };
  }

  private enqueue<T>(task: () => Promise<T>, options?: AuthOperationOptions): Promise<T> {
    const previous = this.chain;
    const operation = (async () => {
      await previous.catch(() => {});
      options?.signal?.throwIfAborted();
      const result = await task();
      options?.signal?.throwIfAborted();
      return result;
    })();
    this.chain = operation.then(() => undefined, () => undefined);
    return operation;
  }

  async read(providerId: string, options?: AuthOperationOptions): Promise<Credential | undefined> {
    options?.signal?.throwIfAborted();
    if (providerId !== this.providerId) return undefined;
    return this.snapshot();
  }

  async list(options?: AuthOperationOptions): Promise<readonly CredentialInfo[]> {
    options?.signal?.throwIfAborted();
    return [{ providerId: this.providerId, type: 'oauth' }];
  }

  modify(providerId: string, fn: (current: Credential | undefined) => Promise<Credential | undefined>, options?: AuthOperationOptions): Promise<Credential | undefined> {
    if (providerId !== this.providerId) throw new Error('the bound runtime cannot modify an unbound provider credential');
    return this.enqueue(async () => {
      const prior = this.snapshot();
      const next = await fn({ ...prior });
      if (next === undefined) return this.snapshot();
      const verified = validateOAuthCredential(next);
      if (verified === null || credentialBindingSHA256(verified.accountId) !== this.bindingSHA256) {
        throw new Error('OAuth credential refresh left the admitted execution account');
      }
      if (!sameOAuthRotationFields(prior, verified)) {
        await persistRotatedOAuthCredential(this.profile, this.providerId, prior, verified, this.bindingSHA256);
      }
      this.credential = verified;
      return { ...verified };
    }, options);
  }

  async delete(providerId: string, _options?: AuthOperationOptions): Promise<void> {
    throw new Error(`the bound runtime cannot delete the ${providerId} credential`);
  }
}

function validStoredCredentialShape(entry: unknown): entry is Credential {
  if (typeof entry !== 'object' || entry === null || Array.isArray(entry)) return false;
  const credential = entry as Record<string, unknown>;
  if (credential.type === 'api_key') {
    const validKey = credential.key === undefined || typeof credential.key === 'string';
    const validEnv = credential.env === undefined ||
      (typeof credential.env === 'object' &&
        credential.env !== null &&
        !Array.isArray(credential.env) &&
        Object.values(credential.env).every((value) => typeof value === 'string'));
    return validKey && validEnv;
  }
  if (credential.type === 'oauth') {
    return typeof credential.access === 'string' && credential.access.length > 0 &&
      typeof credential.refresh === 'string' && credential.refresh.length > 0 &&
      typeof credential.expires === 'number' && Number.isFinite(credential.expires);
  }
  return false;
}

function parseProfileCredentialDocument(body: string | null): Record<string, Credential> {
  if (body === null) return {};
  let document: unknown;
  try {
    document = JSON.parse(body);
  } catch {
    throw new Error('engine credential file is not valid JSON');
  }
  if (typeof document !== 'object' || document === null || Array.isArray(document)) {
    throw new Error('engine credential file is not a provider map');
  }
  for (const [providerId, credential] of Object.entries(document)) {
    if (!validStoredCredentialShape(credential)) throw new Error(`engine credential file contains an invalid credential for ${providerId}`);
  }
  return document as Record<string, Credential>;
}

function readProfileCredentialDocument(authPath: string): { snapshot: CredentialFileSnapshot; document: Record<string, Credential> } {
  const snapshot = readCredentialFileSnapshot(authPath);
  if (snapshot === null) throw new Error('engine credential file is not resolvable');
  return { snapshot, document: parseProfileCredentialDocument(snapshot.kind === 'missing' ? null : snapshot.body) };
}

function cloneStoredCredential<T extends Credential | undefined>(credential: T): T {
  return credential === undefined ? credential : (structuredClone(credential) as T);
}

// ProfileAuthCredentialStore is the file-backed credential store used by
// sidecar login and unbound runtimes. Unlike pi's default auth storage, every
// mutation is serialized through the same profile auth lock as bound OAuth
// rotation persistence, and the write is a verified private atomic rename.
export class ProfileAuthCredentialStore implements CredentialStore {
  private readonly profile: string;
  private readonly authPath: string;
  private readonly lockOptions: ProfileAuthLockOptions;
  private chain: Promise<void> = Promise.resolve();

  constructor(profile: string, lockOptions: ProfileAuthLockOptions = {}) {
    this.profile = profile;
    this.authPath = join(profile, 'auth.json');
    this.lockOptions = { ...lockOptions };
  }

  private enqueue<T>(task: () => Promise<T>, options?: AuthOperationOptions): Promise<T> {
    const previous = this.chain;
    const operation = (async () => {
      await previous.catch(() => {});
      options?.signal?.throwIfAborted();
      const result = await task();
      options?.signal?.throwIfAborted();
      return result;
    })();
    this.chain = operation.then(() => undefined, () => undefined);
    return operation;
  }

  private readDocument(): { snapshot: CredentialFileSnapshot; document: Record<string, Credential> } {
    verifyPrivateProfileDirectory(this.profile);
    return readProfileCredentialDocument(this.authPath);
  }

  async read(providerId: string, options?: AuthOperationOptions): Promise<Credential | undefined> {
    options?.signal?.throwIfAborted();
    const credential = cloneStoredCredential(this.readDocument().document[providerId]);
    options?.signal?.throwIfAborted();
    return credential;
  }

  async list(options?: AuthOperationOptions): Promise<readonly CredentialInfo[]> {
    options?.signal?.throwIfAborted();
    const entries = Object.entries(this.readDocument().document).map(([providerId, credential]) => ({ providerId, type: credential.type }));
    options?.signal?.throwIfAborted();
    return entries;
  }

  modify(providerId: string, fn: (current: Credential | undefined) => Promise<Credential | undefined>, options?: AuthOperationOptions): Promise<Credential | undefined> {
    return this.enqueue(async () => {
      return withProfileAuthLock(this.profile, async (lock) => {
        const { snapshot, document } = this.readDocument();
        const current = cloneStoredCredential(document[providerId]);
        const next = await fn(cloneStoredCredential(current));
        if (next === undefined) return current;
        if (!validStoredCredentialShape(next)) throw new Error('refusing to write an invalid credential shape');
        writeCredentialFileAtomically(this.profile, this.authPath, JSON.stringify({ ...document, [providerId]: next }, null, 2), lock, snapshot);
        return cloneStoredCredential(next);
      }, { ...this.lockOptions, signal: options?.signal });
    }, options);
  }

  async delete(providerId: string, options?: AuthOperationOptions): Promise<void> {
    await this.enqueue(async () => {
      await withProfileAuthLock(this.profile, async (lock) => {
        const { snapshot, document } = this.readDocument();
        delete document[providerId];
        writeCredentialFileAtomically(this.profile, this.authPath, JSON.stringify(document, null, 2), lock, snapshot);
      }, { ...this.lockOptions, signal: options?.signal });
    }, options);
  }
}

export async function createPolicySession({ profile, cwd, invoke, modelId, sessionManager, boundCredential }: PolicyOptions) {
  let runtimeOptions: Parameters<typeof ModelRuntime.create>[0] = {
    credentials: new ProfileAuthCredentialStore(profile),
    modelsPath: null,
    allowModelNetwork: false,
    refreshOnCreate: false,
  };
  if (boundCredential) {
    // Revalidate the snapshot at the runtime boundary before ModelRuntime is
    // constructed at all. The store below is the only credential source the
    // runtime can see: it never rereads auth.json and cannot fall through to
    // OPENAI_API_KEY or another ambient provider credential.
    const verified = validateOAuthCredential(boundCredential.credential);
    if (verified === null || credentialBindingSHA256(verified.accountId) !== boundCredential.credentialSHA256) {
      throw new Error('validated credential no longer matches the admitted execution binding');
    }
    runtimeOptions = {
      credentials: new BoundOAuthCredentialStore(boundCredential.provider, verified, boundCredential.credentialSHA256, profile),
      modelsPath: null,
      allowModelNetwork: false,
      refreshOnCreate: false,
    };
  }
  const runtime = await ModelRuntime.create(runtimeOptions);
  const model = modelId ? runtime.getModel('openai-codex', modelId) : undefined;
  if (modelId && !model) throw new Error('requested model is not in the pinned catalog');
  const routineID = Type.String({ minLength: 1, maxLength: 128 });
  const routineControl = Type.Object({ routine_id: routineID, target_revision: Type.Integer({ minimum: 1 }) }, { additionalProperties: false });
  const definitions = [
    { name: 'lookup_memory', label: 'Look up Memory', description: 'Read one Memory item in the current space. Omit scope for the backwards-compatible space-first lookup, or pass scope and project_root for an exact scoped row.', parameters: Type.Object({ name: Type.String({ minLength: 1, maxLength: 128 }), scope: Type.Optional(Type.Union([Type.Literal('space'), Type.Literal('project')])), project_root: Type.Optional(Type.String({ maxLength: 4096 })) }, { additionalProperties: false }) },
    { name: 'propose_memory', label: 'Propose Memory', description: 'Propose a revision-bound Memory change for user approval.', parameters: Type.Object({ name: Type.String({ minLength: 1, maxLength: 128 }), content: Type.String({ maxLength: 65536 }), revision: Type.Integer({ minimum: 0 }) }) },
    { name: 'list_routine_connections', label: 'List Routine Connections', description: 'List active provider connections and current standing grants that may be bound to a routine. Credentials are never exposed.', parameters: Type.Object({}, { additionalProperties: false }) },
    { name: 'save_routine_draft', label: 'Save Routine Draft', description: 'Save one immutable typed routine draft without enabling it. Use exact connection, account epoch, target, and standing grant IDs from list_routine_connections.', parameters: Type.Object({ spec: routineSpec }, { additionalProperties: false }) },
    { name: 'preview_routine', label: 'Preview Routine', description: 'Preview future UTC and local fire times for either a saved routine_id or one typed draft spec.', parameters: Type.Object({ routine_id: Type.Optional(routineID), spec: Type.Optional(routineSpec), limit: Type.Optional(Type.Integer({ minimum: 1, maximum: 32 })) }, { additionalProperties: false }) },
    { name: 'inspect_routine', label: 'Inspect Routine', description: 'Inspect one saved routine, its immutable revision, and occurrence, delivery, and run evidence.', parameters: Type.Object({ routine_id: routineID }, { additionalProperties: false }) },
    { name: 'enable_routine', label: 'Enable Routine', description: 'Enable one exact routine revision after the user explicitly approves the previewed draft.', parameters: routineControl },
    { name: 'resume_routine', label: 'Resume Routine', description: 'Resume one exact paused routine revision from the current time without catch-up for the paused interval.', parameters: routineControl },
    { name: 'pause_routine', label: 'Pause Routine', description: 'Pause future admissions for one exact enabled routine revision while retaining active run evidence.', parameters: routineControl },
    { name: 'list_views', label: 'List Views', description: 'List saved result filters and declarative custom views in the current space.', parameters: Type.Object({}, { additionalProperties: false }) },
    { name: 'save_custom_view', label: 'Save Custom View', description: 'Save one bounded declarative custom view at its exact expected revision. The host validates sources, filters, columns, sort keys, limits, and action names.', parameters: Type.Object({ name: Type.String({ minLength: 1, maxLength: 128 }), spec: customViewSpec, expected_revision: Type.Integer({ minimum: 0 }) }, { additionalProperties: false }) },
    { name: 'inspect_view', label: 'Inspect View', description: 'Inspect one saved view declaration, revision, provenance, and allowed actions.', parameters: Type.Object({ name: Type.String({ minLength: 1, maxLength: 128 }) }, { additionalProperties: false }) },
    { name: 'delegate_task', label: 'Delegate Task', description: 'Create or bind one user-visible task, select a worker through the approved routing policy, reserve shared admission, and launch it with the supplied instructions. Use only after explicit user direction.', parameters: Type.Object({ task_id: Type.Optional(Type.Integer({ minimum: 1 })), title: Type.Optional(Type.String({ maxLength: 512 })), prompt: Type.String({ minLength: 1, maxLength: 64 * 1024 }), role: Type.String({ minLength: 1, maxLength: 128 }), cwd: Type.String({ minLength: 1, maxLength: 4096 }), policy_path: Type.String({ minLength: 1, maxLength: 4096 }), coordination: Type.Optional(Type.String({ maxLength: 4096 })), preference: Type.Optional(Type.String({ maxLength: 128 })), repo: Type.Optional(Type.String({ maxLength: 1024 })), operation: Type.Optional(Type.String({ maxLength: 256 })), require: Type.Optional(Type.Array(Type.String({ minLength: 1, maxLength: 128 }), { maxItems: 32 })) }, { additionalProperties: false }) },
  ].map((definition) => ({
    ...definition,
    execute: async (callId: string, params: unknown, signal?: AbortSignal) => {
      const text = await invoke(definition.name, callId, params, signal);
      return { content: [{ type: 'text' as const, text }], details: {} };
    },
  }));
  const { session } = await createAgentSession({
    cwd,
    agentDir: profile,
    modelRuntime: runtime,
    model,
    resourceLoader: emptyResources(),
    settingsManager: SettingsManager.inMemory({ cacheWarming: 'off', compaction: { enabled: false }, retry: { enabled: false, maxRetries: 0, provider: { maxRetries: 0 } } }),
    sessionManager: sessionManager ?? SessionManager.inMemory(cwd),
    tools: allowedTools,
    customTools: definitions,
  });
  const matches = (names: readonly string[]) => JSON.stringify([...names].sort()) === JSON.stringify([...allowedTools].sort());
  if (!matches(session.getActiveToolNames()) || !matches(session.getCallableToolNames())) {
    session.dispose();
    throw new Error('engine tool registry does not match the allowed set');
  }
  const baseline = { role: 'system' as const, content: systemPrompt, timestamp: Date.now() };
  session.sessionManager.appendMessage(baseline);
  session.agent.state.messages = [baseline, ...session.agent.state.messages];
  return session;
}
