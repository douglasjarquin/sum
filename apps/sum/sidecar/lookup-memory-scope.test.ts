import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createAssistantMessageEventStream, type AssistantMessage } from '@earendil-works/pi-ai';
import { createPolicySession } from './policy.ts';

test('approved lookup memory accepts exact scoped project input', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sum-lookup-scope-'));
  const calls: unknown[] = [];
  const session = await createPolicySession({
    profile: root,
    cwd: root,
    modelId: 'gpt-6.1-terra',
    invoke: async (name, id, params) => {
      calls.push({ name, id, params });
      return '{"found":false}';
    },
  });
  let count = 0;
  session.agent.streamFunction = (model) => {
    const stream = createAssistantMessageEventStream();
    const toolCall = count++ === 0;
    const message: AssistantMessage = { role: 'assistant', content: toolCall ? [{ type: 'toolCall', id: 'call-scoped', name: 'lookup_memory', arguments: { name: 'notes', scope: 'project', project_root: '/tmp/repo' } }] : [{ type: 'text', text: 'The project row was not found.' }], api: model.api, provider: model.provider, model: model.id, usage: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, totalTokens: 0, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } }, stopReason: toolCall ? 'toolUse' : 'stop', timestamp: Date.now() };
    queueMicrotask(() => stream.push({ type: 'done', reason: toolCall ? 'toolUse' : 'stop', message }));
    return stream;
  };
  try {
    await session.agent.prompt('Look up project memory.');
    assert.deepEqual(calls, [{ name: 'lookup_memory', id: 'call-scoped', params: { name: 'notes', scope: 'project', project_root: '/tmp/repo' } }]);
  } finally {
    session.dispose();
    await rm(root, { recursive: true, force: true });
  }
});
