const test = require('node:test');
const assert = require('node:assert/strict');
const {
  createApprovalStore,
  canConfirm,
  formatRemainingSec,
  escapeHtml,
  buildCardHtml,
  buildResolveRequest,
  buildPendingRequestOptions,
  initHarnessApprovalUI,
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

test('XSS escaping covers source, toolName, summary, target, reason, and argsPreview', () => {
  const payload = '<img src=x onerror=alert(1)><script>evil()</script>"\'&';
  const html = buildCardHtml(
    {
      approvalId: 'apr_xss',
      risk: 'L3_CRITICAL',
      source: payload,
      toolName: payload,
      summary: payload,
      target: payload,
      reason: payload,
      argsPreview: { dangerous: payload },
      expiresAt: 2000000,
    },
    { nowMs: 1990000, checkedL3: false, submitting: false, queueCount: 1 }
  );

  assert.equal(html.includes('<script>'), false, 'HTML must not contain raw <script>');
  assert.equal(html.includes('<img '), false, 'HTML must not contain raw <img>');
  assert.equal(html.includes('&lt;script&gt;evil()&lt;/script&gt;'), true);
  assert.equal(escapeHtml('<a href="x">\'&</a>'), '&lt;a href=&quot;x&quot;&gt;&#39;&amp;&lt;/a&gt;');
});

test('buildResolveRequest and buildPendingRequestOptions attach CSRF, window token, and same-origin credentials', () => {
  const fakeWin = {
    __getCsrfToken: () => 'csrf-from-auth-js',
    __tinylabApprovalToken: 'native-webview-256bit-token',
  };

  const pendingOpts = buildPendingRequestOptions({ win: fakeWin });
  assert.equal(pendingOpts.credentials, 'same-origin');
  assert.equal(pendingOpts.headers['X-UI-Approval-Token'], 'native-webview-256bit-token');

  const req = buildResolveRequest(
    { approvalId: 'apr/123', uiConfirmNonce: 'nonce-abc' },
    true,
    { win: fakeWin }
  );
  assert.equal(req.url, '/api/approvals/apr%2F123/resolve');
  assert.equal(req.init.method, 'POST');
  assert.equal(req.init.credentials, 'same-origin');
  assert.equal(req.init.headers['Content-Type'], 'application/json');
  assert.equal(req.init.headers['X-CSRF-Token'], 'csrf-from-auth-js');
  assert.equal(req.init.headers['X-UI-Approval-Token'], 'native-webview-256bit-token');
  assert.deepEqual(JSON.parse(req.init.body), {
    approved: true,
    nonce: 'nonce-abc',
    reason: 'confirmed in Web UI',
  });
});

test('initHarnessApprovalUI renders once, updates countdown in-place without rewriting innerHTML, unlocks L3, and resolves', async () => {
  const elements = new Map();
  let innerHtmlWrites = 0;

  function makeEl(id) {
    const listeners = {};
    let _innerHTML = '';
    const el = {
      id,
      style: {},
      disabled: false,
      checked: false,
      textContent: '',
      addEventListener(type, fn) {
        listeners[type] = listeners[type] || [];
        listeners[type].push(fn);
      },
      dispatch(type, ev) {
        for (const fn of listeners[type] || []) fn(ev || { target: el });
      },
      get innerHTML() {
        return _innerHTML;
      },
      set innerHTML(v) {
        _innerHTML = v;
        innerHtmlWrites++;
        if (v) {
          elements.set('harness-approval-counter', makeEl('harness-approval-counter'));
          elements.set('harness-approval-l3-check', makeEl('harness-approval-l3-check'));
          elements.set('harness-approval-deny', makeEl('harness-approval-deny'));
          elements.set('harness-approval-approve', makeEl('harness-approval-approve'));
          elements.get('harness-approval-approve').disabled = v.includes('id="harness-approval-approve" type="button" disabled');
        }
      },
    };
    return el;
  }

  let sseInstance = null;
  class FakeEventSource {
    constructor(url) {
      this.url = url;
      this.listeners = {};
      sseInstance = this;
    }
    addEventListener(type, fn) {
      this.listeners[type] = this.listeners[type] || [];
      this.listeners[type].push(fn);
    }
    emit(type, data) {
      for (const fn of this.listeners[type] || []) {
        fn({ data: JSON.stringify(data) });
      }
    }
    close() {}
  }

  const fetchCalls = [];
  const origDoc = global.document;
  const origWin = global.window;
  const origES = global.EventSource;
  const origFetch = global.fetch;

  global.document = {
    body: {
      appendChild(el) {
        elements.set(el.id, el);
      },
    },
    createElement() {
      return makeEl('');
    },
    getElementById(id) {
      return elements.get(id) || null;
    },
  };
  global.window = {
    __getCsrfToken: () => 'csrf-tok-1',
    __tinylabApprovalToken: 'win-tok-1',
  };
  global.EventSource = FakeEventSource;
  global.fetch = async (url, init) => {
    fetchCalls.push({ url, init });
    return { ok: true, status: 200, async json() { return { ok: true, pending: [] }; } };
  };

  let handle;
  try {
    handle = initHarnessApprovalUI();
    assert.ok(handle);
    // 幂等：二次调用返回 null，不重复创建图层或连接
    assert.equal(initHarnessApprovalUI(), null);
    assert.equal(sseInstance.url, '/api/approvals/events');

    const now = Date.now();
    sseInstance.emit('approval-required', {
      type: 'approval-required',
      request: {
        approvalId: 'apr_l3_1',
        source: 'mcp',
        toolName: 'engine_upsert',
        risk: 'L3_CRITICAL',
        summary: '创建引擎',
        uiConfirmNonce: 'secret-nonce-1',
        createdAt: now,
        expiresAt: now + 30000,
      },
    });

    assert.equal(innerHtmlWrites, 1, 'initial render writes innerHTML once');
    const approveBtn = elements.get('harness-approval-approve');
    assert.equal(approveBtn.disabled, true, 'L3 approve button must start disabled');

    // 原地更新倒计时，不重写 innerHTML
    handle.updateDynamicControls();
    handle.updateDynamicControls();
    assert.equal(innerHtmlWrites, 1, 'countdown tick must NOT rewrite innerHTML');
    assert.match(elements.get('harness-approval-counter').textContent, /待处理 1 \/ 1 · 剩余 \d+s/);

    // 勾选 L3 复选框后原地解锁确认按钮，仍不重写 innerHTML
    const l3Box = elements.get('harness-approval-l3-check');
    l3Box.checked = true;
    l3Box.dispatch('change', { target: l3Box });
    assert.equal(innerHtmlWrites, 1, 'L3 checkbox toggle must NOT rewrite innerHTML');
    assert.equal(approveBtn.disabled, false, 'L3 approve button must unlock after check');

    // 点击确认发送 POST /resolve
    approveBtn.dispatch('click');
    await new Promise((r) => setTimeout(r, 10));
    const resolveCall = fetchCalls.find((c) => c.url.includes('/resolve'));
    assert.ok(resolveCall, 'expected POST /resolve fetch call');
    assert.equal(resolveCall.init.credentials, 'same-origin');
    assert.equal(resolveCall.init.headers['X-CSRF-Token'], 'csrf-tok-1');
    assert.equal(resolveCall.init.headers['X-UI-Approval-Token'], 'win-tok-1');
    assert.equal(JSON.parse(resolveCall.init.body).nonce, 'secret-nonce-1');
    assert.equal(handle.store.count(), 0);
  } finally {
    if (handle) handle.destroy();
    global.document = origDoc;
    global.window = origWin;
    global.EventSource = origES;
    global.fetch = origFetch;
  }
});
