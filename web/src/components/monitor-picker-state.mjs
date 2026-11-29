export const MONITOR_SUGGESTIONS = 20;
export const MONITOR_SEARCH_DELAY_MS = 250;

export function nameOf(names, id) {
  const name = names[id];
  if (name === null) return 'Deleted monitor';
  return name || `Monitor ${String(id).slice(0, 8)}`;
}

function chosenLabel(names, id) {
  const name = names[id];
  if (name === null) return 'Deleted monitor';
  return name || 'Current monitor';
}

export function pickerOptions({ results, value, names, emptyLabel, exclude = [] }) {
  const options = emptyLabel ? [{ value: '', label: emptyLabel }] : [];
  if (value && !results.some(m => m.id === value)) options.push({ value, label: chosenLabel(names, value) });
  const skipped = new Set(exclude);
  for (const m of results) {
    if (skipped.has(m.id) && m.id !== value) continue;
    options.push({ value: m.id, label: m.name || m.id });
  }
  return options;
}

export function namesFromLookup(ids, found) {
  return Object.fromEntries(ids.map(id => [id, id in found ? found[id] : null]));
}

export function mergeNames(prev, rows) {
  if (rows.length === 0) return prev;
  const next = { ...prev };
  for (const m of rows) next[m.id] = m.name || m.id;
  return next;
}

export function unnamedIds(ids, names) {
  return [...new Set(ids.filter(id => id && !(id in names)))];
}
