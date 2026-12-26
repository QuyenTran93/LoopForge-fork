// Trigger job dependency section (plan 2026-12-10 D6): requirements waiting
// for prerequisites, prerequisites dispatched ahead (promoted, with run),
// stuck prerequisites and deferred LOOPs that rerun; the promotePrerequisites
// checkbox on the trigger form; the same section in execution history.
const assert = require('assert');
const fs = require('fs');
const vm = require('vm');
const path = require('path');

const src = fs.readFileSync(process.argv[2], 'utf8');
// Top-level function `name` up to the next top-level declaration.
function fn(name) {
  const start = src.search(new RegExp(`\\n(async )?function ${name}\\(`));
  assert.ok(start >= 0, `${name} not found`);
  const rest = src.slice(start + 1);
  const end = rest.search(/\n(async function |function |const |let |var |\/\/ )/);
  return end > 0 ? rest.slice(0, end) : rest;
}

const escapeHTML = v => String(v ?? '').replace(/[&<>'"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', "'": '&#39;', '"': '&quot;' }[c]));
const ctx = {
  state: { data: { issues: [], projects: [{ id: 'p1', key: 'AF' }], runs: [], scheduleJobs: [] } },
  escapeHTML,
  lfT: (zh, en) => zh,
  issueKeyLabel: i => `AF-${i.number}`,
  issueStatusLabel: s => ({ backlog: '待规划', todo: '待处理', in_progress: '进行中', blocked: '已阻塞', done: '已完成' }[s] || s),
  relativeTime: () => '1 分钟前',
  knownTime: v => (v ? new Date(v) : null),
  openedRuns: [],
};
ctx.openRunFromId = id => ctx.openedRuns.push(id);
vm.createContext(ctx);
for (const name of ['issuePrerequisiteIssue', 'issuePrerequisiteLabel', 'findAlignRun', 'conflictBlockHTML',
  'scheduleDependencyBlockers', 'scheduleDependencyIssue', 'scheduleDependencyPrereqHTML', 'scheduleDependencyExtraPrereqs',
  'scheduleDependencyRowHTML', 'scheduleDependencyHTML', 'bindScheduleDependencyRuns', 'scheduleBlockerHTML', 'scheduleBaselineBlockerHTML']) {
  vm.runInContext(fn(name), ctx);
}

const A = { id: 'a', projectId: 'p1', number: 1, title: '登录页', status: 'todo' };
const B = { id: 'b', projectId: 'p1', number: 2, title: '登录接口', status: 'backlog' };
ctx.state.data.issues = [A, B];
const dependency = {
  kind: 'dependency', issueId: 'a', issueNumber: 1, issueTitle: '登录页',
  prerequisites: [
    { id: 'b', number: 2, title: '登录接口', status: 'backlog', relation: 'dependency' },
    { id: 'c', number: 3, title: '子任务', status: 'blocked', relation: 'child' },
  ],
};

// Rendered while lastStatus=success: a successful execution can still leave requirements waiting.
let html = ctx.scheduleBlockerHTML({ projectId: 'p1', lastStatus: 'success', blockers: [dependency], dependencyWaitingTotal: 1 });
assert.ok(html.includes('schedule-dependency-card'), html);
assert.ok(html.includes('等待前置依赖（1）'), html);
assert.ok(html.includes('AF-1 登录页'), html);
assert.ok(html.includes('AF-2 登录接口（待规划）'), html);
assert.ok(html.includes('AF-3 子任务（已阻塞）'), html);
assert.ok(html.includes('· 依赖') && html.includes('· 子需求'), html);
assert.ok(!html.includes('已派发') && !html.includes('卡住') && !html.includes('完成后自动重跑'), html);
assert.ok(!html.includes('还有'), html);
assert.ok(!html.includes('schedule-blocker-card'), 'no baseline card without baseline blockers');

// promoted / stuck / rerun.
const promoted = { ...dependency, rerun: true,
  promoted: [{ issueId: 'b', issueNumber: 2, runId: 'run-17969' }],
  stuck: [{ issueId: 'c', issueNumber: 3, reason: 'prerequisite is blocked' }] };
html = ctx.scheduleDependencyHTML([promoted], 4, 'p1');
assert.ok(html.includes('已派发 · <button type="button" class="schedule-dependency-run" data-open-dependency-run="run-17969"'), html);
assert.ok(html.includes('卡住：<span data-i18n-data>prerequisite is blocked</span>'), html);
assert.ok(html.includes('完成后自动重跑'), html);
// dependencyWaitingTotal larger than the stored blockers.
assert.ok(html.includes('等待前置依赖（4）'), html);
assert.ok(html.includes('还有 3 个需求'), html);

// A promoted prerequisite deeper than the listed ones still gets a row.
html = ctx.scheduleDependencyHTML([{ ...dependency, prerequisites: [dependency.prerequisites[0]], promoted: [{ issueId: 'd', issueNumber: 4, runId: 'run-d' }] }], 0, 'p1');
assert.ok(html.includes('AF-4') && html.includes('data-open-dependency-run="run-d"'), html);

// A requirement skipped for its own reason (an epic child without a responsible
// user) has no prerequisites: the row shows the reason instead of an empty list.
html = ctx.scheduleDependencyHTML([{ kind: 'dependency', issueId: 'e', issueNumber: 5, issueTitle: '子需求', reason: 'project has no Owner <x>' }], 1, 'p1');
assert.ok(html.includes('AF-5 子需求'), html);
assert.ok(html.includes('schedule-dependency-reason') && html.includes('已跳过：<span data-i18n-data>project has no Owner &lt;x&gt;</span>'), html);
assert.ok(!html.includes('schedule-dependency-prereqs'), html);
// With prerequisites the reason stays out of the row (they explain the wait).
html = ctx.scheduleDependencyHTML([{ ...dependency, reason: 'waiting' }], 1, 'p1');
assert.ok(!html.includes('schedule-dependency-reason') && html.includes('schedule-dependency-prereqs'), html);

// Run links open the run.
const buttons = [{ dataset: { openDependencyRun: 'run-17969' } }];
ctx.bindScheduleDependencyRuns({ querySelectorAll: sel => (sel === '[data-open-dependency-run]' ? buttons : []) });
buttons[0].onclick({ stopPropagation() {} });
assert.deepStrictEqual(ctx.openedRuns, ['run-17969']);

// No dependency blockers → nothing.
assert.strictEqual(ctx.scheduleDependencyHTML([], 0, 'p1'), '');
assert.strictEqual(ctx.scheduleBlockerHTML({ projectId: 'p1', lastStatus: 'success', blockers: [] }), '');

// Baseline blockers keep their markup and still need lastStatus=waiting.
const baseline = { repositoryId: 'r1', repositoryName: 'repo', defaultBranch: 'main', integrateBranch: 'integrate', reason: 'conflict' };
html = ctx.scheduleBlockerHTML({ projectId: 'p1', lastStatus: 'waiting', blockers: [baseline, dependency], dependencyWaitingTotal: 1 });
assert.ok(html.startsWith('<div class="schedule-blocker-card"><div class="schedule-blocker-row"><div class="schedule-blocker-text"><b>自动派发已暂停</b><span>repo（main → integrate）</span>'), html);
assert.ok(html.includes('schedule-dependency-card'), html);
assert.strictEqual(ctx.scheduleBlockerHTML({ projectId: 'p1', lastStatus: 'success', blockers: [baseline] }), '');

// Execution history shows the execution's own dependency blockers.
Object.assign(ctx, {
  scheduleExecExpanded: new Set(), scheduleExecIcon: () => '', scheduleExecTriggerLabel: () => '定时触发',
  scheduleExecTimeLabel: () => 't', scheduleExecDurationLabel: () => '1s', scheduleExecUsageDetailHTML: () => '',
});
vm.runInContext(fn('scheduleExecDetailHTML'), ctx);
html = ctx.scheduleExecDetailHTML({ id: 'e1', jobKind: 'trigger', status: 'success', projectId: 'p1', blockers: [promoted], dependencyWaitingTotal: 1, runs: [{ runId: 'run-17969', issueTitle: '登录接口' }] }, 'd1');
assert.ok(html.includes('sched-exec-dependencies') && html.includes('data-open-dependency-run="run-17969"') && html.includes('完成后自动重跑'), html);
html = ctx.scheduleExecDetailHTML({ id: 'e2', jobKind: 'trigger', status: 'success', projectId: 'p1' }, 'd2');
assert.ok(!html.includes('sched-exec-dependencies'), html);
assert.ok(fn('bindScheduleExecList').includes('bindScheduleDependencyRuns'), 'history binds the run links');

// Trigger form: checkbox ↔ promotePrerequisites, hidden for AI jobs (dispatch-only block).
const index = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
const block = index.match(/<div data-schedule-kind="dispatch">\s*<label class="schedule-check"><input type="checkbox" name="promotePrerequisites"[^]*?<\/div>/);
assert.ok(block, 'promotePrerequisites checkbox lives in a dispatch-only block');
assert.ok(block[0].includes('先自动运行前置需求（包括待规划需求）') && block[0].includes('schedule-field-hint'), block[0]);

function fakeEl(value = '') { return { value, checked: false, disabled: false, required: false, options: [], append() {}, validity: { valid: true }, closest: () => null }; }
const elements = {};
const form = { elements: new Proxy(elements, { get: (o, k) => (o[k] ||= fakeEl()) }), querySelectorAll: () => [{ value: 'todo' }], querySelector: () => null };
let saved, error;
Object.assign(ctx, {
  $: sel => (sel === '#scheduleJobForm' ? form : null),
  toast: m => { error = m; }, renderScheduleJobs() {}, closeScheduleJobModal() {}, notificationPayload: () => [],
  scheduleNotificationBindings: [], scheduleAssistantReferences: [], scheduleModalVersion: 0, scheduleEditorKind: 'dispatch',
  api: async (p, o) => { saved = JSON.parse(o.body); return { ...saved, id: 'job' }; },
  resetSharedScheduleVersionEditor() {}, mountNotificationEditor() {}, scheduleJobKind: j => (j.skipDispatch ? 'assistant' : 'dispatch'),
  scheduleIntervalLabel: v => v, scheduleModelAPI: () => null, fillScheduleSessionMode() {}, readScheduleOpenAfterRun: () => false,
  scheduleIssueStatusValues: () => ['todo'], runnableWorkflowOptions: () => [{ id: 'wf', name: 'wf' }], defaultSOPForIssue: () => 'wf',
  syncScheduleJobTiming() {}, syncScheduleJobKind() {}, fillSharedScheduleForm() {}, syncSchedulePromptEditor() {},
  structuredClone: v => JSON.parse(JSON.stringify(v ?? null)), document: { createElement: () => ({}) },
});
for (const name of ['scheduleReferenceIdentity', 'scheduleReferenceIdentities', 'scheduleSavedEnabled', 'fillScheduleJobForm', 'saveScheduleJob']) {
  if (src.includes(`function ${name}(`)) vm.runInContext(fn(name), ctx);
}
(async () => {
  ctx.fillScheduleJobForm({ id: 'job', projectId: 'p1', workflowId: 'wf', promotePrerequisites: true });
  assert.strictEqual(elements.promotePrerequisites.checked, true);
  Object.assign(elements.jobKind, { value: 'dispatch' });
  Object.assign(elements.workflowId, { value: 'wf' });
  Object.assign(elements.scheduleMode, { value: 'interval' });
  Object.assign(elements.intervalSec, { value: '3600' });
  await ctx.saveScheduleJob({ preventDefault() {}, currentTarget: form });
  assert.strictEqual(error, '触发配置已保存');
  assert.strictEqual(saved.promotePrerequisites, true);
  elements.promotePrerequisites.checked = false;
  await ctx.saveScheduleJob({ preventDefault() {}, currentTarget: form });
  assert.strictEqual(saved.promotePrerequisites, false);
  ctx.fillScheduleJobForm({ id: 'job', projectId: 'p1', workflowId: 'wf' });
  assert.strictEqual(elements.promotePrerequisites.checked, false, 'older jobs load unchecked');
  // AI jobs never send it.
  Object.assign(elements.jobKind, { value: 'assistant' });
  Object.assign(elements.name, { value: 'report' });
  Object.assign(elements.assistantPrompt, { value: 'report' });
  elements.promotePrerequisites.checked = true;
  await ctx.saveScheduleJob({ preventDefault() {}, currentTarget: form });
  assert.ok(!Object.hasOwn(saved, 'promotePrerequisites'), JSON.stringify(saved));
  assert.ok(fn('syncScheduleJobKind').includes("promotePrerequisites.disabled=kind==='assistant'"));

  // Vietnamese + English copy for every new string.
  for (const [file, global] of [['i18n-vi.js', 'LF_I18N_VI'], ['i18n-en.js', 'LF_I18N_EN']]) {
    const win = {};
    vm.runInNewContext(fs.readFileSync(path.join(__dirname, file), 'utf8'), { window: win });
    for (const key of ['已派发', '依赖', '卡住：', '完成后自动重跑', '等待前置依赖（%s）', '还有 %s 个需求', '先自动运行前置需求（包括待规划需求）',
      '需求在等前置需求时，本次执行先派发这些前置需求（即使是待规划、不在所选状态里），占用单次触发名额；前置完成后，被延期的需求会自动重跑。']) {
      const value = win[global][key];
      assert.ok(typeof value === 'string' && value && !/[㐀-鿿]/.test(value), `missing ${file} for ${key}`);
    }
  }
  console.log('schedule dependency promotion ok');
})().catch(err => { console.error(err); process.exit(1); });
