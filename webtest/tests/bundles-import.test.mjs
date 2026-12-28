import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp, settle } from '../lib/load-app.mjs';

// The import wizard of web/app/bundles.js in the real page shell.
const RAW = '{"formatVersion":1,"kind":"loopforge.bundle","manifest":{"assets":[{"type":"agent","id":"dev","name":"Dev","root":true},{"type":"mcp","id":"gh","name":"GitHub"}]}, "checksum":"sha256:x"}';
const wait = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

async function chooseFile(app, text = RAW) {
  const input = app.document.querySelector('#bundleImportFile');
  const file = new app.window.File([text], 'dev.loopforge-bundle.json', { type: 'application/json' });
  Object.defineProperty(input, 'files', { configurable: true, value: [file] });
  input.dispatchEvent(new app.window.Event('change', { bubbles: true }));
  await settle(8);
}
const next = (app) => app.document.querySelector('#bundleImportForm [data-bundle-import-next]');
const previewCalls = (app) => app.router.calls.filter((c) => c.path === '/api/bundles/import/preview');

test('every list page offers the import wizard', async (t) => {
  const app = await loadApp();
  t.after(app.close);
  app.evaluate(`renderAgents();renderSOPCatalog();renderMCPManagement();state.assetType='rules';renderAssetGrid()`);
  for (const id of ['importAgentBundle', 'importSOPBundle', 'importMcpBundle', 'importAssetBundle']) {
    const button = app.document.getElementById(id);
    assert.ok(button, id);
    assert.equal(button.hidden, false, id);
  }
  app.evaluate(`state.assetType='sandboxes';renderAssetGrid()`);
  assert.equal(app.document.getElementById('importAssetBundle').hidden, false, 'sandboxes import bundles too (plan D4)');
  app.document.getElementById('importSOPBundle').click();
  assert.ok(app.document.querySelector('#bundleImportModal').classList.contains('open'));
  assert.equal(app.evaluate('bundleImport.defaultType'), 'workflow');
  // Esc on a wizard with no file closes it without asking.
  app.document.dispatchEvent(new app.window.KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
  await settle();
  assert.equal(app.document.querySelector('#bundleImportModal').classList.contains('open'), false);
});

test('import wizard previews, resolves a conflict and commits', async (t) => {
  const app = await loadApp();
  t.after(app.close);
  const conflict = { items: [{ type: 'agent', id: 'dev', name: 'Dev', targetId: 'dev', status: 'conflict', reasons: [] }, { type: 'mcp', id: 'gh', name: 'GitHub', targetId: 'gh', status: 'create', reasons: [] }], secrets: [{ ref: 'gh.headers.Authorization', assetType: 'mcp', assetId: 'gh', field: 'headers', name: 'Authorization' }], requirements: [], warnings: [], ok: false };
  app.router.post('/api/bundles/import/preview', (call) => {
    const decided = call.body.decisions?.['agent/dev'];
    if (!decided) return conflict;
    return { ...conflict, ok: true, items: [{ ...conflict.items[0], status: decided.action, targetId: decided.newId || 'dev' }, conflict.items[1]] };
  });
  app.router.post('/api/bundles/import', { created: [{ type: 'agent', id: 'dev', targetId: 'dev-copy' }, { type: 'mcp', id: 'gh', targetId: 'gh' }], overwritten: [], skipped: [], requirements: [{ kind: 'secret', assetType: 'mcp', assetId: 'gh', detail: 'Authorization' }], warnings: [] });

  app.evaluate(`openBundleImportWizard({defaultType:'agent'})`);
  assert.equal(next(app).disabled, true);
  await chooseFile(app);
  assert.equal(next(app).disabled, false);
  next(app).click();
  await wait(20);
  await settle(8);
  assert.equal(previewCalls(app).length, 1);
  const first = previewCalls(app)[0];
  assert.equal(first.options.body.slice(0, RAW.length + 11), `{"bundle":${RAW},`, 'bundle sent verbatim');
  assert.equal(first.body.target.mcpScope, 'project');
  assert.ok(app.document.querySelector('#bundleImportMcpScope'));
  assert.equal(app.document.querySelector('#bundleImportSandbox'), null, 'no LOOP in the bundle: no sandbox field');

  next(app).click();
  const select = app.document.querySelector('[data-bundle-decision="agent/dev"]');
  assert.deepEqual([...select.options].map((o) => o.value), ['', 'skip', 'rename', 'overwrite']);
  assert.equal(next(app).disabled, true);
  select.value = 'rename';
  select.dispatchEvent(new app.window.Event('change', { bubbles: true }));
  assert.equal(app.document.querySelector('[data-bundle-rename="agent/dev"]').value, 'dev-copy');
  await wait(360);
  await settle(8);
  assert.deepEqual(previewCalls(app).at(-1).body.decisions, { 'agent/dev': { action: 'rename', newId: 'dev-copy' } });
  assert.equal(next(app).disabled, false);
  assert.match(app.document.querySelector('tr[data-bundle-item="agent/dev"]').textContent, /dev-copy/);

  next(app).click();
  const secret = app.document.querySelector('[data-bundle-secret="gh.headers.Authorization"]');
  assert.equal(secret.type, 'password');
  next(app).click();
  const commit = app.document.querySelector('[data-bundle-import-commit]');
  assert.equal(commit.hidden, false);
  commit.click();
  await settle(12);
  const call = app.router.calls.find((c) => c.path === '/api/bundles/import');
  assert.ok(call, 'commit sent');
  assert.equal(call.body.secrets, undefined, 'empty secret not sent');
  assert.deepEqual(call.body.decisions, { 'agent/dev': { action: 'rename', newId: 'dev-copy' } });
  await settle(8);
  assert.ok(app.router.calls.some((c) => c.path === '/api/agents' && c.method === 'GET'), 'roles reloaded');
  assert.ok(app.router.calls.some((c) => c.path === '/api/mcp-servers' && c.method === 'GET'), 'MCP reloaded');
  const link = app.document.querySelector('[data-bundle-import-link="mcp"]');
  assert.ok(link, 'secret requirement links to MCP');
  link.click();
  await settle();
  assert.equal(app.document.querySelector('#bundleImportModal').classList.contains('open'), false);
});

test('import wizard shows a checksum error on the file step', async (t) => {
  const app = await loadApp();
  t.after(app.close);
  app.router.post('/api/bundles/import/preview', { status: 400, body: { code: 'bundle_checksum_mismatch', error: 'bundle checksum mismatch' } });
  app.evaluate(`openBundleImportWizard({defaultType:'mcp'})`);
  await chooseFile(app);
  next(app).click();
  await wait(20);
  await settle(8);
  const error = app.document.querySelector('#bundleImportFileError');
  assert.equal(error.hidden, false);
  assert.match(error.textContent, /checksum|校验和/i);
  assert.equal(app.evaluate('bundleImport.step'), 'file');
  // The outside click does not close a wizard holding a file.
  const modal = app.document.querySelector('#bundleImportModal');
  modal.dispatchEvent(new app.window.Event('pointerdown', { bubbles: true }));
  assert.ok(modal.classList.contains('open'));
});
