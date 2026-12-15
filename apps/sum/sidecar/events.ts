import type { AgentSession } from '@earendil-works/pi-coding-agent';
import { allowedTools, type Invoke } from './policy.ts';

export function isToolResult(value: { callId?: unknown; text?: unknown }): value is { callId: string; text: string } {
  return typeof value.callId === 'string' && typeof value.text === 'string' && value.text.length <= 512 * 1024;
}

export function attachEvents(session: AgentSession, send: (message: unknown) => void, invoke: Invoke, invoked: Set<string>): void {
  const started = new Map<string, { name: string; args: unknown }>();
  const seen = new Set<string>();
  session.agent.subscribe(async (event, signal) => {
    if (event.type === 'tool_execution_start') {
      if (seen.has(event.toolCallId)) throw new Error('duplicate tool call identity');
      seen.add(event.toolCallId);
      started.set(event.toolCallId, { name: event.toolName, args: event.args });
      if (!(allowedTools as readonly string[]).includes(event.toolName)) {
        try { await invoke(event.toolName, event.toolCallId, event.args ?? null, signal); } catch (err) { if (!signal?.aborted) throw err; }
      }
    }
    if (event.type === 'tool_execution_end') {
      const call = started.get(event.toolCallId);
      if (event.isError && call && !invoked.has(event.toolCallId)) {
        try { await invoke(call.name, event.toolCallId, call.args ?? null, signal); } catch (err) { if (!signal?.aborted) throw err; }
      }
      started.delete(event.toolCallId);
    }
    if (event.type === 'message_update' && event.assistantMessageEvent.type === 'text_delta') {
      send({ type: 'delta', text: event.assistantMessageEvent.delta });
    }
  });
}
