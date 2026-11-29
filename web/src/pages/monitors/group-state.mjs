import { applyMonitorFrame } from '../../state/live-patch.mjs';

export const UNGROUPED_ID = 'none';

const EMPTY_PAGE = Object.freeze({ monitors: [], nextCursor: null, loading: false, loaded: false, failed: false });
const STATUS_RANK = ['down', 'degraded', 'up'];

export function groupSections(groups, ungroupedCount) {
  const sections = groups.map(g => ({ id: g.id, name: g.name, count: g.monitor_count || 0, group: g }));
  if (ungroupedCount > 0) sections.push({ id: UNGROUPED_ID, name: 'Ungrouped', count: ungroupedCount, group: null });
  return sections;
}

export function groupBodyId(section) {
  return `group-body-${String(section.id).replace(/[^A-Za-z0-9_-]/g, '_')}`;
}

export function groupPage(pages, id) {
  return pages[id] || { ...EMPTY_PAGE };
}

export function startGroupLoad(pages, id, { reset }) {
  const held = reset ? EMPTY_PAGE : groupPage(pages, id);
  return { ...pages, [id]: { ...held, loading: true, failed: false } };
}

function appendNew(list, extra) {
  const seen = new Set(list.map(m => m.id));
  return list.concat(extra.filter(m => !seen.has(m.id)));
}

export function finishGroupLoad(pages, id, page, { reset }) {
  const held = groupPage(pages, id);
  const monitors = reset ? page.monitors : appendNew(held.monitors, page.monitors);
  return { ...pages, [id]: { monitors, nextCursor: page.nextCursor, loading: false, loaded: true, failed: false } };
}

export function failGroupLoad(pages, id) {
  return { ...pages, [id]: { ...groupPage(pages, id), loading: false, failed: true } };
}

export function applyFrameToGroups(pages, frame) {
  let changed = false;
  const next = {};
  for (const [id, page] of Object.entries(pages)) {
    const monitors = applyMonitorFrame(page.monitors, frame);
    changed = changed || monitors !== page.monitors;
    next[id] = monitors === page.monitors ? page : { ...page, monitors };
  }
  return changed ? next : pages;
}

export function groupFilters(id, filters) {
  return { ...filters, group_id: id };
}

export function sectionStatus(page) {
  const statuses = new Set(page.monitors.map(m => m.status));
  return STATUS_RANK.find(s => statuses.has(s)) || 'unknown';
}

export function tagsOf(rows) {
  const tags = new Set();
  for (const m of rows) {
    for (const [k, v] of Object.entries(m.labels || {})) tags.add(v ? `${k}:${v}` : k);
  }
  return [...tags].sort();
}

export function mergeTags(held, extra) {
  const fresh = extra.filter(t => !held.includes(t));
  return fresh.length === 0 ? held : [...held, ...fresh].sort();
}
