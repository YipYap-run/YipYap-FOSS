export function monitorPickerOptions(results, selectedId, names) {
  const options = [{ value: '', label: 'All monitors' }];
  if (selectedId && !results.some(m => m.id === selectedId)) {
    const name = names[selectedId];
    options.push({ value: selectedId, label: name === null ? 'Deleted monitor' : (name || 'Current monitor') });
  }
  for (const m of results) options.push({ value: m.id, label: m.name || m.id });
  return options;
}

export function monitorIdsToName(windows, names) {
  return [...new Set(windows.map(w => w.monitor_id).filter(id => id && !(id in names)))];
}
