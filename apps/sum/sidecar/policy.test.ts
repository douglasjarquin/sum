import assert from 'node:assert/strict';
import { mkdtemp, mkdir, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { createAssistantMessageEventStream, type AssistantMessage } from '@earendil-works/pi-ai';
import type { AgentEvent } from '@earendil-works/pi-agent-core';
import { createPolicySession } from './policy.ts';
import { attachEvents } from './events.ts';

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
