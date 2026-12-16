const fs = require('node:fs');
const vm = require('node:vm');
const path = require('node:path');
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
  return {id, hidden: true, textContent: '', value: '', className: '', placeholder: '', options: [], parentNode: null,
    replaceChildren(...children) { this.options = children; }, insertBefore(child) { this.inserted = child; child.parentNode = this; }, remove() { this.removed = true; }, focus() {}};
}
const run = {id: 'run-1', status: 'waiting', workflowId: 'wf', workflowSnapshot: {id: 'wf', version: 1, revision: 1, nodes: [
  {id: 'implement', name: 'Implement'}, {id: 'vote-route', name: 'Vote route'}, {id: 'ci-gate', name: 'CI gate'}]}, nodes: {}};
const preview = {upToDate: false, blocked: true, code: 'routing_decision', message: 'cannot refresh SOP after a routing decision; start a new run', routedNodes: ['vote-route'],
  rewindCandidates: [{nodeId: 'implement', name: 'Implement', resets: ['implement', 'vote-route', 'ci-gate']}, {nodeId: 'vote-route', name: 'Vote route', resets: ['vote-route', 'ci-gate']}], defaultRewindTo: 'vote-route'};

function harness({previewResult, postError, confirm = true, dialogOk = true, reason = ''}) {
  const ids = ['#confirmModal', '#rerunFromNodeFields', '#refreshRewindFields', '#refreshRewindTarget', '#refreshRewindResets', '#rerunFromNodeContext', '#rerunFromNodeContextFields', '#rerunFromNodeHint', '#confirmTitle', '#confirmMessage', '#confirmOkBtn', '#confirmCancelBtn'];
  const dom = Object.fromEntries(ids.map(id => [id, el(id)]));
  dom['#confirmOkBtn'].parentNode = el('footer');
  const label = el('label');
  label.textContent = '给这次重跑的说明';
  const calls = [], toasts = [], dialogs = [];
  const ctx = {
    state: {data: {workflows: [{id: 'wf', version: 2, revision: 1}], runs: []}, selectedRun: null},
    $: sel => dom[sel] || null,
    document: {querySelector: () => label, createElement: () => el('created')},
    lfT: (zh, en, vi) => { assert.ok(en && vi, `missing en/vi copy for ${zh}`); return en; },
    toast: (m, type) => toasts.push([m, type]),
    setConfirmIcon: () => {},
    afConfirm: async () => { dialogs.push('confirm'); return confirm; },
    afOpenDialog: async setup => {
      const opened = setup();
      dialogs.push({title: dom['#confirmTitle'].textContent, select: dom['#refreshRewindTarget'].value, resets: dom['#refreshRewindResets'].textContent, options: dom['#refreshRewindTarget'].options.map(o => o.value), visible: !dom['#refreshRewindFields'].hidden});
      dom['#rerunFromNodeContext'].value = reason;
      return opened.value(dialogOk);
    },
    api: async (p, opts = {}) => {
      calls.push([p, opts.method || 'GET', opts.body || null]);
      if (p === '/api/runs/run-1' && !opts.method) return run;
      if (p.endsWith('/refresh-sop') && !opts.method) { if (previewResult instanceof Error) throw previewResult; return previewResult; }
      if (p.endsWith('/refresh-sop') && opts.method === 'POST' && !opts.body && postError) throw postError;
      return {ok: true};
    },
    refreshIssues: async () => {}, refreshRuns: async () => {}, renderApprovals: async () => {}, renderRunDetail: () => {}, openIssueDetail: () => {},
    runAction: (...args) => calls.push(['runAction', ...args]),
    refreshRunSOPButtonHTML: () => '<button>update</button>',
    confirmPromiseResolve: null,
  };
  vm.createContext(ctx);
  vm.runInContext(source('refreshRewindOffer').replace(/^function/, "const REFRESH_REWIND_CODES=['routing_decision','pending_route','pending_confirmation','missing_route_decision'];\nfunction"), ctx);
  for (const name of ['refreshRewindResetsText', 'afRefreshRewind', 'afterRefreshRunSOP', 'openRefreshRewind', 'refreshSOPPreview', 'refreshRunSOP', 'afCancelRun', 'confirmCancelRun']) vm.runInContext(source(name), ctx);
  return {ctx, calls, toasts, dialogs, dom};
}

async function main() {
  // Blocked preview: the dialog opens with the default preselected and posts rewindTo.
  let h = harness({previewResult: preview, reason: 'new CI step'});
  await h.ctx.refreshRunSOP('run-1');
  assert.equal(h.dialogs.length, 1);
  assert.equal(h.dialogs[0].title, 'Rewind to a node and update the LOOP');
  assert.equal(h.dialogs[0].select, 'vote-route');
  assert.deepEqual(h.dialogs[0].options, ['implement', 'vote-route']);
  assert.equal(h.dialogs[0].resets, 'Will reset: Vote route, CI gate');
  assert.ok(h.dialogs[0].visible);
  const post = h.calls.find(c => c[1] === 'POST');
  assert.deepEqual(JSON.parse(post[2]), {rewindTo: 'vote-route', reason: 'new CI step'});
  assert.equal(h.toasts.at(-1)[1], 'ok');
  assert.ok(h.dom['#refreshRewindFields'].hidden, 'fields hide again after the dialog closes');
  assert.equal(h.ctx.document.querySelector().textContent, '给这次重跑的说明', 'the shared label is restored');

  // Dismissing the dialog sends nothing.
  h = harness({previewResult: preview, dialogOk: false});
  await h.ctx.refreshRunSOP('run-1');
  assert.equal(h.calls.filter(c => c[1] === 'POST').length, 0);

  // A plain refresh rejected with 409 opens the same dialog instead of a toast.
  const conflict = Object.assign(new Error(preview.message), {status: 409, body: {error: preview.message, ...preview}});
  h = harness({previewResult: new Error('preview unavailable'), postError: conflict});
  await h.ctx.refreshRunSOP('run-1');
  assert.equal(h.dialogs[0], 'confirm');
  assert.equal(h.dialogs[1].select, 'vote-route');
  const posts = h.calls.filter(c => c[1] === 'POST');
  assert.equal(posts.length, 2);
  assert.equal(posts[0][2], null, 'the first update keeps the empty body');
  assert.equal(JSON.parse(posts[1][2]).rewindTo, 'vote-route');
  assert.ok(!h.toasts.some(t => t[1] === 'err'));

  // Not blocked: the original confirm-and-post flow is kept.
  h = harness({previewResult: {upToDate: false, blocked: false, code: '', rewindCandidates: []}});
  await h.ctx.refreshRunSOP('run-1');
  assert.deepEqual(h.dialogs, ['confirm']);
  assert.equal(h.calls.filter(c => c[1] === 'POST').length, 1);

  // Blocked without candidates explains why instead of opening the dialog.
  h = harness({previewResult: {...preview, rewindCandidates: [], defaultRewindTo: '', rewindBlockedReason: 'workspace reclaimed'}});
  await h.ctx.refreshRunSOP('run-1');
  assert.equal(h.dialogs.length, 0);
  assert.ok(h.toasts.at(-1)[0].includes('workspace reclaimed'));

  // The cancel dialog of a blocked run offers the rewind; cancelling stays available.
  h = harness({previewResult: preview});
  h.ctx.afOpenDialog = async setup => {
    const opened = setup();
    const alt = h.dom['#confirmOkBtn'].parentNode.inserted;
    assert.ok(alt, 'rewind action is offered');
    assert.equal(alt.textContent, 'Rewind to a node and update the LOOP');
    alt.onclick();
    return opened.value(false);
  };
  let reopened = null;
  h.ctx.openRefreshRewind = async (r, offer) => { reopened = offer; };
  await h.ctx.confirmCancelRun(run);
  assert.equal(reopened?.defaultRewindTo, 'vote-route');
  assert.ok(!h.calls.some(c => c[0] === 'runAction'));
  h.ctx.afOpenDialog = async setup => setup().value(true);
  await h.ctx.confirmCancelRun(run);
  assert.ok(h.calls.some(c => c[0] === 'runAction' && c[2] === 'cancel'));

  // Every new dictionary label has English and Vietnamese copy.
  const read = f => fs.readFileSync(path.join(__dirname, f), 'utf8');
  const html = read('index.html');
  assert.ok(html.includes('id="refreshRewindTarget"'));
  for (const file of ['i18n-en.js', 'i18n-vi.js']) {
    const dict = read(file);
    for (const key of ['回到节点', '回到节点并更新 LOOP', '回退并更新', '回退原因（可选）']) assert.ok(dict.includes(`"${key}":`), `${file} misses ${key}`);
  }
}
main().catch(err => { console.error(err); process.exit(1); });
