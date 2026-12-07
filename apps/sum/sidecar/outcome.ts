type OutcomeMessage = { role: string; stopReason?: string };

export function outcome(messages: OutcomeMessage[], priorCount: number): 'completed' | 'canceled' | 'uncertain' {
  const last = messages.slice(priorCount).findLast((message) => message.role === 'assistant');
  return last?.stopReason === 'stop' ? 'completed' : last?.stopReason === 'aborted' ? 'canceled' : 'uncertain';
}
