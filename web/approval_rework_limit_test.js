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
for (const name of ['reworkTarget', 'reworkLimitBlock', 'hardFailureBlock', 'waitingActionButtons', 'reworkLimitQuestionHTML',
  'approvalQuestionHTML', 'approvalActionScopeHTML']) vm.runInContext(source(name), ctx);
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
  id: 'r1', status: 'waiting', workflowSnapshot: {nodes},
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
const failedRun = (error) => ({id: 'r2', status: 'waiting', workflowSnapshot: {nodes: [nodes[0], mergeNode]},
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
console.log('ok');
