const test = require('node:test');
const assert = require('node:assert/strict');
const {
  createApprovalStore,
  canConfirm,
  formatRemainingSec,
} = require('./static/app-approval.js');

test('approval store FIFO queue and multi-tab sync removal', () => {
  const store = createApprovalStore();
  const now = Date.now();
  store.enqueue({ approvalId: 'apr_1', risk: 'L2_HIGH', createdAt: now, expiresAt: now + 60000 });
  store.enqueue({ approvalId: 'apr_2', risk: 'L3_CRITICAL', createdAt: now + 10, expiresAt: now + 60000 });
  assert.equal(store.count(), 2);
  assert.equal(store.current().approvalId, 'apr_1');

  // 模拟另一标签页已解决 apr_1，收到 approval-resolved 后移除
  assert.equal(store.remove('apr_1'), true);
  assert.equal(store.count(), 1);
  assert.equal(store.current().approvalId, 'apr_2');
});

test('L2 vs L3 confirmation gate and countdown expiry lock', () => {
  const now = 1000000;
  const l2 = { approvalId: 'apr_l2', risk: 'L2_HIGH', expiresAt: now + 30000 };
  const l3 = { approvalId: 'apr_l3', risk: 'L3_CRITICAL', expiresAt: now + 30000 };

  assert.equal(canConfirm(l2, false, now), true);
  assert.equal(canConfirm(l3, false, now), false);
  assert.equal(canConfirm(l3, true, now), true);

  // 倒计时归零后 L2/L3 均锁死
  assert.equal(canConfirm(l2, true, now + 30000), false);
  assert.equal(canConfirm(l3, true, now + 30000), false);
  assert.equal(formatRemainingSec(l2.expiresAt, now + 35000), 0);
});

test('syncPending replaces queue in FIFO order', () => {
  const store = createApprovalStore();
  store.enqueue({ approvalId: 'old', createdAt: 1 });
  store.syncPending([
    { approvalId: 'b', createdAt: 20 },
    { approvalId: 'a', createdAt: 10 },
  ]);
  assert.equal(store.count(), 2);
  assert.equal(store.current().approvalId, 'a');
});
