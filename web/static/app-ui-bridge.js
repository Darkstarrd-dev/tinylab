// Web UI 受控导航与弹窗桥接执行器（Harness UI Control Bridge）：
// 1. 在 auth.js:initApp() 登录/初始化完成后建立 GET /api/ui/events SSE 长连接（指数退避重连）；
// 2. 使用严格静态分发表执行页面跳转与弹窗打开/关闭，绝不接受任意 CSS 选择器或 JS 代码；
// 3. 强安全护栏：绝不触碰/关闭/隐藏 #harness-approval-layer、#login-overlay、#native-picker-blocker；
//    #login-overlay 或 #native-picker-blocker 可见时拒绝执行并返回 UI_FORBIDDEN_TARGET；
//    #harness-approval-layer 可见时禁止任何试图关闭/覆盖它的操作；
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

  var FORBIDDEN_PATTERNS = [
    'approval',
    'harness-approval-layer',
    'login-overlay',
    'settings.password',
    'password',
    'native-picker',
    'confirm',
  ];

  var PAGE_WHITELIST = {
    monitor: true,
    endpoint: true,
    providers: true,
    combos: true,
    playground: true,
    utility: true,
    gallery: true,
    demo: true,
  };

  var MODAL_WHITELIST = {
    'monitor.requestInfo': true,
    'settings.shortcuts': true,
    'settings.port': true,
    'settings.rotation': true,
    'settings.timeout': true,
    'settings.theme': true,
    'settings.path': true,
    'settings.assistant': true,
    'settings.pet': true,
    'settings.proxy': true,
    'settings.trace': true,
    'settings.localEngine': true,
    'provider.add': true,
    'provider.edit': true,
    'provider.modelMeta': true,
    'combo.add': true,
    'combo.edit': true,
    'quickslot.edit': true,
    'quickslot.presets': true,
    'playground.groupChat': true,
    'playground.setup': true,
    'playground.presets': true,
    'freehub.login': true,
  };

  var UTILITY_SUBPAGES = {
    editor: true,
    editorV2: true,
    logReader: true,
    review: true,
    gif: true,
    download: true,
    fileTransfer: true,
    storyMaker: true,
  };

  var DEMO_SUBPAGES = {
    ademo: true,
    tilemap: true,
    design: true,
    games: true,
  };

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

  function detectClientKind(win) {
    win = win || (typeof window !== 'undefined' ? window : null);
    if (!win) return 'browser';
    if (win.chrome && win.chrome.webview) return 'webview';
    if (typeof win.__tinylabApprovalToken === 'string' && win.__tinylabApprovalToken) return 'webview';
    return 'browser';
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
    if (UTILITY_SUBPAGES[page]) {
      subPage = page;
      page = 'utility';
    } else if (page === 'music') {
      subPage = 'music';
      page = 'gallery';
    } else if (DEMO_SUBPAGES[page]) {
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
    if (!PAGE_WHITELIST[page]) {
      return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'unsupported page: ' + page };
    }
    if (isElementVisible(doc, 'login-overlay') || isElementVisible(doc, 'native-picker-blocker')) {
      return { ok: false, errorCode: 'UI_FORBIDDEN_TARGET', error: 'blocked by active security overlay' };
    }

    switch (page) {
      case 'monitor':
        if (typeof win.navigateTo !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'navigateTo unavailable' };
        win.navigateTo('monitor');
        break;
      case 'endpoint':
        if (typeof win.navigateTo !== 'function') return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'navigateTo unavailable' };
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
          if (!UTILITY_SUBPAGES[subPage]) {
            return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'unsupported utility subPage: ' + subPage };
          }
          win.navigateTo(subPage);
          if (subPage === 'storyMaker' && storyTab) {
            await delay(120);
            if (doc && typeof doc.querySelector === 'function') {
              var tabBtn = doc.querySelector('[data-story-tab="' + storyTab + '"], [data-tab="' + storyTab + '"]');
              if (tabBtn && typeof tabBtn.click === 'function') tabBtn.click();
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
          if (!DEMO_SUBPAGES[subPage]) {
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
    if (!MODAL_WHITELIST[modalId]) {
      return { ok: false, errorCode: 'UI_TARGET_UNAVAILABLE', error: 'unsupported modalId: ' + modalId };
    }
    if (isElementVisible(doc, 'login-overlay') || isElementVisible(doc, 'native-picker-blocker')) {
      return { ok: false, errorCode: 'UI_FORBIDDEN_TARGET', error: 'blocked by active security overlay' };
    }

    if (action === 'close') {
      if (isElementVisible(doc, 'harness-approval-layer')) {
        return { ok: false, errorCode: 'UI_FORBIDDEN_TARGET', error: 'cannot close overlays while approval dialog is visible' };
      }
      return closeBusinessModal(modalId, win, doc);
    }

    // 审批层可见时禁止任何覆盖性打开操作
    if (isElementVisible(doc, 'harness-approval-layer')) {
      return { ok: false, errorCode: 'UI_FORBIDDEN_TARGET', error: 'approval dialog is active' };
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
      if (isElementVisible(doc, 'login-overlay') || isElementVisible(doc, 'native-picker-blocker')) {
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

  function postAck(cmdId, result, win) {
    if (!bridgeState.clientId || typeof fetch !== 'function') return;
    var body = {
      commandId: cmdId,
      clientId: bridgeState.clientId,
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

  function connectSSE(win, doc) {
    if (typeof EventSource === 'undefined') return;
    if (bridgeState.es) {
      try { bridgeState.es.close(); } catch (e) {}
      bridgeState.es = null;
    }
    var st = collectUIState(win, doc);
    var kind = detectClientKind(win);
    var qs = '?kind=' + encodeURIComponent(kind) +
      '&hasPlayground=' + (st.hasPlayground ? 'true' : 'false') +
      '&page=' + encodeURIComponent(st.page || '') +
      '&subPage=' + encodeURIComponent(st.subPage || '');
    var es = new EventSource('/api/ui/events' + qs, { withCredentials: true });
    bridgeState.es = es;

    es.addEventListener('connected', function (ev) {
      bridgeState.reconnectDelay = 1000;
      try {
        var data = JSON.parse(ev.data || '{}');
        if (data.clientId) {
          bridgeState.clientId = data.clientId;
          postStateThrottled(win, doc);
        }
      } catch (e) {}
    });

    es.addEventListener('command', function (ev) {
      var cmd = null;
      try {
        cmd = JSON.parse(ev.data || '{}');
      } catch (e) {
        return;
      }
      if (!cmd || !cmd.id) return;
      executeCommand(cmd, win, doc).then(function (result) {
        postAck(cmd.id, result, win);
      }).catch(function (err) {
        postAck(cmd.id, {
          ok: false,
          errorCode: 'UI_TARGET_UNAVAILABLE',
          error: (err && err.message) ? err.message : 'execution error',
        }, win);
      });
    });

    es.onerror = function () {
      try { es.close(); } catch (e) {}
      bridgeState.es = null;
      bridgeState.clientId = '';
      if (bridgeState.reconnectTimer) clearTimeout(bridgeState.reconnectTimer);
      var wait = bridgeState.reconnectDelay;
      bridgeState.reconnectDelay = Math.min(30000, bridgeState.reconnectDelay * 2);
      bridgeState.reconnectTimer = setTimeout(function () {
        connectSSE(win, doc);
      }, wait);
    };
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

    win.addEventListener('focus', function () { postStateThrottled(win, doc); });
    doc.addEventListener('visibilitychange', function () {
      if (!doc.hidden) postStateThrottled(win, doc);
    });

    connectSSE(win, doc);
  }

  return {
    initUIBridge: initUIBridge,
    executeCommand: executeCommand,
    collectUIState: collectUIState,
    isForbiddenTarget: isForbiddenTarget,
    detectClientKind: detectClientKind,
    PAGE_WHITELIST: PAGE_WHITELIST,
    MODAL_WHITELIST: MODAL_WHITELIST,
  };
});
