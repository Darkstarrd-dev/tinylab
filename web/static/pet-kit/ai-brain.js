// ===================== pet-kit / ai-brain.js =====================
// Zero-dependency social behavior state machine, bounded memory manager with
// async LLM compaction & deterministic fallback, and token-guarded autonomous
// social orchestrator. Runs identically in Browser and headless Node/Bun.
//
// Decoupling rule: zero host globals, zero hardcoded endpoints, zero storage.
// All persistence and LLM completions are injected via explicit adapters.
(function (root, factory) {
  var api = factory();
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  }
  if (root) {
    root.PetKit = root.PetKit || {};
    root.PetKit.AiBrain = api;
  }
})(typeof window !== 'undefined' ? window : (typeof globalThis !== 'undefined' ? globalThis : this), function () {
  'use strict';

  var MAX_MEMORY_BYTES = 16 * 1024;
  var MAX_MEMORY_ENTRIES = 32;
  var MAX_LONG_TERM_NOTES = 5;
  var MAX_NOTE_LEN = 80;
  var MAX_SUMMARY_LEN = 180;
  var MAX_BUBBLE_LEN = 100;
  var MAX_NAME_LEN = 24;
  var MAX_LABEL_LEN = 16;
  var KEEP_RECENT_ON_COMPACT = 3;
  var DEFAULT_COMPACT_AT = 12;
  var MIN_COMPACT_AT = 6;
  var MAX_COMPACT_AT = 32;
  var MIN_COOLDOWN_SEC = 30;
  var MAX_COOLDOWN_SEC = 3600;
  var DEFAULT_COOLDOWN_SEC = 120;
  var MIN_TURNS = 2;
  var MAX_TURNS = 6;
  var DEFAULT_TURNS = 3;
  var DEFAULT_MAX_SESSIONS_PER_HOUR = 20;
  var ONE_HOUR_MS = 60 * 60 * 1000;
  var DEFAULT_BUBBLE_DURATION_MS = 3500;
  var DEFAULT_TURN_DELAY_MS = 2200;
  var VALID_EMOTIONS = { happy: true, angry: true, shy: true, talk: true };

  var DEFAULT_RELATION_LABELS = {
    bestFriend: '挚友',
    friend: '好友',
    acquaintance: '熟人',
    rival: '损友',
    nemesis: '劲敌'
  };

  function clamp(val, min, max, fallback) {
    if (typeof val !== 'number' || !isFinite(val)) return fallback;
    if (val < min) return min;
    if (val > max) return max;
    return val;
  }

  function lerp(a, b, t) {
    return a + (b - a) * clamp(t, 0, 1, 0);
  }

  function truncateChars(str, maxLen) {
    var s = String(str == null ? '' : str).replace(/\s+/g, ' ').trim();
    if (!maxLen || maxLen <= 0) return '';
    // 按 Unicode 码点截断，避免把 emoji / 代理对截成半个
    var chars = Array.from(s);
    if (chars.length <= maxLen) return s;
    return chars.slice(0, maxLen).join('').trim();
  }

  function utf8ByteLength(str) {
    var s = String(str == null ? '' : str);
    var bytes = 0;
    for (var i = 0; i < s.length; i++) {
      var code = s.charCodeAt(i);
      if (code < 0x80) {
        bytes += 1;
      } else if (code < 0x800) {
        bytes += 2;
      } else if (code >= 0xD800 && code <= 0xDBFF && i + 1 < s.length) {
        var next = s.charCodeAt(i + 1);
        if (next >= 0xDC00 && next <= 0xDFFF) {
          bytes += 4;
          i++;
        } else {
          bytes += 3;
        }
      } else {
        bytes += 3;
      }
    }
    return bytes;
  }

  function relationLabelForAffinity(affinity, labels) {
    var tbl = labels && typeof labels === 'object' ? labels : DEFAULT_RELATION_LABELS;
    var a = clamp(Math.round(Number(affinity) || 0), -100, 100, 0);
    var out = '';
    if (a >= 60) out = tbl.bestFriend || DEFAULT_RELATION_LABELS.bestFriend;
    else if (a >= 20) out = tbl.friend || DEFAULT_RELATION_LABELS.friend;
    else if (a >= -19) out = tbl.acquaintance || DEFAULT_RELATION_LABELS.acquaintance;
    else if (a >= -59) out = tbl.rival || DEFAULT_RELATION_LABELS.rival;
    else out = tbl.nemesis || DEFAULT_RELATION_LABELS.nemesis;
    return truncateChars(out, MAX_LABEL_LEN);
  }

  function pairKeyOf(idA, idB) {
    var a = String(idA || '');
    var b = String(idB || '');
    return a < b ? (a + '\0' + b) : (b + '\0' + a);
  }

  function stripCodeFences(text) {
    var s = String(text == null ? '' : text).trim();
    if (s.indexOf('```') === 0) {
      s = s.replace(/^```[a-zA-Z0-9_-]*\s*\n?/, '').replace(/\n?```\s*$/, '').trim();
    }
    return s;
  }

  function parseEmotionTag(rawText) {
    var s = String(rawText == null ? '' : rawText).trim();
    s = s.replace(/<think>[\s\S]*?<\/think>/gi, '').trim();
    var emotion = 'talk';
    var m = s.match(/^\[\s*(happy|angry|shy|talk)\s*\]\s*/i);
    if (m) {
      var tag = m[1].toLowerCase();
      if (VALID_EMOTIONS[tag]) emotion = tag;
      s = s.slice(m[0].length).trim();
    } else {
      var tail = s.match(/\s*\[\s*(happy|angry|shy|talk)\s*\]$/i);
      if (tail) {
        var tTag = tail[1].toLowerCase();
        if (VALID_EMOTIONS[tTag]) emotion = tTag;
        s = s.slice(0, s.length - tail[0].length).trim();
      }
    }
    // 去掉多余首尾成对引号
    if (s.length >= 2 && ((s[0] === '"' && s[s.length - 1] === '"') || (s[0] === '“' && s[s.length - 1] === '”'))) {
      s = s.slice(1, -1).trim();
    }
    return {
      text: truncateChars(s, MAX_BUBBLE_LEN),
      emotion: emotion
    };
  }

  function parseSummaryJSON(rawText, fallbackNameA, fallbackNameB) {
    var cleaned = stripCodeFences(String(rawText == null ? '' : rawText).replace(/<think>[\s\S]*?<\/think>/gi, ''));
    var obj = null;
    try {
      obj = JSON.parse(cleaned);
    } catch (_) {
      var match = cleaned.match(/\{[\s\S]*\}/);
      if (match) {
        try { obj = JSON.parse(match[0]); } catch (__) { obj = null; }
      }
    }
    if (obj && typeof obj === 'object') {
      var sum = truncateChars(obj.summary || '', MAX_SUMMARY_LEN);
      var dA = Math.round(clamp(Number(obj.deltaA), -20, 20, 0));
      var dB = Math.round(clamp(Number(obj.deltaB), -20, 20, dA));
      if (sum) {
        return { summary: sum, deltaA: dA, deltaB: dB };
      }
    }
    var nameA = truncateChars(fallbackNameA || 'Pet A', MAX_NAME_LEN);
    var nameB = truncateChars(fallbackNameB || 'Pet B', MAX_NAME_LEN);
    return {
      summary: truncateChars(nameA + ' 和 ' + nameB + ' 进行了简短互动。', MAX_SUMMARY_LEN),
      deltaA: 2,
      deltaB: 2
    };
  }

  function parseCompactedNotes(rawText) {
    var cleaned = stripCodeFences(String(rawText == null ? '' : rawText).replace(/<think>[\s\S]*?<\/think>/gi, ''));
    var arr = null;
    try {
      var parsed = JSON.parse(cleaned);
      if (Array.isArray(parsed)) arr = parsed;
      else if (parsed && Array.isArray(parsed.notes)) arr = parsed.notes;
    } catch (_) {
      var m = cleaned.match(/\[[\s\S]*\]/);
      if (m) {
        try {
          var p2 = JSON.parse(m[0]);
          if (Array.isArray(p2)) arr = p2;
        } catch (__) { arr = null; }
      }
    }
    if (!arr) {
      arr = cleaned.split(/\r?\n/)
        .map(function (line) { return line.replace(/^\s*(?:[-*•]|\d+[.)])\s*/, '').trim(); })
        .filter(Boolean);
    }
    var seen = {};
    var out = [];
    for (var i = 0; i < arr.length; i++) {
      var item = arr[i];
      if (item && typeof item === 'object') {
        item = item.note || item.text || item.summary || '';
      }
      var text = truncateChars(item, MAX_NOTE_LEN);
      if (!text || seen[text]) continue;
      seen[text] = true;
      out.push(text);
      if (out.length >= MAX_LONG_TERM_NOTES) break;
    }
    return out;
  }

  function sleepWithSignal(ms, signal) {
    if (!ms || ms <= 0) {
      if (signal && signal.aborted) return Promise.reject(makeAbortError());
      return Promise.resolve();
    }
    return new Promise(function (resolve, reject) {
      if (signal && signal.aborted) {
        reject(makeAbortError());
        return;
      }
      var settled = false;
      var timer = setTimeout(function () {
        if (settled) return;
        settled = true;
        if (signal && onAbort) {
          try { signal.removeEventListener('abort', onAbort); } catch (_) {}
        }
        resolve();
      }, ms);
      var onAbort = function () {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        reject(makeAbortError());
      };
      if (signal && typeof signal.addEventListener === 'function') {
        signal.addEventListener('abort', onAbort, { once: true });
      }
    });
  }

  function makeAbortError() {
    var err = new Error('social interaction aborted');
    err.name = 'AbortError';
    return err;
  }

  // ===================== 1. 本地零 Token 社交行为状态机 =====================

  /**
   * Creates a deterministic, zero-token autonomous behavior controller for
   * multi-pet stages supporting `ground` (1D horizontal patrol) and `free2d`
   * (full-viewport planar roaming).
   */
  function createSocialBehavior(opts) {
    opts = opts || {};
    var getBounds = typeof opts.getBounds === 'function' ? opts.getBounds : null;
    var getMode = typeof opts.getMode === 'function' ? opts.getMode : null;
    var nowFn = typeof opts.now === 'function' ? opts.now : Date.now;
    var rng = typeof opts.rng === 'function' ? opts.rng : Math.random;
    var onEncounter = typeof opts.onEncounter === 'function' ? opts.onEncounter : null;

    var viewRadius = Math.max(40, clamp(opts.viewRadius, 40, 2000, 320));
    var encounterRadius = Math.max(20, clamp(opts.encounterRadius, 20, viewRadius, 150));
    var encounterCooldownMs = Math.max(1000, clamp(opts.encounterCooldownMs, 1000, 3600000, 45000));
    var greetDurationSec = clamp(opts.greetDurationSec, 0.5, 8, 2.0);
    var knockbackReactionSec = clamp(opts.knockbackReactionSec, 0.1, 2, 0.45);

    var states = new Map();
    var pairCooldowns = new Map();
    var talkingSet = new Set();
    var talkingPeerMap = new Map();

    function randUnit() {
      var v = Number(rng());
      if (!isFinite(v) || v < 0) return 0;
      if (v >= 1) return 0.999999;
      return v;
    }

    function ensureState(id) {
      var st = states.get(id);
      if (!st) {
        st = {
          state: 'idle',
          timer: 0.6 + randUnit() * 1.4,
          targetX: null,
          targetZ: null,
          peerId: null,
          bumpTimer: 0,
          bumpAnim: '',
          recommendedAnim: 'idle'
        };
        states.set(id, st);
      }
      return st;
    }

    function extractTraits(profile) {
      var raw = (profile && profile.traits) || (profile && profile.persona && profile.persona.traits) || {};
      return {
        liveliness: clamp(raw.liveliness, 0, 1, 0.6),
        aggression: clamp(raw.aggression, 0, 1, 0.4),
        sociability: clamp(raw.sociability, 0, 1, 0.7),
        caution: clamp(raw.caution, 0, 1, 0.5)
      };
    }

    function affinityBetween(profiles, idA, idB) {
      var pA = profiles && (profiles[idA] || (profiles.get && profiles.get(idA)));
      if (!pA) return 0;
      if (pA.affinities && typeof pA.affinities[idB] === 'number') return pA.affinities[idB];
      if (pA.relations && pA.relations[idB] && typeof pA.relations[idB].affinity === 'number') {
        return pA.relations[idB].affinity;
      }
      return 0;
    }

    function lookupMap(mapLike, id) {
      if (!mapLike) return null;
      if (typeof mapLike.get === 'function') return mapLike.get(id) || null;
      return mapLike[id] || null;
    }

    function pickWanderTarget(actor, bounds, mode) {
      var minX = bounds.minX + Math.min(actor.halfW, (bounds.maxX - bounds.minX) / 2);
      var maxX = bounds.maxX - Math.min(actor.halfW, (bounds.maxX - bounds.minX) / 2);
      var tx = minX + randUnit() * Math.max(0, maxX - minX);
      var tz = actor.z;
      if (mode === 'free2d') {
        var minZ = bounds.minZ + Math.min(actor.zHalf, (bounds.maxZ - bounds.minZ) / 2);
        var maxZ = bounds.maxZ - Math.min(actor.zHalf, (bounds.maxZ - bounds.minZ) / 2);
        tz = minZ + randUnit() * Math.max(0, maxZ - minZ);
      }
      return { x: tx, z: tz };
    }

    function setTalking(pairIds, active) {
      var ids = Array.isArray(pairIds) ? pairIds.map(String) : [];
      if (!active) {
        for (var i = 0; i < ids.length; i++) {
          talkingSet.delete(ids[i]);
          talkingPeerMap.delete(ids[i]);
        }
        return;
      }
      for (var j = 0; j < ids.length; j++) {
        talkingSet.add(ids[j]);
        if (ids.length >= 2) {
          talkingPeerMap.set(ids[j], ids[j === 0 ? 1 : 0]);
        }
      }
    }

    function notifyCollision(actorA, actorB, info) {
      if (!actorA || !actorB) return;
      var nx = info && typeof info.nx === 'number' ? info.nx : 0;
      if (!actorA.pinned) {
        var stA = ensureState(actorA.id);
        stA.bumpTimer = knockbackReactionSec;
        stA.bumpAnim = actorB.pinned ? 'jumping' : (nx > 0 ? 'running-left' : 'running-right');
      }
      if (!actorB.pinned) {
        var stB = ensureState(actorB.id);
        stB.bumpTimer = knockbackReactionSec;
        stB.bumpAnim = actorA.pinned ? 'jumping' : (nx > 0 ? 'running-right' : 'running-left');
      }
    }

    function step(dtSec, world, profiles, runtimeStates) {
      var dt = clamp(dtSec, 0, 0.1, 0);
      if (!world || typeof world.listActors !== 'function') return {};
      var mode = getMode ? getMode() : (typeof world.getMode === 'function' ? world.getMode() : 'ground');
      var bounds = getBounds ? getBounds() : (typeof world.getBounds === 'function' ? world.getBounds() : { minX: 0, maxX: 1280, minY: 0, maxY: 720, minZ: 0, maxZ: 720 });
      var actors = world.listActors();
      var now = nowFn();

      var activeIds = {};
      var availableActors = [];
      var snapshot = {};

      for (var i = 0; i < actors.length; i++) {
        var a = actors[i];
        activeIds[a.id] = true;
        var st = ensureState(a.id);
        var rt = lookupMap(runtimeStates, a.id) || {};
        var isAssistantBusy = (rt.activeRuns > 0) || (rt.pendingApprovals > 0) ||
          rt.baseAnimation === 'waiting' || rt.baseAnimation === 'running';
        var isDragging = !!a.pinned || !!rt.dragging;
        var isTalking = talkingSet.has(a.id) || !!rt.talking;

        if (st.bumpTimer > 0) {
          st.bumpTimer = Math.max(0, st.bumpTimer - dt);
        }

        if (isDragging) {
          st.state = 'dragging';
          st.targetX = null;
          st.targetZ = null;
          st.peerId = null;
          st.recommendedAnim = rt.dragAnimation || 'idle';
          continue;
        }
        if (isAssistantBusy) {
          st.state = 'assistant_busy';
          a.vx = 0;
          a.vz = 0;
          st.targetX = null;
          st.targetZ = null;
          st.peerId = null;
          st.recommendedAnim = rt.baseAnimation || 'running';
          continue;
        }
        if (isTalking) {
          st.state = 'talking';
          a.vx = 0;
          a.vz = 0;
          var talkPeerId = rt.talkPeerId || talkingPeerMap.get(a.id) || null;
          if (talkPeerId && typeof world.getActor === 'function') {
            var tp = world.getActor(talkPeerId);
            if (tp) a.facing = tp.x >= a.x ? 1 : -1;
          }
          st.recommendedAnim = 'talk';
          continue;
        }
        if (rt.paused) {
          st.state = 'idle';
          a.vx = 0;
          a.vz = 0;
          st.recommendedAnim = rt.baseAnimation || 'idle';
          continue;
        }
        availableActors.push(a);
      }

      // 清理已移除实例的状态
      var existingKeys = Array.from(states.keys());
      for (var k = 0; k < existingKeys.length; k++) {
        if (!activeIds[existingKeys[k]]) states.delete(existingKeys[k]);
      }

      // 社交感知与相遇检测（仅在空闲/漫步/靠近的可用实体之间）
      var encounteredThisStep = {};
      for (var p = 0; p < availableActors.length; p++) {
        var actA = availableActors[p];
        var stA = ensureState(actA.id);
        var profA = lookupMap(profiles, actA.id);
        var traitsA = extractTraits(profA);
        var speedA = lerp(38, 128, traitsA.liveliness);

        if (stA.state === 'greet') {
          stA.timer -= dt;
          actA.vx = 0;
          actA.vz = 0;
          if (stA.peerId && typeof world.getActor === 'function') {
            var greetPeer = world.getActor(stA.peerId);
            if (greetPeer) actA.facing = greetPeer.x >= actA.x ? 1 : -1;
          }
          stA.recommendedAnim = 'waving';
          if (stA.timer <= 0) {
            stA.state = 'idle';
            stA.peerId = null;
            stA.timer = lerp(3.6, 1.0, traitsA.liveliness) * (0.7 + randUnit() * 0.6);
          }
          continue;
        }

        // 寻找社交视野内最合适的伙伴
        var bestPeer = null;
        var bestDist = Infinity;
        for (var q = 0; q < availableActors.length; q++) {
          if (p === q) continue;
          var actB = availableActors[q];
          var stB = ensureState(actB.id);
          if (stB.state === 'greet') continue;
          var dx = actB.x - actA.x;
          var dz = mode === 'free2d' ? (actB.z - actA.z) : 0;
          var dist = mode === 'free2d' ? Math.hypot(dx, dz) : Math.abs(dx);
          if (dist > viewRadius) continue;

          var pk = pairKeyOf(actA.id, actB.id);
          var lastEnc = pairCooldowns.get(pk) || 0;
          if (now - lastEnc < encounterCooldownMs && lastEnc > 0) continue;

          var aff = affinityBetween(profiles, actA.id, actB.id);
          var profB = lookupMap(profiles, actB.id);
          var traitsB = extractTraits(profB);
          // 对低亲密度且高谨慎对象主动保持距离
          if (aff <= -40 && traitsA.caution > 0.55) continue;
          var willing = traitsA.sociability >= 0.35 || traitsB.sociability >= 0.5 || aff >= 15;
          if (!willing) continue;

          if (dist < bestDist) {
            bestDist = dist;
            bestPeer = actB;
          }
        }

        if (bestPeer && bestDist <= encounterRadius) {
          var epk = pairKeyOf(actA.id, bestPeer.id);
          if (!encounteredThisStep[epk]) {
            encounteredThisStep[epk] = true;
            pairCooldowns.set(epk, now);
            var stPeer = ensureState(bestPeer.id);

            stA.state = 'greet';
            stA.peerId = bestPeer.id;
            stA.timer = greetDurationSec;
            stA.targetX = null;
            stA.targetZ = null;
            stA.recommendedAnim = 'waving';
            actA.vx = 0;
            actA.vz = 0;
            actA.facing = bestPeer.x >= actA.x ? 1 : -1;

            stPeer.state = 'greet';
            stPeer.peerId = actA.id;
            stPeer.timer = greetDurationSec;
            stPeer.targetX = null;
            stPeer.targetZ = null;
            stPeer.recommendedAnim = 'waving';
            bestPeer.vx = 0;
            bestPeer.vz = 0;
            bestPeer.facing = actA.x >= bestPeer.x ? 1 : -1;

            if (onEncounter) {
              try {
                onEncounter(actA, bestPeer, { distance: bestDist, mode: mode });
              } catch (_) {}
            }
            continue;
          }
        }

        if (bestPeer && bestDist > encounterRadius) {
          stA.state = 'approach';
          stA.peerId = bestPeer.id;
          var adx = bestPeer.x - actA.x;
          var adz = mode === 'free2d' ? (bestPeer.z - actA.z) : 0;
          var adist = Math.max(1e-3, mode === 'free2d' ? Math.hypot(adx, adz) : Math.abs(adx));
          actA.vx = (adx / adist) * speedA;
          actA.vz = mode === 'free2d' ? (adz / adist) * speedA : 0;
          actA.facing = actA.vx >= 0 ? 1 : -1;
          stA.recommendedAnim = actA.vx >= 0 ? 'running-right' : 'running-left';
          continue;
        }

        // 普通空闲与漫步循环
        if (stA.state === 'approach') {
          stA.state = 'idle';
          stA.peerId = null;
          stA.timer = lerp(3.4, 0.9, traitsA.liveliness);
        }

        stA.timer -= dt;
        if (stA.state === 'idle' || stA.state === 'dragging' || stA.state === 'assistant_busy' || stA.state === 'talking') {
          stA.state = 'idle';
          actA.vx = 0;
          actA.vz = 0;
          stA.recommendedAnim = 'idle';
          if (stA.timer <= 0) {
            var moveChance = lerp(0.25, 0.92, traitsA.liveliness);
            if (randUnit() <= moveChance) {
              var tgt = pickWanderTarget(actA, bounds, mode);
              stA.state = 'wander';
              stA.targetX = tgt.x;
              stA.targetZ = tgt.z;
              stA.timer = 2.0 + randUnit() * 3.5;
            } else {
              stA.timer = lerp(4.2, 1.1, traitsA.liveliness) * (0.65 + randUnit() * 0.7);
            }
          }
        } else if (stA.state === 'wander') {
          var wdx = (stA.targetX !== null ? stA.targetX : actA.x) - actA.x;
          var wdz = mode === 'free2d' ? ((stA.targetZ !== null ? stA.targetZ : actA.z) - actA.z) : 0;
          var wdist = mode === 'free2d' ? Math.hypot(wdx, wdz) : Math.abs(wdx);
          if (wdist < 10 || stA.timer <= 0) {
            stA.state = 'idle';
            stA.targetX = null;
            stA.targetZ = null;
            actA.vx = 0;
            actA.vz = 0;
            stA.timer = lerp(4.2, 1.1, traitsA.liveliness) * (0.65 + randUnit() * 0.7);
            stA.recommendedAnim = 'idle';
          } else {
            actA.vx = (wdx / wdist) * speedA;
            actA.vz = mode === 'free2d' ? (wdz / wdist) * speedA : 0;
            if (Math.abs(actA.vx) > 2) actA.facing = actA.vx >= 0 ? 1 : -1;
            stA.recommendedAnim = actA.vx >= 0 ? 'running-right' : 'running-left';
          }
        }
      }

      for (var s = 0; s < actors.length; s++) {
        var act = actors[s];
        var stOut = ensureState(act.id);
        var rec = stOut.bumpTimer > 0 && stOut.bumpAnim ? stOut.bumpAnim : stOut.recommendedAnim;
        snapshot[act.id] = {
          state: stOut.state,
          recommendedAnim: rec,
          facing: act.facing,
          targetX: stOut.targetX,
          targetZ: stOut.targetZ,
          peerId: stOut.peerId,
          bumping: stOut.bumpTimer > 0
        };
      }
      return snapshot;
    }

    return {
      step: step,
      setTalking: setTalking,
      notifyCollision: notifyCollision,
      getState: function (id) {
        var st = states.get(String(id));
        return st ? Object.assign({}, st) : null;
      },
      resetCooldowns: function () { pairCooldowns.clear(); },
      reset: function () {
        states.clear();
        pairCooldowns.clear();
        talkingSet.clear();
        talkingPeerMap.clear();
      }
    };
  }

  // ===================== 2. 精简记忆与关系归并器 =====================

  function emptyMemoryDoc(instanceId) {
    return {
      version: 1,
      instanceId: String(instanceId || ''),
      relations: {},
      longTermNotes: [],
      recentMemories: [],
      lastCompactedAt: 0,
      updatedAt: 0
    };
  }

  function normalizeMemoryDoc(instanceId, raw, labels) {
    var src = raw && typeof raw === 'object' ? raw : {};
    var doc = emptyMemoryDoc(instanceId || src.instanceId || '');
    doc.lastCompactedAt = typeof src.lastCompactedAt === 'number' && isFinite(src.lastCompactedAt) ? Math.max(0, Math.round(src.lastCompactedAt)) : 0;
    doc.updatedAt = typeof src.updatedAt === 'number' && isFinite(src.updatedAt) ? Math.max(0, Math.round(src.updatedAt)) : 0;

    if (src.relations && typeof src.relations === 'object') {
      var rKeys = Object.keys(src.relations);
      for (var i = 0; i < rKeys.length; i++) {
        var rk = rKeys[i];
        var r = src.relations[rk];
        if (!r || typeof r !== 'object') continue;
        var tid = String(r.targetId || rk).trim();
        if (!tid) continue;
        var aff = Math.round(clamp(Number(r.affinity), -100, 100, 0));
        var inter = Math.max(0, Math.round(Number(r.interactions) || 0));
        doc.relations[tid] = {
          targetId: tid,
          targetName: truncateChars(r.targetName || '', MAX_NAME_LEN),
          affinity: aff,
          label: truncateChars(r.label || relationLabelForAffinity(aff, labels), MAX_LABEL_LEN),
          interactions: inter,
          updatedAt: typeof r.updatedAt === 'number' && isFinite(r.updatedAt) ? Math.round(r.updatedAt) : 0
        };
      }
    }

    if (Array.isArray(src.longTermNotes)) {
      var seenNote = {};
      for (var n = 0; n < src.longTermNotes.length; n++) {
        var note = truncateChars(src.longTermNotes[n], MAX_NOTE_LEN);
        if (!note || seenNote[note]) continue;
        seenNote[note] = true;
        doc.longTermNotes.push(note);
      }
      if (doc.longTermNotes.length > MAX_LONG_TERM_NOTES) {
        doc.longTermNotes = doc.longTermNotes.slice(doc.longTermNotes.length - MAX_LONG_TERM_NOTES);
      }
    }

    if (Array.isArray(src.recentMemories)) {
      for (var m = 0; m < src.recentMemories.length; m++) {
        var entry = src.recentMemories[m];
        if (!entry || typeof entry !== 'object') continue;
        var sum = truncateChars(entry.summary || '', MAX_SUMMARY_LEN);
        if (!sum) continue;
        doc.recentMemories.push({
          id: String(entry.id || ('m-' + doc.updatedAt + '-' + m)).slice(0, 64),
          peerId: String(entry.peerId || '').trim(),
          peerName: truncateChars(entry.peerName || '', MAX_NAME_LEN),
          summary: sum,
          relationDelta: Math.round(clamp(Number(entry.relationDelta), -100, 100, 0)),
          createdAt: typeof entry.createdAt === 'number' && isFinite(entry.createdAt) ? Math.round(entry.createdAt) : 0
        });
      }
      if (doc.recentMemories.length > MAX_MEMORY_ENTRIES) {
        doc.recentMemories = doc.recentMemories.slice(doc.recentMemories.length - MAX_MEMORY_ENTRIES);
      }
    }
    return doc;
  }

  function enforceByteLimit(doc) {
    while (utf8ByteLength(JSON.stringify(doc)) > MAX_MEMORY_BYTES) {
      if (doc.recentMemories.length > 0) {
        doc.recentMemories.shift();
        continue;
      }
      if (doc.longTermNotes.length > 0) {
        doc.longTermNotes.shift();
        continue;
      }
      var rKeys = Object.keys(doc.relations);
      if (rKeys.length > 0) {
        var oldestKey = rKeys[0];
        var oldestAt = doc.relations[oldestKey].updatedAt || 0;
        for (var i = 1; i < rKeys.length; i++) {
          var k = rKeys[i];
          var at = doc.relations[k].updatedAt || 0;
          if (at < oldestAt || (at === oldestAt && k < oldestKey)) {
            oldestKey = k;
            oldestAt = at;
          }
        }
        delete doc.relations[oldestKey];
        continue;
      }
      break;
    }
    return doc;
  }

  function cloneDoc(doc) {
    return JSON.parse(JSON.stringify(doc));
  }

  /**
   * Creates a bounded per-instance social memory manager with memory caching,
   * 16 KiB enforcement, async non-blocking LLM compaction, and reset epoch guards.
   */
  function createMemoryManager(storeAdapter, llmAdapter, opts) {
    if (!storeAdapter || typeof storeAdapter.load !== 'function' || typeof storeAdapter.save !== 'function' || typeof storeAdapter.reset !== 'function') {
      throw new Error('ai-brain: memory storeAdapter must implement load, save, and reset');
    }
    opts = opts || {};
    var nowFn = typeof opts.now === 'function' ? opts.now : Date.now;
    var labels = opts.relationLabels || DEFAULT_RELATION_LABELS;
    var defaultCompactAt = Math.round(clamp(opts.compactAt, MIN_COMPACT_AT, MAX_COMPACT_AT, DEFAULT_COMPACT_AT));
    var keepRecent = Math.round(clamp(opts.keepRecent, 1, 6, KEEP_RECENT_ON_COMPACT));
    var onCompacted = typeof opts.onCompacted === 'function' ? opts.onCompacted : null;

    var cache = new Map();
    var loadInFlight = new Map();
    var compactInFlight = new Map();
    var epochs = new Map();
    var seq = 0;

    function getEpoch(id) {
      return epochs.get(id) || 0;
    }

    function bumpEpoch(id) {
      var next = getEpoch(id) + 1;
      epochs.set(id, next);
      return next;
    }

    async function get(instanceId) {
      var id = String(instanceId || '').trim();
      if (!id) return emptyMemoryDoc('');
      if (cache.has(id)) return cloneDoc(cache.get(id));
      if (loadInFlight.has(id)) {
        var shared = await loadInFlight.get(id);
        return cloneDoc(shared);
      }
      var myEpoch = getEpoch(id);
      var p = (async function () {
        var raw = await storeAdapter.load(id);
        var doc = normalizeMemoryDoc(id, raw, labels);
        enforceByteLimit(doc);
        if (getEpoch(id) === myEpoch) {
          cache.set(id, doc);
        }
        return doc;
      })().finally(function () {
        if (loadInFlight.get(id) === p) loadInFlight.delete(id);
      });
      loadInFlight.set(id, p);
      var res = await p;
      return cloneDoc(res);
    }

    function invalidate(instanceId) {
      if (instanceId === undefined || instanceId === null || instanceId === '') {
        var allIds = {};
        cache.forEach(function (_, k) { allIds[k] = true; });
        loadInFlight.forEach(function (_, k) { allIds[k] = true; });
        compactInFlight.forEach(function (_, k) { allIds[k] = true; });
        epochs.forEach(function (_, k) { allIds[k] = true; });
        Object.keys(allIds).forEach(function (k) { bumpEpoch(k); });
        cache.clear();
        loadInFlight.clear();
        compactInFlight.clear();
        return;
      }
      var id = String(instanceId).trim();
      bumpEpoch(id);
      cache.delete(id);
      loadInFlight.delete(id);
      compactInFlight.delete(id);
    }

    function fallbackCompactNotes(existingNotes, oldMemories) {
      var seen = {};
      var merged = [];
      for (var i = 0; i < existingNotes.length; i++) {
        var eNote = truncateChars(existingNotes[i], MAX_NOTE_LEN);
        if (eNote && !seen[eNote]) {
          seen[eNote] = true;
          merged.push(eNote);
        }
      }
      for (var j = 0; j < oldMemories.length; j++) {
        var m = oldMemories[j];
        var rawText = (m.peerName ? ('[' + m.peerName + '] ') : '') + m.summary;
        var cand = truncateChars(rawText, MAX_NOTE_LEN);
        if (cand && !seen[cand]) {
          seen[cand] = true;
          merged.push(cand);
        }
      }
      if (merged.length > MAX_LONG_TERM_NOTES) {
        merged = merged.slice(merged.length - MAX_LONG_TERM_NOTES);
      }
      return merged;
    }

    function compact(instanceId, model, compactOpts) {
      var id = String(instanceId || '').trim();
      if (!id) return Promise.resolve(emptyMemoryDoc(''));
      if (compactInFlight.has(id)) return compactInFlight.get(id);
      compactOpts = compactOpts || {};
      var force = !!compactOpts.force;
      var compactAt = Math.round(clamp(compactOpts.compactAt, MIN_COMPACT_AT, MAX_COMPACT_AT, defaultCompactAt));
      var myEpoch = getEpoch(id);

      var task = (async function () {
        var doc = await get(id);
        if (getEpoch(id) !== myEpoch) return emptyMemoryDoc(id);
        if (!force && doc.recentMemories.length < compactAt) return doc;
        if (doc.recentMemories.length <= keepRecent && !force) return doc;

        var keepCount = Math.min(keepRecent, doc.recentMemories.length);
        var splitIdx = Math.max(0, doc.recentMemories.length - keepCount);
        var oldEntries = doc.recentMemories.slice(0, splitIdx);
        var keptEntries = doc.recentMemories.slice(splitIdx);
        if (oldEntries.length === 0) return doc;

        var nextNotes = null;
        var effModel = String(model || '').trim();
        if (llmAdapter && typeof llmAdapter.complete === 'function' && effModel) {
          try {
            var oldLines = oldEntries.map(function (e) {
              return '- ' + (e.peerName ? ('[' + e.peerName + '] ') : '') + e.summary;
            }).join('\n');
            var existingLines = doc.longTermNotes.length > 0
              ? doc.longTermNotes.map(function (n) { return '- ' + n; }).join('\n')
              : '（无）';
            var reply = await llmAdapter.complete({
              model: effModel,
              maxTokens: 200,
              signal: compactOpts.signal,
              messages: [
                {
                  role: 'system',
                  content: '你是记忆压缩助手。请将已有长期要点和旧回忆合并归纳为最多 5 条极其精简的长期记忆要点（每条不超过 60 字），只输出纯 JSON 字符串数组，不要解释。'
                },
                {
                  role: 'user',
                  content: '已有长期要点:\n' + existingLines + '\n\n需要归纳的旧回忆:\n' + oldLines
                }
              ]
            });
            var parsed = parseCompactedNotes(reply);
            if (parsed.length > 0) nextNotes = parsed;
          } catch (_) {
            // LLM 调用失败时优雅降级为规则去重归纳
            nextNotes = null;
          }
        }
        if (getEpoch(id) !== myEpoch) return emptyMemoryDoc(id);

        if (!nextNotes || nextNotes.length === 0) {
          nextNotes = fallbackCompactNotes(doc.longTermNotes, oldEntries);
        }

        // 基于最新缓存状态重新对齐，保留压缩期间新压入的回忆
        var latest = cache.has(id) ? cloneDoc(cache.get(id)) : doc;
        var oldIdSet = {};
        for (var oi = 0; oi < oldEntries.length; oi++) oldIdSet[oldEntries[oi].id] = true;
        var mergedRecent = latest.recentMemories.filter(function (entry) { return !oldIdSet[entry.id]; });
        if (mergedRecent.length === 0 && keptEntries.length > 0) {
          mergedRecent = keptEntries;
        }
        if (mergedRecent.length > MAX_MEMORY_ENTRIES) {
          mergedRecent = mergedRecent.slice(mergedRecent.length - MAX_MEMORY_ENTRIES);
        }

        var updated = {
          version: 1,
          instanceId: id,
          relations: latest.relations,
          longTermNotes: nextNotes.slice(0, MAX_LONG_TERM_NOTES),
          recentMemories: mergedRecent,
          lastCompactedAt: nowFn(),
          updatedAt: nowFn()
        };
        enforceByteLimit(updated);
        var saved = await storeAdapter.save(id, updated);
        if (getEpoch(id) !== myEpoch) return emptyMemoryDoc(id);
        var normSaved = normalizeMemoryDoc(id, saved || updated, labels);
        enforceByteLimit(normSaved);
        cache.set(id, normSaved);
        if (onCompacted) {
          try { onCompacted(id, cloneDoc(normSaved)); } catch (_) {}
        }
        return cloneDoc(normSaved);
      })().finally(function () {
        if (compactInFlight.get(id) === task) compactInFlight.delete(id);
      });

      compactInFlight.set(id, task);
      return task;
    }

    async function applyInteraction(selfId, payload) {
      var id = String(selfId || '').trim();
      if (!id) return emptyMemoryDoc('');
      payload = payload || {};
      var myEpoch = getEpoch(id);
      var doc = await get(id);
      if (getEpoch(id) !== myEpoch) return emptyMemoryDoc(id);

      var now = typeof payload.createdAt === 'number' && isFinite(payload.createdAt) ? Math.round(payload.createdAt) : nowFn();
      var peerId = String(payload.peerId || '').trim();
      var peerName = truncateChars(payload.peerName || peerId, MAX_NAME_LEN);
      var delta = Math.round(clamp(Number(payload.relationDelta), -100, 100, 0));

      if (peerId) {
        var prev = doc.relations[peerId] || { targetId: peerId, targetName: peerName, affinity: 0, interactions: 0, updatedAt: 0 };
        var nextAff = Math.round(clamp((prev.affinity || 0) + delta, -100, 100, 0));
        doc.relations[peerId] = {
          targetId: peerId,
          targetName: peerName || prev.targetName || peerId,
          affinity: nextAff,
          label: relationLabelForAffinity(nextAff, labels),
          interactions: Math.max(0, (prev.interactions || 0) + 1),
          updatedAt: now
        };
      }

      var summary = truncateChars(payload.summary || '', MAX_SUMMARY_LEN);
      if (summary) {
        seq += 1;
        doc.recentMemories.push({
          id: 'm-' + now + '-' + seq,
          peerId: peerId,
          peerName: peerName,
          summary: summary,
          relationDelta: delta,
          createdAt: now
        });
        if (doc.recentMemories.length > MAX_MEMORY_ENTRIES) {
          doc.recentMemories = doc.recentMemories.slice(doc.recentMemories.length - MAX_MEMORY_ENTRIES);
        }
      }

      doc.updatedAt = now;
      enforceByteLimit(doc);

      var saved = await storeAdapter.save(id, doc);
      if (getEpoch(id) !== myEpoch) return emptyMemoryDoc(id);
      var normSaved = normalizeMemoryDoc(id, saved || doc, labels);
      enforceByteLimit(normSaved);
      cache.set(id, normSaved);

      var compactAt = Math.round(clamp(payload.compactAt, MIN_COMPACT_AT, MAX_COMPACT_AT, defaultCompactAt));
      if (normSaved.recentMemories.length >= compactAt) {
        // 非阻塞异步归纳压缩，绝不阻塞交互主流程
        var p = compact(id, payload.model, { compactAt: compactAt, signal: payload.signal });
        if (p && typeof p.catch === 'function') p.catch(function () {});
      }

      return cloneDoc(normSaved);
    }

    async function reset(instanceId) {
      var id = String(instanceId || '').trim();
      if (!id) return emptyMemoryDoc('');
      bumpEpoch(id);
      cache.delete(id);
      loadInFlight.delete(id);
      compactInFlight.delete(id);
      var res = await storeAdapter.reset(id);
      var empty = normalizeMemoryDoc(id, res || emptyMemoryDoc(id), labels);
      cache.set(id, empty);
      return cloneDoc(empty);
    }

    function waitForCompaction(instanceId) {
      var id = String(instanceId || '').trim();
      return compactInFlight.get(id) || Promise.resolve(null);
    }

    return {
      get: get,
      invalidate: invalidate,
      applyInteraction: applyInteraction,
      compact: compact,
      reset: reset,
      waitForCompaction: waitForCompaction
    };
  }

  // ===================== 3. 高自治社交调度器（严格防烧 Token） =====================

  /**
   * Creates a token-guarded autonomous social conversation orchestrator.
   * Autonomous loops enforce 5 mandatory checks before issuing any LLM call:
   *   1) cfg.autonomousEnabled === true
   *   2) isVisible() === true
   *   3) no conversation currently in flight (global mutex)
   *   4) elapsed time >= max(30, cfg.cooldownSec) * 1000
   *   5) autonomous sessions within rolling 1h window < maxSessionsPerHour
   */
  function createSocialOrchestrator(opts) {
    opts = opts || {};
    var getConfig = typeof opts.getConfig === 'function' ? opts.getConfig : function () { return {}; };
    var getActivePets = typeof opts.getActivePets === 'function' ? opts.getActivePets : function () { return []; };
    var isVisible = typeof opts.isVisible === 'function' ? opts.isVisible : function () { return false; };
    var memoryManager = opts.memoryManager || null;
    var llmAdapter = opts.llmAdapter || null;
    var onBubble = typeof opts.onBubble === 'function' ? opts.onBubble : function () {};
    var onDialogueStateChange = typeof opts.onDialogueStateChange === 'function' ? opts.onDialogueStateChange : function () {};
    var nowFn = typeof opts.now === 'function' ? opts.now : Date.now;
    var rng = typeof opts.rng === 'function' ? opts.rng : Math.random;
    var maxSessionsPerHour = Math.max(1, Math.round(clamp(opts.maxSessionsPerHour, 1, 200, DEFAULT_MAX_SESSIONS_PER_HOUR)));
    var turnDelayMs = typeof opts.turnDelayMs === 'number' && isFinite(opts.turnDelayMs) && opts.turnDelayMs >= 0
      ? opts.turnDelayMs
      : DEFAULT_TURN_DELAY_MS;
    var bubbleDurationMs = typeof opts.bubbleDurationMs === 'number' && isFinite(opts.bubbleDurationMs) && opts.bubbleDurationMs >= 500
      ? opts.bubbleDurationMs
      : DEFAULT_BUBBLE_DURATION_MS;

    var inFlight = false;
    var lastAutonomousAt = 0;
    var sessionTimestamps = [];
    var activeAbortController = null;
    var activePairIds = [];

    function normalizedCfg() {
      var raw = getConfig() || {};
      return {
        autonomousEnabled: raw.autonomousEnabled === true,
        cooldownSec: Math.round(clamp(raw.cooldownSec, MIN_COOLDOWN_SEC, MAX_COOLDOWN_SEC, DEFAULT_COOLDOWN_SEC)),
        maxTurns: Math.round(clamp(raw.maxTurns, MIN_TURNS, MAX_TURNS, DEFAULT_TURNS)),
        memoryCompactAt: Math.round(clamp(raw.memoryCompactAt, MIN_COMPACT_AT, MAX_COMPACT_AT, DEFAULT_COMPACT_AT))
      };
    }

    function pruneHourWindow(now) {
      var cutoff = now - ONE_HOUR_MS;
      while (sessionTimestamps.length > 0 && sessionTimestamps[0] <= cutoff) {
        sessionTimestamps.shift();
      }
    }

    function checkAutonomousGuard() {
      var cfg = normalizedCfg();
      if (!cfg.autonomousEnabled) return { ok: false, reason: 'autonomous_disabled' };
      if (!isVisible()) return { ok: false, reason: 'hidden' };
      if (inFlight) return { ok: false, reason: 'busy' };
      var now = nowFn();
      if (lastAutonomousAt > 0 && (now - lastAutonomousAt) < cfg.cooldownSec * 1000) {
        return { ok: false, reason: 'cooldown' };
      }
      pruneHourWindow(now);
      if (sessionTimestamps.length >= maxSessionsPerHour) {
        return { ok: false, reason: 'hourly_budget' };
      }
      return { ok: true, cfg: cfg };
    }

    function isEligiblePet(pet) {
      if (!pet || !pet.id) return false;
      if (pet.enabled === false) return false;
      if (pet.busy || pet.dragging) return false;
      return String(pet.model || '').trim() !== '';
    }

    function weightedPick(list, excludeId) {
      var pool = list.filter(function (p) { return p.id !== excludeId; });
      if (pool.length === 0) return null;
      var total = 0;
      for (var i = 0; i < pool.length; i++) {
        var soc = (pool[i].traits && typeof pool[i].traits.sociability === 'number') ? pool[i].traits.sociability : 0.6;
        total += Math.max(0.1, soc);
      }
      var target = clamp(Number(rng()), 0, 0.999999, 0.5) * total;
      var acc = 0;
      for (var j = 0; j < pool.length; j++) {
        var s = (pool[j].traits && typeof pool[j].traits.sociability === 'number') ? pool[j].traits.sociability : 0.6;
        acc += Math.max(0.1, s);
        if (target <= acc) return pool[j];
      }
      return pool[pool.length - 1];
    }

    function pickPair(preferredPairIds) {
      var all = getActivePets() || [];
      var eligible = all.filter(isEligiblePet);
      if (eligible.length < 2) return null;

      if (Array.isArray(preferredPairIds) && preferredPairIds.length >= 2) {
        var byId = {};
        for (var i = 0; i < eligible.length; i++) byId[eligible[i].id] = eligible[i];
        var pA = byId[preferredPairIds[0]];
        var pB = byId[preferredPairIds[1]];
        if (pA && pB && pA.id !== pB.id) return [pA, pB];
      }

      var first = weightedPick(eligible, '');
      if (!first) return null;
      var second = weightedPick(eligible, first.id);
      if (!second) return null;
      return [first, second];
    }

    function formatRelationContext(mem, peerId, peerName) {
      if (!mem) return '你们刚刚认识，还没有互动回忆。';
      var rel = mem.relations && mem.relations[peerId];
      var parts = [];
      if (rel) {
        parts.push('你对' + peerName + '的印象：' + (rel.label || '熟人') + '（亲密度 ' + rel.affinity + '，互动 ' + rel.interactions + ' 次）');
      } else {
        parts.push('你对' + peerName + '的印象：初识（亲密度 0）');
      }
      if (Array.isArray(mem.recentMemories) && mem.recentMemories.length > 0) {
        var relevant = mem.recentMemories.filter(function (m) { return !m.peerId || m.peerId === peerId; }).slice(-3);
        if (relevant.length > 0) {
          parts.push('近期回忆：' + relevant.map(function (m) { return m.summary; }).join('；'));
        }
      }
      if (Array.isArray(mem.longTermNotes) && mem.longTermNotes.length > 0) {
        parts.push('长期印象：' + mem.longTermNotes.slice(-2).join('；'));
      }
      return parts.join('\n');
    }

    function abort() {
      if (activeAbortController) {
        try { activeAbortController.abort(); } catch (_) {}
      }
    }

    async function runConversation(petA, petB, runOpts) {
      runOpts = runOpts || {};
      var manual = !!runOpts.manual;

      if (inFlight) return { ok: false, reason: 'busy' };
      if (!petA || !petB || !petA.id || !petB.id || petA.id === petB.id) {
        return { ok: false, reason: 'invalid_pair' };
      }

      var missingIds = [];
      if (!String(petA.model || '').trim()) missingIds.push(petA.id);
      if (!String(petB.model || '').trim()) missingIds.push(petB.id);
      if (missingIds.length > 0) {
        return { ok: false, reason: 'missing_model', missingPetIds: missingIds };
      }

      if (!llmAdapter || typeof llmAdapter.complete !== 'function') {
        return { ok: false, reason: 'llm_unavailable' };
      }

      var cfg = normalizedCfg();
      if (!manual) {
        var guard = checkAutonomousGuard();
        if (!guard.ok) return guard;
      }

      var turns = Math.round(clamp(runOpts.maxTurns !== undefined ? runOpts.maxTurns : cfg.maxTurns, MIN_TURNS, MAX_TURNS, DEFAULT_TURNS));
      var pairIds = [petA.id, petB.id];
      var nameA = truncateChars(petA.name || petA.id, MAX_NAME_LEN);
      var nameB = truncateChars(petB.name || petB.id, MAX_NAME_LEN);

      var controller = typeof AbortController === 'function' ? new AbortController() : null;
      var externalSignal = runOpts.signal || null;
      var onExternalAbort = null;
      if (controller && externalSignal) {
        if (externalSignal.aborted) {
          controller.abort();
        } else if (typeof externalSignal.addEventListener === 'function') {
          onExternalAbort = function () { controller.abort(); };
          externalSignal.addEventListener('abort', onExternalAbort, { once: true });
        }
      }
      var signal = controller ? controller.signal : undefined;

      inFlight = true;
      activeAbortController = controller;
      activePairIds = pairIds;
      try {
        onDialogueStateChange(pairIds, true);
      } catch (_) {}

      var transcript = [];
      var emittedBubbles = [];

      try {
        var memA = memoryManager ? await memoryManager.get(petA.id) : null;
        var memB = memoryManager ? await memoryManager.get(petB.id) : null;
        var ctxA = formatRelationContext(memA, petB.id, nameB);
        var ctxB = formatRelationContext(memB, petA.id, nameA);

        var startTime = nowFn();
        if (!manual) {
          lastAutonomousAt = startTime;
          pruneHourWindow(startTime);
          sessionTimestamps.push(startTime);
        }

        for (var t = 0; t < turns; t++) {
          if (signal && signal.aborted) throw makeAbortError();
          if (!manual && !isVisible()) throw makeAbortError();

          var isATurn = (t % 2 === 0);
          var speaker = isATurn ? petA : petB;
          var listener = isATurn ? petB : petA;
          var speakerName = isATurn ? nameA : nameB;
          var listenerName = isATurn ? nameB : nameA;
          var speakerCtx = isATurn ? ctxA : ctxB;

          var sysPrompt = [
            '你是桌面宠物「' + speakerName + '」，正在和旁边的伙伴「' + listenerName + '」闲聊。',
            speaker.personaPrompt ? ('你的性格设定：' + speaker.personaPrompt) : '',
            speakerCtx,
            '要求：',
            '1. 用第一人称回复 1~2 句自然口语短句（不超过 60 字）。',
            '2. 开头必须带一个情绪标签：[happy]、[angry]、[shy] 或 [talk]。',
            '3. 不要输出 JSON、动作说明或 Markdown。'
          ].filter(Boolean).join('\n');

          var historyText = transcript.length === 0
            ? ('你刚好遇到「' + listenerName + '」，主动打个招呼聊一句吧。')
            : transcript.map(function (line) { return line.name + '：' + line.text; }).join('\n');

          var rawReply = await llmAdapter.complete({
            model: String(speaker.model).trim(),
            maxTokens: 180,
            signal: signal,
            messages: [
              { role: 'system', content: sysPrompt },
              { role: 'user', content: historyText }
            ]
          });
          if (signal && signal.aborted) throw makeAbortError();

          var parsed = parseEmotionTag(rawReply);
          if (!parsed.text) continue;

          transcript.push({ id: speaker.id, name: speakerName, text: parsed.text, emotion: parsed.emotion });
          var bubblePayload = {
            text: parsed.text,
            emotion: parsed.emotion,
            peerId: listener.id,
            durationMs: bubbleDurationMs
          };
          emittedBubbles.push({ instanceId: speaker.id, payload: bubblePayload });
          try {
            onBubble(speaker.id, bubblePayload);
          } catch (_) {}

          if (t + 1 < turns && turnDelayMs > 0) {
            await sleepWithSignal(turnDelayMs, signal);
          }
        }

        if (transcript.length === 0) {
          return { ok: false, reason: 'empty_reply' };
        }

        // 轻量总结与双向关系更新（失败优雅降级，绝不中断主流程）
        var summaryObj;
        try {
          var dialogText = transcript.map(function (l) { return l.name + '：' + l.text; }).join('\n');
          var sumRaw = await llmAdapter.complete({
            model: String(petA.model).trim(),
            maxTokens: 160,
            signal: signal,
            messages: [
              {
                role: 'system',
                content: '你是社交总结器。根据对话输出纯 JSON 对象：{"summary":"一句话客观总结（<=60字）","deltaA":-5到5的整数,"deltaB":-5到5的整数}。不要输出其他文字。'
              },
              {
                role: 'user',
                content: 'A=' + nameA + '，B=' + nameB + '\n对话：\n' + dialogText
              }
            ]
          });
          summaryObj = parseSummaryJSON(sumRaw, nameA, nameB);
        } catch (sumErr) {
          if (sumErr && sumErr.name === 'AbortError') throw sumErr;
          summaryObj = parseSummaryJSON('', nameA, nameB);
        }

        if (memoryManager) {
          await Promise.all([
            memoryManager.applyInteraction(petA.id, {
              peerId: petB.id,
              peerName: nameB,
              summary: summaryObj.summary,
              relationDelta: summaryObj.deltaA,
              model: String(petA.model).trim(),
              compactAt: cfg.memoryCompactAt,
              signal: signal
            }),
            memoryManager.applyInteraction(petB.id, {
              peerId: petA.id,
              peerName: nameA,
              summary: summaryObj.summary,
              relationDelta: summaryObj.deltaB,
              model: String(petB.model).trim(),
              compactAt: cfg.memoryCompactAt,
              signal: signal
            })
          ]);
        }

        return {
          ok: true,
          pairIds: pairIds,
          turns: emittedBubbles.length,
          bubbles: emittedBubbles,
          summary: summaryObj
        };
      } catch (err) {
        if (err && err.name === 'AbortError') {
          return { ok: false, reason: 'aborted' };
        }
        return {
          ok: false,
          reason: 'llm_error',
          error: (err && err.message) ? err.message : String(err)
        };
      } finally {
        if (externalSignal && onExternalAbort && typeof externalSignal.removeEventListener === 'function') {
          try { externalSignal.removeEventListener('abort', onExternalAbort); } catch (_) {}
        }
        if (activeAbortController === controller) {
          activeAbortController = null;
          activePairIds = [];
        }
        inFlight = false;
        try {
          onDialogueStateChange(pairIds, false);
        } catch (_) {}
      }
    }

    async function tick(preferredPairIds) {
      var guard = checkAutonomousGuard();
      if (!guard.ok) return guard;
      var pair = pickPair(preferredPairIds);
      if (!pair) return { ok: false, reason: 'no_eligible_pair' };
      return runConversation(pair[0], pair[1], {
        maxTurns: guard.cfg.maxTurns,
        manual: false
      });
    }

    return {
      tick: tick,
      runConversation: runConversation,
      abort: abort,
      pickPair: pickPair,
      canRunAutonomous: function () { return checkAutonomousGuard().ok; },
      isInFlight: function () { return inFlight; },
      getActivePairIds: function () { return activePairIds.slice(); },
      getStats: function () {
        pruneHourWindow(nowFn());
        return {
          inFlight: inFlight,
          lastAutonomousAt: lastAutonomousAt,
          sessionsInLastHour: sessionTimestamps.length,
          maxSessionsPerHour: maxSessionsPerHour
        };
      }
    };
  }

  // ===================== 4. 实时 60Hz 性格驱动格斗 AI 轨 =====================

  var FIGHTER_DIR_MIRROR = { 1: 3, 2: 2, 3: 1, 4: 6, 5: 5, 6: 4, 7: 9, 8: 8, 9: 7 };
  var FIGHTER_DIFFICULTY_PROFILES = {
    easy:   { reactionFrames: 14, blockRate: 0.28, antiAirRate: 0.18, superRate: 0.35, specialRate: 0.26, throwRate: 0.10, jumpRate: 0.12 },
    normal: { reactionFrames: 7,  blockRate: 0.56, antiAirRate: 0.48, superRate: 0.68, specialRate: 0.46, throwRate: 0.16, jumpRate: 0.16 },
    hard:   { reactionFrames: 3,  blockRate: 0.82, antiAirRate: 0.78, superRate: 0.92, specialRate: 0.68, throwRate: 0.22, jumpRate: 0.20 }
  };

  function toRawDirFromRel(relDir, facing) {
    var d = (typeof relDir === 'number' && relDir >= 1 && relDir <= 9) ? Math.round(relDir) : 5;
    return facing === -1 ? (FIGHTER_DIR_MIRROR[d] || 5) : d;
  }

  function resolvePrimaryButtonForSkill(skill) {
    if (!skill || !skill.input || !Array.isArray(skill.input.buttons) || skill.input.buttons.length === 0) {
      return ['LP'];
    }
    var tok = String(skill.input.buttons[0] || '').toUpperCase().trim();
    if (tok === 'P') return ['HP'];
    if (tok === 'K') return ['HK'];
    if (tok.indexOf('+') >= 0) return tok.split('+').filter(Boolean);
    return [tok];
  }

  function compileSkillToRelFrames(skill) {
    if (!skill || !skill.input) return [];
    var motion = String(skill.input.motion || '').trim();
    var btns = resolvePrimaryButtonForSkill(skill);
    var seq = [];

    if (!motion) {
      var relDir = skill.crouchOnly ? 2 : 5;
      seq.push({ relDir: relDir, buttons: btns });
      return seq;
    }

    if (motion === '22') {
      seq.push({ relDir: 2, buttons: [] });
      seq.push({ relDir: 2, buttons: [] });
      seq.push({ relDir: 5, buttons: [] });
      seq.push({ relDir: 5, buttons: [] });
      seq.push({ relDir: 2, buttons: btns });
      return seq;
    }

    var chargeMatch = motion.match(/^\[([1-9])\]([1-9])$/);
    if (chargeMatch) {
      var holdDir = Number(chargeMatch[1]);
      var releaseDir = Number(chargeMatch[2]);
      var holdFrames = Math.max(30, Math.round(Number(skill.input.chargeFrames) || 30)) + 4;
      for (var c = 0; c < holdFrames; c++) {
        seq.push({ relDir: holdDir, buttons: [] });
      }
      seq.push({ relDir: releaseDir, buttons: [] });
      seq.push({ relDir: releaseDir, buttons: btns });
      return seq;
    }

    // 常规数字记法：每段保留 1~2 帧以确保真实走通 InputCore 环形缓冲
    for (var i = 0; i < motion.length; i++) {
      var d = Number(motion[i]);
      if (!(d >= 1 && d <= 9)) continue;
      if (i === motion.length - 1) {
        seq.push({ relDir: d, buttons: [] });
        seq.push({ relDir: d, buttons: btns });
      } else {
        seq.push({ relDir: d, buttons: [] });
      }
    }
    return seq;
  }

  /**
   * Creates a zero-latency 60Hz personality-driven fighting AI.
   * Outputs real virtual motion frame sequences so AI uses the exact same
   * InputCore pipeline and Input History HUD as human players.
   */
  function createFighterAI(opts) {
    opts = opts || {};
    var diffKey = FIGHTER_DIFFICULTY_PROFILES[opts.difficulty] ? opts.difficulty : 'normal';
    var diff = FIGHTER_DIFFICULTY_PROFILES[diffKey];
    var rng = typeof opts.rng === 'function' ? opts.rng : Math.random;
    var profile = opts.profile || {};
    var rawTraits = opts.traits || (profile.persona && profile.persona.traits) || {};
    var traits = {
      liveliness: clamp(rawTraits.liveliness, 0, 1, 0.6),
      aggression: clamp(rawTraits.aggression, 0, 1, 0.5),
      sociability: clamp(rawTraits.sociability, 0, 1, 0.6),
      caution: clamp(rawTraits.caution, 0, 1, 0.5)
    };
    var skills = Array.isArray(profile.skills) ? profile.skills : [];
    var aiStyle = (profile.combat && profile.combat.aiStyle) || {};

    function findSkill(id, predicate) {
      if (id) {
        for (var i = 0; i < skills.length; i++) {
          if (skills[i] && skills[i].id === id) return skills[i];
        }
      }
      if (predicate) {
        for (var j = 0; j < skills.length; j++) {
          if (skills[j] && predicate(skills[j])) return skills[j];
        }
      }
      return null;
    }

    var superSkill = findSkill(aiStyle.superSkillId, function (s) { return s.category === 'super'; });
    var projSkill = findSkill(aiStyle.projectileSkillId, function (s) { return !!s.projectile && s.category === 'special'; });
    var antiAirSkill = findSkill(aiStyle.antiAirSkillId, function (s) { return s.category === 'special' && s.input && s.input.motion === '623'; });
    var rushSkill = findSkill(aiStyle.rushSkillId, function (s) { return s.category === 'special' && !s.projectile && s !== antiAirSkill; });
    var throwSkill = findSkill('', function (s) { return s.category === 'throw' && (!s.input || !s.input.motion); });
    var normals = skills.filter(function (s) { return s && s.category === 'normal' && !s.airOnly; });

    var queue = [];
    var cooldown = 0;
    var holdRelDir = 5;
    var holdFrames = 0;
    var staleFrames = 0;
    var lastTotalHp = -1;

    function randUnit() {
      var v = Number(rng());
      if (!isFinite(v) || v < 0) return 0;
      return v >= 1 ? 0.999999 : v;
    }

    function enqueueSkill(skill) {
      if (!skill) return false;
      var frames = compileSkillToRelFrames(skill);
      if (frames.length === 0) return false;
      queue = frames;
      return true;
    }

    function enqueueDashForward() {
      queue = [
        { relDir: 6, buttons: [] },
        { relDir: 5, buttons: [] },
        { relDir: 6, buttons: [] },
        { relDir: 6, buttons: [] }
      ];
    }

    function reset() {
      queue = [];
      cooldown = 0;
      holdRelDir = 5;
      holdFrames = 0;
      staleFrames = 0;
      lastTotalHp = -1;
    }

    function nextInput(matchState, selfSlot) {
      if (!matchState || matchState.phase !== 'fighting') {
        queue = [];
        holdFrames = 0;
        return { rawDir: 5, buttons: [] };
      }
      var self = selfSlot === 'p2' ? matchState.p2 : matchState.p1;
      var opp = selfSlot === 'p2' ? matchState.p1 : matchState.p2;
      if (!self || !opp) return { rawDir: 5, buttons: [] };

      var totalHp = (self.hp || 0) + (opp.hp || 0);
      var dist = Math.abs((opp.x || 0) - (self.x || 0));
      if (lastTotalHp < 0 || totalHp < lastTotalHp || dist < 130) {
        staleFrames = 0;
      } else {
        staleFrames += 1;
      }
      lastTotalHp = totalHp;

      // 正在执行拟真搓招序列时逐帧弹出
      if (queue.length > 0) {
        var step = queue.shift();
        return {
          rawDir: toRawDirFromRel(step.relDir, self.facing),
          buttons: step.buttons.slice()
        };
      }

      // 普攻命中/被防后自动尝试取消必杀或超杀
      if (self.state === 'attack' && self.hasConnected && dist < 210) {
        if (superSkill && self.meter >= (superSkill.meterCost || 100) && randUnit() < diff.superRate) {
          if (enqueueSkill(superSkill)) {
            var sf = queue.shift();
            return { rawDir: toRawDirFromRel(sf.relDir, self.facing), buttons: sf.buttons.slice() };
          }
        }
        var cancelSp = rushSkill || projSkill || antiAirSkill;
        if (cancelSp && randUnit() < diff.specialRate + traits.aggression * 0.25) {
          if (enqueueSkill(cancelSp)) {
            var spf = queue.shift();
            return { rawDir: toRawDirFromRel(spf.relDir, self.facing), buttons: spf.buttons.slice() };
          }
        }
      }

      // 若正在持续基础动作且未到决策冷却
      if (holdFrames > 0) {
        holdFrames -= 1;
        return { rawDir: toRawDirFromRel(holdRelDir, self.facing), buttons: [] };
      }

      if (cooldown > 0) {
        cooldown -= 1;
        // 等待间隙默认向对手方向轻度移动，避免双方原地发呆
        var idleDir = dist > 150 ? 6 : 5;
        return { rawDir: toRawDirFromRel(idleDir, self.facing), buttons: [] };
      }

      cooldown = Math.max(1, diff.reactionFrames + Math.floor(randUnit() * (diff.reactionFrames * 0.6 + 2)));

      // 检测飞向自己的飞行道具
      var incomingProj = false;
      var projs = matchState.projectiles || [];
      for (var pi = 0; pi < projs.length; pi++) {
        var pr = projs[pi];
        if (!pr || pr.ownerSlot === selfSlot) continue;
        var pDist = Math.abs(pr.x - self.x);
        var movingToward = (pr.x < self.x && pr.facing === 1) || (pr.x > self.x && pr.facing === -1);
        if (movingToward && pDist < 280) {
          incomingProj = true;
          break;
        }
      }

      // 防御与对空优先响应
      var oppAttacking = opp.state === 'attack';
      var oppAirborne = opp.grounded === false;
      if (oppAirborne && dist < 210 && self.grounded && antiAirSkill && randUnit() < diff.antiAirRate + traits.caution * 0.15) {
        if (enqueueSkill(antiAirSkill)) {
          var aaf = queue.shift();
          return { rawDir: toRawDirFromRel(aaf.relDir, self.facing), buttons: aaf.buttons.slice() };
        }
      }

      if ((incomingProj || (oppAttacking && dist < 230)) && self.grounded) {
        if (randUnit() < Math.min(0.95, diff.blockRate * (0.75 + traits.caution * 0.45))) {
          holdRelDir = oppAirborne ? 4 : (randUnit() < 0.6 ? 1 : 4);
          holdFrames = incomingProj ? 14 : (10 + Math.floor(randUnit() * 10));
          return { rawDir: toRawDirFromRel(holdRelDir, self.facing), buttons: [] };
        }
      }

      // 防双方发呆死锁：超过 140 帧未交手强制主动突进推进
      if (staleFrames > 140 && dist > 110) {
        if (randUnit() < 0.55) {
          enqueueDashForward();
          var df = queue.shift();
          return { rawDir: toRawDirFromRel(df.relDir, self.facing), buttons: df.buttons.slice() };
        }
        holdRelDir = 6;
        holdFrames = 24;
        return { rawDir: toRawDirFromRel(holdRelDir, self.facing), buttons: [] };
      }

      // 气满且距离合适时释放超杀
      if (superSkill && self.meter >= (superSkill.meterCost || 100)) {
        var superRange = superSkill.projectile ? 480 : 185;
        if (dist < superRange && randUnit() < diff.superRate * (0.65 + traits.aggression * 0.5)) {
          if (enqueueSkill(superSkill)) {
            var su = queue.shift();
            return { rawDir: toRawDirFromRel(su.relDir, self.facing), buttons: su.buttons.slice() };
          }
        }
      }

      var r = randUnit();

      // 近距离（< 135）：普攻打择、投技、必杀压制
      if (dist < 135) {
        if (opp.state === 'blockstun' && throwSkill && r < diff.throwRate + traits.aggression * 0.12) {
          enqueueSkill(throwSkill);
          var tf = queue.shift();
          return { rawDir: toRawDirFromRel(tf.relDir, self.facing), buttons: tf.buttons.slice() };
        }
        if (r < diff.specialRate * (0.55 + traits.aggression * 0.5)) {
          var closeSp = rushSkill || antiAirSkill || projSkill;
          if (closeSp && enqueueSkill(closeSp)) {
            var csf = queue.shift();
            return { rawDir: toRawDirFromRel(csf.relDir, self.facing), buttons: csf.buttons.slice() };
          }
        }
        if (normals.length > 0 && r < 0.85) {
          var pick = normals[Math.floor(randUnit() * normals.length)];
          enqueueSkill(pick);
          var nf = queue.shift();
          return { rawDir: toRawDirFromRel(nf.relDir, self.facing), buttons: nf.buttons.slice() };
        }
        holdRelDir = randUnit() < traits.caution ? 4 : 6;
        holdFrames = 8;
        return { rawDir: toRawDirFromRel(holdRelDir, self.facing), buttons: [] };
      }

      // 中距离（135..340）：飞行道具牵制 / 突进 / 跳跃压制
      if (dist < 340) {
        if (projSkill && r < 0.25 + traits.caution * 0.35) {
          if (enqueueSkill(projSkill)) {
            var pf = queue.shift();
            return { rawDir: toRawDirFromRel(pf.relDir, self.facing), buttons: pf.buttons.slice() };
          }
        }
        if (rushSkill && r < 0.45 + traits.aggression * 0.35) {
          if (enqueueSkill(rushSkill)) {
            var rf = queue.shift();
            return { rawDir: toRawDirFromRel(rf.relDir, self.facing), buttons: rf.buttons.slice() };
          }
        }
        if (self.grounded && r > 1 - diff.jumpRate * (0.6 + traits.liveliness * 0.6)) {
          return { rawDir: toRawDirFromRel(9, self.facing), buttons: [] };
        }
        holdRelDir = randUnit() < 0.72 + traits.aggression * 0.2 ? 6 : 4;
        holdFrames = 14 + Math.floor(randUnit() * 10);
        return { rawDir: toRawDirFromRel(holdRelDir, self.facing), buttons: [] };
      }

      // 远距离（>= 340）：牵制或前冲拉近
      if (projSkill && r < 0.28 + traits.caution * 0.32) {
        if (enqueueSkill(projSkill)) {
          var lpf = queue.shift();
          return { rawDir: toRawDirFromRel(lpf.relDir, self.facing), buttons: lpf.buttons.slice() };
        }
      }
      if (r < 0.6 + traits.aggression * 0.3) {
        enqueueDashForward();
        var ldf = queue.shift();
        return { rawDir: toRawDirFromRel(ldf.relDir, self.facing), buttons: ldf.buttons.slice() };
      }
      holdRelDir = 6;
      holdFrames = 20;
      return { rawDir: toRawDirFromRel(holdRelDir, self.facing), buttons: [] };
    }

    return {
      difficulty: diffKey,
      nextInput: nextInput,
      reset: reset,
      getQueueLength: function () { return queue.length; }
    };
  }

  // ===================== 4.5. 零依赖训练沙袋 / Dummy 控制器 =====================

  var DUMMY_STANCES = { stand: true, crouch: true, jump: true };
  var DUMMY_GUARDS = { none: true, all: true, after_first: true, high_only: true, low_only: true, random: true };
  var AFTER_FIRST_RESET_FRAMES = 18;
  var DUMMY_THREAT_RANGE_X = 360;
  var DUMMY_PROJ_RANGE_X = 420;

  function makeDeterministicLCG(seed) {
    var s = (Number(seed) || 1337) >>> 0;
    return function () {
      s = (Math.imul(s, 1664525) + 1013904223) >>> 0;
      return s / 4294967296;
    };
  }

  function isDummyFreeState(st) {
    return st === 'idle' || st === 'crouch' || st === 'walk_f' || st === 'walk_b';
  }

  function lookupMoveLevel(opp, oppProfile) {
    if (opp && typeof opp.moveLevel === 'string' && opp.moveLevel) {
      return opp.moveLevel;
    }
    var moveId = opp && opp.moveId ? opp.moveId : '';
    if (!moveId) return 'mid';
    var skillLists = [];
    if (oppProfile && Array.isArray(oppProfile.skills)) skillLists.push(oppProfile.skills);
    if (opp && Array.isArray(opp.skills)) skillLists.push(opp.skills);
    for (var l = 0; l < skillLists.length; l++) {
      var list = skillLists[l];
      for (var i = 0; i < list.length; i++) {
        var sk = list[i];
        if (sk && sk.id === moveId) {
          return (sk.hit && sk.hit.level) || 'mid';
        }
      }
    }
    return 'mid';
  }

  /**
   * Creates a zero-dependency training dummy controller supporting:
   *   - stance: 'stand' | 'crouch' | 'jump'
   *   - guard:  'none' | 'all' | 'after_first' | 'high_only' | 'low_only' | 'random'
   *   - reversal: exact first-frame wakeup / blockstun / hitstun exit forceSkillId
   *   - mode switch: 'dummy' | 'ai' (lazily delegates to createFighterAI)
   */
  function createDummyController(opts) {
    opts = opts || {};
    var rng = typeof opts.rng === 'function' ? opts.rng : makeDeterministicLCG(opts.seed || 2026);
    var config = {
      mode: opts.mode === 'ai' ? 'ai' : 'dummy',
      aiDifficulty: FIGHTER_DIFFICULTY_PROFILES[opts.aiDifficulty] ? opts.aiDifficulty : 'normal',
      stance: DUMMY_STANCES[opts.stance] ? opts.stance : 'stand',
      guard: DUMMY_GUARDS[opts.guard] ? opts.guard : 'none',
      reversal: {
        enabled: !!(opts.reversal && opts.reversal.enabled),
        onWakeup: opts.reversal && opts.reversal.onWakeup !== undefined ? !!opts.reversal.onWakeup : true,
        onBlock: opts.reversal && opts.reversal.onBlock !== undefined ? !!opts.reversal.onBlock : true,
        onHit: opts.reversal && opts.reversal.onHit !== undefined ? !!opts.reversal.onHit : false,
        skillId: (opts.reversal && typeof opts.reversal.skillId === 'string') ? opts.reversal.skillId : ''
      },
      profile: opts.profile || null,
      opponentProfile: opts.opponentProfile || null
    };

    var fighterAI = null;
    var prevState = '';
    var guardArmed = false;
    var calmFrames = 0;
    var lastThreatKey = '';
    var randomBlock = false;

    function randUnit() {
      var v = Number(rng());
      if (!isFinite(v) || v < 0) return 0;
      return v >= 1 ? 0.999999 : v;
    }

    function ensureFighterAI() {
      if (!fighterAI) {
        fighterAI = createFighterAI({
          difficulty: config.aiDifficulty,
          profile: config.profile || {},
          rng: rng
        });
      }
      return fighterAI;
    }

    function resetDummyRuntime() {
      prevState = '';
      guardArmed = false;
      calmFrames = 0;
      lastThreatKey = '';
      randomBlock = false;
      if (fighterAI && typeof fighterAI.reset === 'function') fighterAI.reset();
    }

    function setConfig(partial) {
      if (!partial || typeof partial !== 'object') return getConfig();
      var prevMode = config.mode;
      var prevDiff = config.aiDifficulty;
      if (partial.mode !== undefined) {
        config.mode = partial.mode === 'ai' ? 'ai' : 'dummy';
      }
      if (partial.aiDifficulty !== undefined && FIGHTER_DIFFICULTY_PROFILES[partial.aiDifficulty]) {
        config.aiDifficulty = partial.aiDifficulty;
      }
      if (partial.stance !== undefined && DUMMY_STANCES[partial.stance]) {
        config.stance = partial.stance;
      }
      if (partial.guard !== undefined && DUMMY_GUARDS[partial.guard]) {
        config.guard = partial.guard;
        if (config.guard !== 'after_first') {
          guardArmed = false;
          calmFrames = 0;
        }
        if (config.guard !== 'random') {
          lastThreatKey = '';
          randomBlock = false;
        }
      }
      if (partial.reversal && typeof partial.reversal === 'object') {
        var rev = partial.reversal;
        if (rev.enabled !== undefined) config.reversal.enabled = !!rev.enabled;
        if (rev.onWakeup !== undefined) config.reversal.onWakeup = !!rev.onWakeup;
        if (rev.onBlock !== undefined) config.reversal.onBlock = !!rev.onBlock;
        if (rev.onHit !== undefined) config.reversal.onHit = !!rev.onHit;
        if (rev.skillId !== undefined) config.reversal.skillId = String(rev.skillId || '');
      }
      if (partial.profile !== undefined) {
        config.profile = partial.profile || null;
        fighterAI = null;
      }
      if (partial.opponentProfile !== undefined) {
        config.opponentProfile = partial.opponentProfile || null;
      }
      if (config.aiDifficulty !== prevDiff) {
        fighterAI = null;
      }
      if (config.mode !== prevMode) {
        resetDummyRuntime();
      }
      return getConfig();
    }

    function getConfig() {
      return {
        mode: config.mode,
        aiDifficulty: config.aiDifficulty,
        stance: config.stance,
        guard: config.guard,
        reversal: {
          enabled: config.reversal.enabled,
          onWakeup: config.reversal.onWakeup,
          onBlock: config.reversal.onBlock,
          onHit: config.reversal.onHit,
          skillId: config.reversal.skillId
        },
        profile: config.profile,
        opponentProfile: config.opponentProfile
      };
    }

    function setProfile(profile) {
      config.profile = profile || null;
      fighterAI = null;
    }

    function stanceInput(self) {
      if (config.stance === 'crouch') return { rawDir: 2, buttons: [] };
      if (config.stance === 'jump') {
        return { rawDir: self.grounded !== false ? 8 : 5, buttons: [] };
      }
      return { rawDir: 5, buttons: [] };
    }

    function detectThreat(matchState, self, opp, slot) {
      var oppAttacking = opp.state === 'attack' && opp.movePhase !== 'recovery';
      var dist = Math.abs((opp.x || 0) - (self.x || 0));
      if (oppAttacking && dist < DUMMY_THREAT_RANGE_X) {
        var oppFrame = opp.lastSkillFrame !== undefined ? opp.lastSkillFrame : (opp.stateFrame <= 2 ? 'start' : 'mid');
        return {
          key: String(opp.moveId || 'atk') + ':' + String(oppFrame),
          level: lookupMoveLevel(opp, config.opponentProfile)
        };
      }
      var projs = Array.isArray(matchState.projectiles) ? matchState.projectiles : [];
      for (var i = 0; i < projs.length; i++) {
        var pr = projs[i];
        if (!pr || pr.ownerSlot === slot) continue;
        var pDist = Math.abs((pr.x || 0) - (self.x || 0));
        var movingToward = (pr.x < self.x && pr.facing === 1) || (pr.x > self.x && pr.facing === -1);
        if (movingToward && pDist < DUMMY_PROJ_RANGE_X) {
          return {
            key: 'proj:' + String(pr.id || i),
            level: 'mid'
          };
        }
      }
      return null;
    }

    function nextInput(matchState, slot) {
      var selfSlot = slot === 'p1' ? 'p1' : 'p2';
      if (!matchState) return { rawDir: 5, buttons: [] };
      if (config.mode === 'ai') {
        return ensureFighterAI().nextInput(matchState, selfSlot);
      }

      var self = selfSlot === 'p1' ? matchState.p1 : matchState.p2;
      var opp = selfSlot === 'p1' ? matchState.p2 : matchState.p1;
      if (!self || !opp || self.enabled === false) {
        resetDummyRuntime();
        return { rawDir: 5, buttons: [] };
      }
      if (matchState.phase && matchState.phase !== 'fighting') {
        resetDummyRuntime();
        return stanceInput(self);
      }

      var frozen = (matchState.hitstop || 0) > 0 || (matchState.superFlashFrames || 0) > 0;
      var curState = self.state || 'idle';
      var freeNow = isDummyFreeState(curState);

      // 1. Reversal trigger on the very first actionable frame exiting wakeup / blockstun / hitstun
      if (!frozen && config.reversal.enabled && config.reversal.skillId && freeNow && self.grounded !== false) {
        var fireWakeup = config.reversal.onWakeup && prevState === 'wakeup';
        var fireBlock = config.reversal.onBlock && prevState === 'blockstun';
        var fireHit = config.reversal.onHit && prevState === 'hitstun';
        if (fireWakeup || fireBlock || fireHit) {
          prevState = curState;
          return { rawDir: 5, buttons: [], forceSkillId: config.reversal.skillId };
        }
      }

      if (!frozen) {
        prevState = curState;
      }

      // 2. Track after_first combo arming & reset window (self.comboCount tracks hits taken in 1v1)
      if (config.guard === 'after_first') {
        if (curState === 'hitstun' || curState === 'knockdown' || (self.comboCount || 0) > 0) {
          guardArmed = true;
          calmFrames = 0;
        } else if (guardArmed && !frozen) {
          var oppBusy = opp.state === 'attack';
          if (freeNow && !oppBusy) {
            calmFrames += 1;
            if (calmFrames > AFTER_FIRST_RESET_FRAMES) {
              guardArmed = false;
              calmFrames = 0;
            }
          } else {
            calmFrames = 0;
          }
        }
      }

      // 3. Evaluate incoming threat & apply guard strategy
      var threat = detectThreat(matchState, self, opp, selfSlot);
      var guardRel = 0;

      if (threat && config.guard !== 'none') {
        if (config.guard === 'all') {
          guardRel = threat.level === 'low' ? 1 : 4;
        } else if (config.guard === 'after_first') {
          if (guardArmed) {
            guardRel = threat.level === 'low' ? 1 : 4;
          }
        } else if (config.guard === 'high_only') {
          guardRel = 4;
        } else if (config.guard === 'low_only') {
          guardRel = 1;
        } else if (config.guard === 'random') {
          if (threat.key !== lastThreatKey) {
            lastThreatKey = threat.key;
            randomBlock = randUnit() < 0.5;
          }
          if (randomBlock) {
            guardRel = threat.level === 'low' ? 1 : 4;
          }
        }
      } else if (!threat && config.guard === 'random') {
        lastThreatKey = '';
        randomBlock = false;
      }

      if (guardRel > 0) {
        return {
          rawDir: toRawDirFromRel(guardRel, self.facing),
          buttons: []
        };
      }

      return stanceInput(self);
    }

    return {
      nextInput: nextInput,
      setConfig: setConfig,
      getConfig: getConfig,
      setProfile: setProfile,
      reset: resetDummyRuntime
    };
  }

  // ===================== 5. 2.5D 清版协作进攻令牌 AI 轨（grunt / elite / boss） =====================

  function hashActorSide(id) {
    var s = String(id || '');
    var h = 0;
    for (var i = 0; i < s.length; i++) {
      h = ((h << 5) - h + s.charCodeAt(i)) | 0;
    }
    return (h & 1) === 0 ? 1 : -1;
  }

  /**
   * Creates a coordinated 2.5D beat-em-up enemy AI controller with a global
   * Attack Token Pool so at most `maxSimultaneousAttackers` enemies actively
   * pressure/attack the player at once while others flank and circle.
   */
  function createBrawlerEnemyAI(opts) {
    opts = opts || {};
    var maxAttackers = Math.max(1, Math.floor(Number(opts.maxSimultaneousAttackers) || 2));
    var tokenTimeoutFrames = Math.max(30, Math.floor(Number(opts.tokenTimeoutFrames) || 150));
    var rng = typeof opts.rng === 'function' ? opts.rng : Math.random;
    var onBossPhaseChange = typeof opts.onBossPhaseChange === 'function' ? opts.onBossPhaseChange : null;

    var activeTokens = new Map(); // actorId -> { grantedAtFrame, role }
    var states = new Map();       // actorId -> per-enemy AI runtime

    function randUnit() {
      var v = Number(rng());
      if (!isFinite(v) || v < 0) return 0;
      return v >= 1 ? 0.999999 : v;
    }

    function ensureEnemyState(actor) {
      var id = String(actor.id);
      var st = states.get(id);
      if (!st) {
        var side = hashActorSide(id);
        st = {
          cooldown: 16 + Math.floor(randUnit() * 20),
          queue: [],
          flankSide: side,
          patrolOffsetZ: (Math.round(randUnit() * 2) - 1) * 32,
          phase: 1,
          strayTimer: 0
        };
        states.set(id, st);
      }
      return st;
    }

    function pruneTokens(state) {
      var frame = state.frame || 0;
      var byId = {};
      var actors = Array.isArray(state.actors) ? state.actors : [];
      for (var i = 0; i < actors.length; i++) {
        byId[actors[i].id] = actors[i];
      }
      var toDelete = [];
      activeTokens.forEach(function (info, id) {
        var act = byId[id];
        if (!act || act.hp <= 0 || act.state === 'ko' || act.state === 'knockdown' || act.state === 'hitstun') {
          toDelete.push(id);
          return;
        }
        if (frame - info.grantedAtFrame > tokenTimeoutFrames && act.state !== 'attack') {
          toDelete.push(id);
        }
      });
      for (var j = 0; j < toDelete.length; j++) {
        activeTokens.delete(toDelete[j]);
      }
      // 顺带清理已移除敌人的本地记忆
      var known = Array.from(states.keys());
      for (var k = 0; k < known.length; k++) {
        if (!byId[known[k]]) states.delete(known[k]);
      }
    }

    function tryAcquireToken(actor, frame) {
      var id = String(actor.id);
      if (activeTokens.has(id)) return true;
      if (activeTokens.size < maxAttackers) {
        activeTokens.set(id, { grantedAtFrame: frame, role: actor.role || 'grunt' });
        return true;
      }
      // Boss 优先抢占普通杂兵令牌，保证 Boss 战压迫感
      if (actor.role === 'boss') {
        var victimId = '';
        activeTokens.forEach(function (info, key) {
          if (!victimId && info.role === 'grunt') victimId = key;
        });
        if (victimId) {
          activeTokens.delete(victimId);
          activeTokens.set(id, { grantedAtFrame: frame, role: 'boss' });
          return true;
        }
      }
      return false;
    }

    function pickSkill(skills, predicate) {
      if (!Array.isArray(skills)) return null;
      for (var i = 0; i < skills.length; i++) {
        if (skills[i] && predicate(skills[i])) return skills[i];
      }
      return null;
    }

    function moveInputToward(dx, dz, stopX, stopZ, maxSpeedFactor) {
      var factor = typeof maxSpeedFactor === 'number' ? maxSpeedFactor : 1;
      var mx = Math.abs(dx) > stopX ? (dx > 0 ? factor : -factor) : 0;
      var mz = Math.abs(dz) > stopZ ? (dz > 0 ? factor : -factor) : 0;
      var rawDir = 5;
      if (mx < 0 && mz < 0) rawDir = 7;
      else if (mx === 0 && mz < 0) rawDir = 8;
      else if (mx > 0 && mz < 0) rawDir = 9;
      else if (mx < 0 && mz === 0) rawDir = 4;
      else if (mx > 0 && mz === 0) rawDir = 6;
      else if (mx < 0 && mz > 0) rawDir = 1;
      else if (mx === 0 && mz > 0) rawDir = 2;
      else if (mx > 0 && mz > 0) rawDir = 3;
      return { rawDir: rawDir, moveX: mx, moveZ: mz, buttons: [] };
    }

    function nextInput(state, selfActor) {
      if (!state || state.phase !== 'fighting' || !selfActor || selfActor.hp <= 0) {
        return { rawDir: 5, moveX: 0, moveZ: 0, buttons: [] };
      }
      pruneTokens(state);

      var player = state.player || null;
      if (!player || player.hp <= 0) {
        return { rawDir: 5, moveX: 0, moveZ: 0, buttons: [] };
      }

      var id = String(selfActor.id);
      var role = selfActor.role || 'grunt';
      var st = ensureEnemyState(selfActor);
      var frame = state.frame || 0;
      var ax = selfActor.actor ? selfActor.actor.x : selfActor.x;
      var az = selfActor.actor ? selfActor.actor.z : selfActor.z;
      var px = player.x;
      var pz = player.z;
      var dx = px - ax;
      var dz = pz - az;
      var absDx = Math.abs(dx);
      var absDz = Math.abs(dz);
      var facingToPlayer = dx >= 0 ? 1 : -1;

      // Boss 两阶段狂暴判定
      if (role === 'boss' && selfActor.maxHp > 0 && (selfActor.hp / selfActor.maxHp) < 0.5 && st.phase === 1) {
        st.phase = 2;
        if (onBossPhaseChange) {
          try { onBossPhaseChange(selfActor, 2); } catch (_) {}
        }
      }

      // 受击/倒地/攻击中不可接受新决策（清空未完成的搓招队列）
      if (selfActor.state === 'hitstun' || selfActor.state === 'knockdown' || selfActor.state === 'ko' || selfActor.state === 'wakeup') {
        st.queue = [];
        activeTokens.delete(id);
        return { rawDir: 5, moveX: 0, moveZ: 0, buttons: [] };
      }

      // 若正在播放搓招队列，仅在持有令牌时继续弹出
      if (st.queue.length > 0 && activeTokens.has(id)) {
        var step = st.queue.shift();
        return {
          rawDir: toRawDirFromRel(step.relDir, selfActor.facing || facingToPlayer),
          moveX: 0,
          moveZ: 0,
          buttons: step.buttons.slice()
        };
      }
      st.queue = [];

      if (st.cooldown > 0) st.cooldown -= 1;

      // 精英/Boss 检测同纵深飞来的玩家飞行道具并尝试拉纵深闪避
      if (role === 'elite' || role === 'boss') {
        var projs = Array.isArray(state.projectiles) ? state.projectiles : [];
        for (var pi = 0; pi < projs.length; pi++) {
          var pr = projs[pi];
          if (!pr || pr.team === 'enemy') continue;
          if (Math.abs(pr.z - az) <= 34 && Math.abs(pr.x - ax) < 220) {
            var movingToward = (pr.x < ax && pr.facing === 1) || (pr.x > ax && pr.facing === -1);
            if (movingToward) {
              var dodgeZ = az > ((state.minZ || 0) + (state.maxZ || 180)) / 2 ? -1 : 1;
              return moveInputToward(0, dodgeZ * 100, 10, 10, 0.95);
            }
          }
        }
      }

      // 无令牌者保持在玩家两侧外围包夹警戒，不叠罗汉不出拳
      var hasToken = tryAcquireToken(selfActor, frame);
      if (!hasToken) {
        st.strayTimer += 1;
        if (st.strayTimer > 90) {
          st.strayTimer = 0;
          st.patrolOffsetZ = (Math.round(randUnit() * 2) - 1) * 44;
        }
        var targetX = px + st.flankSide * 240;
        var targetZ = clamp(pz + st.patrolOffsetZ, (state.minZ || 0) + 18, (state.maxZ || 180) - 18);
        return moveInputToward(targetX - ax, targetZ - az, 26, 16, 0.68);
      }

      // 持有进攻令牌：确保面朝玩家后再出招
      var skills = Array.isArray(selfActor.skills) ? selfActor.skills : [];
      var desiredAttackX = (role === 'boss' ? 115 : 98);
      var desiredZTol = 24;

      if (selfActor.state === 'attack') {
        return { rawDir: 5, moveX: 0, moveZ: 0, buttons: [] };
      }

      // 精英或 Boss 远程释放必杀/超杀
      if ((role === 'elite' || role === 'boss') && st.cooldown <= 0 && absDz <= 28) {
        var rRoll = randUnit();
        var isRageBoss = role === 'boss' && st.phase >= 2;
        if (isRageBoss && absDx >= 90 && absDx <= 420 && rRoll < 0.42) {
          var superSk = pickSkill(skills, function (s) { return s.category === 'super'; });
          if (superSk && selfActor.meter >= (superSk.meterCost || 100)) {
            st.queue = compileSkillToRelFrames(superSk);
            st.cooldown = 28;
            var sf = st.queue.shift();
            return { rawDir: toRawDirFromRel(sf.relDir, facingToPlayer), moveX: 0, moveZ: 0, buttons: sf.buttons.slice() };
          }
          var armorSk = pickSkill(skills, function (s) { return s.frameData && Array.isArray(s.frameData.armorFrames); });
          if (armorSk && absDx <= 185) {
            st.queue = compileSkillToRelFrames(armorSk);
            st.cooldown = 20;
            var af = st.queue.shift();
            return { rawDir: toRawDirFromRel(af.relDir, facingToPlayer), moveX: 0, moveZ: 0, buttons: af.buttons.slice() };
          }
        }
        if (absDx >= 190 && absDx <= 430 && rRoll < (isRageBoss ? 0.65 : 0.40)) {
          var projSk = pickSkill(skills, function (s) { return !!s.projectile && s.category === 'special'; });
          if (projSk) {
            st.queue = compileSkillToRelFrames(projSk);
            st.cooldown = isRageBoss ? 22 : 46;
            var pf = st.queue.shift();
            return { rawDir: toRawDirFromRel(pf.relDir, facingToPlayer), moveX: 0, moveZ: 0, buttons: pf.buttons.slice() };
          }
        }
      }

      // 近身攻击判定
      if (absDx <= desiredAttackX && absDz <= desiredZTol) {
        if (st.cooldown <= 0) {
          var attackRoll = randUnit();
          if (role === 'boss' && st.phase >= 2) {
            st.cooldown = 10 + Math.floor(randUnit() * 10);
            var heavyBtn = attackRoll < 0.55 ? 'HP' : 'HK';
            return { rawDir: toRawDirFromRel(5, facingToPlayer), moveX: 0, moveZ: 0, buttons: [heavyBtn] };
          }
          if (role === 'boss') {
            st.cooldown = 18 + Math.floor(randUnit() * 14);
            return { rawDir: toRawDirFromRel(5, facingToPlayer), moveX: 0, moveZ: 0, buttons: [attackRoll < 0.5 ? 'HP' : 'LK'] };
          }
          if (role === 'elite') {
            st.cooldown = 22 + Math.floor(randUnit() * 16);
            return { rawDir: toRawDirFromRel(5, facingToPlayer), moveX: 0, moveZ: 0, buttons: [attackRoll < 0.45 ? 'HP' : 'LK'] };
          }
          // grunt 低攻击频次
          st.cooldown = 36 + Math.floor(randUnit() * 26);
          return { rawDir: toRawDirFromRel(5, facingToPlayer), moveX: 0, moveZ: 0, buttons: [attackRoll < 0.65 ? 'LP' : 'LK'] };
        }
        // 冷却期小幅停顿或轻微面朝玩家
        return { rawDir: toRawDirFromRel(5, facingToPlayer), moveX: 0, moveZ: 0, buttons: [] };
      }

      // 逼近玩家同纵深攻击位
      var approachSpeed = role === 'boss' ? (st.phase >= 2 ? 0.98 : 0.85) : (role === 'elite' ? 0.88 : 0.72);
      var goalX = px + (ax >= px ? 74 : -74);
      return moveInputToward(goalX - ax, dz, 18, 12, approachSpeed);
    }

    return {
      nextInput: nextInput,
      getActiveAttackerIds: function () { return Array.from(activeTokens.keys()); },
      getMaxAttackers: function () { return maxAttackers; },
      getBossPhase: function (id) {
        var st = states.get(String(id));
        return st ? st.phase : 1;
      },
      reset: function () {
        activeTokens.clear();
        states.clear();
      }
    };
  }

  return {
    MAX_MEMORY_BYTES: MAX_MEMORY_BYTES,
    MAX_MEMORY_ENTRIES: MAX_MEMORY_ENTRIES,
    MAX_LONG_TERM_NOTES: MAX_LONG_TERM_NOTES,
    DEFAULT_COMPACT_AT: DEFAULT_COMPACT_AT,
    DEFAULT_MAX_SESSIONS_PER_HOUR: DEFAULT_MAX_SESSIONS_PER_HOUR,
    relationLabelForAffinity: relationLabelForAffinity,
    utf8ByteLength: utf8ByteLength,
    truncateChars: truncateChars,
    parseEmotionTag: parseEmotionTag,
    parseSummaryJSON: parseSummaryJSON,
    parseCompactedNotes: parseCompactedNotes,
    createSocialBehavior: createSocialBehavior,
    createMemoryManager: createMemoryManager,
    createSocialOrchestrator: createSocialOrchestrator,
    createFighterAI: createFighterAI,
    createDummyController: createDummyController,
    createBrawlerEnemyAI: createBrawlerEnemyAI
  };
});
