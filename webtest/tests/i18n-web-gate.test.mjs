// Web i18n gate. The core CI job runs `npm ci && npm run coverage` here, so this
// test is what keeps the VI/EN dictionaries complete: it fails when either the
// dictionary quality check or the leftover-Chinese coverage check exits non-zero.
// The Go leftover check belongs to the backend gate and is skipped here.
import test from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const repo = fileURLToPath(new URL('../../', import.meta.url));

function runScript(args) {
  const env = { ...process.env };
  // The scripts are not part of the web coverage report; keep c8 out of them.
  delete env.NODE_V8_COVERAGE;
  const result = spawnSync(process.execPath, args, { cwd: repo, env, encoding: 'utf8', maxBuffer: 64 * 1024 * 1024, timeout: 300_000 });
  const output = `${result.stdout || ''}${result.stderr || ''}`;
  return { status: result.status, signal: result.signal, error: result.error, tail: output.split('\n').slice(-60).join('\n') };
}

test('i18n-vi-check passes for the VI and EN dictionaries', () => {
  const r = runScript(['scripts/i18n-vi-check.mjs']);
  assert.ifError(r.error);
  assert.equal(r.status, 0, `scripts/i18n-vi-check.mjs failed (signal ${r.signal}):\n${r.tail}`);
});

test('i18n-vi-coverage --skip=go finds no untranslated Chinese in the VI and EN UI', () => {
  const r = runScript(['scripts/i18n-vi-coverage.mjs', '--skip=go']);
  assert.ifError(r.error);
  assert.equal(r.status, 0, `scripts/i18n-vi-coverage.mjs --skip=go failed (signal ${r.signal}):\n${r.tail}`);
});
