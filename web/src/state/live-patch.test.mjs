import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  applyMonitorFrame,
  patchMonitorRow,
  applySummaryFrame,
  applyAlertFrame,
  applyCheckFrame,
  needsAlertRefetch,
  windowRange,
  liftFrameKeys,
} from './live-patch.mjs';

const frame = (over = {}) => ({
  type: 'monitor',
  monitor_id: 'm2',
  status: 'down',
  status_since: '2026-11-27T10:00:00Z',
  latency_ms: 812,
  recent: 'uudg',
  ext: {},
  ...over,
});

test('applyMonitorFrame updates matching row and leaves others', () => {
  const m1 = { id: 'm1', name: 'a', status: 'up' };
  const m2 = { id: 'm2', name: 'b', status: 'up', latency_ms: 20 };
  const out = applyMonitorFrame([m1, m2], frame());
  assert.equal(out[0], m1);
  assert.equal(out[1].status, 'down');
  assert.equal(out[1].latency_ms, 812);
  assert.equal(out[1].status_since, '2026-11-27T10:00:00Z');
  assert.equal(out[1].name, 'b');
  assert.deepEqual(out[1].recent_checks.map(c => c.status), ['up', 'up', 'down', 'degraded']);
  assert.equal(out[1].uptime_pct, 50);
  assert.equal(m2.status, 'up');
});

test('applyMonitorFrame ignores unknown monitor', () => {
  const list = [{ id: 'm1', status: 'up' }];
  assert.equal(applyMonitorFrame(list, frame({ monitor_id: 'nope' })), list);
});

test('applyMonitorFrame ignores frames of other types', () => {
  const list = [{ id: 'm2', status: 'up' }];
  assert.equal(applyMonitorFrame(list, { type: 'alert.fired', monitor_id: 'm2', status: 'down' }), list);
});

test('applyMonitorFrame drops a frame older than the held status_since', () => {
  const list = [{ id: 'm2', status: 'up', status_since: '2026-11-27T11:00:00Z' }];
  assert.equal(applyMonitorFrame(list, frame()), list);
});

test('applyMonitorFrame keeps recent checks when the frame has none', () => {
  const row = { id: 'm2', status: 'up', recent_checks: [{ status: 'up' }], uptime_pct: 100 };
  const out = applyMonitorFrame([row], frame({ recent: '' }));
  assert.equal(out[0].recent_checks, row.recent_checks);
  assert.equal(out[0].uptime_pct, 100);
});

test('patchMonitorRow returns the same row for another monitor', () => {
  const row = { id: 'm1', status: 'up' };
  assert.equal(patchMonitorRow(row, frame()), row);
});

test('applySummaryFrame keeps the counts when the frame has no summary', () => {
  const summary = { total: 4, enabled: 4, up: 4, down: 0, degraded: 0, unknown: 0 };
  assert.equal(applySummaryFrame(summary, frame()), summary);
});

test('applySummaryFrame takes the frame counts and keeps enabled', () => {
  const summary = { total: 4, enabled: 4, up: 4, down: 0, degraded: 0, unknown: 0 };
  const out = applySummaryFrame(summary, frame({ summary: { total: 4, up: 3, down: 1, degraded: 0, unknown: 0 } }));
  assert.deepEqual(out, { total: 4, enabled: 4, up: 3, down: 1, degraded: 0, unknown: 0 });
});

test('applySummaryFrame takes a summary-only frame', () => {
  const summary = { total: 4, enabled: 4, up: 4, down: 0, degraded: 0, unknown: 0 };
  const out = applySummaryFrame(summary, { type: 'monitor', summary: { total: 5, enabled: 3, up: 3, down: 0, degraded: 0, unknown: 0 } });
  assert.deepEqual(out, { total: 5, enabled: 3, up: 3, down: 0, degraded: 0, unknown: 0 });
});

test('a summary-only frame leaves monitor rows alone', () => {
  const rows = [{ id: 'm1', status: 'up' }];
  assert.equal(applyMonitorFrame(rows, { type: 'monitor', summary: { total: 1 } }), rows);
});

test('applyAlertFrame inserts new alert at top', () => {
  const existing = [{ id: 'a1', status: 'firing' }];
  const out = applyAlertFrame(existing, {
    type: 'alert.changed', alert_id: 'a2', monitor_id: 'm1', monitor_name: 'API',
    alert: { id: 'a2', monitor_id: 'm1', status: 'firing', severity: 'critical' },
  });
  assert.deepEqual(out.map(a => a.id), ['a2', 'a1']);
  assert.equal(out[0].monitor_name, 'API');
  assert.equal(out[1], existing[0]);
});

test('applyAlertFrame replaces a known alert and keeps its monitor name', () => {
  const existing = [{ id: 'a1', status: 'firing', monitor_name: 'API' }, { id: 'a2', status: 'firing' }];
  const out = applyAlertFrame(existing, {
    type: 'alert.acknowledged', alert_id: 'a1', alert: { id: 'a1', status: 'acknowledged' },
  });
  assert.deepEqual(out.map(a => a.id), ['a1', 'a2']);
  assert.equal(out[0].status, 'acknowledged');
  assert.equal(out[0].monitor_name, 'API');
});

test('applyAlertFrame patches the status of a known alert without an alert object', () => {
  const existing = [{ id: 'a1', status: 'firing' }];
  const out = applyAlertFrame(existing, { type: 'alert.changed', alert_id: 'a1', status: 'resolved' });
  assert.equal(out[0].status, 'resolved');
});

test('applyAlertFrame leaves the list alone for frames it cannot place', () => {
  const existing = [{ id: 'a1', status: 'firing' }];
  assert.equal(applyAlertFrame(existing, { type: 'alert.fired', monitor_id: 'm1', status: 'down' }), existing);
  assert.equal(applyAlertFrame(existing, frame()), existing);
});

test('needsAlertRefetch is true only for alert frames without an alert object', () => {
  assert.equal(needsAlertRefetch({ type: 'alert.fired', monitor_id: 'm1' }), true);
  assert.equal(needsAlertRefetch({ type: 'alert.changed', alert: { id: 'a1' } }), false);
  assert.equal(needsAlertRefetch(frame()), false);
  assert.equal(needsAlertRefetch(null), false);
});

test('applyCheckFrame prepends a check for the monitor and keeps the page size', () => {
  const checks = [{ id: 'c2' }, { id: 'c1' }];
  const out = applyCheckFrame(checks, { type: 'check', monitor_id: 'm1', check: { id: 'c3', status: 'up' } }, { monitorId: 'm1', limit: 2 });
  assert.deepEqual(out.map(c => c.id), ['c3', 'c2']);
});

test('applyCheckFrame ignores other monitors, duplicates and filtered statuses', () => {
  const checks = [{ id: 'c1', status: 'up' }];
  const opts = { monitorId: 'm1', limit: 50 };
  assert.equal(applyCheckFrame(checks, { type: 'check', monitor_id: 'm9', check: { id: 'c2' } }, opts), checks);
  assert.equal(applyCheckFrame(checks, { type: 'check', monitor_id: 'm1', check: { id: 'c1' } }, opts), checks);
  assert.equal(applyCheckFrame(checks, { type: 'check', monitor_id: 'm1', check: { id: 'c2', status: 'up' } }, { ...opts, status: 'down' }), checks);
});

test('windowRange(0,48,480,10000,20)', () => {
  assert.deepEqual(windowRange(0, 48, 480, 10000, 20), { start: 0, end: 30 });
});

test('windowRange scrolled into the middle adds overscan on both sides', () => {
  assert.deepEqual(windowRange(4800, 48, 480, 10000, 20), { start: 80, end: 130 });
});

test('windowRange clamps to the list', () => {
  assert.deepEqual(windowRange(0, 48, 480, 5, 20), { start: 0, end: 5 });
  assert.deepEqual(windowRange(-200, 48, 480, 100, 20), { start: 0, end: 30 });
  assert.deepEqual(windowRange(1e9, 48, 480, 100, 20), { start: 80, end: 100 });
  assert.deepEqual(windowRange(0, 48, 480, 0, 20), { start: 0, end: 0 });
});

test('patchMonitorRow keeps the latest frame extension values', () => {
  const row = { id: 'm2', status: 'up', ext: { stale: true } };
  const out = patchMonitorRow(row, frame({ ext: { sample: ['a'] } }));
  assert.deepEqual(out.ext, { sample: ['a'] });
  const untouched = patchMonitorRow({ id: 'm2', status: 'up' }, frame({ ext: undefined }));
  assert.equal('ext' in untouched, false);
});

test('patchMonitorRow lifts only registered extension keys onto the row', () => {
  liftFrameKeys(['flag']);
  const row = { id: 'm2', status: 'up', sample: ['old'], flag: true };
  const out = patchMonitorRow(row, frame({ ext: { sample: ['a'], flag: false } }));
  assert.deepEqual(out.sample, ['old']);
  assert.equal(out.flag, false);
  assert.deepEqual(out.ext, { sample: ['a'], flag: false });
  assert.equal('flag' in patchMonitorRow({ id: 'm2' }, frame({ ext: { sample: [] } })), false);
});
