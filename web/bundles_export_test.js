// Export dialog of app/bundles.js against a fake DOM: dependency checkbox,
// request body, download name, and the 422 secret-location list.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const code = fs.readFileSync(path.join(__dirname, 'app/bundles.js'), 'utf8');

function element(tag) {
  return {
    tag, attrs: {}, className: '', innerHTML: '', textContent: '', hidden: false, removed: false,
    setAttribute(k, v) { this.attrs[k] = v; },
    remove() { this.removed = true; },
    querySelector(sel) {
      if (sel === 'input') return this.input || (this.input = { checked: /\bchecked\b/.test(this.innerHTML) });
      return null;
    },
  };
}

function setup({ apiResult, dialogAnswer = true, uncheck = false } = {}) {
  const calls = { api: [], toasts: [], downloads: [], inserted: [], dialogs: [] };
  const nodes = { '#confirmTitle': element('h3'), '#confirmMessage': element('p'), '#confirmOkBtn': element('button'), '#confirmCancelBtn': element('button') };
  const footer = { before(el) { calls.inserted.push(el); } };
  const modal = { querySelector: sel => (sel === '.confirm-modal-footer' ? footer : null) };
  const context = {
    state: { projectFilter: 'p1' },
    $: sel => nodes[sel],
    lfT: zh => zh,
    escapeHTML: v => String(v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    setConfirmIcon() {},
    toast: (...args) => calls.toasts.push(args),
    afOpenDialog: async fn => {
      const opened = fn(modal);
      calls.dialogs.push({ title: nodes['#confirmTitle'].textContent, html: calls.inserted.at(-1)?.innerHTML || '', cancelHidden: nodes['#confirmCancelBtn'].hidden });
      if (uncheck) opened.focus.checked = false;
      return opened.value ? opened.value(dialogAnswer) : dialogAnswer;
    },
    api: async (url, opts) => {
      calls.api.push([url, JSON.parse(opts.body)]);
      if (apiResult instanceof Error) throw apiResult;
      return apiResult;
    },
    Blob: function (parts, opts) { this.parts = parts; this.type = opts.type; },
    URL: { createObjectURL: () => 'blob:bundle', revokeObjectURL() {} },
    setTimeout: fn => fn(),
    document: {
      createElement: tag => {
        const el = element(tag);
        if (tag === 'a') el.click = function () { calls.downloads.push(this.download); };
        return el;
      },
      body: { appendChild() {} },
    },
  };
  vm.createContext(context);
  vm.runInContext(code, context);
  return { context, calls, nodes };
}

const bundle = { formatVersion: 1, kind: 'loopforge.bundle', manifest: { assets: [{ type: 'workflow', id: 'wf', name: 'Main LOOP', root: true }, { type: 'agent', id: 'a' }], secrets: [{ ref: 'gh.headers.Authorization' }] } };

(async () => {
  // Default: dependencies included, file named after the asset.
  let env = setup({ apiResult: bundle });
  let result = await env.context.openBundleExportDialog([{ type: 'workflow', id: 'wf', name: 'Main LOOP' }]);
  assert.equal(result, bundle);
  assert.match(env.calls.dialogs[0].html, /name="bundleIncludeDependencies" checked/);
  assert.deepEqual(env.calls.api[0], ['/api/bundles/export', { items: [{ type: 'workflow', id: 'wf' }], includeDependencies: true, projectId: 'p1' }]);
  assert.deepEqual(env.calls.downloads, ['Main-LOOP.loopforge-bundle.json']);
  assert.ok(env.calls.inserted[0].removed, 'the options fieldset is removed after the dialog');
  assert.match(env.calls.toasts[0][0], /已导出 2 项资产，1 个密钥/);

  // Unchecking the box exports only the selected assets.
  env = setup({ apiResult: bundle, uncheck: true });
  await env.context.openBundleExportDialog([{ type: 'agent', id: 'a1', name: 'Dev' }, { type: 'skill', id: 's1' }]);
  assert.equal(env.calls.api[0][1].includeDependencies, false);
  assert.equal(env.calls.api[0][1].items.length, 2);

  // Cancel sends nothing; an empty selection opens nothing.
  env = setup({ apiResult: bundle, dialogAnswer: false });
  assert.equal(await env.context.openBundleExportDialog([{ type: 'rule', id: 'r' }]), null);
  assert.equal(env.calls.api.length, 0);
  assert.equal(await env.context.openBundleExportDialog([]), null);
  assert.equal(env.calls.dialogs.length, 1);

  // 422: list where the secrets are, never a generic error toast.
  const secretErr = Object.assign(new Error('secret'), { code: 'bundle_secret_detected', status: 422, body: { findings: [
    { assetType: 'agent', assetId: 'dev', field: 'prompt', kind: 'github-token' },
    { assetType: 'skill', assetId: 'sk', field: 'files/run.sh', line: 3, kind: 'api-key' },
  ] } });
  env = setup({ apiResult: secretErr });
  assert.equal(await env.context.openBundleExportDialog([{ type: 'workflow', id: 'wf' }]), null);
  assert.equal(env.calls.dialogs.length, 2);
  const list = env.calls.dialogs[1];
  assert.equal(list.cancelHidden, true);
  assert.match(list.html, /<code>dev<\/code> · <code>prompt<\/code>/);
  assert.match(list.html, /<code>files\/run.sh<\/code> 第 3 行/);
  assert.equal(env.calls.toasts.length, 0);
  assert.equal(env.calls.downloads.length, 0);

  // Other errors surface as a toast.
  env = setup({ apiResult: Object.assign(new Error('no read access to: agent/x'), { code: 'bundle_forbidden', status: 403 }) });
  await env.context.openBundleExportDialog([{ type: 'workflow', id: 'wf' }]);
  assert.deepEqual(env.calls.toasts[0], ['no read access to: agent/x', 'err']);

  assert.equal(env.context.bundleFileName([{ id: 'x', name: '  ../a b  ' }]), 'a-b.loopforge-bundle.json');
  console.log('bundles export ok');
})().catch(err => { console.error(err); process.exit(1); });
