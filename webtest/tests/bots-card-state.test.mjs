import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp, settle } from '../lib/load-app.mjs';

// Gate card sync state on the bot delivery records (plan 2026-12-21 D2).
const STATES = {
  open: { tone: 'info', en: 'Card awaiting action', vi: 'Thẻ đang chờ xử lý' },
  sync_pending: { tone: 'info', en: 'Card update queued', vi: 'Thẻ chờ cập nhật', live: true },
  syncing: { tone: 'info', en: 'Updating card', vi: 'Đang cập nhật thẻ', live: true },
  synced: { tone: 'success', en: 'Card updated', vi: 'Đã cập nhật thẻ' },
  sync_failed: { tone: 'error', en: 'Card update failed', vi: 'Cập nhật thẻ thất bại' },
  unsupported: { tone: 'neutral', en: 'Channel cannot update cards', vi: 'Kênh không hỗ trợ cập nhật thẻ' },
};

function renderRecords(app, deliveries) {
  app.evaluate(`
    botUI.projectId=state.projectFilter;botUI.loading=false;
    botUI.items=[{id:'bot-1',projectId:state.projectFilter,name:'Gate Bot',channel:'feishu',enabled:true}];
    botUI.tab='records';botUI.recordsTab='deliveries';
    botUI.deliveries=${JSON.stringify(deliveries)};
    renderBots();
  `);
}

function delivery(id, extra) {
  return { id, botId: 'bot-1', targetName: 'Alice', sourceName: 'Review', sourceType: 'run', eventType: 'waiting', status: 'sent', createdAt: '2026-12-22T09:00:00Z', ...extra };
}

for (const lang of ['en', 'vi']) {
  test(`bot records show a card state badge per sync state (${lang})`, async (t) => {
    const app = await loadApp({ lang });
    t.after(app.close);
    app.router.get('/api/notification-deliveries', []);
    const items = Object.keys(STATES).map(state => delivery('d-' + state, { cardState: state }));
    items.push(delivery('d-plain', {}), delivery('d-bogus', { cardState: 'weird' }));
    renderRecords(app, items);
    await settle();
    const host = app.document.querySelector('#botsContent');
    for (const [state, want] of Object.entries(STATES)) {
      const row = host.querySelector(`[data-delivery-row="d-${state}"]`);
      assert.ok(row, `row ${state}`);
      const badge = row.querySelector(`[data-card-state="${state}"] .hui-badge`);
      assert.ok(badge, `badge ${state}`);
      assert.equal(badge.dataset.tone, want.tone, state);
      assert.equal(badge.querySelector('.hui-badge-label').textContent, want[lang]);
      assert.equal(!!badge.querySelector('.hui-lamp'), !!want.live, `${state} lamp`);
      // Colour is never the only cue: settled states carry a glyph.
      if (!want.live) assert.ok(badge.querySelector('.hui-badge-glyph'), `${state} glyph`);
    }
    for (const id of ['d-plain', 'd-bogus']) {
      assert.equal(host.querySelector(`[data-delivery-row="${id}"] [data-card-state]`), null, `${id} has no card badge`);
    }
  });
}

test('card state badge follows a delivery update and shows the card sync error', async (t) => {
  const app = await loadApp({ lang: 'en' });
  t.after(app.close);
  app.router.get('/api/notification-deliveries', []);
  renderRecords(app, [delivery('d-1', { cardState: 'sync_pending' })]);
  await settle();
  const host = app.document.querySelector('#botsContent');
  app.evaluate(`botPatchDeliveryRow(document.querySelector('#botsContent'),${JSON.stringify(delivery('d-1', { cardState: 'sync_failed', cardError: 'Feishu refused the card edit (code 230031)' }))})`);
  const row = host.querySelector('[data-delivery-row="d-1"]');
  const badge = row.querySelector('[data-card-state] .hui-badge');
  assert.equal(row.querySelector('[data-card-state]').dataset.cardState, 'sync_failed');
  assert.equal(badge.dataset.tone, 'error');
  assert.equal(badge.querySelector('.hui-badge-label').textContent, 'Card update failed');
  // The sync failure reason comes from cardError (a sent delivery has no lastError).
  assert.equal(row.querySelector('[data-card-error]').textContent, 'Feishu refused the card edit (code 230031)');
  // The delivery status badge is still the first badge of the cell.
  assert.equal(row.querySelector('[data-delivery-status] .hui-badge .hui-badge-label').textContent, 'Sent');
});

test('card error is only shown for a failed card sync', async (t) => {
  const app = await loadApp({ lang: 'en' });
  t.after(app.close);
  app.router.get('/api/notification-deliveries', []);
  renderRecords(app, [
    delivery('d-retry', { cardState: 'sync_pending', cardError: 'temporary: HTTP 503' }),
    delivery('d-failed', { cardState: 'sync_failed', cardError: '<b>code 230031</b>' }),
  ]);
  await settle();
  const host = app.document.querySelector('#botsContent');
  assert.equal(host.querySelector('[data-delivery-row="d-retry"] [data-card-error]'), null);
  const error = host.querySelector('[data-delivery-row="d-failed"] [data-card-error]');
  assert.equal(error.textContent, '<b>code 230031</b>');
  assert.equal(error.querySelector('b'), null, 'card error is escaped');
});

test('records keep polling while a sent card is still syncing', async (t) => {
  const app = await loadApp({ lang: 'en' });
  t.after(async () => { app.evaluate('clearTimeout(botUI.watchTimer)'); await app.close(); });
  let next = [delivery('d-1', { cardState: 'syncing' })];
  app.router.get(/^\/api\/notification-deliveries/, () => next);
  renderRecords(app, next);
  // Run the 2.5s poll right away and make the bots view the active one.
  app.evaluate(`{const st=window.setTimeout.bind(window);window.setTimeout=(fn,ms,...a)=>st(fn,ms===2500?0:ms,...a);}
    document.querySelector('#botsView')?.classList.add('active');botUI.watchCount=0;botWatchDeliveries();`);
  assert.ok(app.evaluate('botUI.watchTimer'), 'a sent delivery with a syncing card schedules a poll');
  next = [delivery('d-1', { cardState: 'synced' })];
  for (let i = 0; i < 20 && app.evaluate('botUI.deliveries[0].cardState') !== 'synced'; i += 1) await settle();
  const host = app.document.querySelector('#botsContent');
  assert.equal(host.querySelector('[data-delivery-row="d-1"] [data-card-state]').dataset.cardState, 'synced');
  await settle();
  assert.equal(app.evaluate('botUI.watchTimer'), 0, 'polling stops once every card settled');
});

test('records do not poll for settled sent cards', async (t) => {
  const app = await loadApp({ lang: 'en' });
  t.after(app.close);
  renderRecords(app, [delivery('d-1', { cardState: 'open' }), delivery('d-2', { cardState: 'synced' })]);
  app.evaluate('botUI.watchCount=0;botWatchDeliveries();');
  assert.equal(app.evaluate('botUI.watchTimer'), 0);
});

// WeCom cannot edit a sent card (plan D5, Q4): its sync states describe the
// gate follow-up message instead of a card edit (review F7).
for (const [lang, labels] of Object.entries({
  en: { open: 'Card awaiting action', sync_pending: 'Follow-up message queued', syncing: 'Sending follow-up message', synced: 'Follow-up message posted', sync_failed: 'Follow-up message failed', unsupported: 'Channel cannot update cards' },
  vi: { open: 'Thẻ đang chờ xử lý', sync_pending: 'Tin nhắn bổ sung chờ gửi', syncing: 'Đang gửi tin nhắn bổ sung', synced: 'Đã gửi tin nhắn bổ sung', sync_failed: 'Gửi tin nhắn bổ sung thất bại', unsupported: 'Kênh không hỗ trợ cập nhật thẻ' },
})) {
  test(`WeCom card states name the gate follow-up message (${lang})`, async (t) => {
    const app = await loadApp({ lang });
    t.after(app.close);
    app.router.get('/api/notification-deliveries', []);
    const items = Object.keys(labels).map(state => delivery('w-' + state, { botId: 'bot-w', cardState: state }));
    items.push(delivery('f-synced', { cardState: 'synced' }));
    app.evaluate(`
      botUI.projectId=state.projectFilter;botUI.loading=false;
      botUI.items=[{id:'bot-1',projectId:state.projectFilter,name:'Gate Bot',channel:'feishu',enabled:true},{id:'bot-w',projectId:state.projectFilter,name:'WeCom Bot',channel:'wecom',enabled:true,gateFollowUp:true}];
      botUI.tab='records';botUI.recordsTab='deliveries';
      botUI.deliveries=${JSON.stringify(items)};
      renderBots();
    `);
    await settle();
    const host = app.document.querySelector('#botsContent');
    for (const [state, want] of Object.entries(labels)) {
      const badge = host.querySelector(`[data-delivery-row="w-${state}"] [data-card-state="${state}"] .hui-badge`);
      assert.ok(badge, `badge ${state}`);
      assert.equal(badge.dataset.tone, STATES[state].tone, state);
      assert.equal(badge.querySelector('.hui-badge-label').textContent, want, state);
    }
    // Other channels keep the card edit wording.
    assert.equal(host.querySelector('[data-delivery-row="f-synced"] .bot-card-state .hui-badge-label').textContent, STATES.synced[lang]);
  });
}
