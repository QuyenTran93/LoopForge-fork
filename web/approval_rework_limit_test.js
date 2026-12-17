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
  lfT: (_zh, en) => en, escapeHTML: v => String(v), turnsExhausted: () => false,
  runAcceptsApproval: () => true, runRecoveryKind: () => '', isScriptWorkflowNode: () => false,
  nodeApproversHTML: () => '', clarificationEvidenceHTML: () => '', approvalWaitReason: () => '',
  workflowStepDisplayName: (_wf, node) => node?.name || node?.id || '',
};
vm.createContext(ctx);
for (const name of ['reworkTarget', 'reworkLimitBlock', 'waitingActionButtons', 'reworkLimitQuestionHTML',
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
console.log('ok');
