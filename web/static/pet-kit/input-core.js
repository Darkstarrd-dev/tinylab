// ===================== pet-kit / input-core.js =====================
// Zero-dependency fighting/action input engine supporting SOCD resolution,
// facing-aware numpad notation, KOF 4-key / SF 6-key layouts, multi-gamepad
// polling with deadzone, bounded 60Hz ring buffer, SF/KOF motion & charge
// detection, negative edge, and input history coalescing.
//
// Decoupling rule: zero host globals, zero hardcoded endpoints, zero storage.
// Runs 100% headless in Node/Bun; DOM/Gamepad listeners attach only on demand.
(function (root, factory) {
  var api = factory();
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  }
  if (root) {
    root.PetKit = root.PetKit || {};
    root.PetKit.InputCore = api;
  }
})(typeof window !== 'undefined' ? window : (typeof globalThis !== 'undefined' ? globalThis : this), function () {
  'use strict';

  var KOF_BUTTONS = ['LP', 'HP', 'LK', 'HK'];
  var SF_BUTTONS = ['LP', 'MP', 'HP', 'LK', 'MK', 'HK'];
  var ALL_BUTTONS = ['LP', 'MP', 'HP', 'LK', 'MK', 'HK'];
  var PUNCH_BUTTONS = ['LP', 'MP', 'HP'];
  var KICK_BUTTONS = ['LK', 'MK', 'HK'];

  var DEFAULT_BUFFER_CAPACITY = 60;
  var DEFAULT_HISTORY_CAPACITY = 64;
  var DEFAULT_DEADZONE = 0.35;
  var DEFAULT_COMBO_TOLERANCE = 3;
  var DEFAULT_CHARGE_FRAMES = 30;
  var DEFAULT_CHARGE_GRACE = 10;
  var DEFAULT_DASH_WINDOW = 10;

  var DIR_MIRROR = { 1: 3, 2: 2, 3: 1, 4: 6, 5: 5, 6: 4, 7: 9, 8: 8, 9: 7 };
  var DIR_ARROWS = {
    1: '↙', 2: '↓', 3: '↘',
    4: '←', 5: '●', 6: '→',
    7: '↖', 8: '↑', 9: '↗'
  };

  // 默认键盘双区与标准手柄映射（支持运行时传入自定义 keyMap 覆盖）
  var DEFAULT_KEY_MAPS = {
    'keyboard-p1': {
      up: ['KeyW'],
      down: ['KeyS'],
      left: ['KeyA'],
      right: ['KeyD'],
      LP: ['KeyU'],
      HP: ['KeyI'],
      LK: ['KeyJ'],
      HK: ['KeyK'],
      MP: ['KeyO'],
      MK: ['KeyL']
    },
    'keyboard-p2': {
      up: ['ArrowUp'],
      down: ['ArrowDown'],
      left: ['ArrowLeft'],
      right: ['ArrowRight'],
      LP: ['Numpad4'],
      HP: ['Numpad5'],
      LK: ['Numpad1'],
      HK: ['Numpad2'],
      MP: ['Numpad6'],
      MK: ['Numpad3']
    },
    gamepad: {
      up: [12],
      down: [13],
      left: [14],
      right: [15],
      LP: [2], // X / □
      HP: [3], // Y / △
      LK: [0], // A / ×
      HK: [1], // B / ○
      MP: [4], // LB / L1
      MK: [5], // RB / R1
      'LP+LK': [6], // LT / L2 可选一键投技
      'HP+HK': [7]  // RT / R2 可选双键
    }
  };

  // 经典数字记法搓招模式表（窗口单位：60Hz 逻辑帧）
  var MOTION_SPECS = {
    '236':    { window: 14, endGrace: 6, seqs: [[2, 3, 6], [2, 6]] },
    '214':    { window: 14, endGrace: 6, seqs: [[2, 1, 4], [2, 4]] },
    '623':    { window: 15, endGrace: 6, seqs: [[6, 2, 3, 6], [6, 2, 3], [3, 2, 3]] },
    '41236':  { window: 18, endGrace: 7, seqs: [[4, 1, 2, 3, 6], [4, 2, 3, 6], [4, 1, 2, 6], [4, 2, 6]] },
    '63214':  { window: 18, endGrace: 7, seqs: [[6, 3, 2, 1, 4], [6, 2, 1, 4], [6, 3, 2, 4], [6, 2, 4]] },
    '632146': { window: 24, endGrace: 8, seqs: [[6, 3, 2, 1, 4, 6], [6, 2, 1, 4, 6], [6, 3, 2, 4, 6], [6, 2, 4, 6]] },
    '236236': { window: 26, endGrace: 8, seqs: [[2, 3, 6, 2, 3, 6], [2, 6, 2, 3, 6], [2, 3, 6, 2, 6], [2, 6, 2, 6]] },
    '214214': { window: 26, endGrace: 8, seqs: [[2, 1, 4, 2, 1, 4], [2, 4, 2, 1, 4], [2, 1, 4, 2, 4], [2, 4, 2, 4]] }
  };

  function clampInt(val, min, max, fallback) {
    if (typeof val !== 'number' || !isFinite(val)) return fallback;
    var n = Math.floor(val);
    if (n < min) return min;
    if (n > max) return max;
    return n;
  }

  function cloneKeyMap(src) {
    var out = {};
    var keys = Object.keys(src || {});
    for (var i = 0; i < keys.length; i++) {
      var k = keys[i];
      out[k] = Array.isArray(src[k]) ? src[k].slice() : (src[k] !== undefined && src[k] !== null ? [src[k]] : []);
    }
    return out;
  }

  /**
   * Resolves SOCD cardinal inputs into numpad direction (1..9).
   * Left+Right cancels to neutral; Up+Down prioritizes Up.
   */
  function resolveSOCD(dirs) {
    dirs = dirs || {};
    var left = !!dirs.left;
    var right = !!dirs.right;
    var up = !!dirs.up;
    var down = !!dirs.down;

    var x = 0;
    if (left && !right) x = -1;
    else if (right && !left) x = 1;

    var y = 0;
    if (up) y = 1;
    else if (down) y = -1;

    if (y === 1) return x < 0 ? 7 : (x > 0 ? 9 : 8);
    if (y === -1) return x < 0 ? 1 : (x > 0 ? 3 : 2);
    return x < 0 ? 4 : (x > 0 ? 6 : 5);
  }

  function normalizeRawDir(raw) {
    var n = typeof raw === 'number' && isFinite(raw) ? Math.round(raw) : 5;
    if (n < 1 || n > 9) return 5;
    return n;
  }

  /**
   * Converts raw screen-space numpad direction into facing-relative direction.
   */
  function toRelativeDir(rawDir, facing) {
    var d = normalizeRawDir(rawDir);
    return facing === -1 ? (DIR_MIRROR[d] || 5) : d;
  }

  function isDownDir(dir) {
    return dir === 1 || dir === 2 || dir === 3;
  }

  function isBackDir(dir) {
    return dir === 1 || dir === 4 || dir === 7;
  }

  function isForwardDir(dir) {
    return dir === 3 || dir === 6 || dir === 9;
  }

  function isUpDir(dir) {
    return dir === 7 || dir === 8 || dir === 9;
  }

  function dirMatchesChargeTarget(dir, target) {
    if (target === 6) return isForwardDir(dir);
    if (target === 4) return isBackDir(dir);
    if (target === 8) return isUpDir(dir);
    if (target === 2) return isDownDir(dir);
    return dir === target;
  }

  function normalizeButtons(input) {
    var seen = {};
    var out = [];
    if (!input) return out;
    var add = function (token) {
      if (!token) return;
      var s = String(token).trim().toUpperCase();
      if (!s) return;
      // 展开组合键如 'LP+LK' 供底层按双键保存
      if (s.indexOf('+') >= 0) {
        var parts = s.split('+');
        for (var p = 0; p < parts.length; p++) add(parts[p]);
        return;
      }
      if (!seen[s]) {
        seen[s] = true;
        out.push(s);
      }
    };
    if (Array.isArray(input)) {
      for (var i = 0; i < input.length; i++) add(input[i]);
    } else if (typeof input.forEach === 'function') {
      input.forEach(function (v) { add(v); });
    } else if (typeof input === 'object') {
      var keys = Object.keys(input);
      for (var j = 0; j < keys.length; j++) {
        if (input[keys[j]]) add(keys[j]);
      }
    }
    out.sort(function (a, b) {
      var ia = ALL_BUTTONS.indexOf(a);
      var ib = ALL_BUTTONS.indexOf(b);
      if (ia >= 0 && ib >= 0) return ia - ib;
      if (ia >= 0) return -1;
      if (ib >= 0) return 1;
      return a < b ? -1 : (a > b ? 1 : 0);
    });
    return out;
  }

  function toSet(arr) {
    var map = {};
    for (var i = 0; i < arr.length; i++) map[arr[i]] = true;
    return map;
  }

  function listConnectedGamepads() {
    if (typeof navigator === 'undefined' || typeof navigator.getGamepads !== 'function') {
      return [];
    }
    var raw = null;
    try {
      raw = navigator.getGamepads();
    } catch (_) {
      return [];
    }
    if (!raw) return [];
    var out = [];
    for (var i = 0; i < raw.length; i++) {
      var gp = raw[i];
      if (!gp || gp.connected === false) continue;
      out.push({
        index: typeof gp.index === 'number' ? gp.index : i,
        id: String(gp.id || ('Gamepad ' + i)),
        mapping: String(gp.mapping || ''),
        buttonsCount: Array.isArray(gp.buttons) ? gp.buttons.length : 0,
        axesCount: Array.isArray(gp.axes) ? gp.axes.length : 0
      });
    }
    return out;
  }

  function attachGamepadListeners(onChange) {
    var cb = typeof onChange === 'function' ? onChange : function () {};
    if (typeof window === 'undefined' || typeof window.addEventListener !== 'function') {
      return { destroy: function () {} };
    }
    var handler = function () {
      try {
        cb(listConnectedGamepads());
      } catch (_) {}
    };
    window.addEventListener('gamepadconnected', handler);
    window.addEventListener('gamepaddisconnected', handler);
    return {
      destroy: function () {
        if (typeof window !== 'undefined' && typeof window.removeEventListener === 'function') {
          window.removeEventListener('gamepadconnected', handler);
          window.removeEventListener('gamepaddisconnected', handler);
        }
      }
    };
  }

  function isEditableTarget(target) {
    if (!target) return false;
    var tag = target.tagName ? String(target.tagName).toUpperCase() : '';
    return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || target.isContentEditable === true;
  }

  /**
   * Creates a live keyboard or gamepad input sampler with clean destroy().
   * Safe no-op in headless Node/Bun environments.
   */
  function createInputDevice(opts) {
    opts = opts || {};
    var type = opts.type || 'keyboard-p1';
    var gamepadIndex = typeof opts.gamepadIndex === 'number' ? Math.floor(opts.gamepadIndex) : 0;
    var deadzone = typeof opts.axisDeadzone === 'number' && isFinite(opts.axisDeadzone)
      ? Math.max(0.05, Math.min(0.95, opts.axisDeadzone))
      : DEFAULT_DEADZONE;
    var keyMap = opts.keyMap
      ? cloneKeyMap(opts.keyMap)
      : cloneKeyMap(DEFAULT_KEY_MAPS[type] || DEFAULT_KEY_MAPS['keyboard-p1']);
    var preventDefault = opts.preventDefault !== false;
    var target = opts.target || (typeof window !== 'undefined' ? window : null);

    var heldCodes = {};
    var boundKeys = {};
    var destroyed = false;

    function rebuildBoundKeys() {
      boundKeys = {};
      var actions = Object.keys(keyMap);
      for (var i = 0; i < actions.length; i++) {
        var codes = keyMap[actions[i]];
        if (!Array.isArray(codes)) continue;
        for (var j = 0; j < codes.length; j++) {
          boundKeys[codes[j]] = true;
        }
      }
    }
    rebuildBoundKeys();

    function onKeyDown(e) {
      if (destroyed || type === 'gamepad') return;
      if (isEditableTarget(e && e.target)) return;
      var code = (e && e.code) || '';
      if (!code) return;
      if (boundKeys[code]) {
        heldCodes[code] = true;
        if (preventDefault && typeof e.preventDefault === 'function') {
          e.preventDefault();
        }
      }
    }

    function onKeyUp(e) {
      if (destroyed) return;
      var code = (e && e.code) || '';
      if (code && heldCodes[code]) {
        delete heldCodes[code];
      }
    }

    function onBlur() {
      heldCodes = {};
    }

    var attached = false;
    function attach() {
      if (attached || destroyed || !target || typeof target.addEventListener !== 'function') return;
      if (type !== 'gamepad') {
        target.addEventListener('keydown', onKeyDown);
        target.addEventListener('keyup', onKeyUp);
        target.addEventListener('blur', onBlur);
        attached = true;
      }
    }

    function detach() {
      if (!attached || !target || typeof target.removeEventListener !== 'function') return;
      target.removeEventListener('keydown', onKeyDown);
      target.removeEventListener('keyup', onKeyUp);
      target.removeEventListener('blur', onBlur);
      attached = false;
      heldCodes = {};
    }

    attach();

    function isAnyCodeHeld(codes) {
      if (!Array.isArray(codes)) return false;
      for (var i = 0; i < codes.length; i++) {
        if (heldCodes[codes[i]]) return true;
      }
      return false;
    }

    function isGamepadBtnPressed(gp, indices) {
      if (!gp || !gp.buttons || !Array.isArray(indices)) return false;
      for (var i = 0; i < indices.length; i++) {
        var btn = gp.buttons[indices[i]];
        if (!btn) continue;
        if (btn === true || btn.pressed === true || (typeof btn.value === 'number' && btn.value > 0.5)) {
          return true;
        }
      }
      return false;
    }

    function sampleKeyboard() {
      var rawDir = resolveSOCD({
        up: isAnyCodeHeld(keyMap.up),
        down: isAnyCodeHeld(keyMap.down),
        left: isAnyCodeHeld(keyMap.left),
        right: isAnyCodeHeld(keyMap.right)
      });
      var btns = [];
      var actions = Object.keys(keyMap);
      for (var i = 0; i < actions.length; i++) {
        var action = actions[i];
        if (action === 'up' || action === 'down' || action === 'left' || action === 'right') continue;
        if (isAnyCodeHeld(keyMap[action])) {
          btns.push(action);
        }
      }
      return { rawDir: rawDir, buttons: normalizeButtons(btns) };
    }

    function sampleGamepad() {
      if (typeof navigator === 'undefined' || typeof navigator.getGamepads !== 'function') {
        return { rawDir: 5, buttons: [] };
      }
      var pads = null;
      try {
        pads = navigator.getGamepads();
      } catch (_) {
        return { rawDir: 5, buttons: [] };
      }
      if (!pads) return { rawDir: 5, buttons: [] };
      var gp = pads[gamepadIndex] || null;
      if (!gp || gp.connected === false) return { rawDir: 5, buttons: [] };

      var axX = (gp.axes && typeof gp.axes[0] === 'number' && isFinite(gp.axes[0])) ? gp.axes[0] : 0;
      var axY = (gp.axes && typeof gp.axes[1] === 'number' && isFinite(gp.axes[1])) ? gp.axes[1] : 0;

      var up = isGamepadBtnPressed(gp, keyMap.up) || axY < -deadzone;
      var down = isGamepadBtnPressed(gp, keyMap.down) || axY > deadzone;
      var left = isGamepadBtnPressed(gp, keyMap.left) || axX < -deadzone;
      var right = isGamepadBtnPressed(gp, keyMap.right) || axX > deadzone;

      var btns = [];
      var actions = Object.keys(keyMap);
      for (var i = 0; i < actions.length; i++) {
        var action = actions[i];
        if (action === 'up' || action === 'down' || action === 'left' || action === 'right') continue;
        if (isGamepadBtnPressed(gp, keyMap[action])) {
          btns.push(action);
        }
      }
      return {
        rawDir: resolveSOCD({ up: up, down: down, left: left, right: right }),
        buttons: normalizeButtons(btns)
      };
    }

    return {
      sample: function () {
        if (destroyed) return { rawDir: 5, buttons: [] };
        return type === 'gamepad' ? sampleGamepad() : sampleKeyboard();
      },
      setKeyMap: function (nextMap) {
        keyMap = cloneKeyMap(nextMap || DEFAULT_KEY_MAPS[type] || DEFAULT_KEY_MAPS['keyboard-p1']);
        rebuildBoundKeys();
        heldCodes = {};
      },
      getKeyMap: function () {
        return cloneKeyMap(keyMap);
      },
      setDevice: function (nextOpts) {
        nextOpts = nextOpts || {};
        detach();
        if (nextOpts.type) type = nextOpts.type;
        if (typeof nextOpts.gamepadIndex === 'number') gamepadIndex = Math.floor(nextOpts.gamepadIndex);
        if (typeof nextOpts.axisDeadzone === 'number' && isFinite(nextOpts.axisDeadzone)) {
          deadzone = Math.max(0.05, Math.min(0.95, nextOpts.axisDeadzone));
        }
        keyMap = nextOpts.keyMap
          ? cloneKeyMap(nextOpts.keyMap)
          : cloneKeyMap(DEFAULT_KEY_MAPS[type] || DEFAULT_KEY_MAPS['keyboard-p1']);
        rebuildBoundKeys();
        attach();
      },
      destroy: function () {
        destroyed = true;
        detach();
      }
    };
  }

  /**
   * Creates a bounded 60Hz ring buffer tracking pressed/released edges,
   * directional charge durations, consumed event flags, and coalesced history.
   */
  function createInputBuffer(opts) {
    opts = opts || {};
    var capacity = clampInt(opts.capacity, 16, 240, DEFAULT_BUFFER_CAPACITY);
    var historyCapacity = clampInt(opts.historyCapacity, 8, 128, DEFAULT_HISTORY_CAPACITY);

    var frames = [];
    var history = [];
    var frameSeq = 0;
    var lastConsumedMotionSeq = 0;
    var lastConsumedChargeSeq = { 4: 0, 2: 0, 6: 0, 8: 0 };
    var lastConsumedDashSeq = 0;
    var chargeHold = { 4: 0, 2: 0, 6: 0, 8: 0 };
    var prevBtnSet = {};

    function pushFrame(input) {
      input = input || {};
      frameSeq += 1;
      var rawDir = normalizeRawDir(input.rawDir);
      var facing = input.facing === -1 ? -1 : 1;
      var relDir = toRelativeDir(rawDir, facing);
      var buttons = normalizeButtons(input.buttons);
      var btnSet = toSet(buttons);

      var pressed = [];
      var released = [];
      for (var i = 0; i < buttons.length; i++) {
        if (!prevBtnSet[buttons[i]]) pressed.push(buttons[i]);
      }
      var prevKeys = Object.keys(prevBtnSet);
      for (var j = 0; j < prevKeys.length; j++) {
        if (!btnSet[prevKeys[j]]) released.push(prevKeys[j]);
      }
      prevBtnSet = btnSet;

      // 向后下(1)同时累计 4 与 2 蓄力；向前下(3)同时累计 6 与 2；以此类推
      chargeHold[4] = isBackDir(relDir) ? (chargeHold[4] + 1) : 0;
      chargeHold[2] = isDownDir(relDir) ? (chargeHold[2] + 1) : 0;
      chargeHold[6] = isForwardDir(relDir) ? (chargeHold[6] + 1) : 0;
      chargeHold[8] = isUpDir(relDir) ? (chargeHold[8] + 1) : 0;

      var entry = {
        seq: frameSeq,
        rawDir: rawDir,
        relDir: relDir,
        facing: facing,
        buttons: buttons,
        btnSet: btnSet,
        pressed: pressed,
        pressedSet: toSet(pressed),
        released: released,
        releasedSet: toSet(released),
        consumedPressed: {},
        consumedReleased: {},
        chargeHold: {
          4: chargeHold[4],
          2: chargeHold[2],
          6: chargeHold[6],
          8: chargeHold[8]
        },
        matchedSkill: ''
      };

      frames.push(entry);
      if (frames.length > capacity) {
        frames.shift();
      }

      // 合并连续相同的 (rawDir, buttons) 帧，严格定长防内存泄漏
      var key = rawDir + '|' + buttons.join(',');
      var lastHist = history.length > 0 ? history[history.length - 1] : null;
      if (lastHist && lastHist._key === key && !lastHist.matchedSkill) {
        if (lastHist.frames < 999) lastHist.frames += 1;
        lastHist.relDir = relDir;
      } else {
        history.push({
          _key: key,
          dir: rawDir,
          relDir: relDir,
          buttons: buttons.slice(),
          frames: 1,
          matchedSkill: ''
        });
        if (history.length > historyCapacity) {
          history.shift();
        }
      }

      return entry;
    }

    function markMatchedSkill(name) {
      var label = String(name || '').trim();
      if (!label || frames.length === 0) return;
      frames[frames.length - 1].matchedSkill = label;
      if (history.length > 0) {
        history[history.length - 1].matchedSkill = label;
      }
    }

    function getFrame(back) {
      var idx = frames.length - 1 - (back || 0);
      if (idx < 0 || idx >= frames.length) return null;
      return frames[idx];
    }

    function getHistory(limit) {
      var lim = clampInt(limit, 1, historyCapacity, 16);
      var start = Math.max(0, history.length - lim);
      var out = [];
      for (var i = start; i < history.length; i++) {
        var h = history[i];
        out.push({
          dir: h.dir,
          relDir: h.relDir,
          buttons: h.buttons.slice(),
          frames: h.frames,
          matchedSkill: h.matchedSkill || ''
        });
      }
      return out;
    }

    function clear() {
      frames.length = 0;
      history.length = 0;
      frameSeq = 0;
      lastConsumedMotionSeq = 0;
      lastConsumedChargeSeq = { 4: 0, 2: 0, 6: 0, 8: 0 };
      lastConsumedDashSeq = 0;
      chargeHold = { 4: 0, 2: 0, 6: 0, 8: 0 };
      prevBtnSet = {};
    }

    return {
      capacity: capacity,
      pushFrame: pushFrame,
      getFrame: getFrame,
      getFrames: function () { return frames; },
      getLength: function () { return frames.length; },
      getLastSeq: function () { return frameSeq; },
      getLastConsumedMotionSeq: function () { return lastConsumedMotionSeq; },
      setLastConsumedMotionSeq: function (seq) { lastConsumedMotionSeq = seq; },
      getLastConsumedChargeSeq: function (dir) { return lastConsumedChargeSeq[dir] || 0; },
      setLastConsumedChargeSeq: function (dir, seq) { lastConsumedChargeSeq[dir] = seq; },
      getLastConsumedDashSeq: function () { return lastConsumedDashSeq; },
      setLastConsumedDashSeq: function (seq) { lastConsumedDashSeq = seq; },
      markMatchedSkill: markMatchedSkill,
      getHistory: getHistory,
      getChargeHold: function () { return Object.assign({}, chargeHold); },
      clear: clear
    };
  }

  function matchSubsequence(frames, startIdx, pattern, endGrace) {
    var n = frames.length;
    if (n === 0 || pattern.length === 0) return null;
    var lastNeeded = pattern[pattern.length - 1];
    // 先在 [n - 1 - endGrace, n - 1] 内找末尾匹配帧（优先最新）
    var minEndIdx = Math.max(startIdx, n - 1 - endGrace);
    for (var endIdx = n - 1; endIdx >= minEndIdx; endIdx--) {
      if (frames[endIdx].relDir !== lastNeeded) continue;
      var pIdx = pattern.length - 2;
      var scan = endIdx - 1;
      while (pIdx >= 0 && scan >= startIdx) {
        if (frames[scan].relDir === pattern[pIdx]) {
          pIdx -= 1;
        }
        scan -= 1;
      }
      if (pIdx < 0) {
        return { startSeq: frames[Math.max(startIdx, scan + 1)].seq, endSeq: frames[endIdx].seq };
      }
    }
    return null;
  }

  function matchDoubleDown(frames, minSeq) {
    var n = frames.length;
    if (n < 3) return null;
    var winStart = Math.max(0, n - 14);
    var latestDown = -1;
    for (var e = n - 1; e >= Math.max(winStart, n - 6); e--) {
      if (frames[e].seq <= minSeq) break;
      if (isDownDir(frames[e].relDir)) {
        latestDown = e;
        break;
      }
    }
    if (latestDown < 0) return null;
    // 中间必须至少经过一帧非下方向
    var nonDownIdx = -1;
    for (var m = latestDown - 1; m >= winStart; m--) {
      if (frames[m].seq <= minSeq) break;
      if (!isDownDir(frames[m].relDir)) {
        nonDownIdx = m;
        break;
      }
    }
    if (nonDownIdx < 0) return null;
    for (var f = nonDownIdx - 1; f >= winStart; f--) {
      if (frames[f].seq <= minSeq) break;
      if (isDownDir(frames[f].relDir)) {
        return { startSeq: frames[f].seq, endSeq: frames[latestDown].seq };
      }
    }
    return null;
  }

  function matchChargeMotion(buffer, holdDir, releaseDir, chargeFrames) {
    var frames = buffer.getFrames();
    var n = frames.length;
    if (n === 0) return null;
    var minMotionSeq = buffer.getLastConsumedMotionSeq();
    var minChargeSeq = buffer.getLastConsumedChargeSeq(holdDir);
    var minReleaseIdx = Math.max(0, n - DEFAULT_CHARGE_GRACE);

    // 1. 近期内存在未消费的释放方向
    var releaseIdx = -1;
    for (var r = n - 1; r >= minReleaseIdx; r--) {
      if (frames[r].seq <= minMotionSeq) break;
      if (dirMatchesChargeTarget(frames[r].relDir, releaseDir)) {
        releaseIdx = r;
        break;
      }
    }
    if (releaseIdx < 0) return null;

    // 2. 在释放帧前的 10 帧窗口内存在达标蓄力帧
    var lookbackStart = Math.max(0, releaseIdx - DEFAULT_CHARGE_GRACE);
    for (var c = releaseIdx - 1; c >= lookbackStart; c--) {
      var fr = frames[c];
      if (fr.seq <= minChargeSeq) break;
      if ((fr.chargeHold[holdDir] || 0) >= chargeFrames) {
        return {
          holdDir: holdDir,
          chargeSeq: fr.seq,
          endSeq: frames[releaseIdx].seq
        };
      }
    }
    return null;
  }

  function matchMotion(buffer, motion, chargeFrames) {
    var m = String(motion || '').trim();
    if (!m) return { matched: true, kind: 'none' };

    var frames = buffer.getFrames();
    var n = frames.length;
    if (n === 0) return null;
    var minSeq = buffer.getLastConsumedMotionSeq();

    if (m === '22') {
      var dd = matchDoubleDown(frames, minSeq);
      return dd ? { matched: true, kind: 'motion', endSeq: dd.endSeq } : null;
    }

    var chargeMatch = m.match(/^\[([1-9])\]([1-9])$/);
    if (chargeMatch) {
      var holdDir = Number(chargeMatch[1]);
      var relTarget = Number(chargeMatch[2]);
      var req = typeof chargeFrames === 'number' && chargeFrames > 0 ? chargeFrames : DEFAULT_CHARGE_FRAMES;
      var cm = matchChargeMotion(buffer, holdDir, relTarget, req);
      return cm ? { matched: true, kind: 'charge', holdDir: cm.holdDir, chargeSeq: cm.chargeSeq, endSeq: cm.endSeq } : null;
    }

    var spec = MOTION_SPECS[m];
    if (!spec) {
      // 通用数字序列 fallback
      if (!/^[1-9]{2,8}$/.test(m)) return null;
      var customSeq = [];
      for (var k = 0; k < m.length; k++) customSeq.push(Number(m[k]));
      spec = { window: Math.max(14, customSeq.length * 5), endGrace: 6, seqs: [customSeq] };
    }

    var winStart = Math.max(0, n - spec.window);
    var startIdx = winStart;
    while (startIdx < n && frames[startIdx].seq <= minSeq) {
      startIdx += 1;
    }
    if (startIdx >= n) return null;

    for (var s = 0; s < spec.seqs.length; s++) {
      var res = matchSubsequence(frames, startIdx, spec.seqs[s], spec.endGrace);
      if (res) {
        return { matched: true, kind: 'motion', endSeq: res.endSeq };
      }
    }
    return null;
  }

  function expandButtonToken(token) {
    var t = String(token || '').trim().toUpperCase();
    if (t === 'P') return PUNCH_BUTTONS;
    if (t === 'K') return KICK_BUTTONS;
    return [t];
  }

  function matchSingleButtonEvent(frame, candidateNames, allowNegativeEdge) {
    for (var i = 0; i < candidateNames.length; i++) {
      var b = candidateNames[i];
      if (frame.pressedSet[b] && !frame.consumedPressed[b]) {
        return { type: 'press', buttons: [b], frame: frame };
      }
    }
    if (allowNegativeEdge) {
      for (var j = 0; j < candidateNames.length; j++) {
        var br = candidateNames[j];
        if (frame.releasedSet[br] && !frame.consumedReleased[br]) {
          return { type: 'release', buttons: [br], frame: frame };
        }
      }
    }
    return null;
  }

  function matchSkillButtons(buffer, buttonSpecs, allowNegativeEdge, toleranceFrames) {
    var frames = buffer.getFrames();
    var n = frames.length;
    if (n === 0) return null;
    var latest = frames[n - 1];
    var list = Array.isArray(buttonSpecs) ? buttonSpecs : (buttonSpecs ? [buttonSpecs] : []);
    if (list.length === 0) return null;

    var tol = clampInt(toleranceFrames, 1, 6, DEFAULT_COMBO_TOLERANCE);

    for (var i = 0; i < list.length; i++) {
      var rawToken = String(list[i] || '').trim().toUpperCase();
      if (!rawToken) continue;

      if (rawToken.indexOf('+') >= 0) {
        // 组合双键（如 'LP+LK'）：3 帧宽容窗内均按下且本帧至少有一键新按下
        var parts = rawToken.split('+').filter(Boolean);
        var partFrames = [];
        var allFound = true;
        var hasFreshPress = false;
        var startIdx = Math.max(0, n - tol);
        for (var p = 0; p < parts.length; p++) {
          var cands = expandButtonToken(parts[p]);
          var found = null;
          for (var fi = n - 1; fi >= startIdx; fi--) {
            var ev = matchSingleButtonEvent(frames[fi], cands, false);
            if (ev) {
              found = ev;
              if (fi === n - 1) hasFreshPress = true;
              break;
            }
          }
          if (!found) {
            allFound = false;
            break;
          }
          partFrames.push(found);
        }
        if (allFound && hasFreshPress) {
          return { token: rawToken, consumes: partFrames };
        }
      } else {
        var candsSingle = expandButtonToken(rawToken);
        var evSingle = matchSingleButtonEvent(latest, candsSingle, allowNegativeEdge);
        if (evSingle) {
          return { token: rawToken, consumes: [evSingle] };
        }
      }
    }
    return null;
  }

  function categoryRank(cat) {
    switch (cat) {
      case 'super': return 50;
      case 'special': return 40;
      case 'throw': return 30;
      case 'command': return 20;
      default: return 10;
    }
  }

  /**
   * Matches the highest-priority valid skill from buffer against skills[].
   * Supports facing-relative motions, charge moves, negative edge, meter/stance
   * gating, and single-fire event consumption.
   */
  function matchCommands(buffer, skills, opts) {
    if (!buffer || !Array.isArray(skills) || skills.length === 0) return null;
    var latest = buffer.getFrame(0);
    if (!latest) return null;
    opts = opts || {};

    var meter = typeof opts.meter === 'number' && isFinite(opts.meter) ? opts.meter : 0;
    var grounded = opts.grounded !== false;
    var isCrouching = !!opts.isCrouching || (grounded && isDownDir(latest.relDir));
    var negativeEdge = opts.negativeEdge !== false;
    var consume = opts.consume !== false;
    var tol = clampInt(opts.comboToleranceFrames, 1, 6, DEFAULT_COMBO_TOLERANCE);
    var cancelFilter = typeof opts.filter === 'function' ? opts.filter : null;

    var candidates = [];

    for (var i = 0; i < skills.length; i++) {
      var sk = skills[i];
      if (!sk || !sk.input) continue;
      if (cancelFilter && !cancelFilter(sk)) continue;

      var cost = typeof sk.meterCost === 'number' && isFinite(sk.meterCost) ? sk.meterCost : 0;
      if (meter < cost) continue;

      if (!grounded && !sk.airOk) continue;
      if (grounded && sk.airOnly) continue;
      if (sk.crouchOnly && (!grounded || !isCrouching)) continue;

      var motion = String(sk.input.motion || '').trim();
      var motionRes = matchMotion(buffer, motion, sk.input.chargeFrames);
      if (!motionRes) continue;

      // 负边沿默认对必杀/超杀/带搓招技生效，避免松开普攻按钮时误出拳
      var allowNeg = negativeEdge && motion.length > 0;
      var btnRes = matchSkillButtons(buffer, sk.input.buttons, allowNeg, tol);
      if (!btnRes) continue;

      // 蹲姿普攻优先于站姿普攻
      var prio = typeof sk.input.priority === 'number' && isFinite(sk.input.priority) ? sk.input.priority : categoryRank(sk.category);
      if (sk.crouchOnly && prio < 14) prio = 14;

      candidates.push({
        skill: sk,
        motionRes: motionRes,
        btnRes: btnRes,
        priority: prio,
        meterCost: cost,
        motionLen: motion.length,
        catRank: categoryRank(sk.category),
        btnType: btnRes.consumes[0] ? btnRes.consumes[0].type : 'press'
      });
    }

    if (candidates.length === 0) return null;

    candidates.sort(function (a, b) {
      if (b.priority !== a.priority) return b.priority - a.priority;
      if (b.catRank !== a.catRank) return b.catRank - a.catRank;
      if (b.motionLen !== a.motionLen) return b.motionLen - a.motionLen;
      if (b.meterCost !== a.meterCost) return b.meterCost - a.meterCost;
      // 同优先级时按下优于松键负边沿
      if (a.btnType !== b.btnType) return a.btnType === 'press' ? -1 : 1;
      return 0;
    });

    var best = candidates[0];
    if (consume) {
      for (var c = 0; c < best.btnRes.consumes.length; c++) {
        var ev = best.btnRes.consumes[c];
        for (var bi = 0; bi < ev.buttons.length; bi++) {
          if (ev.type === 'release') {
            ev.frame.consumedReleased[ev.buttons[bi]] = true;
          } else {
            ev.frame.consumedPressed[ev.buttons[bi]] = true;
          }
        }
      }
      if (best.motionRes.kind === 'motion') {
        buffer.setLastConsumedMotionSeq(latest.seq);
      } else if (best.motionRes.kind === 'charge') {
        buffer.setLastConsumedChargeSeq(best.motionRes.holdDir, best.motionRes.chargeSeq);
        buffer.setLastConsumedMotionSeq(latest.seq);
      }
      if (best.skill.name && best.motionRes.kind !== 'none') {
        buffer.markMatchedSkill(best.skill.name);
      }
    }

    return best.skill;
  }

  /**
   * Detects double-tap forward dash (6,5,6) or backdash (4,5,4) within window.
   * Returns 'forward' | 'back' | null.
   */
  function hasDash(buffer, opts) {
    if (!buffer) return null;
    opts = opts || {};
    var windowFrames = clampInt(opts.window, 4, 20, DEFAULT_DASH_WINDOW);
    var consume = opts.consume !== false;
    var frames = buffer.getFrames();
    var n = frames.length;
    if (n < 3) return null;

    var latest = frames[n - 1];
    var minSeq = buffer.getLastConsumedDashSeq();
    if (latest.seq <= minSeq) return null;

    var checkDir = function (targetDir) {
      if (latest.relDir !== targetDir) return false;
      var startIdx = Math.max(0, n - windowFrames);
      var midFound = false;
      for (var i = n - 2; i >= startIdx; i--) {
        if (frames[i].seq <= minSeq) break;
        var d = frames[i].relDir;
        if (!midFound) {
          if (d === targetDir) return false; // 必须先回中立/非目标方向再点第二次
          midFound = true;
        } else if (d === targetDir) {
          return true;
        }
      }
      return false;
    };

    var kind = checkDir(6) ? 'forward' : (checkDir(4) ? 'back' : null);
    if (kind && consume) {
      buffer.setLastConsumedDashSeq(latest.seq);
    }
    return kind;
  }

  return {
    KOF_BUTTONS: KOF_BUTTONS,
    SF_BUTTONS: SF_BUTTONS,
    ALL_BUTTONS: ALL_BUTTONS,
    DIR_ARROWS: DIR_ARROWS,
    DEFAULT_KEY_MAPS: DEFAULT_KEY_MAPS,
    resolveSOCD: resolveSOCD,
    toRelativeDir: toRelativeDir,
    normalizeButtons: normalizeButtons,
    listConnectedGamepads: listConnectedGamepads,
    attachGamepadListeners: attachGamepadListeners,
    createInputDevice: createInputDevice,
    createInputBuffer: createInputBuffer,
    matchCommands: matchCommands,
    hasDash: hasDash
  };
});
