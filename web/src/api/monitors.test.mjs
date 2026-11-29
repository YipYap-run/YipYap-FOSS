import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fetchMonitorPage, fetchMonitorSummary, monitorListQuery, fetchMonitorLabelTags, fetchMonitorNames } from './monitors.mjs';

function fakeRequest(body, headers = {}) {
  const calls = [];
  const request = async (path) => {
    calls.push(path);
    return { body, headers: new Headers(headers) };
  };
  return { request, calls };
}

function queryOf(path) {
  const [route, search] = path.split('?');
  return { route, params: new URLSearchParams(search) };
}

test('fetchMonitorPage passes filters as query params', async () => {
  const { request, calls } = fakeRequest([]);
  await fetchMonitorPage({ cursor: 'abc', q: 'api', type: 'http', status: 'down', group_id: 'g1', service_id: 's1' }, request);
  const { route, params } = queryOf(calls[0]);
  assert.equal(route, '/monitors');
  assert.equal(params.get('limit'), '100');
  assert.equal(params.get('cursor'), 'abc');
  assert.equal(params.get('q'), 'api');
  assert.equal(params.get('type'), 'http');
  assert.equal(params.get('status'), 'down');
  assert.equal(params.get('group_id'), 'g1');
  assert.equal(params.get('service_id'), 's1');
});

test('fetchMonitorPage leaves out empty filters', async () => {
  const { request, calls } = fakeRequest([]);
  await fetchMonitorPage({ limit: 20, q: '  ', type: '', cursor: null }, request);
  assert.equal(calls[0], '/monitors?limit=20');
});

test('fetchMonitorPage trims the search text', () => {
  assert.equal(monitorListQuery({ q: '  web  ' }), 'limit=100&q=web');
});

test('fetchMonitorPage returns nextCursor from header', async () => {
  const rows = [{ id: 'm1' }, { id: 'm2' }];
  const { request } = fakeRequest(rows, { 'X-Next-Cursor': 'next-1' });
  const page = await fetchMonitorPage({}, request);
  assert.deepEqual(page.monitors, rows);
  assert.equal(page.nextCursor, 'next-1');
});

test('fetchMonitorPage returns null nextCursor when header absent', async () => {
  const { request } = fakeRequest([{ id: 'm1' }]);
  const page = await fetchMonitorPage({}, request);
  assert.equal(page.nextCursor, null);
});

test('fetchMonitorPage treats a null body as an empty page', async () => {
  const { request } = fakeRequest(null);
  const page = await fetchMonitorPage({}, request);
  assert.deepEqual(page.monitors, []);
  assert.equal(page.nextCursor, null);
});

test('fetchMonitorSummary reads the summary route', async () => {
  const summary = { total: 3, enabled: 2, up: 1, down: 1, degraded: 0, unknown: 0 };
  const { request, calls } = fakeRequest(summary);
  assert.deepEqual(await fetchMonitorSummary(request), summary);
  assert.equal(calls[0], '/monitors/summary');
});

test('fetchMonitorPage sends each tag filter as a label param', async () => {
  const { request, calls } = fakeRequest([]);
  await fetchMonitorPage({ labels: ['env:prod', '', 'critical'], group_id: 'none' }, request);
  const { params } = queryOf(calls[0]);
  assert.deepEqual(params.getAll('label'), ['env:prod', 'critical']);
  assert.equal(params.get('group_id'), 'none');
});

test('fetchMonitorLabelTags formats key and value pairs as filter tags', async () => {
  const { request, calls } = fakeRequest([{ key: 'critical', value: '' }, { key: 'env', value: 'prod' }]);
  assert.deepEqual(await fetchMonitorLabelTags(request), ['critical', 'env:prod']);
  assert.equal(calls[0], '/monitors/labels');
});

test('fetchMonitorLabelTags tolerates a non-list body', async () => {
  const { request } = fakeRequest(null);
  assert.deepEqual(await fetchMonitorLabelTags(request), []);
});

test('fetchMonitorNames batches ids by one hundred and skips the empty case', async () => {
  const calls = [];
  const request = async (path) => {
    calls.push(path);
    const ids = new URLSearchParams(path.split('?')[1]).getAll('id');
    return { body: ids.map(id => ({ id, name: `n-${id}` })), headers: new Headers() };
  };
  assert.deepEqual(await fetchMonitorNames([], request), {});
  assert.equal(calls.length, 0);
  const ids = Array.from({ length: 150 }, (_, i) => `m${i}`);
  const names = await fetchMonitorNames([...ids, 'm0', ''], request);
  assert.equal(calls.length, 2);
  assert.equal(new URLSearchParams(calls[0].split('?')[1]).getAll('id').length, 100);
  assert.equal(calls[0].split('?')[0], '/monitors/names');
  assert.equal(Object.keys(names).length, 150);
  assert.equal(names.m149, 'n-m149');
});
