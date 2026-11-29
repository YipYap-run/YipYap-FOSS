import { test } from 'node:test';
import assert from 'node:assert/strict';
import { monitorPickerOptions, monitorIdsToName } from './maintenance-monitors.mjs';

test('picker options start with All monitors and list the search results', () => {
  const options = monitorPickerOptions([{ id: 'm1', name: 'API' }, { id: 'm2', name: '' }], '', {});
  assert.deepEqual(options, [
    { value: '', label: 'All monitors' },
    { value: 'm1', label: 'API' },
    { value: 'm2', label: 'm2' },
  ]);
});

test('picker options keep a chosen monitor that is not in the results', () => {
  assert.deepEqual(monitorPickerOptions([], 'm9', { m9: 'DB' })[1], { value: 'm9', label: 'DB' });
  assert.deepEqual(monitorPickerOptions([], 'm9', { m9: null })[1], { value: 'm9', label: 'Deleted monitor' });
  assert.deepEqual(monitorPickerOptions([], 'm9', {})[1], { value: 'm9', label: 'Current monitor' });
});

test('picker options do not repeat a chosen monitor that is in the results', () => {
  assert.equal(monitorPickerOptions([{ id: 'm1', name: 'API' }], 'm1', {}).length, 2);
});

test('monitorIdsToName lists each unnamed window monitor once', () => {
  const windows = [{ monitor_id: 'm1' }, { monitor_id: '' }, { monitor_id: 'm2' }, { monitor_id: 'm1' }, { monitor_id: 'm3' }];
  assert.deepEqual(monitorIdsToName(windows, { m2: 'Web', m3: null }), ['m1']);
});
