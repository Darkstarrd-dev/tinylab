'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');

const bridge = require('./static/app-ui-bridge.js');

function makeMockDoc(visibleIds = []) {
  const set = new Set(visibleIds);
  return {
    getElementById(id) {
      if (!set.has(id)) return null;
      return {
        id,
        hidden: false,
        style: { display: 'flex' },
        classList: {
          contains(cls) { return cls === 'show'; },
          remove() {},
        },
      };
    },
    querySelector() { return null; },
  };
}

test('isForbiddenTarget blocks security/auth/approval/password/confirm targets while allowing freehub.login', () => {
  for (const target of [
    'approval',
    'approval.confirm',
    'harness-approval-layer',
    'login',
    'login-overlay',
    'settings.password',
    'password.reset',
    'native-picker',
    'confirm.dialog',
  ]) {
    assert.equal(bridge.isForbiddenTarget(target), true, `${target} must be forbidden`);
  }
  assert.equal(bridge.isForbiddenTarget('freehub.login'), false);
  assert.equal(bridge.isForbiddenTarget('settings.pet'), false);
  assert.equal(bridge.isForbiddenTarget('monitor'), false);
});

test('executeCommand blocks navigation and modal actions when security overlays are visible', async () => {
  let navCalled = false;
  const win = {
    currentPage: 'monitor',
    navigateTo() { navCalled = true; },
    openPetModal() {},
    closeModalOverlay() {},
  };

  // #login-overlay 可见 -> 拒绝
  const rLogin = await bridge.executeCommand(
    { id: 'c1', type: 'navigate', target: 'combos' },
    win,
    makeMockDoc(['login-overlay'])
  );
  assert.equal(rLogin.ok, false);
  assert.equal(rLogin.errorCode, 'UI_FORBIDDEN_TARGET');
  assert.equal(navCalled, false);

  // #native-picker-blocker 可见 -> 拒绝
  const rPicker = await bridge.executeCommand(
    { id: 'c2', type: 'modal', action: 'open', target: 'settings.pet' },
    win,
    makeMockDoc(['native-picker-blocker'])
  );
  assert.equal(rPicker.ok, false);
  assert.equal(rPicker.errorCode, 'UI_FORBIDDEN_TARGET');

  // #harness-approval-layer 可见 -> 拒绝关闭或覆盖弹窗
  const rApprovalClose = await bridge.executeCommand(
    { id: 'c3', type: 'modal', action: 'close', target: 'settings.pet' },
    win,
    makeMockDoc(['harness-approval-layer'])
  );
  assert.equal(rApprovalClose.ok, false);
  assert.equal(rApprovalClose.errorCode, 'UI_FORBIDDEN_TARGET');

  const rApprovalOpen = await bridge.executeCommand(
    { id: 'c4', type: 'modal', action: 'open', target: 'settings.pet' },
    win,
    makeMockDoc(['harness-approval-layer'])
  );
  assert.equal(rApprovalOpen.ok, false);
  assert.equal(rApprovalOpen.errorCode, 'UI_FORBIDDEN_TARGET');
});

test('executeCommand dispatches allowed navigate and cross-page provider.edit modal', async () => {
  const calls = [];
  const win = {
    currentPage: 'monitor',
    navigateTo(page) {
      calls.push(['navigate', page]);
      win.currentPage = page;
    },
    openProviderDetail(id) {
      calls.push(['providerDetail', id]);
    },
    showEditProvider(id) {
      calls.push(['editProvider', id]);
    },
    renderPlayground() {},
    pgSetMode(m) {
      calls.push(['pgSetMode', m]);
    },
  };
  const doc = makeMockDoc([]);

  const navRes = await bridge.executeCommand(
    { id: 'c10', type: 'navigate', target: 'playground', params: { subPage: 'image' } },
    win,
    doc
  );
  assert.equal(navRes.ok, true);
  assert.deepEqual(calls, [['navigate', 'playground'], ['pgSetMode', 'image']]);

  calls.length = 0;
  const modRes = await bridge.executeCommand(
    { id: 'c11', type: 'modal', action: 'open', target: 'provider.edit', params: { providerId: 'prov-1' } },
    win,
    doc
  );
  assert.equal(modRes.ok, true);
  assert.deepEqual(calls, [
    ['navigate', 'providers'],
    ['providerDetail', 'prov-1'],
    ['editProvider', 'prov-1'],
  ]);
});

test('executeCommand rejects unknown targets and detects client kind', async () => {
  const win = { chrome: { webview: {} }, currentPage: 'monitor' };
  assert.equal(bridge.detectClientKind(win), 'webview');
  assert.equal(bridge.detectClientKind({}), 'browser');

  const res = await bridge.executeCommand(
    { id: 'c20', type: 'modal', action: 'open', target: 'nonexistent.modal' },
    win,
    makeMockDoc([])
  );
  assert.equal(res.ok, false);
  assert.equal(res.errorCode, 'UI_TARGET_UNAVAILABLE');
});

test('internal.pet_chat.toggle toggles chat modal and returns dialogRect+dpr while honoring security overlays', async () => {
  let open = false;
  const win = {
    currentPage: 'monitor',
    devicePixelRatio: 1.25,
    togglePetChatModal() { open = !open; return open; },
    getPetChatDialogRect() { return { left: 100, top: 80, width: 920, height: 680 }; },
  };

  // 安全层可见时拒绝
  const blocked = await bridge.executeCommand(
    { id: 'c30', type: 'internal.pet_chat.toggle' },
    win,
    makeMockDoc(['login-overlay'])
  );
  assert.equal(blocked.ok, false);
  assert.equal(blocked.errorCode, 'UI_FORBIDDEN_TARGET');
  assert.equal(open, false);

  // 正常打开回传 dialogRect + dpr
  const rOpen = await bridge.executeCommand(
    { id: 'c31', type: 'internal.pet_chat.toggle' },
    win,
    makeMockDoc([])
  );
  assert.equal(rOpen.ok, true);
  assert.equal(rOpen.data.chatOpen, true);
  assert.equal(rOpen.data.dpr, 1.25);
  assert.deepEqual(rOpen.data.dialogRect, { left: 100, top: 80, width: 920, height: 680 });

  // 再次调用关闭
  const rClose = await bridge.executeCommand(
    { id: 'c32', type: 'internal.pet_chat.toggle' },
    win,
    makeMockDoc([])
  );
  assert.equal(rClose.ok, true);
  assert.equal(rClose.data.chatOpen, false);
});
