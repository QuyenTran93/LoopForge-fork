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

test('card state badge follows a polled delivery update and keeps the sync error', async (t) => {
  const app = await loadApp({ lang: 'en' });
  t.after(app.close);
  app.router.get('/api/notification-deliveries', []);
  renderRecords(app, [delivery('d-1', { cardState: 'sync_pending' })]);
  await settle();
  const host = app.document.querySelector('#botsContent');
  app.evaluate(`botPatchDeliveryRow(document.querySelector('#botsContent'),${JSON.stringify(delivery('d-1', { cardState: 'sync_failed', lastError: 'Feishu refused the card edit (code 230031)' }))})`);
  const row = host.querySelector('[data-delivery-row="d-1"]');
  const badge = row.querySelector('[data-card-state] .hui-badge');
  assert.equal(row.querySelector('[data-card-state]').dataset.cardState, 'sync_failed');
  assert.equal(badge.dataset.tone, 'error');
  assert.equal(badge.querySelector('.hui-badge-label').textContent, 'Card update failed');
  assert.match(row.textContent, /Feishu refused the card edit \(code 230031\)/);
  // The delivery status badge is still the first badge of the cell.
  assert.equal(row.querySelector('[data-delivery-status] .hui-badge .hui-badge-label').textContent, 'Sent');
});
