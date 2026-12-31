// demo-fighter-lab-editor.js — Pure math, immutable edit session, dirty diff,
// and 3-granularity JSON export engine for Fighter Lab (Phase 4).
// Dual environment: exports window.FighterLabEditor and CommonJS module.exports.
// Zero host dependencies, zero disk/backend writes.
(function (root, factory) {
  var isCJS = typeof module === 'object' && module.exports && typeof require === 'function';
  var runtime = (root && root.PetKit && root.PetKit.Runtime) || (isCJS ? require('./pet-kit/pet-runtime.js') : null);
  var api = factory(runtime);
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  }
  if (root) {
    root.FighterLabEditor = api;
  }
})(typeof window !== 'undefined' ? window : (typeof globalThis !== 'undefined' ? globalThis : this), function (defaultRuntime) {
  'use strict';

  var MIN_BOX_SIZE = 8;
  var DEFAULT_HANDLE_RADIUS = 7;
  var FORBIDDEN_KEYS = { __proto__: true, constructor: true, prototype: true };

  var COMBAT_BOX_KEYS = ['pushbox', 'hurtboxStand', 'hurtboxCrouch', 'hurtboxAir'];
  var VALID_HIT_LEVELS = { high: true, mid: true, low: true, throw: true };
  var SKILL_DIFF_PATHS = [
    'frameData.startup',
    'frameData.active',
    'frameData.recovery',
    'frameData.invulnFrames',
    'frameData.armorFrames',
    'hit.level',
    'hit.damage',
    'hit.chipDamage',
    'hit.hitstun',
    'hit.blockstun',
    'hit.hitstop',
    'hit.knockdown',
    'hit.knockback.vx',
    'hit.knockback.vy',
    'hit.zDepth',
    'hit.hitbox',
    'projectile.speed',
    'projectile.radius',
    'projectile.spawnOffset.x',
    'projectile.spawnOffset.y',
    'projectile.ttlFrames',
    'projectile.hits',
    'projectile.style',
    'projectile.color'
  ];

  function num(v, fallback) {
    return (typeof v === 'number' && isFinite(v)) ? v : fallback;
  }

  function isPlainObject(v) {
    return !!v && typeof v === 'object' && !Array.isArray(v);
  }

  function deepClone(val) {
    if (val === null || typeof val !== 'object') return val;
    if (Array.isArray(val)) {
      var arr = new Array(val.length);
      for (var i = 0; i < val.length; i++) arr[i] = deepClone(val[i]);
      return arr;
    }
    var out = {};
    var keys = Object.keys(val);
    for (var j = 0; j < keys.length; j++) {
      var k = keys[j];
      out[k] = deepClone(val[k]);
    }
    return out;
  }

  function deepEqual(a, b) {
    if (a === b) return true;
    if (a === null || b === null || a === undefined || b === undefined) return false;
    if (typeof a !== typeof b) return false;
    if (typeof a !== 'object') return false;
    if (Array.isArray(a) !== Array.isArray(b)) return false;
    if (Array.isArray(a)) {
      if (a.length !== b.length) return false;
      for (var i = 0; i < a.length; i++) {
        if (!deepEqual(a[i], b[i])) return false;
      }
      return true;
    }
    var ka = Object.keys(a);
    var kb = Object.keys(b);
    if (ka.length !== kb.length) return false;
    for (var j = 0; j < ka.length; j++) {
      var k = ka[j];
      if (!Object.prototype.hasOwnProperty.call(b, k)) return false;
      if (!deepEqual(a[k], b[k])) return false;
    }
    return true;
  }

  function getPath(obj, dotPath) {
    var parts = String(dotPath || '').split('.');
    var cur = obj;
    for (var i = 0; i < parts.length; i++) {
      var seg = parts[i];
      if (!seg || FORBIDDEN_KEYS[seg] || cur === null || cur === undefined || typeof cur !== 'object') {
        return undefined;
      }
      if (!Object.prototype.hasOwnProperty.call(cur, seg)) return undefined;
      cur = cur[seg];
    }
    return cur;
  }

  function setPath(obj, dotPath, value) {
    var parts = String(dotPath || '').split('.');
    if (parts.length === 0) return false;
    var cur = obj;
    for (var i = 0; i < parts.length - 1; i++) {
      var seg = parts[i];
      if (!seg || FORBIDDEN_KEYS[seg]) return false;
      if (!isPlainObject(cur[seg])) {
        cur[seg] = {};
      }
      cur = cur[seg];
    }
    var leaf = parts[parts.length - 1];
    if (!leaf || FORBIDDEN_KEYS[leaf]) return false;
    cur[leaf] = deepClone(value);
    return true;
  }

  function deletePath(obj, dotPath) {
    var parts = String(dotPath || '').split('.');
    if (parts.length === 0) return;
    var cur = obj;
    for (var i = 0; i < parts.length - 1; i++) {
      var seg = parts[i];
      if (!seg || FORBIDDEN_KEYS[seg] || !isPlainObject(cur[seg])) return;
      cur = cur[seg];
    }
    var leaf = parts[parts.length - 1];
    if (leaf && !FORBIDDEN_KEYS[leaf] && Object.prototype.hasOwnProperty.call(cur, leaf)) {
      delete cur[leaf];
    }
  }

  function normalizeRect(rect) {
    if (!rect || typeof rect !== 'object') return null;
    var left = num(rect.left, num(rect.x, NaN));
    var top = num(rect.top, num(rect.y, NaN));
    var right = num(rect.right, isFinite(left) ? left + num(rect.width, num(rect.w, NaN)) : NaN);
    var bottom = num(rect.bottom, isFinite(top) ? top + num(rect.height, num(rect.h, NaN)) : NaN);
    if (!isFinite(left) || !isFinite(top) || !isFinite(right) || !isFinite(bottom)) return null;
    var l = Math.min(left, right);
    var r = Math.max(left, right);
    var t = Math.min(top, bottom);
    var b = Math.max(top, bottom);
    return { left: l, top: t, right: r, bottom: b, width: r - l, height: b - t };
  }

  function inferTransform(toScreenFn) {
    var p0 = toScreenFn(0, 0);
    var p1 = toScreenFn(100, 100);
    var originX = num(p0 && p0.x, 0);
    var originY = num(p0 && p0.y, 0);
    var fallbackZoom = Math.max(0.0001, Math.abs(num(p0 && p0.zoom, 1)));
    var rawScaleX = (num(p1 && p1.x, originX) - originX) / 100;
    var rawScaleY = (originY - num(p1 && p1.y, originY)) / 100;
    var scaleX = (isFinite(rawScaleX) && Math.abs(rawScaleX) > 1e-6) ? rawScaleX : fallbackZoom;
    var scaleY = (isFinite(rawScaleY) && Math.abs(rawScaleY) > 1e-6) ? rawScaleY : fallbackZoom;
    return { originX: originX, originY: originY, scaleX: scaleX, scaleY: scaleY };
  }

  /**
   * Converts a PetKit local box ({ x, y, w, h } or pushbox { w, h }) with
   * bottom-center origin, facing right, y upward-negative into a screen rectangle.
   */
  function localBoxToScreenRect(localBox, fighter, toScreenFn) {
    if (!localBox || typeof localBox !== 'object' || typeof toScreenFn !== 'function') return null;
    var facing = (fighter && fighter.facing === -1) ? -1 : 1;
    var fx = num(fighter && fighter.x, 0);
    var fy = num(fighter && fighter.y, 0);
    var bw = Math.max(0, num(localBox.w, 0));
    var bh = Math.max(0, num(localBox.h, 0));
    var isPushShape = localBox.x === undefined && localBox.y === undefined;
    var bx = isPushShape ? (-bw / 2) : num(localBox.x, 0);
    var by = isPushShape ? (-bh) : num(localBox.y, 0);

    var worldLeft = facing === 1 ? (fx + bx) : (fx - (bx + bw));
    var worldRight = facing === 1 ? (fx + bx + bw) : (fx - bx);
    var worldTop = fy - by;
    var worldBottom = fy - (by + bh);

    var tl = toScreenFn(worldLeft, worldTop);
    var br = toScreenFn(worldRight, worldBottom);
    var left = Math.min(num(tl.x, 0), num(br.x, 0));
    var right = Math.max(num(tl.x, 0), num(br.x, 0));
    var top = Math.min(num(tl.y, 0), num(br.y, 0));
    var bottom = Math.max(num(tl.y, 0), num(br.y, 0));
    return {
      left: left,
      top: top,
      right: right,
      bottom: bottom,
      width: right - left,
      height: bottom - top
    };
  }

  /**
   * Inverse of localBoxToScreenRect. Infers camera origin and zoom from toScreenFn(0,0)
   * and toScreenFn(100,100), handles facing = +1 / -1 mirroring, clamps w/h >= minSize,
   * and rounds coordinates to integers. Returns { w, h } in pushbox mode.
   */
  function screenRectToLocalBox(screenRect, fighter, toScreenFn, opts) {
    opts = opts || {};
    var rect = normalizeRect(screenRect);
    if (!rect || typeof toScreenFn !== 'function') return null;

    var minSize = Math.max(1, Math.round(num(opts.minSize, MIN_BOX_SIZE)));
    var tr = inferTransform(toScreenFn);
    var wx1 = (rect.left - tr.originX) / tr.scaleX;
    var wx2 = (rect.right - tr.originX) / tr.scaleX;
    var wy1 = (tr.originY - rect.top) / tr.scaleY;
    var wy2 = (tr.originY - rect.bottom) / tr.scaleY;

    var worldLeft = Math.min(wx1, wx2);
    var worldRight = Math.max(wx1, wx2);
    var worldBottom = Math.min(wy1, wy2);
    var worldTop = Math.max(wy1, wy2);

    var w = Math.max(minSize, Math.round(worldRight - worldLeft));
    var h = Math.max(minSize, Math.round(worldTop - worldBottom));

    var isPush = opts.pushbox === true || opts.isPushbox === true || opts.kind === 'pushbox';
    if (isPush) {
      return { w: w, h: h };
    }

    var facing = (fighter && fighter.facing === -1) ? -1 : 1;
    var fx = num(fighter && fighter.x, 0);
    var fy = num(fighter && fighter.y, 0);
    var x = facing === 1 ? Math.round(worldLeft - fx) : Math.round(fx - worldRight);
    var y = Math.round(fy - worldTop);
    return { x: x, y: y, w: w, h: h };
  }

  /**
   * Returns 8 resize handle descriptors for a screen rectangle.
   */
  function getBoxHandles(screenRect) {
    var r = normalizeRect(screenRect);
    if (!r) return [];
    var cx = (r.left + r.right) / 2;
    var cy = (r.top + r.bottom) / 2;
    return [
      { id: 'nw', x: r.left,  y: r.top,    cursor: 'nwse-resize' },
      { id: 'n',  x: cx,      y: r.top,    cursor: 'ns-resize' },
      { id: 'ne', x: r.right, y: r.top,    cursor: 'nesw-resize' },
      { id: 'e',  x: r.right, y: cy,       cursor: 'ew-resize' },
      { id: 'se', x: r.right, y: r.bottom, cursor: 'nwse-resize' },
      { id: 's',  x: cx,      y: r.bottom, cursor: 'ns-resize' },
      { id: 'sw', x: r.left,  y: r.bottom, cursor: 'nesw-resize' },
      { id: 'w',  x: r.left,  y: cy,       cursor: 'ew-resize' }
    ];
  }

  /**
   * Tests handles first, then rectangle interior ('move'), otherwise null.
   */
  function hitTestBox(mx, my, screenRect, handleRadius) {
    var r = normalizeRect(screenRect);
    if (!r || !isFinite(mx) || !isFinite(my)) return null;
    var rad = Math.max(2, num(handleRadius, DEFAULT_HANDLE_RADIUS));
    var handles = getBoxHandles(r);
    for (var i = 0; i < handles.length; i++) {
      var h = handles[i];
      if (Math.hypot(mx - h.x, my - h.y) <= rad) {
        return h.id;
      }
    }
    if (mx >= r.left && mx <= r.right && my >= r.top && my <= r.bottom) {
      return 'move';
    }
    return null;
  }

  function cursorForMode(mode) {
    if (!mode) return 'default';
    if (mode === 'move') return 'move';
    var map = {
      nw: 'nwse-resize', se: 'nwse-resize',
      ne: 'nesw-resize', sw: 'nesw-resize',
      n: 'ns-resize', s: 'ns-resize',
      e: 'ew-resize', w: 'ew-resize'
    };
    return map[mode] || 'default';
  }

  /**
   * Applies a screen-space move or 8-handle resize drag, clamping to minScreenSize
   * so opposite-edge crossings never produce negative dimensions or NaN.
   */
  function applyScreenDrag(initialRect, mode, dx, dy, minScreenSize) {
    var r = normalizeRect(initialRect);
    if (!r) return null;
    var ddx = num(dx, 0);
    var ddy = num(dy, 0);
    var minSize = Math.max(1, num(minScreenSize, MIN_BOX_SIZE));

    var left = r.left;
    var top = r.top;
    var right = r.right;
    var bottom = r.bottom;

    if (mode === 'move') {
      left += ddx;
      right += ddx;
      top += ddy;
      bottom += ddy;
    } else if (typeof mode === 'string' && mode.length > 0) {
      if (mode.indexOf('w') >= 0) {
        left = Math.min(left + ddx, right - minSize);
      }
      if (mode.indexOf('e') >= 0) {
        right = Math.max(right + ddx, left + minSize);
      }
      if (mode.indexOf('n') >= 0) {
        top = Math.min(top + ddy, bottom - minSize);
      }
      if (mode.indexOf('s') >= 0) {
        bottom = Math.max(bottom + ddy, top + minSize);
      }
    }

    return {
      left: left,
      top: top,
      right: right,
      bottom: bottom,
      width: right - left,
      height: bottom - top
    };
  }

  function findSkill(profile, skillId) {
    var list = (profile && Array.isArray(profile.skills)) ? profile.skills : [];
    for (var i = 0; i < list.length; i++) {
      if (list[i] && list[i].id === skillId) return list[i];
    }
    return null;
  }

  function sanitizeBoxValue(kind, boxVal, fallback) {
    var fb = isPlainObject(fallback) ? fallback : { x: 0, y: -100, w: 60, h: 60 };
    if (!isPlainObject(boxVal)) return null;
    var w = Math.max(MIN_BOX_SIZE, Math.round(num(boxVal.w, num(fb.w, 60))));
    var h = Math.max(MIN_BOX_SIZE, Math.round(num(boxVal.h, num(fb.h, 60))));
    if (kind === 'pushbox') {
      return { w: w, h: h };
    }
    var x = Math.round(num(boxVal.x, num(fb.x, 0)));
    var y = Math.round(num(boxVal.y, num(fb.y, -h)));
    return { x: x, y: y, w: w, h: h };
  }

  function sanitizeFramePair(val) {
    if (val === null || val === '' || (Array.isArray(val) && val.length === 0)) {
      return null;
    }
    if (!Array.isArray(val) || val.length < 2) return undefined;
    var s = Math.round(num(val[0], NaN));
    var e = Math.round(num(val[1], NaN));
    if (!isFinite(s) || !isFinite(e) || s <= 0 || e < s) return undefined;
    return [s, e];
  }

  function sanitizeSkillValue(path, val, baseSkill, currentSkill) {
    if (path === 'hit.hitbox') {
      var fbHb = (currentSkill && currentSkill.hit && currentSkill.hit.hitbox) ||
        (baseSkill && baseSkill.hit && baseSkill.hit.hitbox) ||
        { x: 24, y: -110, w: 72, h: 40 };
      return sanitizeBoxValue('hitbox', val, fbHb);
    }
    if (path === 'frameData.invulnFrames' || path === 'frameData.armorFrames') {
      return sanitizeFramePair(val);
    }
    if (path === 'frameData.startup' || path === 'frameData.active' || path === 'frameData.recovery') {
      if (typeof val !== 'number' || !isFinite(val)) return undefined;
      return Math.max(0, Math.round(val));
    }
    if (path === 'hit.level') {
      var lvl = String(val || '').trim();
      return VALID_HIT_LEVELS[lvl] ? lvl : undefined;
    }
    if (path === 'hit.knockdown') {
      return !!val;
    }
    if (path === 'hit.damage' || path === 'hit.chipDamage' || path === 'hit.hitstun' || path === 'hit.blockstun' || path === 'hit.hitstop') {
      if (typeof val !== 'number' || !isFinite(val)) return undefined;
      return Math.max(0, Math.round(val));
    }
    if (path === 'hit.knockback.vx' || path === 'hit.knockback.vy') {
      if (typeof val !== 'number' || !isFinite(val)) return undefined;
      return Math.round(val);
    }
    if (path === 'hit.zDepth') {
      if (typeof val !== 'number' || !isFinite(val)) return undefined;
      return Math.max(8, Math.min(120, Math.round(val)));
    }
    if (path === 'projectile.speed') {
      if (typeof val !== 'number' || !isFinite(val)) return undefined;
      return Math.max(10, Math.round(val));
    }
    if (path === 'projectile.radius') {
      if (typeof val !== 'number' || !isFinite(val)) return undefined;
      return Math.max(4, Math.round(val));
    }
    if (path === 'projectile.spawnOffset.x' || path === 'projectile.spawnOffset.y') {
      if (typeof val !== 'number' || !isFinite(val)) return undefined;
      return Math.round(val);
    }
    if (path === 'projectile.ttlFrames' || path === 'projectile.hits') {
      if (typeof val !== 'number' || !isFinite(val)) return undefined;
      return Math.max(1, Math.round(val));
    }
    if (path === 'projectile.style' || path === 'projectile.color') {
      return String(val === undefined || val === null ? '' : val).trim();
    }
    return val === undefined ? undefined : deepClone(val);
  }

  function applyEditsFallback(baseProfile, edits) {
    var out = deepClone(baseProfile || {});
    if (!isPlainObject(out.combat)) out.combat = {};
    if (!Array.isArray(out.skills)) out.skills = [];
    if (edits && isPlainObject(edits.combat)) {
      Object.keys(edits.combat).forEach(function (k) {
        if (!FORBIDDEN_KEYS[k]) out.combat[k] = deepClone(edits.combat[k]);
      });
    }
    if (edits && isPlainObject(edits.skillsById)) {
      Object.keys(edits.skillsById).forEach(function (sid) {
        var patch = edits.skillsById[sid];
        if (!isPlainObject(patch)) return;
        var target = findSkill(out, sid);
        if (!target) return;
        (function merge(dst, src) {
          Object.keys(src).forEach(function (k) {
            if (FORBIDDEN_KEYS[k]) return;
            if (isPlainObject(src[k]) && isPlainObject(dst[k])) merge(dst[k], src[k]);
            else dst[k] = deepClone(src[k]);
          });
        })(target, patch);
      });
    }
    return out;
  }

  function normalizeFrameWindowForCompare(v) {
    if (!Array.isArray(v) || v.length < 2) return null;
    var s = Math.floor(num(v[0], 0));
    var e = Math.floor(num(v[1], 0));
    if (s <= 0 || e < s) return null;
    return [s, e];
  }

  /**
   * Creates an immutable-baseline in-memory editing session.
   * Never mutates baseManifest or baseProfile.
   */
  function createEditSession(baseManifest, baseProfile, opts) {
    opts = opts || {};
    var runtime = opts.runtime || defaultRuntime;
    var baselineManifest = deepClone(isPlainObject(baseManifest) ? baseManifest : {});
    var baselineProfile = deepClone(
      isPlainObject(baseProfile)
        ? baseProfile
        : (runtime && typeof runtime.resolveCharacterProfile === 'function'
            ? runtime.resolveCharacterProfile(baselineManifest, {})
            : { combat: {}, skills: [] })
    );

    var edits = {
      combat: null,
      skillsById: {}
    };

    function getEffectiveProfile() {
      // Strip explicit nulls for frameData windows before PetKit mergeDeep,
      // and delete them afterward because mergeDeep ignores undefined.
      var cleanEdits = {
        combat: edits.combat ? deepClone(edits.combat) : null,
        skillsById: {}
      };
      var deleteWindows = {};
      var sIds = Object.keys(edits.skillsById);
      for (var i = 0; i < sIds.length; i++) {
        var sid = sIds[i];
        var patch = deepClone(edits.skillsById[sid]);
        if (patch && isPlainObject(patch.frameData)) {
          ['invulnFrames', 'armorFrames'].forEach(function (wk) {
            if (Object.prototype.hasOwnProperty.call(patch.frameData, wk) && patch.frameData[wk] === null) {
              if (!deleteWindows[sid]) deleteWindows[sid] = [];
              deleteWindows[sid].push(wk);
              delete patch.frameData[wk];
            }
          });
        }
        cleanEdits.skillsById[sid] = patch;
      }

      var effective = (runtime && typeof runtime.applyProfileEdits === 'function')
        ? runtime.applyProfileEdits(baselineProfile, cleanEdits)
        : applyEditsFallback(baselineProfile, cleanEdits);

      Object.keys(deleteWindows).forEach(function (sid) {
        var sk = findSkill(effective, sid);
        if (!sk || !isPlainObject(sk.frameData)) return;
        deleteWindows[sid].forEach(function (wk) {
          delete sk.frameData[wk];
        });
      });

      return effective;
    }

    function setCombatBox(kind, boxVal) {
      if (COMBAT_BOX_KEYS.indexOf(kind) < 0) return false;
      var eff = getEffectiveProfile();
      var fb = (eff.combat && eff.combat[kind]) || (baselineProfile.combat && baselineProfile.combat[kind]);
      var clean = sanitizeBoxValue(kind, boxVal, fb);
      if (!clean) return false;
      if (!edits.combat) edits.combat = {};
      edits.combat[kind] = clean;
      if (deepEqual(clean, baselineProfile.combat && baselineProfile.combat[kind])) {
        delete edits.combat[kind];
        if (Object.keys(edits.combat).length === 0) edits.combat = null;
      }
      return true;
    }

    function setCombatField(field, val) {
      if (!field || FORBIDDEN_KEYS[field]) return false;
      if (COMBAT_BOX_KEYS.indexOf(field) >= 0) {
        return setCombatBox(field, val);
      }
      var cleanVal;
      if (field === 'zDepthDefault') {
        if (typeof val !== 'number' || !isFinite(val)) return false;
        cleanVal = Math.max(8, Math.min(120, Math.round(val)));
      } else if (field === 'buttonLayout') {
        cleanVal = val === '6btn' ? '6btn' : '4btn';
      } else {
        cleanVal = deepClone(val);
      }
      if (!edits.combat) edits.combat = {};
      edits.combat[field] = cleanVal;
      if (deepEqual(cleanVal, baselineProfile.combat && baselineProfile.combat[field])) {
        delete edits.combat[field];
        if (Object.keys(edits.combat).length === 0) edits.combat = null;
      }
      return true;
    }

    function setSkillField(skillId, path, val) {
      if (!skillId || !path || typeof path !== 'string') return false;
      var baseSkill = findSkill(baselineProfile, skillId);
      if (!baseSkill) return false;
      var effSkill = findSkill(getEffectiveProfile(), skillId);
      var cleanVal = sanitizeSkillValue(path, val, baseSkill, effSkill);
      if (cleanVal === undefined) return false;

      if (!edits.skillsById[skillId]) edits.skillsById[skillId] = {};
      var patch = edits.skillsById[skillId];

      // Guard startup + active + recovery >= 1
      if (path === 'frameData.startup' || path === 'frameData.active' || path === 'frameData.recovery') {
        var curFd = (effSkill && isPlainObject(effSkill.frameData)) ? deepClone(effSkill.frameData) : {};
        var keyLeaf = path.split('.')[1];
        curFd[keyLeaf] = cleanVal;
        if (num(curFd.startup, 0) + num(curFd.active, 0) + num(curFd.recovery, 0) < 1) {
          cleanVal = 1;
        }
      }

      var applied = (cleanVal === null && (path === 'frameData.invulnFrames' || path === 'frameData.armorFrames'))
        ? setPath(patch, path, null)
        : setPath(patch, path, cleanVal);
      if (!applied) return false;

      // Prune patch entry if effective value equals baseline value
      var afterEff = findSkill(getEffectiveProfile(), skillId);
      var afterVal = getPath(afterEff, path);
      var baseVal = getPath(baseSkill, path);
      var isSame;
      if (path === 'frameData.invulnFrames' || path === 'frameData.armorFrames') {
        isSame = deepEqual(normalizeFrameWindowForCompare(afterVal), normalizeFrameWindowForCompare(baseVal));
      } else {
        isSame = deepEqual(afterVal, baseVal);
      }
      if (isSame) {
        deletePath(patch, path);
        // Cleanup empty nested objects
        ['frameData', 'hit', 'projectile'].forEach(function (sec) {
          if (isPlainObject(patch[sec])) {
            if (sec === 'hit' && isPlainObject(patch.hit.knockback) && Object.keys(patch.hit.knockback).length === 0) {
              delete patch.hit.knockback;
            }
            if (sec === 'projectile' && isPlainObject(patch.projectile.spawnOffset) && Object.keys(patch.projectile.spawnOffset).length === 0) {
              delete patch.projectile.spawnOffset;
            }
            if (Object.keys(patch[sec]).length === 0) delete patch[sec];
          }
        });
        if (Object.keys(patch).length === 0) {
          delete edits.skillsById[skillId];
        }
      }
      return true;
    }

    function getDirtySummary() {
      var eff = getEffectiveProfile();
      var dirtyCombatFields = [];
      var combatKeys = COMBAT_BOX_KEYS.concat(['zDepthDefault', 'buttonLayout']);
      var bCombat = baselineProfile.combat || {};
      var eCombat = eff.combat || {};
      for (var i = 0; i < combatKeys.length; i++) {
        var ck = combatKeys[i];
        if (!deepEqual(bCombat[ck], eCombat[ck])) {
          dirtyCombatFields.push(ck);
        }
      }

      var dirtySkillFields = {};
      var dirtySkillIds = [];
      var allSkills = Array.isArray(eff.skills) ? eff.skills : [];
      for (var s = 0; s < allSkills.length; s++) {
        var eSkill = allSkills[s];
        if (!eSkill || !eSkill.id) continue;
        var bSkill = findSkill(baselineProfile, eSkill.id);
        if (!bSkill) continue;
        var changed = [];
        for (var p = 0; p < SKILL_DIFF_PATHS.length; p++) {
          var dp = SKILL_DIFF_PATHS[p];
          var bv = getPath(bSkill, dp);
          var ev = getPath(eSkill, dp);
          if (dp === 'frameData.invulnFrames' || dp === 'frameData.armorFrames') {
            bv = normalizeFrameWindowForCompare(bv);
            ev = normalizeFrameWindowForCompare(ev);
          }
          if (!deepEqual(bv, ev)) {
            changed.push(dp);
          }
        }
        if (changed.length > 0) {
          dirtySkillIds.push(eSkill.id);
          dirtySkillFields[eSkill.id] = changed;
        }
      }

      var combatDirty = dirtyCombatFields.length > 0;
      var totalCount = dirtyCombatFields.length;
      for (var d = 0; d < dirtySkillIds.length; d++) {
        totalCount += dirtySkillFields[dirtySkillIds[d]].length;
      }

      return {
        hasChanges: combatDirty || dirtySkillIds.length > 0,
        totalChanges: totalCount,
        combatDirty: combatDirty,
        dirtyCombatFields: dirtyCombatFields,
        dirtySkillIds: dirtySkillIds,
        dirtySkillFields: dirtySkillFields
      };
    }

    function resetSkill(skillId) {
      if (!skillId) return;
      delete edits.skillsById[skillId];
    }

    function resetCombat() {
      edits.combat = null;
    }

    function resetAll() {
      edits.combat = null;
      edits.skillsById = {};
    }

    return {
      getBaselineManifest: function () { return deepClone(baselineManifest); },
      getBaselineProfile: function () { return deepClone(baselineProfile); },
      getEffectiveProfile: getEffectiveProfile,
      getEdits: function () { return deepClone(edits); },
      setCombatBox: setCombatBox,
      setCombatField: setCombatField,
      setSkillField: setSkillField,
      getDirtySummary: getDirtySummary,
      resetSkill: resetSkill,
      resetCombat: resetCombat,
      resetAll: resetAll
    };
  }

  /**
   * Granularity 1: single skill formatted JSON for replacing an item in pet.json skills[].
   */
  function buildSkillExportJSON(session, skillId) {
    if (!session || typeof session.getEffectiveProfile !== 'function' || !skillId) return '';
    var eff = session.getEffectiveProfile();
    var skill = findSkill(eff, skillId);
    if (!skill) return '';
    return JSON.stringify(skill, null, 2);
  }

  /**
   * Granularity 2: complete combat object formatted JSON.
   */
  function buildCombatExportJSON(session) {
    if (!session || typeof session.getEffectiveProfile !== 'function') return '';
    var eff = session.getEffectiveProfile();
    var c = (eff && eff.combat) || {};
    var out = {
      archetype: c.archetype || 'shoto',
      buttonLayout: c.buttonLayout === '6btn' ? '6btn' : '4btn',
      pushbox: deepClone(c.pushbox),
      hurtboxStand: deepClone(c.hurtboxStand),
      hurtboxCrouch: deepClone(c.hurtboxCrouch),
      hurtboxAir: deepClone(c.hurtboxAir),
      zDepthDefault: num(c.zDepthDefault, 28),
      aiStyle: deepClone(c.aiStyle || {})
    };
    return JSON.stringify(out, null, 2);
  }

  /**
   * Granularity 3: full pet.json preserving every untouched top-level and skill field
   * from baselineManifest, cleanly patching modified combat & skills.
   */
  function buildFullManifestJSON(session) {
    if (!session || typeof session.getBaselineManifest !== 'function' || typeof session.getEffectiveProfile !== 'function') {
      return '';
    }
    var out = session.getBaselineManifest();
    var eff = session.getEffectiveProfile();
    var summary = typeof session.getDirtySummary === 'function' ? session.getDirtySummary() : { combatDirty: true, dirtySkillIds: [] };

    if (summary.combatDirty || isPlainObject(out.combat)) {
      var c = (eff && eff.combat) || {};
      var baseCombat = isPlainObject(out.combat) ? deepClone(out.combat) : {};
      if (summary.combatDirty) {
        out.combat = Object.assign(baseCombat, {
          archetype: c.archetype || baseCombat.archetype || 'shoto',
          buttonLayout: c.buttonLayout === '6btn' ? '6btn' : '4btn',
          pushbox: deepClone(c.pushbox),
          hurtboxStand: deepClone(c.hurtboxStand),
          hurtboxCrouch: deepClone(c.hurtboxCrouch),
          hurtboxAir: deepClone(c.hurtboxAir),
          zDepthDefault: num(c.zDepthDefault, 28),
          aiStyle: deepClone(c.aiStyle || baseCombat.aiStyle || {})
        });
      }
    }

    if (summary.dirtySkillIds && summary.dirtySkillIds.length > 0) {
      if (Array.isArray(out.skills)) {
        var dirtySet = {};
        summary.dirtySkillIds.forEach(function (id) { dirtySet[id] = true; });
        var replaced = {};
        out.skills = out.skills.map(function (orig) {
          if (orig && orig.id && dirtySet[orig.id]) {
            var nextSk = findSkill(eff, orig.id);
            if (nextSk) {
              replaced[orig.id] = true;
              return deepClone(nextSk);
            }
          }
          return orig;
        });
        summary.dirtySkillIds.forEach(function (id) {
          if (!replaced[id]) {
            var missingSk = findSkill(eff, id);
            if (missingSk) out.skills.push(deepClone(missingSk));
          }
        });
      } else {
        out.skills = deepClone(eff.skills || []);
      }
    }

    if (!out.schemaVersion && (summary.combatDirty || (summary.dirtySkillIds && summary.dirtySkillIds.length > 0))) {
      out.schemaVersion = 3;
    }

    return JSON.stringify(out, null, 2);
  }

  return {
    MIN_BOX_SIZE: MIN_BOX_SIZE,
    COMBAT_BOX_KEYS: COMBAT_BOX_KEYS,
    localBoxToScreenRect: localBoxToScreenRect,
    screenRectToLocalBox: screenRectToLocalBox,
    getBoxHandles: getBoxHandles,
    hitTestBox: hitTestBox,
    cursorForMode: cursorForMode,
    applyScreenDrag: applyScreenDrag,
    createEditSession: createEditSession,
    buildSkillExportJSON: buildSkillExportJSON,
    buildCombatExportJSON: buildCombatExportJSON,
    buildFullManifestJSON: buildFullManifestJSON
  };
});
