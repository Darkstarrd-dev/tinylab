// 高危操作全局确认弹窗（Harness Approval UI）：
// 1. 独立挂载 #harness-approval-layer（z-index 高于 #modal-overlay），不破坏当前页面表单或弹窗。
// 2. 在 auth.js:initApp() 认证通过后初始化，常驻监听 GET /api/approvals/events（断线指数退避重连 + 重连后拉取 /api/approvals/pending 对齐）。
// 3. 支持 L2 橙色高危 / L3 红色极高危强确认、FIFO 队列、原地更新倒计时归零锁死、多标签页同步收起。
// 4. 所有动态内容全部经过 escapeHtml 转义；请求显式携带 credentials: 'same-origin'、
//    window.__getCsrfToken()（密码模式）与 window.__tinylabApprovalToken（WebView2 原生窗口）。
(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.HarnessApproval = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  function createApprovalStore() {
    let queue = [];

    function enqueue(req) {
      if (!req || !req.approvalId) return false;
      const idx = queue.findIndex((item) => item.approvalId === req.approvalId);
      if (idx >= 0) {
        queue[idx] = req;
      } else {
        queue.push(req);
      }
      return true;
    }

    function remove(approvalId) {
      const before = queue.length;
      queue = queue.filter((item) => item.approvalId !== approvalId);
      return queue.length !== before;
    }

    function syncPending(list) {
      if (!Array.isArray(list)) return;
      queue = list.slice().sort((a, b) => (a.createdAt || 0) - (b.createdAt || 0));
    }

    function current() {
      return queue.length > 0 ? queue[0] : null;
    }

    function count() {
      return queue.length;
    }

    function clear() {
      queue = [];
    }

    return { enqueue, remove, syncPending, current, count, clear };
  }

  function canConfirm(item, checkedL3, nowMs) {
    if (!item) return false;
    const now = typeof nowMs === 'number' ? nowMs : Date.now();
    if (item.expiresAt && now >= item.expiresAt) return false;
    if (item.risk === 'L3_CRITICAL' && !checkedL3) return false;
    return true;
  }

  function formatRemainingSec(expiresAt, nowMs) {
    const now = typeof nowMs === 'number' ? nowMs : Date.now();
    return Math.max(0, Math.ceil(((expiresAt || 0) - now) / 1000));
  }

  function escapeHtml(str) {
    return String(str == null ? '' : str)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function readRuntimeCsrfToken(win) {
    const target = win || (typeof window !== 'undefined' ? window : null);
    if (target && typeof target.__getCsrfToken === 'function') {
      return target.__getCsrfToken() || '';
    }
    return '';
  }

  function readRuntimeApprovalToken(win) {
    const target = win || (typeof window !== 'undefined' ? window : null);
    if (target && typeof target.__tinylabApprovalToken === 'string') {
      return target.__tinylabApprovalToken;
    }
    return '';
  }

  function buildPendingRequestOptions(opts) {
    const win = opts && opts.win;
    const headers = {};
    const approvalToken = (opts && typeof opts.approvalToken === 'string')
      ? opts.approvalToken
      : readRuntimeApprovalToken(win);
    if (approvalToken) {
      headers['X-UI-Approval-Token'] = approvalToken;
    }
    return {
      method: 'GET',
      credentials: 'same-origin',
      headers,
    };
  }

  function buildResolveRequest(item, approved, opts) {
    const win = opts && opts.win;
    const headers = { 'Content-Type': 'application/json' };
    const csrf = (opts && typeof opts.csrfToken === 'string')
      ? opts.csrfToken
      : readRuntimeCsrfToken(win);
    if (csrf) {
      headers['X-CSRF-Token'] = csrf;
    }
    const approvalToken = (opts && typeof opts.approvalToken === 'string')
      ? opts.approvalToken
      : readRuntimeApprovalToken(win);
    if (approvalToken) {
      headers['X-UI-Approval-Token'] = approvalToken;
    }
    const payload = {
      approved: !!approved,
      nonce: (item && item.uiConfirmNonce) || '',
      reason: approved ? 'confirmed in Web UI' : 'denied in Web UI',
    };
    return {
      url: `/api/approvals/${encodeURIComponent(item && item.approvalId ? item.approvalId : '')}/resolve`,
      init: {
        method: 'POST',
        credentials: 'same-origin',
        headers,
        body: JSON.stringify(payload),
      },
      payload,
    };
  }

  function buildCardHtml(item, state) {
    const isL3 = item.risk === 'L3_CRITICAL';
    const remSec = formatRemainingSec(item.expiresAt, state.nowMs);
    const expired = remSec <= 0;
    const confirmEnabled = !state.submitting && canConfirm(item, state.checkedL3, state.nowMs);
    const badgeColor = isL3 ? '#dc2626' : '#ea580c';
    const badgeText = isL3 ? 'L3 极高危' : 'L2 高危';
    const previewJson = JSON.stringify(item.argsPreview || {}, null, 2);
    const safeSource = escapeHtml(String(item.source || 'rest').toUpperCase());
    const safeToolName = escapeHtml(item.toolName || '');
    const safeSummary = escapeHtml(item.summary || item.toolName || '高危操作确认');
    const safeTarget = item.target ? escapeHtml(item.target) : '';
    const safeReason = item.reason ? escapeHtml(item.reason) : '';
    const safePreview = escapeHtml(previewJson);
    const queueCount = state.queueCount || 1;

    return `
      <div style="background:var(--bg-card,#1e1e24);color:var(--text-primary,#f3f4f6);border:1px solid ${badgeColor};border-radius:12px;max-width:560px;width:100%;padding:20px;box-shadow:0 20px 50px rgba(0,0,0,0.45);font-family:inherit;">
        <div style="display:flex;align-items:center;justify-content:space-between;gap:12px;margin-bottom:12px;">
          <div style="display:flex;align-items:center;gap:8px;">
            <span style="background:${badgeColor};color:#fff;font-size:12px;font-weight:700;padding:2px 8px;border-radius:999px;">${badgeText}</span>
            <span style="font-size:12px;opacity:0.75;">来源: ${safeSource} · ${safeToolName}</span>
          </div>
          <span id="harness-approval-counter" style="font-size:12px;font-weight:600;opacity:0.85;">待处理 1 / ${queueCount} · 剩余 ${remSec}s</span>
        </div>
        <div style="font-size:15px;font-weight:600;margin-bottom:8px;">${safeSummary}</div>
        ${safeTarget ? `<div style="font-size:12px;opacity:0.8;margin-bottom:8px;">目标资源：<code>${safeTarget}</code></div>` : ''}
        ${safeReason ? `<div style="font-size:12px;opacity:0.8;margin-bottom:8px;">原因：${safeReason}</div>` : ''}
        <pre style="background:rgba(0,0,0,0.28);border-radius:8px;padding:10px;font-size:12px;max-height:180px;overflow:auto;margin:0 0 12px 0;white-space:pre-wrap;word-break:break-all;">${safePreview}</pre>
        ${isL3 ? `
          <label style="display:flex;align-items:center;gap:8px;font-size:13px;margin-bottom:14px;cursor:pointer;color:#fca5a5;">
            <input id="harness-approval-l3-check" type="checkbox" ${state.checkedL3 ? 'checked' : ''} />
            <span>我已核对上述参数并确认执行此极高危操作</span>
          </label>
        ` : ''}
        <div style="display:flex;justify-content:flex-end;gap:10px;">
          <button id="harness-approval-deny" type="button" ${state.submitting || expired ? 'disabled' : ''} style="padding:8px 16px;border-radius:8px;border:1px solid rgba(255,255,255,0.2);background:transparent;color:inherit;cursor:pointer;">拒绝</button>
          <button id="harness-approval-approve" type="button" ${confirmEnabled ? '' : 'disabled'} style="padding:8px 16px;border-radius:8px;border:none;background:${confirmEnabled ? badgeColor : '#52525b'};color:#fff;font-weight:600;cursor:${confirmEnabled ? 'pointer' : 'not-allowed'};">确认执行</button>
        </div>
      </div>
    `;
  }

  function initHarnessApprovalUI() {
    if (typeof document === 'undefined' || typeof EventSource === 'undefined') return null;
    if (document.getElementById('harness-approval-layer')) return null;

    const store = createApprovalStore();
    let es = null;
    let reconnectDelay = 1000;
    let reconnectTimer = null;
    let countdownTimer = null;
    let checkedL3 = false;
    let submitting = false;
    let renderedApprovalId = null;

    const layer = document.createElement('div');
    layer.id = 'harness-approval-layer';
    layer.style.cssText = [
      'position:fixed',
      'inset:0',
      'z-index:12000',
      'display:none',
      'align-items:center',
      'justify-content:center',
      'background:rgba(0,0,0,0.58)',
      'backdrop-filter:blur(3px)',
      'padding:16px',
    ].join(';');
    document.body.appendChild(layer);

    function updateDynamicControls() {
      const item = store.current();
      if (!item || renderedApprovalId !== item.approvalId) return;
      const nowMs = Date.now();
      const remSec = formatRemainingSec(item.expiresAt, nowMs);
      const expired = remSec <= 0;
      const isL3 = item.risk === 'L3_CRITICAL';
      const badgeColor = isL3 ? '#dc2626' : '#ea580c';
      const confirmEnabled = !submitting && canConfirm(item, checkedL3, nowMs);

      const counterEl = document.getElementById('harness-approval-counter');
      if (counterEl) {
        counterEl.textContent = `待处理 1 / ${store.count()} · 剩余 ${remSec}s`;
      }
      const denyBtn = document.getElementById('harness-approval-deny');
      if (denyBtn) {
        denyBtn.disabled = submitting || expired;
      }
      const approveBtn = document.getElementById('harness-approval-approve');
      if (approveBtn) {
        approveBtn.disabled = !confirmEnabled;
        if (approveBtn.style) {
          approveBtn.style.background = confirmEnabled ? badgeColor : '#52525b';
          approveBtn.style.cursor = confirmEnabled ? 'pointer' : 'not-allowed';
        }
      }
    }

    function render() {
      const item = store.current();
      if (!item) {
        layer.style.display = 'none';
        layer.innerHTML = '';
        renderedApprovalId = null;
        checkedL3 = false;
        return;
      }

      // 同一张审批单仅原地更新倒计时/队列数/按钮状态，不重写 innerHTML 打断复制或焦点
      if (renderedApprovalId === item.approvalId) {
        updateDynamicControls();
        return;
      }

      checkedL3 = false;
      renderedApprovalId = item.approvalId;
      layer.style.display = 'flex';
      layer.innerHTML = buildCardHtml(item, {
        nowMs: Date.now(),
        checkedL3,
        submitting,
        queueCount: store.count(),
      });

      const l3Box = document.getElementById('harness-approval-l3-check');
      if (l3Box) {
        l3Box.addEventListener('change', (e) => {
          checkedL3 = !!(e && e.target && e.target.checked);
          updateDynamicControls();
        });
      }
      const denyBtn = document.getElementById('harness-approval-deny');
      if (denyBtn) {
        denyBtn.addEventListener('click', () => submitDecision(item, false));
      }
      const approveBtn = document.getElementById('harness-approval-approve');
      if (approveBtn) {
        approveBtn.addEventListener('click', () => submitDecision(item, true));
      }
    }

    async function submitDecision(item, approved) {
      if (submitting) return;
      submitting = true;
      updateDynamicControls();
      try {
        const reqSpec = buildResolveRequest(item, approved);
        const resp = await fetch(reqSpec.url, reqSpec.init);
        if (resp.ok || resp.status === 404 || resp.status === 409) {
          store.remove(item.approvalId);
          checkedL3 = false;
          renderedApprovalId = null;
        }
      } finally {
        submitting = false;
        render();
      }
    }

    async function syncPending() {
      try {
        const resp = await fetch('/api/approvals/pending', buildPendingRequestOptions());
        if (!resp.ok) return;
        const data = await resp.json();
        const prevId = renderedApprovalId;
        store.syncPending(data.pending || []);
        const next = store.current();
        if (!next || next.approvalId !== prevId) {
          checkedL3 = false;
          renderedApprovalId = null;
        }
        render();
      } catch (_) {}
    }

    let hubUnsub = null;

    function handleApprovalRequired(dataStr) {
      try {
        const ev = JSON.parse(dataStr);
        if (ev && ev.request) {
          store.enqueue(ev.request);
          render();
        }
      } catch (_) {}
    }

    function handleApprovalResolved(dataStr) {
      try {
        const ev = JSON.parse(dataStr);
        if (ev && ev.approvalId) {
          const wasCurrent = renderedApprovalId === ev.approvalId;
          if (store.remove(ev.approvalId)) {
            if (wasCurrent) {
              checkedL3 = false;
              renderedApprovalId = null;
            }
            render();
          }
        }
      } catch (_) {}
    }

    function connect() {
      if (hubUnsub) {
        try { hubUnsub(); } catch (_) {}
        hubUnsub = null;
      }
      if (es) {
        try { es.close(); } catch (_) {}
        es = null;
      }
      // P1: 优先接入统一多路复用 SSE Hub，避免高危审批单独占用 1 条 HTTP/1.1 连接
      if (typeof window !== 'undefined' && window.TinyLabSSEHub && typeof window.TinyLabSSEHub.subscribe === 'function') {
        hubUnsub = window.TinyLabSSEHub.subscribe('approvals', {
          onOpen: () => {
            reconnectDelay = 1000;
            syncPending();
          },
          onEvent: (evName, dataStr) => {
            if (evName === 'approval-required') handleApprovalRequired(dataStr);
            else if (evName === 'approval-resolved') handleApprovalResolved(dataStr);
          },
        });
        return;
      }
      es = new EventSource('/api/approvals/events');
      es.onopen = () => {
        reconnectDelay = 1000;
        syncPending();
      };
      es.addEventListener('approval-required', (e) => handleApprovalRequired(e.data));
      es.addEventListener('approval-resolved', (e) => handleApprovalResolved(e.data));
      es.onerror = () => {
        try { es.close(); } catch (_) {}
        if (reconnectTimer) clearTimeout(reconnectTimer);
        reconnectTimer = setTimeout(connect, reconnectDelay);
        reconnectDelay = Math.min(reconnectDelay * 2, 30000);
      };
    }

    function destroy() {
      if (typeof window !== 'undefined' && typeof window.removeEventListener === 'function') {
        window.removeEventListener('beforeunload', destroy);
        window.removeEventListener('pagehide', destroy);
      }
      if (countdownTimer) { clearInterval(countdownTimer); countdownTimer = null; }
      if (reconnectTimer) { clearTimeout(reconnectTimer); reconnectTimer = null; }
      if (hubUnsub) {
        try { hubUnsub(); } catch (_) {}
        hubUnsub = null;
      }
      if (es) {
        try { es.close(); } catch (_) {}
        es = null;
      }
    }

    if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
      window.addEventListener('beforeunload', destroy);
      window.addEventListener('pagehide', destroy);
    }

    countdownTimer = setInterval(() => {
      if (store.current()) updateDynamicControls();
    }, 1000);

    connect();
    return { store, render, updateDynamicControls, destroy };
  }

  return {
    createApprovalStore,
    canConfirm,
    formatRemainingSec,
    escapeHtml,
    buildCardHtml,
    buildResolveRequest,
    buildPendingRequestOptions,
    initHarnessApprovalUI,
  };
});
