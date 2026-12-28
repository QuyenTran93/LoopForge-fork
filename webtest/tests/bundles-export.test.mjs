import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp, settle } from '../lib/load-app.mjs';

// The export dialog of web/app/bundles.js in the real page shell.
test('bundle export dialog posts the selection and downloads the file', async (t) => {
  const app = await loadApp();
  t.after(app.close);
  const bundle = { formatVersion: 1, kind: 'loopforge.bundle', manifest: { assets: [{ type: 'workflow', id: 'wf', name: 'Main', root: true }], secrets: [] } };
  app.router.post('/api/bundles/export', bundle);
  const downloads = [];
  app.window.HTMLAnchorElement.prototype.click = function () { downloads.push(this.download); };

  const pending = app.evaluate(`openBundleExportDialog([{type:'workflow',id:'wf',name:'Main LOOP'}])`);
  await settle();
  const box = app.document.querySelector('input[name="bundleIncludeDependencies"]');
  assert.ok(box?.checked, 'dependencies are included by default');
  box.checked = false;
  app.document.querySelector('#confirmOkBtn').click();
  assert.equal((await pending).kind, 'loopforge.bundle');
  const call = app.router.calls.find((c) => c.path === '/api/bundles/export');
  assert.deepEqual(call.body.items, [{ type: 'workflow', id: 'wf' }]);
  assert.equal(call.body.includeDependencies, false);
  assert.deepEqual(downloads, ['Main-LOOP.loopforge-bundle.json']);
  assert.equal(app.document.querySelector('.bundle-export-options'), null, 'options are removed with the dialog');
});

test('bundle export lists secret locations on 422', async (t) => {
  const app = await loadApp();
  t.after(app.close);
  app.router.post('/api/bundles/export', { status: 422, body: { code: 'bundle_secret_detected', error: 'secret', findings: [
    { assetType: 'agent', assetId: 'dev', field: 'prompt', kind: 'github-token' },
    { assetType: 'rule', assetId: 'r1', field: 'content', line: 4, kind: 'api-key' },
  ] } });
  const pending = app.evaluate(`exportBundle([{type:'agent',id:'dev'}],true)`);
  await settle(8);
  const list = app.document.querySelector('.bundle-secret-findings');
  assert.ok(list, 'the findings list is shown');
  assert.match(list.textContent, /dev · prompt/);
  assert.match(list.textContent, /r1 · content 第 4 行/);
  assert.equal(app.document.querySelector('#confirmCancelBtn').hidden, true);
  app.document.querySelector('#confirmOkBtn').click();
  assert.equal(await pending, null);
  assert.equal(app.document.querySelector('.bundle-secret-findings'), null);
});

test('LOOP card menu and asset pages offer export', async (t) => {
  const app = await loadApp();
  t.after(app.close);
  const items = app.evaluate(`sopCardMenuItems({id:'own',projectId:state.projectFilter||'',status:'draft',nodes:[]}).map(i=>i.action||i)`);
  assert.ok(items.includes('export'), JSON.stringify(items));
  const head = app.evaluate(`state.assetType='rules';assetDetailHeadHTML({id:'r',name:'R',projectId:'other',shared:true},{})`);
  assert.match(head, /data-asset-export/);
  // Plan D4: sandboxes export too, except the platform default sandbox.
  const sandboxHead = app.evaluate(`state.assetType='sandboxes';assetDetailHeadHTML({id:'s',name:'S',projectId:'other',shared:true},{})`);
  assert.match(sandboxHead, /data-asset-export/);
  const defaultHead = app.evaluate(`state.assetType='sandboxes';assetDetailHeadHTML({id:'generic-docker',name:'Docker',projectId:'platform',shared:true},{})`);
  assert.doesNotMatch(defaultHead, /data-asset-export/);
});
