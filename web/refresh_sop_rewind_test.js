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
function el(id) {
  return {id, hidden: true, textContent: '', value: '', innerHTML: '', className: '', attrs: {}, onchange: null, onclick: null,
    setAttribute(k, v) { this.attrs[k] = v; }, removeAttribute(k) { delete this.attrs[k]; }};
}
const preview = {
  upToDate: false, blocked: true, code: 'routing_decision', message: 'cannot refresh SOP after a routing decision (vote-route)',
  routedNodes: ['vote-route'], defaultRewindTo: 'vote-route',
  rewindCandidates: [
    {nodeId: 'spec', name: 'Spec', resets: ['spec', 'implement', 'vote-route', 'ci-gate']},
    {nodeId: 'implement', name: 'Implement', resets: ['implement', 'vote-route', 'ci-gate']},
    {nodeId: 'vote-route', name: 'Vote route', resets: ['vote-route', 'ci-gate']},
  ],
};
const run = {id: 'run-1', status: 'waiting', workflowId: 'wf', workflowSnapshot: {version: 1, revision: 1, nodes: [{id: 'ci-gate', name: 'CI gate'}, {id: 'vote-route', name: 'Vote route'}]}};
function context({previewResult = preview, postError = null, dialog = d => d.value(true)} = {}) {
  const ids = ['#confirmModal', '#rerunFromNodeFields', '#rewindRefreshFields', '#rewindRefreshNode', '#rewindRefreshResets', '#rerunFromNodeContext', '#rerunFromNodeContextFields', '#rerunFromNodeHint', '#confirmTitle', '#confirmMessage', '#confirmOkBtn', '#confirmCancelBtn', '#confirmAltBtn', '#approvalsView'];
  const nodes = Object.fromEntries(ids.map(id => [id, el(id)]));
  nodes['#approvalsView'].classList = {contains: () => false};
  const calls = [], toasts = [], dialogs = [], confirms = [], actions = [];
  const ctx = {
    nodes, calls, toasts, dialogs, confirms, actions, console,
    state: {data: {workflows: [{id: 'wf', version: 2, revision: 1}], runs: [run]}, selectedRun: null, drawerOpen: false},
    $: sel => nodes[sel] || null,
    lfT: (zh, en, vi) => { assert.ok(typeof en === 'string' && en && typeof vi === 'string' && vi, 'every new string has en and vi: ' + zh); return en; },
    escapeHTML: v => String(v),
    setConfirmIcon: () => {},
    toast: (msg, type) => toasts.push([msg, type]),
    afConfirm: async opt => { confirms.push(opt); return true; },
    refreshIssues: async () => {}, refreshRuns: async () => {}, renderApprovals: async () => {}, renderRunDetail: () => {}, openIssueDetail: () => {},
    runAction: (...args) => actions.push(args),
    confirmPromiseResolve: null,
    api: async (url, opts = {}) => {
      calls.push([url, opts.method || 'GET', opts.body ? JSON.parse(opts.body) : undefined]);
      if (url === '/api/runs/run-1') return run;
      if (url.endsWith('/refresh-sop') && (opts.method || 'GET') === 'GET') return previewResult;
      if (url.endsWith('/refresh-sop') && opts.method === 'POST' && !opts.body && postError) throw postError;
      return {ok: true};
    },
  };
  ctx.afOpenDialog = async setup => {
    const opened = setup();
    const snapshot = {title: nodes['#confirmTitle'].textContent, message: nodes['#confirmMessage'].textContent, select: nodes['#rewindRefreshNode'].value, options: nodes['#rewindRefreshNode'].innerHTML,
      resets: nodes['#rewindRefreshResets'].textContent, alt: !nodes['#confirmAltBtn'].hidden, rewindShown: !nodes['#rewindRefreshFields'].hidden};
    dialogs.push(snapshot);
    nodes['#rerunFromNodeContext'].value = '  CI moved  ';
    return dialog(opened, ctx);
  };
  vm.createContext(ctx);
  for (const name of ['refreshSOPPreview', 'rewindRefreshAvailable', 'reloadRunAfterSOPRefresh', 'refreshRunSOP', 'rewindNodeName', 'afRewindRefreshDialog', 'openRewindRefreshDialog', 'confirmCancelRun', 'afCancelRunDialog']) {
    vm.runInContext(source(name), ctx);
  }
  return ctx;
}
function same(actual, expected, msg) { assert.equal(JSON.stringify(actual), JSON.stringify(expected), msg); }
async function main() {
  // Blocked preview: the update button opens the rewind dialog with the server default selected.
  const blocked = context();
  await blocked.refreshRunSOP('run-1');
  assert.equal(blocked.confirms.length, 0, 'no plain confirm when the refresh is blocked');
  assert.equal(blocked.dialogs.length, 1);
  assert.equal(blocked.dialogs[0].title, 'Rewind to a node and update the LOOP');
  assert.equal(blocked.dialogs[0].select, 'vote-route', 'default rewind node is preselected');
  assert.ok(blocked.dialogs[0].options.includes('value="spec"') && blocked.dialogs[0].options.includes('value="implement"'));
  assert.ok(blocked.dialogs[0].rewindShown);
  assert.equal(blocked.dialogs[0].resets, 'Will reset: Vote route、CI gate');
  const post = blocked.calls.find(c => c[1] === 'POST');
  same(post, ['/api/runs/run-1/refresh-sop', 'POST', {rewindTo: 'vote-route', reason: 'CI moved'}]);
  assert.equal(blocked.toasts.at(-1)[1], 'ok');

  // Choosing another node sends that node.
  const other = context({dialog: (opened, ctx) => { ctx.nodes['#rewindRefreshNode'].value = 'implement'; ctx.nodes['#rewindRefreshNode'].onchange(); return opened.value(true); }});
  await other.refreshRunSOP('run-1');
  assert.equal(other.calls.find(c => c[1] === 'POST')[2].rewindTo, 'implement');

  // Dismissing the dialog sends nothing.
  const dismissed = context({dialog: opened => opened.value(false)});
  await dismissed.refreshRunSOP('run-1');
  assert.equal(dismissed.calls.filter(c => c[1] === 'POST').length, 0);

  // A plain refresh rejected with 409 opens the dialog instead of only a toast.
  const conflict = Object.assign(new Error('cannot refresh SOP after a routing decision'), {status: 409, code: 'routing_decision', body: preview});
  const racy = context({previewResult: {upToDate: false, blocked: false, code: '', rewindCandidates: []}, postError: conflict});
  await racy.refreshRunSOP('run-1');
  assert.equal(racy.confirms.length, 1, 'unblocked preview keeps the plain confirmation');
  assert.equal(racy.dialogs.length, 1, '409 opens the rewind dialog');
  same(racy.calls.filter(c => c[1] === 'POST').map(c => c[2]), [undefined, {rewindTo: 'vote-route', reason: 'CI moved'}]);

  // A refresh that keeps unchanged routing decisions uses the plain confirmation and says so.
  const remapped = context({previewResult: {upToDate: false, blocked: false, code: 'route_decision_remapped', routedNodes: ['vote-route'], remappedNodes: ['vote-route'], rewindCandidates: []}});
  await remapped.refreshRunSOP('run-1');
  assert.equal(remapped.dialogs.length, 0, 'no rewind dialog when every decision is kept');
  assert.equal(remapped.confirms.length, 1);
  assert.ok(remapped.confirms[0].message.includes('Routing decisions of “Vote route” are kept') && !remapped.confirms[0].message.includes('vote-route'), remapped.confirms[0].message);
  same(remapped.calls.filter(c => c[1] === 'POST').map(c => c[2]), [undefined]);

  // The rewind dialog names only the decisions that block, not the kept ones.
  const mixed = context({previewResult: {...preview, routedNodes: ['route-a', 'vote-route'], remappedNodes: ['route-a']}});
  await mixed.refreshRunSOP('run-1');
  assert.ok(mixed.dialogs[0].message.includes('“Vote route”') && !mixed.dialogs[0].message.includes('route-a'), mixed.dialogs[0].message);

  // Other failures still toast.
  const failing = context({previewResult: {blocked: false, rewindCandidates: []}, postError: Object.assign(new Error('only a stopped run can update its LOOP'), {status: 400})});
  await failing.refreshRunSOP('run-1');
  assert.equal(failing.dialogs.length, 0);
  same(failing.toasts.at(-1), ['only a stopped run can update its LOOP', 'err']);

  // The cancel dialog of a blocked run offers the same rewind, and cancelling still works.
  const viaCancel = context({dialog: (opened, ctx) => {
    if (ctx.dialogs.length === 1) { assert.ok(ctx.dialogs[0].alt, 'cancel dialog shows the rewind action'); ctx.nodes['#confirmAltBtn'].onclick(); return opened.value(false); }
    return opened.value(true);
  }});
  viaCancel.confirmPromiseResolve = () => {};
  await viaCancel.confirmCancelRun(run);
  assert.equal(viaCancel.dialogs.length, 2, 'rewind action opens the rewind dialog');
  assert.equal(viaCancel.actions.length, 0);
  assert.equal(viaCancel.calls.find(c => c[1] === 'POST')[2].rewindTo, 'vote-route');

  const cancelled = context();
  await cancelled.confirmCancelRun(run);
  same(cancelled.actions, [['run-1', 'cancel', {}]]);
  assert.equal(cancelled.calls.filter(c => c[1] === 'POST').length, 0);

  const plainCancel = context({previewResult: {blocked: false, rewindCandidates: []}});
  await plainCancel.confirmCancelRun(run);
  assert.equal(plainCancel.dialogs.length, 0);
  assert.equal(plainCancel.confirms.length, 1);
  same(plainCancel.actions, [['run-1', 'cancel', {}]]);

  // Static strings added to index.html have en and vi dictionary entries.
  const root = path.dirname(process.argv[1] || __filename);
  const html = fs.readFileSync(path.join(root, 'index.html'), 'utf8');
  for (const [file, global] of [['i18n-en.js', 'LF_I18N_EN'], ['i18n-vi.js', 'LF_I18N_VI']]) {
    const win = {};
    vm.runInNewContext(fs.readFileSync(path.join(root, file), 'utf8'), {window: win});
    for (const zh of ['回到哪个节点']) {
      assert.ok(html.includes(zh), zh);
      assert.ok(win[global][zh], `${file} translates ${zh}`);
    }
  }
}
main().catch(err => { console.error(err); process.exit(1); });
