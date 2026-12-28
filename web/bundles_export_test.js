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
      const m = /^input(?:\[name="([^"]+)"\])?$/.exec(sel);
      if (!m) return null;
      const name = m[1] || 'bundleIncludeDependencies';
      this.inputs = this.inputs || {};
      if (!(name in this.inputs)) {
        const hit = new RegExp(`<input type="checkbox" name="${name}"( checked)?`).exec(this.innerHTML);
        this.inputs[name] = hit ? { checked: !!hit[1] } : null;
      }
      return this.inputs[name];
    },
  };
}

function setup({ apiResult, dialogAnswer = true, uncheck = false, lang = 'zh', apiGate = null, workflows = [], checkSandbox = false } = {}) {
  const calls = { api: [], toasts: [], downloads: [], inserted: [], dialogs: [] };
  const nodes = { '#confirmTitle': element('h3'), '#confirmMessage': element('p'), '#confirmOkBtn': element('button'), '#confirmCancelBtn': element('button') };
  const footer = { before(el) { calls.inserted.push(el); } };
  const modal = { querySelector: sel => (sel === '.confirm-modal-footer' ? footer : null) };
  const context = {
    state: { projectFilter: 'p1', data: { workflows } },
    $: sel => nodes[sel],
    lfT: (zh, en, vi) => (lang === 'vi' ? vi || zh : lang === 'en' ? en || zh : zh),
    escapeHTML: v => String(v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    setConfirmIcon() {},
    toast: (...args) => { const entry = { args, dismissed: false }; calls.toasts.push(args); calls.toastEntries = (calls.toastEntries || []).concat(entry); return () => { entry.dismissed = true; }; },
    afOpenDialog: async fn => {
      const opened = fn(modal);
      calls.dialogs.push({ title: nodes['#confirmTitle'].textContent, html: calls.inserted.at(-1)?.innerHTML || '', cancelHidden: nodes['#confirmCancelBtn'].hidden });
      if (uncheck) opened.focus.checked = false;
      const sandboxBox = calls.inserted.at(-1)?.querySelector?.('input[name="bundleIncludeSandbox"]');
      if (checkSandbox && sandboxBox) sandboxBox.checked = true;
      return opened.value ? opened.value(dialogAnswer) : dialogAnswer;
    },
    api: async (url, opts) => {
      calls.api.push([url, JSON.parse(opts.body)]);
      if (apiGate) await apiGate;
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
  // A persistent busy toast shows while the request runs, then is dismissed.
  assert.deepEqual(env.calls.toasts[0], ['正在导出资产包…', 'info', 0]);
  assert.equal(env.calls.toastEntries[0].dismissed, true);
  assert.match(env.calls.toasts[1][0], /已导出 2 项资产，1 个密钥/);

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
  assert.equal(env.calls.toasts.length, 1, 'only the busy toast, no error toast');
  assert.equal(env.calls.toastEntries[0].dismissed, true);
  assert.equal(env.calls.downloads.length, 0);

  // A secret in a sandbox Dockerfile or build file: readable locations and
  // advice that works (Dockerfiles do not resolve ${secret:NAME}).
  const sandboxSecret = Object.assign(new Error('secret'), { code: 'bundle_secret_detected', status: 422, body: { findings: [
    { assetType: 'sandbox', assetId: 'sb', field: 'dockerfile.content', line: 2, kind: 'api-key' },
    { assetType: 'sandbox', assetId: 'sb', field: 'dockerfile.files.scripts/x.sh', line: 4, kind: 'api-key' },
  ] } });
  env = setup({ lang: 'en', apiResult: sandboxSecret });
  await env.context.openBundleExportDialog([{ type: 'sandbox', id: 'sb' }]);
  assert.match(env.calls.dialogs[1].html, /<code>sb<\/code> · Dockerfile line 2/);
  assert.match(env.calls.dialogs[1].html, /<code>sb<\/code> · Build file <code>scripts\/x.sh<\/code> line 4/);
  assert.doesNotMatch(env.calls.dialogs[1].html, /dockerfile\./);
  assert.match(env.context.$('#confirmMessage').textContent, /do not resolve \$\{secret:NAME\}.*sandbox environment or project credentials/);
  assert.doesNotMatch(env.context.$('#confirmMessage').textContent, /Replace them with/);
  // A sandbox environment value keeps the ${secret:NAME} advice.
  env = setup({ lang: 'vi', apiResult: Object.assign(new Error('secret'), { code: 'bundle_secret_detected', status: 422, body: { findings: [
    { assetType: 'sandbox', assetId: 'sb', field: 'environment.TOKEN', kind: 'api-key' },
  ] } }) });
  await env.context.openBundleExportDialog([{ type: 'sandbox', id: 'sb' }]);
  assert.match(env.context.$('#confirmMessage').textContent, /Hãy thay bằng tham chiếu/);
  assert.doesNotMatch(env.context.$('#confirmMessage').textContent, /tệp kèm theo/);

  // A sandbox over its size bounds: sandbox, file and limit in MiB, worded
  // for an export, never the server's English sentence.
  for (const [lang, expected] of [
    ['vi', 'Tệp kèm theo data/big.txt của sandbox sb-big lớn hơn 1 MiB (tối đa 8 MiB cho mỗi sandbox). Hãy giảm kích thước tệp rồi xuất lại.'],
    ['en', 'Build file data/big.txt of sandbox sb-big is larger than 1 MiB (at most 8 MiB per sandbox). Make the file smaller, then export again.'],
  ]) {
    env = setup({ lang, apiResult: Object.assign(new Error('build-context file "data/big.txt" of sandbox "sb-big" exceeds 1048576 bytes'), { code: 'bundle_sandbox_too_large', status: 413,
      body: { sandboxLimit: { sandboxId: 'sb-big', kind: 'file', path: 'data/big.txt', limit: 1048576 } } }) });
    await env.context.openBundleExportDialog([{ type: 'sandbox', id: 'sb-big' }]);
    assert.equal(env.calls.toasts[1][0], expected);
  }
  env = setup({ lang: 'vi', apiResult: Object.assign(new Error('x'), { code: 'bundle_sandbox_too_large', status: 413, body: { sandboxLimit: { sandboxId: 'sb', kind: 'total', limit: 8 << 20 } } }) });
  await env.context.openBundleExportDialog([{ type: 'sandbox', id: 'sb' }]);
  assert.equal(env.calls.toasts[1][0], 'Dockerfile và các tệp kèm theo của sandbox sb lớn hơn 8 MiB tổng cộng. Hãy giảm kích thước hoặc bớt tệp rồi xuất lại.');
  assert.doesNotMatch(env.calls.toasts[1][0], /nhập|bytes|1048576/);

  // Other errors surface as a toast.
  env = setup({ apiResult: Object.assign(new Error('boom'), { code: 'other', status: 400 }) });
  await env.context.openBundleExportDialog([{ type: 'workflow', id: 'wf' }]);
  assert.deepEqual(env.calls.toasts[1], ['boom', 'err', 8000]);

  // 5xx never shows the raw server text (SQL, table names): a translated
  // message with a next step, for bundle_export_failed and any other 5xx.
  const sqlText = "Error 1146 (42S02): Table 'lf.mcp_files' doesn't exist";
  for (const [lang, expected] of [
    ['vi', 'Không xuất được gói do lỗi máy chủ. Hãy thử lại sau hoặc báo quản trị viên.'],
    ['en', 'Could not export the bundle because of a server error. Try again later or contact an administrator.'],
    ['zh', '服务器错误，无法导出资产包。请稍后重试或联系管理员。'],
  ]) {
    for (const code of ['bundle_export_failed', undefined]) {
      env = setup({ lang, apiResult: Object.assign(new Error(sqlText), { code, status: code ? 500 : 502 }) });
      await env.context.openBundleExportDialog([{ type: 'workflow', id: 'wf' }]);
      assert.deepEqual(env.calls.toasts[1], [expected, 'err', 8000], `${lang} ${code}`);
      assert.doesNotMatch(env.calls.toasts[1][0], /mcp_files|Table|1146/);
    }
  }

  // Known codes are worded in the page language (Vietnamese by default), listing the assets.
  env = setup({ lang: 'vi', apiResult: Object.assign(new Error('no read access to: agent/x'), { code: 'bundle_forbidden', status: 403, body: { items: [{ type: 'agent', id: 'x' }] } }) });
  await env.context.openBundleExportDialog([{ type: 'workflow', id: 'wf', name: 'Main' }]);
  assert.equal(env.calls.dialogs[0].title, 'Xuất gói tài sản');
  assert.match(env.calls.dialogs[0].html, /Kèm phụ thuộc/);
  assert.deepEqual(env.calls.toasts[0], ['Đang xuất gói…', 'info', 0]);
  assert.deepEqual(env.calls.toasts[1], ['Không có quyền đọc: Vai trò x', 'err', 8000]);
  // A field or count bound shows the server's reason, not the 64 MiB size.
  env = setup({ lang: 'en', apiResult: Object.assign(new Error('the name of rule "r" exceeds 1024 bytes; an import does not accept this'), { code: 'bundle_limit_exceeded', status: 413 }) });
  await env.context.openBundleExportDialog([{ type: 'rule', id: 'r' }]);
  assert.equal(env.calls.toasts[1][0], 'Over an import limit: the name of rule "r" exceeds 1024 bytes; an import does not accept this');
  assert.doesNotMatch(env.calls.toasts[1][0], /64 MiB/);
  assert.equal(env.calls.toasts[1][2], 8000, 'a long limit reason stays readable');
  // An export an import would reject gets a localized prefix and the reason.
  env = setup({ lang: 'vi', apiResult: Object.assign(new Error('rule "r" is invalid; an import would reject this bundle, so fix the asset first'), { code: 'bundle_not_importable', status: 422 }) });
  await env.context.openBundleExportDialog([{ type: 'rule', id: 'r' }]);
  assert.equal(env.calls.toasts[1][0], 'Gói sẽ không nhập được; hãy sửa tài sản trước: rule "r" is invalid; an import would reject this bundle, so fix the asset first');
  assert.equal(env.calls.toasts[1][1], 'err');
  env = setup({ lang: 'zh', apiResult: Object.assign(new Error('bad'), { code: 'bundle_not_importable', status: 422 }) });
  await env.context.openBundleExportDialog([{ type: 'rule', id: 'r' }]);
  assert.equal(env.calls.toasts[1][0], '资产包无法导入，请先修正资产：bad');
  env = setup({ lang: 'vi', apiResult: Object.assign(new Error('missing'), { code: 'bundle_item_not_found', status: 404, body: { items: [{ type: 'rule', id: 'r9' }] } }) });
  await env.context.openBundleExportDialog([{ type: 'rule', id: 'r9' }]);
  assert.deepEqual(env.calls.toasts[1], ['Không tìm thấy tài sản: Quy tắc r9', 'err', 8000]);
  env = setup({ lang: 'vi', apiResult: Object.assign(new Error('conflict'), { code: 'bundle_conflict', status: 409, body: { items: [{ type: 'mcp', id: 'gh' }] } }) });
  await env.context.openBundleExportDialog([{ type: 'agent', id: 'a' }, { type: 'agent', id: 'b' }]);
  assert.match(env.calls.toasts[1][0], /^Các định nghĩa khác nhau dùng chung một ID trong gói: .+ gh\. Hãy xuất riêng\.$/);
  env = setup({ lang: 'vi', apiResult: Object.assign(new Error('mcp files'), { code: 'bundle_mcp_files_forbidden', status: 403, body: { items: [{ type: 'mcp', id: 'tracker' }] } }) });
  await env.context.openBundleExportDialog([{ type: 'workflow', id: 'wf' }]);
  assert.match(env.calls.toasts[1][0], /^Tệp chương trình MCP cần quyền sửa: .+ tracker\. Hãy xuất không kèm phụ thuộc/);
  // A selected MCP keeps its files without dependencies too: no such advice.
  env = setup({ lang: 'vi', apiResult: Object.assign(new Error('mcp files'), { code: 'bundle_mcp_files_forbidden', status: 403, body: { items: [{ type: 'mcp', id: 'tracker' }], selectedItems: [{ type: 'mcp', id: 'tracker' }] } }) });
  await env.context.openBundleExportDialog([{ type: 'mcp', id: 'mcp-custom-tracker', name: 'Tracker' }]);
  assert.match(env.calls.toasts[1][0], /^Tệp chương trình MCP cần quyền sửa: .+ tracker\. Chỉ thành viên sửa được MCP này mới xuất được/);
  assert.doesNotMatch(env.calls.toasts[1][0], /không kèm phụ thuộc/);
  env = setup({ lang: 'en', apiResult: Object.assign(new Error('mcp files'), { code: 'bundle_mcp_files_forbidden', status: 403, body: { items: [{ type: 'mcp', id: 'tracker' }], selectedItems: [{ type: 'mcp', id: 'tracker' }] } }) });
  await env.context.openBundleExportDialog([{ type: 'mcp', id: 'mcp-custom-tracker', name: 'Tracker' }]);
  assert.doesNotMatch(env.calls.toasts[1][0], /without dependencies/);
  env = setup({ lang: 'vi', apiResult: secretErr });
  await env.context.openBundleExportDialog([{ type: 'workflow', id: 'wf' }]);
  assert.equal(env.calls.dialogs[1].title, 'Gói chứa bí mật dạng văn bản, không thể xuất');
  assert.match(env.calls.dialogs[1].html, /<code>files\/run.sh<\/code> dòng 3/);
  assert.match(env.calls.dialogs[1].html, /<b>Skill<\/b>/);
  env = setup({ lang: 'vi', apiResult: bundle });
  await env.context.openBundleExportDialog([{ type: 'workflow', id: 'wf' }]);
  assert.equal(env.calls.toasts[1][0], 'Đã xuất 2 tài sản; 1 bí mật cần cấu hình lại khi nhập');

  // While an export runs, a second one does not start another request.
  let release;
  env = setup({ apiResult: bundle, apiGate: new Promise(r => { release = r; }) });
  const first = env.context.exportBundle([{ type: 'workflow', id: 'wf' }], true);
  assert.equal(await env.context.exportBundle([{ type: 'workflow', id: 'wf' }], true), null);
  assert.equal(env.calls.api.length, 1);
  assert.deepEqual(env.calls.toasts.at(-1), ['正在导出资产包，请稍候', 'info']);
  release();
  assert.equal(await first, bundle);
  // Finished: a new export is allowed again.
  await env.context.exportBundle([{ type: 'workflow', id: 'wf' }], true);
  assert.equal(env.calls.api.length, 2);

  // More than the server limit (bundleExportMaxItems=200): no dialog, no request, a clear message.
  const many = Array.from({ length: 201 }, (_, i) => ({ type: 'rule', id: 'r' + i }));
  env = setup({ lang: 'en', apiResult: bundle });
  assert.equal(await env.context.openBundleExportDialog(many), null);
  assert.equal(env.calls.dialogs.length, 0);
  assert.equal(env.calls.api.length, 0);
  assert.deepEqual(env.calls.toasts[0], ['At most 200 assets can be exported at once; 201 are selected. Filter the list first, then export.', 'err', 8000]);
  // Exactly at the limit still exports.
  env = setup({ apiResult: bundle });
  await env.context.openBundleExportDialog(many.slice(0, 200));
  assert.equal(env.calls.api[0][1].items.length, 200);

  // Plan D4: "include sandbox" only for a LOOP with a fixed, non-default
  // sandbox; unchecked by default, sent as includeSandbox when checked.
  const loops = [
    { id: 'wf-sb', name: 'SB', sandboxProfileId: 'sb-docker' },
    { id: 'wf-auto', name: 'Auto', sandboxProfileId: 'sb-docker', autoSelectSandbox: true },
    { id: 'wf-default', name: 'Default', sandboxProfileId: 'generic-docker' },
  ];
  env = setup({ lang: 'vi', apiResult: bundle, workflows: loops });
  await env.context.openBundleExportDialog([{ type: 'workflow', id: 'wf-sb' }]);
  assert.match(env.calls.dialogs[0].html, /<input type="checkbox" name="bundleIncludeSandbox"> <span>Kèm sandbox<\/span>/);
  assert.equal(env.calls.api[0][1].includeSandbox, undefined, 'unchecked by default');
  env = setup({ apiResult: bundle, workflows: loops, checkSandbox: true });
  await env.context.openBundleExportDialog([{ type: 'workflow', id: 'wf-sb' }]);
  assert.equal(env.calls.api[0][1].includeSandbox, true);
  for (const id of ['wf-auto', 'wf-default', 'missing']) {
    env = setup({ apiResult: bundle, workflows: loops, checkSandbox: true });
    await env.context.openBundleExportDialog([{ type: 'workflow', id }]);
    assert.doesNotMatch(env.calls.dialogs[0].html, /bundleIncludeSandbox/, id);
    assert.equal(env.calls.api[0][1].includeSandbox, undefined, id);
  }
  // Review 4d816afc F16: a sandbox only on a nested LOOP (any depth) still
  // offers "include sandbox", with a note that it needs dependencies.
  const nested = [
    { id: 'parent', name: 'Parent', nodes: [{ id: 'n1', type: 'sop', sopWorkflowId: 'mid' }] },
    { id: 'mid', name: 'Mid', nodes: [{ id: 'n2', type: 'sop', sopWorkflowId: 'child' }, { id: 'n3', type: 'sop', sopWorkflowId: 'parent' }] },
    { id: 'child', name: 'Child', sandboxProfileId: 'sb-docker' },
    { id: 'plain', name: 'Plain', nodes: [{ id: 'n4', type: 'sop', sopWorkflowId: 'wf-default' }, { id: 'n5', type: 'agent', agentId: 'a' }] },
  ].concat(loops);
  env = setup({ lang: 'en', apiResult: bundle, workflows: nested, checkSandbox: true });
  await env.context.openBundleExportDialog([{ type: 'workflow', id: 'parent' }]);
  assert.match(env.calls.dialogs[0].html, /name="bundleIncludeSandbox"/);
  assert.match(env.calls.dialogs[0].html, /Sandboxes of nested LOOPs also need Include dependencies\./);
  assert.equal(env.calls.api[0][1].includeSandbox, true);
  env = setup({ lang: 'en', apiResult: bundle, workflows: nested });
  await env.context.openBundleExportDialog([{ type: 'workflow', id: 'wf-sb' }]);
  assert.doesNotMatch(env.calls.dialogs[0].html, /nested LOOPs/, 'own sandbox only: no nested note');
  env = setup({ apiResult: bundle, workflows: nested, checkSandbox: true });
  await env.context.openBundleExportDialog([{ type: 'workflow', id: 'plain' }]);
  assert.doesNotMatch(env.calls.dialogs[0].html, /bundleIncludeSandbox/, 'nested default sandbox only');
  assert.equal(env.calls.api[0][1].includeSandbox, undefined);
  assert.equal(env.context.bundleTypeLabel('sandbox'), '沙箱');
  assert.equal(env.context.bundleIsDefaultSandbox(' Generic-Docker '), true);

  assert.equal(env.context.bundleFileName([{ id: 'x', name: '  ../a b  ' }]), 'a-b.loopforge-bundle.json');
  console.log('bundles export ok');
})().catch(err => { console.error(err); process.exit(1); });
