import { test } from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync, readdirSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { join } from 'node:path';

const FACADES = fileURLToPath(new URL('../src/edition', import.meta.url));
const STUBS = fileURLToPath(new URL('../../foss/overlay/web/src/edition', import.meta.url));

function exportedNames(src) {
  const names = new Set();
  for (const m of src.matchAll(/export\s+(?:async\s+)?(?:function\*?|const|let|var|class)\s+([A-Za-z_$][\w$]*)/g)) names.add(m[1]);
  for (const m of src.matchAll(/export\s*\{([^}]*)\}/g)) {
    for (const part of m[1].split(',')) {
      const name = part.trim().split(/\s+as\s+/).pop().trim();
      if (name) names.add(name);
    }
  }
  return [...names].sort();
}

test('every edition facade has an overlay stub with the same exports', { skip: !existsSync(STUBS) }, () => {
  for (const file of readdirSync(FACADES)) {
    const stub = readFileSync(join(STUBS, file), 'utf8');
    const facade = readFileSync(join(FACADES, file), 'utf8');
    assert.deepEqual(exportedNames(stub), exportedNames(facade), file);
  }
});

