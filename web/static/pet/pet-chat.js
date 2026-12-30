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

  var ALLOWED_IMAGE_MIMES = ['image/png', 'image/jpeg', 'image/webp', 'image/gif'];
  var MAX_PENDING_IMAGES = 4;
  var MAX_EDGE_PX = 2048;
  var COMPRESS_TRIGGER_BYTES = 2 * 1024 * 1024;
  var MAX_GIF_BYTES = 4 * 1024 * 1024;
  var MAX_DECODED_IMAGE_BYTES = 5 * 1024 * 1024;
  var MEDIA_UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;
  var OVERLAY_OPACITY_KEY = 'tinylab_pet_chat_overlay_opacity';
  var ADV_CONFIRMED_KEY = 'tinylab_pet_chat_adv_confirmed';
  var YOLO_CONFIRMED_KEY = 'tinylab_pet_chat_yolo_confirmed';
  var SIMPLE_MODE_KEY = 'tinylab_pet_chat_simple_mode';
  var OVERLAY_MAX_ALPHA = 0.56;
  var OVERLAY_MAX_BLUR_PX = 6;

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
    advancedMode: false,
    advConfirmOverlay: null,
    yoloMode: false,
    yoloConfirmOverlay: null,
    simpleMode: false,
    secretConfirmOverlay: null,
    plaintextSecretsConfirmed: false,
    overlayOpacity: 100,
    messages: [],
    pendingImages: [],
    running: false,
    activeRunId: '',
    abortCtrl: null,
    runSeq: 0,
    loadSeq: 0,
    renderTimer: null,
    uiRefreshTimer: null,
    uiRefreshInFlight: false,
    pendingUIRefreshScopes: {},
    uiChangedHint: '',
    attachedContext: null,
    capsOverlay: null,
    logOverlay: null,
    previewSeq: 0,
    savingLogIds: {},
    analyzingLogIds: {},
    lightbox: null,
    lightboxState: { scale: 1, tx: 0, ty: 0, dragging: false, startX: 0, startY: 0, baseTx: 0, baseTy: 0 },
    listeners: { open: [], close: [] },
  };

  function readStorage(key) {
    try {
      var ls = (root && root.localStorage) || (typeof localStorage !== 'undefined' ? localStorage : null);
      if (!ls || typeof ls.getItem !== 'function') return null;
      return ls.getItem(key);
    } catch (_) {
      return null;
    }
  }

  function writeStorage(key, val) {
    try {
      var ls = (root && root.localStorage) || (typeof localStorage !== 'undefined' ? localStorage : null);
      if (!ls || typeof ls.setItem !== 'function') return false;
      ls.setItem(key, String(val));
      return true;
    } catch (_) {
      return false;
    }
  }

  function readSessionStorage(key) {
    try {
      var ss = (root && root.sessionStorage) || (typeof sessionStorage !== 'undefined' ? sessionStorage : null);
      if (!ss || typeof ss.getItem !== 'function') return null;
      return ss.getItem(key);
    } catch (_) {
      return null;
    }
  }

  function writeSessionStorage(key, val) {
    try {
      var ss = (root && root.sessionStorage) || (typeof sessionStorage !== 'undefined' ? sessionStorage : null);
      if (!ss || typeof ss.setItem !== 'function') return false;
      ss.setItem(key, String(val));
      return true;
    } catch (_) {
      return false;
    }
  }

  function clampOverlayOpacity(raw) {
    if (raw === null || raw === undefined || raw === '') return 100;
    var n = Number(raw);
    if (!isFinite(n) || isNaN(n)) return 100;
    return Math.max(0, Math.min(100, Math.round(n)));
  }

  function loadOverlayOpacity() {
    return clampOverlayOpacity(readStorage(OVERLAY_OPACITY_KEY));
  }

  function applyOverlayOpacity(rawVal, persist) {
    var pct = clampOverlayOpacity(rawVal);
    state.overlayOpacity = pct;
    if (persist) writeStorage(OVERLAY_OPACITY_KEY, String(pct));
    var ratio = pct / 100;
    var alpha = Number((OVERLAY_MAX_ALPHA * ratio).toFixed(4));
    var blurPx = Number((OVERLAY_MAX_BLUR_PX * ratio).toFixed(2));
    if (typeof document !== 'undefined') {
      var overlay = document.getElementById('pet-chat-modal-overlay');
      if (overlay) {
        if (overlay.style && typeof overlay.style.setProperty === 'function') {
          overlay.style.setProperty('--pet-chat-overlay-alpha', String(alpha));
          overlay.style.setProperty('--pet-chat-overlay-blur', blurPx + 'px');
        }
        if (overlay.classList && typeof overlay.classList.toggle === 'function') {
          overlay.classList.toggle('is-overlay-clear', pct === 0);
        }
      }
      var slider = document.getElementById('pet-chat-opacity-slider');
      if (slider) {
        slider.value = String(pct);
        slider.setAttribute('aria-valuenow', String(pct));
        slider.setAttribute('aria-valuetext', pct + '%');
      }
      var valEl = document.getElementById('pet-chat-opacity-val');
      if (valEl) valEl.textContent = pct + '%';
    }
    return { pct: pct, alpha: alpha, blurPx: blurPx };
  }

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

  function isAllowedImageMime(mime) {
    return ALLOWED_IMAGE_MIMES.indexOf(String(mime || '').toLowerCase().trim()) >= 0;
  }

  function formatBytes(bytes) {
    var n = Number(bytes) || 0;
    if (n < 1024) return n + ' B';
    if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB';
    return (n / (1024 * 1024)).toFixed(2) + ' MB';
  }

  function shortMimeLabel(mime) {
    var m = String(mime || '').toLowerCase();
    if (m === 'image/png') return 'PNG';
    if (m === 'image/jpeg') return 'JPG';
    if (m === 'image/webp') return 'WEBP';
    if (m === 'image/gif') return 'GIF';
    return 'IMG';
  }

  function estimateDataURLBytes(dataUrl) {
    var s = String(dataUrl || '');
    var idx = s.indexOf(';base64,');
    if (idx < 0) return 0;
    var payload = s.slice(idx + 8).replace(/[\r\n\t ]+/g, '');
    var pad = 0;
    if (payload.endsWith('==')) pad = 2;
    else if (payload.endsWith('=')) pad = 1;
    return Math.max(0, Math.floor((payload.length * 3) / 4) - pad);
  }

  function parseDataURLMime(dataUrl) {
    var m = /^data:([^;,]+);base64,/i.exec(String(dataUrl || ''));
    return m ? m[1].toLowerCase().trim() : '';
  }

  function safeAttachmentSrc(att) {
    if (!att || typeof att !== 'object') return '';
    if (att.dataUrl && /^data:image\/(png|jpeg|webp|gif);base64,/i.test(String(att.dataUrl))) {
      return String(att.dataUrl);
    }
    if (att.mediaId && MEDIA_UUID_RE.test(String(att.mediaId))) {
      return '/api/assistant/media/' + String(att.mediaId);
    }
    return '';
  }

  // 严格防 XSS 基础 Markdown 渲染兜底：
  // 优先委托共享渲染层 TinyLabMarkdown（完整 GFM 表格 / KaTeX 公式 / 代码高亮 / DOMPurify 清洗）；
  // 未加载时无缝回退既有哨兵转义渲染。
  function fallbackSafeMarkdown(text) {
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

  function renderSafeMarkdown(text) {
    if (root && root.TinyLabMarkdown && typeof root.TinyLabMarkdown.render === 'function') {
      return root.TinyLabMarkdown.render(text);
    }
    return fallbackSafeMarkdown(text);
  }

  function decorateRichContent(container) {
    if (!container) return;
    if (root && root.TinyLabMarkdown && typeof root.TinyLabMarkdown.highlightAndDecorate === 'function') {
      root.TinyLabMarkdown.highlightAndDecorate(container, {
        copyLabel: tr('petChatCopyCode', 'Copy'),
      });
    }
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
    }).then(function (r) {
      return r.json().catch(function () { return null; }).then(function (data) {
        if (!r.ok) {
          var errMsg = (data && (typeof data.error === 'string' ? data.error : (data.error && data.error.message))) || ('HTTP ' + r.status);
          var err = new Error(errMsg);
          err.status = r.status;
          throw err;
        }
        return data;
      });
    });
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

  // 检测当前模型是否在 /api/models 声明了非空 capabilities 且不含 "vision"
  function isModelMissingVision(modelId) {
    if (!modelId || !Array.isArray(state.models) || !state.models.length) return false;
    var found = null;
    for (var i = 0; i < state.models.length; i++) {
      var m = state.models[i];
      if (!m) continue;
      var id = m.id || m.name || m.model || '';
      if (id === modelId) {
        found = m;
        break;
      }
    }
    if (!found || !Array.isArray(found.capabilities) || found.capabilities.length === 0) return false;
    for (var j = 0; j < found.capabilities.length; j++) {
      if (String(found.capabilities[j] || '').toLowerCase() === 'vision') return false;
    }
    return true;
  }

  function onPetConfigUpdate(cfg) {
    if (!cfg || typeof cfg !== 'object') return;
    var nextModel = typeof cfg.model === 'string' ? cfg.model.trim() : '';
    if (nextModel !== state.configuredModel) {
      state.plaintextSecretsConfirmed = false;
    }
    state.configuredModel = nextModel;
    updateHeaderUI();
    updateNoModelBar();
    updateVisionHintBar();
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
            '<button type="button" class="pet-chat-adv-pill is-disabled" id="pet-chat-adv-pill" disabled aria-pressed="false" title="' + escAttr(tr('petChatAdvDisabledTip', 'Advanced Mode is disabled in Settings → Desktop Pet')) + '">' + esc(tr('petChatAdvPill', 'Advanced')) + '</button>' +
            '<button type="button" class="pet-chat-yolo-pill" id="pet-chat-yolo-pill" aria-pressed="false" title="' + escAttr(tr('petChatYoloReadyTip', 'Enable YOLO Mode (auto-approve all operations requiring confirmation)')) + '">' + esc(tr('petChatYoloPill', 'YOLO')) + '</button>' +
            '<button type="button" class="pet-chat-icon-btn pet-chat-simple-btn" id="pet-chat-simple-btn" aria-pressed="false" aria-label="' + escAttr(tr('petChatSimpleOffTip', 'Simple Mode (Off): click to show only collapsible thinking and replies, hiding tool calls')) + '" title="' + escAttr(tr('petChatSimpleOffTip', 'Simple Mode (Off): click to show only collapsible thinking and replies, hiding tool calls')) + '">' +
              '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="4" width="18" height="16" rx="3"/><line x1="7" y1="9" x2="17" y2="9"/><line x1="7" y1="14" x2="13" y2="14"/></svg>' +
            '</button>' +
            '<div class="pet-chat-opacity-ctrl" id="pet-chat-opacity-ctrl" title="' + escAttr(tr('petChatOverlayOpacityTip', 'Adjust background overlay opacity & blur')) + '">' +
              '<svg class="pet-chat-opacity-icon" width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M12 3a9 9 0 0 1 0 18z" fill="currentColor"/></svg>' +
              '<input type="range" class="pet-chat-opacity-slider" id="pet-chat-opacity-slider" min="0" max="100" step="1" value="100" aria-label="' + escAttr(tr('petChatOverlayOpacityLabel', 'Background overlay opacity')) + '" title="' + escAttr(tr('petChatOverlayOpacityTip', 'Adjust background overlay opacity & blur')) + '">' +
              '<span class="pet-chat-opacity-val" id="pet-chat-opacity-val">100%</span>' +
            '</div>' +
            '<button type="button" class="pet-chat-icon-btn" id="pet-chat-close-btn" aria-label="Close">×</button>' +
          '</div>' +
        '</div>' +
        '<div class="pet-chat-ui-banner" id="pet-chat-ui-banner" hidden>' +
          '<span id="pet-chat-ui-banner-text"></span>' +
          '<button type="button" class="btn btn-sm" id="pet-chat-ui-view-btn">' + esc(tr('petChatViewPage', 'View Page')) + '</button>' +
        '</div>' +
        '<div class="pet-chat-attached-banner" id="pet-chat-attached-ctx-banner" hidden>' +
          '<div class="pet-chat-attached-banner-info" id="pet-chat-attached-ctx-text"></div>' +
          '<div class="pet-chat-attached-banner-actions">' +
            '<button type="button" class="btn btn-sm" id="pet-chat-attached-preview-btn">' + esc(tr('petChatLogPreviewBtn', 'Preview Log')) + '</button>' +
          '</div>' +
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
        '<div class="pet-chat-adv-banner" id="pet-chat-adv-banner" hidden>' +
          '<span class="pet-chat-adv-banner-dot" aria-hidden="true"></span>' +
          '<span class="pet-chat-adv-banner-text" id="pet-chat-adv-banner-text"></span>' +
          '<button type="button" class="pet-chat-icon-btn pet-chat-adv-banner-close" id="pet-chat-adv-banner-close" title="' + escAttr(tr('petChatAdvActiveTip', 'Advanced Mode active (click to disable)')) + '" aria-label="' + escAttr(tr('petChatAdvActiveTip', 'Disable Advanced Mode')) + '">×</button>' +
        '</div>' +
        '<div class="pet-chat-yolo-banner" id="pet-chat-yolo-banner" hidden>' +
          '<span class="pet-chat-yolo-banner-dot" aria-hidden="true">⚡</span>' +
          '<span class="pet-chat-yolo-banner-text" id="pet-chat-yolo-banner-text"></span>' +
          '<button type="button" class="pet-chat-icon-btn pet-chat-yolo-banner-close" id="pet-chat-yolo-banner-close" title="' + escAttr(tr('petChatYoloActiveTip', 'YOLO Mode active — all approvals execute automatically (click to disable)')) + '" aria-label="' + escAttr(tr('petChatYoloActiveTip', 'Disable YOLO Mode')) + '">×</button>' +
        '</div>' +
        '<div class="pet-chat-footer" id="pet-chat-footer">' +
          '<div class="pet-chat-vision-hint" id="pet-chat-vision-hint" hidden>' +
            esc(tr('petChatVisionHint', 'The selected model may not declare vision capability. You can still send or switch to a multimodal model.')) +
          '</div>' +
          '<div class="pet-chat-input-thumbs" id="pet-chat-input-thumbs" hidden></div>' +
          '<div class="pet-chat-drop-hint">' + esc(tr('petChatDropImageHint', 'Drop images here to attach (PNG/JPG/WEBP/GIF, max 4)')) + '</div>' +
          '<div class="pet-chat-input-row">' +
            '<input type="file" id="pet-chat-image-input" accept="image/png,image/jpeg,image/webp,image/gif" multiple hidden>' +
            '<button type="button" class="pet-chat-icon-btn pet-chat-attach-btn" id="pet-chat-attach-btn" title="' + escAttr(tr('petChatAttachImage', 'Attach image (or Ctrl+V paste)')) + '" aria-label="' + escAttr(tr('petChatAttachImage', 'Attach image')) + '">' +
              '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="3" width="18" height="18" rx="3"/><circle cx="8.5" cy="8.5" r="1.5"/><path d="M21 15l-5-5L5 21"/></svg>' +
            '</button>' +
            '<textarea class="pet-chat-input" id="pet-chat-input" rows="1" placeholder="' + escAttr(tr('petChatPlaceholder', 'Ask TinyLab Assistant to inspect, navigate, or operate...')) + '"></textarea>' +
            '<button type="button" class="btn btn-primary pet-chat-send-btn" id="pet-chat-send-btn">' + esc(tr('petChatSend', 'Send')) + '</button>' +
          '</div>' +
          '<div class="pet-chat-footer-hint">' +
            '<span id="pet-chat-status-text">' + esc(tr('petChatDoubleClickHint', 'Double-click pet to toggle chat · Enter to send · Shift+Enter for newline · Ctrl+V to paste image')) + '</span>' +
            '<span id="pet-chat-session-hint"></span>' +
          '</div>' +
        '</div>' +
      '</div>';

    document.body.appendChild(overlay);
    bindOverlayEvents(overlay);
    applyOverlayOpacity(loadOverlayOpacity(), false);
    applySimpleMode(loadSimpleMode(), false);
    updateYoloModeUI();
    return overlay;
  }

  function copyTextToClipboard(text, btn) {
    var done = function () {
      if (!btn) return;
      var orig = btn.getAttribute('data-orig-label') || btn.textContent || tr('petChatCopyCode', 'Copy');
      if (!btn.getAttribute('data-orig-label')) btn.setAttribute('data-orig-label', orig);
      btn.textContent = tr('petChatCopied', 'Copied');
      btn.classList.add('is-copied');
      setTimeout(function () {
        btn.textContent = orig;
        btn.classList.remove('is-copied');
      }, 1800);
    };
    if (typeof navigator !== 'undefined' && navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
      navigator.clipboard.writeText(text).then(done).catch(function () {
        fallbackCopyText(text, done);
      });
      return;
    }
    fallbackCopyText(text, done);
  }

  function fallbackCopyText(text, onDone) {
    if (typeof document === 'undefined') return;
    try {
      var ta = document.createElement('textarea');
      ta.value = text;
      ta.style.position = 'fixed';
      ta.style.left = '-9999px';
      document.body.appendChild(ta);
      ta.select();
      document.execCommand('copy');
      document.body.removeChild(ta);
      if (onDone) onDone();
    } catch (_) {}
  }

  // ===================== 图片校验、压缩与待发队列 =====================

  function addPendingImageData(item) {
    if (!item || !item.dataUrl) return { ok: false, reason: 'empty' };
    var mime = String(item.mimeType || parseDataURLMime(item.dataUrl) || '').toLowerCase();
    if (!isAllowedImageMime(mime)) {
      notifyToast(tr('petChatImageUnsupported', 'Only PNG, JPEG, WebP, and GIF images are supported (SVG is rejected).'), 'warning');
      return { ok: false, reason: 'mime' };
    }
    if (state.running) {
      notifyToast(tr('petChatImageLocked', 'Wait for the current response before editing images.'), 'info');
      return { ok: false, reason: 'locked' };
    }
    if (state.pendingImages.length >= MAX_PENDING_IMAGES) {
      if (!item.silentLimit) {
        notifyToast(tr('petChatImageLimit', 'Up to {0} images per message.', [String(MAX_PENDING_IMAGES)]), 'warning');
      }
      return { ok: false, reason: 'limit' };
    }
    var sizeBytes = Number(item.sizeBytes) || estimateDataURLBytes(item.dataUrl);
    if (sizeBytes <= 0 || sizeBytes > MAX_DECODED_IMAGE_BYTES) {
      notifyToast(tr('petChatImageTooLarge', 'Image exceeds the 5 MB limit.'), 'warning');
      return { ok: false, reason: 'size' };
    }
    state.pendingImages.push({
      id: 'img-' + Date.now() + '-' + Math.random().toString(36).slice(2, 8),
      dataUrl: String(item.dataUrl),
      mimeType: mime,
      sizeBytes: sizeBytes,
      name: String(item.name || (shortMimeLabel(mime).toLowerCase() + '-image')).slice(0, 120),
    });
    renderPendingThumbs();
    updateVisionHintBar();
    return { ok: true };
  }

  function removePendingImage(idOrIndex) {
    if (state.running) return false;
    var prev = state.pendingImages.length;
    if (typeof idOrIndex === 'number') {
      if (idOrIndex >= 0 && idOrIndex < state.pendingImages.length) {
        state.pendingImages.splice(idOrIndex, 1);
      }
    } else {
      state.pendingImages = state.pendingImages.filter(function (img) { return img.id !== idOrIndex; });
    }
    if (state.pendingImages.length !== prev) {
      renderPendingThumbs();
      updateVisionHintBar();
      return true;
    }
    return false;
  }

  function clearPendingImages() {
    state.pendingImages = [];
    renderPendingThumbs();
    updateVisionHintBar();
  }

  function readFileAsDataURL(file) {
    return new Promise(function (resolve, reject) {
      if (typeof FileReader === 'undefined') {
        reject(new Error('FileReader unavailable'));
        return;
      }
      var fr = new FileReader();
      fr.onload = function () { resolve(String(fr.result || '')); };
      fr.onerror = function () { reject(new Error('read failed')); };
      fr.readAsDataURL(file);
    });
  }

  function detectCanvasAlpha(ctx, w, h) {
    try {
      var data = ctx.getImageData(0, 0, w, h).data;
      var step = Math.max(4, Math.floor(data.length / (4 * 4096)) * 4);
      for (var i = 3; i < data.length; i += step) {
        if (data[i] < 250) return true;
      }
    } catch (_) {}
    return false;
  }

  function compressImageIfNeeded(file, rawDataUrl) {
    var mime = String((file && file.type) || parseDataURLMime(rawDataUrl) || '').toLowerCase();
    var size = (file && typeof file.size === 'number') ? file.size : estimateDataURLBytes(rawDataUrl);
    if (mime === 'image/gif') {
      if (size > MAX_GIF_BYTES) {
        return Promise.reject(new Error(tr('petChatGifTooLarge', 'GIF exceeds the 4 MB limit.')));
      }
      return Promise.resolve({ dataUrl: rawDataUrl, mimeType: mime, sizeBytes: size });
    }
    if (typeof Image === 'undefined' || typeof document === 'undefined') {
      return Promise.resolve({ dataUrl: rawDataUrl, mimeType: mime, sizeBytes: size });
    }
    return new Promise(function (resolve) {
      var img = new Image();
      img.onload = function () {
        var nw = img.naturalWidth || img.width || 0;
        var nh = img.naturalHeight || img.height || 0;
        var needResize = nw > MAX_EDGE_PX || nh > MAX_EDGE_PX;
        var needCompress = size > COMPRESS_TRIGGER_BYTES || needResize;
        if (!needCompress || !nw || !nh) {
          resolve({ dataUrl: rawDataUrl, mimeType: mime, sizeBytes: size });
          return;
        }
        var scale = needResize ? Math.min(MAX_EDGE_PX / nw, MAX_EDGE_PX / nh) : 1;
        var tw = Math.max(1, Math.round(nw * scale));
        var th = Math.max(1, Math.round(nh * scale));
        try {
          var canvas = document.createElement('canvas');
          canvas.width = tw;
          canvas.height = th;
          var ctx = canvas.getContext('2d');
          if (!ctx) {
            resolve({ dataUrl: rawDataUrl, mimeType: mime, sizeBytes: size });
            return;
          }
          ctx.drawImage(img, 0, 0, tw, th);
          var hasAlpha = (mime === 'image/png' || mime === 'image/webp') && detectCanvasAlpha(ctx, tw, th);
          var targetMime = hasAlpha ? 'image/webp' : 'image/jpeg';
          var outUrl = canvas.toDataURL(targetMime, 0.88);
          var outMime = parseDataURLMime(outUrl) || targetMime;
          if (!isAllowedImageMime(outMime)) {
            resolve({ dataUrl: rawDataUrl, mimeType: mime, sizeBytes: size });
            return;
          }
          var outBytes = estimateDataURLBytes(outUrl);
          if (outBytes > 0 && (needResize || outBytes < size)) {
            resolve({ dataUrl: outUrl, mimeType: outMime, sizeBytes: outBytes });
          } else {
            resolve({ dataUrl: rawDataUrl, mimeType: mime, sizeBytes: size });
          }
        } catch (_) {
          resolve({ dataUrl: rawDataUrl, mimeType: mime, sizeBytes: size });
        }
      };
      img.onerror = function () {
        resolve({ dataUrl: rawDataUrl, mimeType: mime, sizeBytes: size });
      };
      img.src = rawDataUrl;
    });
  }

  function addPendingImageFiles(fileList) {
    var files = Array.prototype.slice.call(fileList || []);
    if (!files.length) return Promise.resolve([]);
    if (state.running) {
      notifyToast(tr('petChatImageLocked', 'Wait for the current response before editing images.'), 'info');
      return Promise.resolve([]);
    }
    var limitSkipped = 0;
    var unsupportedSkipped = 0;
    var chain = Promise.resolve([]);
    files.forEach(function (file) {
      chain = chain.then(function (results) {
        if (!file) return results;
        var mime = String(file.type || '').toLowerCase();
        if (!isAllowedImageMime(mime)) {
          unsupportedSkipped++;
          results.push({ ok: false, reason: 'mime' });
          return results;
        }
        if (state.pendingImages.length >= MAX_PENDING_IMAGES) {
          limitSkipped++;
          results.push({ ok: false, reason: 'limit' });
          return results;
        }
        if (mime === 'image/gif' && typeof file.size === 'number' && file.size > MAX_GIF_BYTES) {
          notifyToast(tr('petChatGifTooLarge', 'GIF exceeds the 4 MB limit.'), 'warning');
          results.push({ ok: false, reason: 'size' });
          return results;
        }
        return readFileAsDataURL(file).then(function (rawUrl) {
          return compressImageIfNeeded(file, rawUrl);
        }).then(function (processed) {
          var res = addPendingImageData({
            dataUrl: processed.dataUrl,
            mimeType: processed.mimeType,
            sizeBytes: processed.sizeBytes,
            name: file.name || '',
            silentLimit: true,
          });
          if (!res.ok && res.reason === 'limit') limitSkipped++;
          results.push(res);
          return results;
        }).catch(function (err) {
          notifyToast((err && err.message) || tr('petChatImageTooLarge', 'Image could not be processed.'), 'warning');
          results.push({ ok: false, reason: 'error' });
          return results;
        });
      });
    });
    return chain.then(function (results) {
      if (unsupportedSkipped > 0) {
        notifyToast(tr('petChatImageUnsupported', 'Only PNG, JPEG, WebP, and GIF images are supported (SVG is rejected).'), 'warning');
      }
      if (limitSkipped > 0) {
        notifyToast(tr('petChatImageLimit', 'Up to {0} images per message.', [String(MAX_PENDING_IMAGES)]), 'warning');
      }
      return results;
    });
  }

  function handlePasteEvent(e) {
    if (!e || !e.clipboardData || !e.clipboardData.items) return false;
    var items = e.clipboardData.items;
    var imgFiles = [];
    for (var i = 0; i < items.length; i++) {
      var it = items[i];
      if (!it || it.kind !== 'file') continue;
      var t = String(it.type || '').toLowerCase();
      var f = typeof it.getAsFile === 'function' ? it.getAsFile() : null;
      if (!t && f && f.type) {
        t = String(f.type).toLowerCase();
      }
      if (t.indexOf('image/') === 0) {
        if (f) imgFiles.push(f);
        else imgFiles.push({ type: t, name: 'pasted' });
      }
    }
    if (!imgFiles.length) return false;
    if (typeof e.preventDefault === 'function') e.preventDefault();
    addPendingImageFiles(imgFiles);
    return true;
  }

  function renderPendingThumbs() {
    if (typeof document === 'undefined') return;
    var box = document.getElementById('pet-chat-input-thumbs');
    if (!box) return;
    if (!state.pendingImages.length) {
      box.hidden = true;
      box.innerHTML = '';
      return;
    }
    box.hidden = false;
    box.innerHTML = state.pendingImages.map(function (img, idx) {
      var meta = shortMimeLabel(img.mimeType) + ' · ' + formatBytes(img.sizeBytes);
      var title = (img.name ? img.name + ' · ' : '') + meta;
      return '<div class="pet-chat-input-thumb" title="' + escAttr(title) + '">' +
        '<img class="pet-chat-thumb-img" src="' + escAttr(img.dataUrl) + '" alt="' + escAttr(img.name || meta) + '" data-pet-lightbox-src="' + escAttr(img.dataUrl) + '" data-pet-lightbox-alt="' + escAttr(title) + '">' +
        '<span class="pet-chat-thumb-meta">' + esc(shortMimeLabel(img.mimeType)) + '</span>' +
        '<button type="button" class="pet-chat-thumb-del" data-pet-remove-img="' + idx + '"' + (state.running ? ' disabled' : '') + ' aria-label="' + escAttr(tr('delete', 'Delete')) + '">×</button>' +
      '</div>';
    }).join('');
  }

  function updateVisionHintBar() {
    if (typeof document === 'undefined') return;
    var bar = document.getElementById('pet-chat-vision-hint');
    if (!bar) return;
    var res = resolveCurrentModel();
    var show = state.pendingImages.length > 0 && !!res.model && isModelMissingVision(res.model);
    bar.hidden = !show;
  }

  // ===================== 独立轻量图片灯箱 (z-index: 9460) =====================

  function applyLightboxTransform() {
    if (!state.lightbox) return;
    var img = state.lightbox.querySelector('.pet-chat-lightbox-img');
    if (!img) return;
    var s = state.lightboxState;
    img.style.transform = 'translate(' + s.tx + 'px, ' + s.ty + 'px) scale(' + s.scale + ')';
    var zoomLabel = state.lightbox.querySelector('.pet-chat-lightbox-zoom');
    if (zoomLabel) zoomLabel.textContent = Math.round(s.scale * 100) + '%';
  }

  function resetLightboxTransform() {
    state.lightboxState.scale = 1;
    state.lightboxState.tx = 0;
    state.lightboxState.ty = 0;
    state.lightboxState.dragging = false;
    applyLightboxTransform();
  }

  function closeLightbox() {
    if (state.lightbox) {
      var cleanup = state.lightbox.__cleanup;
      if (state.lightbox.parentNode) {
        state.lightbox.parentNode.removeChild(state.lightbox);
      }
      state.lightbox = null;
      if (typeof cleanup === 'function') cleanup();
    }
    resetLightboxTransform();
  }

  function openLightbox(src, alt) {
    if (typeof document === 'undefined' || !src) return false;
    closeLightbox();
    resetLightboxTransform();

    var ov = document.createElement('div');
    ov.className = 'pet-chat-lightbox';
    ov.id = 'pet-chat-lightbox';
    ov.setAttribute('role', 'dialog');
    ov.setAttribute('aria-modal', 'true');
    ov.setAttribute('aria-label', tr('petChatLightboxTitle', 'Image Preview'));
    ov.innerHTML =
      '<div class="pet-chat-lightbox-toolbar">' +
        '<span class="pet-chat-lightbox-alt">' + esc(alt || '') + '</span>' +
        '<span class="pet-chat-lightbox-zoom">100%</span>' +
        '<button type="button" class="pet-chat-icon-btn" id="pet-chat-lightbox-reset" title="' + escAttr(tr('petChatLightboxReset', 'Reset Zoom')) + '">1:1</button>' +
        '<button type="button" class="pet-chat-icon-btn" id="pet-chat-lightbox-close" aria-label="Close">×</button>' +
      '</div>' +
      '<div class="pet-chat-lightbox-stage">' +
        '<img class="pet-chat-lightbox-img" src="' + escAttr(src) + '" alt="' + escAttr(alt || '') + '" draggable="false">' +
      '</div>';

    var img = ov.querySelector('.pet-chat-lightbox-img');
    var stage = ov.querySelector('.pet-chat-lightbox-stage');

    ov.addEventListener('click', function (e) {
      if (e.target === ov || e.target === stage) closeLightbox();
    });
    ov.querySelector('#pet-chat-lightbox-close').addEventListener('click', closeLightbox);
    ov.querySelector('#pet-chat-lightbox-reset').addEventListener('click', resetLightboxTransform);
    img.addEventListener('dblclick', resetLightboxTransform);

    stage.addEventListener('wheel', function (e) {
      if (typeof e.preventDefault === 'function') e.preventDefault();
      var factor = e.deltaY < 0 ? 1.15 : 0.87;
      var next = Math.min(6, Math.max(0.5, state.lightboxState.scale * factor));
      state.lightboxState.scale = next;
      if (next === 1) {
        state.lightboxState.tx = 0;
        state.lightboxState.ty = 0;
      }
      applyLightboxTransform();
    }, { passive: false });

    img.addEventListener('mousedown', function (e) {
      if (e.button !== 0) return;
      e.preventDefault();
      state.lightboxState.dragging = true;
      state.lightboxState.startX = e.clientX;
      state.lightboxState.startY = e.clientY;
      state.lightboxState.baseTx = state.lightboxState.tx;
      state.lightboxState.baseTy = state.lightboxState.ty;
      img.classList.add('is-dragging');
    });

    var onMove = function (e) {
      if (!state.lightbox || !state.lightboxState.dragging) return;
      state.lightboxState.tx = state.lightboxState.baseTx + (e.clientX - state.lightboxState.startX);
      state.lightboxState.ty = state.lightboxState.baseTy + (e.clientY - state.lightboxState.startY);
      applyLightboxTransform();
    };
    var onUp = function () {
      if (!state.lightboxState.dragging) return;
      state.lightboxState.dragging = false;
      if (img && img.classList) img.classList.remove('is-dragging');
    };
    document.addEventListener('mousemove', onMove);
    document.addEventListener('mouseup', onUp);

    ov.__cleanup = function () {
      document.removeEventListener('mousemove', onMove);
      document.removeEventListener('mouseup', onUp);
    };

    document.body.appendChild(ov);
    state.lightbox = ov;
    return true;
  }

  // ===================== 事件绑定 =====================

  function bindOverlayEvents(overlay) {
    var overlayPressTarget = null;
    var recordPress = function (e) { overlayPressTarget = e ? e.target : null; };
    overlay.addEventListener('pointerdown', recordPress, true);
    overlay.addEventListener('mousedown', recordPress, true);
    overlay.addEventListener('click', function (e) {
      var pressed = overlayPressTarget;
      overlayPressTarget = null;
      if (e && e.target === overlay && (pressed === null || pressed === overlay)) {
        closePetChatModal();
      }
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
    var advPill = q('pet-chat-adv-pill');
    if (advPill) advPill.addEventListener('click', toggleAdvancedMode);
    var advBannerClose = q('pet-chat-adv-banner-close');
    if (advBannerClose) {
      advBannerClose.addEventListener('click', function () {
        if (state.advancedMode) {
          state.advancedMode = false;
          updateAdvancedModeUI();
        }
      });
    }
    var yoloPill = q('pet-chat-yolo-pill');
    if (yoloPill) yoloPill.addEventListener('click', toggleYoloMode);
    var yoloBannerClose = q('pet-chat-yolo-banner-close');
    if (yoloBannerClose) {
      yoloBannerClose.addEventListener('click', function () {
        if (state.yoloMode) {
          state.yoloMode = false;
          updateYoloModeUI();
        }
      });
    }
    var simpleBtn = q('pet-chat-simple-btn');
    if (simpleBtn) simpleBtn.addEventListener('click', toggleSimpleMode);
    var opacityCtrl = q('pet-chat-opacity-ctrl');
    if (opacityCtrl) {
      var stopProp = function (e) { if (e && typeof e.stopPropagation === 'function') e.stopPropagation(); };
      opacityCtrl.addEventListener('click', stopProp);
      opacityCtrl.addEventListener('mousedown', stopProp);
      opacityCtrl.addEventListener('pointerdown', stopProp);
    }
    var opacitySlider = q('pet-chat-opacity-slider');
    if (opacitySlider) {
      var onOpacityChange = function (e) {
        if (e && typeof e.stopPropagation === 'function') e.stopPropagation();
        applyOverlayOpacity(opacitySlider.value, true);
      };
      opacitySlider.addEventListener('input', onOpacityChange);
      opacitySlider.addEventListener('change', onOpacityChange);
    }
    q('pet-chat-ui-view-btn').addEventListener('click', function () {
      state.uiChangedHint = '';
      updateUIBanner();
      closePetChatModal();
    });
    var previewBtn = q('pet-chat-attached-preview-btn');
    if (previewBtn) {
      previewBtn.addEventListener('click', function () {
        if (state.attachedContext && state.attachedContext.sourceSessionId) {
          openLogPreviewOverlay(state.attachedContext.sourceSessionId);
        }
      });
    }
    q('pet-chat-nomodel-pick').addEventListener('click', openModelSelector);
    q('pet-chat-nomodel-prov').addEventListener('click', function () {
      closePetChatModal();
      if (root && typeof root.navigateTo === 'function') root.navigateTo('providers');
    });

    var input = q('pet-chat-input');
    input.addEventListener('input', autoResizeInput);
    input.addEventListener('paste', handlePasteEvent);
    input.addEventListener('keydown', function (e) {
      if (e.key === 'Enter' && !e.shiftKey) {
        e.preventDefault();
        if (!state.running) sendMessage(input.value);
      }
    });

    var imgInput = q('pet-chat-image-input');
    q('pet-chat-attach-btn').addEventListener('click', function () {
      if (state.running) return;
      if (imgInput) imgInput.click();
    });
    if (imgInput) {
      imgInput.addEventListener('change', function () {
        if (imgInput.files && imgInput.files.length) {
          addPendingImageFiles(imgInput.files);
        }
        imgInput.value = '';
      });
    }

    var footer = q('pet-chat-footer');
    if (footer) {
      footer.addEventListener('dragover', function (e) {
        if (!e.dataTransfer) return;
        e.preventDefault();
        footer.classList.add('is-dragover');
      });
      footer.addEventListener('dragleave', function (e) {
        if (e.currentTarget && e.relatedTarget && e.currentTarget.contains(e.relatedTarget)) return;
        footer.classList.remove('is-dragover');
      });
      footer.addEventListener('drop', function (e) {
        e.preventDefault();
        footer.classList.remove('is-dragover');
        if (e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files.length) {
          addPendingImageFiles(e.dataTransfer.files);
        }
      });
    }

    q('pet-chat-input-thumbs').addEventListener('click', function (e) {
      var delBtn = e.target && e.target.closest ? e.target.closest('[data-pet-remove-img]') : null;
      if (delBtn) {
        e.stopPropagation();
        removePendingImage(Number(delBtn.getAttribute('data-pet-remove-img')));
        return;
      }
      var thumb = e.target && e.target.closest ? e.target.closest('[data-pet-lightbox-src]') : null;
      if (thumb) {
        openLightbox(thumb.getAttribute('data-pet-lightbox-src'), thumb.getAttribute('data-pet-lightbox-alt'));
      }
    });

    q('pet-chat-send-btn').addEventListener('click', function () {
      if (state.running) stopRun();
      else sendMessage(input.value);
    });

    q('pet-chat-session-list').addEventListener('click', function (e) {
      var analyzeBtn = e.target && e.target.closest ? e.target.closest('[data-pet-analyze-sess]') : null;
      if (analyzeBtn) {
        e.stopPropagation();
        analyzeSession(analyzeBtn.getAttribute('data-pet-analyze-sess'));
        return;
      }
      var saveBtn = e.target && e.target.closest ? e.target.closest('[data-pet-save-sess]') : null;
      if (saveBtn) {
        e.stopPropagation();
        saveSessionLog(saveBtn.getAttribute('data-pet-save-sess'));
        return;
      }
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
      var copyBtn = e.target && e.target.closest ? e.target.closest('[data-tl-copy-code]') : null;
      if (copyBtn) {
        var wrap = copyBtn.closest ? copyBtn.closest('.tl-code-block') : null;
        var codeEl = wrap ? wrap.querySelector('pre code, pre') : null;
        if (codeEl) copyTextToClipboard(codeEl.textContent || '', copyBtn);
        return;
      }
      var thumb = e.target && e.target.closest ? e.target.closest('[data-pet-lightbox-src]') : null;
      if (thumb) {
        openLightbox(thumb.getAttribute('data-pet-lightbox-src'), thumb.getAttribute('data-pet-lightbox-alt'));
        return;
      }
      var mdImg = e.target && e.target.closest ? e.target.closest('.tl-md-img') : null;
      if (mdImg) {
        openLightbox(mdImg.getAttribute('src'), mdImg.getAttribute('alt') || '');
        return;
      }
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
        var nonce = actBtn.getAttribute('data-confirm-nonce') || '';
        var box = actBtn.closest('[data-approval-box]');
        var reasonEl = box ? box.querySelector('.pet-chat-approval-reason') : null;
        submitApproval(runId, approvalId, act === 'approve', reasonEl ? reasonEl.value : '', nonce);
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

    var attachBtn = document.getElementById('pet-chat-attach-btn');
    if (attachBtn) attachBtn.disabled = !!state.running;

    var sessHint = document.getElementById('pet-chat-session-hint');
    if (sessHint) sessHint.textContent = state.sessionId ? ('#' + state.sessionId.slice(-6)) : '';
    updateAdvancedModeUI();
    updateYoloModeUI();
    applySimpleMode(state.simpleMode, false);
    renderPendingThumbs();
    updateVisionHintBar();
  }

  function isAdvancedAvailable() {
    return !!(state.capabilities && state.capabilities.advancedModeAvailable);
  }

  function isAnalysisSession() {
    return !!(state.attachedContext && state.attachedContext.sourceSessionId);
  }

  function updateAdvancedModeUI() {
    var avail = isAdvancedAvailable();
    var inAnalysis = isAnalysisSession();
    if (!avail || inAnalysis) {
      state.advancedMode = false;
    }
    if (typeof document === 'undefined') return;
    var pill = document.getElementById('pet-chat-adv-pill');
    if (pill) {
      var canToggle = avail && !inAnalysis;
      pill.disabled = !canToggle;
      pill.classList.toggle('is-disabled', !canToggle);
      pill.classList.toggle('is-active', !!state.advancedMode && canToggle);
      pill.setAttribute('aria-pressed', (state.advancedMode && canToggle) ? 'true' : 'false');
      pill.textContent = tr('petChatAdvPill', 'Advanced');
      if (!avail) {
        pill.title = tr('petChatAdvDisabledTip', 'Advanced Mode is disabled in Settings → Desktop Pet');
      } else if (inAnalysis) {
        pill.title = tr('petChatAdvBlockedAnalysis', 'Advanced Mode is disabled in session diagnostic chats');
      } else if (state.advancedMode) {
        pill.title = tr('petChatAdvActiveTip', 'Advanced Mode active (click to disable)');
      } else {
        pill.title = tr('petChatAdvReadyTip', 'Enable Advanced Mode (local workspace files & shell)');
      }
    }
    var banner = document.getElementById('pet-chat-adv-banner');
    var bannerTxt = document.getElementById('pet-chat-adv-banner-text');
    if (banner && bannerTxt) {
      if (state.advancedMode && avail && !inAnalysis) {
        var caps = state.capabilities || {};
        var ws = caps.advancedWorkspaceLabel || 'workspace';
        var sh = caps.advancedModeShell || 'powershell';
        var pol = caps.harnessReadOnly ? 'read-only' : (caps.defaultPolicy || 'tiered');
        bannerTxt.textContent = tr(
          'petChatAdvBannerText',
          'Advanced Mode active · Workspace: {0} · Shell: {1} · Policy: {2}',
          [ws, sh, pol]
        );
        banner.hidden = false;
      } else {
        banner.hidden = true;
        bannerTxt.textContent = '';
      }
    }
  }

  function closeAdvConfirmOverlay() {
    if (state.advConfirmOverlay && state.advConfirmOverlay.el && state.advConfirmOverlay.el.parentNode) {
      state.advConfirmOverlay.el.parentNode.removeChild(state.advConfirmOverlay.el);
    }
    state.advConfirmOverlay = null;
  }

  function openAdvConfirmOverlay() {
    if (typeof document === 'undefined') return false;
    closeAdvConfirmOverlay();
    var caps = state.capabilities || {};
    var ws = caps.advancedWorkspaceLabel || 'workspace';
    var sh = caps.advancedModeShell || 'powershell';
    var ov = document.createElement('div');
    ov.id = 'pet-chat-adv-confirm-overlay';
    ov.className = 'pet-chat-adv-confirm-overlay';
    ov.setAttribute('role', 'dialog');
    ov.setAttribute('aria-modal', 'true');
    ov.setAttribute('aria-label', tr('petChatAdvConfirmTitle', 'Enable Advanced Mode?'));
    ov.innerHTML =
      '<div class="pet-chat-adv-confirm-card">' +
        '<div class="pet-chat-adv-confirm-head">' +
          '<strong>' + esc(tr('petChatAdvConfirmTitle', 'Enable Advanced Mode?')) + '</strong>' +
          '<button type="button" class="pet-chat-icon-btn" id="pet-chat-adv-confirm-close" aria-label="Close">×</button>' +
        '</div>' +
        '<div class="pet-chat-adv-confirm-body">' +
          '<p>' + esc(tr('petChatAdvConfirmDesc', 'Advanced Mode grants the assistant access to local workspace files (read/edit/write) and shell commands inside the configured sandbox.')) + '</p>' +
          '<div class="pet-chat-adv-confirm-meta">' +
            '<span><strong>' + esc(tr('petChatAdvWorkspaceLabel', 'Workspace')) + ':</strong> ' + esc(ws) + '</span>' +
            '<span><strong>' + esc(tr('petChatAdvShellLabel', 'Shell')) + ':</strong> ' + esc(sh) + '</span>' +
          '</div>' +
          '<p class="pet-chat-adv-confirm-warn">' + esc(tr('petChatAdvConfirmWarn', 'Write, edit, and non-read-only shell commands still require your explicit approval in tiered policy, and destructive commands always ask for confirmation.')) + '</p>' +
        '</div>' +
        '<div class="pet-chat-adv-confirm-foot">' +
          '<button type="button" class="btn btn-sm" id="pet-chat-adv-confirm-cancel">' + esc(tr('cancel', 'Cancel')) + '</button>' +
          '<button type="button" class="btn btn-sm btn-primary" id="pet-chat-adv-confirm-ok">' + esc(tr('petChatAdvConfirmOk', 'Enable Advanced Mode')) + '</button>' +
        '</div>' +
      '</div>';
    ov.addEventListener('click', function (e) {
      if (e.target === ov) closeAdvConfirmOverlay();
    });
    document.body.appendChild(ov);
    var closeBtn = ov.querySelector('#pet-chat-adv-confirm-close');
    var cancelBtn = ov.querySelector('#pet-chat-adv-confirm-cancel');
    var okBtn = ov.querySelector('#pet-chat-adv-confirm-ok');
    if (closeBtn) closeBtn.addEventListener('click', closeAdvConfirmOverlay);
    if (cancelBtn) cancelBtn.addEventListener('click', closeAdvConfirmOverlay);
    if (okBtn) {
      okBtn.addEventListener('click', function () {
        writeSessionStorage(ADV_CONFIRMED_KEY, '1');
        state.advancedMode = true;
        closeAdvConfirmOverlay();
        updateAdvancedModeUI();
      });
    }
    state.advConfirmOverlay = { el: ov, close: closeAdvConfirmOverlay };
    return true;
  }

  function toggleAdvancedMode() {
    if (!isAdvancedAvailable()) {
      notifyToast(tr('petChatAdvDisabledTip', 'Advanced Mode is disabled in Settings → Desktop Pet'), 'warning');
      return false;
    }
    if (isAnalysisSession()) {
      notifyToast(tr('petChatAdvBlockedAnalysis', 'Advanced Mode is disabled in session diagnostic chats'), 'warning');
      return false;
    }
    if (state.advancedMode) {
      state.advancedMode = false;
      updateAdvancedModeUI();
      return false;
    }
    if (readSessionStorage(ADV_CONFIRMED_KEY) === '1') {
      state.advancedMode = true;
      updateAdvancedModeUI();
      return true;
    }
    openAdvConfirmOverlay();
    return false;
  }

  // ===================== YOLO 模式（自动批准执行 + 首次风险提示） =====================

  function isHarnessReadOnly() {
    return !!(state.capabilities && state.capabilities.harnessReadOnly);
  }

  function isYoloBlocked() {
    return isAnalysisSession() || isHarnessReadOnly();
  }

  function updateYoloModeUI() {
    var inAnalysis = isAnalysisSession();
    var readOnly = isHarnessReadOnly();
    var canToggle = !inAnalysis && !readOnly;
    if (!canToggle) {
      state.yoloMode = false;
    }
    if (typeof document === 'undefined') return;
    var pill = document.getElementById('pet-chat-yolo-pill');
    if (pill) {
      pill.disabled = !canToggle;
      pill.classList.toggle('is-disabled', !canToggle);
      pill.classList.toggle('is-active', !!state.yoloMode && canToggle);
      pill.setAttribute('aria-pressed', (state.yoloMode && canToggle) ? 'true' : 'false');
      pill.textContent = tr('petChatYoloPill', 'YOLO');
      if (inAnalysis) {
        pill.title = tr('petChatYoloBlockedAnalysis', 'YOLO Mode is disabled in session diagnostic chats');
      } else if (readOnly) {
        pill.title = tr('petChatYoloBlockedReadOnly', 'YOLO Mode is disabled while Harness Read-Only mode is active');
      } else if (state.yoloMode) {
        pill.title = tr('petChatYoloActiveTip', 'YOLO Mode active — all approvals execute automatically (click to disable)');
      } else {
        pill.title = tr('petChatYoloReadyTip', 'Enable YOLO Mode (auto-approve all operations requiring confirmation)');
      }
    }
    var banner = document.getElementById('pet-chat-yolo-banner');
    var bannerTxt = document.getElementById('pet-chat-yolo-banner-text');
    if (banner && bannerTxt) {
      if (state.yoloMode && canToggle) {
        bannerTxt.textContent = tr('petChatYoloBannerText', 'YOLO Mode active · All operations requiring approval will execute automatically');
        banner.hidden = false;
      } else {
        banner.hidden = true;
        bannerTxt.textContent = '';
      }
    }
  }

  function closeYoloConfirmOverlay() {
    if (state.yoloConfirmOverlay && state.yoloConfirmOverlay.el && state.yoloConfirmOverlay.el.parentNode) {
      state.yoloConfirmOverlay.el.parentNode.removeChild(state.yoloConfirmOverlay.el);
    }
    state.yoloConfirmOverlay = null;
  }

  function autoApprovePendingApprovals() {
    if (!state.yoloMode || isYoloBlocked()) return 0;
    var count = 0;
    var reason = tr('petChatYoloAutoApprovedReason', 'Auto-approved by YOLO mode');
    for (var i = 0; i < state.messages.length; i++) {
      var steps = state.messages[i] && state.messages[i].steps;
      if (!Array.isArray(steps)) continue;
      for (var j = 0; j < steps.length; j++) {
        var ap = steps[j] && steps[j].approval;
        if (ap && ap.state === 'pending' && !ap.submitting && ap.approvalId && ap.runId) {
          count++;
          submitApproval(ap.runId, ap.approvalId, true, reason, ap.uiConfirmNonce);
        }
      }
    }
    return count;
  }

  function openYoloConfirmOverlay() {
    if (typeof document === 'undefined' || isYoloBlocked()) return false;
    closeYoloConfirmOverlay();
    var ov = document.createElement('div');
    ov.id = 'pet-chat-yolo-confirm-overlay';
    ov.className = 'pet-chat-yolo-confirm-overlay';
    ov.setAttribute('role', 'dialog');
    ov.setAttribute('aria-modal', 'true');
    ov.setAttribute('aria-label', tr('petChatYoloConfirmTitle', 'Enable YOLO Mode?'));
    ov.innerHTML =
      '<div class="pet-chat-yolo-confirm-card">' +
        '<div class="pet-chat-yolo-confirm-head">' +
          '<strong>' + esc(tr('petChatYoloConfirmTitle', 'Enable YOLO Mode?')) + '</strong>' +
          '<button type="button" class="pet-chat-icon-btn" id="pet-chat-yolo-confirm-close" aria-label="Close">×</button>' +
        '</div>' +
        '<div class="pet-chat-yolo-confirm-body">' +
          '<p>' + esc(tr('petChatYoloConfirmDesc', 'When YOLO Mode is enabled, every operation that normally requires your approval (including creating, modifying, or deleting providers, combos, settings, and local file or shell actions) will be automatically approved and executed without prompting.')) + '</p>' +
          '<p class="pet-chat-yolo-confirm-warn">' + esc(tr('petChatYoloConfirmWarn', 'Risk warning: Automated changes may modify or delete configurations and local files immediately. Enable only if you accept this risk. You can turn it off at any time.')) + '</p>' +
        '</div>' +
        '<div class="pet-chat-yolo-confirm-actions">' +
          '<button type="button" class="btn btn-sm" id="pet-chat-yolo-confirm-cancel">' + esc(tr('cancel', 'Cancel')) + '</button>' +
          '<button type="button" class="btn btn-sm btn-danger" id="pet-chat-yolo-confirm-ok">' + esc(tr('petChatYoloConfirmOk', 'Accept Risk & Enable YOLO')) + '</button>' +
        '</div>' +
      '</div>';
    var yoloPressTarget = null;
    var recordYoloPress = function (e) { yoloPressTarget = e ? e.target : null; };
    ov.addEventListener('pointerdown', recordYoloPress, true);
    ov.addEventListener('mousedown', recordYoloPress, true);
    ov.addEventListener('click', function (e) {
      var pressed = yoloPressTarget;
      yoloPressTarget = null;
      if (e && e.target === ov && (pressed === null || pressed === ov)) closeYoloConfirmOverlay();
    });
    document.body.appendChild(ov);
    var closeBtn = ov.querySelector('#pet-chat-yolo-confirm-close');
    var cancelBtn = ov.querySelector('#pet-chat-yolo-confirm-cancel');
    var okBtn = ov.querySelector('#pet-chat-yolo-confirm-ok');
    if (closeBtn) closeBtn.addEventListener('click', closeYoloConfirmOverlay);
    if (cancelBtn) cancelBtn.addEventListener('click', closeYoloConfirmOverlay);
    if (okBtn) {
      okBtn.addEventListener('click', function () {
        if (isYoloBlocked()) {
          closeYoloConfirmOverlay();
          updateYoloModeUI();
          return;
        }
        writeSessionStorage(YOLO_CONFIRMED_KEY, '1');
        state.yoloMode = true;
        closeYoloConfirmOverlay();
        updateYoloModeUI();
        autoApprovePendingApprovals();
      });
    }
    state.yoloConfirmOverlay = { el: ov, close: closeYoloConfirmOverlay };
    return true;
  }

  function toggleYoloMode() {
    if (isAnalysisSession()) {
      notifyToast(tr('petChatYoloBlockedAnalysis', 'YOLO Mode is disabled in session diagnostic chats'), 'warning');
      return false;
    }
    if (isHarnessReadOnly()) {
      notifyToast(tr('petChatYoloBlockedReadOnly', 'YOLO Mode is disabled while Harness Read-Only mode is active'), 'warning');
      return false;
    }
    if (state.yoloMode) {
      state.yoloMode = false;
      updateYoloModeUI();
      return false;
    }
    if (readSessionStorage(YOLO_CONFIRMED_KEY) === '1') {
      state.yoloMode = true;
      updateYoloModeUI();
      autoApprovePendingApprovals();
      return true;
    }
    openYoloConfirmOverlay();
    return false;
  }

  // ===================== 简易模式（仅界面隐藏工具调用，保留可折叠思考与回复） =====================

  function loadSimpleMode() {
    return readStorage(SIMPLE_MODE_KEY) === '1';
  }

  function applySimpleMode(enabled, persist) {
    var on = !!enabled;
    state.simpleMode = on;
    if (persist) writeStorage(SIMPLE_MODE_KEY, on ? '1' : '0');
    if (typeof document !== 'undefined') {
      var dlg = document.getElementById('pet-chat-dialog');
      if (dlg && dlg.classList && typeof dlg.classList.toggle === 'function') {
        dlg.classList.toggle('is-simple-mode', on);
      }
      var btn = document.getElementById('pet-chat-simple-btn');
      if (btn) {
        if (btn.classList && typeof btn.classList.toggle === 'function') {
          btn.classList.toggle('is-active', on);
        }
        if (typeof btn.setAttribute === 'function') {
          btn.setAttribute('aria-pressed', on ? 'true' : 'false');
        }
        var tip = on
          ? tr('petChatSimpleOnTip', 'Simple Mode (On): showing only collapsible thinking and replies — click to show full details')
          : tr('petChatSimpleOffTip', 'Simple Mode (Off): click to show only collapsible thinking and replies, hiding tool calls');
        btn.title = tip;
        if (typeof btn.setAttribute === 'function') {
          btn.setAttribute('aria-label', tip);
        }
      }
    }
    return on;
  }

  function toggleSimpleMode() {
    return applySimpleMode(!state.simpleMode, true);
  }

  // ===================== 变更类工具完成后自动刷新底层主界面 =====================

  var MUTATING_UI_TOOL_SCOPES = {
    provider_create: ['providers', 'endpoint', 'quickslots', 'models'],
    provider_update: ['providers', 'endpoint', 'quickslots', 'models'],
    provider_delete: ['providers', 'endpoint', 'quickslots', 'models'],
    provider_reorder: ['providers', 'endpoint'],
    provider_bind_local_engine: ['providers', 'endpoint', 'models'],
    key_add: ['providers', 'endpoint'],
    key_update: ['providers', 'endpoint'],
    key_delete: ['providers', 'endpoint'],
    key_activate: ['providers', 'endpoint'],
    model_upsert: ['providers', 'endpoint', 'quickslots', 'models'],
    model_delete: ['providers', 'endpoint', 'quickslots', 'models'],
    combo_create: ['combos', 'endpoint', 'quickslots', 'models'],
    combo_update: ['combos', 'endpoint', 'quickslots', 'models'],
    combo_delete: ['combos', 'endpoint', 'quickslots', 'models'],
    combo_reorder: ['combos', 'endpoint'],
    combo_cleanup: ['combos', 'endpoint', 'quickslots', 'models'],
    quickslot_create: ['endpoint', 'quickslots', 'models'],
    quickslot_update: ['endpoint', 'quickslots', 'models'],
    quickslot_delete: ['endpoint', 'quickslots', 'models'],
    quickslot_reorder: ['endpoint', 'quickslots'],
    quickslot_select: ['endpoint', 'quickslots'],
    quickslot_cleanup: ['endpoint', 'quickslots', 'models'],
    quickslot_preset_apply: ['endpoint', 'quickslots', 'models'],
    quickslot_preset_save: ['endpoint', 'quickslots'],
    quickslot_preset_delete: ['endpoint', 'quickslots'],
    settings_update: ['endpoint', 'providers', 'quickslots', 'models'],
    auth_password_configure: ['endpoint'],
    system_reload: ['endpoint', 'providers', 'combos', 'quickslots', 'models'],
    engine_upsert: ['endpoint', 'providers', 'models'],
    engine_delete: ['endpoint', 'providers', 'models'],
    engine_set_enabled: ['endpoint', 'providers', 'models'],
    engine_start: ['endpoint', 'providers', 'models'],
    engine_stop: ['endpoint', 'providers', 'models'],
    engine_stop_all: ['endpoint', 'providers', 'models'],
    freehub_claim: ['providers', 'endpoint', 'monitor'],
    freehub_claim_all: ['providers', 'endpoint', 'monitor'],
    monitor_clear_usage: ['monitor'],
    monitor_reset_quota: ['monitor'],
    trace_clear: ['monitor'],
    console_logs_clear: ['monitor'],
  };

  var MUTATING_UI_DOMAIN_SCOPES = {
    providers: ['providers', 'endpoint', 'quickslots', 'models'],
    combos: ['combos', 'endpoint', 'quickslots', 'models'],
    quickslots: ['endpoint', 'quickslots', 'models'],
    settings: ['endpoint', 'providers', 'quickslots', 'models'],
    local_engine: ['endpoint', 'providers', 'models'],
    freehub: ['providers', 'endpoint', 'monitor'],
    monitor: ['monitor'],
  };

  function isFreeHubViewActive() {
    if (root && root.__jethubActive) return true;
    if (typeof document !== 'undefined' && typeof document.getElementById === 'function' && document.getElementById('free-hub-root')) {
      return true;
    }
    return false;
  }

  // 优先依据 #page-content 当前真实挂载的视图 DOM 判定所在页面，
  // 避免从 Settings 进入 Provider 详情页或原位挂载 Free Hub 时被 .nav-item.active 误判。
  function getActiveMainPage() {
    if (isFreeHubViewActive()) return 'free-hub';
    if (typeof document !== 'undefined') {
      var container = typeof document.getElementById === 'function' ? document.getElementById('page-content') : null;
      var scope = (container && typeof container.querySelector === 'function') ? container : document;
      if (scope && typeof scope.querySelector === 'function') {
        if (scope.querySelector('.provider-detail')) return 'provider-detail';
        if (scope.querySelector('.settings-layout')) return 'endpoint';
        if (scope.querySelector('.usage-header')) return 'monitor';
      }
      if (typeof document.getElementById === 'function') {
        if (document.getElementById('provider-list')) return 'providers';
        if (document.getElementById('combo-list')) return 'combos';
        if (document.getElementById('quota-tbody')) return 'monitor';
      }
      if (typeof document.querySelector === 'function') {
        var nav = document.querySelector('.nav-item.active');
        if (nav) {
          var pg = (nav.dataset && nav.dataset.page) || (typeof nav.getAttribute === 'function' ? nav.getAttribute('data-page') : '');
          if (pg) return pg;
        }
      }
    }
    if (root && typeof root.currentPage === 'string' && root.currentPage) {
      return root.currentPage;
    }
    return '';
  }

  function resolveUIRefreshScopes(toolName, domain, risk) {
    var name = String(toolName || '').trim();
    if (name && Object.prototype.hasOwnProperty.call(MUTATING_UI_TOOL_SCOPES, name)) {
      return MUTATING_UI_TOOL_SCOPES[name];
    }
    var rk = String(risk || '').toLowerCase();
    if (rk === 'write' || rk === 'destructive') {
      var dom = String(domain || '').trim();
      if (dom && Object.prototype.hasOwnProperty.call(MUTATING_UI_DOMAIN_SCOPES, dom)) {
        return MUTATING_UI_DOMAIN_SCOPES[dom];
      }
    }
    return null;
  }

  function flushBackgroundUIRefresh() {
    if (state.uiRefreshTimer) {
      clearTimeout(state.uiRefreshTimer);
      state.uiRefreshTimer = null;
    }
    if (state.uiRefreshInFlight) return false;
    var scopes = state.pendingUIRefreshScopes || {};
    state.pendingUIRefreshScopes = {};
    if (!Object.keys(scopes).length) return false;

    var refreshed = false;
    if (scopes.quickslots && root && typeof root.renderHeaderQuickSlots === 'function') {
      try { root.renderHeaderQuickSlots(); refreshed = true; } catch (_) {}
    }
    if (scopes.models) {
      refreshModelsAndCapabilities();
    }
    var renderPromise = null;
    var wasProviderDetail = false;
    var deletedProvider = !!scopes.providerDeleted;
    var container = (typeof document !== 'undefined' && typeof document.getElementById === 'function') ? document.getElementById('page-content') : null;
    if (container) {
      var activePage = getActiveMainPage();
      if (activePage === 'free-hub') {
        // Free Hub 原位挂载在 Settings 区域内，禁止用 renderEndpoint 覆盖其 DOM 或破坏 __jethubActive 状态。
      } else if (activePage === 'provider-detail' && scopes.providers && root && typeof root.renderProviders === 'function') {
        wasProviderDetail = true;
        try { renderPromise = root.renderProviders(container); refreshed = true; } catch (_) {}
      } else if (activePage === 'endpoint' && scopes.endpoint && root && typeof root.renderEndpoint === 'function') {
        try { renderPromise = root.renderEndpoint(container); refreshed = true; } catch (_) {}
      } else if (activePage === 'providers' && scopes.providers && root && typeof root.renderProviders === 'function') {
        try { renderPromise = root.renderProviders(container); refreshed = true; } catch (_) {}
      } else if (activePage === 'combos' && scopes.combos && root && typeof root.renderCombos === 'function') {
        try { renderPromise = root.renderCombos(container); refreshed = true; } catch (_) {}
      } else if (activePage === 'monitor' && scopes.monitor && root && typeof root.renderUsage === 'function') {
        try {
          if (typeof root.stopUsageRefresh === 'function') root.stopUsageRefresh();
          if (typeof root.closeConsoleStream === 'function') root.closeConsoleStream();
          renderPromise = root.renderUsage(container);
          refreshed = true;
        } catch (_) {}
      }
    }
    var finishRefresh = function () {
      state.uiRefreshInFlight = false;
      // 若原本位于 Provider 详情页且当前查看的 Provider 已被删除（重绘后已无 .provider-detail），清理 currentProviderId 并回到列表。
      if (wasProviderDetail && deletedProvider && container && root && typeof root.backToProviderList === 'function') {
        var stillDetail = typeof container.querySelector === 'function' ? !!container.querySelector('.provider-detail') : false;
        if (!stillDetail) {
          try { root.backToProviderList(); } catch (_) {}
        }
      }
      if (Object.keys(state.pendingUIRefreshScopes || {}).length) {
        flushBackgroundUIRefresh();
      }
    };
    if (renderPromise && typeof renderPromise.then === 'function') {
      state.uiRefreshInFlight = true;
      renderPromise.then(finishRefresh, finishRefresh);
    } else {
      finishRefresh();
    }
    return refreshed;
  }

  function refreshBackgroundUIForTool(toolName, domain, risk) {
    var list = resolveUIRefreshScopes(toolName, domain, risk);
    if (!list || !list.length) return false;
    for (var i = 0; i < list.length; i++) {
      state.pendingUIRefreshScopes[list[i]] = true;
    }
    if (String(toolName || '').trim() === 'provider_delete') {
      state.pendingUIRefreshScopes.providerDeleted = true;
    }
    if (state.uiRefreshInFlight) return true;
    if (state.uiRefreshTimer) clearTimeout(state.uiRefreshTimer);
    state.uiRefreshTimer = setTimeout(function () {
      state.uiRefreshTimer = null;
      flushBackgroundUIRefresh();
    }, 120);
    return true;
  }

  // ===================== 密钥/凭据前端检测、展示脱敏与确认弹窗 =====================

  var SECRET_MASK = '******';
  var SECRET_URL_CRED_RE = /([a-zA-Z][a-zA-Z0-9+.-]*:\/\/[^/\s:@"'<>]+):([^/\s@"'<>]+)@/g;
  var SECRET_KV_RE = /("?(?:api[_-]?key|password|passphrase|secret|token|cookie|set-cookie|credential|x-ui-approval-token|uiconfirmnonce)"?\s*[:=]\s*")([^"]*)(")/gi;
  var SECRET_UNQUOTED_KV_RE = /\b((?:api[_-]?key|password|passphrase|secret|access[_-]?token|auth[_-]?token|credential)\s*[:=]\s*)([^\s"',;}\]]{8,})/gi;
  var SECRET_AUTH_HEADER_RE = /\b((?:proxy-)?authorization\s*[:=]\s*(?:bearer|basic|token)\s+)([^\s"',;}\]]{4,})/gi;
  var SECRET_BEARER_RE = /\b(bearer)\s+([^\s"',;}\]]{8,})/gi;
  var SECRET_BASIC_TOKEN_RE = /\b(basic|token)\s+([^\s"',;}\]]{16,})/gi;
  var SECRET_API_KEY_RE = /\b(sk-|AIza|gsk_|xai-|pplx-|hf_|ghp_|github_pat_|AKIA)([A-Za-z0-9_-]{8,})\b/g;

  function isValidPrefixedAPIKey(prefix, body) {
    if (prefix === 'sk-') return body.length >= 8;
    if (prefix === 'AIza') return body.length >= 20;
    if (prefix === 'AKIA') return /^[0-9A-Z]{16}$/.test(body);
    if (prefix === 'ghp_' || prefix === 'github_pat_') return body.length >= 20;
    return body.length >= 16;
  }

  function isAlreadyMaskedOrRef(val) {
    if (!val || val === SECRET_MASK || val.indexOf('tl_secret_ref_') === 0) return true;
    return val.length >= 2 && /^[*•]+$/.test(val);
  }

  function looksLikeBearerToken(val) {
    if (!val || val.length < 8) return false;
    var hasUpperAfterFirst = false;
    var hasLower = false;
    for (var i = 0; i < val.length; i++) {
      var c = val.charCodeAt(i);
      if (c >= 48 && c <= 57) return true; // 0-9
      if (c === 46 || c === 45 || c === 95 || c === 43 || c === 47 || c === 61) return true; // . - _ + / =
      if (c >= 65 && c <= 90) {
        if (i > 0) hasUpperAfterFirst = true;
      } else if (c >= 97 && c <= 122) {
        hasLower = true;
      }
    }
    return hasUpperAfterFirst && hasLower;
  }

  function looksLikeHighEntropyToken(val) {
    if (!val || val.length < 16) return false;
    var hasLetter = false;
    var hasDigitOrSym = false;
    for (var i = 0; i < val.length; i++) {
      var c = val.charCodeAt(i);
      if ((c >= 65 && c <= 90) || (c >= 97 && c <= 122)) {
        hasLetter = true;
      } else if ((c >= 48 && c <= 57) || c === 46 || c === 95 || c === 43 || c === 47 || c === 61) {
        hasDigitOrSym = true;
      }
      if (hasLetter && hasDigitOrSym) return true;
    }
    return false;
  }

  // 与后端 internal/logredact.RedactText 保持一致的展示脱敏逻辑，确保界面气泡与标题不回显明文密钥。
  function redactTextForDisplay(s) {
    var out = String(s == null ? '' : s);
    if (!out) return '';
    out = out.replace(SECRET_URL_CRED_RE, function (m, prefix, pass) {
      if (isAlreadyMaskedOrRef(pass)) return m;
      return prefix + ':' + SECRET_MASK + '@';
    });
    out = out.replace(SECRET_KV_RE, function (m, prefix, val, suffix) {
      if (isAlreadyMaskedOrRef(val)) return m;
      return prefix + SECRET_MASK + suffix;
    });
    out = out.replace(SECRET_UNQUOTED_KV_RE, function (m, prefix, val) {
      if (isAlreadyMaskedOrRef(val) || !looksLikeBearerToken(val)) return m;
      return prefix + SECRET_MASK;
    });
    out = out.replace(SECRET_AUTH_HEADER_RE, function (m, prefix, val) {
      if (isAlreadyMaskedOrRef(val)) return m;
      return prefix + SECRET_MASK;
    });
    out = out.replace(SECRET_BEARER_RE, function (m, scheme, val) {
      if (isAlreadyMaskedOrRef(val) || !looksLikeBearerToken(val)) return m;
      return scheme + ' ' + SECRET_MASK;
    });
    out = out.replace(SECRET_BASIC_TOKEN_RE, function (m, scheme, val) {
      if (isAlreadyMaskedOrRef(val) || !looksLikeHighEntropyToken(val)) return m;
      return scheme + ' ' + SECRET_MASK;
    });
    out = out.replace(SECRET_API_KEY_RE, function (m, prefix, body) {
      if (!isValidPrefixedAPIKey(prefix, body)) return m;
      return prefix + SECRET_MASK;
    });
    return out;
  }

  function hasSensitiveSecrets(text) {
    var raw = String(text == null ? '' : text);
    if (!raw) return false;
    return redactTextForDisplay(raw) !== raw;
  }

  function closeSecretConfirmOverlay() {
    if (state.secretConfirmOverlay && state.secretConfirmOverlay.el && state.secretConfirmOverlay.el.parentNode) {
      state.secretConfirmOverlay.el.parentNode.removeChild(state.secretConfirmOverlay.el);
    }
    state.secretConfirmOverlay = null;
  }

  function openSecretConfirmOverlay(modelName, onDecision) {
    if (typeof document === 'undefined') return false;
    closeSecretConfirmOverlay();
    var decided = false;
    var finish = function (choice) {
      if (decided) return;
      decided = true;
      closeSecretConfirmOverlay();
      if (typeof onDecision === 'function') onDecision(choice);
    };
    var ov = document.createElement('div');
    ov.id = 'pet-chat-secret-confirm-overlay';
    ov.className = 'pet-chat-secret-confirm-overlay';
    ov.setAttribute('role', 'dialog');
    ov.setAttribute('aria-modal', 'true');
    ov.setAttribute('aria-label', tr('petChatSecretConfirmTitle', 'Secret / API Key Detected in Message'));
    ov.innerHTML =
      '<div class="pet-chat-secret-confirm-card">' +
        '<div class="pet-chat-secret-confirm-head">' +
          '<strong>' + esc(tr('petChatSecretConfirmTitle', 'Secret / API Key Detected in Message')) + '</strong>' +
          '<button type="button" class="pet-chat-icon-btn" id="pet-chat-secret-confirm-close" aria-label="Close">×</button>' +
        '</div>' +
        '<div class="pet-chat-secret-confirm-body">' +
          '<p>' + esc(tr('petChatSecretConfirmDesc', 'Your message will still appear redacted (e.g. sk-******) in chat bubbles, saved history, and session logs. Allowing the assistant to read the plaintext secret enables connectivity checks and configuration writes.')) + '</p>' +
          '<div class="pet-chat-secret-confirm-meta">' +
            '<span><strong>' + esc(tr('petChatSecretModelLabel', 'Current Model')) + ':</strong> ' + esc(modelName || '-') + '</span>' +
          '</div>' +
          '<p class="pet-chat-secret-confirm-warn">' + esc(tr('petChatSecretConfirmWarn', 'Risk warning: If executed via a cloud/remote model service, sending plaintext credentials may expose your secret. Proceed only if you understand and accept this risk.')) + '</p>' +
        '</div>' +
        '<div class="pet-chat-secret-confirm-actions">' +
          '<button type="button" class="btn btn-sm" id="pet-chat-secret-confirm-cancel">' + esc(tr('cancel', 'Cancel')) + '</button>' +
          '<button type="button" class="btn btn-sm" id="pet-chat-secret-confirm-redacted">' + esc(tr('petChatSecretSendRedacted', 'Send Redacted Only')) + '</button>' +
          '<button type="button" class="btn btn-sm btn-primary" id="pet-chat-secret-confirm-ok">' + esc(tr('petChatSecretConfirmOk', 'Accept Risk & Allow Secret')) + '</button>' +
        '</div>' +
      '</div>';
    ov.addEventListener('click', function (e) {
      if (e.target === ov) finish('cancel');
    });
    document.body.appendChild(ov);
    var closeBtn = ov.querySelector('#pet-chat-secret-confirm-close');
    var cancelBtn = ov.querySelector('#pet-chat-secret-confirm-cancel');
    var redactedBtn = ov.querySelector('#pet-chat-secret-confirm-redacted');
    var okBtn = ov.querySelector('#pet-chat-secret-confirm-ok');
    if (closeBtn) closeBtn.addEventListener('click', function () { finish('cancel'); });
    if (cancelBtn) cancelBtn.addEventListener('click', function () { finish('cancel'); });
    if (redactedBtn) redactedBtn.addEventListener('click', function () { finish('redacted'); });
    if (okBtn) okBtn.addEventListener('click', function () { finish('allow'); });
    state.secretConfirmOverlay = { el: ov, close: function () { finish('cancel'); } };
    return true;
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

  function updateAttachedContextBanner() {
    if (typeof document === 'undefined') return;
    var bar = document.getElementById('pet-chat-attached-ctx-banner');
    var txt = document.getElementById('pet-chat-attached-ctx-text');
    var btn = document.getElementById('pet-chat-attached-preview-btn');
    if (!bar || !txt) return;
    var ac = state.attachedContext;
    if (!ac || !ac.sourceSessionId) {
      bar.hidden = true;
      txt.textContent = '';
      return;
    }
    var shortId = String(ac.sourceSessionId).replace(/[^0-9a-zA-Z]/g, '').slice(-6) || ac.sourceSessionId;
    var label = tr(
      'petChatLogAttachedBanner',
      'Attached session log #{0} (Model: {1} · {2} runs / {3} steps / {4} tools)',
      [shortId, ac.sourceModel || '-', String(ac.totalRuns || 0), String(ac.totalSteps || 0), String(ac.totalToolCalls || 0)]
    );
    if (ac.partial) {
      label += ' (' + tr('petChatLogPartialBadge', 'Persisted messages only') + ')';
    }
    if (ac.contentEvicted) {
      label += ' (' + tr('petChatLogEvictedBadge', 'Snapshot expired') + ')';
    }
    txt.textContent = label;
    if (btn) btn.textContent = tr('petChatLogPreviewBtn', 'Preview Log');
    bar.hidden = false;
  }

  function updateInputPlaceholder() {
    if (typeof document === 'undefined') return;
    var input = document.getElementById('pet-chat-input');
    if (!input) return;
    if (state.attachedContext && state.attachedContext.sourceSessionId) {
      input.placeholder = tr('petChatAnalyzePlaceholder', 'Ask anything about the attached session log...');
    } else {
      input.placeholder = tr('petChatPlaceholder', 'Ask TinyLab Assistant to inspect, navigate, or operate...');
    }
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

  var SVG_ANALYZE = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="11" cy="11" r="7"/><path d="M21 21l-4.35-4.35"/><path d="M11 8v6"/><path d="M8 11h6"/></svg>';
  var SVG_SAVE = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M19 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11l5 5v11a2 2 0 0 1-2 2z"/><polyline points="17 21 17 13 7 13 7 21"/><polyline points="7 3 7 8 15 8"/></svg>';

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
      var badges = '';
      if (s.hasFullLog) {
        badges += '<span class="pet-chat-session-badge pet-chat-badge-trace">' + esc(tr('petChatTraceBadge', 'TRACE')) + '</span>';
      }
      if (s.attachedSourceId) {
        badges += '<span class="pet-chat-session-badge pet-chat-badge-diag">' + esc(tr('petChatDiagBadge', 'DIAG')) + '</span>';
      }
      var saving = !!state.savingLogIds[s.id];
      var analyzing = !!state.analyzingLogIds[s.id];
      return '<div class="pet-chat-session-item' + active + '" data-pet-sess-id="' + escAttr(s.id) + '">' +
        '<div class="pet-chat-session-meta">' +
          '<div class="pet-chat-session-title">' + esc(title) + '</div>' +
          '<div class="pet-chat-session-sub"><span>' + esc(sub) + '</span>' + badges + '</div>' +
        '</div>' +
        '<div class="pet-chat-session-actions">' +
          '<button type="button" class="pet-chat-session-act" data-pet-analyze-sess="' + escAttr(s.id) + '" title="' + escAttr(tr('petChatAnalyzeLog', 'Analyze this session in a new chat')) + '"' + (analyzing ? ' disabled' : '') + '>' + SVG_ANALYZE + '</button>' +
          '<button type="button" class="pet-chat-session-act" data-pet-save-sess="' + escAttr(s.id) + '" title="' + escAttr(tr('petChatSaveLog', 'Save full session log (.md)')) + '"' + (saving ? ' disabled' : '') + '>' + SVG_SAVE + '</button>' +
          '<button type="button" class="pet-chat-session-del" data-pet-del-sess="' + escAttr(s.id) + '" title="' + escAttr(tr('delete', 'Delete')) + '">×</button>' +
        '</div>' +
      '</div>';
    }).join('');
  }

  function renderApprovalCard(step) {
    if (!step || !step.approval) return '';
    var ap = step.approval;
    if (ap.state === 'pending') {
      var risk = String(ap.risk || step.risk || 'write').toLowerCase();
      var isDestructive = risk === 'destructive';
      var riskBadge = '<span class="pet-chat-approval-risk pet-chat-approval-risk-' + escAttr(risk) + '">' + esc(risk.toUpperCase()) + '</span>';
      var toolName = ap.toolName || step.name || '';
      var args = (ap.arguments && typeof ap.arguments === 'object') ? ap.arguments : (step.arguments || {});
      var detailHtml = '';
      if (toolName === 'local_shell') {
        var cmd = String(args.command || '');
        var cwd = String(args.cwd || ap.workspace || '.');
        detailHtml =
          '<pre class="pet-chat-approval-cmd"><code>' + esc(cmd) + '</code></pre>' +
          '<div class="pet-chat-approval-meta"><span>cwd: <code>' + esc(cwd) + '</code></span></div>';
      } else if (toolName === 'local_edit') {
        var editPath = String(args.path || '');
        var editsCount = Array.isArray(args.edits) ? args.edits.length : 0;
        detailHtml =
          '<div class="pet-chat-approval-meta">' +
            '<span>path: <code>' + esc(editPath) + '</code></span>' +
            (editsCount ? '<span>' + esc(editsCount + ' ' + tr('petChatAdvEditsUnit', 'edit(s)')) + '</span>' : '') +
          '</div>';
      } else if (toolName === 'local_write') {
        var writePath = String(args.path || '');
        var contentLen = typeof args.content === 'string' ? args.content.length : 0;
        detailHtml =
          '<div class="pet-chat-approval-meta">' +
            '<span>path: <code>' + esc(writePath) + '</code></span>' +
            '<span>' + esc(formatBytes(contentLen)) + '</span>' +
          '</div>';
      }
      var nonceAttr = ap.uiConfirmNonce ? ' data-confirm-nonce="' + escAttr(ap.uiConfirmNonce) + '"' : '';
      var reasonHtml = ap.reason ? '<div class="pet-chat-approval-meta pet-chat-approval-reason-note">' + esc(ap.reason) + '</div>' : '';
      var approveBtnCls = isDestructive ? 'btn btn-sm btn-danger' : 'btn btn-sm btn-primary';
      return '<div class="pet-chat-approval' + (isDestructive ? ' pet-chat-approval-destructive' : '') + '" data-approval-box="' + escAttr(ap.approvalId) + '">' +
        '<div class="pet-chat-approval-head">' +
          '<strong>' + esc(tr('petChatApprovalRequired', 'Approval required:')) + '</strong>' +
          riskBadge +
          '<span>' + esc(ap.summary || step.name) + '</span>' +
        '</div>' +
        reasonHtml +
        detailHtml +
        '<div class="pet-chat-approval-controls">' +
          '<input type="text" class="pet-chat-approval-reason" placeholder="' + escAttr(tr('petChatRejectReason', 'Optional reason…')) + '"' + (ap.submitting ? ' disabled' : '') + '>' +
          '<button type="button" class="' + approveBtnCls + '" data-pet-approval-action="approve" data-run-id="' + escAttr(ap.runId) + '" data-approval-id="' + escAttr(ap.approvalId) + '"' + nonceAttr + (ap.submitting ? ' disabled' : '') + '>' + esc(tr('petChatApprove', 'Approve')) + '</button>' +
          '<button type="button" class="btn btn-sm" data-pet-approval-action="reject" data-run-id="' + escAttr(ap.runId) + '" data-approval-id="' + escAttr(ap.approvalId) + '"' + nonceAttr + (ap.submitting ? ' disabled' : '') + '>' + esc(tr('petChatReject', 'Reject')) + '</button>' +
        '</div>' +
      '</div>';
    }
    var label = ap.state === 'approved'
      ? tr('petChatApproved', 'Approved')
      : (ap.state === 'timed_out' ? tr('petChatTimedOut', 'Timed out') : tr('petChatRejected', 'Rejected'));
    if (ap.decisionReason) label += ' — ' + ap.decisionReason;
    return '<div class="pet-chat-approval pet-chat-approval-' + escAttr(ap.state) + '">' + esc(label) + '</div>';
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
        uiHintHtml +
        '<div><div class="pet-chat-json-label">' + esc(tr('petChatArgs', 'Arguments')) + '</div>' +
          '<pre class="pet-chat-json"><code>' + esc(argsJson) + '</code></pre></div>' +
        (resJson ? '<div><div class="pet-chat-json-label">' + esc(tr('petChatResult', 'Result')) + '</div>' +
          '<pre class="pet-chat-json"><code>' + esc(resJson) + '</code></pre></div>' : '') +
      '</div>' +
    '</details>';
  }

  function renderUserAttachments(msg) {
    var list = (Array.isArray(msg.attachments) && msg.attachments.length)
      ? msg.attachments
      : [];
    if (!list.length) return '';
    var items = list.map(function (att) {
      var src = safeAttachmentSrc(att);
      if (!src) return '';
      var alt = att.name || shortMimeLabel(att.mimeType);
      return '<button type="button" class="pet-chat-msg-thumb-btn" data-pet-lightbox-src="' + escAttr(src) + '" data-pet-lightbox-alt="' + escAttr(alt) + '">' +
        '<img class="pet-chat-msg-thumb-img" src="' + escAttr(src) + '" alt="' + escAttr(alt) + '" loading="lazy">' +
      '</button>';
    }).filter(Boolean);
    if (!items.length) return '';
    return '<div class="pet-chat-msg-thumbs">' + items.join('') + '</div>';
  }

  function buildThinkingHTML(m) {
    if (!m.thinking) return '';
    var tOpen = m.status === 'streaming' && !m.content && (!m.steps || !m.steps.length);
    return '<details class="pet-chat-thinking"' + (tOpen ? ' open' : '') + '>' +
      '<summary>' + esc(tr('petChatThinking', 'Thinking')) + '</summary>' +
      '<div class="pet-chat-thinking-body pet-chat-md">' + renderSafeMarkdown(redactTextForDisplay(m.thinking)) + '</div>' +
    '</details>';
  }

  function buildStepsHTML(m) {
    if (!m.steps || !m.steps.length) return '';
    return '<div class="pet-chat-steps">' + m.steps.map(renderStep).join('') + '</div>';
  }

  function buildApprovalsHTML(m) {
    if (!m.steps || !m.steps.length) return '';
    var cards = m.steps.map(renderApprovalCard).filter(Boolean);
    if (!cards.length) return '';
    return cards.join('');
  }

  function hasPendingApproval(m) {
    if (!m || !Array.isArray(m.steps)) return false;
    for (var i = 0; i < m.steps.length; i++) {
      var ap = m.steps[i] && m.steps[i].approval;
      if (ap && ap.state === 'pending') return true;
    }
    return false;
  }

  function hasRunningStep(m) {
    if (!m || !Array.isArray(m.steps)) return false;
    for (var i = 0; i < m.steps.length; i++) {
      if (m.steps[i] && m.steps[i].status === 'running') return true;
    }
    return false;
  }

  function buildBodyHTML(m) {
    if (m.status === 'loading' && !m.content && !m.error && !m.thinking && (!m.steps || !m.steps.length)) {
      return '<div class="pet-chat-bubble">' + esc(tr('petChatRunning', 'Assistant is thinking…')) + '</div>';
    }
    if (m.status === 'streaming' && !m.content && !m.error && !hasPendingApproval(m) && hasRunningStep(m)) {
      return '<div class="pet-chat-bubble pet-chat-simple-working">' + esc(tr('petChatRunning', 'Assistant is thinking…')) + '</div>';
    }
    if (m.content || m.error) {
      var body = m.content ? renderSafeMarkdown(redactTextForDisplay(m.content)) : '';
      if (m.error) body += (body ? '<br>' : '') + '<span>[' + esc(tr('error', 'Error')) + '] ' + esc(redactTextForDisplay(m.error)) + '</span>';
      return '<div class="pet-chat-bubble pet-chat-md' + (m.status === 'error' ? ' is-error' : '') + '">' + body + '</div>';
    }
    return '';
  }

  function buildMetaHTML(m) {
    var meta = [];
    if (m.model) meta.push(m.model);
    if (m.steps && m.steps.length) meta.push(m.steps.length + ' ' + tr('petChatStepsUnit', 'tools'));
    if (m.durationMs != null) meta.push(m.durationMs + 'ms');
    if (!meta.length) return '';
    return '<div class="pet-chat-msg-meta">' + esc(meta.join(' · ')) + '</div>';
  }

  function buildMessageInnerHTML(m) {
    var isUser = m.role === 'user';
    if (isUser) {
      var inner = renderUserAttachments(m);
      if (m.content) {
        inner += '<div class="pet-chat-bubble pet-chat-md">' + renderSafeMarkdown(m.content) + '</div>';
      }
      return inner;
    }
    return '<div class="pet-chat-thinking-slot">' + buildThinkingHTML(m) + '</div>' +
      '<div class="pet-chat-steps-slot">' + buildStepsHTML(m) + '</div>' +
      '<div class="pet-chat-approvals-slot">' + buildApprovalsHTML(m) + '</div>' +
      '<div class="pet-chat-body-slot">' + buildBodyHTML(m) + '</div>' +
      '<div class="pet-chat-meta-slot">' + buildMetaHTML(m) + '</div>';
  }

  function isScrolledNearBottom(box) {
    if (!box) return true;
    var gap = (box.scrollHeight || 0) - (box.scrollTop || 0) - (box.clientHeight || 0);
    return gap <= 80;
  }

  function renderMessages(forceScrollBottom) {
    if (typeof document === 'undefined') return;
    var box = document.getElementById('pet-chat-messages');
    if (!box) return;
    var stickBottom = forceScrollBottom || isScrolledNearBottom(box);

    if (!state.messages.length) {
      if (state.attachedContext && state.attachedContext.sourceSessionId) {
        var shortId = String(state.attachedContext.sourceSessionId).replace(/[^0-9a-zA-Z]/g, '').slice(-6) || state.attachedContext.sourceSessionId;
        box.innerHTML =
          '<div class="pet-chat-empty">' +
            '<div class="pet-chat-empty-title">' + esc(tr('petChatAnalyzeWelcomeTitle', 'Session Diagnostic Mode')) + '</div>' +
            '<div class="pet-chat-empty-sub">' + esc(tr('petChatAnalyzeWelcomeSub', 'The full execution log from session #{0} is attached in context. Type your analysis question below — nothing is sent automatically.', [shortId])) + '</div>' +
          '</div>';
        return;
      }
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

    var html = state.messages.map(function (m, idx) {
      var isUser = m.role === 'user';
      return '<div class="pet-chat-msg ' + (isUser ? 'user' : 'assistant') + '" data-pet-msg-idx="' + idx + '">' +
        buildMessageInnerHTML(m) +
      '</div>';
    }).join('');

    box.innerHTML = html;
    decorateRichContent(box);
    if (stickBottom) box.scrollTop = box.scrollHeight;
  }

  var pendingStreamMsgIdx = -1;
  var pendingStreamSlots = {};

  function cancelScheduledRender() {
    if (state.renderTimer) {
      clearTimeout(state.renderTimer);
      state.renderTimer = null;
    }
    pendingStreamMsgIdx = -1;
    pendingStreamSlots = {};
  }

  // 仅增量更新单条助手消息的指定独立子槽位（保留 <details> 展开态与审批输入焦点/内容）。
  function updateAssistantSlots(msgIdx, slots) {
    if (typeof document === 'undefined') return false;
    var box = document.getElementById('pet-chat-messages');
    if (!box) return false;
    var node = typeof box.querySelector === 'function'
      ? box.querySelector('[data-pet-msg-idx="' + msgIdx + '"]')
      : null;
    var m = state.messages[msgIdx];
    if (!node || !m || m.role !== 'assistant' || typeof node.querySelector !== 'function') {
      return false;
    }
    var stickBottom = isScrolledNearBottom(box);
    var updated = false;
    if (slots.thinking) {
      var tSlot = node.querySelector('.pet-chat-thinking-slot');
      if (tSlot) { tSlot.innerHTML = buildThinkingHTML(m); decorateRichContent(tSlot); updated = true; }
    }
    if (slots.steps) {
      var sSlot = node.querySelector('.pet-chat-steps-slot');
      if (sSlot) { sSlot.innerHTML = buildStepsHTML(m); updated = true; }
    }
    if (slots.approvals) {
      var aSlot = node.querySelector('.pet-chat-approvals-slot');
      if (aSlot) { aSlot.innerHTML = buildApprovalsHTML(m); updated = true; }
    }
    if (slots.body) {
      var bSlot = node.querySelector('.pet-chat-body-slot');
      if (bSlot) { bSlot.innerHTML = buildBodyHTML(m); decorateRichContent(bSlot); updated = true; }
    }
    if (slots.meta) {
      var mSlot = node.querySelector('.pet-chat-meta-slot');
      if (mSlot) { mSlot.innerHTML = buildMetaHTML(m); updated = true; }
    }
    if (updated && stickBottom) box.scrollTop = box.scrollHeight;
    return updated;
  }

  // 流式局部增量更新：仅重绘指定消息节点（若提供 slots 则进一步只更新对应子槽位）。
  function updateMessageNode(msgIdx, slots) {
    cancelScheduledRender();
    if (typeof document === 'undefined') return;
    if (slots && updateAssistantSlots(msgIdx, slots)) return;
    var box = document.getElementById('pet-chat-messages');
    if (!box) return;
    var node = typeof box.querySelector === 'function'
      ? box.querySelector('[data-pet-msg-idx="' + msgIdx + '"]')
      : null;
    if (!node || !state.messages[msgIdx]) {
      renderMessages(false);
      return;
    }
    var stickBottom = isScrolledNearBottom(box);
    node.innerHTML = buildMessageInnerHTML(state.messages[msgIdx]);
    decorateRichContent(node);
    if (stickBottom) box.scrollTop = box.scrollHeight;
  }

  function scheduleRender(msgIdx, slotName) {
    if (typeof msgIdx === 'number') pendingStreamMsgIdx = msgIdx;
    if (slotName) pendingStreamSlots[slotName] = true;
    if (state.renderTimer) return;
    state.renderTimer = setTimeout(function () {
      state.renderTimer = null;
      var idx = pendingStreamMsgIdx;
      var slots = pendingStreamSlots;
      pendingStreamMsgIdx = -1;
      pendingStreamSlots = {};
      if (idx >= 0) {
        if (!updateAssistantSlots(idx, slots)) {
          updateMessageNode(idx);
        }
      } else {
        renderMessages(false);
      }
    }, 50);
  }

  function flushRenderNow(forceScrollBottom) {
    cancelScheduledRender();
    renderMessages(!!forceScrollBottom);
  }

  function findStep(msg, callId) {
    if (!msg || !Array.isArray(msg.steps)) return null;
    for (var i = msg.steps.length - 1; i >= 0; i--) {
      if (msg.steps[i].callId === callId) return msg.steps[i];
    }
    return msg.steps.length ? msg.steps[msg.steps.length - 1] : null;
  }

  function isLikelyVisionError(errMsg) {
    var s = String(errMsg || '').toLowerCase();
    return /\b(400|415|422)\b/.test(s) ||
      s.indexOf('image') >= 0 ||
      s.indexOf('vision') >= 0 ||
      s.indexOf('multimodal') >= 0 ||
      s.indexOf('unsupported content') >= 0;
  }

  function restoreDraft(text, images) {
    var input = typeof document !== 'undefined' ? document.getElementById('pet-chat-input') : null;
    if (input && !input.value && text) {
      input.value = text;
      autoResizeInput();
    }
    if (Array.isArray(images) && images.length && !state.pendingImages.length) {
      state.pendingImages = images.slice();
      renderPendingThumbs();
      updateVisionHintBar();
    }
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
        updateMessageNode(msgIdx, { body: true });
        break;
      case 'user_message':
        // 回填服务端脱敏文本与落盘的 attachments 元数据，并保留前端本地 id 与 dataUrl
        if (msgIdx > 0) {
          var prevMsg = state.messages[msgIdx - 1];
          if (prevMsg && prevMsg.role === 'user') {
            var changed = false;
            if (typeof d.message === 'string' && d.message && prevMsg.content !== d.message) {
              prevMsg.content = d.message;
              changed = true;
            }
            if (Array.isArray(d.attachments) && d.attachments.length) {
              var merged = d.attachments.map(function (att, i) {
                var local = prevMsg.attachments && prevMsg.attachments[i];
                return {
                  id: local && local.id ? local.id : '',
                  mediaId: att.mediaId,
                  mimeType: att.mimeType,
                  sizeBytes: att.sizeBytes,
                  name: att.name,
                  dataUrl: local && local.dataUrl ? local.dataUrl : '',
                };
              });
              prevMsg.attachments = merged;
              changed = true;
            }
            if (changed) updateMessageNode(msgIdx - 1);
          }
        }
        break;
      case 'thinking_delta':
        msg.status = 'streaming';
        if (d.delta) msg.thinking += d.delta;
        scheduleRender(msgIdx, 'thinking');
        break;
      case 'text_delta':
        msg.status = 'streaming';
        if (d.delta) msg.content += d.delta;
        scheduleRender(msgIdx, 'body');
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
        updateMessageNode(msgIdx, { steps: true, body: true, meta: true });
        break;
      case 'approval_required': {
        var st = findStep(msg, d.callId);
        if (st) {
          st.status = 'awaiting_approval';
          st.approval = {
            approvalId: d.approvalId || '',
            runId: ev.runId || state.activeRunId,
            toolName: d.toolName || d.name || st.name || '',
            arguments: d.arguments || st.arguments || {},
            workspace: d.workspace || '',
            uiConfirmNonce: d.uiConfirmNonce || '',
            summary: d.summary || d.name || '',
            reason: d.reason || '',
            risk: d.risk || st.risk || 'write',
            state: 'pending',
            submitting: false,
          };
        }
        if (state.yoloMode && !isYoloBlocked() && st && st.approval && st.approval.approvalId && st.approval.runId) {
          updateMessageNode(msgIdx, { steps: true, body: true });
          submitApproval(
            st.approval.runId,
            st.approval.approvalId,
            true,
            tr('petChatYoloAutoApprovedReason', 'Auto-approved by YOLO mode'),
            st.approval.uiConfirmNonce
          );
        } else {
          updateMessageNode(msgIdx, { steps: true, approvals: true, body: true });
        }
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
        updateMessageNode(msgIdx, { steps: true, approvals: true, body: true });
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
          if (d.ok) {
            refreshBackgroundUIForTool(st3.name, st3.domain, st3.risk);
          }
        }
        updateMessageNode(msgIdx, { steps: true, body: true, meta: true });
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
        updateMessageNode(msgIdx, { body: true });
        break;
      case 'run_done':
        if (typeof d.durationMs === 'number') msg.durationMs = d.durationMs;
        if (Array.isArray(d.activeDomains)) state.activeDomains = d.activeDomains.slice();
        msg.status = d.status === 'error' ? 'error' : 'complete';
        if (d.error && !msg.error && d.status !== 'completed') msg.error = d.error;
        if (msg.status === 'error' && !msg.content && msgIdx > 0) {
          var userMsg = state.messages[msgIdx - 1];
          if (userMsg && userMsg.role === 'user' && Array.isArray(userMsg.attachments) && userMsg.attachments.length && isLikelyVisionError(msg.error)) {
            notifyToast(tr('petChatVisionUnsupportedError', 'Current model may not support image input. Your draft has been kept.'), 'warning');
            restoreDraft(userMsg.content || '', userMsg.attachments.filter(function (a) { return !!a.dataUrl; }));
          }
        }
        state.running = false;
        state.activeRunId = '';
        state.abortCtrl = null;
        updateMessageNode(msgIdx, { thinking: true, body: true, meta: true });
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

  function sendMessage(text, opts) {
    if (state.running) return;
    opts = (opts && typeof opts === 'object') ? opts : {};
    text = String(text || '').trim();
    var sentImages = Array.isArray(opts.sentImages) ? opts.sentImages.slice() : state.pendingImages.slice();
    if (!text && !sentImages.length) return;
    var resolved = resolveCurrentModel();
    if (!resolved.model) {
      updateNoModelBar();
      notifyToast(tr('petChatNoModelHint', 'No available text model configured.'), 'warning');
      return;
    }

    var containsSecret = hasSensitiveSecrets(text);
    var allowPlaintextSecrets = false;
    if (containsSecret) {
      if (opts.secretChoiceMade) {
        allowPlaintextSecrets = !!opts.allowPlaintextSecrets;
      } else if (state.plaintextSecretsConfirmed) {
        allowPlaintextSecrets = true;
      } else {
        var snappedImages = sentImages.slice();
        openSecretConfirmOverlay(resolved.model, function (choice) {
          if (choice === 'allow') {
            state.plaintextSecretsConfirmed = true;
            sendMessage(text, { secretChoiceMade: true, allowPlaintextSecrets: true, sentImages: snappedImages });
          } else if (choice === 'redacted') {
            sendMessage(text, { secretChoiceMade: true, allowPlaintextSecrets: false, sentImages: snappedImages });
          }
        });
        return;
      }
    }

    var displayText = containsSecret ? redactTextForDisplay(text) : text;
    var wireText = (containsSecret && !allowPlaintextSecrets) ? displayText : text;
    var input = typeof document !== 'undefined' ? document.getElementById('pet-chat-input') : null;
    if (input) {
      input.value = '';
      autoResizeInput();
    }
    if (!state.sessionTitle) state.sessionTitle = displayText ? displayText.slice(0, 32) : '[Image]';

    var myRunSeq = ++state.runSeq;
    state.loadSeq++;
    var now = Date.now();
    var localAtts = sentImages.map(function (img) {
      return {
        id: img.id,
        dataUrl: img.dataUrl,
        mimeType: img.mimeType,
        sizeBytes: img.sizeBytes,
        name: img.name,
      };
    });
    state.messages.push({
      role: 'user',
      content: displayText,
      attachments: localAtts,
      createdAt: now,
    });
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

    var payload = {
      sessionId: state.sessionId || '',
      model: resolved.model,
      message: wireText,
    };
    if (allowPlaintextSecrets) {
      payload.allowPlaintextSecrets = true;
    }
    if (state.advancedMode && isAdvancedAvailable() && !isAnalysisSession()) {
      payload.advancedMode = true;
    }
    if (sentImages.length) {
      payload.images = sentImages.map(function (img) {
        return { dataUrl: img.dataUrl, name: img.name };
      });
    }

    state.running = true;
    state.activeRunId = '';
    var myAbortCtrl = typeof AbortController === 'function' ? new AbortController() : null;
    state.abortCtrl = myAbortCtrl;
    updateHeaderUI();
    flushRenderNow(true);

    fetch('/api/assistant/runs', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', Accept: 'text/event-stream' },
      body: JSON.stringify(payload),
      signal: myAbortCtrl ? myAbortCtrl.signal : undefined,
    }).then(function (resp) {
      if (myRunSeq !== state.runSeq) return;
      if (!resp.ok || !resp.body) {
        return resp.text().then(function (raw) {
          var errText = raw || ('HTTP ' + resp.status);
          try {
            var parsed = JSON.parse(raw);
            if (parsed && parsed.error) {
              errText = typeof parsed.error === 'string' ? parsed.error : (parsed.error.message || errText);
            }
          } catch (_) {}
          var e = new Error(errText);
          e.status = resp.status;
          throw e;
        });
      }
      // 响应成功进入流式读取后再清空待发图片队列，保证失败时草稿完整保留。
      clearPendingImages();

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
            flushRenderNow(false);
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
      if (err && err.name === 'AbortError') {
        if (m) m.status = 'complete';
      } else {
        var msg = (err && err.message) ? err.message : String(err);
        if (sentImages.length && ((err && (err.status === 400 || err.status === 415 || err.status === 422)) || isLikelyVisionError(msg))) {
          msg = tr('petChatVisionUnsupportedError', 'Current model may not support image input. Your draft has been kept.') + ' (' + msg + ')';
        }
        if (m) {
          m.status = 'error';
          m.error = msg;
        }
        restoreDraft(wireText, sentImages);
      }
      state.running = false;
      state.activeRunId = '';
      state.abortCtrl = null;
      flushRenderNow(false);
      updateHeaderUI();
    });
  }

  function stopRun() {
    cancelScheduledRender();
    state.runSeq++;
    var rid = state.activeRunId;
    if (rid) {
      defaultPost('/assistant/runs/' + encodeURIComponent(rid) + '/cancel', {}).catch(function () {});
    }
    if (state.abortCtrl) {
      try { state.abortCtrl.abort(); } catch (_) {}
      state.abortCtrl = null;
    }
    // 收口末尾仍处于 loading/streaming 状态的助手消息，避免永久停留在 thinking 提示。
    if (state.messages.length) {
      var lastIdx = state.messages.length - 1;
      var last = state.messages[lastIdx];
      if (last && last.role === 'assistant' && (last.status === 'loading' || last.status === 'streaming')) {
        last.status = 'complete';
        updateMessageNode(lastIdx, { thinking: true, body: true, meta: true });
      }
    }
    state.running = false;
    state.activeRunId = '';
    updateHeaderUI();
  }

  function submitApproval(runId, approvalId, approved, reason, nonce) {
    var hitMsgIdx = -1;
    var matchedApprovals = [];
    var foundAny = false;
    var resolvedNonce = String(nonce || '').trim();
    for (var i = state.messages.length - 1; i >= 0; i--) {
      var steps = state.messages[i].steps || [];
      for (var j = 0; j < steps.length; j++) {
        var ap = steps[j] && steps[j].approval;
        if (ap && ap.approvalId === approvalId) {
          foundAny = true;
          if (ap.state !== 'pending' || ap.submitting) continue;
          ap.submitting = true;
          matchedApprovals.push(ap);
          if (!resolvedNonce && ap.uiConfirmNonce) {
            resolvedNonce = String(ap.uiConfirmNonce).trim();
          }
          hitMsgIdx = i;
        }
      }
    }
    if (foundAny && !matchedApprovals.length) {
      return Promise.resolve(null);
    }
    if (hitMsgIdx >= 0) updateMessageNode(hitMsgIdx, { approvals: true });
    else flushRenderNow(false);
    var unlockPending = function () {
      var changed = false;
      for (var k = 0; k < matchedApprovals.length; k++) {
        if (matchedApprovals[k].state === 'pending' && matchedApprovals[k].submitting) {
          matchedApprovals[k].submitting = false;
          changed = true;
        }
      }
      if (changed) {
        if (hitMsgIdx >= 0) updateMessageNode(hitMsgIdx, { approvals: true });
        else flushRenderNow(false);
      }
    };
    var body = {
      approved: !!approved,
      reason: String(reason || '').trim(),
    };
    if (resolvedNonce) body.nonce = resolvedNonce;
    return defaultPost('/assistant/runs/' + encodeURIComponent(runId) + '/approvals/' + encodeURIComponent(approvalId), body).then(function (res) {
      if (res && res.error) {
        unlockPending();
        var errMsg = typeof res.error === 'string' ? res.error : (res.error.message || 'Approval failed');
        notifyToast(errMsg, 'error');
      }
      return res;
    }).catch(function (err) {
      unlockPending();
      notifyToast((err && err.message) || String(err), 'error');
      return null;
    });
  }

  // 把服务端持久化的扁平 StoredMessage[] 还原为带工具步骤卡与图片附件的 UI 消息列表
  function hydrateMessages(rawMsgs) {
    var out = [];
    var stepMap = {};
    (Array.isArray(rawMsgs) ? rawMsgs : []).forEach(function (m) {
      if (!m || !m.role) return;
      if (m.role === 'user') {
        var uMsg = { role: 'user', content: m.content || '' };
        if (Array.isArray(m.attachments) && m.attachments.length) {
          uMsg.attachments = m.attachments.slice();
        }
        out.push(uMsg);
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
        var tcs = Array.isArray(m.toolCalls) ? m.toolCalls : (Array.isArray(m.tool_calls) ? m.tool_calls : []);
        tcs.forEach(function (tc) {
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
        out.push(entry);
        return;
      }
      if (m.role === 'tool') {
        var parsed = null;
        if (m.content) {
          try { parsed = JSON.parse(m.content); } catch (_) { parsed = m.content; }
        }
        var tcId = m.toolCallId || m.tool_call_id || '';
        var target = tcId ? stepMap[tcId] : null;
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
    closeAdvConfirmOverlay();
    closeYoloConfirmOverlay();
    closeSecretConfirmOverlay();
    state.yoloMode = false;
    state.plaintextSecretsConfirmed = false;
    cancelScheduledRender();
    stopRun();
    var myLoadSeq = ++state.loadSeq;
    return defaultGet('/assistant/sessions/' + encodeURIComponent(id)).then(function (detail) {
      if (myLoadSeq !== state.loadSeq) return null;
      if (!detail || detail.error) return null;
      state.sessionId = detail.id || id;
      state.activeDomains = Array.isArray(detail.activeDomains) ? detail.activeDomains.slice() : [];
      state.messages = hydrateMessages(detail.messages);
      state.attachedContext = detail.attachedContext || null;
      var firstUser = state.messages.find(function (m) { return m.role === 'user' && (m.content || (m.attachments && m.attachments.length)); });
      state.sessionTitle = detail.title || (firstUser ? (firstUser.content ? firstUser.content.slice(0, 32) : '[Image]') : (detail.model || id));
      state.uiChangedHint = '';
      renderSessionList();
      renderMessages(true);
      updateHeaderUI();
      updateUIBanner();
      updateAttachedContextBanner();
      updateInputPlaceholder();
      return detail;
    }).catch(function () { return null; });
  }

  function startNewSession() {
    closeAdvConfirmOverlay();
    closeYoloConfirmOverlay();
    closeSecretConfirmOverlay();
    state.yoloMode = false;
    state.plaintextSecretsConfirmed = false;
    cancelScheduledRender();
    stopRun();
    state.loadSeq++;
    state.sessionId = '';
    state.sessionTitle = '';
    state.activeDomains = [];
    state.messages = [];
    state.attachedContext = null;
    clearPendingImages();
    state.uiChangedHint = '';
    renderSessionList();
    renderMessages(true);
    updateHeaderUI();
    updateUIBanner();
    updateAttachedContextBanner();
    updateInputPlaceholder();
    var input = typeof document !== 'undefined' ? document.getElementById('pet-chat-input') : null;
    if (input && typeof input.focus === 'function') input.focus();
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

  function saveSessionLog(id) {
    if (!id || state.savingLogIds[id]) return Promise.resolve(null);
    state.savingLogIds[id] = true;
    renderSessionList();
    return defaultPost('/assistant/sessions/' + encodeURIComponent(id) + '/log/save', {}).then(function (res) {
      if (!res || res.error) {
        notifyToast((res && res.error) || 'Failed to save session log', 'error');
        return null;
      }
      var msg = res.partial
        ? tr('petChatLogSavedPartial', 'Session log saved to {0} (reconstructed from persisted messages)', [res.relativePath || res.fileName || '']) 
        : tr('petChatLogSaved', 'Session log saved to {0}', [res.relativePath || res.fileName || '']);
      notifyToast(msg, 'success');
      return res;
    }).catch(function (err) {
      notifyToast((err && err.message) || String(err), 'error');
      return null;
    }).then(function (val) {
      delete state.savingLogIds[id];
      renderSessionList();
      return val;
    });
  }

  function analyzeSession(id) {
    if (!id || state.analyzingLogIds[id]) return Promise.resolve(null);
    state.analyzingLogIds[id] = true;
    renderSessionList();
    var myLoadSeq = state.loadSeq;
    var cur = resolveCurrentModel().model || '';
    return defaultPost('/assistant/sessions/' + encodeURIComponent(id) + '/analyze', { model: cur }).then(function (detail) {
      if (!detail || detail.error || !detail.id) {
        notifyToast((detail && detail.error) || 'Failed to create analysis session', 'error');
        return null;
      }
      if (myLoadSeq !== state.loadSeq) {
        // 请求在途期间用户已切换其他会话，仅刷新列表，不覆盖当前活跃视图。
        refreshSessions(false);
        return null;
      }
      closeAdvConfirmOverlay();
      closeYoloConfirmOverlay();
      closeSecretConfirmOverlay();
      state.yoloMode = false;
      state.plaintextSecretsConfirmed = false;
      cancelScheduledRender();
      stopRun();
      state.loadSeq++;
      state.sessionId = detail.id;
      state.sessionTitle = detail.title || detail.firstMessage || detail.id;
      state.messages = [];
      state.activeDomains = [];
      state.attachedContext = detail.attachedContext || null;
      clearPendingImages();
      state.uiChangedHint = '';
      updateHeaderUI();
      updateUIBanner();
      updateAttachedContextBanner();
      updateInputPlaceholder();
      renderMessages(true);
      refreshSessions(false);
      var input = typeof document !== 'undefined' ? document.getElementById('pet-chat-input') : null;
      if (input && typeof input.focus === 'function') input.focus();
      return detail;
    }).catch(function (err) {
      notifyToast((err && err.message) || String(err), 'error');
      return null;
    }).then(function (val) {
      delete state.analyzingLogIds[id];
      renderSessionList();
      return val;
    });
  }

  function closeLogPreviewOverlay() {
    state.previewSeq++;
    if (state.logOverlay && state.logOverlay.parentNode) {
      state.logOverlay.parentNode.removeChild(state.logOverlay);
    }
    state.logOverlay = null;
  }

  function openLogPreviewOverlay(sourceSessionId) {
    if (typeof document === 'undefined' || !sourceSessionId) return Promise.resolve(null);
    closeLogPreviewOverlay();
    var myPreviewSeq = state.previewSeq;
    return defaultGet('/assistant/sessions/' + encodeURIComponent(sourceSessionId) + '/log?format=markdown').then(function (res) {
      if (myPreviewSeq !== state.previewSeq || !state.open) {
        return null;
      }
      if (!res || res.error) {
        notifyToast((res && res.error) || 'Session log unavailable', 'warning');
        return null;
      }
      if (state.logOverlay && state.logOverlay.parentNode) {
        state.logOverlay.parentNode.removeChild(state.logOverlay);
        state.logOverlay = null;
      }
      var md = typeof res.markdown === 'string' ? res.markdown : JSON.stringify(res.sessionLog || {}, null, 2);
      var ov = document.createElement('div');
      ov.className = 'pet-chat-log-overlay';
      ov.id = 'pet-chat-log-overlay';

      var card = document.createElement('div');
      card.className = 'pet-chat-log-card';

      var head = document.createElement('div');
      head.className = 'pet-chat-log-head';
      var titleSpan = document.createElement('span');
      titleSpan.textContent = tr('petChatLogPreviewTitle', 'Session Execution Log Preview');
      var actions = document.createElement('div');
      actions.className = 'pet-chat-log-actions';
      var copyBtn = document.createElement('button');
      copyBtn.type = 'button';
      copyBtn.className = 'btn btn-sm';
      copyBtn.textContent = tr('petChatCopyCode', 'Copy');
      copyBtn.addEventListener('click', function () { copyTextToClipboard(md, copyBtn); });
      var closeBtn = document.createElement('button');
      closeBtn.type = 'button';
      closeBtn.className = 'pet-chat-icon-btn';
      closeBtn.id = 'pet-chat-log-close';
      closeBtn.textContent = '×';
      closeBtn.addEventListener('click', closeLogPreviewOverlay);
      actions.appendChild(copyBtn);
      actions.appendChild(closeBtn);
      head.appendChild(titleSpan);
      head.appendChild(actions);

      var pre = document.createElement('pre');
      pre.className = 'pet-chat-log-pre';
      // 严禁将原始日志放入 innerHTML，始终使用 textContent 从根源杜绝 XSS
      pre.textContent = md;

      card.appendChild(head);
      card.appendChild(pre);
      ov.appendChild(card);
      ov.addEventListener('click', function (e) {
        if (e.target === ov) closeLogPreviewOverlay();
      });
      document.body.appendChild(ov);
      state.logOverlay = ov;
      return ov;
    }).catch(function (err) {
      notifyToast((err && err.message) || String(err), 'error');
      return null;
    });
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
      updateVisionHintBar();
      if (!state.messages.length) renderMessages(true);
    });
  }

  function openModelSelector() {
    if (!root || typeof root.openPetModelPicker !== 'function') {
      notifyToast('model picker unavailable', 'error');
      return;
    }
    var current = state.configuredModel ||
      (root.__petStateSnapshot && root.__petStateSnapshot.config && root.__petStateSnapshot.config.model) || '';
    var needsReload = !state.models || state.models.length === 0;
    var pickerHandle = null;
    var reloadIntoPicker = function () {
      var applyLoaded = function () {
        if (pickerHandle && typeof pickerHandle.update === 'function') {
          pickerHandle.update({
            models: state.models,
            quickslots: state.quickslots,
            loading: false,
          });
        }
      };
      refreshModelsAndCapabilities().then(applyLoaded, applyLoaded);
    };
    pickerHandle = root.openPetModelPicker({
      currentModel: current,
      models: state.models,
      quickslots: state.quickslots,
      loading: needsReload,
      onRetry: reloadIntoPicker,
      onSelect: function (selectedModel) {
        var nextModel = selectedModel || '';
        defaultPatch('/pet/config', { model: nextModel }).then(function (snap) {
          if (nextModel !== state.configuredModel) {
            state.plaintextSecretsConfirmed = false;
          }
          state.configuredModel = nextModel;
          if (snap && !snap.error && typeof root.__petApplySnapshot === 'function') {
            root.__petApplySnapshot(snap);
          }
          updateHeaderUI();
          updateNoModelBar();
          updateVisionHintBar();
          notifyToast(tr('petModelSaved', 'Pet default model updated'), 'success');
        }).catch(function (err) {
          notifyToast((err && err.message) || String(err), 'error');
        });
      },
    });
    if (needsReload) {
      reloadIntoPicker();
    }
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

  // 捕获阶段 Escape 处理：model picker / 右键菜单 > secretConfirm > yoloConfirm > Wave 2 advConfirm > 灯箱 > 日志预览 > capabilities > 对话 Modal
  function handleGlobalEscape(e) {
    if (!e || e.key !== 'Escape' || !state.open) return false;
    if (typeof document !== 'undefined' && document.querySelector) {
      if (document.querySelector('.pet-model-picker-overlay')) return false;
      if (document.querySelector('.pet-context-menu')) return false;
    }
    if (state.secretConfirmOverlay && typeof state.secretConfirmOverlay.close === 'function') {
      if (typeof e.preventDefault === 'function') e.preventDefault();
      if (typeof e.stopImmediatePropagation === 'function') e.stopImmediatePropagation();
      state.secretConfirmOverlay.close();
      return true;
    }
    if (state.yoloConfirmOverlay && typeof state.yoloConfirmOverlay.close === 'function') {
      if (typeof e.preventDefault === 'function') e.preventDefault();
      if (typeof e.stopImmediatePropagation === 'function') e.stopImmediatePropagation();
      state.yoloConfirmOverlay.close();
      return true;
    }
    if (state.advConfirmOverlay && typeof state.advConfirmOverlay.close === 'function') {
      if (typeof e.preventDefault === 'function') e.preventDefault();
      if (typeof e.stopImmediatePropagation === 'function') e.stopImmediatePropagation();
      state.advConfirmOverlay.close();
      return true;
    }
    if (state.lightbox) {
      if (typeof e.preventDefault === 'function') e.preventDefault();
      if (typeof e.stopImmediatePropagation === 'function') e.stopImmediatePropagation();
      closeLightbox();
      return true;
    }
    if (state.logOverlay) {
      if (typeof e.preventDefault === 'function') e.preventDefault();
      if (typeof e.stopImmediatePropagation === 'function') e.stopImmediatePropagation();
      closeLogPreviewOverlay();
      return true;
    }
    if (state.capsOverlay) {
      if (typeof e.preventDefault === 'function') e.preventDefault();
      if (typeof e.stopImmediatePropagation === 'function') e.stopImmediatePropagation();
      closeCapabilitiesOverlay();
      return true;
    }
    if (typeof e.preventDefault === 'function') e.preventDefault();
    if (typeof e.stopImmediatePropagation === 'function') e.stopImmediatePropagation();
    closePetChatModal();
    return true;
  }

  if (typeof document !== 'undefined' && typeof document.addEventListener === 'function') {
    document.addEventListener('keydown', handleGlobalEscape, true);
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
    applyOverlayOpacity(loadOverlayOpacity(), false);
    applySimpleMode(loadSimpleMode(), false);
    if (root && root.__petStateSnapshot && root.__petStateSnapshot.config) {
      state.configuredModel = String(root.__petStateSnapshot.config.model || '').trim();
    }
    updateHeaderUI();
    updateUIBanner();
    updateAttachedContextBanner();
    updateInputPlaceholder();
    renderMessages(true);
    refreshModelsAndCapabilities();
    refreshSessions(true);

    var input = document.getElementById('pet-chat-input');
    if (input) setTimeout(function () { try { input.focus(); } catch (_) {} }, 30);

    emitLifecycle('open', { overlay: overlay });
    return true;
  }

  function closePetChatModal() {
    if (!state.open) return false;
    cancelScheduledRender();
    state.open = false;
    closeSecretConfirmOverlay();
    closeYoloConfirmOverlay();
    closeAdvConfirmOverlay();
    closeLightbox();
    closeLogPreviewOverlay();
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
    decorateRichContent: decorateRichContent,
    consumeSSEFrame: consumeSSEFrame,
    sendMessage: sendMessage,
    stopRun: stopRun,
    refreshSessions: refreshSessions,
    loadSession: loadSession,
    startNewSession: startNewSession,
    deleteSession: deleteSession,
    saveSessionLog: saveSessionLog,
    analyzeSession: analyzeSession,
    openLogPreviewOverlay: openLogPreviewOverlay,
    closeLogPreviewOverlay: closeLogPreviewOverlay,
    updateInputPlaceholder: updateInputPlaceholder,
    applyOverlayOpacity: applyOverlayOpacity,
    loadOverlayOpacity: loadOverlayOpacity,
    toggleAdvancedMode: toggleAdvancedMode,
    openAdvConfirmOverlay: openAdvConfirmOverlay,
    closeAdvConfirmOverlay: closeAdvConfirmOverlay,
    updateAdvancedModeUI: updateAdvancedModeUI,
    toggleYoloMode: toggleYoloMode,
    openYoloConfirmOverlay: openYoloConfirmOverlay,
    closeYoloConfirmOverlay: closeYoloConfirmOverlay,
    updateYoloModeUI: updateYoloModeUI,
    autoApprovePendingApprovals: autoApprovePendingApprovals,
    toggleSimpleMode: toggleSimpleMode,
    applySimpleMode: applySimpleMode,
    loadSimpleMode: loadSimpleMode,
    refreshBackgroundUIForTool: refreshBackgroundUIForTool,
    flushBackgroundUIRefresh: flushBackgroundUIRefresh,
    getActiveMainPage: getActiveMainPage,
    redactTextForDisplay: redactTextForDisplay,
    hasSensitiveSecrets: hasSensitiveSecrets,
    openSecretConfirmOverlay: openSecretConfirmOverlay,
    closeSecretConfirmOverlay: closeSecretConfirmOverlay,
    renderApprovalCard: renderApprovalCard,
    submitApproval: submitApproval,
    isAllowedImageMime: isAllowedImageMime,
    addPendingImageData: addPendingImageData,
    addPendingImageFiles: addPendingImageFiles,
    removePendingImage: removePendingImage,
    clearPendingImages: clearPendingImages,
    handlePasteEvent: handlePasteEvent,
    isModelMissingVision: isModelMissingVision,
    openLightbox: openLightbox,
    closeLightbox: closeLightbox,
    handleGlobalEscape: handleGlobalEscape,
    updateAssistantSlots: updateAssistantSlots,
    cancelScheduledRender: cancelScheduledRender,
    getState: function () { return state; },
  };
});
