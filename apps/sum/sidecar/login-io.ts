import { emitKeypressEvents, type Key } from 'node:readline';
import type { AuthEvent, AuthPrompt } from '@earendil-works/pi-ai';

export function readPrompt(prompt: AuthPrompt, input: NodeJS.ReadStream = process.stdin, output: NodeJS.WriteStream = process.stdout): Promise<string> {
  const visible = prompt.type === 'select';
  output.write(`${prompt.message}\n`);
  if (visible) {
    for (const option of prompt.options) output.write(`${option.id}: ${option.label}${option.description ? ` — ${option.description}` : ''}\n`);
  }
  output.write(visible ? 'Enter an option, then press Enter: ' : 'Paste the response, then press Enter: ');
  return new Promise((resolve, reject) => {
    let text = '';
    const wasRaw = Boolean(input.isRaw);
    const restore = () => { input.off('keypress', keypress); prompt.signal?.removeEventListener('abort', abort); input.setRawMode(wasRaw); input.pause(); output.write('\n'); };
    const abort = () => { restore(); reject(new Error('login canceled')); };
    const keypress = (value: string, key: Key) => {
      if (key?.ctrl && key.name === 'c') { abort(); return; }
      if (key?.name === 'return' || key?.name === 'enter') { restore(); resolve(text); text = ''; return; }
      if (key?.name === 'backspace') { if (text.length > 0) { text = text.slice(0, -1); if (visible) output.write('\b \b'); } return; }
      if (value && !key?.ctrl && !key?.meta && (!visible || /^[\x20-\x7e]$/.test(value))) { text += value; if (visible) output.write(value); }
    };
    if (prompt.signal?.aborted) { reject(new Error('login canceled')); return; }
    emitKeypressEvents(input); input.setRawMode(true); input.resume(); input.on('keypress', keypress); prompt.signal?.addEventListener('abort', abort, { once: true });
  });
}

export function notify(event: AuthEvent, output: NodeJS.WriteStream = process.stdout): void {
  if (event.type === 'auth_url') output.write(`Open this sign-in URL:\n${event.url}\n${event.instructions ?? ''}\n`);
  else if (event.type === 'device_code') output.write(`Open ${event.verificationUri} and enter this code: ${event.userCode}\n`);
  else if (event.type === 'info' || event.type === 'progress') output.write(`${event.message}\n`);
}
