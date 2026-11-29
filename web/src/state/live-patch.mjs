const RECENT_CHECK_STATUS = { d: 'down', g: 'degraded' };

function recentChecks(recent) {
  return Array.from(recent, code => ({ status: RECENT_CHECK_STATUS[code] || 'up' }));
}

function uptimePct(checks) {
  const up = checks.filter(c => c.status === 'up').length;
  return (up / checks.length) * 100;
}

function timeOf(value) {
  const t = value ? Date.parse(value) : NaN;
  return Number.isNaN(t) ? null : t;
}

function isStale(frame, row) {
  const incoming = timeOf(frame.status_since);
  const held = timeOf(row.status_since);
  return incoming !== null && held !== null && incoming < held;
}

const liftedFrameKeys = new Set();

export function liftFrameKeys(keys) {
  for (const key of keys) liftedFrameKeys.add(key);
}

export function isMonitorFrame(frame) {
  return !!frame && frame.type === 'monitor' && !!frame.monitor_id;
}

export function patchMonitorRow(row, frame) {
  if (!row || !isMonitorFrame(frame) || row.id !== frame.monitor_id || isStale(frame, row)) return row;
  const next = { ...row, status: frame.status || row.status };
  if (frame.status_since) next.status_since = frame.status_since;
  if (typeof frame.latency_ms === 'number') next.latency_ms = frame.latency_ms;
  if (frame.ext && typeof frame.ext === 'object') {
    for (const key of liftedFrameKeys) {
      if (key in frame.ext) next[key] = frame.ext[key];
    }
    next.ext = frame.ext;
  }
  if (typeof frame.recent === 'string' && frame.recent.length > 0) {
    next.recent_checks = recentChecks(frame.recent);
    next.uptime_pct = uptimePct(next.recent_checks);
  }
  return next;
}

export function applyMonitorFrame(list, frame) {
  if (!isMonitorFrame(frame)) return list;
  const index = list.findIndex(m => m.id === frame.monitor_id);
  if (index < 0) return list;
  const patched = patchMonitorRow(list[index], frame);
  if (patched === list[index]) return list;
  const next = list.slice();
  next[index] = patched;
  return next;
}

export function applySummaryFrame(summary, frame) {
  if (frame?.type !== 'monitor' || !frame.summary) return summary;
  return { ...summary, ...frame.summary };
}

export function isAlertFrame(frame) {
  return !!frame && typeof frame.type === 'string' && frame.type.startsWith('alert.');
}

export function needsAlertRefetch(frame) {
  return isAlertFrame(frame) && !frame.alert;
}

export function applyAlertFrame(alerts, frame) {
  if (!isAlertFrame(frame)) return alerts;
  const id = frame.alert?.id || frame.alert_id;
  if (!id) return alerts;
  const index = alerts.findIndex(a => a.id === id);
  if (!frame.alert) {
    if (index < 0 || !frame.status) return alerts;
    const next = alerts.slice();
    next[index] = { ...alerts[index], status: frame.status };
    return next;
  }
  if (index < 0) {
    return [{ ...frame.alert, monitor_name: frame.monitor_name || undefined }, ...alerts];
  }
  const held = alerts[index];
  const next = alerts.slice();
  next[index] = { ...held, ...frame.alert, monitor_name: frame.monitor_name || held.monitor_name };
  return next;
}

export function applyCheckFrame(checks, frame, { monitorId, status = '', limit }) {
  if (!frame || frame.type !== 'check' || frame.monitor_id !== monitorId || !frame.check) return checks;
  const check = frame.check;
  if (status && check.status !== status) return checks;
  if (check.id && checks.some(c => c.id === check.id)) return checks;
  return [check, ...checks].slice(0, limit);
}

export function windowRange(scrollTop, rowHeight, viewport, total, overscan) {
  const first = Math.floor(Math.max(0, scrollTop) / rowHeight);
  const visible = Math.ceil(Math.max(0, viewport) / rowHeight);
  const start = Math.max(0, Math.min(first, total) - overscan);
  const end = Math.min(total, first + visible + overscan);
  return { start, end };
}
