import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fetchAlertPage, ALERT_PAGE_SIZE, refreshAlertWindow } from './alerts.mjs';

function fakeRequest(body, headers = {}) {
  const calls = [];
  const request = async (path) => {
    calls.push(path);
    return { body, headers: new Headers(headers) };
  };
  return { request, calls };
}

test('fetchAlertPage asks for one status page and reads the next cursor', async () => {
  const { request, calls } = fakeRequest([{ id: 'a1' }], { 'X-Next-Cursor': 'next-1' });
  const page = await fetchAlertPage({ status: 'resolved' }, request);
  const [route, search] = calls[0].split('?');
  const params = new URLSearchParams(search);
  assert.equal(route, '/alerts');
  assert.equal(params.get('status'), 'resolved');
  assert.equal(params.get('limit'), String(ALERT_PAGE_SIZE));
  assert.equal(params.has('cursor'), false);
  assert.deepEqual(page, { alerts: [{ id: 'a1' }], nextCursor: 'next-1' });
});

test('fetchAlertPage passes the cursor and ends without a header', async () => {
  const { request, calls } = fakeRequest({ alerts: [{ id: 'a2' }] });
  const page = await fetchAlertPage({ status: 'resolved', cursor: 'c 1' }, request);
  assert.equal(new URLSearchParams(calls[0].split('?')[1]).get('cursor'), 'c 1');
  assert.deepEqual(page, { alerts: [{ id: 'a2' }], nextCursor: null });
});

const at = (id, minute) => ({ id, started_at: `2026-11-27T10:${String(minute).padStart(2, '0')}:00Z` });

test('refreshAlertWindow keeps the older pages the user already loaded', () => {
  const held = [at('a5', 50), at('a4', 40), at('a3', 30), at('a2', 20), at('a1', 10)];
  const page = { alerts: [at('a6', 55), at('a5', 50)], nextCursor: 'c-fresh' };
  const out = refreshAlertWindow(held, 'c-held', page);
  assert.deepEqual(out.alerts.map(a => a.id), ['a6', 'a5', 'a4', 'a3', 'a2', 'a1']);
  assert.equal(out.nextCursor, 'c-held');
});

test('refreshAlertWindow drops rows inside the fresh window that left the tab', () => {
  const held = [at('a5', 50), at('a4', 40), at('a3', 30), at('a2', 20)];
  const page = { alerts: [at('a5', 50), at('a3', 30)], nextCursor: 'c-fresh' };
  assert.deepEqual(refreshAlertWindow(held, 'c-held', page).alerts.map(a => a.id), ['a5', 'a3', 'a2']);
});

test('refreshAlertWindow takes the fresh page when it is the whole list', () => {
  const held = [at('a2', 20), at('a1', 10)];
  const page = { alerts: [at('a3', 30)], nextCursor: null };
  assert.deepEqual(refreshAlertWindow(held, 'c-held', page), page);
});

test('refreshAlertWindow uses the fresh cursor when nothing older was loaded', () => {
  const held = [at('a2', 20)];
  const page = { alerts: [at('a3', 30), at('a2', 20)], nextCursor: 'c-fresh' };
  assert.deepEqual(refreshAlertWindow(held, 'c-held', page), page);
});

test('refreshAlertWindow orders ties by id like the server cursor', () => {
  const held = [at('b', 30), at('a', 30)];
  const page = { alerts: [at('c', 30), at('b', 30)], nextCursor: 'c-fresh' };
  const out = refreshAlertWindow(held, 'c-held', page);
  assert.deepEqual(out.alerts.map(a => a.id), ['c', 'b', 'a']);
});
