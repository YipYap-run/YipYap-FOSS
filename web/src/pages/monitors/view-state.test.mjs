import test from 'node:test';
import assert from 'node:assert/strict';
import { filtersKey, emptyStateVisible, nextViewLoad, INITIAL_LOADED_KEYS } from './view-state.mjs';

const filters = (q) => filtersKey({ q, type: '', labels: [] });

test('search with no matches in list view, then group view with the search cleared, shows the groups', () => {
  let loaded = INITIAL_LOADED_KEYS;
  let step = nextViewLoad({ grouped: false, key: filters(''), loadedKeys: loaded });
  assert.equal(step.action, 'flat');
  assert.equal(step.quiet, false);
  loaded = step.loadedKeys;

  step = nextViewLoad({ grouped: false, key: filters('zzz'), loadedKeys: loaded });
  assert.equal(step.action, 'flat');
  assert.equal(step.quiet, true);
  loaded = step.loadedKeys;
  assert.equal(emptyStateVisible({ grouped: false, flatCount: 0, sectionCount: 2 }), true);

  step = nextViewLoad({ grouped: true, key: filters('zzz'), loadedKeys: loaded });
  assert.equal(step.action, 'group');
  loaded = step.loadedKeys;

  step = nextViewLoad({ grouped: true, key: filters(''), loadedKeys: loaded });
  assert.equal(step.action, 'group');
  assert.equal(emptyStateVisible({ grouped: true, flatCount: 0, sectionCount: 2 }), false);
});

test('toggling the view without changing filters reloads nothing', () => {
  let loaded = nextViewLoad({ grouped: false, key: filters('a'), loadedKeys: INITIAL_LOADED_KEYS }).loadedKeys;
  let step = nextViewLoad({ grouped: true, key: filters('a'), loadedKeys: loaded });
  assert.equal(step.action, null);
  loaded = step.loadedKeys;
  step = nextViewLoad({ grouped: false, key: filters('a'), loadedKeys: loaded });
  assert.equal(step.action, null);
});

test('filters changed in group view reload the flat list when leaving it', () => {
  let loaded = nextViewLoad({ grouped: false, key: filters(''), loadedKeys: INITIAL_LOADED_KEYS }).loadedKeys;
  let step = nextViewLoad({ grouped: true, key: filters('web'), loadedKeys: loaded });
  assert.equal(step.action, 'group');
  loaded = step.loadedKeys;
  step = nextViewLoad({ grouped: false, key: filters('web'), loadedKeys: loaded });
  assert.equal(step.action, 'flat');
  assert.equal(step.quiet, true);
});

test('an empty group list in group view shows the empty state', () => {
  assert.equal(emptyStateVisible({ grouped: true, flatCount: 5, sectionCount: 0 }), true);
});
