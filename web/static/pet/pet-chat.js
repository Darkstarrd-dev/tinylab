// ===================== Desktop Pet In-Page Chat Modal =====================
// 独立高优先级页面内助手对话 Modal，完全不依赖任何 Playground 脚本或状态，
// 在含/不含 -tags playground 的全部构建变体中均可完整运行。
(function (root, factory) {
  var api = factory(root);
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  }
  if (root) {
    root.PetChat = api;
    root.openPetChatModal = api.openPetChatModal;
    root.closePetChatModal = api.closePetChatModal;
    root.togglePetChatModal = api.togglePetChatModal;
    root.isPetChatModalOpen = api.isPetChatModalOpen;
    root.getPetChatDialogRect = api.getPetChatDialogRect;
    root.__petChatOnConfigUpdate = api.onPetConfigUpdate;
  }
})(typeof window !== 'undefined' ? window : (typeof globalThis !== 'undefined' ? globalThis : this), function (root) {
  'use strict';

  var state = {
    open: false,
    sidebarOpen: true,
    sessionId: '',
    sessionTitle: '',
    sessions: [],
    models: [],
    quickslots: [],
    configuredModel: '',
    capabilities: null,
    activeDomains: [],
    messages: [],
    running: false,
    activeRunId: '',
    abortCtrl: null,
    runSeq: 0,
    loadSeq: 0,
    renderTimer: null,
    uiChangedHint: '',
    capsOverlay: null,
    listeners: { open: [], close: [] },
  };

  function tr(key, fallback, args) {
    var val = '';
    if (root && typeof root.t === 'function') {
      val = args ? root.t(key, args) : root.t(key);
    }
    if (!val || val === key) val = fallback || key;
    if (Array.isArray(args)) {
      args.forEach(function (a, i) {
        val = val.replace('{' + i + '}', String(a == null ? '' : a));
      });
    }
    return val;
  }

  function esc(str) {
    return String(str == null ? '' : str)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function escAttr(str) { return esc(str); }

  // 严格防 XSS 安全轻量 Markdown 渲染：
  // 先归一化 \r\n，使用唯一随机哨兵分别保护 fenced code 与 inline code（防止内部 **text** 被误加粗），
  // 全量转义 HTML 后再安全恢复占位符。
  function renderSafeMarkdown(text) {
    var raw = String(text == null ? '' : text).replace(/\r\n?/g, '\n');
    if (!raw) return '';
    var sentinel = '\u0000PETMD_' + Math.random().toString(36).slice(2) + '_';
    while (raw.indexOf(sentinel) >= 0) {
      sentinel += 'X';
    }
    var blocks = [];
    var escaped = raw.replace(/```([\w-]*)\n([\s\S]*?)```/g, function (_, lang, code) {
      var idx = blocks.length;
      blocks.push('<pre><code' + (lang ? ' class="lang-' + escAttr(lang) + '"' : '') + '>' + esc(code) + '</code></pre>');
      return sentinel + idx + '\u0000';
    });
    var inlines = [];
    escaped = escaped.replace(/`([^`\n]+)`/g, function (_, code) {
      var idx = inlines.length;
      inlines.push('<code>' + esc(code) + '</code>');
      return sentinel + 'I' + idx + '\u0000';
    });
    escaped = esc(escaped);
    escaped = escaped.replace(/\*\*([^*\n]+)\*\*/g, '<strong>$1</strong>');
    escaped = escaped.replace(/\n/g, '<br>');
    escaped = escaped.replace(new RegExp(sentinel + 'I(\\d+)\\u0000', 'g'), function (_, i) {
      return inlines[Number(i)] || '';
    });
    escaped = escaped.replace(new RegExp(sentinel + '(\\d+)\\u0000', 'g'), function (_, i) {
      return blocks[Number(i)] || '';
    });
    return escaped;
  }

  function defaultGet(path) {
    if (root && typeof root.apiGet === 'function') return root.apiGet(path);
    return fetch('/api' + path, { credentials: 'same-origin' }).then(function (r) { return r.json(); });
  }

  function defaultPost(path, body) {
    if (root && typeof root.apiPost === 'function') return root.apiPost(path, body);
    return fetch('/api' + path, {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body || {}),
    }).then(function (r) { return r.json(); });
  }

  function defaultPatch(path, body) {
    if (root && typeof root.apiPatch === 'function') return root.apiPatch(path, body);
    return fetch('/api' + path, {
      method: 'PATCH',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body || {}),
    }).then(function (r) { return r.json(); });
  }

  function defaultDelete(path) {
    if (root && typeof root.apiDelete === 'function') return root.apiDelete(path);
    return fetch('/api' + path, { method: 'DELETE', credentials: 'same-origin' }).then(function (r) { return r.json(); });
  }

  function notifyToast(msg, level) {
    if (root && typeof root.toast === 'function') root.toast(msg, level || 'info');
  }

  function resolveCurrentModel() {
    var preferred = state.configuredModel || '';
    if (!preferred && root && root.__petStateSnapshot && root.__petStateSnapshot.config) {
      preferred = String(root.__petStateSnapshot.config.model || '').trim();
    }
    if (root && typeof root.petResolveModel === 'function') {
      return root.petResolveModel(preferred, state.models, state.quickslots);
    }
    return { model: preferred, source: preferred ? 'configured' : 'none', invalidConfigured: false };
  }

  function onPetConfigUpdate(cfg) {
    if (!cfg || typeof cfg !== 'object') return;
    state.configuredModel = typeof cfg.model === 'string' ? cfg.model.trim() : '';
    updateHeaderUI();
    updateNoModelBar();
  }

  function ensureOverlayDOM() {
    if (typeof document === 'undefined') return null;
    var overlay = document.getElementById('pet-chat-modal-overlay');
    if (overlay) return overlay;

    overlay = document.createElement('div');
    overlay.id = 'pet-chat-modal-overlay';
    overlay.className = 'pet-chat-modal-overlay';
    overlay.setAttribute('role', 'dialog');
    overlay.setAttribute('aria-modal', 'true');
    overlay.setAttribute('aria-label', tr('petChatTitle', 'Desktop Pet Assistant'));

    overlay.innerHTML =
      '<div class="pet-chat-dialog" id="pet-chat-dialog">' +
        '<div class="pet-chat-header">' +
          '<div class="pet-chat-header-left">' +
            '<button type="button" class="pet-chat-icon-btn" id="pet-chat-sidebar-toggle" title="' + escAttr(tr('petChatToggleHistory', 'Toggle History')) + '">☰</button>' +
            '<span class="pet-chat-title" id="pet-chat-title">' + esc(tr('petChatNewChat', 'New Chat')) + '</span>' +
            '<button type="button" class="pet-chat-icon-btn" id="pet-chat-new-btn" title="' + escAttr(tr('petChatNewChat', 'New Chat')) + '">+</button>' +
          '</div>' +
          '<div class="pet-chat-header-right">' +
            '<button type="button" class="pet-chat-model-pill" id="pet-chat-model-pill">' + esc(tr('petChatAutoModel', 'Auto')) + '</button>' +
            '<button type="button" class="pet-chat-cap-pill" id="pet-chat-cap-pill">' + esc(tr('petChatLoadingCaps', 'Loading…')) + '</button>' +
            '<button type="button" class="pet-chat-icon-btn" id="pet-chat-close-btn" aria-label="Close">×</button>' +
          '</div>' +
        '</div>' +
        '<div class="pet-chat-ui-banner" id="pet-chat-ui-banner" hidden>' +
          '<span id="pet-chat-ui-banner-text"></span>' +
          '<button type="button" class="btn btn-sm" id="pet-chat-ui-view-btn">' + esc(tr('petChatViewPage', 'View Page')) + '</button>' +
        '</div>' +
        '<div class="pet-chat-body">' +
          '<aside class="pet-chat-sidebar" id="pet-chat-sidebar">' +
            '<div class="pet-chat-sidebar-head">' + esc(tr('petChatHistory', 'History')) + '</div>' +
            '<div class="pet-chat-session-list" id="pet-chat-session-list"></div>' +
          '</aside>' +
          '<section class="pet-chat-main">' +
            '<div class="pet-chat-messages" id="pet-chat-messages"></div>' +
          '</section>' +
        '</div>' +
        '<div class="pet-chat-nomodel-bar" id="pet-chat-nomodel-bar" hidden>' +
          '<span>' + esc(tr('petChatNoModelHint', 'No available text model configured.')) + '</span>' +
          '<div class="pet-chat-nomodel-actions">' +
            '<button type="button" class="btn btn-sm" id="pet-chat-nomodel-pick">' + esc(tr('petDefaultModelSelect', 'Choose Model')) + '</button>' +
            '<button type="button" class="btn btn-sm" id="pet-chat-nomodel-prov">' + esc(tr('providers', 'Providers')) + '</button>' +
          '</div>' +
        '</div>' +
        '<div class="pet-chat-footer">' +
          '<div class="pet-chat-input-row">' +
            '<textarea class="pet-chat-input" id="pet-chat-input" rows="1" placeholder="' + escAttr(tr('petChatPlaceholder', 'Ask TinyLab Assistant to inspect, navigate, or operate...')) + '"></textarea>' +
            '<button type="button" class="btn btn-primary pet-chat-send-btn" id="pet-chat-send-btn">' + esc(tr('petChatSend', 'Send')) + '</button>' +
          '</div>' +
          '<div class="pet-chat-footer-hint">' +
            '<span id="pet-chat-status-text">' + esc(tr('petChatDoubleClickHint', 'Double-click pet to toggle chat · Enter to send · Shift+Enter for newline')) + '</span>' +
            '<span id="pet-chat-session-hint"></span>' +
          '</div>' +
        '</div>' +
      '</div>';

    document.body.appendChild(overlay);
    bindOverlayEvents(overlay);
    return overlay;
  }

  function bindOverlayEvents(overlay) {
    overlay.addEventListener('click', function (e) {
      if (e.target === overlay) closePetChatModal();
    });

    var q = function (id) { return document.getElementById(id); };
    q('pet-chat-close-btn').addEventListener('click', closePetChatModal);
    q('pet-chat-sidebar-toggle').addEventListener('click', function () {
      state.sidebarOpen = !state.sidebarOpen;
      var sb = q('pet-chat-sidebar');
      if (sb) sb.classList.toggle('collapsed', !state.sidebarOpen);
    });
    q('pet-chat-new-btn').addEventListener('click', startNewSession);
    q('pet-chat-model-pill').addEventListener('click', openModelSelector);
    q('pet-chat-cap-pill').addEventListener('click', openCapabilitiesOverlay);
    q('pet-chat-ui-view-btn').addEventListener('click', function () {
      state.uiChangedHint = '';
      updateUIBanner();
      closePetChatModal();
    });
    q('pet-chat-nomodel-pick').addEventListener('click', openModelSelector);
    q('pet-chat-nomodel-prov').addEventListener('click', function () {
      closePetChatModal();
      if (root && typeof root.navigateTo === 'function') root.navigateTo('providers');
    });

    var input = q('pet-chat-input');
    input.addEventListener('input', autoResizeInput);
    input.addEventListener('keydown', function (e) {
      if (e.key === 'Enter' && !e.shiftKey) {
        e.preventDefault();
        if (!state.running) sendMessage(input.value);
      }
    });

    q('pet-chat-send-btn').addEventListener('click', function () {
      if (state.running) stopRun();
      else sendMessage(input.value);
    });

    q('pet-chat-session-list').addEventListener('click', function (e) {
      var delBtn = e.target && e.target.closest ? e.target.closest('[data-pet-del-sess]') : null;
      if (delBtn) {
        e.stopPropagation();
        deleteSession(delBtn.getAttribute('data-pet-del-sess'));
        return;
      }
      var item = e.target && e.target.closest ? e.target.closest('[data-pet-sess-id]') : null;
      if (item) {
        loadSession(item.getAttribute('data-pet-sess-id'));
      }
    });

    q('pet-chat-messages').addEventListener('click', function (e) {
      var sampleBtn = e.target && e.target.closest ? e.target.closest('[data-pet-sample]') : null;
      if (sampleBtn) {
        var prompt = sampleBtn.getAttribute('data-pet-sample') || '';
        if (prompt) sendMessage(prompt);
        return;
      }
      var viewBtn = e.target && e.target.closest ? e.target.closest('[data-pet-view-ui]') : null;
      if (viewBtn) {
        closePetChatModal();
        return;
      }
      var actBtn = e.target && e.target.closest ? e.target.closest('[data-pet-approval-action]') : null;
      if (actBtn) {
        var act = actBtn.getAttribute('data-pet-approval-action');
        var runId = actBtn.getAttribute('data-run-id') || '';
        var approvalId = actBtn.getAttribute('data-approval-id') || '';
        var box = actBtn.closest('[data-approval-box]');
        var reasonEl = box ? box.querySelector('.pet-chat-approval-reason') : null;
        submitApproval(runId, approvalId, act === 'approve', reasonEl ? reasonEl.value : '');
      }
    });
  }

  function autoResizeInput() {
    var input = typeof document !== 'undefined' ? document.getElementById('pet-chat-input') : null;
    if (!input) return;
    input.style.height = 'auto';
    input.style.height = Math.min(150, Math.max(42, input.scrollHeight)) + 'px';
  }

  function updateHeaderUI() {
    if (typeof document === 'undefined') return;
    var titleEl = document.getElementById('pet-chat-title');
    if (titleEl) titleEl.textContent = state.sessionTitle || tr('petChatNewChat', 'New Chat');

    var pill = document.getElementById('pet-chat-model-pill');
    if (pill) {
      var res = resolveCurrentModel();
      if (res.model) {
        pill.textContent = (res.invalidConfigured ? '⚠ ' : '') + res.model;
      } else {
        pill.textContent = tr('petChatNoModelShort', 'No Model');
      }
      pill.classList.toggle('is-warn', !res.model || !!res.invalidConfigured);
      pill.title = res.invalidConfigured
        ? tr('petModelInvalidWarning', 'Configured model unavailable')
        : tr('petDefaultModel', 'Default Chat Model');
    }

    var capPill = document.getElementById('pet-chat-cap-pill');
    if (capPill) {
      if (!state.capabilities) {
        capPill.textContent = tr('petChatLoadingCaps', 'Loading…');
      } else {
        var txt = (state.capabilities.totalTools || 0) + ' ' + tr('petChatToolsUnit', 'tools');
        if (state.activeDomains.length) txt += ' (+' + state.activeDomains.length + ')';
        capPill.textContent = txt;
      }
    }

    var sendBtn = document.getElementById('pet-chat-send-btn');
    if (sendBtn) {
      sendBtn.textContent = state.running ? tr('petChatStop', 'Stop') : tr('petChatSend', 'Send');
      sendBtn.classList.toggle('btn-danger', state.running);
      sendBtn.classList.toggle('btn-primary', !state.running);
    }

    var sessHint = document.getElementById('pet-chat-session-hint');
    if (sessHint) sessHint.textContent = state.sessionId ? ('#' + state.sessionId.slice(-6)) : '';
  }

  function updateUIBanner() {
    if (typeof document === 'undefined') return;
    var bar = document.getElementById('pet-chat-ui-banner');
    var txt = document.getElementById('pet-chat-ui-banner-text');
    if (!bar || !txt) return;
    if (!state.uiChangedHint) {
      bar.hidden = true;
      return;
    }
    txt.textContent = state.uiChangedHint;
    bar.hidden = false;
  }

  function updateNoModelBar() {
    if (typeof document === 'undefined') return;
    var bar = document.getElementById('pet-chat-nomodel-bar');
    if (!bar) return;
    var res = resolveCurrentModel();
    bar.hidden = !!res.model;
  }

  function formatSessionTime(ts) {
    if (!ts) return '';
    try {
      var d = new Date(ts);
      if (isNaN(d.getTime())) return '';
      var hh = String(d.getHours()).padStart(2, '0');
      var mm = String(d.getMinutes()).padStart(2, '0');
      return (d.getMonth() + 1) + '/' + d.getDate() + ' ' + hh + ':' + mm;
    } catch (_) {
      return '';
    }
  }

  function renderSessionList() {
    if (typeof document === 'undefined') return;
    var el = document.getElementById('pet-chat-session-list');
    if (!el) return;
    if (!state.sessions.length) {
      el.innerHTML = '<div class="pet-chat-session-empty">' + esc(tr('petChatNoHistory', 'No saved conversations')) + '</div>';
      return;
    }
    el.innerHTML = state.sessions.map(function (s) {
      var title = s.firstMessage || s.title || s.model || s.id;
      var active = s.id === state.sessionId ? ' active' : '';
      var sub = (s.messageCount || 0) + ' ' + tr('petChatMsgUnit', 'msgs');
      var tStr = formatSessionTime(s.updatedAt);
      if (tStr) sub += ' · ' + tStr;
      return '<div class="pet-chat-session-item' + active + '" data-pet-sess-id="' + escAttr(s.id) + '">' +
        '<div class="pet-chat-session-meta">' +
          '<div class="pet-chat-session-title">' + esc(title) + '</div>' +
          '<div class="pet-chat-session-sub">' + esc(sub) + '</div>' +
        '</div>' +
        '<button type="button" class="pet-chat-session-del" data-pet-del-sess="' + escAttr(s.id) + '" title="' + escAttr(tr('delete', 'Delete')) + '">×</button>' +
      '</div>';
    }).join('');
  }

  function renderStep(step) {
    var icon = '⏳';
    if (step.status === 'ok') icon = '✓';
    else if (step.status === 'error') icon = '✕';
    else if (step.status === 'awaiting_approval') icon = '⚠';
    else if (step.status === 'rejected') icon = '⊘';

    var argsJson = '{}';
    try { argsJson = JSON.stringify(step.arguments || {}, null, 2); } catch (_) {}
    var resJson = '';
    if (step.result != null) {
      try { resJson = JSON.stringify(step.result, null, 2); } catch (_) { resJson = String(step.result); }
      if (resJson.length > 5000) resJson = resJson.slice(0, 5000) + '\n... (truncated)';
    }

    var approvalHtml = '';
    if (step.approval) {
      var ap = step.approval;
      if (ap.state === 'pending') {
        approvalHtml =
          '<div class="pet-chat-approval" data-approval-box="' + escAttr(ap.approvalId) + '">' +
            '<div class="pet-chat-approval-head">' +
              '<strong>' + esc(tr('petChatApprovalRequired', 'Approval required:')) + '</strong>' +
              '<span>' + esc(ap.summary || step.name) + '</span>' +
            '</div>' +
            '<div class="pet-chat-approval-controls">' +
              '<input type="text" class="pet-chat-approval-reason" placeholder="' + escAttr(tr('petChatRejectReason', 'Optional reason…')) + '"' + (ap.submitting ? ' disabled' : '') + '>' +
              '<button type="button" class="btn btn-sm btn-primary" data-pet-approval-action="approve" data-run-id="' + escAttr(ap.runId) + '" data-approval-id="' + escAttr(ap.approvalId) + '"' + (ap.submitting ? ' disabled' : '') + '>' + esc(tr('petChatApprove', 'Approve')) + '</button>' +
              '<button type="button" class="btn btn-sm" data-pet-approval-action="reject" data-run-id="' + escAttr(ap.runId) + '" data-approval-id="' + escAttr(ap.approvalId) + '"' + (ap.submitting ? ' disabled' : '') + '>' + esc(tr('petChatReject', 'Reject')) + '</button>' +
            '</div>' +
          '</div>';
      } else {
        var label = ap.state === 'approved'
          ? tr('petChatApproved', 'Approved')
          : (ap.state === 'timed_out' ? tr('petChatTimedOut', 'Timed out') : tr('petChatRejected', 'Rejected'));
        if (ap.decisionReason) label += ' — ' + ap.decisionReason;
        approvalHtml = '<div class="pet-chat-approval pet-chat-approval-' + escAttr(ap.state) + '">' + esc(label) + '</div>';
      }
    }

    var uiHintHtml = '';
    if ((step.name === 'ui_navigate' || step.name === 'ui_modal') && step.status === 'ok') {
      uiHintHtml = '<div class="pet-chat-json-label">' +
        esc(tr('petChatUISwitchedInline', 'Background UI updated.')) +
        ' <button type="button" class="btn btn-sm" data-pet-view-ui="1">' + esc(tr('petChatViewPage', 'View Page')) + '</button>' +
      '</div>';
    }

    var openAttr = (step.status === 'awaiting_approval' || step.status === 'error') ? ' open' : '';
    return '<details class="pet-chat-step pet-chat-step-' + escAttr(step.status || 'running') + '"' + openAttr + '>' +
      '<summary class="pet-chat-step-head">' +
        '<span>' + icon + '</span>' +
        '<code class="pet-chat-step-name">' + esc(step.name) + '</code>' +
        (step.domain ? '<span class="pet-chat-badge">' + esc(step.domain) + '</span>' : '') +
        '<span class="pet-chat-badge pet-chat-risk-' + escAttr(step.risk || 'read') + '">' + esc(step.risk || 'read') + '</span>' +
        (step.durationMs != null ? '<span class="pet-chat-step-dur">' + esc(step.durationMs + 'ms') + '</span>' : '') +
      '</summary>' +
      '<div class="pet-chat-step-body">' +
        approvalHtml +
        uiHintHtml +
        '<div><div class="pet-chat-json-label">' + esc(tr('petChatArgs', 'Arguments')) + '</div>' +
          '<pre class="pet-chat-json"><code>' + esc(argsJson) + '</code></pre></div>' +
        (resJson ? '<div><div class="pet-chat-json-label">' + esc(tr('petChatResult', 'Result')) + '</div>' +
          '<pre class="pet-chat-json"><code>' + esc(resJson) + '</code></pre></div>' : '') +
      '</div>' +
    '</details>';
  }

  function renderMessages() {
    if (typeof document === 'undefined') return;
    var box = document.getElementById('pet-chat-messages');
    if (!box) return;
    if (!state.messages.length) {
      var totalTools = state.capabilities ? (state.capabilities.totalTools || 0) : '…';
      var domCount = state.capabilities && state.capabilities.domains ? state.capabilities.domains.length : '…';
      var samples = [
        tr('petChatSample1', 'Check overall model availability and health status'),
        tr('petChatSample2', 'Switch to the Monitor page'),
        tr('petChatSample3', 'Open Local Engine settings'),
        tr('petChatSample4', 'Inspect Free Hub balances across enabled providers'),
      ];
      box.innerHTML =
        '<div class="pet-chat-empty">' +
          '<div class="pet-chat-empty-title">' + esc(tr('petChatWelcomeTitle', 'TinyLab Desktop Pet Assistant')) + '</div>' +
          '<div class="pet-chat-empty-sub">' + esc(tr('petChatWelcomeSub', 'Connected to {0} tools across {1} domains. Read actions run automatically; write and delete actions require approval.', [String(totalTools), String(domCount)])) + '</div>' +
          '<div class="pet-chat-samples">' +
            samples.map(function (s) {
              return '<button type="button" class="pet-chat-sample-chip" data-pet-sample="' + escAttr(s) + '">' + esc(s) + '</button>';
            }).join('') +
          '</div>' +
        '</div>';
      return;
    }

    var html = state.messages.map(function (m) {
      var isUser = m.role === 'user';
      var inner = '';
      if (isUser) {
        inner = '<div class="pet-chat-bubble">' + renderSafeMarkdown(m.content || '') + '</div>';
      } else {
        if (m.thinking) {
          var tOpen = m.status === 'streaming' && !m.content && (!m.steps || !m.steps.length);
          inner += '<details class="pet-chat-thinking"' + (tOpen ? ' open' : '') + '>' +
            '<summary>' + esc(tr('petChatThinking', 'Thinking')) + '</summary>' +
            '<div class="pet-chat-thinking-body">' + renderSafeMarkdown(m.thinking) + '</div>' +
          '</details>';
        }
        if (m.steps && m.steps.length) {
          inner += '<div class="pet-chat-steps">' + m.steps.map(renderStep).join('') + '</div>';
        }
        if (m.status === 'loading' && !m.content && !m.thinking && (!m.steps || !m.steps.length)) {
          inner += '<div class="pet-chat-bubble">' + esc(tr('petChatRunning', 'Assistant is thinking…')) + '</div>';
        } else if (m.content || m.error) {
          var body = m.content ? renderSafeMarkdown(m.content) : '';
          if (m.error) body += (body ? '<br>' : '') + '<span>[' + esc(tr('error', 'Error')) + '] ' + esc(m.error) + '</span>';
          inner += '<div class="pet-chat-bubble' + (m.status === 'error' ? ' is-error' : '') + '">' + body + '</div>';
        }
        var meta = [];
        if (m.model) meta.push(m.model);
        if (m.steps && m.steps.length) meta.push(m.steps.length + ' ' + tr('petChatStepsUnit', 'tools'));
        if (m.durationMs != null) meta.push(m.durationMs + 'ms');
        if (meta.length) inner += '<div class="pet-chat-msg-meta">' + esc(meta.join(' · ')) + '</div>';
      }
      return '<div class="pet-chat-msg ' + (isUser ? 'user' : 'assistant') + '">' + inner + '</div>';
    }).join('');

    box.innerHTML = html;
    box.scrollTop = box.scrollHeight;
  }

  function scheduleRender() {
    if (state.renderTimer) return;
    state.renderTimer = setTimeout(function () {
      state.renderTimer = null;
      renderMessages();
    }, 50);
  }

  function flushRenderNow() {
    if (state.renderTimer) {
      clearTimeout(state.renderTimer);
      state.renderTimer = null;
    }
    renderMessages();
  }

  function findStep(msg, callId) {
    if (!msg || !Array.isArray(msg.steps)) return null;
    for (var i = msg.steps.length - 1; i >= 0; i--) {
      if (msg.steps[i].callId === callId) return msg.steps[i];
    }
    return msg.steps.length ? msg.steps[msg.steps.length - 1] : null;
  }

  function handleSSEEvent(ev, msgIdx, expectedRunSeq) {
    if (typeof expectedRunSeq === 'number' && expectedRunSeq !== state.runSeq) return;
    var msg = state.messages[msgIdx];
    if (!ev || !msg) return;
    if (ev.sessionId) state.sessionId = ev.sessionId;
    if (ev.runId) state.activeRunId = ev.runId;
    var d = ev.data || {};

    switch (ev.type) {
      case 'run_start':
        msg.status = 'streaming';
        if (Array.isArray(d.activeDomains)) state.activeDomains = d.activeDomains.slice();
        updateHeaderUI();
        flushRenderNow();
        break;
      case 'thinking_delta':
        msg.status = 'streaming';
        if (d.delta) msg.thinking += d.delta;
        scheduleRender();
        break;
      case 'text_delta':
        msg.status = 'streaming';
        if (d.delta) msg.content += d.delta;
        scheduleRender();
        break;
      case 'tool_call_start':
        msg.status = 'streaming';
        msg.steps.push({
          callId: d.callId || ('tc-' + msg.steps.length),
          name: d.name || '',
          domain: d.domain || '',
          risk: d.risk || 'read',
          arguments: d.arguments || {},
          status: 'running',
          approval: null,
          result: null,
          durationMs: null,
        });
        flushRenderNow();
        break;
      case 'approval_required': {
        var st = findStep(msg, d.callId);
        if (st) {
          st.status = 'awaiting_approval';
          st.approval = {
            approvalId: d.approvalId || '',
            runId: ev.runId || state.activeRunId,
            summary: d.summary || d.name || '',
            reason: d.reason || '',
            risk: d.risk || st.risk || 'write',
            state: 'pending',
            submitting: false,
          };
        }
        flushRenderNow();
        break;
      }
      case 'approval_resolved': {
        var st2 = findStep(msg, d.callId);
        if (st2 && st2.approval) {
          st2.approval.submitting = false;
          st2.approval.state = d.approved ? 'approved' : (d.timedOut ? 'timed_out' : 'rejected');
          st2.approval.decisionReason = d.reason || '';
          st2.status = d.approved ? 'running' : 'rejected';
        }
        flushRenderNow();
        break;
      }
      case 'tool_call_result': {
        var st3 = findStep(msg, d.callId);
        if (st3) {
          st3.result = d.result || null;
          st3.durationMs = typeof d.durationMs === 'number' ? d.durationMs : null;
          if (d.rejected) st3.status = 'rejected';
          else st3.status = d.ok ? 'ok' : 'error';
          if (d.ok && (st3.name === 'ui_navigate' || st3.name === 'ui_modal')) {
            state.uiChangedHint = tr('petChatUISwitchedBanner', 'Underlying page or modal changed. Double-click the pet or click View Page.');
            updateUIBanner();
          }
        }
        flushRenderNow();
        break;
      }
      case 'domains_updated':
        if (Array.isArray(d.activeDomains)) {
          state.activeDomains = d.activeDomains.slice();
          updateHeaderUI();
        }
        break;
      case 'error':
        msg.error = d.message || 'Error';
        msg.status = 'error';
        flushRenderNow();
        break;
      case 'run_done':
        if (typeof d.durationMs === 'number') msg.durationMs = d.durationMs;
        if (Array.isArray(d.activeDomains)) state.activeDomains = d.activeDomains.slice();
        msg.status = d.status === 'error' ? 'error' : 'complete';
        if (d.error && !msg.error && d.status !== 'completed') msg.error = d.error;
        state.running = false;
        state.activeRunId = '';
        state.abortCtrl = null;
        flushRenderNow();
        updateHeaderUI();
        refreshSessions(false);
        break;
    }
  }

  function drainSSEFrames(buf, flushAll) {
    var carry = '';
    var work = buf || '';
    if (!flushAll && work.length > 0 && work.charAt(work.length - 1) === '\r') {
      carry = '\r';
      work = work.slice(0, -1);
    }
    work = work.replace(/\r\n/g, '\n').replace(/\r/g, '\n');
    var parts = work.split('\n\n');
    var rest = flushAll ? '' : (parts.pop() + carry);
    if (flushAll) {
      parts = parts.filter(function (f) { return !!(f && f.trim()); });
    }
    return { frames: parts, rest: rest };
  }

  function consumeSSEFrame(frame, msgIdx, expectedRunSeq) {
    if (typeof expectedRunSeq === 'number' && expectedRunSeq !== state.runSeq) return;
    if (!frame || !frame.trim()) return;
    var lines = frame.split(/\r?\n/);
    var dataLines = [];
    for (var i = 0; i < lines.length; i++) {
      var line = lines[i].trim();
      if (!line || line.charAt(0) === ':') continue;
      if (line.indexOf('data:') === 0) dataLines.push(line.slice(5).trim());
    }
    if (!dataLines.length) return;
    try {
      handleSSEEvent(JSON.parse(dataLines.join('\n')), msgIdx, expectedRunSeq);
    } catch (_) {}
  }

  function sendMessage(text) {
    if (state.running) return;
    text = String(text || '').trim();
    if (!text) return;
    var resolved = resolveCurrentModel();
    if (!resolved.model) {
      updateNoModelBar();
      notifyToast(tr('petChatNoModelHint', 'No available text model configured.'), 'warning');
      return;
    }

    var input = typeof document !== 'undefined' ? document.getElementById('pet-chat-input') : null;
    if (input) {
      input.value = '';
      autoResizeInput();
    }
    if (!state.sessionTitle) state.sessionTitle = text.slice(0, 32);

    var myRunSeq = ++state.runSeq;
    state.loadSeq++;
    var now = Date.now();
    state.messages.push({ role: 'user', content: text, createdAt: now });
    var msgIdx = state.messages.length;
    state.messages.push({
      role: 'assistant',
      content: '',
      thinking: '',
      steps: [],
      status: 'loading',
      startedAt: now,
      model: resolved.model,
      durationMs: null,
      error: '',
    });

    state.running = true;
    state.activeRunId = '';
    var myAbortCtrl = typeof AbortController === 'function' ? new AbortController() : null;
    state.abortCtrl = myAbortCtrl;
    updateHeaderUI();
    flushRenderNow();

    fetch('/api/assistant/runs', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', Accept: 'text/event-stream' },
      body: JSON.stringify({
        sessionId: state.sessionId || '',
        model: resolved.model,
        message: text,
      }),
      signal: myAbortCtrl ? myAbortCtrl.signal : undefined,
    }).then(function (resp) {
      if (myRunSeq !== state.runSeq) return;
      if (!resp.ok || !resp.body) {
        return resp.text().then(function (raw) {
          throw new Error(raw || ('HTTP ' + resp.status));
        });
      }
      var reader = resp.body.getReader();
      var decoder = new TextDecoder();
      var buf = '';
      function pump() {
        return reader.read().then(function (chunk) {
          if (myRunSeq !== state.runSeq) return;
          if (chunk.done) {
            buf += decoder.decode();
            var tail = drainSSEFrames(buf, true);
            for (var k = 0; k < tail.frames.length; k++) consumeSSEFrame(tail.frames[k], msgIdx, myRunSeq);
            if (myRunSeq !== state.runSeq) return;
            state.running = false;
            state.activeRunId = '';
            state.abortCtrl = null;
            var m = state.messages[msgIdx];
            if (m && (m.status === 'loading' || m.status === 'streaming')) {
              m.status = m.error ? 'error' : 'complete';
            }
            flushRenderNow();
            updateHeaderUI();
            refreshSessions(false);
            return;
          }
          buf += decoder.decode(chunk.value, { stream: true });
          var drained = drainSSEFrames(buf, false);
          buf = drained.rest;
          for (var i = 0; i < drained.frames.length; i++) consumeSSEFrame(drained.frames[i], msgIdx, myRunSeq);
          return pump();
        });
      }
      return pump();
    }).catch(function (err) {
      if (myRunSeq !== state.runSeq) return;
      var m = state.messages[msgIdx];
      if (m) {
        if (err && err.name === 'AbortError') {
          m.status = 'complete';
        } else {
          m.status = 'error';
          m.error = (err && err.message) ? err.message : String(err);
        }
      }
      state.running = false;
      state.activeRunId = '';
      state.abortCtrl = null;
      flushRenderNow();
      updateHeaderUI();
    });
  }

  function stopRun() {
    state.runSeq++;
    var rid = state.activeRunId;
    if (rid) {
      defaultPost('/assistant/runs/' + encodeURIComponent(rid) + '/cancel', {}).catch(function () {});
    }
    if (state.abortCtrl) {
      try { state.abortCtrl.abort(); } catch (_) {}
      state.abortCtrl = null;
    }
    state.running = false;
    state.activeRunId = '';
    updateHeaderUI();
  }

  function submitApproval(runId, approvalId, approved, reason) {
    for (var i = state.messages.length - 1; i >= 0; i--) {
      var steps = state.messages[i].steps || [];
      for (var j = 0; j < steps.length; j++) {
        if (steps[j].approval && steps[j].approval.approvalId === approvalId) {
          steps[j].approval.submitting = true;
        }
      }
    }
    flushRenderNow();
    return defaultPost('/assistant/runs/' + encodeURIComponent(runId) + '/approvals/' + encodeURIComponent(approvalId), {
      approved: !!approved,
      reason: String(reason || '').trim(),
    }).catch(function (err) {
      notifyToast((err && err.message) || String(err), 'error');
    });
  }

  // 把服务端持久化的扁平 LLMMessage[] 还原为带工具步骤卡的 UI 消息列表
  function hydrateMessages(rawMsgs) {
    var out = [];
    var stepMap = {};
    (Array.isArray(rawMsgs) ? rawMsgs : []).forEach(function (m) {
      if (!m || !m.role) return;
      if (m.role === 'user') {
        out.push({ role: 'user', content: m.content || '' });
        return;
      }
      if (m.role === 'assistant') {
        var entry = {
          role: 'assistant',
          content: m.content || '',
          thinking: m.reasoning || '',
          steps: [],
          status: 'complete',
          durationMs: null,
        };
        if (Array.isArray(m.toolCalls)) {
          m.toolCalls.forEach(function (tc) {
            var fn = tc && tc.function ? tc.function : {};
            var args = {};
            if (fn.arguments) {
              try { args = JSON.parse(fn.arguments); } catch (_) { args = { raw: fn.arguments }; }
            }
            var step = {
              callId: tc.id || '',
              name: fn.name || '',
              domain: '',
              risk: 'read',
              arguments: args,
              status: 'ok',
              result: null,
              durationMs: null,
            };
            entry.steps.push(step);
            if (step.callId) stepMap[step.callId] = step;
          });
        }
        out.push(entry);
        return;
      }
      if (m.role === 'tool') {
        var parsed = null;
        if (m.content) {
          try { parsed = JSON.parse(m.content); } catch (_) { parsed = m.content; }
        }
        var target = m.toolCallId ? stepMap[m.toolCallId] : null;
        if (target) {
          target.result = parsed;
          if (parsed && typeof parsed === 'object' && parsed.ok === false) {
            target.status = parsed.rejected ? 'rejected' : 'error';
          }
          if (parsed && parsed.metadata && typeof parsed.metadata.durationMs === 'number') {
            target.durationMs = parsed.metadata.durationMs;
          }
        }
      }
    });
    return out;
  }

  function refreshSessions(autoLoadLatest) {
    return defaultGet('/assistant/sessions').then(function (data) {
      var list = (data && Array.isArray(data.sessions)) ? data.sessions : [];
      state.sessions = list;
      renderSessionList();
      if (autoLoadLatest && !state.sessionId && !state.messages.length && list.length > 0) {
        return loadSession(list[0].id);
      }
      return list;
    }).catch(function () { return []; });
  }

  function loadSession(id) {
    if (!id) return Promise.resolve(null);
    stopRun();
    var myLoadSeq = ++state.loadSeq;
    return defaultGet('/assistant/sessions/' + encodeURIComponent(id)).then(function (detail) {
      if (myLoadSeq !== state.loadSeq) return null;
      if (!detail || detail.error) return null;
      state.sessionId = detail.id || id;
      state.activeDomains = Array.isArray(detail.activeDomains) ? detail.activeDomains.slice() : [];
      state.messages = hydrateMessages(detail.messages);
      var firstUser = state.messages.find(function (m) { return m.role === 'user' && m.content; });
      state.sessionTitle = firstUser ? firstUser.content.slice(0, 32) : (detail.model || id);
      state.uiChangedHint = '';
      renderSessionList();
      renderMessages();
      updateHeaderUI();
      updateUIBanner();
      return detail;
    }).catch(function () { return null; });
  }

  function startNewSession() {
    stopRun();
    state.loadSeq++;
    state.sessionId = '';
    state.sessionTitle = '';
    state.activeDomains = [];
    state.messages = [];
    state.uiChangedHint = '';
    renderSessionList();
    renderMessages();
    updateHeaderUI();
    updateUIBanner();
    var input = typeof document !== 'undefined' ? document.getElementById('pet-chat-input') : null;
    if (input) input.focus();
  }

  function deleteSession(id) {
    if (!id) return Promise.resolve(false);
    return defaultDelete('/assistant/sessions/' + encodeURIComponent(id)).then(function () {
      state.sessions = state.sessions.filter(function (s) { return s.id !== id; });
      if (state.sessionId === id) {
        startNewSession();
      } else {
        renderSessionList();
      }
      return true;
    }).catch(function () { return false; });
  }

  function refreshModelsAndCapabilities() {
    return Promise.all([
      defaultGet('/models').catch(function () { return { models: [] }; }),
      defaultGet('/quickslots').catch(function () { return { quickslots: [] }; }),
      defaultGet('/assistant/capabilities').catch(function () { return null; }),
    ]).then(function (res) {
      state.models = (res[0] && Array.isArray(res[0].models)) ? res[0].models : [];
      state.quickslots = (res[1] && Array.isArray(res[1].quickslots)) ? res[1].quickslots : [];
      if (res[2] && !res[2].error) state.capabilities = res[2];
      updateHeaderUI();
      updateNoModelBar();
      if (!state.messages.length) renderMessages();
    });
  }

  function openModelSelector() {
    if (!root || typeof root.openPetModelPicker !== 'function') {
      notifyToast('model picker unavailable', 'error');
      return;
    }
    var current = state.configuredModel ||
      (root.__petStateSnapshot && root.__petStateSnapshot.config && root.__petStateSnapshot.config.model) || '';
    root.openPetModelPicker({
      currentModel: current,
      models: state.models,
      quickslots: state.quickslots,
      onSelect: function (selectedModel) {
        var nextModel = selectedModel || '';
        defaultPatch('/pet/config', { model: nextModel }).then(function (snap) {
          state.configuredModel = nextModel;
          if (snap && !snap.error && typeof root.__petApplySnapshot === 'function') {
            root.__petApplySnapshot(snap);
          }
          updateHeaderUI();
          updateNoModelBar();
          notifyToast(tr('petModelSaved', 'Pet default model updated'), 'success');
        }).catch(function (err) {
          notifyToast((err && err.message) || String(err), 'error');
        });
      },
    });
  }

  function closeCapabilitiesOverlay() {
    if (state.capsOverlay && state.capsOverlay.parentNode) {
      state.capsOverlay.parentNode.removeChild(state.capsOverlay);
    }
    state.capsOverlay = null;
  }

  function openCapabilitiesOverlay() {
    if (typeof document === 'undefined') return;
    closeCapabilitiesOverlay();
    defaultGet('/assistant/capabilities').then(function (caps) {
      if (!caps || caps.error) {
        notifyToast(tr('petChatCapsUnavailable', 'Assistant capability catalog unavailable'), 'warning');
        return;
      }
      state.capabilities = caps;
      updateHeaderUI();

      var activeSet = {};
      state.activeDomains.forEach(function (d) { activeSet[d] = true; });
      var byDom = {};
      (caps.tools || []).forEach(function (t) {
        if (!byDom[t.domain]) byDom[t.domain] = [];
        byDom[t.domain].push(t);
      });
      var sections = (caps.domains || []).map(function (dom) {
        var rows = (byDom[dom.name] || []).map(function (t) {
          return '<div class="pet-chat-caps-row">' +
            '<div class="pet-chat-caps-row-head">' +
              '<code>' + esc(t.name) + '</code>' +
              '<span class="pet-chat-badge pet-chat-risk-' + escAttr(t.risk) + '">' + esc(t.risk) + '</span>' +
              (t.restMethod && t.restPath ? '<span class="pet-chat-caps-rest">' + esc(t.restMethod + ' ' + t.restPath) + '</span>' : '') +
            '</div>' +
            '<div class="pet-chat-caps-desc">' + esc(t.description || '') + '</div>' +
          '</div>';
        }).join('');
        return '<details class="pet-chat-caps-domain"' + (activeSet[dom.name] ? ' open' : '') + '>' +
          '<summary><strong>' + esc(dom.name) + '</strong> (' + dom.toolCount + ')</summary>' +
          rows +
        '</details>';
      }).join('');

      var ov = document.createElement('div');
      ov.className = 'pet-chat-caps-overlay';
      ov.innerHTML =
        '<div class="pet-chat-caps-card">' +
          '<div class="pet-chat-caps-head">' +
            '<span>' + esc(tr('petChatCapTitle', 'Assistant Capabilities')) + ' (' + (caps.totalTools || 0) + ')</span>' +
            '<button type="button" class="pet-chat-icon-btn" id="pet-chat-caps-close">×</button>' +
          '</div>' +
          '<div class="pet-chat-caps-meta">' +
            '<span>Strategy: <strong>' + esc(caps.defaultStrategy || 'hybrid') + '</strong></span>' +
            '<span>Policy: <strong>' + esc(caps.defaultPolicy || 'tiered') + '</strong></span>' +
            '<span>Resources: <strong>' + (caps.totalResources || 0) + '</strong></span>' +
            (caps.harnessReadOnly ? '<span class="pet-chat-badge pet-chat-risk-destructive">harness.readOnly</span>' : '') +
          '</div>' +
          '<div class="pet-chat-caps-scroll">' + sections + '</div>' +
        '</div>';
      ov.addEventListener('click', function (e) {
        if (e.target === ov) closeCapabilitiesOverlay();
      });
      document.body.appendChild(ov);
      ov.querySelector('#pet-chat-caps-close').addEventListener('click', closeCapabilitiesOverlay);
      state.capsOverlay = ov;
    });
  }

  // 捕获阶段 Escape 处理：model picker 或 capabilities 打开时先关闭上层，否则关闭对话 Modal
  if (typeof document !== 'undefined' && typeof document.addEventListener === 'function') {
    document.addEventListener('keydown', function (e) {
      if (e.key !== 'Escape' || !state.open) return;
      if (document.querySelector('.pet-model-picker-overlay')) return;
      if (state.capsOverlay) {
        e.preventDefault();
        e.stopImmediatePropagation();
        closeCapabilitiesOverlay();
        return;
      }
      e.preventDefault();
      e.stopImmediatePropagation();
      closePetChatModal();
    }, true);
  }

  function getPetChatDialogRect() {
    if (typeof document === 'undefined') return null;
    var dlg = document.getElementById('pet-chat-dialog');
    if (!dlg || typeof dlg.getBoundingClientRect !== 'function') return null;
    var r = dlg.getBoundingClientRect();
    return {
      left: Math.round(r.left),
      top: Math.round(r.top),
      width: Math.round(r.width),
      height: Math.round(r.height),
    };
  }

  function isPetChatModalOpen() {
    return !!state.open;
  }

  function emitLifecycle(name, payload) {
    (state.listeners[name] || []).forEach(function (fn) {
      try { fn(payload); } catch (_) {}
    });
  }

  function openPetChatModal() {
    var overlay = ensureOverlayDOM();
    if (!overlay) return false;
    state.open = true;
    overlay.classList.add('show');
    if (root && root.__petStateSnapshot && root.__petStateSnapshot.config) {
      state.configuredModel = String(root.__petStateSnapshot.config.model || '').trim();
    }
    updateHeaderUI();
    updateUIBanner();
    renderMessages();
    refreshModelsAndCapabilities();
    refreshSessions(true);

    var input = document.getElementById('pet-chat-input');
    if (input) setTimeout(function () { try { input.focus(); } catch (_) {} }, 30);

    emitLifecycle('open', { overlay: overlay });
    return true;
  }

  function closePetChatModal() {
    if (!state.open) return false;
    state.open = false;
    closeCapabilitiesOverlay();
    if (typeof document !== 'undefined') {
      var overlay = document.getElementById('pet-chat-modal-overlay');
      if (overlay) overlay.classList.remove('show');
    }
    emitLifecycle('close', {});
    return true;
  }

  function togglePetChatModal() {
    if (state.open) {
      closePetChatModal();
      return false;
    }
    openPetChatModal();
    return true;
  }

  function on(eventName, fn) {
    if (state.listeners[eventName] && typeof fn === 'function') {
      state.listeners[eventName].push(fn);
    }
  }

  return {
    openPetChatModal: openPetChatModal,
    closePetChatModal: closePetChatModal,
    togglePetChatModal: togglePetChatModal,
    isPetChatModalOpen: isPetChatModalOpen,
    getPetChatDialogRect: getPetChatDialogRect,
    onPetConfigUpdate: onPetConfigUpdate,
    on: on,
    hydrateMessages: hydrateMessages,
    renderSafeMarkdown: renderSafeMarkdown,
    consumeSSEFrame: consumeSSEFrame,
    sendMessage: sendMessage,
    stopRun: stopRun,
    refreshSessions: refreshSessions,
    loadSession: loadSession,
    startNewSession: startNewSession,
    deleteSession: deleteSession,
    getState: function () { return state; },
  };
});
