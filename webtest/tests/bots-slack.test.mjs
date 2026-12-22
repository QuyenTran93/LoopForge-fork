import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp, settle } from '../lib/load-app.mjs';

// Slack channel configuration (plan 2026-12-21 D3): two token fields joined
// into one JSON secret, Team ID required, workspace auto-lock, optional
// recipient step.
const APP_TOKEN = 'xapp-fake-app-token-6789';
const BOT_TOKEN = 'xoxb-fake-bot-token-0000';

function created(extra = {}) {
  return {
    id: 'bot-slack', projectId: 'project-1', ownerId: 'user-1', name: 'Slack Bot', channel: 'slack',
    botId: 'A0SLACKAPP', model: 'glm-5.3-flash-ioa', enabled: true, interactionEnabled: true, writeApproval: 'readonly',
    secretConfigured: true, secretHint: 'App ••••6789 · Bot ••••0000', health: 'ready', configVersion: 1,
    tenantState: 'awaiting_confirmation', tenantExpected: 'T0TEAM', allowedChannelIds: ['C1'], shared: false, ...extra,
  };
}

async function openNewSlackForm(app) {
  app.evaluate(`botUI.projectId=state.projectFilter;botUI.items=[];botUI.loading=false;renderBots();botOpenEditor(null)`);
  const host = () => app.document.querySelector('#botsContent');
  let form = host().querySelector('#botForm');
  form.elements.channel.value = 'slack';
  form.elements.channel.dispatchEvent(new app.window.Event('change', { bubbles: true }));
  await settle(4);
  form = host().querySelector('#botForm');
  return { host, form };
}

function submit(app, form) {
  form.dispatchEvent(new app.window.Event('input', { bubbles: true }));
  form.dispatchEvent(new app.window.Event('submit', { bubbles: true, cancelable: true }));
}

const posts = app => app.router.calls.filter(c => c.method === 'POST' && c.path === '/api/notification-bots');

test('slack bot form joins both tokens into one secret and requires the Team ID', async (t) => {
  const app = await loadApp();
  t.after(app.close);
  app.router.post('/api/notification-bots', (call) => created({ tenantExpected: call.body.tenantKey, allowedChannelIds: call.body.allowedChannelIds, shared: call.body.shared }));
  app.router.get('/api/notification-bots/bot-slack/tenant', { tenantState: 'awaiting_confirmation', configVersion: 1 });
  app.router.get('/api/notification-deliveries', []);
  const { host } = await openNewSlackForm(app);
  let form = host().querySelector('#botForm');

  // Fields of the Slack form: App ID, two password inputs, Team ID, allowlist, SOP, sharing.
  assert.match(host().textContent, /App ID/);
  assert.equal(form.elements.secret, undefined, 'no single secret field');
  assert.equal(form.elements.appToken.type, 'password');
  assert.equal(form.elements.botToken.type, 'password');
  assert.ok(form.elements.appToken.required && form.elements.botToken.required && form.elements.tenantKey.required);
  for (const name of ['allowedChannelIds', 'defaultWorkflowId', 'shared']) assert.ok(form.elements[name], name);
  assert.equal(form.elements.writeApproval.querySelector('[value=auto]'), null, 'Slack offers read-only or web confirmation');
  assert.match(host().querySelector('.bot-hint a').href, /slack-bot\.md$/);

  // Missing Team ID: nothing is sent.
  form.elements.name.value = 'Slack Bot';
  form.elements.botId.value = 'A0SLACKAPP';
  form.elements.appToken.value = APP_TOKEN;
  form.elements.botToken.value = BOT_TOKEN;
  submit(app, form);
  await settle(4);
  assert.equal(posts(app).length, 0, 'saved without Team ID');

  // Swapped tokens: flagged on the fields, nothing is sent.
  form = host().querySelector('#botForm');
  form.elements.tenantKey.value = ' T0TEAM ';
  form.elements.appToken.value = BOT_TOKEN;
  form.elements.botToken.value = APP_TOKEN;
  submit(app, form);
  await settle(4);
  assert.equal(posts(app).length, 0, 'saved with swapped tokens');
  form = host().querySelector('#botForm');
  assert.equal(form.elements.appToken.getAttribute('aria-invalid'), 'true');
  assert.equal(form.elements.botToken.getAttribute('aria-invalid'), 'true');

  form.elements.appToken.value = ` ${APP_TOKEN} `;
  form.elements.botToken.value = BOT_TOKEN;
  form.elements.allowedChannelIds.value = 'C1, ,C2';
  form.elements.shared.checked = true;
  submit(app, form);
  await settle(8);
  const sent = posts(app);
  assert.equal(sent.length, 1);
  const body = sent[0].body;
  assert.equal(body.channel, 'slack');
  assert.equal(body.botId, 'A0SLACKAPP');
  assert.deepEqual(JSON.parse(body.secret), { appToken: APP_TOKEN, botToken: BOT_TOKEN });
  assert.equal(body.tenantKey, 'T0TEAM');
  assert.deepEqual(body.allowedChannelIds, ['C1', 'C2']);
  assert.equal(body.shared, true);
  assert.equal(body.writeApproval, 'readonly');
  assert.equal(body.publicKey, undefined, 'no Discord fields');

  // Saved: step 2 waits for the first event from the entered workspace.
  assert.equal(app.evaluate(`botUI.step`), 2);
  await settle(6);
  assert.match(host().textContent, /T0TEAM/);
  assert.match(host().textContent, /工作区待确认/);
  assert.equal(host().querySelector('#botTenantConfirm'), null, 'no manual confirm for Slack');
  // Tokens are not kept in the page after saving.
  assert.equal(app.evaluate(`botUI.selected._appToken||botUI.selected._botToken||''`), '');
  assert.doesNotMatch(host().innerHTML, /fake-bot-token|fake-app-token/);
});

test('saved slack bot keeps tokens when both fields stay empty and shows the masked hint', async (t) => {
  const app = await loadApp({ lang: 'en' });
  t.after(app.close);
  const bot = created({ tenantState: 'locked', tenantKey: 'T0TEAM', tenantName: 'Acme' });
  app.router.put('/api/notification-bots/bot-slack', (call) => ({ ...bot, name: call.body.name, configVersion: 2 }));
  app.router.get('/api/notification-bots/bot-slack/tenant', { tenantState: 'locked', configVersion: 1 });
  app.router.get('/api/notification-deliveries', []);
  app.evaluate(`botUI.projectId=state.projectFilter;botUI.loading=false;botUI.items=[${JSON.stringify(bot)}];botOpenEditor(botUI.items[0])`);
  await settle(4);
  const host = () => app.document.querySelector('#botsContent');
  let form = host().querySelector('#botForm');
  assert.equal(form.elements.appToken.required, false);
  assert.equal(form.elements.tenantKey.readOnly, true, 'locked Team ID is read-only');
  assert.match(host().textContent, /App ••••6789 · Bot ••••0000/);
  assert.match(form.elements.appToken.placeholder, /leave blank to keep it/i);
  // The keep/replace rule stays visible as helper text, not only in the placeholder.
  assert.match(form.elements.botToken.closest('label').textContent, /both tokens|two tokens/i);
  assert.match(host().textContent, /Workspace Team ID/);

  // Only one token: refused, both are needed to replace the secret.
  form.elements.appToken.value = APP_TOKEN;
  submit(app, form);
  await settle(4);
  assert.equal(app.router.calls.filter(c => c.method === 'PUT').length, 0);

  form = host().querySelector('#botForm');
  assert.equal(form.elements.botToken.getAttribute('aria-invalid'), 'true');
  // Clearing the App token makes the pair valid again (both blank keeps them): both errors clear.
  form.elements.appToken.value = '';
  form.elements.appToken.dispatchEvent(new app.window.Event('input', { bubbles: true }));
  assert.equal(form.elements.appToken.hasAttribute('aria-invalid'), false);
  assert.equal(form.elements.botToken.hasAttribute('aria-invalid'), false);
  form.elements.name.value = 'Renamed';
  submit(app, form);
  await settle(8);
  const put = app.router.calls.find(c => c.method === 'PUT');
  assert.ok(put, 'saved');
  assert.equal(put.body.secret, '', 'empty secret keeps the stored tokens');
  assert.equal(put.body.tenantKey, 'T0TEAM');

  // Locked workspace, then the optional recipient step: Slack notifications go to
  // members bound with /link (DM) or a verified channel target.
  await settle(4);
  assert.match(host().textContent, /Workspace confirmed/);
  assert.equal(host().querySelectorAll('[data-bot-pane="2"] [data-bot-back]').length, 1, 'one back-to-list action');
  assert.equal(host().querySelector('[data-bot-pane="2"] .hui-badge').getAttribute('title'), 'Workspace confirmed');
  host().querySelector('[data-bot-step="3"]').click();
  await settle(4);
  assert.match(host().textContent, /\/link in Slack/);
  assert.match(host().querySelector('[data-bot-pane="3"] .bot-hint').textContent, /direct messages/);
  assert.match(host().textContent, /channel target/);
  assert.ok(host().querySelector('#botRefreshSessions'), 'Slack recipient list can be refreshed');
  assert.ok(host().querySelector('#botSaveTarget'), 'Slack has a recipient picker');
});

for (const lang of ['en', 'vi']) {
  test(`slack bot copy is translated (${lang})`, async (t) => {
    const app = await loadApp({ lang });
    t.after(app.close);
    app.router.get('/api/notification-deliveries', []);
    const { host } = await openNewSlackForm(app);
    const han = /[\u4e00-\u9fff]/;
    const form = host().querySelector('#botForm');
    // Every Slack-specific label, hint and placeholder is translated.
    const scoped = [
      host().querySelector('.bot-hint').textContent,
      ...['appToken', 'botToken', 'tenantKey', 'allowedChannelIds', 'defaultWorkflowId', 'shared'].map(name => form.elements[name].closest('label').textContent),
      ...['appToken', 'botToken', 'tenantKey', 'allowedChannelIds', 'defaultWorkflowId'].map(name => form.elements[name].placeholder),
      form.querySelector('p.bot-hint').textContent,
      ...[...host().querySelectorAll('.bot-step-label')].map(el => el.textContent),
    ];
    for (const text of scoped) assert.doesNotMatch(text, han, `untranslated in ${lang}: ${text}`);
    assert.match(form.elements.tenantKey.closest('label').textContent, lang === 'en' ? /Workspace Team ID/ : /Team ID của không gian Slack/);
    const conflict = { ...created({ tenantState: 'conflict', tenantCandidate: { tenantKey: 'T0TEAM', conflict: 'T0OTHER' } }) };
    app.router.get('/api/notification-bots/bot-slack/tenant', { tenantState: 'conflict', candidate: conflict.tenantCandidate, configVersion: 1 });
    app.evaluate(`botUI.items=[${JSON.stringify(conflict)}];botOpenEditor(botUI.items[0]);botGoStep(2)`);
    await settle(6);
    const pane = host().querySelector('[data-bot-pane="2"]');
    assert.match(pane.textContent, /T0OTHER/);
    assert.doesNotMatch(pane.textContent, han, `conflict pane in ${lang}: ${pane.textContent}`);
    assert.match(pane.textContent, lang === 'en' ? /Workspace conflict/ : /Xung đột không gian Slack/);
    assert.equal(host().querySelector('#botTenantRediscover') !== null, true);
  });
}
