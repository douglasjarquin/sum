import { isAbsolute, join } from 'node:path';
import { emitKeypressEvents, type Key } from 'node:readline';
import type { AuthPrompt } from '@earendil-works/pi-ai';
import { ModelRuntime } from '@earendil-works/pi-coding-agent';

process.umask(0o077);
const profile = process.env.SUM_PI_PROFILE;
if (!profile || !isAbsolute(profile) || !process.stdin.isTTY) throw new Error('login requires an isolated profile and an interactive terminal');

function readHidden(prompt: AuthPrompt): Promise<string> {
  process.stdout.write(`${prompt.message}\nPaste the response, then press Enter: `);
  return new Promise((resolve, reject) => {
    let text = '';
    const input = process.stdin;
    const wasRaw = Boolean(input.isRaw);
    const restore = () => { input.off('keypress', keypress); prompt.signal?.removeEventListener('abort', abort); input.setRawMode(wasRaw); input.pause(); process.stdout.write('\n'); };
    const abort = () => { restore(); reject(new Error('login canceled')); };
    const keypress = (value: string, key: Key) => {
      if (key?.ctrl && key.name === 'c') { abort(); return; }
      if (key?.name === 'return' || key?.name === 'enter') { restore(); resolve(text); text = ''; return; }
      if (key?.name === 'backspace') { text = text.slice(0, -1); return; }
      if (value && !key?.ctrl && !key?.meta) text += value;
    };
    if (prompt.signal?.aborted) { reject(new Error('login canceled')); return; }
    emitKeypressEvents(input); input.setRawMode(true); input.resume(); input.on('keypress', keypress); prompt.signal?.addEventListener('abort', abort, { once: true });
  });
}

const runtime = await ModelRuntime.create({ authPath: join(profile, 'auth.json'), modelsPath: null, allowModelNetwork: false, refreshOnCreate: false });
try {
  await runtime.login('openai-codex', 'oauth', {
    prompt: readHidden,
    notify: (event) => {
      if (event.type === 'auth_url') process.stdout.write(`Open this sign-in URL:\n${event.url}\n${event.instructions ?? ''}\n`);
      else if (event.type === 'info' || event.type === 'progress') process.stdout.write(`${event.message}\n`);
    },
  });
  process.stdout.write('Sign-in saved in the isolated Pi profile.\n');
} catch {
  process.stderr.write('Pi sign-in did not complete.\n');
  process.exitCode = 1;
}
