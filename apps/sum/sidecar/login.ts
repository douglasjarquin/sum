import { isAbsolute, join } from 'node:path';
import { ModelRuntime } from '@earendil-works/pi-coding-agent';
import { notify, readPrompt } from './login-io.ts';

process.umask(0o077);
const profile = process.env.SUM_PI_PROFILE;
if (!profile || !isAbsolute(profile) || !process.stdin.isTTY) throw new Error('login requires an isolated profile and an interactive terminal');

const runtime = await ModelRuntime.create({ authPath: join(profile, 'auth.json'), modelsPath: null, allowModelNetwork: false, refreshOnCreate: false });
try {
  await runtime.login('openai-codex', 'oauth', { prompt: readPrompt, notify });
  process.stdout.write('Sign-in saved in the isolated Pi profile.\n');
} catch {
  process.stderr.write('Pi sign-in did not complete.\n');
  process.exitCode = 1;
}
