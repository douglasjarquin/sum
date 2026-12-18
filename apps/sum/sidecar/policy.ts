import { createHash } from 'node:crypto';
import { closeSync, fstatSync, openSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import {
  createAgentSession,
  createExtensionRuntime,
  ModelRuntime,
  SessionManager,
  SettingsManager,
} from '@earendil-works/pi-coding-agent';
import { Type } from 'typebox';

export type Invoke = (name: string, callId: string, params: unknown, signal?: AbortSignal) => Promise<string>;
type PolicyOptions = { profile: string; cwd: string; invoke: Invoke; modelId?: string };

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

// readCredentialFile reads at most credentialFileLimit bytes from a verified
// regular file descriptor. The verification is synchronous so a start request
// is always decided atomically: no second turn can interleave with the check.
function readCredentialFile(path: string): string | null {
  let fd: number;
  try {
    fd = openSync(path, 'r');
  } catch {
    return null;
  }
  try {
    const stat = fstatSync(fd);
    if (!stat.isFile() || stat.size > credentialFileLimit) return null;
    const body = readFileSync(fd, 'utf8');
    if (body.length > credentialFileLimit) return null;
    return body;
  } catch {
    return null;
  } finally {
    closeSync(fd);
  }
}

// executionBindingError verifies the admitted execution binding against the
// exact auth.json credential this sidecar will use for inference, at the
// moment of dispatch. It returns null when the binding is satisfied and a
// non-secret refusal reason otherwise. Every failure — missing, unreadable,
// malformed, or replaced credential — refuses closed before any model call.
export function executionBindingError(profile: string, binding: ExecutionBinding, modelId: string): string | null {
  if (binding.provider !== 'openai-codex') return 'the admitted execution provider is not usable by this runtime';
  if (binding.model !== modelId) return 'the admitted execution model does not match the pinned runtime model';
  const body = readCredentialFile(join(profile, 'auth.json'));
  if (body === null) return 'the engine credential file is not resolvable';
  let document: unknown;
  try {
    document = JSON.parse(body);
  } catch {
    return 'the engine credential file is not valid JSON';
  }
  if (typeof document !== 'object' || document === null || Array.isArray(document)) return 'the engine credential file is not a provider map';
  const entry = (document as Record<string, unknown>)[binding.provider];
  if (typeof entry !== 'object' || entry === null || Array.isArray(entry)) return 'the admitted provider credential is not resolvable';
  const credential = entry as Record<string, unknown>;
  if (credential.type !== 'oauth' || typeof credential.accountId !== 'string' || credential.accountId.length === 0) {
    return 'the admitted provider credential does not carry its account claim';
  }
  if (credentialBindingSHA256(credential.accountId) !== binding.credential_sha256) {
    return 'the engine credential does not match the admitted execution binding';
  }
  return null;
}

export async function createPolicySession({ profile, cwd, invoke, modelId }: PolicyOptions) {
  const runtime = await ModelRuntime.create({
    authPath: join(profile, 'auth.json'),
    modelsPath: null,
    allowModelNetwork: false,
    refreshOnCreate: false,
  });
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
    sessionManager: SessionManager.inMemory(cwd),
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
