// ===================== In-Window Desktop Pet Overlay =====================
// Mounts the Assistant visual companion inside the TinyLab web UI when enabled,
// visible, and NOT delegated to the standalone Windows WebView2 pet window.
// Outer container is strictly `pointer-events: none` so empty overlay bounds
// never intercept clicks to app controls; only the sprite wrapper receives
// pointer events (`pointer-events: auto`).
'use strict';

(function() {
  var POS_STORAGE_KEY = 'tinylab-pet-overlay-pos';
  var HEADER_SAFE_TOP = 64;

  var overlayRoot = null;
  var charWrap = null;
  var renderer = null;
  var pointerCtrl = null;
  var contextMenuEl = null;

  var currentSnapshot = null;
  var activeModelKey = '';
  var loadGen = 0;
  var preferredPos = null;
  var clampedPos = { x: 0, y: 0 };
  var currentSize = 180;
  var dockedCorner = null;

  var eventSource = null;
  var reconnectTimer = null;
  var initialized = false;

  function loadStoredPos() {
    try {
      var raw = localStorage.getItem(POS_STORAGE_KEY);
      if (!raw) return null;
      var parsed = JSON.parse(raw);
      if (parsed && typeof parsed.x === 'number' && typeof parsed.y === 'number') {
        return { x: parsed.x, y: parsed.y };
      }
    } catch (_) {}
    return null;
  }

  function saveStoredPos(pos) {
    try {
      localStorage.setItem(POS_STORAGE_KEY, JSON.stringify({ x: Math.round(pos.x), y: Math.round(pos.y) }));
    } catch (_) {}
  }

  function defaultPos(size) {
    return {
      x: Math.max(0, window.innerWidth - size - 64),
      y: Math.max(HEADER_SAFE_TOP, window.innerHeight - size - 16)
    };
  }

  function clampPos(pos, size) {
    var maxX = Math.max(0, window.innerWidth - size);
    var maxY = Math.max(0, window.innerHeight - size);
    var minY = Math.min(HEADER_SAFE_TOP, maxY);
    return {
      x: Math.min(Math.max(0, pos.x), maxX),
      y: Math.min(Math.max(minY, pos.y), maxY)
    };
  }

  function applyPosition() {
    if (!overlayRoot) return;
    if (!preferredPos) preferredPos = loadStoredPos() || defaultPos(currentSize);
    clampedPos = clampPos(preferredPos, currentSize);
    overlayRoot.style.left = clampedPos.x + 'px';
    overlayRoot.style.top = clampedPos.y + 'px';
    overlayRoot.style.width = currentSize + 'px';
    overlayRoot.style.height = currentSize + 'px';
  }

  function closePetContextMenu() {
    if (contextMenuEl) {
      contextMenuEl.remove();
      contextMenuEl = null;
    }
  }

  // Capture-phase Escape handler per tinylab-escape-key-capture-phase-requirement:
  // dismisses only the pet context menu before app.js's global Escape shutdown.
  document.addEventListener('keydown', function(e) {
    if (e.key !== 'Escape') return;
    if (!contextMenuEl) return;
    e.preventDefault();
    e.stopImmediatePropagation();
    closePetContextMenu();
  }, true);

  document.addEventListener('click', function(e) {
    if (contextMenuEl && !contextMenuEl.contains(e.target)) {
      closePetContextMenu();
    }
  });

  function openInWindowMenu(clientX, clientY) {
    closePetContextMenu();
    var snap = currentSnapshot || {};
    var menu = document.createElement('div');
    var chatOpen = typeof window.isPetChatModalOpen === 'function' && window.isPetChatModalOpen();
    menu.className = 'pet-context-menu' + (chatOpen ? ' pet-chat-docked-menu' : '');
    menu.setAttribute('role', 'menu');

    var items = [];
    items.push({
      label: chatOpen
        ? (typeof t === 'function' ? t('petCloseChat') : 'Close Assistant Chat')
        : (typeof t === 'function' ? t('petOpenChat') : 'Open Assistant Chat'),
      action: function() {
        if (typeof window.togglePetChatModal === 'function') window.togglePetChatModal();
      }
    });
    if (snap.windowSupported) {
      items.push({
        label: typeof t === 'function' ? t('petPopOutWindow') : 'Pop out to desktop window',
        action: function() {
          apiPatch('/pet/config', { outsideWindow: true }).catch(function() {});
        }
      });
    }
    items.push({
      label: typeof t === 'function' ? t('petWake') : 'Wave / Wake',
      action: function() {
        apiPost('/pet/wake', {}).catch(function() {});
      }
    });
    items.push({
      label: typeof t === 'function' ? t('petSettings') : 'Desktop Pet Settings',
      action: function() {
        if (typeof openPetModal === 'function') openPetModal();
      }
    });
    items.push({
      label: typeof t === 'function' ? t('petHide') : 'Hide Pet',
      danger: true,
      action: function() {
        apiPatch('/pet/config', { visible: false }).catch(function() {});
      }
    });

    items.forEach(function(item) {
      var btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'pet-context-menu-item' + (item.danger ? ' danger' : '');
      btn.textContent = item.label;
      btn.addEventListener('click', function(ev) {
        ev.stopPropagation();
        closePetContextMenu();
        item.action();
      });
      menu.appendChild(btn);
    });

    document.body.appendChild(menu);
    var mw = menu.offsetWidth || 180;
    var mh = menu.offsetHeight || 120;
    var left = Math.min(Math.max(8, clientX), window.innerWidth - mw - 8);
    var top = Math.min(Math.max(8, clientY), window.innerHeight - mh - 8);
    menu.style.left = left + 'px';
    menu.style.top = top + 'px';
    contextMenuEl = menu;
  }

  function ensureOverlayDOM() {
    if (overlayRoot) return;
    var Pet = window.TinyLabPet;
    if (!Pet) return;

    overlayRoot = document.createElement('div');
    overlayRoot.id = 'tinylab-pet-overlay';
    overlayRoot.className = 'pet-overlay-root';
    overlayRoot.setAttribute('aria-hidden', 'true');

    var inner = document.createElement('div');
    inner.className = 'pet-overlay-inner';

    charWrap = document.createElement('div');
    charWrap.className = 'pet-overlay-char';
    inner.appendChild(charWrap);
    overlayRoot.appendChild(inner);
    document.body.appendChild(overlayRoot);

    renderer = Pet.createPetRenderer(charWrap, { steppedBob: false });
    pointerCtrl = Pet.createPetPointerController(charWrap, {
      getPosition: function() { return clampedPos; },
      pointOf: Pet.clientPoint,
      moveTo: function(next) {
        preferredPos = clampPos(next, currentSize);
        applyPosition();
      },
      onStateChange: function(st) {
        if (renderer) renderer.update(st);
      },
      onDragEnd: function() {
        dockedCorner = null;
        if (preferredPos) saveStoredPos(preferredPos);
      },
      onClick: function() {
        var base = currentSnapshot ? currentSnapshot.baseAnimation : 'idle';
        if (base === 'review' || base === 'failed') {
          apiPost('/pet/ack', {}).catch(function() {});
        } else {
          apiPost('/pet/wake', {}).catch(function() {});
        }
      },
      onDoubleClick: function() {
        if (typeof window.togglePetChatModal === 'function') {
          window.togglePetChatModal();
        }
      }
    });

    charWrap.addEventListener('contextmenu', function(e) {
      e.preventDefault();
      openInWindowMenu(e.clientX, e.clientY);
    });

    window.addEventListener('resize', function() {
      if (dockedCorner && typeof window.isPetChatModalOpen === 'function' && window.isPetChatModalOpen()) {
        alignPetToDockedCorner(dockedCorner);
        return;
      }
      applyPosition();
    });
  }

  function cornerToRng(corner) {
    var map = { 'top-left': 0.1, 'top-right': 0.35, 'bottom-left': 0.6, 'bottom-right': 0.85 };
    return typeof map[corner] === 'number' ? map[corner] : Math.random();
  }

  function alignPetToDockedCorner(corner) {
    if (!overlayRoot || !window.TinyLabPet || typeof window.getPetChatDialogRect !== 'function') return;
    var dlgRect = window.getPetChatDialogRect();
    if (!dlgRect || dlgRect.width <= 0 || dlgRect.height <= 0) return;
    var bounds = { left: 0, top: HEADER_SAFE_TOP, width: window.innerWidth, height: Math.max(100, window.innerHeight - HEADER_SAFE_TOP) };
    var target = window.TinyLabPet.pickPetChatCornerPosition(
      dlgRect,
      currentSize,
      bounds,
      corner ? function() { return cornerToRng(corner); } : Math.random
    );
    dockedCorner = target.corner;
    preferredPos = { x: target.x, y: target.y };
    applyPosition();
    saveStoredPos(preferredPos);
  }

  function dockPetToChatDialog() {
    if (!overlayRoot || !window.TinyLabPet) return;
    overlayRoot.classList.add('pet-chat-docked');
    var runDock = function() {
      alignPetToDockedCorner(null);
    };
    if (typeof requestAnimationFrame === 'function') {
      requestAnimationFrame(runDock);
    } else {
      runDock();
    }
  }

  function undockPetFromChatDialog() {
    dockedCorner = null;
    if (overlayRoot) overlayRoot.classList.remove('pet-chat-docked');
  }

  function destroyOverlayDOM() {
    closePetContextMenu();
    if (pointerCtrl) { pointerCtrl.destroy(); pointerCtrl = null; }
    if (renderer) { renderer.destroy(); renderer = null; }
    if (overlayRoot) { overlayRoot.remove(); overlayRoot = null; }
    charWrap = null;
    activeModelKey = '';
  }

  function shouldShowInWindow(snap) {
    if (!snap || !snap.config) return false;
    var cfg = snap.config;
    var vis = cfg.visible !== false;
    if (!cfg.enabled || !vis) return false;
    if (cfg.outsideWindow && snap.windowSupported) return false;
    return true;
  }

  function syncSettingsUI(snap) {
    if (!snap || !snap.config) return;
    if (window.__settings) {
      window.__settings.pet = Object.assign({}, snap.config);
    }
    var toggle = document.getElementById('pet-enabled-toggle');
    if (toggle && toggle.checked !== !!snap.config.enabled) {
      toggle.checked = !!snap.config.enabled;
    }
    if (typeof window.__petModalOnSnapshot === 'function') {
      try { window.__petModalOnSnapshot(snap); } catch (_) {}
    }
    if (typeof window.__petChatOnConfigUpdate === 'function') {
      try { window.__petChatOnConfigUpdate(snap.config); } catch (_) {}
    }
  }

  function applySnapshot(snap) {
    if (!snap) return;
    currentSnapshot = snap;
    window.__petStateSnapshot = snap;
    syncSettingsUI(snap);

    var Pet = window.TinyLabPet;
    if (!Pet) return;

    if (!shouldShowInWindow(snap)) {
      if (overlayRoot) overlayRoot.style.display = 'none';
      if (renderer) renderer.update({ resolved: null });
      activeModelKey = '';
      disconnectPetSSE();
      return;
    }

    ensureOverlayDOM();
    if (!overlayRoot) return;
    overlayRoot.style.display = '';
    if (!hubUnsub && !eventSource && !reconnectTimer) {
      connectPetSSE();
    }

    var cfg = snap.config || {};
    currentSize = Math.min(Pet.PET_SIZE_MAX, Math.max(Pet.PET_SIZE_MIN, cfg.size || Pet.PET_SIZE_DEFAULT));
    applyPosition();

    // P1-4: 晚挂载或重新显示时若对话 Modal 已打开且未处于 docked 状态，立即提权并停靠至随机一角
    if (typeof window.isPetChatModalOpen === 'function' && window.isPetChatModalOpen() && !overlayRoot.classList.contains('pet-chat-docked')) {
      dockPetToChatDialog();
    }

    var model = Pet.resolvePetModel(snap, '');
    var mKey = model.id + '|' + model.url + '|' + (model.sprite ? 's' : 'i');

    renderer.update({
      size: currentSize,
      baseAnimation: snap.baseAnimation || 'idle'
    });

    if (mKey !== activeModelKey) {
      activeModelKey = mKey;
      var myGen = ++loadGen;
      Pet.resolveRenderablePet(model).then(function(resolved) {
        if (myGen !== loadGen) return;
        if (renderer) renderer.update({ resolved: resolved, size: currentSize });
      }).catch(function() {});
    }
  }

  function refreshPetState() {
    if (typeof apiGet !== 'function') return Promise.resolve(null);
    return apiGet('/pet/state').then(function(data) {
      if (data && !data.error) applySnapshot(data);
      return data;
    }).catch(function() { return null; });
  }

  var hubUnsub = null;

  function disconnectPetSSE() {
    if (hubUnsub) {
      try { hubUnsub(); } catch (_) {}
      hubUnsub = null;
    }
    if (eventSource) {
      try { eventSource.close(); } catch (_) {}
      eventSource = null;
    }
    if (reconnectTimer) {
      clearTimeout(reconnectTimer);
      reconnectTimer = null;
    }
  }

  function connectPetSSE() {
    disconnectPetSSE();
    if (typeof window !== 'undefined' && window.TinyLabSSEHub && typeof window.TinyLabSSEHub.subscribe === 'function') {
      hubUnsub = window.TinyLabSSEHub.subscribe('pet', {
        onEvent: function(evName, dataStr) {
          if (evName !== 'state') return;
          try {
            var snap = JSON.parse(dataStr);
            applySnapshot(snap);
          } catch (_) {}
        }
      });
      return;
    }
    if (typeof EventSource === 'undefined') return;
    eventSource = new EventSource('/api/pet/events');
    eventSource.addEventListener('state', function(e) {
      try {
        var snap = JSON.parse(e.data);
        applySnapshot(snap);
      } catch (_) {}
    });
    eventSource.onerror = function() {
      if (eventSource) {
        try { eventSource.close(); } catch (_) {}
        eventSource = null;
      }
      if (!reconnectTimer) {
        reconnectTimer = setTimeout(function() {
          reconnectTimer = null;
          if (!currentSnapshot || shouldShowInWindow(currentSnapshot)) {
            connectPetSSE();
          }
        }, 3000);
      }
    };
  }

  function initPetOverlay() {
    if (initialized) return;
    initialized = true;
    if (window.PetChat && typeof window.PetChat.on === 'function') {
      window.PetChat.on('open', dockPetToChatDialog);
      window.PetChat.on('close', undockPetFromChatDialog);
    }
    // P0: 先拉取 /pet/state，仅在窗口内浮层需要展示时建立 /api/pet/events 长连接
    refreshPetState();
  }

  function handleUnload() {
    disconnectPetSSE();
    destroyOverlayDOM();
  }

  window.addEventListener('beforeunload', handleUnload);
  window.addEventListener('pagehide', handleUnload);

  window.initPetOverlay = initPetOverlay;
  window.refreshPetState = refreshPetState;
  window.__petApplySnapshot = applySnapshot;
})();
