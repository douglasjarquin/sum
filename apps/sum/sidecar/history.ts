import type { AgentSession } from '@earendil-works/pi-coding-agent';
import type { Message } from '@earendil-works/pi-ai';

export function restoreHistory(session: AgentSession, history: unknown): void {
  if (history == null) history = [];
  if (!Array.isArray(history) || history.length % 2 !== 0) throw new Error('invalid thread history');
  const model = session.model;
  if (!model) throw new Error('engine model is unavailable');
  const usage = () => ({ input: 0, output: 0, cacheRead: 0, cacheWrite: 0, totalTokens: 0, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } });
  const messages: Message[] = history.map((entry, index): Message => {
    const role = index % 2 === 0 ? 'user' : 'assistant';
    if (entry?.role !== role || typeof entry.text !== 'string' || entry.text.length === 0) throw new Error('invalid thread history');
    const content = [{ type: 'text' as const, text: entry.text }];
    return role === 'user'
      ? { role, content, timestamp: Date.now() }
      : { role, content, api: model.api, provider: model.provider, model: model.id, usage: usage(), stopReason: 'stop', timestamp: Date.now() };
  });
  for (const message of messages) session.sessionManager.appendMessage(message);
  session.agent.state.messages = [...session.agent.state.messages, ...messages];
}
