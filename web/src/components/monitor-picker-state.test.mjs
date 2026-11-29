import { test } from 'node:test';
import assert from 'node:assert/strict';
import { pickerOptions, namesFromLookup, mergeNames, unnamedIds, nameOf } from './monitor-picker-state.mjs';

const results = [{ id: 'm1', name: 'API' }, { id: 'm2', name: '' }, { id: 'm3', name: 'DB' }];

test('pickerOptions lists results under an optional empty choice', () => {
  assert.deepEqual(pickerOptions({ results, value: '', names: {}, emptyLabel: 'Select monitor...' }), [
    { value: '', label: 'Select monitor...' },
    { value: 'm1', label: 'API' },
    { value: 'm2', label: 'm2' },
    { value: 'm3', label: 'DB' },
  ]);
  assert.equal(pickerOptions({ results, value: '', names: {} }).length, 3);
});

test('pickerOptions keeps the chosen monitor when the search does not return it', () => {
  const named = pickerOptions({ results: [], value: 'm9', names: { m9: 'Queue' } });
  assert.deepEqual(named, [{ value: 'm9', label: 'Queue' }]);
  assert.equal(pickerOptions({ results: [], value: 'm9', names: { m9: null } })[0].label, 'Deleted monitor');
  assert.equal(pickerOptions({ results: [], value: 'm9', names: {} })[0].label, 'Current monitor');
  assert.equal(pickerOptions({ results, value: 'm1', names: {} }).length, 3);
});

test('pickerOptions leaves out excluded monitors', () => {
  const values = pickerOptions({ results, value: '', names: {}, exclude: ['m1', 'm3'] }).map(o => o.value);
  assert.deepEqual(values, ['m2']);
});

test('namesFromLookup marks ids the lookup did not return as deleted', () => {
  assert.deepEqual(namesFromLookup(['m1', 'm2'], { m1: 'API' }), { m1: 'API', m2: null });
});

test('mergeNames remembers result names without dropping known ones', () => {
  const prev = { m9: 'Queue' };
  assert.deepEqual(mergeNames(prev, [{ id: 'm1', name: 'API' }, { id: 'm2', name: '' }]), { m9: 'Queue', m1: 'API', m2: 'm2' });
  assert.equal(mergeNames(prev, []), prev);
});

test('unnamedIds lists each unknown id once', () => {
  assert.deepEqual(unnamedIds(['m1', '', 'm2', 'm1', 'm3'], { m2: 'Web', m3: null }), ['m1']);
});

test('nameOf falls back for unknown and deleted monitors', () => {
  assert.equal(nameOf({ m1: 'API' }, 'm1'), 'API');
  assert.equal(nameOf({ m1: null }, 'm1'), 'Deleted monitor');
  assert.equal(nameOf({}, 'abcdef123456'), 'Monitor abcdef12');
});
