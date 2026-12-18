import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createAssistantMessageEventStream, getCurrentTools, type AssistantMessage, type Message } from '@earendil-works/pi-ai';
import { createPolicySession } from './policy.ts';
import { restoreHistory } from './history.ts';

test('approved Thread context reaches the real Pi runner before the next prompt', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sum-history-'));
  const session = await createPolicySession({ profile: root, cwd: root, modelId: 'gpt-6.1-terra', invoke: async () => { throw new Error('unexpected tool'); } });
  try {
    restoreHistory(session, [{ role: 'user', text: 'Which tests passed?' }, { role: 'assistant', text: 'The unit tests passed.' }]);
    let observed: Message[] = [];
    session.agent.streamFunction = (model, context) => {
      observed = context.messages.slice();
      const stream = createAssistantMessageEventStream();
      const message: AssistantMessage = { role: 'assistant', content: [{ type: 'text', text: 'I will summarize them.' }], api: model.api, provider: model.provider, model: model.id, usage: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, totalTokens: 0, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } }, stopReason: 'stop', timestamp: Date.now() };
      queueMicrotask(() => stream.push({ type: 'done', reason: 'stop', message }));
      return stream;
    };
    await session.agent.prompt('Summarize those results.');
    const baseline = observed.find((message) => message.role === 'system');
    assert.ok(typeof baseline?.content === 'string' && baseline.content.includes('Use only the provided application tools.'));
    assert.deepEqual(getCurrentTools(observed).map((tool) => tool.name).sort(), ['delegate_task', 'enable_routine', 'inspect_routine', 'inspect_view', 'list_routine_connections', 'list_views', 'lookup_memory', 'pause_routine', 'preview_routine', 'propose_memory', 'resume_routine', 'save_custom_view', 'save_routine_draft']);
    assert.deepEqual(observed.filter((message) => message.role === 'user' || message.role === 'assistant').map((message) => ({ role: message.role, text: typeof message.content === 'string' ? message.content : 'text' in message.content[0] ? message.content[0].text : '' })), [{ role: 'user', text: 'Which tests passed?' }, { role: 'assistant', text: 'The unit tests passed.' }, { role: 'user', text: 'Summarize those results.' }]);
    assert.throws(() => restoreHistory(session, [{ role: 'assistant', text: 'Invalid' }]), /invalid thread history/);
  } finally { session.dispose(); await rm(root, { recursive: true, force: true }); }
});
