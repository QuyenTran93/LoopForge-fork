// A gate parked after spending its own rework budget must say why it stopped,
// lead with "fix once more" (send back) and warn that approving keeps the
// problems, instead of showing the agent's fix instructions as the question.
const fs = require('node:fs');
const vm = require('node:vm');
const assert = require('node:assert/strict');
const bundle = fs.readFileSync(process.argv[2], 'utf8');
function source(name) {
  const match = new RegExp('^(?:async )?function ' + name + '\\(', 'm').exec(bundle);
  assert(match, name);
  const tail = bundle.slice(match.index);
  const next = /\n(?:async )?function |\n(?:let|const) [A-Za-z]|\n\/\//.exec(tail);
  return next ? tail.slice(0, next.index) : tail;
}
const ctx = {
  REWORK_LIMIT_ACTIVITY: 'Rework budget exhausted; awaiting human decision',
  HARD_FAILURE_ACTIVITY: 'Execution failed; awaiting human decision',
  INFRA_FAILURE_PATTERN: /runner workspace unavailable|is offline; cannot route|lease expired|workspace checkpoint request failed|too many checkpoint transfers|workspace channel is unavailable/i,
  lfT: (_zh, en) => en, escapeHTML: v => String(v), turnsExhausted: () => false,
  runAcceptsApproval: () => true, runRecoveryKind: () => '', isScriptWorkflowNode: () => false,
  nodeApproversHTML: () => '', clarificationEvidenceHTML: () => '', approvalWaitReason: () => '',
  workflowStepDisplayName: (_wf, node) => node?.name || node?.id || '',
};
vm.createContext(ctx);
for (const name of ['sendBackSpent', 'loopBackStep', 'reworkTarget', 'reworkLimitBlock', 'hardFailureBlock', 'waitingActionButtons', 'reworkLimitQuestionHTML',
  'approvalQuestionHTML', 'approvalActionScopeHTML', 'approvalActionScopeNoteHTML', 'advancedScriptRecoveryHTML']) vm.runInContext(source(name), ctx);
assert.match(bundle, /const REWORK_LIMIT_ACTIVITY='Rework budget exhausted; awaiting human decision'/,
  'the card keys off the activity the engine sets');

const nodes = [
  {id: 'implement', name: 'Implement'},
  {id: 'deliver', name: 'Verify', rejectTo: 'implement', maxReworks: 2},
];
const gateResult = {
  decision: 'rework', summary: 'One rework is needed.', actionRequired: 'Quote the YAML descriptions.',
  findings: [{title: 'openapi.yaml is invalid YAML', severity: 'high'}, {title: 'Fails on main too', severity: 'info'}],
};
const run = {
  id: 'r1', status: 'waiting', workflowSnapshot: {nodes, edges: [{source: 'implement', target: 'deliver', when: 'success'}]},
  nodes: {
    implement: {status: 'succeeded', reworkCount: 3, reworksBy: {'review-auto': 3, deliver: 2}},
    deliver: {status: 'waiting_approval', activity: ctx.REWORK_LIMIT_ACTIVITY, gateResult},
  },
};
const nr = run.nodes.deliver;
const limited = ctx.reworkLimitBlock(run, 'deliver', nr, nodes[1]);
assert.deepEqual({target: limited.target.id, used: limited.used, limit: limited.limit}, {target: 'implement', used: 2, limit: 2},
  'the count is this gate\'s own reworks, not the target\'s total');

const question = ctx.approvalQuestionHTML(nr, run, nodes[1], 'deliver');
assert.match(question, /Why this stopped/);
assert.match(question, /already done so 2 of 2 times/);
assert.match(question, /don't need to fix anything yourself/);
assert.match(question, /openapi\.yaml is invalid YAML/);
assert.doesNotMatch(question, /Fails on main too/, 'info findings are not problems to fix');
assert.doesNotMatch(question, /Quote the YAML descriptions/, 'the agent\'s fix instructions are not the question');

const buttons = ctx.waitingActionButtons('r1', 'deliver', nr, nodes[1], nodes, run);
assert.match(buttons, /^<button class="button primary small" data-reject="r1"/, 'send back is the primary action');
assert.match(buttons, /data-default-reason="Quote the YAML descriptions\."/, 'send back starts from the agent\'s fix instructions');
assert.match(buttons, /Let “Implement” fix it once more/);
assert.match(buttons, /danger-outline[^>]*data-approve="r1"[^>]*>Accept the current result anyway/);
assert.doesNotMatch(buttons, /data-retry-node/, 'rerunning the gate would only park it again');
assert.match(ctx.approvalActionScopeHTML(nr, nodes[1], run), /continues downstream with these problems unfixed/);

// An ordinary human gate keeps its existing card.
const plain = {...run, nodes: {...run.nodes, deliver: {status: 'waiting_approval', gateResult: {decision: 'human', actionRequired: 'Pick one'}}}};
assert.equal(ctx.reworkLimitBlock(plain, 'deliver', plain.nodes.deliver, nodes[1]), null);
assert.match(ctx.approvalQuestionHTML(plain.nodes.deliver, plain, nodes[1], 'deliver'), /Your decision is needed[\s\S]*Pick one/);
assert.match(ctx.waitingActionButtons('r1', 'deliver', plain.nodes.deliver, nodes[1], nodes, plain), /data-retry-node/);

// A step that failed after its retries leads with retry. Sending work back is
// offered only when the code may be at fault, never for a runner failure.
const engineMarkers = fs.readFileSync(require('node:path').join(__dirname, '..', 'internal', 'engine', 'node_outcome.go'), 'utf8')
  .match(/infrastructureFailureMarkers = \[\]string\{([\s\S]*?)\}/)[1].match(/"([^"]+)"/g).map(m => m.slice(1, -1));
assert.deepEqual(engineMarkers.join('|'), /const INFRA_FAILURE_PATTERN=\/([^/]+)\/i/.exec(bundle)[1],
  'web and engine agree on which failures are infrastructure');
const mergeNode = {id: 'merge', name: 'Merge', type: 'script', rejectTo: 'implement', maxReworks: 5};
const failedRun = (error) => ({id: 'r2', status: 'waiting', workflowSnapshot: {nodes: [nodes[0], mergeNode], edges: [{source: 'implement', target: 'merge'}]},
  nodes: {implement: {status: 'succeeded'}, merge: {status: 'waiting_approval', attempt: 3, activity: ctx.HARD_FAILURE_ACTIVITY, error}}});
const infra = failedRun('runner workspace unavailable');
const infraButtons = ctx.waitingActionButtons('r2', 'merge', infra.nodes.merge, mergeNode, infra.workflowSnapshot.nodes, infra);
assert.match(infraButtons, /^<button class="button primary small" data-retry-node="r2"[^>]*>Retry this step/, 'retry is the primary action');
assert.doesNotMatch(infraButtons, /data-reject/, 'a runner failure is never sent upstream');
assert.match(infraButtons, /data-approve="r2"[^>]*>Skip the failure and continue/);
assert.match(ctx.approvalQuestionHTML(infra.nodes.merge, infra, mergeNode, 'merge'), /after 3 attempts because the runner or its workspace was unavailable, not because of the code[\s\S]*runner workspace unavailable/);
assert.match(ctx.approvalActionScopeHTML(infra.nodes.merge, mergeNode, infra), /cannot fix a runner problem/);

const code = failedRun('Run: exit status 1\nsecond line');
const codeButtons = ctx.waitingActionButtons('r2', 'merge', code.nodes.merge, mergeNode, code.workflowSnapshot.nodes, code);
assert.match(codeButtons, /^<button class="button primary small" data-retry-node="r2"/);
assert.match(codeButtons, /class="button ghost small" data-reject="r2"[^>]*>Send back to “Implement” to fix the code/);
const codeQuestion = ctx.approvalQuestionHTML(code.nodes.merge, code, mergeNode, 'merge');
assert.match(codeQuestion, /still failed after 3 attempts\.[\s\S]*Run: exit status 1/);
assert.doesNotMatch(codeQuestion, /second line/, 'only the first line of the error is shown');
assert.match(ctx.approvalActionScopeHTML(code.nodes.merge, mergeNode, code), /only when the code caused the failure/);

// Once this step has spent its maxReworks, the engine refuses another send
// back, so neither the failure card nor an ordinary gate offers one.
const spentRun = failedRun('Run: exit status 1');
spentRun.nodes.implement.reworksBy = {merge: 5, deliver: 9};
const spentButtons = ctx.waitingActionButtons('r2', 'merge', spentRun.nodes.merge, mergeNode, spentRun.workflowSnapshot.nodes, spentRun);
assert.doesNotMatch(spentButtons, /data-reject/, 'no send back once the step spent its own budget');
assert.match(spentButtons, /data-retry-node/);
assert.match(ctx.approvalActionScopeHTML(spentRun.nodes.merge, mergeNode, spentRun), /already sent work back to “Implement” 5 of 5 times/);
const almost = failedRun('Run: exit status 1');
almost.nodes.implement.reworksBy = {merge: 4, deliver: 9};
assert.match(ctx.waitingActionButtons('r2', 'merge', almost.nodes.merge, mergeNode, almost.workflowSnapshot.nodes, almost), /data-reject/,
  'other gates\' reworks do not spend this step\'s budget');
const ordinary = {...spentRun, nodes: {...spentRun.nodes, merge: {status: 'waiting_approval', attempt: 1}}};
assert.doesNotMatch(ctx.waitingActionButtons('r2', 'merge', ordinary.nodes.merge, mergeNode, ordinary.workflowSnapshot.nodes, ordinary), /data-reject/,
  'an ordinary gate with a spent budget offers no send back either');

// A guard that only loops back (rejectTo, no success edge, the LOOP ends at
// another node) offers no approve, skip or pass: nothing comes after it.
const guard = {id: 'guard', name: 'Guard', type: 'script', rejectTo: 'implement', maxReworks: 3};
const done = {id: 'done', name: 'Done', type: 'script'};
const router = {id: 'router', name: 'Router', type: 'script'};
const loopWf = {nodes: [nodes[0], router, guard, done], edges: [
  {source: 'implement', target: 'router', when: 'success'},
  {source: 'router', target: 'guard', when: 'success', condition: {type: 'route', values: ['red']}},
  {source: 'router', target: 'done', when: 'success', condition: {type: 'route', values: ['green']}},
]};
assert.equal(ctx.loopBackStep({workflowSnapshot: loopWf}, 'guard'), true);
assert.equal(ctx.loopBackStep({workflowSnapshot: loopWf}, 'done'), false, 'the real end is not a loop-back step');
assert.equal(ctx.loopBackStep(run, 'deliver'), false, 'a final reviewing step can still be approved');
const parallelWf = {nodes: [nodes[0], guard, done], edges: [{source: 'implement', target: 'guard'}, {source: 'implement', target: 'done'}]};
assert.equal(ctx.loopBackStep({workflowSnapshot: parallelWf}, 'guard'), false, 'a step ending a parallel branch keeps approve');
const loopRun = (guardRun) => ({id: 'r3', status: 'waiting', workflowSnapshot: loopWf,
  nodes: {implement: {status: 'succeeded', reworksBy: {guard: 3}}, router: {status: 'succeeded'}, guard: {status: 'waiting_approval', attempt: 1, ...guardRun}, done: {status: 'pending'}}});
for (const [label, guardRun] of [
  ['ordinary gate', {}],
  ['code failure', {activity: ctx.HARD_FAILURE_ACTIVITY, error: 'Run: exit status 1'}],
  ['runner failure', {activity: ctx.HARD_FAILURE_ACTIVITY, error: 'runner workspace unavailable'}],
  ['rework limit', {activity: ctx.REWORK_LIMIT_ACTIVITY, gateResult}],
]) {
  const r = loopRun(guardRun);
  const html = ctx.waitingActionButtons('r3', 'guard', r.nodes.guard, guard, loopWf.nodes, r);
  assert.doesNotMatch(html, /data-approve/, `${label}: no approve on a loop-back step`);
  assert.match(html, /data-retry-node|data-reject/, `${label}: retry or send back stays available`);
  assert.match(ctx.approvalActionScopeHTML(r.nodes.guard, guard, r), /cannot be approved or skipped/, label);
  assert.doesNotMatch(ctx.approvalActionScopeHTML(r.nodes.guard, guard, r), /Accepting|Approving/, `${label}: the note does not mention approving`);
}
ctx.canRecoverScript = () => true;
ctx.run = undefined;
assert.equal(ctx.advancedScriptRecoveryHTML({id: 'r3', workflowSnapshot: loopWf}, guard), '', 'no skip-script recovery on a loop-back step');
assert.match(ctx.advancedScriptRecoveryHTML({id: 'r3', workflowSnapshot: loopWf}, done), /data-pass-node/);
console.log('ok');
