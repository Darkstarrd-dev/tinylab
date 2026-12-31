// ===================== In-Window Multi-Pet Physics Stage =====================
// Mounts one or more Desktop Pet instances inside TinyLab's web UI on a shared
// pointer-events:none stage (#tinylab-pet-stage). Uses PetKit.ActorWorld for
// ground/free2d anti-overlap physics, PetKit.Runtime SpriteClock + Render2D for
// frame-accurate Canvas 2D rendering, and PetKit.AiBrain for zero-token patrol
// plus token-guarded autonomous social dialogue & bounded memory compaction.
'use strict';

(function() {
  var POSITIONS_STORAGE_KEY = 'tinylab-pet-overlay-positions-v1';
  var LEGACY_POS_STORAGE_KEY = 'tinylab-pet-overlay-pos';
  var HEADER_SAFE_TOP = 64;
  var GROUND_SAFE_BOTTOM = 8;
  var AUTONOMOUS_TICK_MS = 10000;
  var POSITION_SAVE_DEBOUNCE_MS = 320;
  var BUBBLE_DEFAULT_MS = 3500;
  var MAX_DPR = 2;

  var stageRoot = null;
  var entries = new Map(); // instanceId -> ActorEntry
  var world = null;
  var socialBehavior = null;
  var llmAdapter = null;
  var memoryStoreAdapter = null;
  var memoryManager = null;
  var orchestrator = null;
  var contextMenuEl = null;

  var currentSnapshot = null;
  var currentStageMode = 'ground';
  var rafId = 0;
  var lastFrameMs = 0;
  var animClockSec = 0;
  var autonomousTimer = null;
  var initialized = false;
  var listenersBound = false;

  var hubUnsub = null;
  var eventSource = null;
  var reconnectTimer = null;

  // 共享图片资源缓存（url -> { img, loaded, failed }）
  var imageCache = new Map();
  var cachedPositions = null;
  var posPatchTimers = new Map();

  function tr(key, fallback, args) {
    var val = '';
    if (typeof t === 'function') {
      val = args ? t(key, args) : t(key);
    }
    if (!val || val === key) val = fallback || key;
    if (Array.isArray(args)) {
      args.forEach(function(a, i) {
        val = val.replace('{' + i + '}', String(a == null ? '' : a));
      });
    }
    return val;
  }

  function isDocHidden() {
    return typeof document !== 'undefined' && (document.hidden === true || document.visibilityState === 'hidden');
  }

  function nowMs() {
    return (typeof performance !== 'undefined' && typeof performance.now === 'function')
      ? performance.now()
      : Date.now();
  }

  function viewportDims() {
    var vw = (typeof window !== 'undefined' && typeof window.innerWidth === 'number' && window.innerWidth > 0) ? window.innerWidth : 1280;
    var vh = (typeof window !== 'undefined' && typeof window.innerHeight === 'number' && window.innerHeight > 0) ? window.innerHeight : 720;
    return { vw: vw, vh: vh };
  }

  function groundLineY(vh) {
    return Math.max(HEADER_SAFE_TOP + 60, vh - GROUND_SAFE_BOTTOM);
  }

  function getDpr() {
    var dpr = (typeof window !== 'undefined' && typeof window.devicePixelRatio === 'number') ? window.devicePixelRatio : 1;
    return Math.max(1, Math.min(MAX_DPR, dpr || 1));
  }

  function loadStoredPositions() {
    if (cachedPositions) return cachedPositions;
    cachedPositions = {};
    try {
      var raw = localStorage.getItem(POSITIONS_STORAGE_KEY);
      if (raw) {
        var parsed = JSON.parse(raw);
        if (parsed && typeof parsed === 'object') cachedPositions = parsed;
      } else {
        var legacyRaw = localStorage.getItem(LEGACY_POS_STORAGE_KEY);
        if (legacyRaw) {
          var legacy = JSON.parse(legacyRaw);
          if (legacy && typeof legacy.x === 'number' && typeof legacy.y === 'number') {
            cachedPositions['default'] = { x: legacy.x, y: legacy.y };
          }
        }
      }
    } catch (_) {}
    return cachedPositions;
  }

  function saveStoredPosition(id, pos) {
    var map = loadStoredPositions();
    map[id] = { x: Math.round(pos.x), y: Math.round(pos.y) };
    try {
      localStorage.setItem(POSITIONS_STORAGE_KEY, JSON.stringify(map));
    } catch (_) {}
  }

  function schedulePersistPosition(id, pos) {
    saveStoredPosition(id, pos);
    if (typeof apiPatch !== 'function') return;
    if (posPatchTimers.has(id)) {
      clearTimeout(posPatchTimers.get(id));
    }
    var timer = setTimeout(function() {
      posPatchTimers.delete(id);
      if (!entries.has(id)) return;
      apiPatch('/pet/instances/' + encodeURIComponent(id), {
        position: { x: Math.round(pos.x), y: Math.round(pos.y) }
      }).catch(function() {});
    }, POSITION_SAVE_DEBOUNCE_MS);
    posPatchTimers.set(id, timer);
  }

  var DEFAULT_BUILTIN_ID = 'builtin-neko-ojousama';
  var DEFAULT_BUILTIN_URL = '/api/pet/assets/builtin-neko-ojousama/spritesheet.webp';

  function getActiveInstances(snap) {
    if (!snap || !snap.config) return [];
    var cfg = snap.config;
    var list = Array.isArray(cfg.instances) ? cfg.instances : [];
    if (list.length === 0) {
      return [{
        id: 'default',
        petId: cfg.petId || DEFAULT_BUILTIN_ID,
        name: '',
        enabled: true,
        isPrimary: true,
        size: cfg.size || 180,
        model: cfg.model || '',
        personaPrompt: '',
        traits: null,
        webSearchEnabled: false,
        harnessEnabled: true,
        combatArchetype: ''
      }];
    }
    return list.filter(function(inst) {
      return inst && inst.id && inst.enabled !== false;
    });
  }

  function shouldShowInWindow(snap) {
    if (!snap || !snap.config) return false;
    if (!snap.config.enabled || snap.config.visible === false) return false;
    return getActiveInstances(snap).length > 0;
  }

  function getInstanceRuntimeState(snap, inst) {
    var map = snap && snap.instanceStates;
    if (map && map[inst.id]) return map[inst.id];
    if (inst.isPrimary || inst.id === 'default') {
      return {
        baseAnimation: (snap && snap.baseAnimation) || 'idle',
        activeRuns: (snap && snap.activeRuns) || 0,
        pendingApprovals: (snap && snap.pendingApprovals) || 0,
        unreviewed: !!(snap && snap.unreviewed)
      };
    }
    return { baseAnimation: 'idle', activeRuns: 0, pendingApprovals: 0, unreviewed: false };
  }

  function resolvePetModelForInstance(snap, inst) {
    var Pet = window.TinyLabPet;
    if (!Pet || typeof Pet.resolvePetModel !== 'function') {
      return { id: inst.petId || DEFAULT_BUILTIN_ID, label: 'Neko Ojousama', url: DEFAULT_BUILTIN_URL, mimeType: 'image/webp', kind: 'bundle', isBuiltin: true, sprite: null, sheetUrls: null };
    }
    var fakeSnap = {
      config: Object.assign({}, (snap && snap.config) || {}, { petId: inst.petId || DEFAULT_BUILTIN_ID }),
      builtinPets: snap && snap.builtinPets
    };
    return Pet.resolvePetModel(fakeSnap);
  }

  function displayNameFor(inst, model) {
    var n = inst && typeof inst.name === 'string' ? inst.name.trim() : '';
    if (n) return n;
    return (model && model.label) || inst.id || 'Pet';
  }

  function defaultTopLeft(size, index, total) {
    var vp = viewportDims();
    var step = Math.min(size + 28, Math.max(96, Math.round((vp.vw - 120) / Math.max(2, total + 1))));
    var x = Math.max(16, vp.vw - size - 64 - index * step);
    var y = Math.max(HEADER_SAFE_TOP, groundLineY(vp.vh) - size);
    return { x: x, y: y };
  }

  function clampTopLeft(pos, size) {
    var vp = viewportDims();
    var maxX = Math.max(0, vp.vw - size);
    var maxY = Math.max(HEADER_SAFE_TOP, groundLineY(vp.vh) - size);
    var px = (pos && typeof pos.x === 'number' && isFinite(pos.x)) ? pos.x : 0;
    var py = (pos && typeof pos.y === 'number' && isFinite(pos.y)) ? pos.y : maxY;
    return {
      x: Math.min(Math.max(0, px), maxX),
      y: Math.min(Math.max(HEADER_SAFE_TOP, py), maxY)
    };
  }

  function buildWorldBounds(mode) {
    var vp = viewportDims();
    var maxSize = 0;
    entries.forEach(function(e) { if (e.size > maxSize) maxSize = e.size; });
    if (maxSize <= 0) maxSize = 180;
    // 对齐视觉盒边距与 ActorWorld 碰撞半宽/纵深半宽，消除贴边约 0.2*size 的物理死区
    var insetX = Math.round(maxSize * 0.20);
    var maxX = Math.max(insetX + maxSize, vp.vw - insetX);
    if (mode === 'free2d') {
      var minZ = Math.min(vp.vh - GROUND_SAFE_BOTTOM, HEADER_SAFE_TOP + Math.round(maxSize * 0.75));
      var maxZ = Math.max(minZ, vp.vh - GROUND_SAFE_BOTTOM + Math.round(maxSize * 0.25));
      return {
        minX: insetX,
        maxX: maxX,
        minY: 0,
        maxY: Math.max(maxSize, vp.vh),
        minZ: minZ,
        maxZ: maxZ
      };
    }
    return {
      minX: insetX,
      maxX: maxX,
      minY: 0,
      maxY: Math.max(maxSize, groundLineY(vp.vh) - HEADER_SAFE_TOP),
      minZ: 0,
      maxZ: 0
    };
  }

  function topLeftToActorCoords(pos, size, mode) {
    var vp = viewportDims();
    var clamped = clampTopLeft(pos, size);
    var gY = groundLineY(vp.vh);
    return {
      x: clamped.x + size / 2,
      y: mode === 'free2d' ? 0 : Math.max(0, gY - (clamped.y + size)),
      z: mode === 'free2d' ? Math.max(HEADER_SAFE_TOP + size, clamped.y + size) : 0
    };
  }

  function actorToTopLeft(actor, size, mode) {
    var vp = viewportDims();
    var gY = groundLineY(vp.vh);
    var left = actor.x - size / 2;
    var top = mode === 'free2d'
      ? (actor.z - size)
      : (gY - actor.y - size);
    return clampTopLeft({ x: left, y: top }, size);
  }

  function ensureImageCached(url) {
    if (!url) return null;
    if (imageCache.has(url)) return imageCache.get(url);
    var rec = { img: null, loaded: false, failed: false };
    if (typeof Image === 'function') {
      var img = new Image();
      img.onload = function() {
        rec.loaded = true;
      };
      img.onerror = function() {
        rec.failed = true;
      };
      img.src = url;
      rec.img = img;
    }
    imageCache.set(url, rec);
    return rec;
  }

  function ensureSubsystems() {
    var pk = window.PetKit || {};
    var host = window.TinyLabPetSocialHost || null;
    if (!world && pk.ActorWorld && typeof pk.ActorWorld.createWorld === 'function') {
      world = pk.ActorWorld.createWorld({
        mode: currentStageMode,
        bounds: buildWorldBounds(currentStageMode),
        solverIterations: 5,
        onCollision: function(a, b, info) {
          if (socialBehavior && typeof socialBehavior.notifyCollision === 'function') {
            socialBehavior.notifyCollision(a, b, info);
          }
          // 拖动某宠撞向伙伴时给予自然弹开速度，防止紧贴重叠
          var nx = (info && typeof info.nx === 'number') ? info.nx : 1;
          var nz = (info && typeof info.nz === 'number') ? info.nz : 0;
          if (a.pinned && !b.pinned) {
            b.vx = nx * 180;
            if (currentStageMode === 'free2d') b.vz = nz * 180;
          } else if (b.pinned && !a.pinned) {
            a.vx = -nx * 180;
            if (currentStageMode === 'free2d') a.vz = -nz * 180;
          }
        }
      });
    }
    if (!socialBehavior && pk.AiBrain && typeof pk.AiBrain.createSocialBehavior === 'function') {
      socialBehavior = pk.AiBrain.createSocialBehavior({
        getBounds: function() { return world ? world.getBounds() : buildWorldBounds(currentStageMode); },
        getMode: function() { return currentStageMode; },
        onEncounter: function(actorA, actorB) {
          var cfg = (currentSnapshot && currentSnapshot.config && currentSnapshot.config.social) || {};
          if (cfg.autonomousEnabled === true && orchestrator && !isDocHidden()) {
            orchestrator.tick([actorA.id, actorB.id]).catch(function() {});
          }
        }
      });
    }
    if (!llmAdapter && host && typeof host.createTinyLabLLMAdapter === 'function') {
      llmAdapter = host.createTinyLabLLMAdapter();
    }
    if (!memoryStoreAdapter && host && typeof host.createTinyLabMemoryStoreAdapter === 'function') {
      memoryStoreAdapter = host.createTinyLabMemoryStoreAdapter();
    }
    if (!memoryManager && pk.AiBrain && typeof pk.AiBrain.createMemoryManager === 'function' && memoryStoreAdapter) {
      memoryManager = pk.AiBrain.createMemoryManager(memoryStoreAdapter, llmAdapter, {
        compactAt: ((currentSnapshot && currentSnapshot.config && currentSnapshot.config.social && currentSnapshot.config.social.memoryCompactAt) || 12),
        onCompacted: function(instanceId) {
          refreshEntryMemory(instanceId);
        }
      });
    }
    if (!orchestrator && pk.AiBrain && typeof pk.AiBrain.createSocialOrchestrator === 'function') {
      orchestrator = pk.AiBrain.createSocialOrchestrator({
        getConfig: function() {
          return (currentSnapshot && currentSnapshot.config && currentSnapshot.config.social) || { autonomousEnabled: false };
        },
        getActivePets: buildOrchestratorPetList,
        isVisible: function() {
          return !isDocHidden() && shouldShowInWindow(currentSnapshot);
        },
        memoryManager: memoryManager,
        llmAdapter: llmAdapter,
        bubbleDurationMs: BUBBLE_DEFAULT_MS,
        onBubble: function(instanceId, payload) {
          showBubble(instanceId, payload);
        },
        onDialogueStateChange: function(pairIds, active) {
          if (socialBehavior && typeof socialBehavior.setTalking === 'function') {
            socialBehavior.setTalking(pairIds, active);
          }
          if (Array.isArray(pairIds)) {
            pairIds.forEach(function(id) {
              var e = entries.get(id);
              if (e && e.node && e.node.classList) {
                e.node.classList.toggle('is-talking', !!active);
              }
              if (!active) refreshEntryMemory(id);
            });
          }
        }
      });
    }
  }

  function buildOrchestratorPetList() {
    var list = [];
    entries.forEach(function(e) {
      var rt = getInstanceRuntimeState(currentSnapshot, e.inst);
      list.push({
        id: e.id,
        name: e.displayName,
        enabled: e.inst.enabled !== false,
        model: (e.inst.model || '').trim(),
        personaPrompt: e.inst.personaPrompt || '',
        traits: e.inst.traits || null,
        busy: (rt.activeRuns > 0 || rt.pendingApprovals > 0 || rt.baseAnimation === 'waiting' || rt.baseAnimation === 'running'),
        dragging: !!(e.pointerState && e.pointerState.dragging)
      });
    });
    return list;
  }

  function refreshEntryMemory(instanceId) {
    if (!memoryManager || !entries.has(instanceId)) return;
    memoryManager.get(instanceId).then(function(mem) {
      var e = entries.get(instanceId);
      if (e) e.memory = mem;
    }).catch(function() {});
  }

  function ensureStageDOM() {
    if (stageRoot || typeof document === 'undefined' || !document.body) return;
    stageRoot = document.createElement('div');
    stageRoot.id = 'tinylab-pet-stage';
    stageRoot.className = 'tinylab-pet-stage';
    stageRoot.setAttribute('aria-hidden', 'true');
    document.body.appendChild(stageRoot);
  }

  function closePetContextMenu() {
    if (contextMenuEl) {
      try { contextMenuEl.remove(); } catch (_) {}
      contextMenuEl = null;
    }
  }

  function openPetDialogue(instanceId) {
    if (window.PetChat && typeof window.PetChat.openForPet === 'function') {
      window.PetChat.openForPet(instanceId);
    } else if (typeof window.openPetChatModal === 'function') {
      window.openPetChatModal(instanceId);
    }
  }

  function togglePetDialogue(instanceId) {
    if (window.PetChat && typeof window.PetChat.toggleForPet === 'function') {
      window.PetChat.toggleForPet(instanceId);
    } else if (typeof window.togglePetChatModal === 'function') {
      window.togglePetChatModal(instanceId);
    }
  }

  function isDialogueOpenFor(instanceId) {
    if (window.PetChat && typeof window.PetChat.isPetChatModalOpen === 'function') {
      return !!window.PetChat.isPetChatModalOpen(instanceId);
    }
    if (typeof window.isPetChatModalOpen === 'function') {
      return !!window.isPetChatModalOpen(instanceId);
    }
    return false;
  }

  function showBubble(instanceId, payload) {
    var entry = entries.get(instanceId);
    if (!entry || !entry.bubbleEl) return;
    payload = payload || {};
    var text = String(payload.text || '').trim();
    if (!text) return;
    // 严格防 XSS：LLM 生成气泡文本只使用 textContent
    entry.bubbleEl.textContent = text;
    entry.bubbleEl.dataset.emotion = payload.emotion || 'talk';
    entry.bubbleEl.classList.add('is-visible');
    if (entry.bubbleTimer) clearTimeout(entry.bubbleTimer);
    var dur = (typeof payload.durationMs === 'number' && payload.durationMs >= 500) ? payload.durationMs : BUBBLE_DEFAULT_MS;
    entry.bubbleTimer = setTimeout(function() {
      entry.bubbleTimer = null;
      if (entry.bubbleEl) entry.bubbleEl.classList.remove('is-visible');
    }, dur);

    if (payload.emotion === 'happy' || payload.emotion === 'shy' || payload.emotion === 'angry') {
      entry.tempEmotionAnim = payload.emotion;
      entry.tempEmotionUntil = nowMs() + dur;
    }
  }

  function pickNearestPeerEntry(sourceId) {
    var src = entries.get(sourceId);
    if (!src || !world) return null;
    var srcActor = world.getActor(sourceId);
    if (!srcActor) return null;
    var best = null;
    var bestDist = Infinity;
    entries.forEach(function(other, oid) {
      if (oid === sourceId) return;
      var oa = world.getActor(oid);
      if (!oa) return;
      var dist = Math.hypot(oa.x - srcActor.x, currentStageMode === 'free2d' ? (oa.z - srcActor.z) : 0);
      if (dist < bestDist) {
        bestDist = dist;
        best = other;
      }
    });
    return best;
  }

  function buildPetDTO(entry) {
    var rt = getInstanceRuntimeState(currentSnapshot, entry.inst);
    return {
      id: entry.id,
      name: entry.displayName,
      enabled: entry.inst.enabled !== false,
      model: (entry.inst.model || '').trim(),
      personaPrompt: entry.inst.personaPrompt || '',
      traits: entry.inst.traits || null,
      busy: (rt.activeRuns > 0 || rt.pendingApprovals > 0),
      dragging: !!(entry.pointerState && entry.pointerState.dragging)
    };
  }

  function triggerManualConversation(idA, idB) {
    ensureSubsystems();
    if (!orchestrator) {
      if (typeof toast === 'function') toast(tr('petSocialUnavailable', 'Social engine unavailable'), 'error');
      return Promise.resolve({ ok: false, reason: 'unavailable' });
    }
    var entryA = entries.get(idA);
    var entryB = idB ? entries.get(idB) : pickNearestPeerEntry(idA);
    if (!entryA || !entryB) {
      if (typeof toast === 'function') toast(tr('petSocialNeedTwo', 'Need at least two active pets to chat'), 'info');
      return Promise.resolve({ ok: false, reason: 'need_two' });
    }
    return orchestrator.runConversation(buildPetDTO(entryA), buildPetDTO(entryB), { manual: true }).then(function(res) {
      if (!res || !res.ok) {
        if (res && res.reason === 'missing_model') {
          if (typeof toast === 'function') toast(tr('petSocialMissingModel', 'Configure a model for both pets before chatting'), 'error');
        } else if (res && res.reason === 'busy') {
          if (typeof toast === 'function') toast(tr('petSocialBusy', 'Pets are already chatting'), 'info');
        } else if (res && res.reason !== 'aborted') {
          if (typeof toast === 'function') toast(tr('failed', [(res && (res.error || res.reason)) || 'social error']), 'error');
        }
      }
      return res;
    });
  }

  function openInWindowMenu(instanceId, clientX, clientY) {
    closePetContextMenu();
    var entry = entries.get(instanceId);
    if (!entry) return;

    var menu = document.createElement('div');
    var chatOpen = isDialogueOpenFor(instanceId);
    menu.className = 'pet-context-menu' + (chatOpen ? ' pet-chat-docked-menu' : '');
    menu.setAttribute('role', 'menu');

    var items = [];
    items.push({
      label: chatOpen
        ? tr('petCloseChatNamed', 'Close "{0}" Chat', [entry.displayName])
        : tr('petOpenChatNamed', 'Open "{0}" Chat', [entry.displayName]),
      action: function() { togglePetDialogue(instanceId); }
    });

    if (entries.size >= 2) {
      items.push({
        label: tr('petChatWithPeer', 'Chat with Nearby Pet'),
        action: function() { triggerManualConversation(instanceId, null); }
      });
    }

    var nextMode = currentStageMode === 'free2d' ? 'ground' : 'free2d';
    items.push({
      label: nextMode === 'free2d'
        ? tr('petSwitchModeFree2D', 'Switch to Full 2D Roaming')
        : tr('petSwitchModeGround', 'Switch to Ground Patrol'),
      action: function() {
        apiPatch('/pet/config', { stageMode: nextMode }).then(function(res) {
          if (res && !res.error) applySnapshot(res);
        }).catch(function() {});
      }
    });

    items.push({
      label: tr('petWake', 'Wave'),
      action: function() {
        apiPost('/pet/wake', { instanceId: instanceId }).catch(function() {});
      }
    });

    items.push({
      label: tr('petSettings', 'Desktop Pet Settings'),
      action: function() {
        if (typeof openPetModal === 'function') openPetModal({ selectInstanceId: instanceId });
      }
    });

    items.push({
      label: tr('petHideThis', 'Hide This Pet'),
      danger: true,
      action: function() {
        apiPatch('/pet/instances/' + encodeURIComponent(instanceId), { enabled: false }).then(function(res) {
          if (res && res.state) applySnapshot(res.state);
        }).catch(function() {});
      }
    });

    items.push({
      label: tr('petHideAll', 'Hide All Pets'),
      danger: true,
      action: function() {
        apiPatch('/pet/config', { visible: false }).then(function(res) {
          if (res && !res.error) applySnapshot(res);
        }).catch(function() {});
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
    var vp = viewportDims();
    var mw = menu.offsetWidth || 196;
    var mh = menu.offsetHeight || 160;
    menu.style.left = Math.min(Math.max(8, clientX), vp.vw - mw - 8) + 'px';
    menu.style.top = Math.min(Math.max(8, clientY), vp.vh - mh - 8) + 'px';
    contextMenuEl = menu;
  }

  function resizeEntryCanvas(entry) {
    if (!entry || !entry.canvas) return;
    var dpr = getDpr();
    var px = Math.max(1, Math.round(entry.size * dpr));
    if (entry.canvas.width !== px || entry.canvas.height !== px) {
      entry.canvas.width = px;
      entry.canvas.height = px;
    }
    entry.canvas.style.width = entry.size + 'px';
    entry.canvas.style.height = entry.size + 'px';
    entry.node.style.width = entry.size + 'px';
    entry.node.style.height = entry.size + 'px';
  }

  function syncEntryDOMPosition(entry) {
    if (!entry || !entry.node || !world) return;
    var actor = world.getActor(entry.id);
    if (!actor) return;
    var pos = actorToTopLeft(actor, entry.size, currentStageMode);
    entry.lastScreenPos = pos;
    entry.node.style.left = Math.round(pos.x) + 'px';
    entry.node.style.top = Math.round(pos.y) + 'px';
  }

  function loadEntryAssets(entry, model) {
    var Pet = window.TinyLabPet;
    var pk = window.PetKit || {};
    var myGen = ++entry.loadGen;
    var mKey = model.id + '|' + model.url + '|' + (model.sprite ? 's' : 'i');
    if (entry.modelKey === mKey) return;
    entry.modelKey = mKey;
    entry.sheetImages = {};
    entry.resolved = null;
    entry.profile = null;
    entry.clock = null;

    if (pk.Runtime && typeof pk.Runtime.resolveCharacterProfile === 'function') {
      var manifestLike = model.sprite ? {
        id: model.id,
        displayName: model.label,
        sprite: model.sprite,
        triggers: model.sprite.triggers
      } : {
        id: model.id,
        displayName: model.label
      };
      entry.profile = pk.Runtime.resolveCharacterProfile(manifestLike, {
        id: entry.id,
        name: entry.displayName,
        personaPrompt: entry.inst.personaPrompt,
        traits: entry.inst.traits || undefined,
        combatArchetype: entry.inst.combatArchetype || undefined
      });
      if (model.sprite && typeof pk.Runtime.createSpriteClock === 'function') {
        entry.clock = pk.Runtime.createSpriteClock(entry.profile, { initialAnimation: 'idle' });
      }
    }

    var resolvePromise = (Pet && typeof Pet.resolveRenderablePet === 'function')
      ? Pet.resolveRenderablePet(model)
      : Promise.resolve({ url: model.url, sheetUrls: null, sprite: null, detected: null });

    resolvePromise.then(function(resolved) {
      if (myGen !== entry.loadGen || !entries.has(entry.id)) return;
      entry.resolved = resolved;
      entry.l3FrameIdx = 0;
      entry.l3AccumMs = 0;
      if (resolved && resolved.url) {
        entry.sheetImages['__primary__'] = ensureImageCached(resolved.url);
      }
      if (resolved && resolved.sheetUrls && typeof resolved.sheetUrls === 'object') {
        Object.keys(resolved.sheetUrls).forEach(function(sk) {
          entry.sheetImages[sk] = ensureImageCached(resolved.sheetUrls[sk]);
        });
      }
      drawEntry(entry, 0);
    }).catch(function() {});
  }

  function createActorEntry(inst, index, total) {
    var Pet = window.TinyLabPet;
    var size = Math.min(360, Math.max(60, inst.size || 180));
    var model = resolvePetModelForInstance(currentSnapshot, inst);
    var displayName = displayNameFor(inst, model);

    var node = document.createElement('div');
    node.className = 'pet-actor-node';
    node.dataset.instanceId = inst.id;

    var bubbleEl = document.createElement('div');
    bubbleEl.className = 'pet-actor-bubble';
    bubbleEl.setAttribute('role', 'status');
    bubbleEl.addEventListener('click', function(ev) {
      ev.stopPropagation();
      openPetDialogue(inst.id);
    });

    var nameEl = document.createElement('div');
    nameEl.className = 'pet-actor-name';
    nameEl.textContent = displayName;

    var canvas = document.createElement('canvas');
    canvas.className = 'pet-actor-canvas';

    node.appendChild(bubbleEl);
    node.appendChild(nameEl);
    node.appendChild(canvas);
    stageRoot.appendChild(node);

    var stored = loadStoredPositions()[inst.id];
    var initialTopLeft = (inst.position && typeof inst.position.x === 'number' && typeof inst.position.y === 'number')
      ? clampTopLeft(inst.position, size)
      : (stored ? clampTopLeft(stored, size) : defaultTopLeft(size, index, total));

    var entry = {
      id: inst.id,
      inst: Object.assign({}, inst),
      size: size,
      model: model,
      modelKey: '',
      displayName: displayName,
      node: node,
      canvas: canvas,
      ctx: (typeof canvas.getContext === 'function') ? canvas.getContext('2d') : null,
      bubbleEl: bubbleEl,
      nameEl: nameEl,
      bubbleTimer: null,
      tempEmotionAnim: '',
      tempEmotionUntil: 0,
      resolved: null,
      sheetImages: {},
      profile: null,
      clock: null,
      l3FrameIdx: 0,
      l3AccumMs: 0,
      pointerState: { dragging: false, dragAnimation: null, hovering: false },
      pointerCtrl: null,
      dockedCorner: null,
      loadGen: 0,
      lastScreenPos: initialTopLeft,
      memory: null
    };

    resizeEntryCanvas(entry);

    if (world) {
      var wc = topLeftToActorCoords(initialTopLeft, size, currentStageMode);
      world.addActor({
        id: inst.id,
        x: wc.x,
        y: wc.y,
        z: wc.z,
        halfW: Math.round(size * 0.30),
        zHalf: Math.round(size * 0.25),
        height: Math.round(size * 0.85),
        radius: Math.round(size * 0.30),
        mass: Math.max(0.6, size / 180),
        solid: true,
        pinned: false
      });
    }

    if (Pet && typeof Pet.createPetPointerController === 'function') {
      entry.pointerCtrl = Pet.createPetPointerController(node, {
        getPosition: function() { return entry.lastScreenPos; },
        pointOf: Pet.clientPoint,
        moveTo: function(next) {
          var actor = world ? world.getActor(entry.id) : null;
          var clamped = clampTopLeft(next, entry.size);
          entry.lastScreenPos = clamped;
          if (actor && world) {
            actor.pinned = true;
            var wcNext = topLeftToActorCoords(clamped, entry.size, currentStageMode);
            actor.x = wcNext.x;
            actor.y = wcNext.y;
            actor.z = wcNext.z;
            actor.vx = 0;
            actor.vy = 0;
            actor.vz = 0;
            world.step(0);
            syncEntryDOMPosition(entry);
            entries.forEach(function(other) {
              if (other.id !== entry.id) syncEntryDOMPosition(other);
            });
          } else {
            entry.node.style.left = Math.round(clamped.x) + 'px';
            entry.node.style.top = Math.round(clamped.y) + 'px';
          }
        },
        onStateChange: function(st) {
          entry.pointerState = st;
          var actor = world ? world.getActor(entry.id) : null;
          if (actor) actor.pinned = !!st.dragging;
          if (st.dragging) {
            entry.dockedCorner = null;
            entry.node.classList.add('is-dragging');
          } else {
            entry.node.classList.remove('is-dragging');
          }
        },
        onDragEnd: function() {
          entry.dockedCorner = null;
          var actor = world ? world.getActor(entry.id) : null;
          if (actor) actor.pinned = false;
          schedulePersistPosition(entry.id, entry.lastScreenPos);
        },
        onClick: function() {
          var rt = getInstanceRuntimeState(currentSnapshot, entry.inst);
          if (rt.baseAnimation === 'review' || rt.baseAnimation === 'failed') {
            apiPost('/pet/ack', { instanceId: entry.id }).catch(function() {});
          } else {
            apiPost('/pet/wake', { instanceId: entry.id }).catch(function() {});
          }
        },
        onDoubleClick: function() {
          togglePetDialogue(entry.id);
        }
      });
    }

    node.addEventListener('contextmenu', function(e) {
      e.preventDefault();
      e.stopPropagation();
      openInWindowMenu(entry.id, e.clientX, e.clientY);
    });

    entries.set(entry.id, entry);
    syncEntryDOMPosition(entry);
    loadEntryAssets(entry, model);
    refreshEntryMemory(entry.id);
    return entry;
  }

  function disposeEntry(entry) {
    if (!entry) return;
    entry.loadGen += 1;
    if (entry.bubbleTimer) {
      clearTimeout(entry.bubbleTimer);
      entry.bubbleTimer = null;
    }
    if (posPatchTimers.has(entry.id)) {
      clearTimeout(posPatchTimers.get(entry.id));
      posPatchTimers.delete(entry.id);
    }
    if (entry.pointerCtrl) {
      try { entry.pointerCtrl.destroy(); } catch (_) {}
      entry.pointerCtrl = null;
    }
    if (world) {
      world.removeActor(entry.id);
    }
    if (entry.canvas) {
      entry.canvas.width = 0;
      entry.canvas.height = 0;
    }
    entry.sheetImages = {};
    entry.resolved = null;
    if (entry.node) {
      try { entry.node.remove(); } catch (_) {}
    }
  }

  function pickDesiredAnimation(entry, behaviorOut) {
    var rt = getInstanceRuntimeState(currentSnapshot, entry.inst);
    var base = rt.baseAnimation || 'idle';
    if (entry.pointerState && entry.pointerState.dragging) {
      return entry.pointerState.dragAnimation || base;
    }
    if (entry.pointerState && entry.pointerState.hovering && base === 'idle') {
      return 'jumping';
    }
    if (base === 'waiting' || base === 'running' || base === 'failed' || base === 'review') {
      return base;
    }
    if (entry.tempEmotionAnim && nowMs() < entry.tempEmotionUntil) {
      return entry.tempEmotionAnim;
    }
    if (behaviorOut && behaviorOut.recommendedAnim) {
      return behaviorOut.recommendedAnim;
    }
    return base;
  }

  function drawEntry(entry, dtMs, behaviorOut) {
    var ctx = entry.ctx;
    if (!ctx || !entry.canvas) return;
    var pk = window.PetKit || {};
    var render2d = pk.Render2D;
    var size = entry.size;
    var dpr = getDpr();

    ctx.save();
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, size, size);

    var res = entry.resolved;
    var actor = world ? world.getActor(entry.id) : null;
    var heightAboveGround = (currentStageMode === 'ground' && actor) ? Math.max(0, actor.y) : 0;
    var desiredAnim = pickDesiredAnimation(entry, behaviorOut);
    var facing = (actor && actor.facing === -1) ? -1 : 1;

    if (render2d && typeof render2d.drawGroundShadow === 'function' && currentStageMode === 'ground') {
      render2d.drawGroundShadow(ctx, size / 2, size - 6, size * 0.28, heightAboveGround, { alpha: 0.22 });
    }

    if (!res) {
      ctx.restore();
      return;
    }

    // L2: .codex-pet manifest spritesheet via SpriteClock + Render2D
    if (res.sprite && entry.clock) {
      entry.clock.setAnimation(desiredAnim);
      var frame = entry.clock.step(dtMs);
      var sheetKey = frame.sheet || '';
      var imgRec = (sheetKey && entry.sheetImages[sheetKey]) || entry.sheetImages['__primary__'];
      if (imgRec && imgRec.img && imgRec.loaded && !imgRec.failed) {
        var fw = frame.sw || frame.frameWidth || 1;
        var fh = frame.sh || frame.frameHeight || 1;
        var scale = Math.min((size - 6) / fw, (size - 10) / fh);
        // 如果已精准解析到 running-left / running-right 独立行，避免二次水平翻转
        var shouldFlip = false;
        if (facing === -1 && frame.resolvedAnimation !== 'running-left' && desiredAnim !== 'running-left') {
          var hasLeft = !!(entry.profile && entry.profile.animations && entry.profile.animations['running-left']);
          shouldFlip = !hasLeft || frame.resolvedAnimation !== 'running-right';
        }
        if (render2d && typeof render2d.drawPetFrame === 'function') {
          render2d.drawPetFrame(ctx, {
            image: imgRec.img,
            sx: frame.sx,
            sy: frame.sy,
            sw: fw,
            sh: fh
          }, {
            x: size / 2,
            y: size - 6,
            width: fw * scale,
            height: fh * scale,
            facing: shouldFlip ? -1 : 1
          });
        }
      }
      ctx.restore();
      return;
    }

    // L3: Auto-detected manifestless spritesheet via Render2D
    if (res.detected && Array.isArray(res.detected.frames) && res.detected.frames.length > 0) {
      var det = res.detected;
      var fps = det.fps > 0 ? det.fps : 8;
      entry.l3AccumMs = (entry.l3AccumMs || 0) + Math.max(0, dtMs || 0);
      var stepMs = 1000 / fps;
      if (entry.l3AccumMs >= stepMs) {
        entry.l3AccumMs = entry.l3AccumMs % stepMs;
        entry.l3FrameIdx = ((entry.l3FrameIdx || 0) + 1) % det.frames.length;
      }
      var idx = entry.l3FrameIdx % det.frames.length;
      var fr = det.frames[idx];
      var bmp = det.bitmaps && det.bitmaps[idx];
      if (fr && bmp) {
        var sc3 = Math.min((size - 6) / fr.w, (size - 10) / fr.h);
        if (render2d && typeof render2d.drawPetFrame === 'function') {
          render2d.drawPetFrame(ctx, bmp, {
            x: size / 2,
            y: size - 6,
            width: fr.w * sc3,
            height: fr.h * sc3,
            facing: facing
          });
        }
      }
      ctx.restore();
      return;
    }

    // L1: Built-in SVG / single image via Render2D with gentle idle breathing bob
    var l1Rec = entry.sheetImages['__primary__'];
    if (l1Rec && l1Rec.img && l1Rec.loaded && !l1Rec.failed) {
      var natW = l1Rec.img.naturalWidth || l1Rec.img.width || size;
      var natH = l1Rec.img.naturalHeight || l1Rec.img.height || size;
      var sc1 = Math.min((size - 8) / Math.max(1, natW), (size - 12) / Math.max(1, natH));
      var bob = (entry.pointerState && entry.pointerState.dragging) ? 0 : Math.sin(animClockSec * 2.8 + (entry.id.charCodeAt(0) || 0)) * 2.5;
      var drawX = size / 2;
      var drawY = size - 6 + bob;
      if (render2d && typeof render2d.drawPetFrame === 'function') {
        render2d.drawPetFrame(ctx, l1Rec.img, {
          x: drawX,
          y: drawY,
          width: natW * sc1,
          height: natH * sc1,
          facing: facing
        });
      } else if (typeof ctx.drawImage === 'function') {
        ctx.drawImage(l1Rec.img, drawX - (natW * sc1) / 2, drawY - natH * sc1, natW * sc1, natH * sc1);
      }
    }
    ctx.restore();
  }

  function stepStage(now) {
    rafId = 0;
    if (isDocHidden() || !shouldShowInWindow(currentSnapshot)) {
      stopLoop();
      return;
    }
    var dtMs = lastFrameMs > 0 ? Math.min(100, Math.max(0, now - lastFrameMs)) : 16.67;
    lastFrameMs = now;
    var dtSec = dtMs / 1000;
    animClockSec += dtSec;

    var profiles = {};
    var rtStates = {};
    entries.forEach(function(e, id) {
      profiles[id] = {
        traits: e.inst.traits || (e.profile && e.profile.persona && e.profile.persona.traits) || null,
        relations: (e.memory && e.memory.relations) || null
      };
      var rt = getInstanceRuntimeState(currentSnapshot, e.inst);
      rtStates[id] = {
        baseAnimation: rt.baseAnimation,
        activeRuns: rt.activeRuns,
        pendingApprovals: rt.pendingApprovals,
        dragging: !!(e.pointerState && e.pointerState.dragging),
        dragAnimation: e.pointerState && e.pointerState.dragAnimation,
        paused: !!e.dockedCorner
      };
    });

    var behaviorMap = (socialBehavior && world)
      ? socialBehavior.step(dtSec, world, profiles, rtStates)
      : {};

    if (world) {
      world.step(dtSec);
    }

    entries.forEach(function(e, id) {
      syncEntryDOMPosition(e);
      drawEntry(e, dtMs, behaviorMap[id]);
    });

    rafId = requestAnimationFrame(stepStage);
  }

  function startLoop() {
    if (rafId || typeof requestAnimationFrame !== 'function') return;
    if (isDocHidden() || !shouldShowInWindow(currentSnapshot)) return;
    lastFrameMs = nowMs();
    rafId = requestAnimationFrame(stepStage);
  }

  function stopLoop() {
    if (rafId && typeof cancelAnimationFrame === 'function') {
      cancelAnimationFrame(rafId);
    }
    rafId = 0;
    lastFrameMs = 0;
  }

  function startAutonomousTimer() {
    if (autonomousTimer) return;
    autonomousTimer = setInterval(function() {
      var socialCfg = (currentSnapshot && currentSnapshot.config && currentSnapshot.config.social) || {};
      if (socialCfg.autonomousEnabled !== true) return;
      if (isDocHidden() || !shouldShowInWindow(currentSnapshot)) return;
      if (orchestrator) {
        orchestrator.tick().catch(function() {});
      }
    }, AUTONOMOUS_TICK_MS);
  }

  function stopAutonomousTimer() {
    if (autonomousTimer) {
      clearInterval(autonomousTimer);
      autonomousTimer = null;
    }
  }

  function cornerToRng(corner) {
    var map = { 'top-left': 0.1, 'top-right': 0.35, 'bottom-left': 0.6, 'bottom-right': 0.85 };
    return typeof map[corner] === 'number' ? map[corner] : Math.random();
  }

  function alignEntryToDialogue(entry, corner) {
    if (!entry || !window.TinyLabPet || typeof window.TinyLabPet.pickPetChatCornerPosition !== 'function') return;
    var dlgRect = null;
    if (window.PetChat && typeof window.PetChat.getWindowRect === 'function') {
      dlgRect = window.PetChat.getWindowRect(entry.id);
    } else if (typeof window.getPetChatDialogRect === 'function') {
      dlgRect = window.getPetChatDialogRect(entry.id);
    }
    if (!dlgRect || dlgRect.width <= 0 || dlgRect.height <= 0) return;
    var vp = viewportDims();
    var bounds = { left: 0, top: HEADER_SAFE_TOP, width: vp.vw, height: Math.max(100, vp.vh - HEADER_SAFE_TOP) };
    var target = window.TinyLabPet.pickPetChatCornerPosition(
      dlgRect,
      entry.size,
      bounds,
      corner ? function() { return cornerToRng(corner); } : Math.random
    );
    entry.dockedCorner = target.corner;
    entry.node.classList.add('pet-chat-docked');
    if (world) {
      var actor = world.getActor(entry.id);
      if (actor) {
        var wc = topLeftToActorCoords({ x: target.x, y: target.y }, entry.size, currentStageMode);
        actor.x = wc.x;
        actor.y = wc.y;
        actor.z = wc.z;
        actor.vx = 0;
        actor.vz = 0;
      }
    }
    syncEntryDOMPosition(entry);
  }

  function syncDockStates() {
    entries.forEach(function(entry) {
      if (isDialogueOpenFor(entry.id)) {
        if (!entry.dockedCorner) {
          alignEntryToDialogue(entry, null);
        } else {
          entry.node.classList.add('pet-chat-docked');
        }
      } else if (entry.dockedCorner || entry.node.classList.contains('pet-chat-docked')) {
        entry.dockedCorner = null;
        entry.node.classList.remove('pet-chat-docked');
      }
    });
  }

  function destroyStageDOM() {
    closePetContextMenu();
    stopLoop();
    stopAutonomousTimer();
    if (orchestrator && typeof orchestrator.abort === 'function') orchestrator.abort();
    entries.forEach(function(entry) { disposeEntry(entry); });
    entries.clear();
    if (stageRoot) {
      try { stageRoot.remove(); } catch (_) {}
      stageRoot = null;
    }
    if (socialBehavior) socialBehavior.reset();
    posPatchTimers.forEach(function(tm) { clearTimeout(tm); });
    posPatchTimers.clear();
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

    if (!shouldShowInWindow(snap)) {
      // 完整释放舞台 DOM、Canvas backing store、pointerCtrl 监听器、定时器和右键菜单
      destroyStageDOM();
      if (!snap.config || !snap.config.enabled) {
        imageCache.clear();
      }
      disconnectPetSSE();
      return;
    }

    ensureStageDOM();
    if (!stageRoot) return;
    ensureSubsystems();
    stageRoot.style.display = '';

    var nextMode = (snap.config && snap.config.stageMode === 'free2d') ? 'free2d' : 'ground';
    var modeChanged = nextMode !== currentStageMode;
    currentStageMode = nextMode;
    stageRoot.dataset.stageMode = currentStageMode;

    if (!hubUnsub && !eventSource && !reconnectTimer) {
      connectPetSSE();
    }

    var activeList = getActiveInstances(snap);
    var activeIds = {};
    for (var i = 0; i < activeList.length; i++) {
      activeIds[activeList[i].id] = true;
    }

    // 清理被禁用/删除的实例
    var toRemove = [];
    entries.forEach(function(_, id) {
      if (!activeIds[id]) toRemove.push(id);
    });
    for (var r = 0; r < toRemove.length; r++) {
      disposeEntry(entries.get(toRemove[r]));
      entries.delete(toRemove[r]);
    }

    // 更新或创建活跃实例
    for (var k = 0; k < activeList.length; k++) {
      var inst = activeList[k];
      if (!entries.has(inst.id)) {
        createActorEntry(inst, k, activeList.length);
      } else {
        var entry = entries.get(inst.id);
        entry.inst = Object.assign({}, inst);
        var nextSize = Math.min(360, Math.max(60, inst.size || 180));
        var nextModel = resolvePetModelForInstance(snap, inst);
        entry.model = nextModel;
        entry.displayName = displayNameFor(inst, nextModel);
        if (entry.nameEl) entry.nameEl.textContent = entry.displayName;
        if (entry.size !== nextSize) {
          entry.size = nextSize;
          resizeEntryCanvas(entry);
          if (world) {
            var a = world.getActor(entry.id);
            if (a) {
              a.halfW = Math.round(nextSize * 0.30);
              a.zHalf = Math.round(nextSize * 0.25);
              a.height = Math.round(nextSize * 0.85);
              a.radius = Math.round(nextSize * 0.30);
              a.mass = Math.max(0.6, nextSize / 180);
            }
          }
        }
        loadEntryAssets(entry, nextModel);
      }
    }

    if (world) {
      var bounds = buildWorldBounds(currentStageMode);
      if (modeChanged) {
        world.setMode(currentStageMode, bounds);
      } else {
        world.setBounds(bounds);
      }
      if (modeChanged) {
        entries.forEach(function(e) {
          var a = world.getActor(e.id);
          if (a) {
            var wc = topLeftToActorCoords(e.lastScreenPos, e.size, currentStageMode);
            a.x = wc.x;
            a.y = wc.y;
            a.z = wc.z;
          }
          syncEntryDOMPosition(e);
        });
      }
    }

    syncDockStates();
    startLoop();
    startAutonomousTimer();
  }

  function refreshPetState() {
    if (typeof apiGet !== 'function') return Promise.resolve(null);
    return apiGet('/pet/state').then(function(data) {
      if (data && !data.error) applySnapshot(data);
      return data;
    }).catch(function() { return null; });
  }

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
            applySnapshot(JSON.parse(dataStr));
          } catch (_) {}
        }
      });
      return;
    }
    if (typeof EventSource === 'undefined') return;
    eventSource = new EventSource('/api/pet/events');
    eventSource.addEventListener('state', function(e) {
      try {
        applySnapshot(JSON.parse(e.data));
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

  function onVisibilityChange() {
    if (isDocHidden()) {
      stopLoop();
      if (orchestrator && typeof orchestrator.abort === 'function') orchestrator.abort();
    } else if (shouldShowInWindow(currentSnapshot)) {
      startLoop();
    }
  }

  function onResize() {
    if (world) {
      world.setBounds(buildWorldBounds(currentStageMode));
    }
    entries.forEach(function(e) {
      resizeEntryCanvas(e);
      if (e.dockedCorner && isDialogueOpenFor(e.id)) {
        alignEntryToDialogue(e, e.dockedCorner);
      } else {
        syncEntryDOMPosition(e);
      }
    });
  }

  function onKeyDownCapture(e) {
    if (e.key !== 'Escape' || !contextMenuEl) return;
    e.preventDefault();
    e.stopImmediatePropagation();
    closePetContextMenu();
  }

  function onDocumentClick(e) {
    if (contextMenuEl && !contextMenuEl.contains(e.target)) {
      closePetContextMenu();
    }
  }

  function handleUnload() {
    disconnectPetSSE();
    destroyStageDOM();
    if (listenersBound) {
      document.removeEventListener('visibilitychange', onVisibilityChange);
      document.removeEventListener('keydown', onKeyDownCapture, true);
      document.removeEventListener('click', onDocumentClick);
      window.removeEventListener('resize', onResize);
      listenersBound = false;
    }
  }

  function bindGlobalListeners() {
    if (listenersBound || typeof document === 'undefined' || typeof window === 'undefined') return;
    listenersBound = true;
    document.addEventListener('visibilitychange', onVisibilityChange);
    document.addEventListener('keydown', onKeyDownCapture, true);
    document.addEventListener('click', onDocumentClick);
    window.addEventListener('resize', onResize);
    window.addEventListener('beforeunload', handleUnload);
    window.addEventListener('pagehide', handleUnload);
  }

  function initPetOverlay() {
    if (initialized) return;
    initialized = true;
    bindGlobalListeners();
    if (window.PetChat && typeof window.PetChat.on === 'function') {
      window.PetChat.on('open', function() {
        if (typeof requestAnimationFrame === 'function') {
          requestAnimationFrame(syncDockStates);
        } else {
          syncDockStates();
        }
      });
      window.PetChat.on('close', syncDockStates);
    }
    refreshPetState();
  }

  window.initPetOverlay = initPetOverlay;
  window.refreshPetState = refreshPetState;
  window.__petApplySnapshot = applySnapshot;
  window.__petSocial = {
    triggerConversation: triggerManualConversation,
    resetMemoryCache: function(instanceId) {
      if (memoryManager) memoryManager.invalidate(instanceId);
      var e = entries.get(instanceId);
      if (e) e.memory = null;
    },
    getOrchestrator: function() { return orchestrator; },
    getMemoryManager: function() { return memoryManager; },
    getStageState: function() {
      var list = [];
      entries.forEach(function(e, id) {
        var a = world ? world.getActor(id) : null;
        list.push({
          id: id,
          name: e.displayName,
          pos: e.lastScreenPos,
          actor: a ? { x: a.x, y: a.y, z: a.z, vx: a.vx, vy: a.vy, vz: a.vz, pinned: a.pinned } : null
        });
      });
      return { mode: currentStageMode, count: entries.size, actors: list, running: !!rafId };
    }
  };
})();
