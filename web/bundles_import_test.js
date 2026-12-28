// Import wizard of app/bundles.js against the fake DOM (hui_fake_dom.js):
// each step renders, the bundle is sent verbatim, decisions/secrets/target
// in the request, blocked items lock the wizard, errors are worded per
// language, success refreshes the lists.
const assert = require('node:assert/strict');
const path = require('node:path');
const { createDOM } = require('./hui_fake_dom');

const RAW = '{ "formatVersion": 1, "kind": "loopforge.bundle",\n  "manifest": {"assets": [{"type":"workflow","id":"wf","name":"Main LOOP","root":true},{"type":"agent","id":"dev","name":"Dev"},{"type":"mcp","id":"gh","name":"GitHub"}]},\n  "checksum": "sha256:abc" }';

function setup({ lang = 'vi', projects, sandboxes } = {}) {
  const dom = createDOM();
  const { window: w, document } = dom;
  // The fake DOM has addEventListener only; app code also assigns on* handlers.
  const proto = Object.getPrototypeOf(Object.getPrototypeOf(document.createElement('input')));
  for (const type of ['click', 'change', 'input', 'submit', 'keydown']) {
    Object.defineProperty(proto, 'on' + type, {
      configurable: true,
      get() { return this['_on' + type] || null; },
      set(fn) {
        if (this['_on' + type]) this.removeEventListener(type, this['_on' + type]);
        this['_on' + type] = fn;
        if (fn) this.addEventListener(type, fn);
      },
    });
  }
  dom.html('<button id="importAgentBundle" hidden></button><button id="importAssetBundle" hidden></button><div id="bundleImportModal" class="modal"><form id="bundleImportForm"></form></div>');
  const calls = { api: [], toasts: [], confirms: [], renders: [], views: [] };
  const queue = [];
  let confirmAnswer = true;
  Object.assign(w, {
    state: {
      projectFilter: 'p1', mcpScope: 'project',
      data: {
        projects: projects || [{ id: 'p1', name: 'Alpha' }, { id: 'p2', name: 'Beta' }, { id: 'ro', name: 'Read only' }],
        sandboxes: sandboxes || [{ id: 'sb1', name: 'Docker', projectId: 'p1' }, { id: 'sb2', name: 'Other', projectId: 'p2' }],
        agents: [], workflows: [], rules: [], skills: [], mcpServers: [],
      },
    },
    $: sel => document.querySelector(sel),
    $$: sel => document.querySelectorAll(sel),
    lfT: (zh, en, vi) => (lang === 'vi' ? vi || zh : lang === 'en' ? en || zh : zh),
    escapeHTML: v => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    issueProjectWritable: id => id !== 'ro',
    toast: (...args) => { calls.toasts.push(args); return () => {}; },
    afConfirm: async opt => { calls.confirms.push(opt); return confirmAnswer; },
    afOpenDialog: async () => null,
    renderAgents: () => calls.renders.push('agents'),
    renderSOPCatalog: () => calls.renders.push('sops'),
    renderAssets: () => calls.renders.push('assets'),
    renderMCPManagement: () => calls.renders.push('mcp'),
    switchView: name => calls.views.push(name),
    api: (url, opts = {}) => {
      calls.api.push({ url, body: opts.body, method: opts.method });
      const next = queue.shift();
      if (!next) return Promise.resolve([]);
      return typeof next === 'function' ? next() : next instanceof Error ? Promise.reject(next) : Promise.resolve(next);
    },
  });
  dom.load(path.join(__dirname, 'app/bundles.js'));
  const form = () => document.querySelector('#bundleImportForm');
  const q = sel => form().querySelector(sel);
  const qa = sel => form().querySelectorAll(sel);
  const pane = step => q(`[data-bundle-step="${step}"]`);
  const change = (el, value) => {
    if (value !== undefined) { if (el.type === 'checkbox') el.checked = value; else el.value = value; }
    el.dispatchEvent(new dom.Event('change', { bubbles: true }));
  };
  const typeInto = (el, value) => { el.value = value; el.dispatchEvent(new dom.Event('input', { bubbles: true })); };
  const flush = async (ms = 0) => { dom.advance(ms); await dom.settle(); await dom.settle(); };
  const file = (text = RAW, name = 'main.loopforge-bundle.json', size) => ({ name, size: size ?? text.length, text: async () => text });
  const lastBody = () => { const c = calls.api.filter(c => c.url.startsWith('/api/bundles/import')).at(-1); return c && { url: c.url, raw: c.body, json: JSON.parse(c.body) }; };
  const s = () => dom.run('bundleImport');
  return { s, dom, w, document, calls, queue, q, qa, pane, change, typeInto, flush, file, lastBody, form, setConfirm: v => { confirmAnswer = v; } };
}

const conflictPlan = {
  items: [
    { type: 'workflow', id: 'wf', name: 'Main LOOP', targetId: 'wf', status: 'reserved', reasons: ['wf belongs to a generic template'] },
    { type: 'agent', id: 'dev', name: 'Dev', targetId: 'dev', status: 'conflict', reasons: [] },
    { type: 'mcp', id: 'gh', name: 'GitHub', targetId: 'gh', status: 'create', reasons: [] },
  ],
  secrets: [], requirements: [], warnings: [], ok: false,
};

(async () => {
  // ---- Step 1: toolbar button opens the wizard; file read locally ----
  let t = setup();
  t.w.bindBundleImportButton(t.document.querySelector('#importAgentBundle'), 'agent');
  const button = t.document.querySelector('#importAgentBundle');
  assert.equal(button.hidden, false);
  assert.match(button.textContent, /Nhập gói/);
  button.click();
  assert.ok(t.document.querySelector('#bundleImportModal').classList.contains('open'));
  assert.equal(t.s().defaultType, 'agent');
  assert.equal(t.pane('file').hidden, false);
  assert.equal(t.pane('target').hidden, true);
  assert.equal(t.q('#bundleImportFile').getAttribute('accept'), '.json,application/json');
  assert.equal(t.q('[data-bundle-import-next]').disabled, true, 'no file: Next is disabled');
  assert.equal(t.calls.api.length, 0);
  // A read-only current project hides the button.
  t.w.state.projectFilter = 'ro';
  t.w.bindBundleImportButton(button, 'agent');
  assert.equal(button.hidden, true);
  t.w.state.projectFilter = 'p1';
  // Rule/skill button is hidden on tabs without bundle support.
  t.w.bindBundleImportButton(t.document.querySelector('#importAssetBundle'), '', false);
  assert.equal(t.document.querySelector('#importAssetBundle').hidden, true);

  // Not JSON: a message under the picker, nothing sent.
  await t.w.bundleImportReadFile(t.file('not json'));
  assert.equal(t.q('#bundleImportFileError').hidden, false);
  assert.match(t.q('#bundleImportFileError').textContent, /không phải JSON hợp lệ/);
  assert.equal(t.q('[data-bundle-import-next]').disabled, true);
  // Over 64 MiB: refused before reading.
  await t.w.bundleImportReadFile(t.file('{}', 'big.json', (64 << 20) + 1));
  assert.equal(t.q('#bundleImportFileError').textContent, 'big.json — Gói vượt quá giới hạn 64 MiB nên không thể nhập.');
  assert.equal(t.calls.api.length, 0);

  await t.w.bundleImportReadFile(t.file('\uFEFF' + RAW));
  assert.equal(t.q('#bundleImportFileError').hidden, true);
  // The file name is listed by hui-upload; the summary only counts assets.
  assert.equal(t.q('#bundleImportFileSummary').textContent, 'LOOP 1 · Vai trò 1 · MCP 1');
  assert.equal(t.q('[data-bundle-import-next]').disabled, false);

  // ---- Step 2: destination; preview is asked with the verbatim bundle ----
  t.queue.push(conflictPlan);
  t.q('[data-bundle-import-next]').click();
  assert.equal(t.pane('target').hidden, false);
  const projectOptions = t.qa('#bundleImportProject option').map(o => o.value);
  assert.deepEqual(projectOptions, ['p1', 'p2'], 'only writable projects');
  assert.equal(t.q('#bundleImportProject').value, 'p1');
  assert.ok(t.q('#bundleImportMcpScope'), 'MCP scope shown for a bundle with MCP');
  assert.deepEqual(t.qa('#bundleImportSandbox option').map(o => o.value), ['__auto__', 'sb1'], 'auto + sandboxes of the target project');
  await t.flush(0);
  let body = t.lastBody();
  assert.equal(body.url, '/api/bundles/import/preview');
  assert.ok(body.raw.startsWith('{"bundle":' + RAW + ','), 'bundle is the file text, BOM stripped, not re-serialized');
  assert.deepEqual(body.json.target, { projectId: 'p1', mcpScope: 'project', autoSelectSandbox: true });
  assert.equal(body.json.decisions, undefined);

  // Changing the target asks again (debounced: two changes, one request).
  t.queue.push(conflictPlan);
  t.change(t.q('#bundleImportShared'), true);
  t.change(t.q('#bundleImportMcpScope'), 'personal');
  await t.flush(100);
  const before = t.calls.api.length;
  await t.flush(300);
  assert.equal(t.calls.api.length, before + 1 - 0, 'one preview after the debounce');
  body = t.lastBody();
  assert.deepEqual(body.json.target, { projectId: 'p1', shared: true, mcpScope: 'personal', autoSelectSandbox: true });
  t.queue.push(conflictPlan);
  t.change(t.q('#bundleImportSandbox'), 'sb1');
  await t.flush(300);
  assert.equal(t.lastBody().json.target.sandboxProfileId, 'sb1');
  assert.equal(t.lastBody().json.target.autoSelectSandbox, undefined);
  // Another project: sandbox choice resets to auto, options follow the project.
  t.queue.push(conflictPlan);
  t.change(t.q('#bundleImportProject'), 'p2');
  assert.deepEqual(t.qa('#bundleImportSandbox option').map(o => o.value), ['__auto__', 'sb2']);
  await t.flush(300);
  assert.deepEqual(t.lastBody().json.target, { projectId: 'p2', shared: true, mcpScope: 'personal', autoSelectSandbox: true });

  // ---- Step 3: preview table and decisions ----
  t.q('[data-bundle-import-next]').click();
  assert.equal(t.pane('preview').hidden, false);
  const rows = t.qa('tr[data-bundle-item]');
  assert.equal(rows.length, 3);
  assert.equal(rows[1].querySelector('.hui-badge').getAttribute('data-tone'), 'warn');
  assert.match(rows[1].textContent, /ID đã tồn tại/);
  assert.equal(rows[2].querySelector('.hui-badge').getAttribute('data-tone'), 'success');
  const reservedSelect = rows[0].querySelector('[data-bundle-decision]');
  const conflictSelect = rows[1].querySelector('[data-bundle-decision]');
  assert.deepEqual(reservedSelect.options.map(o => o.value), ['', 'skip', 'rename'], 'reserved: no overwrite');
  assert.deepEqual(conflictSelect.options.map(o => o.value), ['', 'skip', 'rename', 'overwrite']);
  assert.equal(rows[2].querySelector('[data-bundle-decision]'), null, 'create: no selector');
  assert.match(t.pane('preview').textContent, /cần chọn cách xử lý/);
  assert.equal(t.q('[data-bundle-import-next]').disabled, true, 'undecided conflicts lock the wizard');

  // Rename: suggested <id>-copy, sent as decisions["agent/dev"].
  const renamedPlan = { ...conflictPlan, items: [conflictPlan.items[0], { ...conflictPlan.items[1], status: 'rename', targetId: 'dev-copy' }, conflictPlan.items[2]] };
  t.queue.push(renamedPlan);
  t.change(conflictSelect, 'rename');
  const renameInput = t.q('[data-bundle-rename="agent/dev"]');
  assert.equal(renameInput.value, 'dev-copy');
  await t.flush(300);
  assert.deepEqual(t.lastBody().json.decisions, { 'agent/dev': { action: 'rename', newId: 'dev-copy' } });
  // Typed new ID replaces it; the row keeps its selector after the status changed.
  t.queue.push(renamedPlan);
  t.typeInto(t.q('[data-bundle-rename="agent/dev"]'), ' dev-2 ');
  await t.flush(300);
  assert.deepEqual(t.lastBody().json.decisions, { 'agent/dev': { action: 'rename', newId: 'dev-2' } });
  assert.ok(t.q('tr[data-bundle-item="agent/dev"] [data-bundle-decision]'), 'decided row keeps its selector');
  assert.equal(t.q('tr[data-bundle-item="agent/dev"] [data-bundle-decision]').value, 'rename');
  // An empty new ID is not sent; an inline error shows.
  const sentBefore = t.calls.api.length;
  t.typeInto(t.q('[data-bundle-rename="agent/dev"]'), '  ');
  await t.flush(300);
  assert.equal(t.calls.api.length, sentBefore);
  assert.equal(t.q('[data-bundle-rename="agent/dev"]').getAttribute('aria-invalid'), 'true');
  t.queue.push(renamedPlan);
  t.typeInto(t.q('[data-bundle-rename="agent/dev"]'), 'dev-2');
  await t.flush(300);

  // A stale preview answer (an older request finishing last) is dropped.
  let releaseOld;
  t.queue.push(() => new Promise(r => { releaseOld = () => r({ ...conflictPlan, ok: false }); }));
  t.change(t.q('tr[data-bundle-item="workflow/wf"] [data-bundle-decision]'), 'skip');
  await t.flush(300);
  const okPlan = { items: [{ ...conflictPlan.items[0], status: 'skip' }, renamedPlan.items[1], conflictPlan.items[2]], secrets: [{ ref: 'gh.headers.Authorization', assetType: 'mcp', assetId: 'gh', field: 'headers', name: 'Authorization', hint: 'Bearer token' }, { ref: 'gh.environment.TOKEN', assetType: 'mcp', assetId: 'gh', field: 'environment', name: 'TOKEN' }], requirements: [], warnings: ['rule r has a long line'], ok: true };
  t.queue.push(okPlan);
  t.change(t.q('tr[data-bundle-item="workflow/wf"] [data-bundle-decision]'), 'skip');
  await t.flush(300);
  releaseOld();
  await t.flush(0);
  assert.equal(t.s().plan.ok, true, 'older answer ignored');
  assert.deepEqual(t.lastBody().json.decisions, { 'agent/dev': { action: 'rename', newId: 'dev-2' }, 'workflow/wf': { action: 'skip' } });
  assert.match(t.pane('preview').textContent, /rule r has a long line/);
  assert.equal(t.q('[data-bundle-import-next]').disabled, false);

  // ---- Step 4: secrets ----
  t.q('[data-bundle-import-next]').click();
  assert.equal(t.pane('secrets').hidden, false);
  const secretInputs = t.qa('[data-bundle-secret]');
  assert.equal(secretInputs.length, 2);
  assert.equal(secretInputs[0].getAttribute('type'), 'password');
  assert.match(t.pane('secrets').textContent, /Authorization/);
  assert.match(t.pane('secrets').textContent, /Để trống: cần cấu hình lại sau/);
  t.typeInto(secretInputs[0], 's3cret');
  assert.equal(t.qa('.bundle-import-secret-note')[0].hidden, true);
  assert.equal(t.qa('.bundle-import-secret-note')[1].hidden, false);

  // ---- Step 5: confirm and commit ----
  t.q('[data-bundle-import-next]').click();
  assert.equal(t.pane('confirm').hidden, false);
  assert.match(t.pane('confirm').textContent, /1 đã nhập, 1 cần cấu hình lại sau/);
  assert.equal(t.q('[data-bundle-import-commit]').hidden, false);
  assert.equal(t.q('[data-bundle-import-commit]').disabled, false);
  const result = { created: [{ type: 'agent', id: 'dev', targetId: 'dev-2' }, { type: 'mcp', id: 'gh', targetId: 'gh' }], overwritten: [], skipped: [{ type: 'workflow', id: 'wf', targetId: 'wf' }], requirements: [{ kind: 'mcpCredential', assetType: 'mcp', assetId: 'gh', detail: 'configure TOKEN' }, { kind: 'projectCredential', assetType: 'agent', assetId: 'dev', detail: 'github' }, { kind: 'approvers', assetType: 'workflow', assetId: 'wf' }], warnings: [] };
  let releaseCommit;
  t.queue.push(() => new Promise(r => { releaseCommit = () => r(result); }));
  t.form().dispatchEvent(new t.dom.Event('submit', { bubbles: true }));
  assert.equal(t.q('[data-bundle-import-commit]').disabled, true, 'pending commit blocks a double submit');
  assert.equal(t.q('[data-bundle-import-commit]').textContent, 'Đang nhập…');
  t.form().dispatchEvent(new t.dom.Event('submit', { bubbles: true }));
  assert.equal(t.calls.api.filter(c => c.url === '/api/bundles/import').length, 1);
  body = t.lastBody();
  assert.equal(body.url, '/api/bundles/import');
  assert.deepEqual(body.json.secrets, { 'gh.headers.Authorization': 's3cret' }, 'empty secrets are not sent');
  releaseCommit();
  await t.flush(0);
  assert.deepEqual(t.calls.toasts.at(-1), ['Đã nhập: tạo 2, ghi đè 0, bỏ qua 1', 'ok', 8000]);
  assert.deepEqual(t.calls.api.slice(-2).map(c => c.url).sort(), ['/api/agents', '/api/mcp-servers']);
  assert.deepEqual([...t.calls.renders].sort(), ['agents', 'mcp']);
  assert.equal(t.s().secrets && Object.keys(t.s().secrets).length, 0, 'secrets dropped after commit');
  // Requirements stay on screen with links.
  assert.equal(t.pane('done').hidden, false);
  const links = t.qa('[data-bundle-import-link]');
  assert.deepEqual(links.map(a => a.dataset.bundleImportLink), ['mcp', 'projectCredentials']);
  assert.match(t.pane('done').textContent, /Người duyệt/);
  links[0].click();
  await t.flush(0);
  assert.deepEqual(t.calls.views, ['mcp']);
  assert.equal(t.s(), null);
  assert.equal(t.document.querySelector('#bundleImportModal').classList.contains('open'), false);
  assert.equal(t.calls.confirms.length, 0, 'closing after success does not ask');

  // ---- Missing / forbidden lock the import ----
  t = setup({ lang: 'en' });
  t.w.openBundleImportWizard({ defaultType: 'rule' });
  await t.w.bundleImportReadFile(t.file());
  t.queue.push({ items: [{ type: 'agent', id: 'dev', name: 'Dev', targetId: 'dev', status: 'missing', reasons: ['rule lint is neither in the bundle nor in the target'] }, { type: 'mcp', id: 'gh', targetId: 'gh', status: 'forbidden', reasons: ['no permission to overwrite'] }], secrets: [], requirements: [], warnings: [], ok: false });
  t.q('[data-bundle-import-next]').click();
  await t.flush(0);
  t.q('[data-bundle-import-next]').click();
  assert.match(t.pane('preview').textContent, /rule lint is neither in the bundle nor in the target/);
  assert.match(t.pane('preview').textContent, /2 assets cannot be imported/);
  assert.equal(t.q('tr[data-status="missing"] .hui-badge').getAttribute('data-tone'), 'error');
  assert.equal(t.q('tr[data-status="forbidden"] .hui-badge').getAttribute('data-tone'), 'error');
  assert.equal(t.q('[data-bundle-import-next]').disabled, true);
  t.w.bundleImportGo(1);
  assert.equal(t.s().step, 'preview', 'cannot move past a blocked preview');
  assert.equal(await t.w.bundleImportCommit(), null);
  assert.equal(t.calls.api.filter(c => c.url === '/api/bundles/import').length, 0);
  // Closing with a loaded file asks; cancelling the question keeps the wizard.
  t.setConfirm(false);
  t.q('[data-bundle-import-close]').click();
  await t.flush(0);
  assert.equal(t.calls.confirms.length, 1);
  assert.ok(t.s());
  t.setConfirm(true);
  await t.w.closeBundleImportWizard();
  assert.equal(t.s(), null);

  // ---- Errors: checksum / format / 413 go back to the file step ----
  for (const [lang, code, status, expected] of [
    ['vi', 'bundle_checksum_mismatch', 400, 'Checksum của gói không khớp: tệp đã bị sửa hoặc hỏng sau khi xuất. Hãy xuất lại gói gốc.'],
    ['en', 'bundle_checksum_mismatch', 400, 'The bundle checksum does not match: the file was changed or damaged after export. Export the original bundle again.'],
    ['zh', 'bundle_checksum_mismatch', 400, '资产包校验和不匹配：文件在导出后被修改或已损坏。请重新导出原始资产包。'],
    ['vi', 'bundle_asset_checksum_mismatch', 400, 'Checksum của gói không khớp: tệp đã bị sửa hoặc hỏng sau khi xuất. Hãy xuất lại gói gốc.'],
    ['vi', 'bundle_format_unsupported', 400, 'Tệp không phải gói LoopForge hoặc phiên bản định dạng không được hỗ trợ. Hãy xuất lại bằng phiên bản LoopForge hiện tại.'],
    ['en', 'bundle_format_unsupported', 400, 'This is not a LoopForge bundle, or its format version is not supported. Export it again with the current LoopForge version.'],
    ['zh', 'bundle_format_unsupported', 400, '这不是 LoopForge 资产包，或格式版本不受支持。请用当前版本的 LoopForge 重新导出。'],
    ['vi', 'bundle_too_large', 413, 'Gói vượt quá giới hạn 64 MiB nên không thể nhập.'],
    ['en', '', 413, 'The bundle exceeds the 64 MiB limit and cannot be imported.'],
    ['zh', 'bundle_too_large', 413, '资产包超过 64 MiB 上限，无法导入。'],
  ]) {
    t = setup({ lang });
    t.w.openBundleImportWizard({ defaultType: 'workflow' });
    await t.w.bundleImportReadFile(t.file());
    t.queue.push(Object.assign(new Error('{"raw":"server text"}'), { code, status, body: {} }));
    t.q('[data-bundle-import-next]').click();
    await t.flush(0);
    assert.equal(t.s().step, 'file', `${lang} ${code}`);
    assert.equal(t.pane('file').hidden, false);
    assert.equal(t.q('#bundleImportFileError').textContent, 'main.loopforge-bundle.json — ' + expected, `${lang} ${code}`);
    assert.doesNotMatch(t.q('#bundleImportFileError').textContent, /raw|server text/);
    assert.equal(t.q('[data-bundle-import-next]').disabled, true, 'the file must be chosen again');
  }

  // Other preview errors: a banner with retry; 5xx never shows raw text.
  t = setup({ lang: 'en' });
  t.w.openBundleImportWizard({ defaultType: 'mcp' });
  t.w.state.mcpScope = 'personal';
  await t.w.bundleImportReadFile(t.file());
  t.queue.push(Object.assign(new Error("Error 1146: Table 'lf.x' doesn't exist"), { code: 'bundle_import_failed', status: 500 }));
  t.q('[data-bundle-import-next]').click();
  await t.flush(0);
  const alert = t.q('.bundle-import-alert');
  assert.equal(alert.hidden, false);
  assert.equal(alert.querySelector('span').textContent, 'Could not check the bundle because of a server error. Retry, or try again later.');
  assert.equal(t.q('[data-bundle-import-next]').disabled, true, 'no preview yet: Next stays locked');
  t.queue.push({ ...conflictPlan, ok: true, items: [conflictPlan.items[2]] });
  alert.querySelector('[data-bundle-import-retry]').click();
  await t.flush(0);
  assert.equal(t.q('.bundle-import-alert').hidden, true);
  assert.equal(t.s().plan.ok, true);

  // 409 on commit: the plan from the body replaces the preview.
  t.q('[data-bundle-import-next]').click(); // → preview
  t.q('[data-bundle-import-next]').click(); // → confirm (no secrets step)
  assert.equal(t.s().step, 'confirm');
  assert.equal(t.q('[data-bundle-step-tab="secrets"]').classList.contains('is-skipped'), true);
  t.queue.push(Object.assign(new Error('blocked'), { code: 'bundle_import_blocked', status: 409, body: { plan: conflictPlan } }));
  await t.w.bundleImportCommit();
  assert.equal(t.s().step, 'preview');
  assert.equal(t.qa('tr[data-bundle-item]').length, 3);
  assert.match(t.calls.toasts.at(-1)[0], /unresolved conflicts/);
  // Without requirements a successful commit just closes.
  t.queue.push({ ...conflictPlan, ok: true, items: [conflictPlan.items[2]] });
  t.change(t.q('tr[data-bundle-item="agent/dev"] [data-bundle-decision]'), 'overwrite');
  await t.flush(300);
  assert.deepEqual(t.lastBody().json.decisions, { 'agent/dev': { action: 'overwrite' } });
  t.q('[data-bundle-import-next]').click();
  t.queue.push({ created: [], overwritten: [{ type: 'agent', id: 'dev', targetId: 'dev' }], skipped: [], requirements: [], warnings: [] });
  await t.w.bundleImportCommit();
  assert.equal(t.s(), null);
  assert.deepEqual(t.calls.toasts.at(-1), ['Import done: 0 created, 1 overwritten, 0 skipped', 'ok', 8000]);

  // Projects loaded after the wizard opened: the shown project is the one sent.
  t = setup({ projects: [] });
  t.w.openBundleImportWizard({ defaultType: 'agent' });
  assert.equal(t.s().target.projectId, '');
  t.w.state.data.projects = [{ id: 'p1', name: 'Alpha' }];
  await t.w.bundleImportReadFile(t.file());
  t.queue.push(conflictPlan, conflictPlan);
  t.q('[data-bundle-import-next]').click();
  await t.flush(0);
  assert.equal(t.q('#bundleImportProject').value, 'p1');
  assert.equal(t.lastBody().json.target.projectId, 'p1');

  // ---- Rework round 1 (UI/UX F1, F2, L1, L2) ----
  t = setup();
  const sidebar = t.document.createElement('aside');
  t.document.body.appendChild(sidebar);
  // At runtime the modal sits inside the app shell, next to the page.
  const shell = t.document.createElement('div'), page = t.document.createElement('main');
  t.document.body.appendChild(shell);
  shell.appendChild(page);
  shell.appendChild(t.document.querySelector('#bundleImportModal'));
  const opener = t.document.querySelector('#importAgentBundle');
  opener.focus();
  t.w.openBundleImportWizard({ defaultType: 'agent' });
  // F1c: the page behind is inert while the wizard is open; modals are not.
  assert.equal(sidebar.inert, true, 'background inert');
  assert.equal(t.document.querySelector('#bundleImportModal').inert, false);
  assert.equal(shell.inert, false, 'an ancestor of the modal is never inert');
  assert.equal(page.inert, true, 'the page next to the modal is inert');
  await t.w.bundleImportReadFile(t.file());
  // F1b: every step change moves focus into the new pane.
  t.queue.push(conflictPlan);
  t.q('[data-bundle-import-next]').click();
  await t.flush(0);
  await t.flush(0); // the focus pass queued by the preview's render
  assert.ok(t.document.activeElement === t.q('#bundleImportProject'), 'focus on the first destination control');
  t.q('[data-bundle-import-next]').click();
  await t.flush(0);
  // L1: with no secrets the step bar numbers the shown steps 1..4.
  assert.deepEqual(t.qa('[data-bundle-step-tab] i').map(i => i.textContent), ['1', '2', '3', '–', '4']);
  // F1b: after a Selector pick focus returns to that row's control.
  const sel = t.q('tr[data-bundle-item="agent/dev"] [data-bundle-decision]');
  t.document.body.focus();
  t.queue.push(conflictPlan);
  t.change(sel, 'skip');
  await t.flush(300);
  await t.flush(0);
  assert.ok(t.document.activeElement === t.q('tr[data-bundle-item="agent/dev"] [data-bundle-decision]'), 'focus back on the decision');
  // F2: a preview answer while typing a new ID keeps the same input element
  // (caret and IME composition survive) and still updates the status cells.
  t.queue.push({ ...conflictPlan, items: [conflictPlan.items[0], { ...conflictPlan.items[1], status: 'rename', targetId: 'dev-copy' }, conflictPlan.items[2]] });
  t.change(t.q('tr[data-bundle-item="agent/dev"] [data-bundle-decision]'), 'rename');
  await t.flush(0);
  const input = t.q('[data-bundle-rename="agent/dev"]');
  assert.ok(t.document.activeElement === input, 'rename input focused after choosing rename');
  await t.flush(300);
  t.queue.push({ ...conflictPlan, items: [conflictPlan.items[0], { ...conflictPlan.items[1], status: 'rename', targetId: 'my-dev-copy' }, conflictPlan.items[2]] });
  t.typeInto(input, 'my-dev-copy');
  await t.flush(300);
  assert.ok(t.q('[data-bundle-rename="agent/dev"]') === input, 'input not rebuilt by the preview');
  assert.ok(t.document.activeElement === input);
  assert.match(t.q('tr[data-bundle-item="agent/dev"] .bundle-import-target').textContent, /my-dev-copy/);
  // IME: no preview while composing; the finished word is sent.
  const sentBeforeIme = t.calls.api.length;
  // F4 (review): composition handlers are listeners, not on* properties
  // (browsers have no oncomposition* properties).
  assert.equal(t.form().oncompositionstart, undefined);
  assert.equal(t.form().oncompositionend, undefined);
  input.dispatchEvent(new t.dom.Event('compositionstart', { bubbles: true }));
  assert.equal(t.s().composing, true, 'compositionstart listener ran');
  const composing = new t.dom.Event('input', { bubbles: true }); composing.isComposing = true;
  input.value = 'my-dev-cop'; input.dispatchEvent(composing);
  await t.flush(300);
  assert.equal(t.calls.api.length, sentBeforeIme, 'no preview mid-composition');
  t.queue.push(conflictPlan);
  input.dispatchEvent(new t.dom.Event('compositionend', { bubbles: true }));
  assert.equal(t.s().composing, false, 'compositionend listener ran');
  await t.flush(300);
  assert.equal(t.lastBody().json.decisions['agent/dev'].newId, 'my-dev-cop');
  // Closing restores the background and the opener's focus.
  await t.w.closeBundleImportWizard({ force: true });
  assert.equal(sidebar.inert, false, 'background restored');
  assert.equal(page.inert, false);
  assert.ok(t.document.activeElement === opener);

  // L2: Retry after a failed import repeats the import, not the preview.
  t = setup({ lang: 'en' });
  t.w.openBundleImportWizard({ defaultType: 'mcp' });
  await t.w.bundleImportReadFile(t.file());
  t.queue.push({ ...conflictPlan, ok: true, items: [conflictPlan.items[2]] });
  t.q('[data-bundle-import-next]').click();
  await t.flush(0);
  t.q('[data-bundle-import-next]').click();
  t.q('[data-bundle-import-next]').click();
  assert.equal(t.s().step, 'confirm');
  assert.match(t.pane('confirm').textContent, /MCP scope/);
  t.queue.push(Object.assign(new Error('boom'), { status: 500 }));
  await t.w.bundleImportCommit();
  assert.match(t.q('.bundle-import-alert span').textContent, /Could not import the bundle/);
  t.queue.push({ created: [{ type: 'mcp', id: 'gh', targetId: 'gh' }], overwritten: [], skipped: [], requirements: [], warnings: [] });
  t.q('[data-bundle-import-retry]').click();
  await t.flush(0);
  assert.equal(t.calls.api.filter(c => c.url === '/api/bundles/import').length, 2, 'retry re-sends the import');
  assert.equal(t.s(), null);

  // F1 (review): a preview answer for an older file or older choices never
  // replaces the plan of the current ones.
  t = setup({ lang: 'en' });
  t.w.openBundleImportWizard({ defaultType: 'agent' });
  await t.w.bundleImportReadFile(t.file());
  let releaseOldFile;
  t.queue.push(() => new Promise(resolve => { releaseOldFile = () => resolve(conflictPlan); }));
  t.q('[data-bundle-import-next]').click();
  await t.flush(0);
  assert.equal(t.s().loading, true, 'first preview in flight');
  await t.w.bundleImportReadFile(t.file(RAW.replace('"Dev"', '"Dev 2"'), 'second.json'));
  assert.equal(t.s().loading, false, 'new file: no preview pending');
  releaseOldFile();
  await t.flush(0);
  assert.equal(t.s().plan, null, 'answer for the old file dropped');
  assert.equal(t.s().fileName, 'second.json');
  // Choices changed while a preview is in flight: only the latest lands.
  t.s().step = 'target';
  let releaseOldChoice;
  t.queue.push(() => new Promise(resolve => { releaseOldChoice = () => resolve(conflictPlan); }));
  await t.w.scheduleBundleImportPreview(0);
  await t.flush(0);
  t.w.bundleImportFieldChange(Object.assign(t.q('[name="bundleShared"]'), { checked: true }));
  const latestPlan = { ...conflictPlan, ok: true, items: [conflictPlan.items[2]] };
  releaseOldChoice();
  await t.flush(0);
  assert.equal(t.s().plan, null, 'answer for the old choices dropped while the new one waits');
  t.queue.push(latestPlan);
  await t.flush(300);
  await t.flush(0);
  assert.equal(t.s().plan.ok, true, 'the latest preview applied');
  assert.equal(t.lastBody().json.target.shared, true);

  // F2 (review): changing the destination project drops conflict decisions.
  t = setup({ lang: 'en' });
  t.w.openBundleImportWizard({ defaultType: 'agent' });
  await t.w.bundleImportReadFile(t.file());
  t.queue.push(conflictPlan);
  t.q('[data-bundle-import-next]').click();
  await t.flush(0);
  t.q('[data-bundle-import-next]').click();
  await t.flush(0);
  t.queue.push(conflictPlan);
  t.change(t.q('tr[data-bundle-item="agent/dev"] [data-bundle-decision]'), 'overwrite');
  await t.flush(300);
  assert.deepEqual(t.lastBody().json.decisions, { 'agent/dev': { action: 'overwrite' } });
  t.q('[data-bundle-import-prev]').click();
  await t.flush(0);
  t.queue.push({ ...conflictPlan, ok: true, items: [conflictPlan.items[0], { ...conflictPlan.items[1], status: 'create' }, conflictPlan.items[2]] });
  t.change(t.q('#bundleImportProject'), 'p2');
  assert.equal(Object.keys(t.s().decisions).length, 0, 'decisions cleared');
  assert.equal(Object.keys(t.s().decidable).length, 0, 'conflict selectors cleared');
  await t.flush(300);
  assert.equal(t.lastBody().json.target.projectId, 'p2');
  assert.equal(t.lastBody().json.decisions, undefined, 'no decision for another project sent');

  // F5 (review): changing the MCP scope drops MCP conflict decisions only.
  t = setup({ lang: 'en' });
  t.w.openBundleImportWizard({ defaultType: 'mcp' });
  await t.w.bundleImportReadFile(t.file());
  const mcpConflictPlan = { ...conflictPlan, items: [conflictPlan.items[0], conflictPlan.items[1], { ...conflictPlan.items[2], status: 'conflict' }] };
  t.queue.push(mcpConflictPlan);
  t.q('[data-bundle-import-next]').click();
  await t.flush(0);
  t.q('[data-bundle-import-next]').click();
  await t.flush(0);
  t.queue.push(mcpConflictPlan);
  t.change(t.q('tr[data-bundle-item="mcp/gh"] [data-bundle-decision]'), 'overwrite');
  await t.flush(300);
  t.queue.push(mcpConflictPlan);
  t.change(t.q('tr[data-bundle-item="agent/dev"] [data-bundle-decision]'), 'overwrite');
  await t.flush(300);
  assert.deepEqual(t.lastBody().json.decisions, { 'mcp/gh': { action: 'overwrite' }, 'agent/dev': { action: 'overwrite' } });
  t.q('[data-bundle-import-prev]').click();
  await t.flush(0);
  t.queue.push({ ...mcpConflictPlan, items: [conflictPlan.items[0], conflictPlan.items[1], conflictPlan.items[2]] });
  t.change(t.q('#bundleImportMcpScope'), 'personal');
  assert.equal(t.s().decisions['mcp/gh'], undefined, 'MCP decision cleared');
  assert.equal(t.s().decidable['mcp/gh'], undefined, 'MCP conflict selector cleared');
  assert.equal(t.s().decisions['agent/dev']?.action, 'overwrite', 'agent decision kept');
  await t.flush(300);
  assert.equal(t.lastBody().json.target.mcpScope, 'personal');
  assert.deepEqual(t.lastBody().json.decisions, { 'agent/dev': { action: 'overwrite' } }, 'no MCP decision for the other scope sent');

  // F3 (review): a rejectedReq secret / new ID / target keeps the file.
  for (const [reason, step] of [
    ['the value of secret "mcp/gh#token" exceeds 65536 bytes', 'commit'],
    ['the newId of decision "agent/dev" exceeds 128 bytes', 'preview'],
    ['target.mcpScope must be project or personal', 'preview'],
  ]) {
    t = setup({ lang: 'en' });
    t.w.openBundleImportWizard({ defaultType: 'mcp' });
    await t.w.bundleImportReadFile(t.file());
    const rejectedReq = Object.assign(new Error(reason), { code: 'bundle_invalid_request', status: 400, body: {} });
    if (step === 'preview') {
      t.queue.push(rejectedReq);
      t.q('[data-bundle-import-next]').click();
      await t.flush(0);
      assert.equal(t.s().step, 'target', reason);
    } else {
      t.queue.push({ ...conflictPlan, ok: true, items: [conflictPlan.items[2]] });
      t.q('[data-bundle-import-next]').click();
      await t.flush(0);
      t.q('[data-bundle-import-next]').click();
      t.q('[data-bundle-import-next]').click();
      t.queue.push(rejectedReq);
      await t.w.bundleImportCommit();
      assert.equal(t.s().step, 'confirm', reason);
    }
    assert.equal(t.s().text.length > 0, true, `file kept: ${reason}`);
    assert.equal(t.s().fileError, '');
    assert.equal(t.q('.bundle-import-alert span').textContent, `The import request was rejected: ${reason}`);
  }
  // A bundle_invalid_request about the file itself still asks for a new file.
  t = setup({ lang: 'en' });
  t.w.openBundleImportWizard({ defaultType: 'mcp' });
  await t.w.bundleImportReadFile(t.file());
  t.queue.push(Object.assign(new Error('invalid bundle: unexpected end of JSON input'), { code: 'bundle_invalid_request', status: 400, body: {} }));
  t.q('[data-bundle-import-next]').click();
  await t.flush(0);
  assert.equal(t.s().step, 'file');
  assert.equal(t.q('#bundleImportFileError').textContent, 'main.loopforge-bundle.json — The bundle is not valid: invalid bundle: unexpected end of JSON input');

  // ---- Plan D4: a bundle that carries its LOOP's sandbox ----
  const SB_RAW = JSON.stringify({ formatVersion: 1, kind: 'loopforge.bundle',
    manifest: { assets: [{ type: 'workflow', id: 'wf', name: 'Main LOOP', root: true }, { type: 'sandbox', id: 'sb-docker', name: 'Docker build' }],
      secrets: [{ ref: 'sandbox.sb-docker.environment.PATH_EXTRA', assetType: 'sandbox', assetId: 'sb-docker', field: 'environment', name: 'PATH_EXTRA' }] },
    assets: { workflows: [{ id: 'wf', name: 'Main LOOP', sandboxProfileId: 'sb-docker' }], sandboxes: [{ id: 'sb-docker', name: 'Docker build', driver: 'docker' }] },
    checksum: 'x' });
  t = setup({ lang: 'en' });
  t.w.openBundleImportWizard({ defaultType: 'sandbox' });
  await t.w.bundleImportReadFile(t.file(SB_RAW));
  assert.equal(t.q('#bundleImportFileSummary').textContent, 'LOOP 1 · Sandbox 1');
  t.queue.push({ items: [
    { type: 'workflow', id: 'wf', name: 'Main LOOP', targetId: 'wf', status: 'create', reasons: [] },
    { type: 'sandbox', id: 'sb-docker', name: 'Docker build', targetId: 'sb-docker', status: 'create', reasons: [] },
  ], secrets: [{ ref: 'sandbox.sb-docker.environment.PATH_EXTRA', assetType: 'sandbox', assetId: 'sb-docker', field: 'environment', name: 'PATH_EXTRA', provided: false }], requirements: [], warnings: [], ok: true });
  t.q('[data-bundle-import-next]').click();
  // The bundled sandbox is the default choice; nothing is sent for it.
  assert.deepEqual(t.qa('#bundleImportSandbox option').map(o => o.value), ['__bundle__', '__auto__', 'sb1']);
  assert.equal(t.q('#bundleImportSandbox').value, '__bundle__');
  assert.match(t.q('#bundleImportSandboxHint').textContent, /carries the LOOP sandbox/);
  await t.flush(0);
  assert.deepEqual(t.lastBody().json.target, { projectId: 'p1' });
  // Choosing a target sandbox sends it (it wins over the bundled one).
  t.queue.push(t.s().plan);
  t.change(t.q('#bundleImportSandbox'), 'sb1');
  await t.flush(300);
  assert.deepEqual(t.lastBody().json.target, { projectId: 'p1', sandboxProfileId: 'sb1' });
  t.queue.push(t.s().plan);
  t.change(t.q('#bundleImportSandbox'), '__bundle__');
  await t.flush(300);
  assert.deepEqual(t.lastBody().json.target, { projectId: 'p1' });
  // Changing project keeps the bundled sandbox as the default.
  t.w.bundleImportSetProject('p2');
  assert.equal(t.s().target.sandbox, '__bundle__');
  assert.equal(t.w.bundleImportRequirementLink({ kind: 'secret', assetType: 'sandbox', assetId: 'sb-docker' }).view, 'sandboxes');
  // The Share help names sandboxes: import shares them too.
  assert.match(t.q('#bundleImportSharedHint').textContent, /sandboxes \(with their environment values\)/);
  // "Open sandbox" opens the imported sandbox (at its renamed ID) in the
  // destination project, not in the current one.
  const opened = [];
  t.w.openProjectSandbox = (projectId, id) => { opened.push([projectId, id]); return Promise.resolve(true); };
  Object.assign(t.s(), { step: 'done', result: { created: [{ type: 'sandbox', id: 'sb-docker', targetId: 'sb-docker-copy' }], overwritten: [], skipped: [],
    requirements: [{ kind: 'secret', assetType: 'sandbox', assetId: 'sb-docker', detail: 'PATH_EXTRA' }], warnings: [] } });
  t.w.renderBundleImport();
  const sandboxLink = t.q('[data-bundle-import-link="sandboxes"]');
  assert.equal(sandboxLink.textContent, 'Open sandbox');
  assert.equal(sandboxLink.getAttribute('href'), '#/sandboxes/sb-docker-copy');
  sandboxLink.click();
  await t.flush(0);
  assert.deepEqual(opened, [['p2', 'sb-docker-copy']]);
  assert.deepEqual(t.calls.views, [], 'no switch to the current project list');
  assert.equal(t.s(), null);
  // The sandbox list refreshes after an import that wrote one.
  await t.w.refreshAfterBundleImport({ created: [{ type: 'sandbox', id: 'sb-docker' }], overwritten: [] });
  assert.ok(t.calls.api.some(c => c.url === '/api/sandboxes'));
  assert.ok(t.calls.renders.includes('assets'));
  // A bundle whose LOOP has no bundled sandbox keeps "Let Agent choose".
  t = setup({ lang: 'en' });
  t.w.openBundleImportWizard({});
  await t.w.bundleImportReadFile(t.file(RAW));
  assert.equal(t.s().target.sandbox, '__auto__');

  // F3: a bundle mixing LOOPs with and without a bundled sandbox keeps the
  // bundled one and asks for a fallback that only applies to the others.
  const MIXED_RAW = JSON.stringify({ ...JSON.parse(SB_RAW),
    assets: { workflows: [{ id: 'wf', name: 'Main LOOP', sandboxProfileId: 'sb-docker' }, { id: 'wf2', name: 'Other LOOP', sandboxProfileId: '' }], sandboxes: [{ id: 'sb-docker', name: 'Docker build', driver: 'docker' }] } });
  t = setup({ lang: 'en' });
  t.w.openBundleImportWizard({ defaultType: 'sandbox' });
  await t.w.bundleImportReadFile(t.file(MIXED_RAW));
  const mixedPlan = { items: [
    { type: 'workflow', id: 'wf', name: 'Main LOOP', targetId: 'wf', status: 'create', reasons: [] },
    { type: 'workflow', id: 'wf2', name: 'Other LOOP', targetId: 'wf2', status: 'create', reasons: [] },
    { type: 'sandbox', id: 'sb-docker', name: 'Docker build', targetId: 'sb-docker', status: 'overwrite', reasons: [] },
  ], secrets: [], requirements: [], warnings: [], ok: true };
  t.queue.push(mixedPlan);
  t.q('[data-bundle-import-next]').click();
  assert.equal(t.q('#bundleImportSandbox').value, '__bundle__');
  assert.deepEqual(t.qa('#bundleImportSandboxFallback option').map(o => o.value), ['__auto__', 'sb1']);
  assert.match(t.q('#bundleImportSandboxFallbackHint').textContent, /Some LOOPs in the bundle carry no sandbox/);
  await t.flush(0);
  assert.deepEqual(t.lastBody().json.target, { projectId: 'p1', keepBundledSandbox: true, autoSelectSandbox: true });
  t.queue.push(mixedPlan);
  t.change(t.q('#bundleImportSandboxFallback'), 'sb1');
  await t.flush(300);
  assert.deepEqual(t.lastBody().json.target, { projectId: 'p1', keepBundledSandbox: true, sandboxProfileId: 'sb1' });
  // Choosing a sandbox for every LOOP hides the fallback and sends no flag.
  t.queue.push(mixedPlan);
  t.change(t.q('#bundleImportSandbox'), '__auto__');
  await t.flush(300);
  assert.equal(t.q('#bundleImportSandboxFallback'), null);
  assert.deepEqual(t.lastBody().json.target, { projectId: 'p1', autoSelectSandbox: true });
  t.queue.push(mixedPlan);
  t.change(t.q('#bundleImportSandbox'), '__bundle__');
  await t.flush(300);
  assert.ok(t.q('#bundleImportSandboxFallback'));
  // F1: the confirm step warns that a sandbox overwrite keeps no revision,
  // and does not promise a revision when only a sandbox is overwritten.
  Object.assign(t.s(), { step: 'confirm', plan: mixedPlan });
  t.w.renderBundleImport();
  const confirmText = t.q('[data-bundle-step="confirm"]').textContent;
  assert.match(t.q('[data-bundle-sandbox-overwrite]').textContent, /Overwriting a sandbox keeps no revision/);
  assert.doesNotMatch(confirmText, /kept in the revision history/);
  assert.match(confirmText, /Sandbox for the other LOOPs/);
  Object.assign(t.s(), { plan: { ...mixedPlan, items: mixedPlan.items.map(i => ({ ...i, status: 'overwrite' })) } });
  t.w.renderBundleImport();
  assert.match(t.q('[data-bundle-step="confirm"]').textContent, /kept in the revision history/);
  assert.ok(t.q('[data-bundle-sandbox-overwrite]'));

  console.log('bundles import ok');
})().catch(err => { console.error(err); process.exit(1); });
