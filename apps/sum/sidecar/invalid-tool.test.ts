import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createAssistantMessageEventStream, type AssistantMessage } from '@earendil-works/pi-ai';
import { createPolicySession } from './policy.ts';
import { attachEvents } from './events.ts';

test('approved invalid tool calls are reported before Pi returns their error', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sum-invalid-tool-'));
  const session = await createPolicySession({ profile: root, cwd: root, modelId: 'gpt-6.1-terra', invoke: async () => { throw new Error('invalid tool reached execution'); } });
  const order: string[] = [];
  const invoked = new Set<string>();
  attachEvents(session, () => {}, async (name, id, args) => { invoked.add(id); order.push(`receipt:${name}:${id}:${JSON.stringify(args)}`); return '{"error":"tool is not allowed"}'; }, invoked);
  session.agent.subscribe(async (event) => { if (event.type === 'tool_execution_end') order.push(`end:${event.toolCallId}:${event.isError}`); });
  let count = 0;
  session.agent.streamFunction = (model) => {
    const stream = createAssistantMessageEventStream();
    const toolCall = count++ === 0;
    const message: AssistantMessage = { role: 'assistant', content: toolCall ? [{ type: 'toolCall', id: 'call-invalid', name: 'lookup_memory', arguments: { name: 42 } }] : [{ type: 'text', text: 'The lookup was rejected.' }], api: model.api, provider: model.provider, model: model.id, usage: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, totalTokens: 0, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } }, stopReason: toolCall ? 'toolUse' : 'stop', timestamp: Date.now() };
    queueMicrotask(() => stream.push({ type: 'done', reason: toolCall ? 'toolUse' : 'stop', message }));
    return stream;
  };
  try {
    await session.agent.prompt('Look up my preference.');
    assert.deepEqual(order, ['receipt:lookup_memory:call-invalid:{"name":42}', 'end:call-invalid:true']);
  } finally { session.dispose(); await rm(root, { recursive: true, force: true }); }
});
