export function filtersKey(filters) {
  return JSON.stringify([filters.q, filters.type, filters.labels]);
}

export function emptyStateVisible({ grouped, flatCount, sectionCount }) {
  return grouped ? sectionCount === 0 : flatCount === 0;
}

export function nextViewLoad({ grouped, key, loadedKeys }) {
  const groupKey = loadedKeys.group === null ? key : loadedKeys.group;
  if (grouped) {
    return { action: groupKey === key ? null : 'group', loadedKeys: { ...loadedKeys, group: key } };
  }
  return {
    action: loadedKeys.flat === key ? null : 'flat',
    quiet: loadedKeys.flat !== null,
    loadedKeys: { flat: key, group: groupKey },
  };
}

export const INITIAL_LOADED_KEYS = Object.freeze({ flat: null, group: null });
