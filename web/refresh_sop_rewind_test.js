// Rewind-then-refresh UI: blocked LOOP updates open the rewind dialog with the
// server's default preselected and post {rewindTo, reason}.
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const assert = require('node:assert/strict');
const bundle = fs.readFileSync(process.argv[2], 'utf8');
function source(name) {
  const match = new RegExp('^(?:async )?function ' + name + '\\(', 'm').exec(bundle);
  assert(match, name);
  const tail = bundle.slice(match.index);
  const next = /\n(?:async )?function |\n(?:let|const) [A-Za-z]/.exec(tail);
  return next ? tail.slice(0, next.index) : tail;
}
function element(extra = {}) {
  return {hidden: true, textContent: '', value: '', className: '', children: [], attrs: {},
    setAttribute(k, v) { this.attrs[k] = v; }, removeAttribute(k) { delete this.attrs[k]; },
    replaceChildren(...kids) { this.children = kids; }, click() { this.onclick && this.onclick(); }, ...extra};
}
const run = {id: 'r1', workflowId: 'wf', status: 'waiting', workflowSnapshot: {id: 'wf', version: 1, revision: 1, nodes: [
  {id: 'spec', name: 'Spec'}, {id: 'vote-route', name: 'Vote route'}, {id: 'ci-gate', name: 'CI gate'}]}, nodes: {}};
const blocked = {upToDate: false, blocked: true, code: 'routing_decision', message: 'cannot refresh SOP after a routing decision', routedNodes: ['vote-route'],
  rewindCandidates: [{nodeId: 'spec', name: 'Spec', resets: ['spec', 'vote-route', 'ci-gate']}, {nodeId: 'vote-route', name: 'Vote route', resets: ['vote-route', 'ci-gate']}],
  defaultRewindTo: 'vote-route'};

function makeContext({preview, postError, confirm = true, dialogOk = true, altClick = false}) {
  const els = {};
  for (const id of ['#confirmModal', '#rewindRefreshFields', '#rewindRefreshNode', '#rewindRefreshResets', '#rewindRefreshReason', '#confirmTitle', '#confirmMessage', '#confirmOkBtn', '#confirmCancelBtn', '#confirmAltWrap', '#confirmAltBtn', '#approvalsView']) els[id] = element();
  els['#approvalsView'].classList = {contains: () => false};
  const calls = {posts: [], toasts: [], confirms: 0, dialogs: [], cancels: 0};
  const ctx = {
    state: {data: {workflows: [{id: 'wf', version: 2, revision: 1}], runs: [run]}, selectedRun: '', drawerOpen: false},
    $: sel => els[sel] || null,
    document: {createElement: () => element()},
    lfT: (zh, en) => en,
    escapeHTML: s => String(s),
    setConfirmIcon: () => {},
    cachedRun: () => run,
    refreshIssues: async () => {}, refreshRuns: async () => {}, renderApprovals: async () => {}, renderRunDetail: () => {}, openIssueDetail: () => {},
    runAction: () => { calls.cancels++; },
    toast: (msg, type) => calls.toasts.push([msg, type]),
    afConfirm: async () => { calls.confirms++; return confirm; },
    afOpenDialog: async setup => {
      const opened = setup();
      calls.dialogs.push({title: els['#confirmTitle'].textContent, selected: els['#rewindRefreshNode'].value, options: els['#rewindRefreshNode'].children.map(o => o.value), resets: els['#rewindRefreshResets'].textContent, altShown: !els['#confirmAltWrap'].hidden});
      if (altClick && !els['#confirmAltWrap'].hidden) { els['#confirmCancelBtn'].onclick = () => {}; els['#confirmAltBtn'].onclick(); return opened.value(false); }
      els['#rewindRefreshReason'].value = 'new CI step';
      return opened.value(dialogOk);
    },
    api: async (p, opts = {}) => {
      if (p === '/api/runs/r1' ) return run;
      if (p === '/api/runs/r1/refresh-sop' && (!opts.method || opts.method === 'GET')) return preview;
      if (p === '/api/runs/r1/refresh-sop' && opts.method === 'POST') {
        calls.posts.push(opts.body ? JSON.parse(opts.body) : null);
        if (postError && !opts.body) { const err = new Error(postError.message); err.code = postError.code; throw err; }
        return {ok: true};
      }
      throw new Error('unexpected ' + p);
    },
  };
  ctx.calls = calls; ctx.els = els;
  vm.createContext(ctx);
  for (const name of ['refreshRunSOPButtonHTML', 'refreshRunSOP', 'afterRunSOPRefreshed', 'loadRefreshSOPPreview', 'rewindableRefreshCode', 'rewindRefreshAvailable', 'rewindBlockedIntro', 'rewindNodeName', 'rewindResetsText', 'afRewindRefreshDialog', 'openRewindRefresh', 'confirmCancelRun']) vm.runInContext(source(name), ctx);
  return ctx;
}

async function main() {
  // Blocked update: dialog opens with the default preselected and posts rewindTo.
  let ctx = makeContext({preview: blocked});
  await ctx.refreshRunSOP('r1');
  assert.equal(ctx.calls.confirms, 0, 'blocked update skips the plain confirm');
  assert.equal(ctx.calls.dialogs.length, 1);
  assert.equal(ctx.calls.dialogs[0].selected, 'vote-route');
  assert.deepEqual(ctx.calls.dialogs[0].options, ['spec', 'vote-route']);
  assert.match(ctx.calls.dialogs[0].resets, /Vote route, CI gate|Vote route、CI gate/);
  assert.deepEqual(ctx.calls.posts, [{rewindTo: 'vote-route', reason: 'new CI step'}]);
  assert.equal(ctx.calls.toasts.at(-1)[1], 'ok');
  assert.ok(ctx.els['#rewindRefreshFields'].hidden, 'fields hidden after close');

  // Dismissing the dialog posts nothing.
  ctx = makeContext({preview: blocked, dialogOk: false});
  await ctx.refreshRunSOP('r1');
  assert.equal(ctx.calls.posts.length, 0);

  // Plain update that hits a 409 routing conflict opens the dialog instead of a toast.
  ctx = makeContext({preview: {upToDate: false, blocked: false, rewindCandidates: []}, postError: {code: 'routing_decision', message: 'cannot refresh SOP after a routing decision'}});
  const previews = [{upToDate: false, blocked: false, rewindCandidates: []}, blocked];
  const api = ctx.api;
  ctx.api = async (p, opts = {}) => (p === '/api/runs/r1/refresh-sop' && !opts.method ? previews.shift() : api(p, opts));
  await ctx.refreshRunSOP('r1');
  assert.equal(ctx.calls.confirms, 1);
  assert.equal(ctx.calls.dialogs.length, 1, '409 opens the rewind dialog');
  assert.deepEqual(ctx.calls.posts, [null, {rewindTo: 'vote-route', reason: 'new CI step'}]);
  assert.ok(!ctx.calls.toasts.some(([, type]) => type === 'err'));

  // Every rewindable blocker code opens the dialog, from the preview or from
  // the plain POST error (400 for pending_route and friends).
  for (const code of ['pending_route', 'pending_conditional_approval', 'missing_route_decision']) {
    ctx = makeContext({preview: {...blocked, code, routedNodes: []}});
    await ctx.refreshRunSOP('r1');
    assert.equal(ctx.calls.dialogs.length, 1, code + ' preview opens the rewind dialog');
    assert.deepEqual(ctx.calls.posts, [{rewindTo: 'vote-route', reason: 'new CI step'}]);
    ctx = makeContext({preview: {blocked: false, rewindCandidates: []}, postError: {code, message: 'blocked'}});
    const queue = [{blocked: false, rewindCandidates: []}, {...blocked, code}];
    const plainApi = ctx.api;
    ctx.api = async (p, opts = {}) => (p === '/api/runs/r1/refresh-sop' && !opts.method ? queue.shift() : plainApi(p, opts));
    await ctx.refreshRunSOP('r1');
    assert.equal(ctx.calls.dialogs.length, 1, code + ' POST error opens the rewind dialog');
    assert.ok(!ctx.calls.toasts.some(([, type]) => type === 'err'), code + ' does not only toast');
  }
  // A blocker no rewind can clear never offers the dialog.
  ctx = makeContext({preview: {...blocked, code: 'loop_incompatible', rewindCandidates: []}});
  await ctx.refreshRunSOP('r1');
  assert.equal(ctx.calls.dialogs.length, 0);

  // Other refresh errors still toast.
  ctx = makeContext({preview: {blocked: false, rewindCandidates: []}, postError: {code: '', message: 'boom'}});
  await ctx.refreshRunSOP('r1');
  assert.deepEqual(ctx.calls.toasts.at(-1), ['boom', 'err']);

  // Cancel dialog of a blocked run offers the rewind action; cancelling still works.
  ctx = makeContext({preview: blocked, altClick: true});
  await ctx.confirmCancelRun(run);
  assert.ok(ctx.calls.dialogs[0].altShown, 'cancel dialog shows rewind action');
  assert.equal(ctx.calls.cancels, 0);
  assert.deepEqual(ctx.calls.posts, [{rewindTo: 'vote-route', reason: 'new CI step'}]);
  ctx = makeContext({preview: blocked});
  await ctx.confirmCancelRun(run);
  assert.equal(ctx.calls.cancels, 1, 'cancel run remains available');
  ctx = makeContext({preview: {blocked: false, rewindCandidates: []}});
  await ctx.confirmCancelRun(run);
  assert.ok(!ctx.calls.dialogs[0].altShown, 'no rewind action when not blocked');

  // Every new static string has English and Vietnamese translations.
  const root = path.join(__dirname);
  const en = fs.readFileSync(path.join(root, 'i18n-en.js'), 'utf8');
  const vi = fs.readFileSync(path.join(root, 'i18n-vi.js'), 'utf8');
  for (const key of ['回到的节点', '原因（可选）', '例如：LOOP 新增了 CI 步骤，需要重新做路由判断', '回到节点并更新 LOOP…']) {
    assert.ok(en.includes(JSON.stringify(key) + ':'), 'en ' + key);
    assert.ok(vi.includes(JSON.stringify(key) + ':'), 'vi ' + key);
  }
  // lfT(zh, en, vi) strings are covered by i18n_vi_check_test.go (TestI18nCoverage).
}
main().catch(err => { console.error(err); process.exit(1); });
