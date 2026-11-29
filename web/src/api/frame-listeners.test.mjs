import test from 'node:test';
import assert from 'node:assert/strict';
import { createFrameListeners } from './frame-listeners.mjs';

test('a throwing listener is reported and does not stop the others', () => {
  const errors = [];
  const frames = createFrameListeners((err) => errors.push(err.message));
  const seen = [];
  frames.add(() => { throw new Error('patch failed'); });
  frames.add((frame) => seen.push(frame.type));
  frames.emit({ type: 'monitor' });
  assert.deepEqual(errors, ['patch failed']);
  assert.deepEqual(seen, ['monitor']);
});

test('a removed listener no longer receives frames', () => {
  const frames = createFrameListeners(() => {});
  const seen = [];
  const remove = frames.add((frame) => seen.push(frame.type));
  remove();
  frames.emit({ type: 'monitor' });
  assert.deepEqual(seen, []);
});
