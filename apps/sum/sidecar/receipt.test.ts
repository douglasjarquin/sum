import test from 'node:test';
import assert from 'node:assert/strict';
import { isToolResult } from './events.ts';

test('approved Memory results fit the private tool-response boundary', () => {
  const content = 'Build passed.\n'.repeat(4681);
  const text = JSON.stringify({ id: 1, revision: 1, name: 'build-notes', content, state: 'pending' });
  assert.ok(content.length <= 64 * 1024);
  assert.ok(text.length > 64 * 1024);
  assert.equal(isToolResult({ callId: 'call-1', text }), true);
  assert.equal(isToolResult({ callId: 'call-1', text: 'x'.repeat(512 * 1024 + 1) }), false);
});
