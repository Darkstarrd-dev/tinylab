// ===================== pet-kit / actor-world.js =====================
// Zero-dependency 3-axis (x, y, z) lightweight physics & anti-overlap engine.
// Supports four modes:
//   - ground:  bottom-horizon patrol with gravity + horizontal pushbox separation
//   - side2d:  side-view fighting physics with gravity + horizontal pushbox separation
//   - free2d:  gravity-free top-down (x, z) roaming with elliptical MTV separation
//   - belt25d: 2.5D belt-scroller with gravity (y) + (x, z) elliptical MTV separation
(function (root, factory) {
  var api = factory();
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  }
  if (root) {
    root.PetKit = root.PetKit || {};
    root.PetKit.ActorWorld = api;
  }
})(typeof window !== 'undefined' ? window : (typeof globalThis !== 'undefined' ? globalThis : this), function () {
  'use strict';

  var VALID_MODES = { ground: true, free2d: true, side2d: true, belt25d: true };
  var EPS = 1e-6;

  function num(v, fallback) {
    return (typeof v === 'number' && isFinite(v)) ? v : fallback;
  }

  function defaultGravityForMode(mode) {
    return mode === 'free2d' ? 0 : 2100;
  }

  function normalizeBounds(raw) {
    var b = raw && typeof raw === 'object' ? raw : {};
    var minX = num(b.minX, 0);
    var maxX = num(b.maxX, 1280);
    var minY = num(b.minY, 0);
    var maxY = num(b.maxY, 720);
    var minZ = num(b.minZ, 0);
    var maxZ = num(b.maxZ, 720);
    if (maxX < minX) maxX = minX;
    if (maxY < minY) maxY = minY;
    if (maxZ < minZ) maxZ = minZ;
    return { minX: minX, maxX: maxX, minY: minY, maxY: maxY, minZ: minZ, maxZ: maxZ };
  }

  function normalizeActor(spec) {
    if (!spec || !spec.id) {
      throw new Error('actor-world: actor id is required');
    }
    var radius = Math.max(1, num(spec.radius, num(spec.halfW, 32)));
    var halfW = Math.max(1, num(spec.halfW, radius));
    var height = Math.max(1, num(spec.height, 120));
    var zHalf = Math.max(1, num(spec.zHalf, radius));
    var mass = Math.max(0.1, num(spec.mass, 1));
    return {
      id: String(spec.id),
      x: num(spec.x, 0),
      y: num(spec.y, 0),
      z: num(spec.z, 0),
      vx: num(spec.vx, 0),
      vy: num(spec.vy, 0),
      vz: num(spec.vz, 0),
      radius: radius,
      halfW: halfW,
      height: height,
      zHalf: zHalf,
      facing: spec.facing === -1 ? -1 : 1,
      grounded: !!spec.grounded,
      mass: mass,
      solid: spec.solid !== false,
      pinned: !!spec.pinned,
      meta: spec.meta || null
    };
  }

  function weightsForPair(a, b) {
    if (a.pinned && b.pinned) return { wa: 0, wb: 0 };
    if (a.pinned) return { wa: 0, wb: 1 };
    if (b.pinned) return { wa: 1, wb: 0 };
    var invA = 1 / Math.max(0.1, a.mass);
    var invB = 1 / Math.max(0.1, b.mass);
    var sum = invA + invB;
    return { wa: invA / sum, wb: invB / sum };
  }

  function verticalOverlaps(a, b) {
    return a.y < b.y + b.height && b.y < a.y + a.height;
  }

  function deterministicSign(a, b) {
    if (a.id < b.id) return -1;
    if (a.id > b.id) return 1;
    return -1;
  }

  function clampActorToBounds(a, bounds, mode) {
    var xSpan = bounds.maxX - bounds.minX;
    var minX = bounds.minX + Math.min(a.halfW, xSpan / 2);
    var maxX = bounds.maxX - Math.min(a.halfW, xSpan / 2);
    if (a.x < minX) {
      a.x = minX;
      if (a.vx < 0) a.vx = 0;
    } else if (a.x > maxX) {
      a.x = maxX;
      if (a.vx > 0) a.vx = 0;
    }

    if (mode === 'free2d' || mode === 'belt25d') {
      var zSpan = bounds.maxZ - bounds.minZ;
      var minZ = bounds.minZ + Math.min(a.zHalf, zSpan / 2);
      var maxZ = bounds.maxZ - Math.min(a.zHalf, zSpan / 2);
      if (a.z < minZ) {
        a.z = minZ;
        if (a.vz < 0) a.vz = 0;
      } else if (a.z > maxZ) {
        a.z = maxZ;
        if (a.vz > 0) a.vz = 0;
      }
    }

    if (mode === 'free2d') {
      a.y = bounds.minY;
      a.vy = 0;
      a.grounded = true;
      return;
    }

    var ySpan = bounds.maxY - bounds.minY;
    var maxY = bounds.maxY - Math.min(a.height, ySpan);
    if (a.y <= bounds.minY + EPS) {
      a.y = bounds.minY;
      if (a.vy < 0) a.vy = 0;
      a.grounded = true;
    } else if (a.y > maxY) {
      a.y = maxY;
      if (a.vy > 0) a.vy = 0;
      a.grounded = false;
    } else {
      a.grounded = false;
    }
  }

  function createWorld(config) {
    config = config && typeof config === 'object' ? config : {};
    var mode = VALID_MODES[config.mode] ? config.mode : 'ground';
    var bounds = normalizeBounds(config.bounds);
    var gravityExplicit = typeof config.gravity === 'number' && isFinite(config.gravity);
    var gravity = gravityExplicit ? config.gravity : defaultGravityForMode(mode);
    var onCollision = typeof config.onCollision === 'function' ? config.onCollision : null;
    var solverIterations = typeof config.solverIterations === 'number' && config.solverIterations > 0
      ? Math.min(12, Math.floor(config.solverIterations))
      : 4;

    var actors = new Map();

    function setMode(nextMode, nextBounds) {
      if (VALID_MODES[nextMode]) {
        mode = nextMode;
        if (!gravityExplicit) {
          gravity = defaultGravityForMode(mode);
        }
      }
      if (nextBounds) {
        bounds = normalizeBounds(nextBounds);
      }
      actors.forEach(function (a) { clampActorToBounds(a, bounds, mode); });
    }

    function setBounds(nextBounds) {
      bounds = normalizeBounds(nextBounds);
      actors.forEach(function (a) { clampActorToBounds(a, bounds, mode); });
    }

    function setHorizontalBounds(minX, maxX) {
      var nextMin = num(minX, bounds.minX);
      var nextMax = num(maxX, bounds.maxX);
      if (nextMax < nextMin) nextMax = nextMin;
      bounds.minX = nextMin;
      bounds.maxX = nextMax;
      actors.forEach(function (a) { clampActorToBounds(a, bounds, mode); });
    }

    function getDepthSortedActors() {
      var list = listActors();
      list.sort(function (a, b) {
        if (a.z !== b.z) return a.z - b.z;
        if (a.id < b.id) return -1;
        if (a.id > b.id) return 1;
        return 0;
      });
      return list;
    }

    function addActor(spec) {
      var a = normalizeActor(spec);
      clampActorToBounds(a, bounds, mode);
      actors.set(a.id, a);
      return a;
    }

    function removeActor(id) {
      return actors.delete(String(id));
    }

    function getActor(id) {
      return actors.get(String(id)) || null;
    }

    function listActors() {
      var list = [];
      actors.forEach(function (a) { list.push(a); });
      return list;
    }

    function resolveHorizontalPair(a, b, seen, emitEvents) {
      if (!verticalOverlaps(a, b)) return false;
      var minSep = a.halfW + b.halfW;
      var dx = b.x - a.x;
      var dist = Math.abs(dx);
      if (dist >= minSep - EPS) return false;

      var nx = dx === 0 ? -deterministicSign(a, b) : (dx > 0 ? 1 : -1);
      var overlap = minSep - dist;
      var w = weightsForPair(a, b);
      if (w.wa > 0 || w.wb > 0) {
        a.x -= nx * overlap * w.wa;
        b.x += nx * overlap * w.wb;
      }

      if (emitEvents && onCollision) {
        var pairKey = a.id < b.id ? (a.id + '\0' + b.id) : (b.id + '\0' + a.id);
        if (!seen[pairKey]) {
          seen[pairKey] = true;
          onCollision(a, b, { nx: nx, ny: 0, nz: 0, depth: overlap, mode: mode });
        }
      }
      return true;
    }

    // 2.5D 清版专用：仅当双方处于同一纵深带时触发水平推挤分离，不同行互不挡路
    function resolveBelt25DPair(a, b, seen, emitEvents) {
      if (!verticalOverlaps(a, b)) return false;
      var maxZ = a.zHalf + b.zHalf;
      if (Math.abs(b.z - a.z) > maxZ - EPS) return false;
      return resolveHorizontalPair(a, b, seen, emitEvents);
    }

    function resolveEllipticalXZPair(a, b, seen, emitEvents) {
      var rx = Math.max(1, a.halfW + b.halfW);
      var rz = Math.max(1, a.zHalf + b.zHalf);
      var dx = b.x - a.x;
      var dz = b.z - a.z;
      var u = dx / rx;
      var v = dz / rz;
      var normSq = u * u + v * v;
      if (normSq >= 1 - EPS) return false;

      var nx, nz, pushX, pushZ, depth;
      if (normSq < EPS) {
        var dir = -deterministicSign(a, b);
        nx = dir;
        nz = 0;
        pushX = dir * rx;
        pushZ = 0;
        depth = rx;
      } else {
        var normDist = Math.sqrt(normSq);
        var scale = (1 - normDist) / normDist;
        pushX = dx * scale;
        pushZ = dz * scale;
        depth = Math.sqrt(pushX * pushX + pushZ * pushZ);
        nx = depth > EPS ? (pushX / depth) : 1;
        nz = depth > EPS ? (pushZ / depth) : 0;
      }

      var w = weightsForPair(a, b);
      if (w.wa > 0 || w.wb > 0) {
        a.x -= pushX * w.wa;
        a.z -= pushZ * w.wa;
        b.x += pushX * w.wb;
        b.z += pushZ * w.wb;
      }

      if (emitEvents && onCollision) {
        var pairKey = a.id < b.id ? (a.id + '\0' + b.id) : (b.id + '\0' + a.id);
        if (!seen[pairKey]) {
          seen[pairKey] = true;
          onCollision(a, b, { nx: nx, ny: 0, nz: nz, depth: depth, mode: mode });
        }
      }
      return true;
    }

    function step(dtSec) {
      var dt = clampDt(dtSec);
      var list = listActors();
      var g = mode === 'free2d' ? 0 : gravity;

      // 1. Integrate non-pinned actors
      for (var i = 0; i < list.length; i++) {
        var a = list[i];
        if (!a.pinned) {
          a.x += num(a.vx, 0) * dt;
          if (mode === 'free2d' || mode === 'belt25d') {
            a.z += num(a.vz, 0) * dt;
          }
          if (mode !== 'free2d') {
            a.vy = num(a.vy, 0) - g * dt;
            a.y += a.vy * dt;
          }
        }
        clampActorToBounds(a, bounds, mode);
      }

      // 2. Deterministic multi-iteration separation solver
      var seen = {};
      for (var iter = 0; iter < solverIterations; iter++) {
        var moved = false;
        for (var p = 0; p < list.length; p++) {
          var a1 = list[p];
          if (!a1.solid) continue;
          for (var q = p + 1; q < list.length; q++) {
            var a2 = list[q];
            if (!a2.solid) continue;
            var hit = (mode === 'ground' || mode === 'side2d')
              ? resolveHorizontalPair(a1, a2, seen, true)
              : (mode === 'belt25d'
                ? resolveBelt25DPair(a1, a2, seen, true)
                : resolveEllipticalXZPair(a1, a2, seen, true));
            if (hit) moved = true;
          }
        }
        for (var c = 0; c < list.length; c++) {
          clampActorToBounds(list[c], bounds, mode);
        }
        if (!moved) break;
      }

      return list;
    }

    function clampDt(dtSec) {
      if (typeof dtSec !== 'number' || !isFinite(dtSec) || dtSec <= 0) return 0;
      return dtSec > 0.1 ? 0.1 : dtSec;
    }

    return {
      getMode: function () { return mode; },
      setMode: setMode,
      getBounds: function () { return Object.assign({}, bounds); },
      setBounds: setBounds,
      setHorizontalBounds: setHorizontalBounds,
      getGravity: function () { return mode === 'free2d' ? 0 : gravity; },
      addActor: addActor,
      removeActor: removeActor,
      getActor: getActor,
      listActors: listActors,
      getDepthSortedActors: getDepthSortedActors,
      step: step
    };
  }

  return {
    createWorld: createWorld
  };
});
