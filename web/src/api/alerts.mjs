export const ALERT_PAGE_SIZE = 50;

export async function fetchAlertPage({ status, cursor, limit = ALERT_PAGE_SIZE }, request) {
  const params = new URLSearchParams({ status, limit: String(limit) });
  if (cursor) params.set('cursor', cursor);
  const { body, headers } = await request(`/alerts?${params}`);
  const alerts = Array.isArray(body) ? body : Array.isArray(body?.alerts) ? body.alerts : [];
  return { alerts, nextCursor: headers?.get('X-Next-Cursor') || null };
}

function sortsAfter(a, last) {
  const at = Date.parse(a.started_at);
  const lastAt = Date.parse(last.started_at);
  if (at !== lastAt) return at < lastAt;
  return String(a.id) < String(last.id);
}

export function refreshAlertWindow(held, heldCursor, page) {
  if (!page.nextCursor || page.alerts.length === 0) return page;
  const last = page.alerts[page.alerts.length - 1];
  const fresh = new Set(page.alerts.map(a => a.id));
  const older = held.filter(a => !fresh.has(a.id) && sortsAfter(a, last));
  if (older.length === 0) return page;
  return { alerts: [...page.alerts, ...older], nextCursor: heldCursor };
}
