import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  UNGROUPED_ID,
  groupSections,
  groupBodyId,
  groupPage,
  startGroupLoad,
  finishGroupLoad,
  failGroupLoad,
  applyFrameToGroups,
  groupFilters,
  sectionStatus,
  tagsOf,
  mergeTags,
} from './group-state.mjs';

test('groupSections lists groups with server counts and adds Ungrouped when it has monitors', () => {
  const sections = groupSections([{ id: 'g1', name: 'API', monitor_count: 3 }, { id: 'g2', name: 'Web' }], 2);
  assert.deepEqual(sections.map(s => [s.id, s.name, s.count]), [['g1', 'API', 3], ['g2', 'Web', 0], [UNGROUPED_ID, 'Ungrouped', 2]]);
  assert.equal(sections[0].group.id, 'g1');
  assert.equal(sections[2].group, null);
});

test('groupSections leaves out an empty Ungrouped section', () => {
  assert.deepEqual(groupSections([], 0), []);
});

test('an unloaded group has an empty page', () => {
  assert.deepEqual(groupPage({}, 'g1'), { monitors: [], nextCursor: null, loading: false, loaded: false, failed: false });
});

test('a first page replaces the group rows and a next page appends without duplicates', () => {
  let pages = startGroupLoad({}, 'g1', { reset: true });
  assert.equal(groupPage(pages, 'g1').loading, true);
  pages = finishGroupLoad(pages, 'g1', { monitors: [{ id: 'a' }, { id: 'b' }], nextCursor: 'c1' }, { reset: true });
  assert.deepEqual(groupPage(pages, 'g1'), { monitors: [{ id: 'a' }, { id: 'b' }], nextCursor: 'c1', loading: false, loaded: true, failed: false });
  pages = startGroupLoad(pages, 'g1', { reset: false });
  assert.equal(groupPage(pages, 'g1').monitors.length, 2);
  pages = finishGroupLoad(pages, 'g1', { monitors: [{ id: 'b' }, { id: 'c' }], nextCursor: null }, { reset: false });
  assert.deepEqual(groupPage(pages, 'g1').monitors.map(m => m.id), ['a', 'b', 'c']);
  assert.equal(groupPage(pages, 'g1').nextCursor, null);
});

test('a reset load drops the rows the group held', () => {
  const pages = finishGroupLoad({}, 'g1', { monitors: [{ id: 'a' }], nextCursor: null }, { reset: true });
  assert.deepEqual(groupPage(startGroupLoad(pages, 'g1', { reset: true }), 'g1').monitors, []);
});

test('a failed load keeps the rows and marks the group', () => {
  let pages = finishGroupLoad({}, 'g1', { monitors: [{ id: 'a' }], nextCursor: 'c1' }, { reset: true });
  pages = failGroupLoad(startGroupLoad(pages, 'g1', { reset: false }), 'g1');
  assert.equal(groupPage(pages, 'g1').failed, true);
  assert.equal(groupPage(pages, 'g1').loading, false);
  assert.equal(groupPage(pages, 'g1').monitors.length, 1);
});

test('monitor frames patch the group that holds the monitor', () => {
  const pages = {
    g1: { ...groupPage({}, 'g1'), monitors: [{ id: 'a', status: 'up' }], loaded: true },
    g2: { ...groupPage({}, 'g2'), monitors: [{ id: 'b', status: 'up' }], loaded: true },
  };
  const next = applyFrameToGroups(pages, { type: 'monitor', monitor_id: 'b', status: 'down', status_since: '2026-11-27T10:00:00Z', recent: '' });
  assert.equal(next.g1, pages.g1);
  assert.equal(next.g2.monitors[0].status, 'down');
  assert.equal(applyFrameToGroups(pages, { type: 'monitor', monitor_id: 'zzz', status: 'down' }), pages);
});

test('groupFilters scopes the list filters to one group', () => {
  assert.deepEqual(groupFilters('g1', { q: 'api', type: '', labels: ['env:prod'] }), { q: 'api', type: '', labels: ['env:prod'], group_id: 'g1' });
  assert.equal(groupFilters(UNGROUPED_ID, {}).group_id, 'none');
});

test('sectionStatus is the worst loaded status, or unknown before loading', () => {
  assert.equal(sectionStatus(groupPage({}, 'g1')), 'unknown');
  const page = (statuses) => ({ ...groupPage({}, 'x'), loaded: true, monitors: statuses.map((status, i) => ({ id: String(i), status })) });
  assert.equal(sectionStatus(page(['up', 'degraded'])), 'degraded');
  assert.equal(sectionStatus(page(['up', 'down', 'degraded'])), 'down');
  assert.equal(sectionStatus(page(['up'])), 'up');
  assert.equal(sectionStatus(page([])), 'unknown');
});

test('tagsOf turns labels into tag filters and mergeTags keeps a sorted union', () => {
  const rows = [{ labels: { env: 'prod', critical: '' } }, { labels: null }, { labels: { env: 'dev' } }];
  assert.deepEqual(tagsOf(rows), ['critical', 'env:dev', 'env:prod']);
  const held = ['env:prod'];
  assert.equal(mergeTags(held, ['env:prod']), held);
  assert.deepEqual(mergeTags(held, ['critical']), ['critical', 'env:prod']);
});

test('groupBodyId gives each section a distinct element id', () => {
  const sections = groupSections([{ id: 'g 1', name: 'A' }, { id: 'g2', name: 'B' }], 3);
  const ids = sections.map(groupBodyId);
  assert.equal(new Set(ids).size, 3);
  for (const id of ids) assert.match(id, /^group-body-[A-Za-z0-9_-]+$/);
});
