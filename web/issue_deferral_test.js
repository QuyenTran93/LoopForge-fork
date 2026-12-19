// Deferred LOOPs (plan 2026-12-10 D6): an issue whose newest task is deferred
// carries issue.deferral from the server and shows "Deferred – waiting for
// #n… (k/3), reruns automatically" with a link to the deferred run. Task and
// run lists label status "deferred" on its own, never as a failure.
const assert = require('assert');
const fs = require('fs');
const vm = require('vm');
const path = require('path');

const src = fs.readFileSync(process.argv[2], 'utf8');
function slice(from, to) {
  const start = src.indexOf(from);
  assert.ok(start >= 0, `${from} not found`);
  const end = src.indexOf(to, start);
  assert.ok(end > start, `${to} not found after ${from}`);
  return src.slice(start, end);
}
function fn(name) {
  const start = src.search(new RegExp(`\\n(async )?function ${name}\\(`));
  assert.ok(start >= 0, `${name} not found`);
  const rest = src.slice(start + 1);
  const end = rest.search(/\n(async function |function |const |let |var |\/\/ )/);
  return end > 0 ? rest.slice(0, end) : rest;
}

const escapeHTML = v => String(v ?? '').replace(/[&<>'"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', "'": '&#39;', '"': '&quot;' }[c]));
const execution = {};
const ctx = {
  state: { data: { issues: [], projects: [{ id: 'p1', key: 'AF' }] } },
  escapeHTML,
  lfT: (zh, en) => zh,
  issueKeyLabel: i => `AF-${i.number}`,
  issueStatusLabel: s => ({ backlog: '待规划', todo: '待处理', in_progress: '进行中' }[s] || s),
  issueExecution: i => execution[i.id] || {},
  issueManuallyClosed: () => false, issueTrackerClosed: () => false, issueMergedDelivery: () => false,
  gongfengIssueClosed: () => false, deliveryLocked: () => false, deliveryLockedLabel: () => '',
  conversationWorkspaceIssue: () => false, issueExecutionBlocked: () => '', isGhostRun: () => false,
  issueClarifying: () => false, clarificationNeedsConfirm: () => false, issueLaneStage: () => null,
  issueNestedWaitingStage: () => null, issueWithoutSOP: () => false, latestIssueTask: () => null,
  runNodeForDisplay: (r, n) => n, issueHasFailedNode: r => Object.values(r?.nodes || {}).some(n => n.status === 'failed'),
  runFailurePhase: () => '', runAwaitsConfirmation: () => false, runHasFailedStep: () => false,
};
ctx.latestIssueRun = i => (execution[i.id] || {}).run;
vm.createContext(ctx);
vm.runInContext(slice('function issueStatusCompleted(', 'function closedTrackerHint('), ctx);
ctx.RUN_BADGE_TONES = { info: 'info', ok: 'success', err: 'error', warn: 'warn', neutral: 'neutral' };
ctx.runIsGroupMode = () => false;
ctx.runWorkspaceReclaimed = () => false;
for (const name of ['normalizeRunStatus', 'runStatus', 'runDisplayStatus', 'runDisplayStatusClass', 'taskStatusLabel',
  'runIsDeferred', 'runYieldPending', 'runYielded', 'runIsUrgent', 'runPriorityChipHTML', 'runIconSlot', 'runIdleCollaboration', 'runStatusTone', 'runStatusBadgeHTML',
  'issueRunHealth', 'issueCurrentStage', 'issueOutcome', 'issueStageTone', 'issueChildren', 'issueRelationChips']) {
  vm.runInContext(fn(name), ctx);
}

const B = { id: 'b', projectId: 'p1', number: 2, title: '登录接口', status: 'in_progress' };
const plain = { id: 'a', projectId: 'p1', number: 1, title: '登录页', status: 'todo' };
const deferral = { taskId: 'task-1', runId: 'run-def', at: '2026-12-15T00:00:00Z', count: 2,
  waitFor: [{ id: 'b', number: 2, title: '登录接口', status: 'in_progress', relation: 'dependency' }] };
const deferred = { ...plain, deferral };
ctx.state.data.issues = [B, plain];
const cancelledRun = { id: 'run-def', status: 'cancelled', deferral: { nodeId: 'implement', reason: 'needs #2', waitFor: ['b'] }, nodes: { implement: { status: 'cancelled' } } };

// Issue without deferral: nothing changes.
assert.strictEqual(ctx.issueDeferral(plain), null);
assert.strictEqual(ctx.issueDeferralBadgeHTML(plain), '');
assert.strictEqual(ctx.issueRunDeferred(plain, null), false);
execution.a = { run: { id: 'run-x', status: 'cancelled', nodes: { implement: { status: 'cancelled' } } } };
assert.strictEqual(ctx.issueCurrentStage(plain).key, 'attention', 'a manual cancel still reads as cancelled');
assert.ok(!ctx.issueRelationChips(plain).includes('已延期'));

// Issue with deferral: badge, run link and its own stage.
assert.strictEqual(ctx.issueDeferralText(deferred), '已延期 – 等待 AF-2（第 2/3 次），完成后自动重跑');
execution.a = { run: cancelledRun };
const badge = ctx.issueDeferralBadgeHTML(deferred);
assert.ok(badge.includes('已延期 – 等待 AF-2（第 2/3 次），完成后自动重跑'), badge);
assert.ok(badge.includes('data-open-run="run-def"') && badge.includes('查看延期的运行'), badge);
assert.ok(badge.includes('title="AF-2 登录接口（进行中）"'), badge);
execution.a = { run: cancelledRun };
let stage = ctx.issueCurrentStage(deferred);
assert.strictEqual(stage.key, 'deferred');
assert.strictEqual(stage.label, '已延期');
assert.strictEqual(JSON.stringify(ctx.issueStageTone(stage)), JSON.stringify({ tone: 'info', icon: 'clock' }));
assert.notStrictEqual(ctx.issueRunHealth(deferred), 'attention', 'a deferral is not a failure');
assert.strictEqual(ctx.issueOutcome(deferred).key, 'deferred');
assert.ok(ctx.issueRelationChips(deferred).includes('已延期'));
// Without the run loaded the server field alone is enough.
execution.a = {};
assert.strictEqual(ctx.issueCurrentStage(deferred).key, 'deferred');
// A newer rerun that is running is not shown as deferred.
execution.a = { run: { id: 'run-new', status: 'running', nodes: { implement: { status: 'running' } } } };
assert.strictEqual(ctx.issueRunDeferred(deferred, execution.a.run), false);
// A stale deferral (newer run already started) shows neither the badge nor the list chip.
assert.strictEqual(ctx.issueDeferralBadgeHTML(deferred), '', 'stale deferral hides the badge');
assert.ok(!ctx.issueRelationChips(deferred).includes('已延期'), 'stale deferral hides the list chip');
execution.a = { run: { id: 'run-old', status: 'cancelled', nodes: {} } };
assert.strictEqual(ctx.issueDeferralBadgeHTML(deferred), '', 'a manually cancelled newer run is not the deferral');
execution.a = {};
assert.ok(ctx.issueDeferralBadgeHTML(deferred).includes('data-open-run="run-def"'), 'server field alone shows the badge');

// More than three requirements waited for are cut with "…".
const many = { ...plain, deferral: { ...deferral, count: 1, waitFor: [2, 3, 4, 5].map(n => ({ id: `i${n}`, number: n, title: `t${n}`, status: 'todo' })) } };
assert.strictEqual(ctx.issueDeferralText(many), '已延期 – 等待 AF-2、AF-3、AF-4…（第 1/3 次），完成后自动重跑');

// Task and run lists label deferred apart from cancelled/failed.
assert.strictEqual(ctx.taskStatusLabel('deferred'), '已延期');
assert.strictEqual(ctx.taskStatusLabel('failed'), '失败');
assert.strictEqual(ctx.runDisplayStatus(cancelledRun), '已延期');
assert.strictEqual(ctx.runDisplayStatusClass(cancelledRun), 'deferred');
assert.strictEqual(ctx.runDisplayStatus({ status: 'cancelled' }), '已取消');
assert.strictEqual(ctx.runDisplayStatusClass({ status: 'cancelled' }), 'cancelled');
// The runs list badge shows deferred with its own label, clock icon and info tone.
const deferredBadge = ctx.runStatusBadgeHTML(cancelledRun);
assert.ok(deferredBadge.includes('>已延期</span>') || deferredBadge.endsWith('已延期</span>'), deferredBadge);
assert.ok(deferredBadge.includes('data-run-icon="clock"') && deferredBadge.includes('data-tone="info"'), deferredBadge);
assert.ok(deferredBadge.includes('data-status="deferred"') && !deferredBadge.includes('已取消'), deferredBadge);
const cancelledBadge = ctx.runStatusBadgeHTML({ status: 'cancelled' });
assert.ok(cancelledBadge.includes('已取消') && cancelledBadge.includes('data-run-icon="close"') && cancelledBadge.includes('data-tone="neutral"'), cancelledBadge);

// Urgent priority: yielding and yielded runs get their own badge; urgent runs a red bolt chip.
const yieldingBadge = ctx.runStatusBadgeHTML({ status: 'running', yieldRequestedBy: 'run-u' });
assert.ok(yieldingBadge.includes('将让出名额') && yieldingBadge.includes('hui-lamp') && yieldingBadge.includes('data-tone="info"'), yieldingBadge);
const yieldedBadge = ctx.runStatusBadgeHTML({ status: 'queued', yieldCount: 1 });
assert.ok(yieldedBadge.includes('已让出名额') && yieldedBadge.includes('data-run-icon="clock"') && yieldedBadge.includes('data-tone="neutral"'), yieldedBadge);
assert.ok(ctx.runStatusBadgeHTML({ status: 'queued' }).includes('排队中'));
const urgentChip = ctx.runPriorityChipHTML({ priorityRank: 3 });
assert.ok(urgentChip.includes('run-chip-urgent') && urgentChip.includes('data-run-icon="priority-bolt"') && urgentChip.includes('紧急'), urgentChip);
assert.strictEqual(ctx.runPriorityChipHTML({ priorityRank: 2 }), '');
assert.ok(ctx.runPriorityChipHTML({ priorityRank: 3 }, 'run-meta-chip').startsWith('<span class="run-meta-chip run-chip-urgent"'));

// The runs list 已取消 filter leaves deferred runs out; plain cancelled runs stay in.
vm.runInContext(fn('runMatchesFilter'), ctx);
assert.strictEqual(ctx.runMatchesFilter(cancelledRun, 'cancelled'), false, 'deferred run is not listed under cancelled');
assert.strictEqual(ctx.runMatchesFilter({ status: 'cancelled' }, 'cancelled'), true);
assert.strictEqual(ctx.runMatchesFilter({ status: 'canceled' }, 'cancelled'), true);
assert.strictEqual(ctx.runMatchesFilter(cancelledRun, 'all'), true);

// The SOP lane of a deferred run is "deferred", not "attention"; a plain cancelled run still needs attention.
ctx.inferSOPLane = () => 'backend';
ctx.effectiveIssueSOPBindings = () => [{ id: 'sop-default', workflowId: 'wf', order: 1 }];
ctx.plannedSOPNodes = () => [];
for (const name of ['clientIssueLanes', 'collapseSingleSOPLane', 'laneStatusLabel']) vm.runInContext(fn(name), ctx);
const laneOf = (issue, run) => {
  ctx.state.data.workflows = [{ id: 'wf', name: 'Dev' }];
  ctx.state.data.tasks = [];
  ctx.state.data.runs = [{ workflowId: 'wf', executionContext: { issueId: issue.id }, nodes: {}, ...run }];
  return ctx.clientIssueLanes(issue)[0];
};
assert.strictEqual(laneOf(deferred, { id: 'run-def', status: 'cancelled' }).status, 'deferred');
assert.strictEqual(laneOf(plain, { id: 'run-x', status: 'cancelled', deferral: { count: 1 } }).status, 'deferred');
assert.strictEqual(laneOf(plain, { id: 'run-y', status: 'cancelled' }).status, 'attention');
assert.strictEqual(laneOf(deferred, { id: 'run-new', status: 'running' }).status, 'active');
assert.strictEqual(ctx.laneStatusLabel('deferred'), '已延期');
ctx.state.data.runs = [];

// The drawer overview renders the badge; the issue list does not paint it as a failure.
assert.ok(fn('overviewPane').includes('${issueDeferralBadgeHTML(issue)}'), 'drawer shows the deferral badge');
assert.ok(fn('issueRow').includes('!issueRunDeferred(i,run)'), 'list row is not marked failed');
assert.ok(fn('issueKanbanCard').includes('!issueRunDeferred(i,run)'), 'kanban card is not marked failed');

// The multi-SOP lane card swaps 重新触发 for the auto-rerun hint while that lane's run is deferred.
const laneCards = fn('sopPane');
assert.ok(laneCards.includes('const trigger=laneDeferred?deferredWaitHint(issue):'), 'deferred lane hides its retrigger');
assert.ok(laneCards.includes('issueRunDeferred(issue,laneRun):lane.latestRunId===deferral.runId'), 'lane deferral is tied to the lane run');

// A deferred issue offers no manual trigger (its rerun is automatic); a plain cancelled one still does.
ctx.issueProjectWritable = () => true;
vm.runInContext(fn('triggerSOPButton'), ctx);
execution.a = { run: { id: 'run-def', status: 'cancelled', nodes: {} } };
const deferredTrigger = ctx.triggerSOPButton(deferred);
assert.ok(!deferredTrigger.includes('data-dispatch-issue') && deferredTrigger.includes('完成后自动重跑'), deferredTrigger);
assert.ok(ctx.triggerSOPButton(plain).includes('data-dispatch-issue'), 'plain cancelled issue keeps the trigger');
execution.a = {};
assert.ok(!ctx.triggerSOPButton(deferred).includes('data-dispatch-issue'), 'deferral alone hides the trigger');
assert.ok(fn('overviewPane').includes("normalizeRunStatus(run?.status)==='cancelled')actions=triggerSOPButton(issue)"), 'cancelled branch goes through triggerSOPButton');

// The issue list/kanban action button follows the same rule: view only, never 触发.
vm.runInContext(fn('issueActionButtons'), ctx);
execution.a = {};
const deferredActions = ctx.issueActionButtons(deferred);
assert.ok(!deferredActions.includes('data-trigger-issue') && deferredActions.includes('data-open-issue="a"'), deferredActions);
assert.ok(ctx.issueActionButtons(plain).includes('data-trigger-issue'), 'plain issue without a run keeps 触发');
execution.a = { run: cancelledRun };
const deferredRunActions = ctx.issueActionButtons(deferred);
assert.ok(!deferredRunActions.includes('data-trigger-issue') && deferredRunActions.includes('data-view-run="run-def"'), deferredRunActions);
execution.a = {};

// Vietnamese + English copy.
for (const [file, global] of [['i18n-vi.js', 'LF_I18N_VI'], ['i18n-en.js', 'LF_I18N_EN']]) {
  const win = {};
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, file), 'utf8'), { window: win });
  for (const key of ['已延期', '已延期，等待前置需求', '查看延期的运行', '已延期 – 等待 %s（第 %s/%s 次），完成后自动重跑', '已延期（第 %s/%s 次），完成后自动重跑']) {
    const value = win[global][key];
    assert.ok(typeof value === 'string' && value && !/[㐀-鿿]/.test(value), `missing ${file} for ${key}`);
  }
}
const vi = {};
vm.runInNewContext(fs.readFileSync(path.join(__dirname, 'i18n-vi.js'), 'utf8'), { window: vi });
assert.strictEqual(vi.LF_I18N_VI['已延期'], 'Đã hoãn');

console.log('issue deferral ok');
