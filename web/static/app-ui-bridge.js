// Web UI 受控导航与弹窗桥接执行器（Harness UI Control Bridge）：
// 1. 在 auth.js:initApp() 登录/初始化完成后建立 GET /api/ui/events SSE 长连接（指数退避重连）；
//    WebView2 环境下通过 fetch + ReadableStream 携带 X-UI-Approval-Token（不自报 kind）；
//    普通浏览器环境通过 EventSource 自动携带 tinylab_ui_session HttpOnly Cookie。
// 2. 所有白名单均使用 Object.create(null) + hasOwn 校验，彻底防原型链绕过；
//    绝不接受任意 CSS 选择器或 JS 代码，storyTab 遍历比对属性绝不拼接选择器。
// 3. 强安全护栏：绝不触碰/关闭/隐藏 #harness-approval-layer、#login-overlay、#native-picker-blocker；
//    任一安全层可见时拒绝 executeNavigate / executeModal / internal.pet_chat.toggle 并返回 UI_FORBIDDEN_TARGET。
// 4. 在 navigateTo、focus/visibilitychange 与弹窗开关时节流上报 POST /api/ui/state。
(function (root, factory) {
  var api = factory();
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  }
  if (root) {
    root.TinyLabUIBridge = api;
  }
})(typeof window !== 'undefined' ? window : (typeof globalThis !== 'undefined' ? globalThis : this), function () {
  'use strict';

  function makeNullMap(keys) {
    var m = Object.create(null);
    for (var i = 0; i < keys.length; i++) {
      m[keys[i]] = true;
    }
    return m;
  }

  function hasOwn(map, key) {
    return !!map && typeof key === 'string' && Object.prototype.hasOwnProperty.call(map, key);
  }

  var FORBIDDEN_PATTERNS = [
    'approval',
    'harness-approval-layer',
    'login-overlay',
    'settings.password',
    'password',
    'native-picker',
    'confirm',
  ];

  var PAGE_WHITELIST = makeNullMap([
    'monitor',
    'endpoint',
    'providers',
    'combos',
    'playground',
    'utility',
    'gallery',
    'demo',
  ]);

  var MODAL_WHITELIST = makeNullMap([
    'monitor.requestInfo',
    'settings.shortcuts',
    'settings.port',
    'settings.rotation',
    'settings.timeout',
    'settings.theme',
    'settings.path',
    'settings.assistant',
    'settings.pet',
    'settings.proxy',
    'settings.trace',
    'settings.localEngine',
    'provider.add',
    'provider.edit',
    'provider.modelMeta',
    'combo.add',
    'combo.edit',
    'quickslot.edit',
    'quickslot.presets',
    'playground.groupChat',
    'playground.setup',
    'playground.presets',
    'freehub.login',
  ]);

  var UTILITY_SUBPAGES = makeNullMap([
    'editor',
    'editorV2',
    'review',
    'gif',
    'download',
    'fileTransfer',
    'storyMaker',
  ]);

  var STORY_TAB_WHITELIST = makeNullMap([
    'home',
    'm0',
    'm2',
    'm3',
    'm4',
    'm5',
    'batch',
    'rolechat',
  ]);

  var DEMO_SUBPAGES = makeNullMap([
    'ademo',
    'tilemap',
    'design',
    'games',
  ]);

  function isForbiddenTarget(target) {
    var low = String(target == null ? '' : target).trim().toLowerCase();
    if (!low) return false;
    if (low === 'freehub.login') return false;
    if (low === 'login') return true;
    for (var i = 0; i < FORBIDDEN_PATTERNS.length; i++) {
      if (low.indexOf(FORBIDDEN_PATTERNS[i]) >= 0) return true;
    }
    return false;
  }

  function isElementVisible(doc, id) {
    if (!doc || typeof doc.getElementById !== 'function') return false;
    var el = doc.getElementById(id);
    if (!el) return false;
    var win = typeof window !== 'undefined' ? window : null;
    if (win && typeof win.getComputedStyle === 'function') {
      var st = win.getComputedStyle(el);
      if (st && (st.display === 'none' || st.visibility === 'hidden' || st.opacity === '0')) {
        return false;
      }
      return true;
    }
    if (el.hidden) return false;
    if (el.style && el.style.display === 'none') return false;
    if (el.classList && typeof el.classList.contains === 'function' && el.classList.contains('show')) {
      return true;
    }
    return id === 'native-picker-blocker' ? true : !(el.style && el.style.display === 'none');
  }

  function hasBlockingSecurityOverlay(doc) {
    return isElementVisible(doc, 'harness-approval-layer') ||
      isElementVisible(doc, 'login-overlay') ||
      isElementVisible(doc, 'native-picker-blocker');
  }

  function detectClientKind(win) {
    win = win || (typeof window !== 'undefined' ? window : null);
    if (!win) return 'browser';
    if (win.chrome && win.chrome.webview) return 'webview';
    if (typeof win.__tinylabApprovalToken === 'string' && win.__tinylabApprovalToken) return 'webview';
    return 'browser';
  }

  function readRuntimeApprovalToken(win) {
    var target = win || (typeof window !== 'undefined' ? window : null);
    if (target && typeof target.__tinylabApprovalToken === 'string') {
      return target.__tinylabApprovalToken;
    }
    return '';
  }

  function readOpenModals(doc) {
    var list = [];
    if (!doc || typeof doc.getElementById !== 'function') return list;
    var modalOverlay = doc.getElementById('modal-overlay');
    if (modalOverlay && modalOverlay.classList && modalOverlay.classList.contains('show')) {
      list.push(activeModalId || 'modal');
    }
    var infoOverlay = doc.getElementById('info-modal-overlay');
    if (infoOverlay && infoOverlay.classList && infoOverlay.classList.contains('show')) {
      list.push('monitor.requestInfo');
    }
    return list;
  }

  var activeModalId = '';

  function collectUIState(win, doc) {
    win = win || (typeof window !== 'undefined' ? window : null);
    doc = doc || (typeof document !== 'undefined' ? document : null);
    var page = (win && typeof win.currentPage === 'string') ? win.currentPage : '';
    var subPage = '';
    if (page === 'logReader') {
      subPage = 'logReader';
      page = 'endpoint';
    } else if (hasOwn(UTILITY_SUBPAGES, page)) {
      subPage = page;
      page = 'utility';
    } else if (page === 'music') {
      subPage = 'music';
      page = 'gallery';
    } else if (hasOwn(DEMO_SUBPAGES, page)) {
      subPage = page;
      page = 'demo';
    } else if (page === 'utility' && win && typeof win.utilityActiveTool === 'string') {
      subPage = win.utilityActiveTool;
    } else if (page === 'gallery' && win && typeof win.galleryActiveTool === 'string') {
      subPage = win.galleryActiveTool;
    } else if (page === 'demo' && win && typeof win.demoActiveTool === 'string') {
      subPage = win.demoActiveTool;
    }
    var hasPG = !!(win && typeof win.renderPlayground === 'function');
    return {
      page: page || 'monitor',
      subPage: subPage || '',
      openModals: readOpenModals(doc),
      hasPlayground: hasPG,
    };
  }

  function delay(ms) {
    return new Promise(function (resolve) { setTimeout(resolve, ms); });
  }

  function buildAuthHeaders(win) {
    var headers = { 'Content-Type': 'application/json' };
    var target = win || (typeof window !== 'undefined' ? window : null);
    if (target && typeof target.__getCsrfToken === 'function') {
      var csrf = target.__getCsrfToken();
      if (csrf) headers['X-CSRF-Token'] = csrf;
    }
    var approvalToken = readRuntimeApprovalToken(target);
    if (approvalToken) {
      headers['X-UI-Approval-Token'] = approvalToken;
    }
    return headers;
  }

  async function ensureProviderDetail(providerId, win) {
    if (typeof win.navigateTo === 'function') {
      win.navigateTo('providers');
      await delay(80);
    }
    if (typeof win.openProviderDetail === 'function') {
      win.openProviderDetail(providerId);
      await delay(120);
      return true;
    }
    if (typeof win.renderProviderDetail === 'function') {
      var container = (win.document && win.document.getElementById('page-content')) || null;
      if (container) {
        await win.renderProviderDetail(container, providerId);
        return true;
      }
    }
    return false;
  }

  async function executeNavigate(cmd, win, doc) {
    var page = String(cmd.target || '').trim();
    var params = cmd.params || {};
    var subPage = String(params.subPage || '').trim();
    var targetId = String(params.targetId || params.providerId || '').trim();
    var storyTab = String(params.storyTab || '').trim();

    if (isForbiddenTarget(page) || isForbiddenTarget(subPage)) {
      return { ok: false, errorCode: 'UI_FORBIDDEN_TARGET', error: 'target page is forbidden' };
    }
    if (!hasOwn(PAGE_WHITELIST, page)) {
      return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'unsupported page: ' + page };
    }
    if (hasBlockingSecurityOverlay(doc)) {
      return { ok: false, errorCode: 'UI_FORBIDDEN_TARGET', error: 'blocked by active security overlay' };
    }

    switch (page) {
      case 'monitor':
        if (typeof win.navigateTo !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'navigateTo unavailable' };
        win.navigateTo('monitor');
        break;
      case 'endpoint':
        if (typeof win.navigateTo !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'navigateTo unavailable' };
        if (subPage === 'logReader') {
          win.navigateTo('logReader');
          break;
        }
        win.navigateTo('endpoint');
        if (subPage === 'freehub') {
          await delay(100);
          if (typeof win.openFreeHub !== 'function') {
            return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'Free Hub view unavailable' };
          }
          win.openFreeHub();
        }
        break;
      case 'providers':
        if (subPage === 'detail') {
          if (!targetId) return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'providerId is required for providers/detail' };
          var okProv = await ensureProviderDetail(targetId, win);
          if (!okProv) return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'provider detail handler unavailable' };
        } else {
          win.navigateTo('providers');
        }
        break;
      case 'combos':
        win.navigateTo('combos');
        break;
      case 'playground':
        if (typeof win.renderPlayground !== 'function') {
          return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'playground is not available in this build' };
        }
        win.navigateTo('playground');
        if (subPage) {
          await delay(80);
          if (typeof win.pgSetMode === 'function') {
            win.pgSetMode(subPage);
          }
        }
        break;
      case 'utility':
        if (subPage) {
          if (!hasOwn(UTILITY_SUBPAGES, subPage)) {
            return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'unsupported utility subPage: ' + subPage };
          }
          if (subPage === 'storyMaker' && storyTab && !hasOwn(STORY_TAB_WHITELIST, storyTab)) {
            return { ok: false, errorCode: 'UI_FORBIDDEN_TARGET', error: 'unsupported storyTab: ' + storyTab };
          }
          win.navigateTo(subPage);
          if (subPage === 'storyMaker' && storyTab) {
            await delay(120);
            if (doc && typeof doc.querySelectorAll === 'function') {
              // 严禁把用户输入拼接进 CSS 选择器，改为遍历节点精确属性比对
              var tabBtns = doc.querySelectorAll('[data-story-tab], [data-tab]');
              for (var ti = 0; ti < tabBtns.length; ti++) {
                var btn = tabBtns[ti];
                if (!btn || typeof btn.getAttribute !== 'function') continue;
                var stVal = btn.getAttribute('data-story-tab');
                var tbVal = btn.getAttribute('data-tab');
                if (stVal === storyTab || tbVal === storyTab) {
                  if (typeof btn.click === 'function') btn.click();
                  break;
                }
              }
            }
          }
        } else {
          win.navigateTo('utility');
        }
        break;
      case 'gallery':
        if (subPage === 'music') {
          win.navigateTo('music');
        } else {
          win.navigateTo('gallery');
        }
        break;
      case 'demo':
        if (subPage) {
          if (!hasOwn(DEMO_SUBPAGES, subPage)) {
            return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'unsupported demo subPage: ' + subPage };
          }
          win.navigateTo(subPage);
        } else {
          win.navigateTo('demo');
        }
        break;
    }

    await delay(30);
    return { ok: true, state: collectUIState(win, doc) };
  }

  function closeBusinessModal(modalId, win, doc) {
    // 严格只允许关闭白名单业务弹窗容器，绝不触碰 #harness-approval-layer / #login-overlay / #native-picker-blocker
    if (modalId === 'monitor.requestInfo') {
      var infoOverlay = doc && doc.getElementById('info-modal-overlay');
      if (infoOverlay && infoOverlay.classList) infoOverlay.classList.remove('show');
      if (activeModalId === modalId) activeModalId = '';
      return { ok: true, state: collectUIState(win, doc) };
    }
    if (modalId === 'playground.groupChat' && typeof win.pgCloseGroupChatModal === 'function') {
      win.pgCloseGroupChatModal();
    } else if (modalId === 'playground.presets' && typeof win.pgPresetClose === 'function') {
      win.pgPresetClose();
    } else if (typeof win.closeModalOverlay === 'function') {
      win.closeModalOverlay();
    } else {
      var ov = doc && doc.getElementById('modal-overlay');
      if (ov && ov.classList) ov.classList.remove('show');
    }
    if (activeModalId === modalId) activeModalId = '';
    return { ok: true, state: collectUIState(win, doc) };
  }

  async function executeModal(cmd, win, doc) {
    var action = String(cmd.action || 'open').trim().toLowerCase();
    var modalId = String(cmd.target || '').trim();
    var params = cmd.params || {};

    if (isForbiddenTarget(modalId)) {
      return { ok: false, errorCode: 'UI_FORBIDDEN_TARGET', error: 'modal target is forbidden' };
    }
    if (!hasOwn(MODAL_WHITELIST, modalId)) {
      return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'unsupported modalId: ' + modalId };
    }
    if (hasBlockingSecurityOverlay(doc)) {
      return { ok: false, errorCode: 'UI_FORBIDDEN_TARGET', error: 'blocked by active security overlay' };
    }

    if (action === 'close') {
      return closeBusinessModal(modalId, win, doc);
    }

    switch (modalId) {
      case 'monitor.requestInfo':
        if (typeof win.openRequestInfoModal !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'openRequestInfoModal unavailable' };
        await win.openRequestInfoModal(String(params.requestId || ''), {});
        break;
      case 'settings.shortcuts':
        if (typeof win.openShortcutsModal !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'openShortcutsModal unavailable' };
        win.openShortcutsModal();
        break;
      case 'settings.port':
        if (typeof win.openPortModal !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'openPortModal unavailable' };
        win.openPortModal();
        break;
      case 'settings.rotation':
        if (typeof win.openRotationModal !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'openRotationModal unavailable' };
        win.openRotationModal();
        break;
      case 'settings.timeout':
        if (typeof win.openServerTimeoutModal !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'openServerTimeoutModal unavailable' };
        win.openServerTimeoutModal();
        break;
      case 'settings.theme':
        if (typeof win.openThemeModal !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'openThemeModal unavailable' };
        win.openThemeModal();
        break;
      case 'settings.path':
        if (Array.isArray(params.sections) && params.sections.length && typeof win.openPathSettingsModal === 'function') {
          await win.openPathSettingsModal({ sections: params.sections });
        } else if (typeof win.openPathModal === 'function') {
          win.openPathModal();
        } else {
          return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'path settings modal unavailable' };
        }
        break;
      case 'settings.assistant':
        if (typeof win.openAssistantModal !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'openAssistantModal unavailable' };
        win.openAssistantModal();
        break;
      case 'settings.pet':
        if (typeof win.openPetModal !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'openPetModal unavailable' };
        await win.openPetModal();
        break;
      case 'settings.proxy':
        if (typeof win.openProxyModal !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'openProxyModal unavailable' };
        win.openProxyModal();
        break;
      case 'settings.trace':
        if (typeof win.openTraceModal !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'openTraceModal unavailable' };
        win.openTraceModal();
        break;
      case 'settings.localEngine':
        if (typeof win.openLocalEngineModal !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'openLocalEngineModal unavailable' };
        win.openLocalEngineModal();
        break;
      case 'provider.add':
        if (typeof win.showAddProvider !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'showAddProvider unavailable' };
        win.showAddProvider();
        break;
      case 'provider.edit':
        if (!params.providerId) return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'providerId required' };
        await ensureProviderDetail(String(params.providerId), win);
        if (typeof win.showEditProvider !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'showEditProvider unavailable' };
        win.showEditProvider(String(params.providerId));
        break;
      case 'provider.modelMeta':
        if (!params.providerId || !params.modelId) return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'providerId and modelId required' };
        await ensureProviderDetail(String(params.providerId), win);
        var kind = String(params.kind || 'note').toLowerCase();
        if (kind === 'alias' && typeof win.showModelAliasModal === 'function') {
          win.showModelAliasModal(String(params.providerId), String(params.modelId), String(params.currentValue || ''));
        } else if (kind === 'note' && typeof win.showModelNoteModal === 'function') {
          win.showModelNoteModal(String(params.providerId), String(params.modelId), String(params.currentValue || ''));
        } else if (kind === 'nim' && typeof win.showModelNimModal === 'function') {
          win.showModelNimModal(String(params.providerId), String(params.modelId));
        } else {
          return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'model meta modal unavailable for kind: ' + kind };
        }
        break;
      case 'combo.add':
        if (typeof win.showAddCombo !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'showAddCombo unavailable' };
        win.showAddCombo();
        break;
      case 'combo.edit':
        if (typeof win.showEditCombo !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'showEditCombo unavailable' };
        await win.showEditCombo(String(params.comboId || ''));
        break;
      case 'quickslot.edit':
        if (params.quickslotId && typeof win.openQuickSlotModalById === 'function') {
          await win.openQuickSlotModalById(String(params.quickslotId), false);
        } else if (params.order && typeof win.openQuickSlotModalByOrder === 'function') {
          await win.openQuickSlotModalByOrder(Number(params.order), false);
        } else {
          return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'quickslot modal handler unavailable' };
        }
        break;
      case 'quickslot.presets':
        if (typeof win.openQuickSlotPresetModal !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'openQuickSlotPresetModal unavailable' };
        await win.openQuickSlotPresetModal();
        break;
      case 'playground.groupChat':
        if (typeof win.renderPlayground !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'playground unavailable' };
        win.navigateTo('playground');
        await delay(100);
        if (typeof win.pgOpenGroupChatModal !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'pgOpenGroupChatModal unavailable' };
        win.pgOpenGroupChatModal();
        break;
      case 'playground.setup':
        if (typeof win.renderPlayground !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'playground unavailable' };
        win.navigateTo('playground');
        await delay(100);
        if (typeof win.pgOpenSetupWizard !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'pgOpenSetupWizard unavailable' };
        win.pgOpenSetupWizard();
        break;
      case 'playground.presets':
        if (typeof win.renderPlayground !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'playground unavailable' };
        win.navigateTo('playground');
        await delay(100);
        if (typeof win.pgPresetOpen !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'pgPresetOpen unavailable' };
        win.pgPresetOpen(String(params.kind || 'normal'));
        break;
      case 'freehub.login':
        // 仅打开 Free Hub 登录引导视图供用户手操，绝不自动提交任何凭据
        if (typeof win.navigateTo === 'function') {
          win.navigateTo('endpoint');
          await delay(100);
        }
        if (typeof win.openFreeHub !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'openFreeHub unavailable' };
        win.openFreeHub();
        break;
    }

    activeModalId = modalId;
    await delay(30);
    return { ok: true, state: collectUIState(win, doc) };
  }

  async function executeCommand(cmd, win, doc) {
    win = win || (typeof window !== 'undefined' ? window : {});
    doc = doc || (typeof document !== 'undefined' ? document : null);
    if (!cmd || typeof cmd !== 'object') {
      return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'invalid command payload' };
    }
    var type = String(cmd.type || '').trim();
    if (type === 'navigate') {
      return executeNavigate(cmd, win, doc);
    }
    if (type === 'modal') {
      return executeModal(cmd, win, doc);
    }
    // 仅供 Go 进程内部 uibridge 调用（不暴露给外部 Harness 工具或 HTTP 接口）
    if (type === 'internal.pet_chat.toggle') {
      if (hasBlockingSecurityOverlay(doc)) {
        return { ok: false, errorCode: 'UI_FORBIDDEN_TARGET', error: 'blocked by active security overlay' };
      }
      if (typeof win.togglePetChatModal !== 'function') {
        return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'pet chat modal unavailable' };
      }
      var chatOpen = !!win.togglePetChatModal();
      var dialogRect = null;
      if (chatOpen) {
        await delay(50);
        if (typeof win.getPetChatDialogRect === 'function') {
          dialogRect = win.getPetChatDialogRect();
        }
      }
      return {
        ok: true,
        data: {
          chatOpen: chatOpen,
          dialogRect: dialogRect,
          dpr: typeof win.devicePixelRatio === 'number' && win.devicePixelRatio > 0 ? win.devicePixelRatio : 1,
        },
        state: collectUIState(win, doc),
      };
    }
    return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'unsupported command type: ' + type };
  }

  var bridgeState = {
    started: false,
    clientId: '',
    es: null,
    streamAbort: null,
    reconnectDelay: 1000,
    reconnectTimer: null,
    stateTimer: null,
  };

  function postStateThrottled(win, doc) {
    if (!bridgeState.clientId) return;
    if (bridgeState.stateTimer) clearTimeout(bridgeState.stateTimer);
    bridgeState.stateTimer = setTimeout(function () {
      bridgeState.stateTimer = null;
      if (!bridgeState.clientId || typeof fetch !== 'function') return;
      var payload = {
        clientId: bridgeState.clientId,
        state: collectUIState(win, doc),
      };
      fetch('/api/ui/state', {
        method: 'POST',
        credentials: 'same-origin',
        headers: buildAuthHeaders(win),
        body: JSON.stringify(payload),
      }).catch(function () {});
    }, 120);
  }

  function postAck(cmdId, result, win, explicitClientId) {
    var cid = explicitClientId || bridgeState.clientId;
    if (!cid || typeof fetch !== 'function') return;
    var body = {
      commandId: cmdId,
      clientId: cid,
      ok: !!result.ok,
      errorCode: result.errorCode || '',
      error: result.error || '',
      state: result.state || null,
      data: result.data || null,
    };
    fetch('/api/ui/ack', {
      method: 'POST',
      credentials: 'same-origin',
      headers: buildAuthHeaders(win),
      body: JSON.stringify(body),
    }).catch(function () {});
  }

  function handleSSEMessage(evName, rawData, win, doc) {
    if (evName === 'ready' || evName === 'connected') {
      bridgeState.reconnectDelay = 1000;
      try {
        var data = JSON.parse(rawData || '{}');
        if (data.clientId) {
          bridgeState.clientId = data.clientId;
          postStateThrottled(win, doc);
        }
      } catch (e) {}
      return;
    }
    if (evName === 'command') {
      var cmd = null;
      try {
        cmd = JSON.parse(rawData || '{}');
      } catch (e) {
        return;
      }
      if (!cmd || !cmd.id) return;
      var cmdClientId = bridgeState.clientId;
      executeCommand(cmd, win, doc).then(function (result) {
        postAck(cmd.id, result, win, cmdClientId);
      }).catch(function (err) {
        postAck(cmd.id, {
          ok: false,
          errorCode: 'UI_TARGET_UNAVAILABLE',
          error: (err && err.message) ? err.message : 'execution error',
        }, win, cmdClientId);
      });
    }
  }

  function scheduleReconnect(win, doc) {
    bridgeState.clientId = '';
    if (bridgeState.reconnectTimer) clearTimeout(bridgeState.reconnectTimer);
    var wait = bridgeState.reconnectDelay;
    bridgeState.reconnectDelay = Math.min(30000, bridgeState.reconnectDelay * 2);
    bridgeState.reconnectTimer = setTimeout(function () {
      connectSSE(win, doc);
    }, wait);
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

  function dispatchRawSSEFrame(frame, win, doc) {
    var lines = frame.split('\n');
    var evName = '';
    var dataLines = [];
    for (var j = 0; j < lines.length; j++) {
      var ln = lines[j].trim();
      if (!ln || ln.charAt(0) === ':') continue;
      if (ln.indexOf('event:') === 0) evName = ln.slice(6).trim();
      else if (ln.indexOf('data:') === 0) dataLines.push(ln.slice(5).trim());
    }
    if (dataLines.length) handleSSEMessage(evName, dataLines.join('\n'), win, doc);
  }

  function connectSSE(win, doc) {
    if (bridgeState.es) {
      try { bridgeState.es.close(); } catch (e) {}
      bridgeState.es = null;
    }
    if (bridgeState.streamAbort) {
      try { bridgeState.streamAbort.abort(); } catch (e) {}
      bridgeState.streamAbort = null;
    }

    var st = collectUIState(win, doc);
    // 绝不在 query 中发送 clientId 或 kind（均由服务端按真实会话/令牌权威决定）
    var qs = '?hasPlayground=' + (st.hasPlayground ? 'true' : 'false') +
      '&page=' + encodeURIComponent(st.page || '') +
      '&subPage=' + encodeURIComponent(st.subPage || '');

    var winToken = readRuntimeApprovalToken(win);
    if (winToken && typeof fetch === 'function' && typeof AbortController === 'function' && typeof TextDecoder === 'function') {
      // WebView2 原生窗口：经 fetch 流式携带 X-UI-Approval-Token，服务端据此授予 webview 优先级
      var ctrl = new AbortController();
      bridgeState.streamAbort = ctrl;
      fetch('/api/ui/events' + qs, {
        method: 'GET',
        credentials: 'same-origin',
        headers: {
          Accept: 'text/event-stream',
          'X-UI-Approval-Token': winToken,
        },
        signal: ctrl.signal,
      }).then(function (resp) {
        if (bridgeState.streamAbort !== ctrl) return;
        if (!resp.ok || !resp.body) throw new Error('HTTP ' + resp.status);
        var reader = resp.body.getReader();
        var decoder = new TextDecoder();
        var buf = '';
        function pump() {
          if (bridgeState.streamAbort !== ctrl) return;
          return reader.read().then(function (chunk) {
            if (bridgeState.streamAbort !== ctrl) return;
            if (chunk.done) {
              buf += decoder.decode();
              var tail = drainSSEFrames(buf, true);
              for (var k = 0; k < tail.frames.length; k++) {
                dispatchRawSSEFrame(tail.frames[k], win, doc);
              }
              if (bridgeState.streamAbort === ctrl) scheduleReconnect(win, doc);
              return;
            }
            buf += decoder.decode(chunk.value, { stream: true });
            var drained = drainSSEFrames(buf, false);
            buf = drained.rest;
            for (var i = 0; i < drained.frames.length; i++) {
              dispatchRawSSEFrame(drained.frames[i], win, doc);
            }
            return pump();
          });
        }
        return pump();
      }).catch(function () {
        if (bridgeState.streamAbort === ctrl) scheduleReconnect(win, doc);
      });
      return;
    }

    if (typeof EventSource === 'undefined') return;
    var es = new EventSource('/api/ui/events' + qs, { withCredentials: true });
    bridgeState.es = es;
    es.addEventListener('ready', function (ev) { if (bridgeState.es === es) handleSSEMessage('ready', ev.data, win, doc); });
    es.addEventListener('connected', function (ev) { if (bridgeState.es === es) handleSSEMessage('connected', ev.data, win, doc); });
    es.addEventListener('command', function (ev) { if (bridgeState.es === es) handleSSEMessage('command', ev.data, win, doc); });
    es.onerror = function () {
      if (bridgeState.es !== es) return;
      try { es.close(); } catch (e) {}
      bridgeState.es = null;
      scheduleReconnect(win, doc);
    };
  }

  function disconnectSSE() {
    bridgeState.clientId = '';
    if (bridgeState.reconnectTimer) {
      clearTimeout(bridgeState.reconnectTimer);
      bridgeState.reconnectTimer = null;
    }
    if (bridgeState.es) {
      try { bridgeState.es.close(); } catch (e) {}
      bridgeState.es = null;
    }
    if (bridgeState.streamAbort) {
      try { bridgeState.streamAbort.abort(); } catch (e) {}
      bridgeState.streamAbort = null;
    }
  }

  function initUIBridge() {
    if (bridgeState.started) return;
    if (typeof window === 'undefined' || typeof document === 'undefined') return;
    bridgeState.started = true;
    var win = window;
    var doc = document;

    // 钩挂 navigateTo 以在页面切换时自动节流上报最新状态
    if (typeof win.navigateTo === 'function' && !win.navigateTo.__uiBridgeWrapped) {
      var origNav = win.navigateTo;
      var wrappedNav = function (page) {
        var ret = origNav.apply(this, arguments);
        postStateThrottled(win, doc);
        return ret;
      };
      wrappedNav.__uiBridgeWrapped = true;
      win.navigateTo = wrappedNav;
    }

    if (typeof win.addEventListener === 'function') {
      win.addEventListener('focus', function () { postStateThrottled(win, doc); });
      win.addEventListener('beforeunload', disconnectSSE);
      win.addEventListener('pagehide', disconnectSSE);
    }
    if (typeof doc.addEventListener === 'function') {
      doc.addEventListener('visibilitychange', function () {
        if (!doc.hidden) postStateThrottled(win, doc);
      });
    }

    connectSSE(win, doc);
  }

  return {
    initUIBridge: initUIBridge,
    connectSSE: connectSSE,
    disconnectSSE: disconnectSSE,
    drainSSEFrames: drainSSEFrames,
    executeCommand: executeCommand,
    collectUIState: collectUIState,
    isForbiddenTarget: isForbiddenTarget,
    detectClientKind: detectClientKind,
    buildAuthHeaders: buildAuthHeaders,
    PAGE_WHITELIST: PAGE_WHITELIST,
    MODAL_WHITELIST: MODAL_WHITELIST,
    STORY_TAB_WHITELIST: STORY_TAB_WHITELIST,
  };
});
