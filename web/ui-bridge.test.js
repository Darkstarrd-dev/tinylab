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

  // 审批层可见时同样必须拒绝 internal.pet_chat.toggle 与 navigate
  const rAprToggle = await bridge.executeCommand(
    { id: 'c33', type: 'internal.pet_chat.toggle' },
    win,
    makeMockDoc(['harness-approval-layer'])
  );
  assert.equal(rAprToggle.ok, false);
  assert.equal(rAprToggle.errorCode, 'UI_FORBIDDEN_TARGET');

  const rAprNav = await bridge.executeCommand(
    { id: 'c34', type: 'navigate', target: 'monitor' },
    { currentPage: 'combos', navigateTo() { throw new Error('must not navigate'); } },
    makeMockDoc(['harness-approval-layer'])
  );
  assert.equal(rAprNav.ok, false);
  assert.equal(rAprNav.errorCode, 'UI_FORBIDDEN_TARGET');
});

test('prototype keys and malicious storyTab selector injection are blocked', async () => {
  let approveClicked = false;
  let navCalled = false;
  const win = {
    currentPage: 'monitor',
    navigateTo() { navCalled = true; },
  };
  const doc = {
    getElementById() { return null; },
    querySelector() {
      throw new Error('querySelector must never be used with dynamic storyTab');
    },
    querySelectorAll() {
      return [
        {
          id: 'harness-approval-approve',
          getAttribute() { return 'home'; },
          click() { approveClicked = true; },
        },
      ];
    },
  };

  for (const protoKey of ['constructor', 'toString', '__proto__', 'valueOf']) {
    const rNav = await bridge.executeCommand({ id: 'p1', type: 'navigate', target: protoKey }, win, doc);
    assert.equal(rNav.ok, false);
    assert.equal(rNav.errorCode, 'UI_TARGET_UNAVAILABLE');

    const rMod = await bridge.executeCommand({ id: 'p2', type: 'modal', action: 'open', target: protoKey }, win, doc);
    assert.equal(rMod.ok, false);
    assert.equal(rMod.errorCode, 'UI_TARGET_UNAVAILABLE');
  }

  // 恶意 storyTab 注入企图点击审批按钮 -> 必须被拦截
  const rInj = await bridge.executeCommand(
    {
      id: 'p3',
      type: 'navigate',
      target: 'utility',
      params: { subPage: 'storyMaker', storyTab: '"], #harness-approval-approve, [x="' },
    },
    win,
    doc
  );
  assert.equal(rInj.ok, false);
  assert.equal(rInj.errorCode, 'UI_FORBIDDEN_TARGET');
  assert.equal(approveClicked, false);
  assert.equal(navCalled, false);

  // buildAuthHeaders 应携带 WebView2 X-UI-Approval-Token
  const headers = bridge.buildAuthHeaders({
    __getCsrfToken: () => 'csrf-1',
    __tinylabApprovalToken: 'wv-tok-1',
  });
  assert.equal(headers['X-CSRF-Token'], 'csrf-1');
  assert.equal(headers['X-UI-Approval-Token'], 'wv-tok-1');
});

test('fetch SSE streaming handles CRLF framing, split CR/LF chunks, ready clientId, and ack', async () => {
  const enc = new TextEncoder();
  const chunks = [
    enc.encode('event: ready\r'),
    enc.encode('\ndata: {"clientId":"uicl-test-1"}\r\n\r'),
    enc.encode('\nevent: command\r\ndata: {"id":"cmd-1","type":"navigate","target":"monitor"}\r\n\r\n'),
    // 尾部无空行分隔、依赖 chunk.done flush 的非空帧
    enc.encode('event: command\r\ndata: {"id":"cmd-2","type":"navigate","target":"combos"}'),
  ];

  const posted = [];
  const origFetch = global.fetch;
  const origSetTimeout = global.setTimeout;
  const timersToClear = [];
  global.setTimeout = (fn, ms, ...args) => {
    const t = origSetTimeout(fn, ms, ...args);
    if (ms >= 500 && t && typeof t.unref === 'function') t.unref();
    if (ms >= 500) timersToClear.push(t);
    return t;
  };
  global.fetch = async (url, init) => {
    if (String(url).startsWith('/api/ui/events')) {
      let i = 0;
      return {
        ok: true,
        body: {
          getReader() {
            return {
              async read() {
                if (i >= chunks.length) return { done: true, value: undefined };
                return { done: false, value: chunks[i++] };
              },
            };
          },
        },
      };
    }
    posted.push({ url, body: JSON.parse(init.body || '{}') });
    return { ok: true };
  };

  try {
    const visited = [];
    const win = {
      currentPage: 'endpoint',
      __tinylabApprovalToken: 'wv-tok-sse',
      navigateTo(p) { visited.push(p); win.currentPage = p; },
    };
    const doc = makeMockDoc([]);

    bridge.connectSSE(win, doc);
    await new Promise((r) => setTimeout(r, 80));

    assert.deepEqual(visited, ['monitor', 'combos']);
    const acks = posted.filter((p) => p.url === '/api/ui/ack');
    assert.equal(acks.length, 2);
    assert.equal(acks[0].body.clientId, 'uicl-test-1');
    assert.equal(acks[0].body.commandId, 'cmd-1');
    assert.equal(acks[0].body.ok, true);
    assert.equal(acks[1].body.clientId, 'uicl-test-1');
    assert.equal(acks[1].body.commandId, 'cmd-2');
    assert.equal(acks[1].body.ok, true);
  } finally {
    global.fetch = origFetch;
    global.setTimeout = origSetTimeout;
    for (const t of timersToClear) clearTimeout(t);
  }
});

test('drainSSEFrames handles CRLF split across chunk boundaries and flushAll', () => {
  const step1 = bridge.drainSSEFrames('event: ready\r', false);
  assert.deepEqual(step1.frames, []);
  const step2 = bridge.drainSSEFrames(step1.rest + '\ndata: {"a":1}\r\n\r', false);
  assert.deepEqual(step2.frames, []);
  const step3 = bridge.drainSSEFrames(step2.rest + '\n', false);
  assert.deepEqual(step3.frames, ['event: ready\ndata: {"a":1}']);
  assert.equal(step3.rest, '');
  const tail = bridge.drainSSEFrames('event: command\r\ndata: {"id":"x"}', true);
  assert.deepEqual(tail.frames, ['event: command\ndata: {"id":"x"}']);
});
