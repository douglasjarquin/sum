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

const allowed = ['lookup_memory', 'propose_memory'];
const systemPrompt = 'Use only the provided application tools.';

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

export async function createPolicySession({ profile, cwd, invoke, modelId }: PolicyOptions) {
  const runtime = await ModelRuntime.create({
    authPath: join(profile, 'auth.json'),
    modelsPath: null,
    allowModelNetwork: false,
    refreshOnCreate: false,
  });
  const model = modelId ? runtime.getModel('openai-codex', modelId) : undefined;
  if (modelId && !model) throw new Error('requested model is not in the pinned catalog');
  const definitions = [
    { name: 'lookup_memory', label: 'Look up Memory', description: 'Read one Memory item in the current space.', parameters: Type.Object({ name: Type.String({ minLength: 1, maxLength: 128 }) }) },
    { name: 'propose_memory', label: 'Propose Memory', description: 'Propose a revision-bound Memory change for user approval.', parameters: Type.Object({ name: Type.String({ minLength: 1, maxLength: 128 }), content: Type.String({ maxLength: 65536 }), revision: Type.Integer({ minimum: 0 }) }) },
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
    tools: allowed,
    customTools: definitions,
  });
  const matches = (names: readonly string[]) => JSON.stringify([...names].sort()) === JSON.stringify([...allowed].sort());
  if (!matches(session.getActiveToolNames()) || !matches(session.getCallableToolNames())) {
    session.dispose();
    throw new Error('engine tool registry does not match the allowed set');
  }
  const baseline = { role: 'system' as const, content: systemPrompt, timestamp: Date.now() };
  session.sessionManager.appendMessage(baseline);
  session.agent.state.messages = [baseline, ...session.agent.state.messages];
  return session;
}
