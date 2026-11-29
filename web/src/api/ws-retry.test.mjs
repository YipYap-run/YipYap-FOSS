import { test } from 'node:test';
import assert from 'node:assert/strict';
import { rateLimitedWatch, DEFAULT_WATCH_RETRY_MS } from './ws-retry.mjs';

test('rateLimitedWatch reads the monitor and the server delay', () => {
  assert.deepEqual(rateLimitedWatch({ type: 'error', code: 'rate_limited', id: 'm1', retry_after: 4 }), { id: 'm1', delayMs: 4000 });
});

test('rateLimitedWatch falls back to the default delay', () => {
  assert.equal(DEFAULT_WATCH_RETRY_MS, 6000);
  assert.deepEqual(rateLimitedWatch({ type: 'error', code: 'rate_limited', id: 'm1' }), { id: 'm1', delayMs: 6000 });
  assert.deepEqual(rateLimitedWatch({ type: 'error', code: 'rate_limited', id: 'm1', retry_after: -3 }), { id: 'm1', delayMs: 6000 });
});

test('rateLimitedWatch ignores other frames', () => {
  assert.equal(rateLimitedWatch({ type: 'error', code: 'monitor_not_found', id: 'm1' }), null);
  assert.equal(rateLimitedWatch({ type: 'error', code: 'rate_limited' }), null);
  assert.equal(rateLimitedWatch({ type: 'monitor', monitor_id: 'm1' }), null);
  assert.equal(rateLimitedWatch(null), null);
});
