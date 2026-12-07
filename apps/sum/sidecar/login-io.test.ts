import assert from 'node:assert/strict';
import { PassThrough, Writable } from 'node:stream';
import test from 'node:test';
import { notify, readPrompt } from './login-io.ts';

function terminal() {
  const input = new PassThrough() as PassThrough & { isRaw: boolean; setRawMode(value: boolean): void };
  input.isRaw = false;
  input.setRawMode = (value) => { input.isRaw = value; };
  let text = '';
  const output = new Writable({ write(chunk, _encoding, callback) { text += chunk.toString(); callback(); } });
  return { input, output, read: () => text };
}

test('approved engine login displays the available methods and typed selection', async () => {
  const term = terminal();
  const answer = readPrompt({ type: 'select', message: 'Select OpenAI Codex login method:', options: [
    { id: 'browser', label: 'Browser login (default)' }, { id: 'device_code', label: 'Device code login (headless)' },
  ] }, term.input as unknown as NodeJS.ReadStream, term.output as NodeJS.WriteStream);
  term.input.write('device_code\r');
  assert.equal(await answer, 'device_code');
  assert.match(term.read(), /browser: Browser login \(default\)/);
  assert.match(term.read(), /device_code: Device code login \(headless\)/);
  assert.match(term.read(), /Enter an option, then press Enter: device_code/);
  assert.equal(term.input.isRaw, false);
});

test('approved engine login keeps pasted authorization responses hidden', async () => {
  let seed = 431;
  for (const type of ['manual_code', 'secret', 'text'] as const) {
    for (let i = 0; i < 50; i++) {
      seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
      const response = `Z${seed.toString(16).padStart(8, '0')}`;
      const term = terminal();
      const answer = readPrompt({ type, message: 'Paste the authorization response:' }, term.input as unknown as NodeJS.ReadStream, term.output as NodeJS.WriteStream);
      term.input.write(`${response}\r`);
      assert.equal(await answer, response);
      assert.equal(term.read().includes(response), false);
      assert.equal(term.input.isRaw, false);
    }
  }
});

test('approved engine login restores the terminal when the callback cancels a prompt', async () => {
  const term = terminal();
  const controller = new AbortController();
  const answer = readPrompt({ type: 'manual_code', message: 'Paste the authorization response:', signal: controller.signal }, term.input as unknown as NodeJS.ReadStream, term.output as NodeJS.WriteStream);
  controller.abort();
  await assert.rejects(answer, /login canceled/);
  assert.equal(term.input.isRaw, false);
});

test('approved engine login displays device authorization instructions', () => {
  const term = terminal();
  notify({ type: 'device_code', verificationUri: 'https://auth.openai.com/codex/device', userCode: 'ABCD-EFGH' }, term.output as NodeJS.WriteStream);
  assert.equal(term.read(), 'Open https://auth.openai.com/codex/device and enter this code: ABCD-EFGH\n');
});
