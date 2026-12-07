import test from 'node:test';
import assert from 'node:assert/strict';
import { outcome } from './outcome.ts';

test('approved recovery never treats an earlier completed turn as the new outcome', () => {
  const previous = [{ role: 'user', content: 'Which tests passed?' }, { role: 'assistant', stopReason: 'stop', content: [{ type: 'text', text: 'The unit tests passed.' }] }];
  assert.equal(outcome([...previous, { role: 'user', content: 'Summarize the results.' }], previous.length), 'uncertain');
  assert.equal(outcome([...previous, { role: 'assistant', stopReason: 'aborted', content: [] }], previous.length), 'canceled');
  assert.equal(outcome([...previous, { role: 'assistant', stopReason: 'stop', content: [{ type: 'text', text: 'The tests passed.' }] }], previous.length), 'completed');
});
