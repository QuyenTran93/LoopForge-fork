import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp, settle } from '../lib/load-app.mjs';

const run = {
  id: 'rewind-run', status: 'waiting', workflowId: 'flow-rewind', createdAt: '2026-12-15T10:00:00Z',
  executionContext: { projectId: 'project-1' },
  workflowSnapshot: {
    id: 'flow-rewind', name: 'Rewind LOOP', version: 1, revision: 1,
    nodes: [{ id: 'spec', name: 'Spec' }, { id: 'vote-route', name: 'Vote route' }, { id: 'ci-gate', name: 'CI gate' }],
    edges: [{ source: 'spec', target: 'vote-route' }, { source: 'vote-route', target: 'ci-gate', condition: { type: 'route', values: ['skip'] } }],
  },
  nodes: { spec: { status: 'succeeded' }, 'vote-route': { status: 'succeeded', routeDecision: { values: ['skip'] } }, 'ci-gate': { status: 'waiting_approval' } },
};
const blocked = {
  upToDate: false, blocked: true, code: 'routing_decision', message: 'cannot refresh SOP after a routing decision; start a new run',
  routedNodes: ['vote-route'], defaultRewindTo: 'vote-route',
  rewindCandidates: [
    { nodeId: 'spec', name: 'Spec', resets: ['spec', 'vote-route', 'ci-gate'] },
    { nodeId: 'vote-route', name: 'Vote route', resets: ['vote-route', 'ci-gate'] },
  ],
};

async function setup(t, preview) {
  const app = await loadApp();
  t.after(app.close);
  app.router.get('/api/runs/rewind-run', run);
  app.router.get('/api/runs/rewind-run/refresh-sop', preview);
  app.router.post('/api/runs/rewind-run/refresh-sop', { ok: true });
  app.router.get('/api/runs', [run]);
  app.router.get('/api/issues', []);
  app.router.get('/api/tasks', []);
  app.evaluate(`
    state.data.workflows=[{id:'flow-rewind',name:'Rewind LOOP',version:2,revision:1,nodes:[]}];
    state.data.runs=${JSON.stringify([run])};
  `);
  return app;
}
const posts = app => app.router.calls.filter(c => c.method === 'POST' && c.path === '/api/runs/rewind-run/refresh-sop');

test('a blocked LOOP update opens the rewind dialog with the server default and posts rewindTo', async (t) => {
  const app = await setup(t, blocked);
  app.evaluate(`window.__refresh=refreshRunSOP('rewind-run')`);
  await settle(8);
  const doc = app.document;
  assert.ok(doc.querySelector('#confirmModal').classList.contains('open'));
  assert.equal(doc.querySelector('#rewindRefreshFields').hidden, false);
  const select = doc.querySelector('#rewindRefreshNode');
  assert.deepEqual([...select.options].map(o => o.value), ['spec', 'vote-route']);
  assert.equal(select.value, 'vote-route');
  assert.match(doc.querySelector('#rewindRefreshResets').textContent, /Vote route、CI gate/);
  select.value = 'spec';
  select.dispatchEvent(new app.window.Event('change'));
  assert.match(doc.querySelector('#rewindRefreshResets').textContent, /Spec、Vote route、CI gate/);
  select.value = 'vote-route';
  doc.querySelector('#rewindRefreshReason').value = '新增 CI 步骤';
  doc.querySelector('#confirmOkBtn').click();
  await app.evaluate('window.__refresh');
  await settle(6);
  assert.deepEqual(posts(app).map(c => c.body), [{ rewindTo: 'vote-route', reason: '新增 CI 步骤' }]);
  assert.equal(doc.querySelector('#rewindRefreshFields').hidden, true);
});

test('a plain update rejected for a routing decision opens the rewind dialog instead of a toast', async (t) => {
  const app = await setup(t, { upToDate: false, blocked: false, rewindCandidates: [] });
  app.router.post('/api/runs/rewind-run/refresh-sop', (call) => call.body
    ? { ok: true }
    : { status: 409, body: { error: blocked.message, ...blocked } });
  app.evaluate(`window.__refresh=refreshRunSOP('rewind-run')`);
  await settle(8);
  app.document.querySelector('#confirmOkBtn').click();
  app.router.get('/api/runs/rewind-run/refresh-sop', blocked);
  await settle(10);
  assert.equal(app.document.querySelector('#rewindRefreshFields').hidden, false);
  app.document.querySelector('#confirmOkBtn').click();
  await app.evaluate('window.__refresh');
  await settle(6);
  const sent = posts(app);
  assert.equal(sent.length, 2);
  assert.equal(sent[0].body, undefined, 'the plain update keeps an empty body');
  assert.deepEqual(sent[1].body, { rewindTo: 'vote-route', reason: '' });
});

test('cancelling a blocked run offers rewind-then-update and still cancels', async (t) => {
  const app = await setup(t, blocked);
  app.router.post('/api/runs/rewind-run/cancel', { ok: true });
  app.evaluate(`window.__cancel=confirmCancelRun(${JSON.stringify(run)})`);
  await settle(8);
  const alt = app.document.querySelector('#confirmAltWrap');
  assert.equal(alt.hidden, false);
  app.document.querySelector('#confirmAltBtn').click();
  await settle(8);
  assert.equal(alt.hidden, true);
  assert.equal(app.document.querySelector('#rewindRefreshFields').hidden, false);
  app.document.querySelector('#confirmCancelBtn').click();
  await app.evaluate('window.__cancel');
  assert.equal(posts(app).length, 0);
  assert.equal(app.router.calls.some(c => c.path === '/api/runs/rewind-run/cancel'), false);

  app.evaluate(`window.__cancel=confirmCancelRun(${JSON.stringify(run)})`);
  await settle(8);
  app.document.querySelector('#confirmOkBtn').click();
  await app.evaluate('window.__cancel');
  await settle(6);
  assert.ok(app.router.calls.some(c => c.method === 'POST' && c.path === '/api/runs/rewind-run/cancel'));
});
