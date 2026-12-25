// 高危操作全局确认弹窗（Harness Approval UI）：
// 1. 独立挂载 #harness-approval-layer（z-index 高于 #modal-overlay），不破坏当前页面表单或弹窗。
// 2. 常驻监听 GET /api/approvals/events（断线指数退避重连 + 重连后拉取 /api/approvals/pending 对齐）。
// 3. 支持 L2 橙色高危 / L3 红色极高危强确认、FIFO 队列、实时倒计时归零锁死、多标签页同步收起。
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
    const diff = Math.max(0, Math.ceil(((expiresAt || 0) - now) / 1000));
    return diff;
  }

  function readCookie(name) {
    if (typeof document === 'undefined' || !document.cookie) return '';
    const prefix = name + '=';
    const parts = document.cookie.split(';');
    for (const p of parts) {
      const trimmed = p.trim();
      if (trimmed.startsWith(prefix)) {
        return decodeURIComponent(trimmed.slice(prefix.length));
      }
    }
    return '';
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

    function render() {
      const item = store.current();
      if (!item) {
        layer.style.display = 'none';
        layer.innerHTML = '';
        checkedL3 = false;
        return;
      }

      const isL3 = item.risk === 'L3_CRITICAL';
      const remSec = formatRemainingSec(item.expiresAt, Date.now());
      const expired = remSec <= 0;
      const confirmEnabled = !submitting && canConfirm(item, checkedL3, Date.now());
      const badgeColor = isL3 ? '#dc2626' : '#ea580c';
      const badgeText = isL3 ? 'L3 极高危' : 'L2 高危';
      const previewJson = JSON.stringify(item.argsPreview || {}, null, 2);

      layer.style.display = 'flex';
      layer.innerHTML = `
        <div style="background:var(--bg-card,#1e1e24);color:var(--text-primary,#f3f4f6);border:1px solid ${badgeColor};border-radius:12px;max-width:560px;width:100%;padding:20px;box-shadow:0 20px 50px rgba(0,0,0,0.45);font-family:inherit;">
          <div style="display:flex;align-items:center;justify-content:space-between;gap:12px;margin-bottom:12px;">
            <div style="display:flex;align-items:center;gap:8px;">
              <span style="background:${badgeColor};color:#fff;font-size:12px;font-weight:700;padding:2px 8px;border-radius:999px;">${badgeText}</span>
              <span style="font-size:12px;opacity:0.75;">来源: ${(item.source || 'rest').toUpperCase()} · ${item.toolName || ''}</span>
            </div>
            <span style="font-size:12px;font-weight:600;opacity:0.85;">待处理 1 / ${store.count()} · 剩余 ${remSec}s</span>
          </div>
          <div style="font-size:15px;font-weight:600;margin-bottom:8px;">${escapeHtml(item.summary || item.toolName || '高危操作确认')}</div>
          ${item.target ? `<div style="font-size:12px;opacity:0.8;margin-bottom:8px;">目标资源：<code>${escapeHtml(item.target)}</code></div>` : ''}
          <pre style="background:rgba(0,0,0,0.28);border-radius:8px;padding:10px;font-size:12px;max-height:180px;overflow:auto;margin:0 0 12px 0;white-space:pre-wrap;word-break:break-all;">${escapeHtml(previewJson)}</pre>
          ${isL3 ? `
            <label style="display:flex;align-items:center;gap:8px;font-size:13px;margin-bottom:14px;cursor:pointer;color:#fca5a5;">
              <input id="harness-approval-l3-check" type="checkbox" ${checkedL3 ? 'checked' : ''} />
              <span>我已核对上述参数并确认执行此极高危操作</span>
            </label>
          ` : ''}
          <div style="display:flex;justify-content:flex-end;gap:10px;">
            <button id="harness-approval-deny" type="button" ${submitting || expired ? 'disabled' : ''} style="padding:8px 16px;border-radius:8px;border:1px solid rgba(255,255,255,0.2);background:transparent;color:inherit;cursor:pointer;">拒绝</button>
            <button id="harness-approval-approve" type="button" ${confirmEnabled ? '' : 'disabled'} style="padding:8px 16px;border-radius:8px;border:none;background:${confirmEnabled ? badgeColor : '#52525b'};color:#fff;font-weight:600;cursor:${confirmEnabled ? 'pointer' : 'not-allowed'};">确认执行</button>
          </div>
        </div>
      `;

      const l3Box = document.getElementById('harness-approval-l3-check');
      if (l3Box) {
        l3Box.addEventListener('change', (e) => {
          checkedL3 = !!e.target.checked;
          render();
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
      render();
      try {
        const headers = { 'Content-Type': 'application/json' };
        const csrf = readCookie('tinylab_csrf') || (typeof window !== 'undefined' && window.__csrfToken) || '';
        if (csrf) headers['X-CSRF-Token'] = csrf;

        const resp = await fetch(`/api/approvals/${encodeURIComponent(item.approvalId)}/resolve`, {
          method: 'POST',
          headers,
          body: JSON.stringify({
            approved,
            nonce: item.uiConfirmNonce || '',
            reason: approved ? 'confirmed in Web UI' : 'denied in Web UI',
          }),
        });
        if (resp.ok || resp.status === 404 || resp.status === 409) {
          store.remove(item.approvalId);
          checkedL3 = false;
        }
      } finally {
        submitting = false;
        render();
      }
    }

    async function syncPending() {
      try {
        const resp = await fetch('/api/approvals/pending');
        if (!resp.ok) return;
        const data = await resp.json();
        store.syncPending(data.pending || []);
        checkedL3 = false;
        render();
      } catch (_) {}
    }

    function connect() {
      if (es) {
        try { es.close(); } catch (_) {}
      }
      es = new EventSource('/api/approvals/events');
      es.onopen = () => {
        reconnectDelay = 1000;
        syncPending();
      };
      es.addEventListener('approval-required', (e) => {
        try {
          const ev = JSON.parse(e.data);
          if (ev && ev.request) {
            store.enqueue(ev.request);
            render();
          }
        } catch (_) {}
      });
      es.addEventListener('approval-resolved', (e) => {
        try {
          const ev = JSON.parse(e.data);
          if (ev && ev.approvalId) {
            if (store.remove(ev.approvalId)) {
              checkedL3 = false;
              render();
            }
          }
        } catch (_) {}
      });
      es.onerror = () => {
        try { es.close(); } catch (_) {}
        if (reconnectTimer) clearTimeout(reconnectTimer);
        reconnectTimer = setTimeout(connect, reconnectDelay);
        reconnectDelay = Math.min(reconnectDelay * 2, 30000);
      };
    }

    countdownTimer = setInterval(() => {
      if (store.current()) render();
    }, 1000);

    connect();
    return { store, render };
  }

  function escapeHtml(str) {
    return String(str)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  return {
    createApprovalStore,
    canConfirm,
    formatRemainingSec,
    initHarnessApprovalUI,
  };
});
