// ===================== Standalone Transparent Pet Window =====================
// Drives the ultra-minimal /pet-window.html loaded inside Windows WebView2:
//   - Connects to /api/pet/state + /api/pet/events (using window.__petToken).
//   - Measures tight sprite bounds via ResizeObserver + img load and calls
//     window.__petHost.fit(w, h) so the native window hugs the character.
//   - Captures grab offset on pointerdown and drives cross-DPI native drag via
//     window.__petHost.drag(x, y) / endDrag().
//   - Uses steppedBob=true (`steps(4)`) for power-saving always-on-top bobbing.
'use strict';

(function() {
  var Pet = window.TinyLabPet;
  if (!Pet) return;

  var frameEl = document.getElementById('pet-win-frame');
  var charEl = document.getElementById('pet-win-char');
  if (!frameEl || !charEl) return;

  var token = typeof window.__petToken === 'string' ? window.__petToken : '';
  var host = window.__petHost || null;

  var currentSnapshot = null;
  var currentSize = Pet.PET_SIZE_DEFAULT;
  var activeModelKey = '';
  var loadGen = 0;
  var grabbed = { x: 0, y: 0 };
  var draggingNow = false;

  var renderer = Pet.createPetRenderer(charEl, { steppedBob: true });
  var lastFitW = 0;
  var lastFitH = 0;
  var fitRafId = 0;

  function fitWindow() {
    if (!host || typeof host.fit !== 'function') return;
    var img = frameEl.querySelector('img');
    if (img && !img.complete) return;
    var rect = frameEl.getBoundingClientRect();
    var w = Math.min(currentSize, Math.ceil(rect.width));
    var h = Math.min(currentSize, Math.ceil(rect.height));
    if (w > 0 && h > 0 && (w !== lastFitW || h !== lastFitH)) {
      lastFitW = w;
      lastFitH = h;
      host.fit(w, h);
    }
  }

  // 隐藏窗口首显阶段 rAF 可能被挂起，先同步尝试一次 fit，再由 rAF 做布局后校准
  function scheduleFit() {
    fitWindow();
    if (typeof requestAnimationFrame === 'function' && !fitRafId) {
      fitRafId = requestAnimationFrame(function() {
        fitRafId = 0;
        fitWindow();
      });
    }
  }

  if (typeof ResizeObserver !== 'undefined') {
    var ro = new ResizeObserver(fitWindow);
    ro.observe(frameEl);
  }
  frameEl.addEventListener('load', fitWindow, true);

  frameEl.addEventListener('pointerdown', function(e) {
    if (e.button === 0 && !draggingNow) {
      grabbed = { x: Math.round(e.clientX), y: Math.round(e.clientY) };
    }
  }, true);

  frameEl.addEventListener('contextmenu', function(e) {
    e.preventDefault();
    if (host && typeof host.openMenu === 'function') {
      host.openMenu();
    }
  });

  Pet.createPetPointerController(charEl, {
    getPosition: function() { return { x: 0, y: 0 }; },
    pointOf: Pet.screenPoint,
    moveTo: function() {
      if (host && typeof host.drag === 'function') {
        host.drag(grabbed.x, grabbed.y);
      }
    },
    onStateChange: function(st) {
      draggingNow = !!st.dragging;
      renderer.update(st);
    },
    onDragEnd: function() {
      if (host && typeof host.endDrag === 'function') {
        host.endDrag();
      }
    },
    onClick: function() {
      if (!host) return;
      var base = currentSnapshot ? currentSnapshot.baseAnimation : 'idle';
      if ((base === 'review' || base === 'failed') && typeof host.ack === 'function') {
        host.ack();
      } else if (typeof host.wake === 'function') {
        host.wake();
      }
    },
    onDoubleClick: function() {
      if (host && typeof host.toggleChat === 'function') {
        host.toggleChat();
      }
    }
  });

  function applySnapshot(snap) {
    if (!snap) return;
    currentSnapshot = snap;
    var cfg = snap.config || {};
    currentSize = Math.min(Pet.PET_SIZE_MAX, Math.max(Pet.PET_SIZE_MIN, cfg.size || Pet.PET_SIZE_DEFAULT));

    var model = Pet.resolvePetModel(snap, token);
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
        renderer.update({ resolved: resolved, size: currentSize });
        scheduleFit();
      }).catch(function() {});
    } else {
      scheduleFit();
    }
  }

  function withToken(path) {
    if (!token) return path;
    return path + (path.indexOf('?') >= 0 ? '&' : '?') + 'petToken=' + encodeURIComponent(token);
  }

  function fetchInitial() {
    fetch(withToken('/api/pet/state'))
      .then(function(r) { return r.ok ? r.json() : null; })
      .then(function(data) { if (data) applySnapshot(data); })
      .catch(function() {});
  }

  var es = null;
  var reconnectTimer = null;

  function disconnectSSE() {
    if (reconnectTimer) {
      clearTimeout(reconnectTimer);
      reconnectTimer = null;
    }
    if (es) {
      try { es.close(); } catch (_) {}
      es = null;
    }
  }

  function connectSSE() {
    disconnectSSE();
    es = new EventSource(withToken('/api/pet/events'));
    es.addEventListener('state', function(e) {
      try {
        var snap = JSON.parse(e.data);
        applySnapshot(snap);
      } catch (_) {}
    });
    es.onerror = function() {
      if (es) { try { es.close(); } catch (_) {} es = null; }
      if (!reconnectTimer) {
        reconnectTimer = setTimeout(function() {
          reconnectTimer = null;
          connectSSE();
        }, 2000);
      }
    };
  }

  window.addEventListener('beforeunload', disconnectSSE);
  window.addEventListener('pagehide', disconnectSSE);

  fetchInitial();
  connectSSE();
})();
