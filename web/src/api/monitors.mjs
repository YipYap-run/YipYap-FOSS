export const MONITOR_PAGE_SIZE = 100;

const FILTER_PARAMS = ['cursor', 'q', 'type', 'status', 'group_id', 'service_id'];

export function monitorListQuery({ limit = MONITOR_PAGE_SIZE, ...filters } = {}) {
  const params = new URLSearchParams({ limit: String(limit) });
  for (const key of FILTER_PARAMS) {
    const value = typeof filters[key] === 'string' ? filters[key].trim() : '';
    if (value) params.set(key, value);
  }
  for (const label of filters.labels || []) {
    if (label) params.append('label', label);
  }
  return params.toString();
}

export async function fetchMonitorPage(filters = {}, request) {
  const { body, headers } = await request(`/monitors?${monitorListQuery(filters)}`);
  return {
    monitors: Array.isArray(body) ? body : [],
    nextCursor: headers?.get('X-Next-Cursor') || null,
  };
}

export async function fetchMonitorSummary(request) {
  const { body } = await request('/monitors/summary');
  return body;
}

export const MONITOR_NAME_BATCH = 100;

export async function fetchMonitorLabelTags(request) {
  const { body } = await request('/monitors/labels');
  if (!Array.isArray(body)) return [];
  return body.map(({ key, value }) => (value ? `${key}:${value}` : key));
}

export async function fetchMonitorNames(ids, request) {
  const wanted = [...new Set(ids.filter(Boolean))];
  const names = {};
  for (let i = 0; i < wanted.length; i += MONITOR_NAME_BATCH) {
    const params = new URLSearchParams();
    for (const id of wanted.slice(i, i + MONITOR_NAME_BATCH)) params.append('id', id);
    const { body } = await request(`/monitors/names?${params}`);
    for (const row of Array.isArray(body) ? body : []) names[row.id] = row.name;
  }
  return names;
}
