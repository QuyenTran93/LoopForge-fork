// Waiting reasons and the "Waiting for prerequisites" state come from the
// server (issue.unmetPrerequisites); the client no longer derives the rule.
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
assert.ok(!src.includes('issueUnmet' + 'Prerequisites'), 'the client-side prerequisite rule must be gone');

const escapeHTML = v => String(v ?? '').replace(/[&<>'"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', "'": '&#39;', '"': '&quot;' }[c]));
function fakeEl() {
  return { style: {}, dataset: {}, hidden: false, innerHTML: '', textContent: '', value: '', checked: false, disabled: false,
    classList: { add() {}, remove() {} }, querySelectorAll: () => [], querySelector: () => null };
}
const elements = {};
const form = { elements: new Proxy({}, { get: (o, k) => (o[k] ||= fakeEl()) }) };
const ctx = {
  state: { data: { issues: [], projects: [{ id: 'p1', key: 'AF' }], tasks: [], workflows: [] } },
  escapeHTML,
  lfT: (zh, en) => zh,
  issueKeyLabel: i => `AF-${i.number}`,
  issueStatusLabel: s => ({ backlog: '待处理', in_progress: '进行中', cancelled: '已取消', done: '已完成' }[s] || s),
  // openIssue collaborators, stubbed to the minimum.
  $: sel => (sel === '#issueForm' ? form : (elements[sel] ||= fakeEl())),
  document: { querySelector: () => null },
  toast: () => {}, issueManuallyClosed: () => false, projectDisplayName: p => p.key, issueWithoutSOP: () => false,
  runnableWorkflowOptions: () => [], workflowDisplayName: w => w.id, storedIssueWorkBranch: () => '',
  fillIssueRepositories() {}, fillIssueAssignees() {}, fillIssueRunners() {}, fillIssueRelations() {},
  defaultSOPForIssue: () => '', renderIssueRepositoryBranchInputs() {}, renderIssueTargetBranchInputs() {}, selectedIssueRepositoryIds: () => [],
  refreshIssueBaseBranchInput() {}, issueKeyFor: i => `AF-${i.number}`, taskStatusLabel: s => s,
  deliveryLockedLabel: () => '', safeURL: u => u, deliveryLocked: () => false, issueExecutionBlocked: () => '',
  setupIssueEditRichInput() {}, reopenDeliveredIssue() {}, returnFromIssueEdit() {},
};
vm.createContext(ctx);
vm.runInContext(slice('function issueStatusCompleted(', 'function closedTrackerHint('), ctx);
vm.runInContext(slice('function issueRelationChips(', 'function issueListProgress('), ctx);
vm.runInContext(slice('function openIssue(', 'let issueEditAttachmentsState'), ctx);

const A = { id: 'a', projectId: 'p1', number: 1, title: '登录接口', status: 'in_progress' };
const C = { id: 'c', projectId: 'p1', number: 3, title: '子任务', status: 'backlog', parentId: 'b' };
const B = { id: 'b', projectId: 'p1', number: 2, title: '登录页', status: 'backlog', dependsOn: ['a'] };
ctx.state.data.issues = [A, B, C];

// No field → not waiting, even when the local copies look unfinished.
assert.strictEqual(ctx.issuePrerequisiteBlockReason(B), '');
assert.strictEqual(ctx.issuePrerequisiteBlockReason({ ...B, unmetPrerequisites: [] }), '');
assert.strictEqual(ctx.issuePrerequisiteBlockReason(null), '');

const waiting = { ...B, unmetPrerequisites: [
  { id: 'a', number: 1, title: '登录接口', status: 'in_progress', relation: 'dependency' },
  { id: 'c', number: 3, title: '子任务', status: 'backlog', relation: 'child' },
] };
assert.strictEqual(ctx.issuePrerequisiteBlockReason(waiting), '前置需求未完成：AF-1 登录接口（进行中）；子需求未完成：AF-3 子任务（待处理）');
// A prerequisite the list has not loaded still renders from the server snapshot.
const unknown = { ...B, unmetPrerequisites: [{ id: 'z', number: 9, title: '远端', status: 'cancelled', relation: 'dependency' }] };
assert.strictEqual(ctx.issuePrerequisiteBlockReason(unknown), '前置需求未完成：AF-9 远端（已取消）');

assert.match(ctx.prerequisiteWaitHint(waiting), />等待前置需求完成</);
assert.match(ctx.prerequisiteWaitHint({ ...waiting, autoDispatch: true }), />前置完成后自动启动</);

// The list chip counts unmet dependencies from the server field.
let chip = ctx.issueRelationChips(waiting);
assert.ok(chip.includes('tone-warn'), chip);
assert.ok(chip.includes('>前置 0/1<'), chip);
assert.ok(chip.includes('title="前置需求未完成：AF-1 登录接口（进行中）；子需求未完成'), chip);
chip = ctx.issueRelationChips({ ...B, unmetPrerequisites: [{ id: 'c', number: 3, title: '子任务', status: 'backlog', relation: 'child' }] });
assert.ok(chip.includes('>前置 1/1<') && chip.includes('tone-neutral'), chip);
chip = ctx.issueRelationChips(B);
assert.ok(chip.includes('>前置 1/1<') && chip.includes('title="前置需求均已完成"'), chip);

// Edit modal: a waiting issue hides 启动 LOOP and explains why.
ctx.openIssue(waiting);
assert.strictEqual(elements['#dispatchIssue'].style.display, 'none');
assert.ok(elements['#issueTaskState'].innerHTML.includes('暂不能启动 LOOP：<b>前置需求未完成：AF-1 登录接口（进行中）'), elements['#issueTaskState'].innerHTML);
ctx.openIssue(B);
assert.strictEqual(elements['#dispatchIssue'].style.display, '');
assert.ok(!elements['#issueTaskState'].innerHTML.includes('暂不能启动 LOOP'));

// Vietnamese copy for every dependency string.
const win = {};
vm.runInNewContext(fs.readFileSync(path.join(__dirname, 'i18n-vi.js'), 'utf8'), { window: win });
for (const key of ['前置需求未完成：', '子需求未完成：', '等待前置需求', '等待前置需求完成', '前置完成后自动启动', '查看前置', '暂不能启动 LOOP', '前置需求均已完成']) {
  const vi = win.LF_I18N_VI[key];
  assert.ok(typeof vi === 'string' && vi && !/[㐀-鿿]/.test(vi), `missing vi for ${key}`);
}

console.log('issue unmet prerequisites ok');
