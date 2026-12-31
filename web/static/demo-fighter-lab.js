// demo-fighter-lab.js — Fighter Lab / 格斗调试台 workbench (Phase 3).
// Multi-column canvas workbench consuming zero-dependency window.PetKit v0.5.0
// and pure-frontend window.FighterLabPack (no backend writes, no disk edits).
// Reserves clean extension hooks for Phase 4 editor plugin (Tune & Export tab + canvas pointers).
(function (root) {
  'use strict';

  var FIXED_DT = 1 / 60;
  var MAX_FRAME_DT = 0.1;
  var MAX_DPR = 2;
  var MAX_EVENTS_LOG = 120;
  var KEY_MAPS_STORAGE_KEY = 'flabKeyMaps';
  var REMAP_ACTIONS = ['up', 'down', 'left', 'right', 'LP', 'HP', 'LK', 'HK', 'MP', 'MK'];
  var DIR_SYMBOL_MAP = {
    '1': '↙', '2': '↓', '3': '↘',
    '4': '←', '5': '●', '6': '→',
    '7': '↖', '8': '↑', '9': '↗'
  };
  var DIR_ACTION_MAP = {
    '1': ['down', 'left'],
    '2': ['down'],
    '3': ['down', 'right'],
    '4': ['left'],
    '5': [],
    '6': ['right'],
    '7': ['up', 'left'],
    '8': ['up'],
    '9': ['up', 'right']
  };
  var SKILL_CATEGORIES = ['all', 'normal', 'command', 'throw', 'special', 'super'];
  var GUARD_MODES = ['none', 'all', 'after_first', 'high_only', 'low_only', 'random'];
  var DISTANCE_PRESETS = ['close', 'mid', 'far', 'corner-left', 'corner-right'];
  var FIXED_HP_PRESETS = [300, 500, 1000];
  var SPEED_SCALES = [0.25, 0.5, 1];
  var LAYER_DEFS = [
    { key: 'showHitbox', labelKey: 'flabLayerHitbox', fallback: 'Hitbox', color: '#f87171', defaultOn: true },
    { key: 'showHurtbox', labelKey: 'flabLayerHurtbox', fallback: 'Hurtbox', color: '#4ade80', defaultOn: true },
    { key: 'showPushbox', labelKey: 'flabLayerPushbox', fallback: 'Pushbox', color: '#facc15', defaultOn: true },
    { key: 'showProjectiles', labelKey: 'flabLayerProjectiles', fallback: 'Projectiles', color: '#fb923c', defaultOn: true },
    { key: 'showAnchor', labelKey: 'flabLayerAnchor', fallback: 'Anchor', color: '#22d3ee', defaultOn: true },
    { key: 'showFrameBorder', labelKey: 'flabLayerFrameBorder', fallback: 'Frame Border', color: '#60a5fa', defaultOn: false, dashed: true },
    { key: 'showInputHistory', labelKey: 'flabLayerInputHud', fallback: 'Input HUD', color: '#cbd5e1', defaultOn: true },
    { key: 'showFrameBadge', labelKey: 'flabLayerFrameBadge', fallback: 'Frame Badge', color: '#e2e8f0', defaultOn: true }
  ];

  // ---------------- i18n & formatting pure helpers ----------------

  function tr(key, fallback) {
    try {
      if (root && typeof root.t === 'function') {
        var val = root.t(key);
        if (val && val !== key) return val;
      }
    } catch (_) {}
    return fallback !== undefined ? fallback : key;
  }

  function cloneKeyMap(m) {
    var out = {};
    var keys = Object.keys(m || {});
    for (var i = 0; i < keys.length; i++) {
      var k = keys[i];
      out[k] = Array.isArray(m[k]) ? m[k].slice() : [m[k]];
    }
    return out;
  }

  function friendlyKeyLabel(code) {
    var s = String(code || '');
    if (!s) return '?';
    if (s.indexOf('Key') === 0 && s.length === 4) return s.slice(3);
    if (s.indexOf('Digit') === 0 && s.length === 6) return s.slice(5);
    if (s.indexOf('Numpad') === 0) return 'Num' + s.slice(6);
    var map = {
      ArrowUp: '↑',
      ArrowDown: '↓',
      ArrowLeft: '←',
      ArrowRight: '→',
      Space: 'Space',
      Enter: 'Enter',
      Escape: 'Esc',
      ShiftLeft: 'LShift',
      ShiftRight: 'RShift',
      ControlLeft: 'LCtrl',
      ControlRight: 'RCtrl'
    };
    return map[s] || s;
  }

  function firstBoundKey(keyMap, action) {
    var list = keyMap && keyMap[action];
    if (Array.isArray(list) && list.length > 0) return friendlyKeyLabel(list[0]);
    if (typeof list === 'string' && list) return friendlyKeyLabel(list);
    return action;
  }

  function formatButtonTokenKeys(btnToken, keyMap) {
    var raw = String(btnToken || '').trim().toUpperCase();
    if (!raw) return '';
    if (raw === 'P') {
      return firstBoundKey(keyMap, 'LP') + '/' + firstBoundKey(keyMap, 'HP');
    }
    if (raw === 'K') {
      return firstBoundKey(keyMap, 'LK') + '/' + firstBoundKey(keyMap, 'HK');
    }
    if (raw.indexOf('+') >= 0) {
      return raw.split('+').map(function (p) {
        return firstBoundKey(keyMap, p.trim());
      }).join('+');
    }
    return firstBoundKey(keyMap, raw);
  }

  function formatDirKeys(dirChar, keyMap) {
    var acts = DIR_ACTION_MAP[dirChar];
    if (!acts || acts.length === 0) return dirChar;
    return acts.map(function (a) { return firstBoundKey(keyMap, a); }).join('');
  }

  /**
   * Formats a skill input in numeric numpad notation (e.g. "236 + P", "[4]6 + P", "2LK", "j.HP").
   */
  function formatNotation(input, skillOpt) {
    if (!input) return '—';
    var m = String(input.motion || '').trim();
    var btns = Array.isArray(input.buttons) ? input.buttons.join(' / ') : String(input.buttons || '');
    var core = m ? (btns ? (m + ' + ' + btns) : m) : (btns || '—');
    if (skillOpt && skillOpt.airOnly && core !== '—') return 'j.' + core;
    if (skillOpt && skillOpt.crouchOnly && !m && core !== '—') return '2 + ' + core;
    return core;
  }

  /**
   * Formats a skill input with directional arrows (e.g. "↓ ↘ → + P", "Charge[←]→ + P", "↓ + LK").
   */
  function formatArrows(input, skillOpt) {
    if (!input) return '—';
    var m = String(input.motion || '').trim();
    var motionPart = '';
    if (m) {
      if (m.charAt(0) === '[' && m.indexOf(']') > 1) {
        var hold = m.slice(1, m.indexOf(']'));
        var rel = m.slice(m.indexOf(']') + 1);
        var holdSym = hold.split('').map(function (ch) { return DIR_SYMBOL_MAP[ch] || ch; }).join('');
        var relSym = rel.split('').map(function (ch) { return DIR_SYMBOL_MAP[ch] || ch; }).join(' ');
        motionPart = tr('flabChargePrefix', 'Charge') + '[' + holdSym + ']' + relSym;
      } else {
        var parts = [];
        for (var i = 0; i < m.length; i++) parts.push(DIR_SYMBOL_MAP[m[i]] || m[i]);
        motionPart = parts.join(' ');
      }
    }
    var btns = Array.isArray(input.buttons) ? input.buttons.join(' / ') : String(input.buttons || '');
    var core = motionPart ? (btns ? (motionPart + ' + ' + btns) : motionPart) : (btns || '—');
    if (skillOpt && skillOpt.airOnly && core !== '—') return tr('flabAirPrefix', 'Air') + ' ' + core;
    if (skillOpt && skillOpt.crouchOnly && !m && core !== '—') return '↓ + ' + core;
    return core;
  }

  /**
   * Formats a skill input using live P1 keyboard bindings (updates instantly on remap).
   */
  function formatMappedKeys(input, keyMap, skillOpt) {
    if (!input) return '—';
    var m = String(input.motion || '').trim();
    var motionPart = '';
    if (m) {
      if (m.charAt(0) === '[' && m.indexOf(']') > 1) {
        var hold = m.slice(1, m.indexOf(']'));
        var rel = m.slice(m.indexOf(']') + 1);
        var hKeys = hold.split('').map(function (ch) { return formatDirKeys(ch, keyMap); }).join('');
        var rKeys = rel.split('').map(function (ch) { return formatDirKeys(ch, keyMap); }).join(' ');
        motionPart = '[' + hKeys + ']→' + rKeys;
      } else {
        var segs = [];
        for (var i = 0; i < m.length; i++) segs.push(formatDirKeys(m[i], keyMap));
        motionPart = segs.join(' ');
      }
    }
    var rawBtns = Array.isArray(input.buttons) ? input.buttons : (input.buttons ? [input.buttons] : []);
    var btnPart = rawBtns.map(function (b) { return formatButtonTokenKeys(b, keyMap); }).filter(Boolean).join(' / ');
    var core = motionPart ? (btnPart ? (motionPart + ' + ' + btnPart) : motionPart) : (btnPart || '—');
    if (skillOpt && skillOpt.airOnly && core !== '—') return tr('flabAirPrefix', 'Air') + ' ' + core;
    if (skillOpt && skillOpt.crouchOnly && !m && core !== '—') return firstBoundKey(keyMap, 'down') + ' + ' + core;
    return core;
  }

  function isEditableTarget(target) {
    if (!target) return false;
    var tag = target.tagName ? String(target.tagName).toUpperCase() : '';
    return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || target.isContentEditable === true;
  }

  function el(tag, className, text) {
    var node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined && text !== null) node.textContent = String(text);
    return node;
  }

  function clearEl(node) {
    if (!node) return;
    while (node.firstChild) node.removeChild(node.firstChild);
  }

  // ---------------- Active singleton workbench state ----------------

  var activeSession = null;
  var registeredEditorPlugin = null;
  var registeredPointerHooks = null;

  function loadPersistedKeyMaps(defaultMaps) {
    var base = {
      'keyboard-p1': cloneKeyMap(defaultMaps && defaultMaps['keyboard-p1'] ? defaultMaps['keyboard-p1'] : {}),
      gamepad: cloneKeyMap(defaultMaps && defaultMaps.gamepad ? defaultMaps.gamepad : {})
    };
    try {
      if (root && root.localStorage) {
        var raw = root.localStorage.getItem(KEY_MAPS_STORAGE_KEY);
        if (raw) {
          var parsed = JSON.parse(raw);
          if (parsed && typeof parsed === 'object') {
            if (parsed['keyboard-p1'] && typeof parsed['keyboard-p1'] === 'object') {
              base['keyboard-p1'] = cloneKeyMap(parsed['keyboard-p1']);
            }
            if (parsed.gamepad && typeof parsed.gamepad === 'object') {
              base.gamepad = cloneKeyMap(parsed.gamepad);
            }
          }
        }
      }
    } catch (_) {}
    return base;
  }

  function savePersistedKeyMaps(keyMaps) {
    try {
      if (root && root.localStorage) {
        root.localStorage.setItem(KEY_MAPS_STORAGE_KEY, JSON.stringify(keyMaps));
      }
    } catch (_) {}
  }

  function defaultLayers() {
    var map = {};
    for (var i = 0; i < LAYER_DEFS.length; i++) {
      map[LAYER_DEFS[i].key] = LAYER_DEFS[i].defaultOn;
    }
    return map;
  }

  function drawArenaBackground(ctx, viewW, viewH, groundY, camState) {
    if (typeof ctx.createLinearGradient === 'function') {
      var sky = ctx.createLinearGradient(0, 0, 0, groundY);
      sky.addColorStop(0, '#090f1d');
      sky.addColorStop(0.6, '#14223d');
      sky.addColorStop(1, '#203252');
      ctx.fillStyle = sky;
    } else {
      ctx.fillStyle = '#121e36';
    }
    ctx.fillRect(0, 0, viewW, groundY);

    // Subtle calibration grid in arena sky
    ctx.strokeStyle = 'rgba(148, 163, 184, 0.08)';
    ctx.lineWidth = 1;
    var step = 64;
    var offX = (((camState ? (camState.centerX - 640) : 0) * -0.5) % step + step) % step;
    for (var gx = offX - step; gx < viewW + step; gx += step) {
      ctx.beginPath();
      ctx.moveTo(gx, 0);
      ctx.lineTo(gx, groundY);
      ctx.stroke();
    }
    for (var gy = groundY; gy >= 0; gy -= step) {
      ctx.beginPath();
      ctx.moveTo(0, gy);
      ctx.lineTo(viewW, gy);
      ctx.stroke();
    }

    if (typeof ctx.createLinearGradient === 'function') {
      var floor = ctx.createLinearGradient(0, groundY, 0, viewH);
      floor.addColorStop(0, '#1e293b');
      floor.addColorStop(1, '#0a0f1d');
      ctx.fillStyle = floor;
    } else {
      ctx.fillStyle = '#1a2335';
    }
    ctx.fillRect(0, groundY, viewW, viewH - groundY);

    ctx.strokeStyle = 'rgba(56, 189, 248, 0.52)';
    ctx.lineWidth = 2;
    ctx.beginPath();
    ctx.moveTo(0, groundY);
    ctx.lineTo(viewW, groundY);
    ctx.stroke();
  }

  function drawProceduralFighter(ctx, pt, fighter, timeSec) {
    var z = pt.zoom;
    var facing = fighter.facing === -1 ? -1 : 1;
    var color = fighter.archetype === 'rushdown' ? '#39d9a9' : (fighter.archetype === 'heavy' ? '#ff8a3d' : '#58b7ff');
    var h = (fighter.archetype === 'heavy' ? 142 : (fighter.archetype === 'rushdown' ? 116 : 128)) * z;
    var w = (fighter.archetype === 'heavy' ? 74 : (fighter.archetype === 'rushdown' ? 54 : 62)) * z;
    if (fighter.state === 'crouch' || fighter.displayAnim === 'block-low') {
      h *= 0.7;
      w *= 1.08;
    }
    var bob = fighter.state === 'idle' ? Math.sin(timeSec * 6) * 3 * z : 0;
    var lean = fighter.state === 'walk_f' || fighter.state === 'dash_f' ? 0.14 : (fighter.state === 'hitstun' ? -0.22 : (fighter.state === 'attack' ? 0.18 : 0));

    ctx.save();
    ctx.translate(pt.x, pt.y);
    ctx.scale(facing, 1);
    ctx.rotate(lean);
    ctx.fillStyle = fighter.flashFrames > 0 ? '#ffffff' : color;
    ctx.strokeStyle = '#0f172a';
    ctx.lineWidth = Math.max(1.5, 2.5 * z);
    if (typeof ctx.roundRect === 'function') {
      ctx.beginPath();
      ctx.roundRect(-w / 2, -h + bob, w, h, 10 * z);
      ctx.fill();
      ctx.stroke();
    } else {
      ctx.fillRect(-w / 2, -h + bob, w, h);
      ctx.strokeRect(-w / 2, -h + bob, w, h);
    }
    ctx.fillStyle = '#0f172a';
    ctx.fillRect(-w * 0.15, -h * 0.84 + bob, w * 0.56, h * 0.16);
    ctx.fillStyle = fighter.state === 'ko' ? '#ef4444' : '#f8fafc';
    ctx.fillRect(w * 0.10, -h * 0.80 + bob, w * 0.18, h * 0.08);
    ctx.restore();
    return { x: pt.x - w / 2, y: pt.y - h + bob, w: w, h: h };
  }

  function renderFighterLab(container) {
    cleanupFighterLab();
    if (!container) return;

    var pk = root && root.PetKit;
    var packApi = root && root.FighterLabPack;
    clearEl(container);

    if (!pk || !pk.Runtime || !pk.Render2D || !pk.AiBrain || !pk.InputCore || !pk.CombatCore || !packApi) {
      var errBox = el('div', 'flab-root flab-error-state', tr('flabMissingDeps', 'Fighter Lab dependencies (PetKit v0.5.0 / FighterLabPack) are not loaded.'));
      container.appendChild(errBox);
      return;
    }

    var Runtime = pk.Runtime;
    var Render2D = pk.Render2D;
    var AiBrain = pk.AiBrain;
    var InputCore = pk.InputCore;
    var CombatCore = pk.CombatCore;

    var s = {
      disposed: false,
      container: container,
      mode: 'combat', // 'combat' | 'preview'
      activeTab: 'skills', // 'skills' | 'dummy' | 'hits' | 'qa' | 'tune'
      paused: false,
      speedScale: 1,
      rafId: 0,
      lastTs: 0,
      accumulator: 0,
      timeSec: 0,
      catalog: { temp: [], custom: [], instances: [], builtins: [], all: [] },
      tempPacks: [],
      p1Key: 'builtin-tinylab',
      p2Key: '__mirror__', // '__mirror__' or entry.key
      p1Profile: null,
      p2Profile: null,
      p1Asset: null,
      p2Asset: null,
      p1Clock: null,
      p2Clock: null,
      p1Entry: null,
      p2Entry: null,
      previewAnim: 'fight-idle',
      previewFacing: 1,
      previewClock: null,
      selectedSkillId: '',
      skillCategory: 'all',
      skillSearch: '',
      loopCast: { enabled: false, intervalFrames: 60, counter: 0 },
      layers: defaultLayers(),
      dummyCfg: {
        enabled: true,
        mode: 'dummy', // 'dummy' | 'ai'
        aiDifficulty: 'normal',
        stance: 'stand',
        guard: 'none',
        autoRefillHp: true,
        infiniteMeter: true,
        fixedHp: 500,
        reversal: { enabled: false, onWakeup: true, onBlock: true, onHit: false, skillId: '' }
      },
      lastHit: null,
      eventLog: [],
      match: null,
      dummyCtrl: null,
      camera: Render2D.createStageCamera({ stageWidth: 1280 }),
      fx: Render2D.createFxSystem(),
      keyMaps: loadPersistedKeyMaps(InputCore.DEFAULT_KEY_MAPS),
      p1Device: null,
      gamepadDevice: null,
      gamepadIndex: -1,
      gpListener: null,
      connectedGamepads: [],
      dragDepth: 0,
      fullscreen: false,
      remapModal: null,
      remapCapturing: false,
      remapCleanup: null,
      pointerHooks: registeredPointerHooks || null,
      editorPlugin: registeredEditorPlugin || null,
      editorMounted: false,
      assetLoader: Runtime.createAssetLoader({
        maxEntries: 24,
        keyChroma: true,
        resolveUrl: function (petId, fileName) {
          if (fileName && (fileName.indexOf('blob:') === 0 || fileName.indexOf('/') === 0 || fileName.indexOf('http') === 0)) {
            return fileName;
          }
          return '/api/pet/assets/' + encodeURIComponent(petId) + '/' + encodeURIComponent(fileName);
        },
        loadImage: function (url) {
          return new Promise(function (resolve, reject) {
            if (typeof Image !== 'function') { reject(new Error('Image unavailable')); return; }
            var img = new Image();
            img.onload = function () { resolve(img); };
            img.onerror = function () { reject(new Error('image load failed: ' + url)); };
            img.src = url;
          });
        }
      }),
      listeners: [],
      refs: {}
    };

    activeSession = s;

    function addEvt(target, type, fn, opts) {
      if (!target || typeof target.addEventListener !== 'function') return;
      target.addEventListener(type, fn, opts);
      s.listeners.push({ target: target, type: type, fn: fn, opts: opts });
    }

    function notify(msg, level) {
      if (root && typeof root.toast === 'function') {
        try { root.toast(msg, level || 'info'); return; } catch (_) {}
      }
      if (s.refs.statusText) s.refs.statusText.textContent = msg;
    }

    function findEntryByKey(key) {
      var list = s.catalog.all || [];
      for (var i = 0; i < list.length; i++) {
        if (list[i].key === key) return list[i];
      }
      return list[0] || null;
    }

    function currentP2Entry() {
      if (s.p2Key === '__mirror__') return s.p1Entry;
      return findEntryByKey(s.p2Key) || s.p1Entry;
    }

    function findSkillById(profile, skillId) {
      var skills = (profile && profile.skills) || [];
      for (var i = 0; i < skills.length; i++) {
        if (skills[i] && skills[i].id === skillId) return skills[i];
      }
      return null;
    }

    // ---------------- Asset Loading ----------------

    function loadEntryAsset(entry) {
      if (!entry) return Promise.resolve(null);
      if (entry.isTemp) {
        return Promise.resolve(entry.asset || null);
      }
      var url = entry.url || '';
      var isSvg = url && url.toLowerCase().indexOf('.svg') >= 0;
      if (entry.isSingleImage || isSvg) {
        if (!url) return Promise.resolve(null);
        return new Promise(function (resolve) {
          if (typeof Image !== 'function') { resolve(null); return; }
          var img = new Image();
          img.onload = function () {
            var single = { source: img, width: img.naturalWidth || img.width || 128, height: img.naturalHeight || img.height || 128 };
            resolve({ isSingleImage: true, source: img, width: single.width, height: single.height, primary: single, sheets: {} });
          };
          img.onerror = function () { resolve(null); };
          img.src = url;
        });
      }

      var spriteMeta = (entry.manifest && entry.manifest.sprite) || null;
      var sheetsMeta = entry.sheets || (spriteMeta && spriteMeta.sheets) || {};
      var defaultSheet = (spriteMeta && spriteMeta.defaultSheet) || '';
      var sheetKeys = Object.keys(sheetsMeta);
      var primaryFile = entry.fileName || (Runtime.resolveSheetFileName ? Runtime.resolveSheetFileName({ sheets: sheetsMeta, defaultSheet: defaultSheet }) : '') || '';
      var pendingByFile = {};
      var sheetFileMap = {};

      function queueFile(fn) {
        if (!fn || pendingByFile[fn]) return;
        pendingByFile[fn] = s.assetLoader.load(entry.petId, fn).then(function (loaded) {
          return { source: loaded.source, width: loaded.width, height: loaded.height };
        }).catch(function () { return null; });
      }

      if (primaryFile) queueFile(primaryFile);
      for (var i = 0; i < sheetKeys.length; i++) {
        var sk = sheetKeys[i];
        var sf = Runtime.resolveSheetFileName
          ? Runtime.resolveSheetFileName({ sheets: sheetsMeta }, sk)
          : String((sheetsMeta[sk] && (sheetsMeta[sk].fileName || sheetsMeta[sk].path)) || '');
        if (sf) {
          sheetFileMap[sk] = sf;
          queueFile(sf);
        }
      }

      var files = Object.keys(pendingByFile);
      if (files.length === 0) return Promise.resolve(null);
      return Promise.all(files.map(function (fn) {
        return pendingByFile[fn].then(function (res) { return { fn: fn, res: res }; });
      })).then(function (rows) {
        var byFile = {};
        var first = null;
        for (var r = 0; r < rows.length; r++) {
          if (rows[r].res) {
            byFile[rows[r].fn] = rows[r].res;
            if (!first) first = rows[r].res;
          }
        }
        var primary = (primaryFile && byFile[primaryFile]) || first;
        if (!primary) return null;
        var mappedSheets = {};
        for (var k = 0; k < sheetKeys.length; k++) {
          var keyName = sheetKeys[k];
          var fnKey = sheetFileMap[keyName];
          mappedSheets[keyName] = (fnKey && byFile[fnKey]) ? byFile[fnKey] : primary;
        }
        return {
          isSingleImage: false,
          source: primary.source,
          width: primary.width,
          height: primary.height,
          primary: primary,
          sheets: mappedSheets
        };
      });
    }

    // ---------------- Match & Input Setup ----------------

    function setupDevices() {
      if (s.p1Device) { s.p1Device.destroy(); s.p1Device = null; }
      if (s.gamepadDevice) { s.gamepadDevice.destroy(); s.gamepadDevice = null; }
      s.p1Device = InputCore.createInputDevice({
        type: 'keyboard-p1',
        keyMap: s.keyMaps['keyboard-p1'],
        target: root
      });
      s.connectedGamepads = InputCore.listConnectedGamepads ? InputCore.listConnectedGamepads() : [];
      if (s.connectedGamepads.length > 0) {
        s.gamepadIndex = s.connectedGamepads[0].index;
        s.gamepadDevice = InputCore.createInputDevice({
          type: 'gamepad',
          gamepadIndex: s.gamepadIndex,
          keyMap: s.keyMaps.gamepad
        });
      } else {
        s.gamepadIndex = -1;
      }
      updateGamepadBadge();
    }

    function sampleP1Input() {
      var kb = s.p1Device ? s.p1Device.sample() : { rawDir: 5, buttons: [] };
      if (!s.gamepadDevice) return kb;
      var gp = s.gamepadDevice.sample();
      if (gp.rawDir !== 5 || (gp.buttons && gp.buttons.length > 0)) {
        return gp;
      }
      return kb;
    }

    function applyDummyConfig() {
      if (!s.dummyCtrl) return;
      s.dummyCtrl.setConfig({
        mode: s.dummyCfg.mode,
        aiDifficulty: s.dummyCfg.aiDifficulty,
        stance: s.dummyCfg.stance,
        guard: s.dummyCfg.guard,
        reversal: {
          enabled: s.dummyCfg.reversal.enabled,
          onWakeup: s.dummyCfg.reversal.onWakeup,
          onBlock: s.dummyCfg.reversal.onBlock,
          onHit: s.dummyCfg.reversal.onHit,
          skillId: s.dummyCfg.reversal.skillId
        },
        profile: s.p2Profile,
        opponentProfile: s.p1Profile
      });
      if (s.match) {
        s.match.setOpponentEnabled(s.dummyCfg.enabled);
        s.match.setTrainingOptions({
          autoRefillHp: s.dummyCfg.autoRefillHp,
          infiniteMeter: s.dummyCfg.infiniteMeter,
          fixedHp: s.dummyCfg.autoRefillHp ? null : (Number(s.dummyCfg.fixedHp) > 0 ? Number(s.dummyCfg.fixedHp) : null)
        });
      }
    }

    function rebuildMatch(preservePositions) {
      s.p1Entry = findEntryByKey(s.p1Key);
      if (!s.p1Entry) return;
      s.p2Entry = currentP2Entry();

      s.p1Profile = Runtime.resolveCharacterProfile(s.p1Entry.manifest || {}, s.p1Entry.overrides || {});
      s.p2Profile = Runtime.resolveCharacterProfile((s.p2Entry && s.p2Entry.manifest) || {}, (s.p2Entry && s.p2Entry.overrides) || {});

      if (!findSkillById(s.p1Profile, s.selectedSkillId)) {
        s.selectedSkillId = (s.p1Profile.skills && s.p1Profile.skills[0] && s.p1Profile.skills[0].id) || '';
      }
      if (!findSkillById(s.p2Profile, s.dummyCfg.reversal.skillId)) {
        var defRev = (s.p2Profile.skills || []).find(function (sk) { return sk.category === 'special'; }) || (s.p2Profile.skills || [])[0];
        s.dummyCfg.reversal.skillId = defRev ? defRev.id : '';
      }

      s.p1Clock = Runtime.createSpriteClock(s.p1Profile, { initialAnimation: 'fight-idle' });
      s.p2Clock = Runtime.createSpriteClock(s.p2Profile, { initialAnimation: 'fight-idle' });
      s.previewClock = Runtime.createSpriteClock(s.p1Profile, { initialAnimation: s.previewAnim || 'fight-idle' });

      var prevState = (preservePositions && s.match) ? s.match.getState() : null;
      s.fx.clear();
      s.camera = Render2D.createStageCamera({ stageWidth: 1280 });
      s.match = CombatCore.createFighterMatch({
        mode: 'training',
        stageWidth: 1280,
        stageHeight: 720,
        p1Profile: s.p1Profile,
        p2Profile: s.p2Profile,
        seed: 2026
      });
      s.dummyCtrl = AiBrain.createDummyController({
        mode: s.dummyCfg.mode,
        aiDifficulty: s.dummyCfg.aiDifficulty,
        stance: s.dummyCfg.stance,
        guard: s.dummyCfg.guard,
        reversal: s.dummyCfg.reversal,
        profile: s.p2Profile,
        opponentProfile: s.p1Profile
      });
      applyDummyConfig();
      if (prevState && prevState.p1 && prevState.p2) {
        s.match.setPositions(prevState.p1.x, prevState.p2.x, { resetState: true, clearProjectiles: true });
      }

      var curP1 = s.p1Entry;
      var curP2 = s.p2Entry;
      s.p1Asset = curP1.isTemp ? (curP1.asset || null) : null;
      s.p2Asset = (curP2 && curP2.isTemp) ? (curP2.asset || null) : null;
      if (!curP1.isTemp) {
        loadEntryAsset(curP1).then(function (a) {
          if (!s.disposed && s.p1Entry === curP1) s.p1Asset = a;
        });
      }
      if (curP2 && !curP2.isTemp) {
        loadEntryAsset(curP2).then(function (a) {
          if (!s.disposed && s.p2Entry === curP2) s.p2Asset = a;
        });
      }

      syncAllUI();
    }

    // ---------------- Combat Events & Log ----------------

    function pushEventLog(ev) {
      if (!ev || !ev.type) return;
      var label = ev.type.toUpperCase();
      var detail = '';
      if (ev.type === 'hit' || ev.type === 'block' || ev.type === 'armor') {
        var adv = typeof ev.frameAdvantage === 'number' ? ((ev.frameAdvantage >= 0 ? '+' : '') + ev.frameAdvantage + 'f') : '—';
        detail = (ev.skillName || ev.skillId || '') + ' · ' +
          (ev.type === 'block' ? ('chip ' + (ev.chip || 0)) : ('dmg ' + (ev.damage || 0))) +
          ' · hs/bs ' + (ev.hitstun || 0) + '/' + (ev.blockstun || 0) + 'f · adv ' + adv;
        var mState = s.match ? s.match.getState() : null;
        var isP2Victim = ev.defender === 'p2';
        s.lastHit = {
          outcome: ev.isThrow ? 'THROW' : ev.type.toUpperCase(),
          skillName: ev.skillName || ev.skillId || '',
          damage: ev.damage || 0,
          chip: ev.chip || 0,
          hitstun: ev.hitstun || 0,
          blockstun: ev.blockstun || 0,
          frameAdvantage: typeof ev.frameAdvantage === 'number' ? ev.frameAdvantage : 0,
          comboCount: mState ? (isP2Victim ? mState.p1.comboDisplay : mState.p2.comboDisplay) : 0,
          comboDamage: mState ? (isP2Victim ? mState.p1.comboDamage : mState.p2.comboDamage) : 0
        };
      } else if (ev.type === 'throw_tech') {
        detail = tr('flabEvtThrowTech', 'Throw teched');
        s.lastHit = Object.assign({}, s.lastHit || {}, { outcome: 'TECH', frameAdvantage: 0 });
      } else if (ev.type === 'ko') {
        detail = tr('flabEvtKo', 'Winner: ') + String(ev.winner || '');
        s.lastHit = Object.assign({}, s.lastHit || {}, { outcome: 'KO' });
      } else if (ev.type === 'projectile_clash') {
        detail = tr('flabEvtProjClash', 'Projectiles clashed');
      } else if (ev.type === 'super_flash') {
        detail = (ev.skillName || 'SUPER') + ' (' + String(ev.slot || '').toUpperCase() + ')';
      } else if (ev.type === 'skill_start') {
        detail = (ev.slot || '').toUpperCase() + ' → ' + (ev.skillName || ev.skillId || '');
      } else {
        return;
      }
      s.eventLog.unshift({
        frame: ev.frame || 0,
        type: label,
        detail: detail
      });
      if (s.eventLog.length > MAX_EVENTS_LOG) s.eventLog.length = MAX_EVENTS_LOG;
      if (s.activeTab === 'hits') renderHitsTab();
    }

    // ---------------- Simulation Step ----------------

    function stepOneLogicFrame() {
      if (s.mode === 'preview') {
        if (s.previewClock) {
          s.previewClock.setPaused(false);
          s.previewClock.step(FIXED_DT * 1000);
        }
        updateTimelineUI();
        return;
      }
      if (!s.match) return;

      if (s.loopCast.enabled && s.selectedSkillId) {
        s.loopCast.counter += 1;
        if (s.loopCast.counter >= s.loopCast.intervalFrames) {
          s.loopCast.counter = 0;
          s.match.forceSkill('p1', s.selectedSkillId, { ignoreMeter: true, allowInterrupt: true });
        }
      }

      var stBefore = s.match.getState();
      var in1 = sampleP1Input();
      var in2 = (s.dummyCfg.enabled && s.dummyCtrl) ? s.dummyCtrl.nextInput(stBefore, 'p2') : { rawDir: 5, buttons: [] };
      var res = s.match.stepFrame(in1, in2);
      s.fx.consumeEvents(res.events, s.camera);
      s.fx.update(FIXED_DT);
      s.camera.update(res.state.p1, res.state.p2);

      if (s.p1Clock) {
        s.p1Clock.setAnimation(res.state.p1.displayAnim);
        if (res.state.p1.moveTotal > 0) s.p1Clock.setNormalizedProgress(res.state.p1.moveFrame / res.state.p1.moveTotal);
        else s.p1Clock.step(FIXED_DT * 1000);
      }
      if (s.p2Clock) {
        s.p2Clock.setAnimation(res.state.p2.displayAnim);
        if (res.state.p2.moveTotal > 0) s.p2Clock.setNormalizedProgress(res.state.p2.moveFrame / res.state.p2.moveTotal);
        else s.p2Clock.step(FIXED_DT * 1000);
      }

      for (var i = 0; i < res.events.length; i++) {
        pushEventLog(res.events[i]);
      }
      updateTimelineUI();
    }

    // ---------------- Canvas Rendering ----------------

    function syncCanvasSize() {
      var canvas = s.refs.canvas;
      var wrap = s.refs.stageWrap;
      if (!canvas || !wrap) return { w: 800, h: 450, dpr: 1 };
      var rect = wrap.getBoundingClientRect ? wrap.getBoundingClientRect() : null;
      var w = Math.max(320, Math.round((rect && rect.width) || 800));
      var h = Math.max(240, Math.round((rect && rect.height) || 450));
      var dpr = Math.max(1, Math.min(MAX_DPR, root.devicePixelRatio || 1));
      if (canvas.width !== Math.round(w * dpr) || canvas.height !== Math.round(h * dpr)) {
        canvas.width = Math.round(w * dpr);
        canvas.height = Math.round(h * dpr);
      }
      return { w: w, h: h, dpr: dpr };
    }

    function renderFighterSprite(ctx, fighter, clock, asset, pt, groundY) {
      Render2D.drawGroundShadow(ctx, pt.x, groundY, 44 * pt.zoom, fighter.y * pt.zoom, { maxHeight: 320 * pt.zoom });
      if (asset && asset.source) {
        if (asset.isSingleImage) {
          var baseScale = (fighter.archetype === 'heavy' ? 1.08 : (fighter.archetype === 'rushdown' ? 0.90 : 0.98)) * pt.zoom;
          var drawH = 148 * baseScale;
          var aspect = asset.height > 0 ? asset.width / asset.height : 1;
          var drawW = drawH * Math.max(0.5, Math.min(1.6, aspect));
          var squashY = fighter.state === 'crouch' ? 0.72 : (fighter.state === 'attack' && fighter.movePhase === 'active' ? 1.06 : 1.0);
          var squashX = fighter.state === 'crouch' ? 1.18 : (fighter.state === 'attack' && fighter.movePhase === 'active' ? 1.12 : 1.0);
          Render2D.drawPetFrame(ctx, asset.source, {
            x: pt.x, y: pt.y, width: drawW, height: drawH,
            facing: fighter.facing, squashX: squashX, squashY: squashY,
            flashAlpha: fighter.flashFrames > 0 ? 0.75 : 0
          });
          return { x: pt.x - (drawW * squashX) / 2, y: pt.y - drawH * squashY, w: drawW * squashX, h: drawH * squashY };
        }
        var frame = clock.getCurrentFrame();
        var sheetEntry = (frame.sheet && asset.sheets && asset.sheets[frame.sheet]) || asset.primary || asset;
        var sheetScale = (fighter.archetype === 'heavy' ? 0.92 : 0.78) * pt.zoom;
        var dw = frame.sw * sheetScale;
        var dh = frame.sh * sheetScale;
        Render2D.drawPetFrame(ctx, {
          image: sheetEntry.source,
          sx: frame.sx, sy: frame.sy, sw: frame.sw, sh: frame.sh
        }, {
          x: pt.x, y: pt.y, scale: sheetScale,
          facing: fighter.facing,
          flashAlpha: fighter.flashFrames > 0 ? 0.75 : 0
        });
        return { x: pt.x - dw / 2, y: pt.y - dh, w: dw, h: dh };
      }
      return drawProceduralFighter(ctx, pt, fighter, s.timeSec);
    }

    function drawPreviewMode(ctx, sz) {
      var groundY = Math.round(sz.h * 0.78);
      var cx = Math.round(sz.w / 2);
      drawArenaBackground(ctx, sz.w, sz.h, groundY, null);

      if (!s.previewClock) return;
      var fr = s.previewClock.getCurrentFrame();
      var asset = s.p1Asset;
      Render2D.drawGroundShadow(ctx, cx, groundY, 54, 0, { maxHeight: 320 });

      var spriteRect = null;
      if (asset && asset.source) {
        if (asset.isSingleImage) {
          var drawH = Math.min(260, sz.h * 0.56);
          var aspect = asset.height > 0 ? asset.width / asset.height : 1;
          var drawW = drawH * Math.max(0.5, Math.min(1.6, aspect));
          Render2D.drawPetFrame(ctx, asset.source, {
            x: cx, y: groundY, width: drawW, height: drawH, facing: s.previewFacing
          });
          spriteRect = { x: cx - drawW / 2, y: groundY - drawH, w: drawW, h: drawH };
        } else {
          var sheetEntry = (fr.sheet && asset.sheets && asset.sheets[fr.sheet]) || asset.primary || asset;
          var scale = Math.min(1.45, Math.max(0.75, (sz.h * 0.58) / Math.max(1, fr.sh)));
          var dw = fr.sw * scale;
          var dh = fr.sh * scale;
          Render2D.drawPetFrame(ctx, {
            image: sheetEntry.source,
            sx: fr.sx, sy: fr.sy, sw: fr.sw, sh: fr.sh
          }, {
            x: cx, y: groundY, scale: scale, facing: s.previewFacing
          });
          spriteRect = { x: cx - dw / 2, y: groundY - dh, w: dw, h: dh };
        }
      } else {
        spriteRect = drawProceduralFighter(ctx, { x: cx, y: groundY, zoom: 1.35 }, {
          archetype: s.p1Profile ? s.p1Profile.combat.archetype : 'shoto',
          facing: s.previewFacing,
          state: 'idle',
          flashFrames: 0
        }, s.timeSec);
      }

      if (s.layers.showFrameBorder && spriteRect) {
        ctx.save();
        if (typeof ctx.setLineDash === 'function') ctx.setLineDash([6, 4]);
        ctx.strokeStyle = 'rgba(96, 165, 250, 0.9)';
        ctx.lineWidth = 1.5;
        ctx.strokeRect(spriteRect.x, spriteRect.y, spriteRect.w, spriteRect.h);
        if (typeof ctx.setLineDash === 'function') ctx.setLineDash([]);
        ctx.restore();
      }
      if (s.layers.showAnchor && typeof ctx.moveTo === 'function' && typeof ctx.lineTo === 'function') {
        ctx.save();
        ctx.strokeStyle = '#22d3ee';
        ctx.lineWidth = 1.5;
        ctx.beginPath();
        ctx.moveTo(cx - 20, groundY);
        ctx.lineTo(cx + 20, groundY);
        ctx.moveTo(cx, groundY - 12);
        ctx.lineTo(cx, groundY + 12);
        ctx.stroke();
        ctx.restore();
      }

      // Live frame metadata overlay
      ctx.save();
      ctx.fillStyle = 'rgba(10, 14, 24, 0.78)';
      ctx.fillRect(14, 14, Math.min(sz.w - 28, 430), 66);
      ctx.strokeStyle = fr.isFallback ? '#f59e0b' : 'rgba(56, 189, 248, 0.45)';
      ctx.lineWidth = 1;
      ctx.strokeRect(14, 14, Math.min(sz.w - 28, 430), 66);
      ctx.font = 'bold 12px monospace';
      ctx.fillStyle = fr.isFallback ? '#fbbf24' : '#e2e8f0';
      ctx.textAlign = 'left';
      ctx.textBaseline = 'top';
      var line1 = fr.requestedAnimation + ' -> ' + fr.resolvedAnimation + (fr.isFallback ? ' [FALLBACK]' : '');
      var line2 = 'sheet: ' + (fr.sheet || 'base') + ' | row: ' + fr.row + ' col: ' + fr.col +
        ' | f ' + (fr.frameIndex + 1) + '/' + fr.frameCount + ' (' + Math.round(fr.durationMs) + 'ms)';
      var line3 = 'cell: ' + fr.sw + 'x' + fr.sh + ' | loop: ' + (fr.loop ? 'yes' : 'no') + ' | facing: ' + (s.previewFacing === 1 ? 'R' : 'L');
      ctx.fillText(line1, 24, 22);
      ctx.font = '11px monospace';
      ctx.fillStyle = '#cbd5e1';
      ctx.fillText(line2, 24, 41);
      ctx.fillStyle = '#94a3b8';
      ctx.fillText(line3, 24, 58);
      ctx.restore();
    }

    function drawFrame() {
      var canvas = s.refs.canvas;
      if (!canvas || typeof canvas.getContext !== 'function') return;
      var ctx = canvas.getContext('2d');
      if (!ctx) return;
      var sz = syncCanvasSize();
      ctx.save();
      if (typeof ctx.setTransform === 'function') ctx.setTransform(sz.dpr, 0, 0, sz.dpr, 0, 0);

      if (s.mode === 'preview') {
        drawPreviewMode(ctx, sz);
        ctx.restore();
        return;
      }

      var groundY = Math.round(sz.h * 0.84);
      var toScreen = function (wx, wy) {
        return s.camera.worldToScreen(wx, wy, sz.w, sz.h, groundY);
      };
      drawArenaBackground(ctx, sz.w, sz.h, groundY, s.camera.getState());
      s.camera.drawSuperOverlay(ctx, sz.w, sz.h, groundY);

      if (s.match) {
        var st = s.match.getState();
        var spriteRects = {};
        spriteRects.p1 = renderFighterSprite(ctx, st.p1, s.p1Clock, s.p1Asset, toScreen(st.p1.x, st.p1.y), groundY);
        if (st.p2.enabled !== false) {
          spriteRects.p2 = renderFighterSprite(ctx, st.p2, s.p2Clock, s.p2Asset, toScreen(st.p2.x, st.p2.y), groundY);
        }
        s.fx.drawProjectiles(ctx, st.projectiles, toScreen);
        s.fx.drawWorld(ctx, toScreen);

        var anyBoxLayer = s.layers.showPushbox || s.layers.showHurtbox || s.layers.showHitbox ||
          s.layers.showProjectiles || s.layers.showAnchor || s.layers.showFrameBorder || s.layers.showFrameBadge;

        var selectedBox = null;
        if (s.editorPlugin && typeof s.editorPlugin.getSelectedBox === 'function') {
          selectedBox = s.editorPlugin.getSelectedBox();
        }

        Render2D.drawFighterHUD(ctx, sz.w, sz.h, st, {
          showInputHistory: s.layers.showInputHistory,
          showBoxes: anyBoxLayer ? {
            showPushbox: s.layers.showPushbox,
            showHurtbox: s.layers.showHurtbox,
            showHitbox: s.layers.showHitbox,
            showProjectiles: s.layers.showProjectiles,
            showAnchor: s.layers.showAnchor,
            showFrameBorder: s.layers.showFrameBorder,
            showFrameBadge: s.layers.showFrameBadge,
            spriteRects: spriteRects,
            selectedBox: selectedBox
          } : false,
          toScreen: toScreen
        });
      }
      ctx.restore();
    }

    function loop(ts) {
      if (s.disposed) return;
      if (!s.lastTs) s.lastTs = ts;
      var dt = Math.min(MAX_FRAME_DT, Math.max(0, (ts - s.lastTs) / 1000));
      s.lastTs = ts;
      if (!s.paused) {
        s.timeSec += dt * s.speedScale;
        s.accumulator += dt * s.speedScale;
        var steps = 0;
        while (s.accumulator >= FIXED_DT && steps < 4) {
          stepOneLogicFrame();
          s.accumulator -= FIXED_DT;
          steps += 1;
        }
      }
      drawFrame();
      s.rafId = root.requestAnimationFrame(loop);
    }

    // ---------------- UI Actions ----------------

    function setPaused(nextPaused) {
      s.paused = !!nextPaused;
      if (s.refs.pauseBtn) {
        s.refs.pauseBtn.textContent = s.paused ? tr('flabResume', 'Resume') : tr('flabPause', 'Pause');
        s.refs.pauseBtn.classList.toggle('is-active', s.paused);
      }
    }

    function stepSingleFrame() {
      if (!s.paused) setPaused(true);
      stepOneLogicFrame();
      drawFrame();
    }

    function setMode(nextMode) {
      s.mode = nextMode === 'preview' ? 'preview' : 'combat';
      if (s.refs.modeCombatBtn) s.refs.modeCombatBtn.classList.toggle('is-active', s.mode === 'combat');
      if (s.refs.modePreviewBtn) s.refs.modePreviewBtn.classList.toggle('is-active', s.mode === 'preview');
      if (s.refs.previewBar) s.refs.previewBar.hidden = s.mode !== 'preview';
      if (s.mode === 'preview' && s.previewClock) {
        s.previewClock.setAnimation(s.previewAnim || 'fight-idle', { restart: true });
      }
      updateTimelineUI();
      drawFrame();
    }

    function previewAnimation(animName) {
      s.previewAnim = animName || 'fight-idle';
      if (s.p1Profile) {
        s.previewClock = Runtime.createSpriteClock(s.p1Profile, { initialAnimation: s.previewAnim });
      }
      if (s.refs.previewAnimSel) s.refs.previewAnimSel.value = s.previewAnim;
      setMode('preview');
    }

    function handleFullHp() {
      if (!s.match) return;
      var stNow = s.match.getState();
      if (stNow.phase !== 'fighting' && typeof s.match.setTrainingMode === 'function') {
        s.match.setTrainingMode(true);
      }
      var fs = s.match.getFighters();
      [fs.p1, fs.p2].forEach(function (f) {
        if (!f) return;
        f.hp = f.maxHp;
        f.damageLagHp = f.maxHp;
        if (f.state === 'ko' || f.state === 'victory') {
          f.state = 'idle';
          f.stateFrame = 0;
          f.stateTimer = 0;
          f.koTimer = 0;
        }
        f.move = null;
        f.moveFrame = 0;
      });
      drawFrame();
    }

    function handleResetRound() {
      if (!s.match) return;
      var stNow = s.match.getState();
      if (stNow.phase === 'match_end' && typeof s.match.resetMatch === 'function') {
        s.match.resetMatch();
      } else {
        s.match.resetRound(false);
      }
      drawFrame();
    }

    function castSkillNow(skillId) {
      if (!skillId) return;
      s.selectedSkillId = skillId;
      if (s.mode !== 'combat') setMode('combat');
      if (s.match) {
        s.match.forceSkill('p1', skillId, { ignoreMeter: true, allowInterrupt: true });
        if (s.p1Clock) {
          var stNow = s.match.getState();
          s.p1Clock.setAnimation(stNow.p1.displayAnim, { restart: true });
        }
        s.loopCast.counter = 0;
        drawFrame();
      }
      renderSkillsTab();
      updateTimelineUI();
    }

    function toggleFullscreen(forceVal) {
      s.fullscreen = forceVal !== undefined ? !!forceVal : !s.fullscreen;
      if (document.body && document.body.classList) {
        document.body.classList.toggle('flab-stage-fullscreen', s.fullscreen);
      }
      if (s.refs.fsExitBtn) s.refs.fsExitBtn.hidden = !s.fullscreen;
      if (s.refs.fsBtn) s.refs.fsBtn.classList.toggle('is-active', s.fullscreen);
      drawFrame();
    }

    function setActiveTab(tabId) {
      s.activeTab = tabId;
      var btns = s.refs.tabBtns || {};
      Object.keys(btns).forEach(function (k) {
        btns[k].classList.toggle('is-active', k === tabId);
        btns[k].setAttribute('aria-selected', k === tabId ? 'true' : 'false');
      });
      var panes = s.refs.tabPanes || {};
      Object.keys(panes).forEach(function (k) {
        panes[k].hidden = k !== tabId;
      });
      if (tabId === 'skills') renderSkillsTab();
      else if (tabId === 'dummy') renderDummyTab();
      else if (tabId === 'hits') renderHitsTab();
      else if (tabId === 'qa') renderQaTab();
      else if (tabId === 'tune' && s.editorPlugin && typeof s.editorPlugin.onActivate === 'function') {
        s.editorPlugin.onActivate();
      }
    }

    function updateGamepadBadge() {
      var badge = s.refs.gpBadge;
      if (!badge) return;
      var count = s.connectedGamepads.length;
      badge.textContent = count > 0
        ? (tr('flabGamepadCount', 'Pad') + ' #' + s.connectedGamepads[0].index + (count > 1 ? (' (+' + (count - 1) + ')') : ''))
        : tr('flabNoGamepad', 'No Pad');
      badge.classList.toggle('is-connected', count > 0);
    }

    async function refreshCatalog(selectKey) {
      var cat = await packApi.loadHostPetCatalog({ tempPacks: s.tempPacks });
      if (s.disposed) return;
      s.catalog = cat;
      if (selectKey && cat.all.some(function (x) { return x.key === selectKey; })) {
        s.p1Key = selectKey;
      } else if (!cat.all.some(function (x) { return x.key === s.p1Key; })) {
        s.p1Key = (cat.all[0] && cat.all[0].key) || 'builtin-tinylab';
      }
      renderPetSelectors();
      rebuildMatch(false);
    }

    async function handleZipFileLoad(file) {
      try {
        var entry = await packApi.loadZipFile(file, file && file.name, { runtime: Runtime });
        if (s.disposed) { packApi.revokeEntry(entry); return; }
        s.tempPacks.unshift(entry);
        await refreshCatalog(entry.key);
        notify(tr('flabPackLoaded', 'Loaded temporary pack: ') + entry.label, 'success');
      } catch (err) {
        notify(tr('flabPackLoadFailed', 'Pack load failed: ') + (err && err.message ? err.message : String(err)), 'error');
      }
    }

    async function handleFolderLoad(files) {
      try {
        var entry = await packApi.loadFolderFiles(files, { runtime: Runtime });
        if (s.disposed) { packApi.revokeEntry(entry); return; }
        s.tempPacks.unshift(entry);
        await refreshCatalog(entry.key);
        notify(tr('flabPackLoaded', 'Loaded temporary pack: ') + entry.label, 'success');
      } catch (err) {
        notify(tr('flabPackLoadFailed', 'Pack load failed: ') + (err && err.message ? err.message : String(err)), 'error');
      }
    }

    function removeTempPack(key) {
      var idx = -1;
      for (var i = 0; i < s.tempPacks.length; i++) {
        if (s.tempPacks[i].key === key) { idx = i; break; }
      }
      if (idx < 0) return;
      var removed = s.tempPacks.splice(idx, 1)[0];
      packApi.revokeEntry(removed);
      if (s.p2Key === key) s.p2Key = '__mirror__';
      refreshCatalog();
    }

    // ---------------- Key Remap Modal (scoped inside .flab-root) ----------------

    function closeRemapModal() {
      s.remapCapturing = false;
      if (s.remapCleanup) { s.remapCleanup(); s.remapCleanup = null; }
      if (s.remapModal && s.remapModal.parentNode) {
        s.remapModal.parentNode.removeChild(s.remapModal);
      }
      s.remapModal = null;
    }

    function openRemapModal() {
      closeRemapModal();
      var overlay = el('div', 'flab-modal');
      var card = el('div', 'flab-modal-card');
      var head = el('div', 'flab-modal-head');
      head.appendChild(el('div', 'flab-modal-title', tr('flabRemapTitle', 'P1 Key & Gamepad Remap')));
      var closeBtn = el('button', 'flab-btn', tr('flabClose', 'Close'));
      closeBtn.type = 'button';
      closeBtn.addEventListener('click', closeRemapModal);
      head.appendChild(closeBtn);
      card.appendChild(head);

      var hint = el('div', 'flab-hint', tr('flabRemapHint', 'Click any action to rebind a key. Press Esc to cancel capture. Changes save locally and update Skills notation live.'));
      card.appendChild(hint);

      var capturing = null;
      var kbTitle = el('div', 'flab-section-label', tr('flabRemapKeyboard', 'Keyboard P1'));
      card.appendChild(kbTitle);
      var kbGrid = el('div', 'flab-remap-grid');
      card.appendChild(kbGrid);

      function renderKbGrid() {
        clearEl(kbGrid);
        REMAP_ACTIONS.forEach(function (act) {
          var btn = el('button', 'flab-remap-item');
          btn.type = 'button';
          var isCap = capturing === act;
          if (isCap) btn.classList.add('is-capturing');
          btn.appendChild(el('span', 'flab-remap-act', act));
          btn.appendChild(el('span', 'flab-remap-key', isCap ? '...' : firstBoundKey(s.keyMaps['keyboard-p1'], act)));
          btn.addEventListener('click', function () {
            capturing = act;
            s.remapCapturing = true;
            renderKbGrid();
          });
          kbGrid.appendChild(btn);
        });
      }
      renderKbGrid();

      var onCapKey = function (e) {
        if (!capturing) return;
        e.preventDefault();
        if (typeof e.stopImmediatePropagation === 'function') e.stopImmediatePropagation();
        else if (typeof e.stopPropagation === 'function') e.stopPropagation();
        if (e.code === 'Escape' || e.key === 'Escape') {
          capturing = null;
          s.remapCapturing = false;
          renderKbGrid();
          return;
        }
        s.keyMaps['keyboard-p1'][capturing] = [e.code];
        capturing = null;
        s.remapCapturing = false;
        savePersistedKeyMaps(s.keyMaps);
        if (s.p1Device) s.p1Device.setKeyMap(s.keyMaps['keyboard-p1']);
        renderKbGrid();
        renderSkillsTab();
      };
      root.addEventListener('keydown', onCapKey, true);

      var gpTitle = el('div', 'flab-section-label', tr('flabRemapGamepad', 'Gamepad Button Indices (comma-separated)'));
      card.appendChild(gpTitle);
      var gpGrid = el('div', 'flab-remap-grid');
      REMAP_ACTIONS.forEach(function (act) {
        var row = el('label', 'flab-remap-gp-row');
        row.appendChild(el('span', 'flab-remap-act', act));
        var inp = el('input', 'flab-input flab-input-xs');
        inp.type = 'text';
        var cur = s.keyMaps.gamepad[act] || [];
        inp.value = Array.isArray(cur) ? cur.join(',') : String(cur);
        inp.addEventListener('change', function () {
          var nums = inp.value.split(',').map(function (x) { return Number(x.trim()); }).filter(function (n) { return isFinite(n) && n >= 0; });
          s.keyMaps.gamepad[act] = nums;
          savePersistedKeyMaps(s.keyMaps);
          if (s.gamepadDevice) s.gamepadDevice.setKeyMap(s.keyMaps.gamepad);
        });
        row.appendChild(inp);
        gpGrid.appendChild(row);
      });
      card.appendChild(gpGrid);

      var foot = el('div', 'flab-modal-foot');
      var resetBtn = el('button', 'flab-btn', tr('flabRemapReset', 'Reset Defaults'));
      resetBtn.type = 'button';
      resetBtn.addEventListener('click', function () {
        s.keyMaps = {
          'keyboard-p1': cloneKeyMap(InputCore.DEFAULT_KEY_MAPS['keyboard-p1']),
          gamepad: cloneKeyMap(InputCore.DEFAULT_KEY_MAPS.gamepad)
        };
        savePersistedKeyMaps(s.keyMaps);
        if (s.p1Device) s.p1Device.setKeyMap(s.keyMaps['keyboard-p1']);
        if (s.gamepadDevice) s.gamepadDevice.setKeyMap(s.keyMaps.gamepad);
        renderKbGrid();
        renderSkillsTab();
        openRemapModal();
      });
      foot.appendChild(resetBtn);
      card.appendChild(foot);

      overlay.appendChild(card);
      overlay.addEventListener('click', function (e) { if (e.target === overlay) closeRemapModal(); });
      s.refs.root.appendChild(overlay);
      s.remapModal = overlay;
      s.remapCleanup = function () {
        root.removeEventListener('keydown', onCapKey, true);
      };
    }

    // ---------------- Renderers for Controls & Side Tabs ----------------

    function populatePetSelect(sel, includeMirror) {
      if (!sel) return;
      clearEl(sel);
      if (includeMirror) {
        var mirrorOpt = el('option', '', tr('flabDummyMirror', 'Mirror current P1 pack'));
        mirrorOpt.value = '__mirror__';
        sel.appendChild(mirrorOpt);
      }
      var groups = [
        { label: tr('flabGroupTemp', 'Temporary (Memory)'), items: s.catalog.temp || [] },
        { label: tr('flabGroupCustom', 'Custom (.codex-pet)'), items: s.catalog.custom || [] },
        { label: tr('flabGroupInstances', 'Stage Instances'), items: s.catalog.instances || [] },
        { label: tr('flabGroupBuiltin', 'Built-in'), items: s.catalog.builtins || [] }
      ];
      groups.forEach(function (g) {
        if (!g.items.length) return;
        var og = el('optgroup');
        og.label = g.label;
        g.items.forEach(function (it) {
          var opt = el('option', '', it.label + ' [' + (it.archetype || 'shoto') + ']');
          opt.value = it.key;
          og.appendChild(opt);
        });
        sel.appendChild(og);
      });
    }

    function renderPetSelectors() {
      populatePetSelect(s.refs.p1Select, false);
      if (s.refs.p1Select) s.refs.p1Select.value = s.p1Key;
      if (s.refs.removeTempBtn) {
        var cur = findEntryByKey(s.p1Key);
        s.refs.removeTempBtn.hidden = !(cur && cur.isTemp);
      }
      populatePetSelect(s.refs.dummyCharSel, true);
      if (s.refs.dummyCharSel) s.refs.dummyCharSel.value = s.p2Key;
    }

    function renderPreviewTrackSelect() {
      var sel = s.refs.previewAnimSel;
      if (!sel || !s.p1Profile) return;
      clearEl(sel);
      var list = Runtime.listAnimations ? Runtime.listAnimations(s.p1Profile) : [];
      var seen = {};
      list.forEach(function (a) {
        seen[a.name] = true;
        var o = el('option', '', a.name + ' (' + (a.sheet || 'base') + ' · ' + a.frames + 'f)');
        o.value = a.name;
        sel.appendChild(o);
      });
      var recs = packApi.RECOMMENDED_COMBAT_ANIMS || [];
      recs.forEach(function (name) {
        if (seen[name]) return;
        seen[name] = true;
        var sp = Runtime.getAnimationSpec(s.p1Profile, name);
        var o = el('option', '', name + (sp.isFallback ? (' → ' + sp.name + ' [FALLBACK]') : ''));
        o.value = name;
        sel.appendChild(o);
      });
      sel.value = s.previewAnim;
    }

    function updateTimelineUI() {
      var bar = s.refs.timelineTrack;
      var status = s.refs.timelineStatus;
      if (!bar || !status) return;
      clearEl(bar);

      if (s.mode === 'preview' && s.previewClock) {
        var pfr = s.previewClock.getCurrentFrame();
        var pct = pfr.frameCount > 0 ? ((pfr.frameIndex + 0.5) / pfr.frameCount) * 100 : 0;
        var track = el('div', 'flab-tl-seg flab-tl-preview');
        track.style.width = '100%';
        bar.appendChild(track);
        var headP = el('div', 'flab-tl-playhead');
        headP.style.left = pct.toFixed(1) + '%';
        bar.appendChild(headP);
        clearEl(status);
        status.appendChild(el('span', 'flab-tl-item', 'PREVIEW | ' + pfr.requestedAnimation + ' → ' + pfr.resolvedAnimation));
        status.appendChild(el('span', 'flab-tl-item', (pfr.sheet || 'base') + ' [' + pfr.row + ',' + pfr.col + '] f' + (pfr.frameIndex + 1) + '/' + pfr.frameCount));
        if (pfr.isFallback) {
          status.appendChild(el('span', 'flab-badge is-warn', 'FALLBACK → ' + pfr.resolvedAnimation));
        }
        return;
      }

      if (!s.match || !s.p1Profile) return;
      var st = s.match.getState();
      var p1 = st.p1;
      var activeSkill = p1.moveId ? findSkillById(s.p1Profile, p1.moveId) : findSkillById(s.p1Profile, s.selectedSkillId);
      var fd = (activeSkill && activeSkill.frameData) || {};
      var su = Math.max(0, Number(p1.moveId ? p1.moveStartup : fd.startup) || 0);
      var ac = Math.max(0, Number(p1.moveId ? p1.moveActive : fd.active) || 0);
      var rc = Math.max(0, Number(p1.moveId ? p1.moveRecovery : fd.recovery) || 0);
      var total = Math.max(1, su + ac + rc);

      if (activeSkill) {
        var sSeg = el('div', 'flab-tl-seg is-startup');
        sSeg.style.width = ((su / total) * 100).toFixed(2) + '%';
        sSeg.title = 'Startup ' + su + 'f';
        var aSeg = el('div', 'flab-tl-seg is-active');
        aSeg.style.width = ((ac / total) * 100).toFixed(2) + '%';
        aSeg.title = 'Active ' + ac + 'f';
        var rSeg = el('div', 'flab-tl-seg is-recovery');
        rSeg.style.width = ((rc / total) * 100).toFixed(2) + '%';
        rSeg.title = 'Recovery ' + rc + 'f';
        bar.appendChild(sSeg);
        bar.appendChild(aSeg);
        bar.appendChild(rSeg);

        var inv = Array.isArray(fd.invulnFrames) && fd.invulnFrames.length >= 2 ? fd.invulnFrames : null;
        if (inv) {
          var invBar = el('div', 'flab-tl-overlay is-invuln');
          invBar.style.left = (Math.max(0, (inv[0] - 1) / total) * 100).toFixed(2) + '%';
          invBar.style.width = (Math.min(1, (inv[1] - inv[0] + 1) / total) * 100).toFixed(2) + '%';
          invBar.title = 'Invuln ' + inv[0] + '-' + inv[1] + 'f';
          bar.appendChild(invBar);
        }
        var arm = Array.isArray(fd.armorFrames) && fd.armorFrames.length >= 2 ? fd.armorFrames : null;
        if (arm) {
          var armBar = el('div', 'flab-tl-overlay is-armor');
          armBar.style.left = (Math.max(0, (arm[0] - 1) / total) * 100).toFixed(2) + '%';
          armBar.style.width = (Math.min(1, (arm[1] - arm[0] + 1) / total) * 100).toFixed(2) + '%';
          armBar.title = 'Armor ' + arm[0] + '-' + arm[1] + 'f';
          bar.appendChild(armBar);
        }
        if (p1.moveId && p1.moveTotal > 0) {
          var head = el('div', 'flab-tl-playhead');
          head.style.left = (Math.min(1, Math.max(0, p1.moveFrame / total)) * 100).toFixed(2) + '%';
          bar.appendChild(head);
        }
      }

      var curFrame = s.p1Clock ? s.p1Clock.getCurrentFrame() : null;
      var animSpec = curFrame || (activeSkill && activeSkill.animation ? Runtime.getAnimationSpec(s.p1Profile, activeSkill.animation) : null);
      clearEl(status);
      status.appendChild(el('span', 'flab-tl-item', p1.state.toUpperCase()));
      if (activeSkill) {
        status.appendChild(el('span', 'flab-tl-item', activeSkill.name || activeSkill.id));
      }
      if (p1.moveId) {
        status.appendChild(el('span', 'flab-tl-item', 'f' + p1.moveFrame + '/' + p1.moveTotal + ' (' + (p1.movePhase || '-') + ')'));
      } else if (activeSkill) {
        status.appendChild(el('span', 'flab-tl-item', 'S' + su + '/A' + ac + '/R' + rc + ' (' + total + 'f)'));
      }
      if (animSpec) {
        var reqName = animSpec.requestedAnimation || animSpec.requestedName || p1.displayAnim;
        var resName = animSpec.resolvedAnimation || animSpec.name;
        var shKey = animSpec.sheet || 'base';
        var rowC = animSpec.row || 0;
        var colC = animSpec.col || 0;
        status.appendChild(el('span', 'flab-tl-item', reqName + ' → ' + resName));
        status.appendChild(el('span', 'flab-tl-item', shKey + ' [' + rowC + ',' + colC + ']'));
        if (animSpec.isFallback) {
          status.appendChild(el('span', 'flab-badge is-warn', 'FALLBACK → ' + resName));
        }
      }
    }

    function renderSkillsTab() {
      var pane = s.refs.tabPanes && s.refs.tabPanes.skills;
      if (!pane || !s.p1Profile) return;
      clearEl(pane);

      // Category filter chips
      var catBar = el('div', 'flab-chips');
      SKILL_CATEGORIES.forEach(function (cat) {
        var label = cat === 'all' ? tr('flabCatAll', 'All') : cat.charAt(0).toUpperCase() + cat.slice(1);
        var btn = el('button', 'flab-chip' + (s.skillCategory === cat ? ' is-active' : ''), label);
        btn.type = 'button';
        btn.addEventListener('click', function () {
          s.skillCategory = cat;
          renderSkillsTab();
        });
        catBar.appendChild(btn);
      });
      pane.appendChild(catBar);

      // Search + Loop cast bar
      var ctrlRow = el('div', 'flab-skills-controls');
      var searchInp = el('input', 'flab-input');
      searchInp.type = 'search';
      searchInp.placeholder = tr('flabSkillSearch', 'Search skills...');
      searchInp.value = s.skillSearch;
      searchInp.addEventListener('input', function () {
        s.skillSearch = searchInp.value;
        renderSkillListOnly();
      });
      ctrlRow.appendChild(searchInp);

      var loopWrap = el('div', 'flab-loop-row');
      var loopLbl = el('label', 'flab-check');
      var loopChk = document.createElement('input');
      loopChk.type = 'checkbox';
      loopChk.checked = s.loopCast.enabled;
      loopChk.addEventListener('change', function () {
        s.loopCast.enabled = loopChk.checked;
        s.loopCast.counter = 0;
      });
      loopLbl.appendChild(loopChk);
      loopLbl.appendChild(el('span', '', tr('flabLoopCast', 'Loop selected')));
      loopWrap.appendChild(loopLbl);

      var intInp = el('input', 'flab-input flab-input-xs');
      intInp.type = 'number';
      intInp.min = '15';
      intInp.max = '300';
      intInp.value = String(s.loopCast.intervalFrames);
      intInp.title = tr('flabLoopInterval', 'Interval (frames)');
      intInp.addEventListener('change', function () {
        var n = Math.round(Number(intInp.value) || 60);
        s.loopCast.intervalFrames = Math.max(15, Math.min(300, n));
        intInp.value = String(s.loopCast.intervalFrames);
      });
      loopWrap.appendChild(intInp);
      loopWrap.appendChild(el('span', 'flab-muted', 'f'));
      ctrlRow.appendChild(loopWrap);
      pane.appendChild(ctrlRow);

      var listWrap = el('div', 'flab-skill-list');
      pane.appendChild(listWrap);

      function renderSkillListOnly() {
        clearEl(listWrap);
        var q = String(s.skillSearch || '').trim().toLowerCase();
        var skills = s.p1Profile.skills || [];
        var shown = 0;
        for (var i = 0; i < skills.length; i++) {
          var sk = skills[i];
          if (!sk) continue;
          if (s.skillCategory !== 'all' && sk.category !== s.skillCategory) continue;
          if (q) {
            var hay = ((sk.name || '') + ' ' + (sk.id || '') + ' ' + (sk.animation || '')).toLowerCase();
            if (hay.indexOf(q) < 0) continue;
          }
          shown += 1;
          var card = el('div', 'flab-skill-card' + (s.selectedSkillId === sk.id ? ' is-selected' : ''));
          (function (skill) {
            card.addEventListener('click', function (e) {
              if (e.target && e.target.closest && e.target.closest('button')) return;
              s.selectedSkillId = skill.id;
              updateTimelineUI();
              renderSkillListOnly();
            });
          })(sk);

          var head = el('div', 'flab-skill-head');
          head.appendChild(el('span', 'flab-skill-name', sk.name || sk.id));
          head.appendChild(el('span', 'flab-badge cat-' + (sk.category || 'normal'), sk.category || 'normal'));
          card.appendChild(head);

          var metaRow = el('div', 'flab-skill-meta');
          metaRow.appendChild(el('span', 'flab-mono', sk.id));
          var animName = sk.animation || 'idle';
          var spec = Runtime.getAnimationSpec(s.p1Profile, animName);
          metaRow.appendChild(el('span', 'flab-mono', 'anim: ' + animName));
          if (spec.isFallback) {
            metaRow.appendChild(el('span', 'flab-badge is-warn', 'FALLBACK → ' + spec.name));
          }
          card.appendChild(metaRow);

          // 3-format command notation
          var cmdBox = el('div', 'flab-cmd-box');
          var r1 = el('div', 'flab-cmd-row');
          r1.appendChild(el('span', 'flab-cmd-lbl', tr('flabCmdNum', 'Num')));
          r1.appendChild(el('span', 'flab-mono', formatNotation(sk.input, sk)));
          var r2 = el('div', 'flab-cmd-row');
          r2.appendChild(el('span', 'flab-cmd-lbl', tr('flabCmdDir', 'Dir')));
          r2.appendChild(el('span', '', formatArrows(sk.input, sk)));
          var r3 = el('div', 'flab-cmd-row');
          r3.appendChild(el('span', 'flab-cmd-lbl', tr('flabCmdKey', 'Key')));
          r3.appendChild(el('span', 'flab-mono is-key', formatMappedKeys(sk.input, s.keyMaps['keyboard-p1'], sk)));
          cmdBox.appendChild(r1);
          cmdBox.appendChild(r2);
          cmdBox.appendChild(r3);
          card.appendChild(cmdBox);

          // One-line numerical summary
          var fd = sk.frameData || {};
          var su = Number(fd.startup || 0);
          var ac = Number(fd.active || 0);
          var rc = Number(fd.recovery || 0);
          var tot = su + ac + rc;
          var hit = sk.hit || {};
          var cancels = Array.isArray(sk.cancelInto) && sk.cancelInto.length ? sk.cancelInto.join('/') : '—';
          var summary = 'S' + su + '/A' + ac + '/R' + rc + ' (' + tot + 'f) · ' +
            (hit.damage || 0) + '/' + (hit.chipDamage || 0) + ' · ' +
            (hit.level || 'mid') + ' · m:' + (sk.meterCost || 0) + ' · c:' + cancels;
          card.appendChild(el('div', 'flab-skill-summary flab-mono', summary));

          var actions = el('div', 'flab-skill-actions');
          var castBtn = el('button', 'flab-btn is-primary', tr('flabCast', 'Cast'));
          castBtn.type = 'button';
          var prevBtn = el('button', 'flab-btn', tr('flabPreviewAnim', 'Preview Anim'));
          prevBtn.type = 'button';
          (function (skill) {
            castBtn.addEventListener('click', function () { castSkillNow(skill.id); });
            prevBtn.addEventListener('click', function () { previewAnimation(skill.animation || 'idle'); });
          })(sk);
          actions.appendChild(castBtn);
          actions.appendChild(prevBtn);
          card.appendChild(actions);

          listWrap.appendChild(card);
        }
        if (shown === 0) {
          listWrap.appendChild(el('div', 'flab-empty', tr('flabNoSkills', 'No matching skills')));
        }
      }
      renderSkillListOnly();

      // Bottom collapsible All Animation Tracks browser
      var details = document.createElement('details');
      details.className = 'flab-anim-browser';
      var sum = document.createElement('summary');
      sum.textContent = tr('flabAllTracks', 'All Animation Tracks');
      details.appendChild(sum);
      var trackList = el('div', 'flab-track-list');
      var allAnims = Runtime.listAnimations ? Runtime.listAnimations(s.p1Profile) : [];
      var seen = {};
      allAnims.forEach(function (a) {
        seen[a.name] = true;
        var row = el('button', 'flab-track-btn', a.name + ' (' + (a.sheet || 'base') + ' · ' + a.frames + 'f)');
        row.type = 'button';
        row.addEventListener('click', function () { previewAnimation(a.name); });
        trackList.appendChild(row);
      });
      (packApi.RECOMMENDED_COMBAT_ANIMS || []).forEach(function (name) {
        if (seen[name]) return;
        seen[name] = true;
        var sp = Runtime.getAnimationSpec(s.p1Profile, name);
        var row = el('button', 'flab-track-btn' + (sp.isFallback ? ' is-warn' : ''), name + (sp.isFallback ? (' → ' + sp.name + ' [FB]') : ''));
        row.type = 'button';
        row.addEventListener('click', function () { previewAnimation(name); });
        trackList.appendChild(row);
      });
      details.appendChild(trackList);
      pane.appendChild(details);
    }

    function renderDummyTab() {
      var pane = s.refs.tabPanes && s.refs.tabPanes.dummy;
      if (!pane) return;
      clearEl(pane);

      // Character & Visibility
      var grp1 = el('div', 'flab-panel-group');
      grp1.appendChild(el('div', 'flab-section-label', tr('flabDummyCharacter', 'Dummy Character')));
      var charSel = el('select', 'flab-select flab-w-full');
      populatePetSelect(charSel, true);
      charSel.value = s.p2Key;
      charSel.addEventListener('change', function () {
        s.p2Key = charSel.value;
        rebuildMatch(true);
      });
      s.refs.dummyCharSel = charSel;
      grp1.appendChild(charSel);

      var showLbl = el('label', 'flab-check');
      var showChk = document.createElement('input');
      showChk.type = 'checkbox';
      showChk.checked = s.dummyCfg.enabled;
      showChk.addEventListener('change', function () {
        s.dummyCfg.enabled = showChk.checked;
        applyDummyConfig();
        drawFrame();
      });
      showLbl.appendChild(showChk);
      showLbl.appendChild(el('span', '', tr('flabDummyShow', 'Show Dummy')));
      grp1.appendChild(showLbl);
      pane.appendChild(grp1);

      // Stance & Distance
      var grp2 = el('div', 'flab-panel-group');
      grp2.appendChild(el('div', 'flab-section-label', tr('flabDummyStance', 'Stance')));
      var stanceRow = el('div', 'flab-seg-row');
      [
        { id: 'stand', label: tr('flabStanceStand', 'Stand') },
        { id: 'crouch', label: tr('flabStanceCrouch', 'Crouch') },
        { id: 'jump', label: tr('flabStanceJump', 'Jump') }
      ].forEach(function (st) {
        var b = el('button', 'flab-btn' + (s.dummyCfg.stance === st.id ? ' is-active' : ''), st.label);
        b.type = 'button';
        b.addEventListener('click', function () {
          s.dummyCfg.stance = st.id;
          applyDummyConfig();
          renderDummyTab();
        });
        stanceRow.appendChild(b);
      });
      grp2.appendChild(stanceRow);

      grp2.appendChild(el('div', 'flab-section-label', tr('flabDummyDistance', 'Distance Presets')));
      var distRow = el('div', 'flab-chips');
      var distLabels = {
        close: tr('flabDistClose', 'Close'),
        mid: tr('flabDistMid', 'Mid'),
        far: tr('flabDistFar', 'Far'),
        'corner-left': tr('flabDistCornerL', 'Left Corner'),
        'corner-right': tr('flabDistCornerR', 'Right Corner')
      };
      DISTANCE_PRESETS.forEach(function (preset) {
        var b = el('button', 'flab-chip', distLabels[preset] || preset);
        b.type = 'button';
        b.addEventListener('click', function () {
          if (s.match) {
            s.match.setDistancePreset(preset);
            drawFrame();
          }
        });
        distRow.appendChild(b);
      });
      grp2.appendChild(distRow);
      pane.appendChild(grp2);

      // Guard 6-way
      var grp3 = el('div', 'flab-panel-group');
      grp3.appendChild(el('div', 'flab-section-label', tr('flabDummyGuard', 'Guard Policy')));
      var guardSel = el('select', 'flab-select flab-w-full');
      var guardLabels = {
        none: tr('flabGuardNone', 'None'),
        all: tr('flabGuardAll', 'Guard All'),
        after_first: tr('flabGuardAfterFirst', 'After First Hit'),
        high_only: tr('flabGuardHighOnly', 'High Only'),
        low_only: tr('flabGuardLowOnly', 'Low Only'),
        random: tr('flabGuardRandom', 'Random')
      };
      GUARD_MODES.forEach(function (gm) {
        var o = el('option', '', guardLabels[gm] || gm);
        o.value = gm;
        guardSel.appendChild(o);
      });
      guardSel.value = s.dummyCfg.guard;
      guardSel.addEventListener('change', function () {
        s.dummyCfg.guard = guardSel.value;
        applyDummyConfig();
      });
      grp3.appendChild(guardSel);
      pane.appendChild(grp3);

      // HP & Meter
      var grp4 = el('div', 'flab-panel-group');
      grp4.appendChild(el('div', 'flab-section-label', tr('flabDummyHpMeter', 'HP & Meter')));
      var refillLbl = el('label', 'flab-check');
      var refillChk = document.createElement('input');
      refillChk.type = 'checkbox';
      refillChk.checked = s.dummyCfg.autoRefillHp;
      refillChk.addEventListener('change', function () {
        s.dummyCfg.autoRefillHp = refillChk.checked;
        s.dummyCfg.infiniteMeter = refillChk.checked;
        applyDummyConfig();
        renderDummyTab();
      });
      refillLbl.appendChild(refillChk);
      refillLbl.appendChild(el('span', '', tr('flabAutoRefill', 'Auto refill HP & infinite meter')));
      grp4.appendChild(refillLbl);

      if (!s.dummyCfg.autoRefillHp) {
        var hpRow = el('div', 'flab-hp-row');
        var hpInp = el('input', 'flab-input flab-input-xs');
        hpInp.type = 'number';
        hpInp.min = '1';
        hpInp.max = '3000';
        hpInp.value = String(s.dummyCfg.fixedHp);
        hpInp.addEventListener('change', function () {
          var v = Math.max(1, Math.min(3000, Math.round(Number(hpInp.value) || 500)));
          s.dummyCfg.fixedHp = v;
          hpInp.value = String(v);
          applyDummyConfig();
          drawFrame();
        });
        hpRow.appendChild(el('span', 'flab-muted', tr('flabFixedHp', 'Fixed HP')));
        hpRow.appendChild(hpInp);
        FIXED_HP_PRESETS.forEach(function (val) {
          var chip = el('button', 'flab-chip', String(val));
          chip.type = 'button';
          chip.addEventListener('click', function () {
            s.dummyCfg.fixedHp = val;
            applyDummyConfig();
            renderDummyTab();
            drawFrame();
          });
          hpRow.appendChild(chip);
        });
        grp4.appendChild(hpRow);
      }

      var hpBtns = el('div', 'flab-seg-row');
      var fullHpBtn = el('button', 'flab-btn', tr('flabFullHp', 'Full HP'));
      fullHpBtn.type = 'button';
      fullHpBtn.addEventListener('click', handleFullHp);
      var resetRndBtn = el('button', 'flab-btn', tr('flabResetRound', 'Reset Round'));
      resetRndBtn.type = 'button';
      resetRndBtn.addEventListener('click', handleResetRound);
      hpBtns.appendChild(fullHpBtn);
      hpBtns.appendChild(resetRndBtn);
      grp4.appendChild(hpBtns);
      pane.appendChild(grp4);

      // Reversal & AI Sparring
      var grp5 = el('div', 'flab-panel-group');
      grp5.appendChild(el('div', 'flab-section-label', tr('flabReversalTitle', 'Reversal')));
      var revLbl = el('label', 'flab-check');
      var revChk = document.createElement('input');
      revChk.type = 'checkbox';
      revChk.checked = s.dummyCfg.reversal.enabled;
      revChk.addEventListener('change', function () {
        s.dummyCfg.reversal.enabled = revChk.checked;
        applyDummyConfig();
      });
      revLbl.appendChild(revChk);
      revLbl.appendChild(el('span', '', tr('flabReversalEnable', 'Enable reversal')));
      grp5.appendChild(revLbl);

      var trigRow = el('div', 'flab-trig-row');
      [
        { key: 'onWakeup', label: tr('flabRevWakeup', 'On Wakeup') },
        { key: 'onBlock', label: tr('flabRevBlock', 'On Block') },
        { key: 'onHit', label: tr('flabRevHit', 'On Hit') }
      ].forEach(function (trDef) {
        var lb = el('label', 'flab-check is-inline');
        var ck = document.createElement('input');
        ck.type = 'checkbox';
        ck.checked = !!s.dummyCfg.reversal[trDef.key];
        ck.addEventListener('change', function () {
          s.dummyCfg.reversal[trDef.key] = ck.checked;
          applyDummyConfig();
        });
        lb.appendChild(ck);
        lb.appendChild(el('span', '', trDef.label));
        trigRow.appendChild(lb);
      });
      grp5.appendChild(trigRow);

      var revSkillSel = el('select', 'flab-select flab-w-full');
      var p2Skills = (s.p2Profile && s.p2Profile.skills) || [];
      p2Skills.forEach(function (sk) {
        var o = el('option', '', (sk.name || sk.id) + ' [' + (sk.category || 'normal') + ']');
        o.value = sk.id;
        revSkillSel.appendChild(o);
      });
      revSkillSel.value = s.dummyCfg.reversal.skillId;
      revSkillSel.addEventListener('change', function () {
        s.dummyCfg.reversal.skillId = revSkillSel.value;
        applyDummyConfig();
      });
      grp5.appendChild(revSkillSel);

      grp5.appendChild(el('div', 'flab-section-label', tr('flabDummyMode', 'Control Mode')));
      var modeSel = el('select', 'flab-select flab-w-full');
      [
        { val: 'dummy', label: tr('flabModeDummy', 'Dummy') },
        { val: 'ai:easy', label: tr('flabModeAiEasy', 'AI Sparring (Easy)') },
        { val: 'ai:normal', label: tr('flabModeAiNormal', 'AI Sparring (Normal)') },
        { val: 'ai:hard', label: tr('flabModeAiHard', 'AI Sparring (Hard)') }
      ].forEach(function (m) {
        var o = el('option', '', m.label);
        o.value = m.val;
        modeSel.appendChild(o);
      });
      modeSel.value = s.dummyCfg.mode === 'ai' ? ('ai:' + s.dummyCfg.aiDifficulty) : 'dummy';
      modeSel.addEventListener('change', function () {
        var v = modeSel.value;
        if (v === 'dummy') {
          s.dummyCfg.mode = 'dummy';
        } else {
          s.dummyCfg.mode = 'ai';
          s.dummyCfg.aiDifficulty = v.slice(3) || 'normal';
        }
        applyDummyConfig();
      });
      grp5.appendChild(modeSel);
      pane.appendChild(grp5);
    }

    function renderHitsTab() {
      var pane = s.refs.tabPanes && s.refs.tabPanes.hits;
      if (!pane) return;
      clearEl(pane);

      var h = s.lastHit;
      var advVal = h ? h.frameAdvantage : 0;
      var advStr = h ? ((advVal > 0 ? '+' : '') + advVal + 'f') : '—';
      var advClass = !h ? '' : (advVal > 0 ? 'is-plus' : (advVal < 0 ? 'is-minus' : 'is-even'));

      var metrics = el('div', 'flab-metric-grid');

      var cardOut = el('div', 'flab-metric-card');
      cardOut.appendChild(el('div', 'flab-metric-lbl', tr('flabHitOutcome', 'Outcome')));
      var outBadge = el('div', 'flab-outcome-badge out-' + (h ? h.outcome.toLowerCase() : 'none'), h ? h.outcome : '—');
      cardOut.appendChild(outBadge);
      metrics.appendChild(cardOut);

      var cardAdv = el('div', 'flab-metric-card is-adv');
      cardAdv.appendChild(el('div', 'flab-metric-lbl', tr('flabHitFrameAdv', 'Frame Advantage')));
      cardAdv.appendChild(el('div', 'flab-adv-value ' + advClass, advStr));
      metrics.appendChild(cardAdv);

      var cardDmg = el('div', 'flab-metric-card');
      cardDmg.appendChild(el('div', 'flab-metric-lbl', tr('flabHitDmgChip', 'Damage / Chip')));
      cardDmg.appendChild(el('div', 'flab-metric-val flab-mono', h ? (h.damage + ' / ' + h.chip) : '—'));
      metrics.appendChild(cardDmg);

      var cardCombo = el('div', 'flab-metric-card');
      cardCombo.appendChild(el('div', 'flab-metric-lbl', tr('flabHitCombo', 'Combo / Total')));
      cardCombo.appendChild(el('div', 'flab-metric-val flab-mono', h ? (h.comboCount + ' / ' + h.comboDamage) : '—'));
      metrics.appendChild(cardCombo);

      var cardStun = el('div', 'flab-metric-card is-wide');
      cardStun.appendChild(el('div', 'flab-metric-lbl', tr('flabHitStun', 'Hitstun / Blockstun (f)')));
      cardStun.appendChild(el('div', 'flab-metric-val flab-mono', h ? (h.hitstun + 'f / ' + h.blockstun + 'f') : '—'));
      metrics.appendChild(cardStun);

      pane.appendChild(metrics);

      var logHead = el('div', 'flab-log-head');
      logHead.appendChild(el('span', 'flab-section-label', tr('flabEventStream', 'Event Stream')));
      var clearBtn = el('button', 'flab-btn', tr('flabClearLog', 'Clear'));
      clearBtn.type = 'button';
      clearBtn.addEventListener('click', function () {
        s.eventLog.length = 0;
        s.lastHit = null;
        renderHitsTab();
      });
      logHead.appendChild(clearBtn);
      pane.appendChild(logHead);

      var logBox = el('div', 'flab-event-log');
      if (s.eventLog.length === 0) {
        logBox.appendChild(el('div', 'flab-empty', tr('flabLogEmpty', 'No combat events yet. Cast a move or spar!')));
      } else {
        for (var i = 0; i < s.eventLog.length; i++) {
          var ev = s.eventLog[i];
          var row = el('div', 'flab-event-row');
          row.appendChild(el('span', 'flab-ev-frame flab-mono', 'f' + ev.frame));
          row.appendChild(el('span', 'flab-ev-type ev-' + ev.type.toLowerCase(), ev.type));
          row.appendChild(el('span', 'flab-ev-detail', ev.detail));
          logBox.appendChild(row);
        }
      }
      pane.appendChild(logBox);
    }

    function renderQaTab() {
      var pane = s.refs.tabPanes && s.refs.tabPanes.qa;
      if (!pane) return;
      clearEl(pane);

      var entry = s.p1Entry;
      if (!entry) {
        pane.appendChild(el('div', 'flab-empty', tr('flabNoPack', 'No Pet selected')));
        return;
      }

      var report;
      if (entry.isSingleImage) {
        var effProf = Runtime.resolveCharacterProfile(entry.rawManifest || entry.manifest || {}, entry.overrides || {});
        var effSkills = (effProf && Array.isArray(effProf.skills)) ? effProf.skills : [];
        var seenAnim = {};
        var auditRows = [];
        var singleWarns = [];
        function addSingleAudit(name) {
          if (!name || Object.prototype.hasOwnProperty.call(seenAnim, name)) return;
          seenAnim[name] = true;
          var sp = Runtime.getAnimationSpec(effProf, name);
          auditRows.push({
            requestedAnimation: name,
            resolvedAnimation: sp.name,
            isFallback: !!sp.isFallback,
            sheet: sp.sheet || 'single'
          });
          if (sp.isFallback) {
            singleWarns.push({ code: 'ANIM_FALLBACK', message: 'Animation "' + name + '" falls back to "' + sp.name + '"' });
          }
        }
        effSkills.forEach(function (sk) { if (sk && sk.animation) addSingleAudit(sk.animation); });
        (packApi.RECOMMENDED_COMBAT_ANIMS || []).forEach(addSingleAudit);
        report = {
          ok: true,
          errors: [],
          warnings: singleWarns,
          info: [{ code: 'SINGLE_IMAGE_PET', message: tr('flabQaSingleImage', 'Single-image pet: spritesheet grid checks skipped; animation fallback audit shown below.') }],
          animAudit: auditRows,
          sheets: [{ key: 'single', fileName: entry.fileName || entry.url || '—', frameWidth: '—', frameHeight: '—', sheetWidth: 0, sheetHeight: 0, singleImage: true }]
        };
      } else {
        report = entry.validation || packApi.validatePetBundle(
          entry.rawManifest || entry.manifest || {},
          entry.sheetDimensions || {},
          entry.rawJsonBytes || 0,
          Runtime
        );
      }

      var sumRow = el('div', 'flab-qa-summary');
      sumRow.appendChild(el('span', 'flab-badge ' + (report.errors.length > 0 ? 'is-err' : 'is-ok'), tr('flabQaErrors', 'Errors') + ': ' + report.errors.length));
      sumRow.appendChild(el('span', 'flab-badge ' + (report.warnings.length > 0 ? 'is-warn' : 'is-ok'), tr('flabQaWarnings', 'Warnings') + ': ' + report.warnings.length));
      sumRow.appendChild(el('span', 'flab-badge', tr('flabQaInfo', 'Info') + ': ' + report.info.length));
      pane.appendChild(sumRow);

      // Sheets table
      pane.appendChild(el('div', 'flab-section-label', tr('flabQaSheets', 'Sheets')));
      var tbl = el('table', 'flab-table');
      var thead = el('thead');
      var hr = el('tr');
      ['Key', 'File', 'Sheet px', 'Cell px'].forEach(function (h) { hr.appendChild(el('th', '', h)); });
      thead.appendChild(hr);
      tbl.appendChild(thead);
      var tbody = el('tbody');
      (report.sheets || []).forEach(function (sh) {
        var trEl = el('tr');
        trEl.appendChild(el('td', 'flab-mono', sh.key));
        trEl.appendChild(el('td', 'flab-mono', sh.fileName || '—'));
        trEl.appendChild(el('td', 'flab-mono', sh.singleImage ? 'SINGLE' : (sh.missing ? 'MISSING' : (sh.sheetWidth + 'x' + sh.sheetHeight))));
        trEl.appendChild(el('td', 'flab-mono', sh.singleImage ? '—' : (sh.frameWidth + 'x' + sh.frameHeight)));
        tbody.appendChild(trEl);
      });
      tbl.appendChild(tbody);
      pane.appendChild(tbl);

      if (entry.isSingleImage && report.info.length > 0) {
        report.info.forEach(function (it) {
          var card = el('div', 'flab-qa-card');
          card.appendChild(el('span', 'flab-mono flab-qa-code', it.code));
          card.appendChild(el('div', 'flab-qa-msg', it.message));
          pane.appendChild(card);
        });
      }

      if (report.errors.length > 0) {
        pane.appendChild(el('div', 'flab-section-label', tr('flabQaErrors', 'Errors')));
        report.errors.forEach(function (it) {
          var card = el('div', 'flab-qa-card is-err');
          card.appendChild(el('span', 'flab-mono flab-qa-code', it.code));
          card.appendChild(el('div', 'flab-qa-msg', it.message));
          pane.appendChild(card);
        });
      }

      if (report.warnings.length > 0) {
        pane.appendChild(el('div', 'flab-section-label', tr('flabQaWarnings', 'Warnings')));
        report.warnings.forEach(function (it) {
          var card = el('div', 'flab-qa-card is-warn');
          card.appendChild(el('span', 'flab-mono flab-qa-code', it.code));
          card.appendChild(el('div', 'flab-qa-msg', it.message));
          pane.appendChild(card);
        });
      }

      // Animation Fallback audit table
      pane.appendChild(el('div', 'flab-section-label', tr('flabQaAudit', 'Animation Fallback Audit')));
      var auditTbl = el('table', 'flab-table');
      var aHead = el('thead');
      var ahr = el('tr');
      ['Requested', 'Resolved', 'Sheet', 'Status'].forEach(function (h) { ahr.appendChild(el('th', '', h)); });
      aHead.appendChild(ahr);
      auditTbl.appendChild(aHead);
      var aBody = el('tbody');
      (report.animAudit || []).forEach(function (row) {
        var r = el('tr');
        r.appendChild(el('td', 'flab-mono', row.requestedAnimation));
        r.appendChild(el('td', 'flab-mono', row.resolvedAnimation));
        r.appendChild(el('td', 'flab-mono', row.sheet || 'base'));
        var tdSt = el('td');
        tdSt.appendChild(el('span', 'flab-badge ' + (row.isFallback ? 'is-warn' : 'is-ok'), row.isFallback ? 'FALLBACK' : 'OK'));
        r.appendChild(tdSt);
        aBody.appendChild(r);
      });
      auditTbl.appendChild(aBody);
      pane.appendChild(auditTbl);
    }

    function syncAllUI() {
      renderPetSelectors();
      renderPreviewTrackSelect();
      updateTimelineUI();
      if (s.activeTab === 'skills') renderSkillsTab();
      else if (s.activeTab === 'dummy') renderDummyTab();
      else if (s.activeTab === 'hits') renderHitsTab();
      else if (s.activeTab === 'qa') renderQaTab();
      if (s.editorPlugin && typeof s.editorPlugin.onContextChange === 'function') {
        try { s.editorPlugin.onContextChange(buildEditorContext()); } catch (_) {}
      }
      drawFrame();
    }

    function buildEditorContext() {
      return {
        getState: function () { return s.match ? s.match.getState() : null; },
        getP1Entry: function () { return s.p1Entry; },
        getP1Profile: function () { return s.p1Profile; },
        getSelectedSkillId: function () { return s.selectedSkillId; },
        getCanvas: function () { return s.refs.canvas; },
        getCamera: function () { return s.camera; },
        redraw: drawFrame
      };
    }

    // ---------------- Build DOM Skeleton ----------------

    var rootEl = el('div', 'flab-root');
    s.refs.root = rootEl;

    // 1. Topbar
    var topbar = el('div', 'flab-topbar');

    var p1Group = el('div', 'flab-group');
    p1Group.appendChild(el('span', 'flab-label', 'P1'));
    var p1Select = el('select', 'flab-select flab-pet-select');
    p1Select.addEventListener('change', function () {
      s.p1Key = p1Select.value;
      rebuildMatch(false);
    });
    s.refs.p1Select = p1Select;
    p1Group.appendChild(p1Select);

    var removeTempBtn = el('button', 'flab-btn is-danger', tr('flabRemoveTemp', 'Remove'));
    removeTempBtn.type = 'button';
    removeTempBtn.hidden = true;
    removeTempBtn.addEventListener('click', function () { removeTempPack(s.p1Key); });
    s.refs.removeTempBtn = removeTempBtn;
    p1Group.appendChild(removeTempBtn);

    var refreshBtn = el('button', 'flab-btn', tr('flabRefresh', 'Refresh'));
    refreshBtn.type = 'button';
    refreshBtn.addEventListener('click', function () { refreshCatalog(); });
    p1Group.appendChild(refreshBtn);
    topbar.appendChild(p1Group);

    // Local memory loaders
    var loaderGroup = el('div', 'flab-group');
    var zipInput = document.createElement('input');
    zipInput.type = 'file';
    zipInput.accept = '.codex-pet,.zip';
    zipInput.hidden = true;
    zipInput.addEventListener('change', function () {
      if (zipInput.files && zipInput.files[0]) handleZipFileLoad(zipInput.files[0]);
      zipInput.value = '';
    });
    var zipBtn = el('button', 'flab-btn', tr('flabOpenZip', 'Open .codex-pet / .zip'));
    zipBtn.type = 'button';
    zipBtn.addEventListener('click', function () { zipInput.click(); });
    loaderGroup.appendChild(zipInput);
    loaderGroup.appendChild(zipBtn);

    var folderInput = document.createElement('input');
    folderInput.type = 'file';
    folderInput.multiple = true;
    folderInput.setAttribute('webkitdirectory', '');
    folderInput.hidden = true;
    folderInput.addEventListener('change', function () {
      if (folderInput.files && folderInput.files.length > 0) handleFolderLoad(folderInput.files);
      folderInput.value = '';
    });
    var folderBtn = el('button', 'flab-btn', tr('flabOpenFolder', 'Open Folder'));
    folderBtn.type = 'button';
    folderBtn.addEventListener('click', function () { folderInput.click(); });
    loaderGroup.appendChild(folderInput);
    loaderGroup.appendChild(folderBtn);
    topbar.appendChild(loaderGroup);

    // Mode toggle
    var modeGroup = el('div', 'flab-seg-group');
    var modeCombatBtn = el('button', 'flab-btn is-active', tr('flabModeCombat', 'Combat'));
    modeCombatBtn.type = 'button';
    modeCombatBtn.addEventListener('click', function () { setMode('combat'); });
    var modePreviewBtn = el('button', 'flab-btn', tr('flabModePreview', 'Anim Preview'));
    modePreviewBtn.type = 'button';
    modePreviewBtn.addEventListener('click', function () { setMode('preview'); });
    s.refs.modeCombatBtn = modeCombatBtn;
    s.refs.modePreviewBtn = modePreviewBtn;
    modeGroup.appendChild(modeCombatBtn);
    modeGroup.appendChild(modePreviewBtn);
    topbar.appendChild(modeGroup);

    topbar.appendChild(el('span', 'flab-spacer'));

    var toolsGroup = el('div', 'flab-group');
    var remapBtn = el('button', 'flab-btn', tr('flabKeyRemap', 'Key Remap'));
    remapBtn.type = 'button';
    remapBtn.addEventListener('click', openRemapModal);
    toolsGroup.appendChild(remapBtn);

    var gpBadge = el('span', 'flab-badge flab-gp-badge', tr('flabNoGamepad', 'No Pad'));
    s.refs.gpBadge = gpBadge;
    toolsGroup.appendChild(gpBadge);

    var fsBtn = el('button', 'flab-btn', tr('flabFullscreen', 'Fullscreen'));
    fsBtn.type = 'button';
    fsBtn.addEventListener('click', function () { toggleFullscreen(); });
    s.refs.fsBtn = fsBtn;
    toolsGroup.appendChild(fsBtn);
    topbar.appendChild(toolsGroup);

    rootEl.appendChild(topbar);

    // 2. Main two-column workspace
    var body = el('div', 'flab-body');
    var stageCol = el('div', 'flab-stage-col');

    // Layer pills
    var layerBar = el('div', 'flab-layer-bar');
    LAYER_DEFS.forEach(function (ld) {
      var pill = el('button', 'flab-layer-pill' + (s.layers[ld.key] ? ' is-on' : ''));
      pill.type = 'button';
      var dot = el('span', 'flab-layer-dot' + (ld.dashed ? ' is-dashed' : ''));
      dot.style.backgroundColor = ld.dashed ? 'transparent' : ld.color;
      dot.style.borderColor = ld.color;
      pill.appendChild(dot);
      pill.appendChild(el('span', '', tr(ld.labelKey, ld.fallback)));
      pill.addEventListener('click', function () {
        s.layers[ld.key] = !s.layers[ld.key];
        pill.classList.toggle('is-on', s.layers[ld.key]);
        drawFrame();
      });
      layerBar.appendChild(pill);
    });
    stageCol.appendChild(layerBar);

    // Playback bar
    var pbBar = el('div', 'flab-playback-bar');
    var pauseBtn = el('button', 'flab-btn', tr('flabPause', 'Pause'));
    pauseBtn.type = 'button';
    pauseBtn.title = 'Space';
    pauseBtn.addEventListener('click', function () { setPaused(!s.paused); });
    s.refs.pauseBtn = pauseBtn;
    pbBar.appendChild(pauseBtn);

    var stepBtn = el('button', 'flab-btn', '+1f');
    stepBtn.type = 'button';
    stepBtn.title = '.';
    stepBtn.addEventListener('click', stepSingleFrame);
    pbBar.appendChild(stepBtn);

    var spdGroup = el('div', 'flab-seg-group');
    SPEED_SCALES.forEach(function (spd) {
      var b = el('button', 'flab-btn' + (s.speedScale === spd ? ' is-active' : ''), spd + 'x');
      b.type = 'button';
      b.addEventListener('click', function () {
        s.speedScale = spd;
        spdGroup.querySelectorAll('.flab-btn').forEach(function (x) { x.classList.remove('is-active'); });
        b.classList.add('is-active');
      });
      spdGroup.appendChild(b);
    });
    pbBar.appendChild(spdGroup);

    var resetPosBtn = el('button', 'flab-btn', tr('flabResetPos', 'Reset Pos'));
    resetPosBtn.type = 'button';
    resetPosBtn.title = 'R';
    resetPosBtn.addEventListener('click', function () {
      if (s.match) { s.match.setDistancePreset('mid'); drawFrame(); }
    });
    pbBar.appendChild(resetPosBtn);

    var resetRoundBtn = el('button', 'flab-btn', tr('flabResetRound', 'Reset Round'));
    resetRoundBtn.type = 'button';
    resetRoundBtn.addEventListener('click', handleResetRound);
    pbBar.appendChild(resetRoundBtn);

    // Preview-mode inline controls
    var previewBar = el('div', 'flab-preview-controls');
    previewBar.hidden = true;
    var previewAnimSel = el('select', 'flab-select');
    previewAnimSel.addEventListener('change', function () { previewAnimation(previewAnimSel.value); });
    s.refs.previewAnimSel = previewAnimSel;
    previewBar.appendChild(previewAnimSel);
    var flipBtn = el('button', 'flab-btn', tr('flabFlipFacing', 'Flip'));
    flipBtn.type = 'button';
    flipBtn.addEventListener('click', function () {
      s.previewFacing = s.previewFacing === 1 ? -1 : 1;
      drawFrame();
    });
    previewBar.appendChild(flipBtn);
    s.refs.previewBar = previewBar;
    pbBar.appendChild(previewBar);

    var statusText = el('span', 'flab-status-text');
    s.refs.statusText = statusText;
    pbBar.appendChild(statusText);
    stageCol.appendChild(pbBar);

    // Stage canvas wrapper with dropzone & Phase 4 pointer hooks
    var stageWrap = el('div', 'flab-stage-wrap');
    var canvas = el('canvas', 'flab-canvas');
    stageWrap.appendChild(canvas);
    s.refs.stageWrap = stageWrap;
    s.refs.canvas = canvas;

    var dropOverlay = el('div', 'flab-drop-overlay', tr('flabDropHint', 'Drop .codex-pet / .zip bundle here to inspect in memory'));
    dropOverlay.hidden = true;
    stageWrap.appendChild(dropOverlay);

    var fsExitBtn = el('button', 'flab-btn flab-fs-exit', tr('flabExitFullscreen', 'Exit Fullscreen'));
    fsExitBtn.type = 'button';
    fsExitBtn.hidden = true;
    fsExitBtn.addEventListener('click', function () { toggleFullscreen(false); });
    s.refs.fsExitBtn = fsExitBtn;
    stageWrap.appendChild(fsExitBtn);

    // Phase 4 pointer forwarding hooks
    addEvt(canvas, 'pointerdown', function (e) {
      if (s.pointerHooks && typeof s.pointerHooks.onPointerDown === 'function') s.pointerHooks.onPointerDown(e, buildEditorContext());
    });
    addEvt(canvas, 'pointermove', function (e) {
      if (s.pointerHooks && typeof s.pointerHooks.onPointerMove === 'function') s.pointerHooks.onPointerMove(e, buildEditorContext());
    });
    addEvt(canvas, 'pointerup', function (e) {
      if (s.pointerHooks && typeof s.pointerHooks.onPointerUp === 'function') s.pointerHooks.onPointerUp(e, buildEditorContext());
    });

    // Drag-and-drop bundle loading
    addEvt(stageWrap, 'dragenter', function (e) {
      e.preventDefault();
      s.dragDepth += 1;
      dropOverlay.hidden = false;
    });
    addEvt(stageWrap, 'dragover', function (e) {
      e.preventDefault();
      dropOverlay.hidden = false;
    });
    addEvt(stageWrap, 'dragleave', function (e) {
      e.preventDefault();
      s.dragDepth = Math.max(0, s.dragDepth - 1);
      if (s.dragDepth === 0) dropOverlay.hidden = true;
    });
    addEvt(stageWrap, 'drop', function (e) {
      e.preventDefault();
      s.dragDepth = 0;
      dropOverlay.hidden = true;
      var files = e.dataTransfer && e.dataTransfer.files ? Array.prototype.slice.call(e.dataTransfer.files) : [];
      if (files.length === 0) return;
      if (files.length === 1 && /\.(codex-pet|zip)$/i.test(files[0].name || '')) {
        handleZipFileLoad(files[0]);
      } else {
        handleFolderLoad(files);
      }
    });

    stageCol.appendChild(stageWrap);

    // Frame timeline strip
    var timeline = el('div', 'flab-timeline');
    var timelineTrack = el('div', 'flab-timeline-track');
    var timelineStatus = el('div', 'flab-timeline-status');
    s.refs.timelineTrack = timelineTrack;
    s.refs.timelineStatus = timelineStatus;
    timeline.appendChild(timelineTrack);
    timeline.appendChild(timelineStatus);
    stageCol.appendChild(timeline);

    body.appendChild(stageCol);

    // 3. Side inspector column
    var sideCol = el('div', 'flab-side-col');
    var tabBar = el('div', 'flab-tab-bar');
    tabBar.setAttribute('role', 'tablist');
    var tabDefs = [
      { id: 'skills', label: tr('flabTabSkills', 'Skills') },
      { id: 'dummy', label: tr('flabTabDummy', 'Dummy') },
      { id: 'hits', label: tr('flabTabHits', 'Hits & Log') },
      { id: 'qa', label: tr('flabTabQa', 'Pack QA') }
    ];
    s.refs.tabBtns = {};
    s.refs.tabPanes = {};
    var tabBody = el('div', 'flab-tab-body');

    tabDefs.forEach(function (td) {
      var btn = el('button', 'flab-tab' + (s.activeTab === td.id ? ' is-active' : ''), td.label);
      btn.type = 'button';
      btn.setAttribute('role', 'tab');
      btn.setAttribute('data-flab-tab', td.id);
      btn.setAttribute('aria-selected', s.activeTab === td.id ? 'true' : 'false');
      btn.addEventListener('click', function () { setActiveTab(td.id); });
      tabBar.appendChild(btn);
      s.refs.tabBtns[td.id] = btn;

      var pane = el('div', 'flab-tab-pane');
      pane.setAttribute('data-flab-pane', td.id);
      pane.hidden = s.activeTab !== td.id;
      tabBody.appendChild(pane);
      s.refs.tabPanes[td.id] = pane;
    });

    // Reserved Phase 4 Tune & Export tab slot
    var tuneTabSlot = el('div', 'flab-tune-tab-slot');
    tuneTabSlot.setAttribute('data-flab-tab-slot', 'tune');
    tabBar.appendChild(tuneTabSlot);
    var tunePane = el('div', 'flab-tab-pane');
    tunePane.setAttribute('data-flab-editor-slot', 'tune');
    tunePane.hidden = true;
    tabBody.appendChild(tunePane);
    s.refs.tabPanes.tune = tunePane;
    if (s.editorPlugin && typeof s.editorPlugin.mount === 'function') {
      var tuneBtn = el('button', 'flab-tab', s.editorPlugin.tabLabel || tr('flabTabTune', 'Tune & Export'));
      tuneBtn.type = 'button';
      tuneBtn.setAttribute('role', 'tab');
      tuneBtn.setAttribute('data-flab-tab', 'tune');
      tuneBtn.addEventListener('click', function () { setActiveTab('tune'); });
      tuneTabSlot.appendChild(tuneBtn);
      s.refs.tabBtns.tune = tuneBtn;
      try { s.editorPlugin.mount(tunePane, buildEditorContext()); s.editorMounted = true; } catch (_) {}
    }

    sideCol.appendChild(tabBar);
    sideCol.appendChild(tabBody);
    body.appendChild(sideCol);
    rootEl.appendChild(body);
    container.appendChild(rootEl);

    // Capture-phase Escape interception so .flab-modal / flab-stage-fullscreen
    // close cleanly before app-shortcuts.js bubble listener triggers shutdownServer().
    var escTarget = (typeof document !== 'undefined' && typeof document.addEventListener === 'function') ? document : root;
    addEvt(escTarget, 'keydown', function (e) {
      if (s.disposed || !e || (e.key !== 'Escape' && e.code !== 'Escape')) return;
      if (typeof root.topOpenModal === 'function' && root.topOpenModal()) return;
      if (s.remapModal) {
        if (s.remapCapturing) return;
        e.preventDefault();
        if (typeof e.stopImmediatePropagation === 'function') e.stopImmediatePropagation();
        else if (typeof e.stopPropagation === 'function') e.stopPropagation();
        closeRemapModal();
        return;
      }
      if (s.fullscreen) {
        e.preventDefault();
        if (typeof e.stopImmediatePropagation === 'function') e.stopImmediatePropagation();
        else if (typeof e.stopPropagation === 'function') e.stopPropagation();
        toggleFullscreen(false);
      }
    }, true);

    // Global keyboard shortcuts (strictly isolated from editable fields)
    addEvt(root, 'keydown', function (e) {
      if (s.disposed || s.remapModal) return;
      if (isEditableTarget(e && e.target)) return;
      if (e.ctrlKey || e.metaKey || e.altKey) return;
      if (e.code === 'Space') {
        e.preventDefault();
        setPaused(!s.paused);
      } else if (e.key === '.' || e.code === 'Period') {
        e.preventDefault();
        stepSingleFrame();
      } else if (e.code === 'KeyR') {
        e.preventDefault();
        if (s.match) { s.match.setDistancePreset('mid'); drawFrame(); }
      }
    });

    addEvt(root, 'resize', function () {
      if (!s.disposed) drawFrame();
    });

    s.gpListener = InputCore.attachGamepadListeners(function (pads) {
      if (s.disposed) return;
      s.connectedGamepads = pads || [];
      if (s.gamepadDevice) { s.gamepadDevice.destroy(); s.gamepadDevice = null; }
      if (s.connectedGamepads.length > 0) {
        s.gamepadIndex = s.connectedGamepads[0].index;
        s.gamepadDevice = InputCore.createInputDevice({
          type: 'gamepad',
          gamepadIndex: s.gamepadIndex,
          keyMap: s.keyMaps.gamepad
        });
      } else {
        s.gamepadIndex = -1;
      }
      updateGamepadBadge();
    });

    setupDevices();
    refreshCatalog();
    s.rafId = root.requestAnimationFrame(loop);
  }

  function cleanupFighterLab() {
    var s = activeSession;
    if (!s) return;
    s.disposed = true;
    activeSession = null;

    if (s.rafId && root && typeof root.cancelAnimationFrame === 'function') {
      root.cancelAnimationFrame(s.rafId);
      s.rafId = 0;
    }
    if (s.remapCleanup) {
      try { s.remapCleanup(); } catch (_) {}
      s.remapCleanup = null;
    }
    if (s.remapModal && s.remapModal.parentNode) {
      try { s.remapModal.parentNode.removeChild(s.remapModal); } catch (_) {}
      s.remapModal = null;
    }
    if (s.p1Device) {
      try { s.p1Device.destroy(); } catch (_) {}
      s.p1Device = null;
    }
    if (s.gamepadDevice) {
      try { s.gamepadDevice.destroy(); } catch (_) {}
      s.gamepadDevice = null;
    }
    if (s.gpListener) {
      try { s.gpListener.destroy(); } catch (_) {}
      s.gpListener = null;
    }
    for (var i = 0; i < s.listeners.length; i++) {
      var l = s.listeners[i];
      if (l.target && typeof l.target.removeEventListener === 'function') {
        try { l.target.removeEventListener(l.type, l.fn, l.opts); } catch (_) {}
      }
    }
    s.listeners.length = 0;

    if (s.editorPlugin && typeof s.editorPlugin.unmount === 'function') {
      try { s.editorPlugin.unmount(); } catch (_) {}
    }

    if (root && root.FighterLabPack && typeof root.FighterLabPack.revokeAll === 'function') {
      try { root.FighterLabPack.revokeAll(); } catch (_) {}
    }
    if (s.assetLoader && typeof s.assetLoader.clear === 'function') {
      try { s.assetLoader.clear(); } catch (_) {}
    }
    if (typeof document !== 'undefined' && document.body && document.body.classList) {
      document.body.classList.remove('flab-stage-fullscreen');
    }
    if (s.container) {
      clearEl(s.container);
    }
  }

  function registerEditorPlugin(plugin) {
    registeredEditorPlugin = plugin || null;
  }

  function setCanvasPointerHooks(hooks) {
    registeredPointerHooks = hooks || null;
    if (activeSession) activeSession.pointerHooks = registeredPointerHooks;
  }

  var api = {
    render: renderFighterLab,
    cleanup: cleanupFighterLab,
    registerEditorPlugin: registerEditorPlugin,
    setCanvasPointerHooks: setCanvasPointerHooks
  };

  if (root) {
    root.FighterLab = api;
    root.renderFighterLab = renderFighterLab;
    root.cleanupFighterLab = cleanupFighterLab;
    root.__flab = {
      formatNotation: formatNotation,
      formatArrows: formatArrows,
      formatMappedKeys: formatMappedKeys,
      friendlyKeyLabel: friendlyKeyLabel,
      isEditableTarget: isEditableTarget,
      getSession: function () { return activeSession; },
      registerEditorPlugin: registerEditorPlugin,
      setCanvasPointerHooks: setCanvasPointerHooks,
      LAYER_DEFS: LAYER_DEFS
    };
  }
  if (typeof module === 'object' && module.exports) {
    module.exports = Object.assign({}, api, {
      formatNotation: formatNotation,
      formatArrows: formatArrows,
      formatMappedKeys: formatMappedKeys,
      friendlyKeyLabel: friendlyKeyLabel,
      isEditableTarget: isEditableTarget
    });
  }
})(typeof window !== 'undefined' ? window : (typeof globalThis !== 'undefined' ? globalThis : this));
