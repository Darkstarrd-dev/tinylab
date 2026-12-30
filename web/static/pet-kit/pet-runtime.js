// ===================== pet-kit / pet-runtime.js =====================
// Zero-dependency runtime for .codex-pet v1/v2/v3 profiles, chroma keying,
// deterministic JS sprite clock playback, and adapter-driven LRU asset loading.
(function (root, factory) {
  var api = factory();
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  }
  if (root) {
    root.PetKit = root.PetKit || {};
    root.PetKit.Runtime = api;
  }
})(typeof window !== 'undefined' ? window : (typeof globalThis !== 'undefined' ? globalThis : this), function () {
  'use strict';

  var ALPHA_EMPTY = 16;
  var MIN_FRAME_DIM = 8;
  var MAX_FRAME_DURATION_MS = 60000;
  var DEFAULT_FPS = 8;
  var DEFAULT_FRAME = { width: 192, height: 208 };

  function makeDurations(frames, frameMs, finalMs) {
    var out = [];
    for (var i = 0; i < frames; i++) {
      out.push(i === frames - 1 ? finalMs : frameMs);
    }
    return out;
  }

  var CODEX_DEFAULT_ANIMATIONS = {
    idle:            { row: 0, col: 0, frames: 6, frameDurationsMs: [1680, 660, 660, 840, 840, 1920], loop: true },
    'running-right': { row: 1, col: 0, frames: 8, frameDurationsMs: makeDurations(8, 120, 220), loop: true },
    'running-left':  { row: 2, col: 0, frames: 8, frameDurationsMs: makeDurations(8, 120, 220), loop: true },
    waving:          { row: 3, col: 0, frames: 4, frameDurationsMs: makeDurations(4, 140, 280), loop: false, next: 'idle' },
    jumping:         { row: 4, col: 0, frames: 5, frameDurationsMs: makeDurations(5, 140, 280), loop: true },
    failed:          { row: 5, col: 0, frames: 8, frameDurationsMs: makeDurations(8, 140, 240), loop: true },
    waiting:         { row: 6, col: 0, frames: 6, frameDurationsMs: makeDurations(6, 150, 260), loop: true },
    running:         { row: 7, col: 0, frames: 6, frameDurationsMs: makeDurations(6, 120, 220), loop: true },
    review:          { row: 8, col: 0, frames: 6, frameDurationsMs: makeDurations(6, 150, 280), loop: true }
  };

  var ANIMATION_FALLBACK_CHAINS = {
    talk:           ['waving', 'idle'],
    happy:          ['waving', 'idle'],
    celebrate:      ['happy', 'waving', 'idle'],
    angry:          ['failed', 'idle'],
    pout:           ['angry', 'failed', 'idle'],
    shy:            ['waiting', 'idle'],
    blush:          ['shy', 'waiting', 'idle'],
    sleep:          ['idle'],
    doze:           ['sleep', 'idle'],
    'walk-up':      ['running-left', 'running-right', 'idle'],
    'walk-down':    ['running-right', 'running-left', 'idle'],
    'fight-idle':   ['idle'],
    crouch:         ['fight-idle', 'idle'],
    'walk-forward': ['running-right', 'idle'],
    'walk-back':    ['running-right', 'running-left', 'idle'],
    dash:           ['running-right', 'idle'],
    backdash:       ['jumping', 'running-left', 'idle'],
    'jump-rise':    ['jumping', 'idle'],
    'jump-fall':    ['jumping', 'idle'],
    'block-high':   ['waiting', 'idle'],
    'block-low':    ['block-high', 'waiting', 'idle'],
    'hit-light':    ['failed', 'idle'],
    'hit-heavy':    ['failed', 'idle'],
    knockdown:      ['failed', 'idle'],
    wakeup:         ['jumping', 'fight-idle', 'idle'],
    ko:             ['failed', 'idle'],
    'atk-lp':       ['waving', 'review', 'idle'],
    'atk-hp':       ['review', 'waving', 'idle'],
    'atk-lk':       ['jumping', 'running-right', 'idle'],
    'atk-hk':       ['running-right', 'jumping', 'idle'],
    'atk-crouch-lk': ['atk-lk', 'jumping', 'idle'],
    'atk-crouch-hk': ['atk-hk', 'running-right', 'idle'],
    'atk-air-p':    ['jumping', 'waving', 'idle'],
    'atk-air-k':    ['jumping', 'running-right', 'idle'],
    'throw-start':  ['waving', 'idle'],
    'throw-exec':   ['review', 'waving', 'idle'],
    'sp-projectile': ['atk-hp', 'waving', 'idle'],
    'sp-anti-air':  ['jumping', 'atk-hp', 'idle'],
    'sp-rush':      ['dash', 'running-right', 'idle'],
    'super-art':    ['sp-projectile', 'atk-hp', 'review', 'idle'],
    victory:        ['happy', 'celebrate', 'waving', 'idle']
  };

  function makeBaseSkills(prefix, cfg) {
    return [
      {
        id: prefix + '-lp',
        name: 'Quick Jab',
        category: 'normal',
        input: { motion: '', buttons: ['LP'], priority: 10 },
        animation: 'atk-lp',
        frameData: { startup: cfg.lpStartup, active: 3, recovery: cfg.lpRecovery },
        hit: { level: 'mid', damage: cfg.lpDmg, chipDamage: 0, hitstun: 13, blockstun: 10, hitstop: 5, knockback: { vx: 120, vy: 0 }, zDepth: cfg.zDepth, hitbox: { x: 26, y: -116, w: 72, h: 36 } },
        cancelInto: ['normal', 'special', 'super'],
        fx: { type: 'impact', color: cfg.color }
      },
      {
        id: prefix + '-hp',
        name: 'Heavy Strike',
        category: 'normal',
        input: { motion: '', buttons: ['HP'], priority: 12 },
        animation: 'atk-hp',
        frameData: { startup: cfg.hpStartup, active: 4, recovery: cfg.hpRecovery },
        hit: { level: 'mid', damage: cfg.hpDmg, chipDamage: 0, hitstun: 18, blockstun: 14, hitstop: 8, knockback: { vx: 210, vy: 0 }, zDepth: cfg.zDepth, hitbox: { x: 30, y: -120, w: 92, h: 48 } },
        cancelInto: ['special', 'super'],
        fx: { type: 'slash', color: cfg.color }
      },
      {
        id: prefix + '-lk',
        name: 'Light Kick',
        category: 'normal',
        input: { motion: '', buttons: ['LK'], priority: 10 },
        animation: 'atk-lk',
        frameData: { startup: cfg.lkStartup, active: 3, recovery: cfg.lkRecovery },
        hit: { level: 'low', damage: cfg.lkDmg, chipDamage: 0, hitstun: 13, blockstun: 10, hitstop: 5, knockback: { vx: 130, vy: 0 }, zDepth: cfg.zDepth, hitbox: { x: 24, y: -56, w: 78, h: 36 } },
        cancelInto: ['normal', 'special', 'super'],
        fx: { type: 'impact', color: cfg.color }
      },
      {
        id: prefix + '-hk',
        name: 'Heavy Kick',
        category: 'normal',
        input: { motion: '', buttons: ['HK'], priority: 12 },
        animation: 'atk-hk',
        frameData: { startup: cfg.hkStartup, active: 4, recovery: cfg.hkRecovery },
        hit: { level: 'mid', damage: cfg.hkDmg, chipDamage: 0, hitstun: 20, blockstun: 15, hitstop: 9, knockback: { vx: 250, vy: 0 }, knockdown: cfg.hkKnockdown, zDepth: cfg.zDepth, hitbox: { x: 28, y: -96, w: 98, h: 52 } },
        cancelInto: ['super'],
        fx: { type: 'impact', color: cfg.color }
      },
      {
        id: prefix + '-throw',
        name: 'Throw',
        category: 'throw',
        input: { motion: '', buttons: ['LP+LK'], priority: 30 },
        animation: 'throw-exec',
        frameData: { startup: 5, active: 3, recovery: 18 },
        hit: { level: 'throw', damage: cfg.throwDmg, chipDamage: 0, hitstun: 24, blockstun: 0, hitstop: 8, knockback: { vx: 280, vy: 260 }, knockdown: true, zDepth: cfg.zDepth, hitbox: { x: 16, y: -118, w: 58, h: 96 } },
        fx: { type: 'impact', color: '#ffffff' }
      },
      cfg.special1,
      cfg.special2,
      cfg.superArt
    ];
  }

  var DEFAULT_ARCHETYPES = {
    shoto: {
      archetype: 'shoto',
      label: 'Balanced Shoto',
      persona: {
        defaultName: 'Balanced Fighter',
        systemPrompt: 'Balanced, calm, and fair-minded companion who enjoys clean sparring and helpful teamwork.',
        traits: { liveliness: 0.6, aggression: 0.45, sociability: 0.7, caution: 0.55 },
        catchphrases: ['Ready when you are!', 'Nice form!']
      },
      stats: {
        maxHp: 1000, maxMeter: 100, meterStocks: 3,
        walkSpeed: 220, backWalkSpeed: 170, dashSpeed: 460,
        jumpVelocity: 780, gravity: 2100, weight: 1.0,
        attackPower: 1.0, defensePower: 1.0
      },
      combat: {
        archetype: 'shoto',
        buttonLayout: '4btn',
        pushbox: { w: 56, h: 120 },
        hurtboxStand:  { x: -34, y: -144, w: 68, h: 144 },
        hurtboxCrouch: { x: -36, y: -96,  w: 72, h: 96 },
        hurtboxAir:    { x: -34, y: -130, w: 68, h: 108 },
        zDepthDefault: 28,
        aiStyle: { preferRange: 'mid', antiAirSkillId: 'shoto-rising', projectileSkillId: 'shoto-wave', superSkillId: 'shoto-super' }
      },
      skills: makeBaseSkills('shoto', {
        lpStartup: 4, lpRecovery: 8, lpDmg: 40,
        hpStartup: 8, hpRecovery: 16, hpDmg: 85,
        lkStartup: 5, lkRecovery: 9, lkDmg: 42,
        hkStartup: 10, hkRecovery: 20, hkDmg: 95, hkKnockdown: false,
        throwDmg: 110, zDepth: 28, color: '#58b7ff',
        special1: {
          id: 'shoto-wave', name: 'Energy Wave', category: 'special',
          input: { motion: '236', buttons: ['LP', 'HP'], priority: 50 },
          meterGain: { use: 6, hit: 12, block: 4 },
          animation: 'sp-projectile',
          frameData: { startup: 13, active: 4, recovery: 24 },
          hit: { level: 'mid', damage: 80, chipDamage: 12, hitstun: 18, blockstun: 14, hitstop: 7, knockback: { vx: 230, vy: 0 }, zDepth: 30 },
          projectile: { speed: 500, radius: 24, spawnOffset: { x: 56, y: -92 }, ttlFrames: 95, hits: 1, color: '#58b7ff', style: 'energy-orb' },
          cancelInto: ['super'],
          fx: { type: 'fire-burst', color: '#58b7ff' }
        },
        special2: {
          id: 'shoto-rising', name: 'Rising Upper', category: 'special',
          input: { motion: '623', buttons: ['LP', 'HP'], priority: 60 },
          meterGain: { use: 8, hit: 14, block: 5 },
          animation: 'sp-anti-air',
          frameData: { startup: 5, active: 9, recovery: 28, invulnFrames: [1, 7] },
          movement: { onFrame: 5, vx: 130, vy: 650 },
          hit: { level: 'mid', damage: 115, chipDamage: 14, hitstun: 24, blockstun: 16, hitstop: 9, knockback: { vx: 210, vy: 460 }, knockdown: true, zDepth: 34, hitbox: { x: 16, y: -172, w: 76, h: 138 } },
          cancelInto: ['super'],
          fx: { type: 'uppercut-flame', color: '#38a1ff' }
        },
        superArt: {
          id: 'shoto-super', name: 'Hyper Wave', category: 'super',
          input: { motion: '236236', buttons: ['LP', 'HP'], priority: 90 },
          meterCost: 100,
          animation: 'super-art',
          frameData: { startup: 8, active: 10, recovery: 30, invulnFrames: [1, 12] },
          hit: { level: 'mid', damage: 240, chipDamage: 32, hitstun: 28, blockstun: 20, hitstop: 12, knockback: { vx: 360, vy: 300 }, knockdown: true, zDepth: 42 },
          projectile: { speed: 660, radius: 38, spawnOffset: { x: 64, y: -96 }, ttlFrames: 100, hits: 5, color: '#38b6ff', style: 'beam' },
          fx: { type: 'super-flash', color: '#38b6ff' }
        }
      })
    },
    rushdown: {
      archetype: 'rushdown',
      label: 'Agile Rushdown',
      persona: {
        defaultName: 'Swift Runner',
        systemPrompt: 'Quick-witted, lively, and competitive companion who loves fast banter and high-tempo action.',
        traits: { liveliness: 0.85, aggression: 0.65, sociability: 0.78, caution: 0.35 },
        catchphrases: ['Too slow!', 'Keep up!']
      },
      stats: {
        maxHp: 900, maxMeter: 100, meterStocks: 3,
        walkSpeed: 285, backWalkSpeed: 225, dashSpeed: 580,
        jumpVelocity: 840, gravity: 2250, weight: 0.85,
        attackPower: 0.96, defensePower: 0.92
      },
      combat: {
        archetype: 'rushdown',
        buttonLayout: '4btn',
        pushbox: { w: 48, h: 112 },
        hurtboxStand:  { x: -30, y: -136, w: 60, h: 136 },
        hurtboxCrouch: { x: -32, y: -90,  w: 64, h: 90 },
        hurtboxAir:    { x: -30, y: -122, w: 60, h: 102 },
        zDepthDefault: 26,
        aiStyle: { preferRange: 'close', antiAirSkillId: 'rush-kick', projectileSkillId: 'rush-dash', superSkillId: 'rush-super' }
      },
      skills: makeBaseSkills('rush', {
        lpStartup: 3, lpRecovery: 6, lpDmg: 34,
        hpStartup: 6, hpRecovery: 13, hpDmg: 72,
        lkStartup: 4, lkRecovery: 7, lkDmg: 36,
        hkStartup: 8, hkRecovery: 16, hkDmg: 82, hkKnockdown: false,
        throwDmg: 95, zDepth: 26, color: '#39d9a9',
        special1: {
          id: 'rush-dash', name: 'Cyclone Rush', category: 'special',
          input: { motion: '214', buttons: ['LK', 'HK'], priority: 50 },
          meterGain: { use: 6, hit: 12, block: 4 },
          animation: 'sp-rush',
          frameData: { startup: 7, active: 10, recovery: 18 },
          movement: { onFrame: 7, vx: 420, vy: 0 },
          hit: { level: 'mid', damage: 78, chipDamage: 10, hitstun: 20, blockstun: 12, hitstop: 7, knockback: { vx: 210, vy: 0 }, zDepth: 28, hitbox: { x: 20, y: -110, w: 80, h: 72 } },
          cancelInto: ['super'],
          fx: { type: 'dash-afterimage', color: '#39d9a9' }
        },
        special2: {
          id: 'rush-kick', name: 'Rising Spin', category: 'special',
          input: { motion: '623', buttons: ['LK', 'HK'], priority: 60 },
          meterGain: { use: 7, hit: 13, block: 5 },
          animation: 'sp-anti-air',
          frameData: { startup: 4, active: 8, recovery: 24, invulnFrames: [1, 6] },
          movement: { onFrame: 4, vx: 170, vy: 690 },
          hit: { level: 'mid', damage: 96, chipDamage: 11, hitstun: 22, blockstun: 14, hitstop: 8, knockback: { vx: 190, vy: 430 }, knockdown: true, zDepth: 30, hitbox: { x: 14, y: -164, w: 74, h: 132 } },
          cancelInto: ['super'],
          fx: { type: 'slash', color: '#2bd9a9' }
        },
        superArt: {
          id: 'rush-super', name: 'Flurry Finale', category: 'super',
          input: { motion: '236236', buttons: ['LK', 'HK'], priority: 90 },
          meterCost: 100,
          animation: 'super-art',
          frameData: { startup: 6, active: 14, recovery: 24, invulnFrames: [1, 10] },
          movement: { onFrame: 6, vx: 520, vy: 0 },
          hit: { level: 'mid', damage: 225, chipDamage: 28, hitstun: 30, blockstun: 18, hitstop: 11, knockback: { vx: 340, vy: 320 }, knockdown: true, zDepth: 36, hitbox: { x: 16, y: -128, w: 104, h: 96 } },
          fx: { type: 'super-flash', color: '#39d9a9' }
        }
      })
    },
    heavy: {
      archetype: 'heavy',
      label: 'Heavy Bruiser',
      persona: {
        defaultName: 'Iron Guardian',
        systemPrompt: 'Steady, dependable, and stoic companion who values patience, defense, and decisive strikes.',
        traits: { liveliness: 0.38, aggression: 0.55, sociability: 0.52, caution: 0.72 },
        catchphrases: ['Stand firm.', 'Brace yourself!']
      },
      stats: {
        maxHp: 1280, maxMeter: 100, meterStocks: 3,
        walkSpeed: 168, backWalkSpeed: 130, dashSpeed: 360,
        jumpVelocity: 690, gravity: 2350, weight: 1.35,
        attackPower: 1.2, defensePower: 1.15
      },
      combat: {
        archetype: 'heavy',
        buttonLayout: '4btn',
        pushbox: { w: 70, h: 138 },
        hurtboxStand:  { x: -42, y: -162, w: 84, h: 162 },
        hurtboxCrouch: { x: -44, y: -108, w: 88, h: 108 },
        hurtboxAir:    { x: -40, y: -144, w: 80, h: 120 },
        zDepthDefault: 38,
        aiStyle: { preferRange: 'close', antiAirSkillId: 'heavy-slam', projectileSkillId: 'heavy-charge', superSkillId: 'heavy-super' }
      },
      skills: makeBaseSkills('heavy', {
        lpStartup: 6, lpRecovery: 10, lpDmg: 52,
        hpStartup: 12, hpRecovery: 22, hpDmg: 118,
        lkStartup: 7, lkRecovery: 12, lkDmg: 56,
        hkStartup: 14, hkRecovery: 26, hkDmg: 132, hkKnockdown: true,
        throwDmg: 160, zDepth: 38, color: '#ff8a3d',
        special1: {
          id: 'heavy-charge', name: 'Iron Charge', category: 'special',
          input: { motion: '[4]6', buttons: ['LP', 'HP'], chargeFrames: 30, priority: 55 },
          meterGain: { use: 9, hit: 15, block: 6 },
          animation: 'sp-rush',
          frameData: { startup: 11, active: 9, recovery: 24, armorFrames: [1, 10] },
          movement: { onFrame: 11, vx: 380, vy: 0 },
          hit: { level: 'mid', damage: 130, chipDamage: 18, hitstun: 24, blockstun: 16, hitstop: 12, knockback: { vx: 340, vy: 220 }, knockdown: true, zDepth: 40, hitbox: { x: 24, y: -132, w: 96, h: 86 } },
          cancelInto: ['super'],
          fx: { type: 'impact', color: '#ff8a3d' }
        },
        special2: {
          id: 'heavy-slam', name: 'Crater Slam', category: 'special',
          input: { motion: '623', buttons: ['LP', 'HP'], priority: 60 },
          meterGain: { use: 10, hit: 16, block: 6 },
          animation: 'sp-anti-air',
          frameData: { startup: 9, active: 8, recovery: 30, armorFrames: [1, 8] },
          movement: { onFrame: 9, vx: 90, vy: 520 },
          hit: { level: 'mid', damage: 145, chipDamage: 20, hitstun: 26, blockstun: 18, hitstop: 13, knockback: { vx: 260, vy: 480 }, knockdown: true, zDepth: 44, hitbox: { x: 18, y: -168, w: 96, h: 146 } },
          cancelInto: ['super'],
          fx: { type: 'uppercut-flame', color: '#ff6a1a' }
        },
        superArt: {
          id: 'heavy-super', name: 'Titan Breaker', category: 'super',
          input: { motion: '41236', buttons: ['HP', 'HK'], priority: 90 },
          meterCost: 100,
          animation: 'super-art',
          frameData: { startup: 10, active: 12, recovery: 34, invulnFrames: [1, 12], armorFrames: [1, 18] },
          hit: { level: 'mid', damage: 300, chipDamage: 40, hitstun: 32, blockstun: 22, hitstop: 15, knockback: { vx: 420, vy: 360 }, knockdown: true, zDepth: 48, hitbox: { x: 20, y: -168, w: 128, h: 142 } },
          fx: { type: 'super-flash', color: '#ff5c1a' }
        }
      })
    }
  };

  function deepClone(value) {
    if (value === null || typeof value !== 'object') return value;
    if (Array.isArray(value)) {
      var arr = new Array(value.length);
      for (var i = 0; i < value.length; i++) arr[i] = deepClone(value[i]);
      return arr;
    }
    var out = {};
    var keys = Object.keys(value);
    for (var j = 0; j < keys.length; j++) {
      var k = keys[j];
      out[k] = deepClone(value[k]);
    }
    return out;
  }

  function clampNumber(val, min, max, fallback) {
    if (typeof val !== 'number' || !isFinite(val)) return fallback;
    if (val < min) return min;
    if (val > max) return max;
    return val;
  }

  function magentaScore(r, g, b) {
    if (r < 120 || b < 120) return 0;
    var minRB = r < b ? r : b;
    var dominance = minRB - g;
    if (dominance <= 40) return 0;
    var balance = Math.abs(r - b);
    if (balance > 90) return 0;
    var score = (dominance - 40) / 140;
    return score > 1 ? 1 : (score < 0 ? 0 : score);
  }

  function keyMagenta(px) {
    if (!px || typeof px.length !== 'number') return;
    for (var i = 0; i < px.length; i += 4) {
      var score = magentaScore(px[i], px[i + 1], px[i + 2]);
      if (score <= 0) continue;
      if (score >= 0.5) {
        px[i] = 0;
        px[i + 1] = 0;
        px[i + 2] = 0;
        px[i + 3] = 0;
      } else {
        var keep = 1 - score * 2;
        px[i + 3] = Math.round(px[i + 3] * (keep > 0 ? keep : 0));
      }
    }
  }

  function isPixelEmpty(data, idx) {
    return data[idx + 3] < ALPHA_EMPTY;
  }

  function detectFramesFromImageData(imageData) {
    if (!imageData || !imageData.data || !imageData.width || !imageData.height) {
      return null;
    }
    var data = imageData.data;
    var width = imageData.width;
    var height = imageData.height;

    var rowEmpty = new Uint8Array(height);
    for (var y = 0; y < height; y++) {
      var empty = 1;
      var rowStart = y * width * 4;
      for (var x = 0; x < width; x++) {
        if (!isPixelEmpty(data, rowStart + x * 4)) {
          empty = 0;
          break;
        }
      }
      rowEmpty[y] = empty;
    }

    var bands = [];
    var start = -1;
    for (var ry = 0; ry < height; ry++) {
      if (!rowEmpty[ry] && start < 0) {
        start = ry;
      } else if (rowEmpty[ry] && start >= 0) {
        bands.push({ y0: start, y1: ry - 1 });
        start = -1;
      }
    }
    if (start >= 0) bands.push({ y0: start, y1: height - 1 });
    if (bands.length === 0) return null;

    var best = [];
    for (var b = 0; b < bands.length; b++) {
      var band = bands[b];
      var colEmpty = new Uint8Array(width);
      for (var cx = 0; cx < width; cx++) {
        var cEmpty = 1;
        for (var cy = band.y0; cy <= band.y1; cy++) {
          if (!isPixelEmpty(data, (cy * width + cx) * 4)) {
            cEmpty = 0;
            break;
          }
        }
        colEmpty[cx] = cEmpty;
      }
      var frames = [];
      var fStart = -1;
      for (var fx = 0; fx < width; fx++) {
        if (!colEmpty[fx] && fStart < 0) {
          fStart = fx;
        } else if (colEmpty[fx] && fStart >= 0) {
          var fw = fx - fStart;
          var fh = band.y1 - band.y0 + 1;
          if (fw >= MIN_FRAME_DIM && fh >= MIN_FRAME_DIM) {
            frames.push({ x: fStart, y: band.y0, w: fw, h: fh });
          }
          fStart = -1;
        }
      }
      if (fStart >= 0) {
        var fw2 = width - fStart;
        var fh2 = band.y1 - band.y0 + 1;
        if (fw2 >= MIN_FRAME_DIM && fh2 >= MIN_FRAME_DIM) {
          frames.push({ x: fStart, y: band.y0, w: fw2, h: fh2 });
        }
      }
      if (frames.length > best.length) best = frames;
    }
    if (best.length === 0) return null;
    return { frames: best };
  }

  function applyCodexDefaults(sprite) {
    if (!sprite || typeof sprite !== 'object') {
      return {
        frameWidth: DEFAULT_FRAME.width,
        frameHeight: DEFAULT_FRAME.height,
        columns: 8,
        rows: 9,
        fps: DEFAULT_FPS,
        defaultAnimation: 'idle',
        defaultSheet: 'base',
        sheets: {},
        animations: deepClone(CODEX_DEFAULT_ANIMATIONS)
      };
    }
    var out = deepClone(sprite);
    var fw = (out.frame && out.frame.width) || out.frameWidth || DEFAULT_FRAME.width;
    var fh = (out.frame && out.frame.height) || out.frameHeight || DEFAULT_FRAME.height;
    out.frameWidth = fw;
    out.frameHeight = fh;
    out.fps = (typeof out.fps === 'number' && out.fps > 0) ? out.fps : DEFAULT_FPS;
    out.defaultAnimation = out.defaultAnimation || 'idle';
    if (!out.animations || typeof out.animations !== 'object' || Object.keys(out.animations).length === 0) {
      out.animations = deepClone(CODEX_DEFAULT_ANIMATIONS);
    } else {
      var names = Object.keys(out.animations);
      for (var i = 0; i < names.length; i++) {
        var name = names[i];
        var anim = out.animations[name];
        if (!anim || typeof anim !== 'object') continue;
        var def = CODEX_DEFAULT_ANIMATIONS[name];
        if (def && !anim.frameDurationsMs && !anim.fps && anim.frames === def.frames) {
          anim.frameDurationsMs = def.frameDurationsMs.slice();
        }
        if (typeof anim.col !== 'number' || !isFinite(anim.col) || anim.col < 0) anim.col = 0;
        if (typeof anim.row !== 'number' || !isFinite(anim.row) || anim.row < 0) anim.row = 0;
        if (typeof anim.frames !== 'number' || !isFinite(anim.frames) || anim.frames < 1) anim.frames = 1;
        if (typeof anim.loop !== 'boolean') anim.loop = true;
      }
    }
    return out;
  }

  function normalizeArchetypeKey(raw) {
    var key = String(raw || '').toLowerCase().trim();
    return DEFAULT_ARCHETYPES[key] ? key : 'shoto';
  }

  function normalizeBox(raw, fallback) {
    if (!raw || typeof raw !== 'object') return deepClone(fallback);
    return {
      x: typeof raw.x === 'number' && isFinite(raw.x) ? raw.x : fallback.x,
      y: typeof raw.y === 'number' && isFinite(raw.y) ? raw.y : fallback.y,
      w: typeof raw.w === 'number' && isFinite(raw.w) && raw.w > 0 ? raw.w : fallback.w,
      h: typeof raw.h === 'number' && isFinite(raw.h) && raw.h > 0 ? raw.h : fallback.h
    };
  }

  function normalizePushbox(raw, fallback) {
    if (!raw || typeof raw !== 'object') return deepClone(fallback);
    return {
      w: typeof raw.w === 'number' && isFinite(raw.w) && raw.w > 0 ? raw.w : fallback.w,
      h: typeof raw.h === 'number' && isFinite(raw.h) && raw.h > 0 ? raw.h : fallback.h
    };
  }

  /**
   * Merges a .codex-pet v1/v2/v3 manifest (or sprite metadata), instance overrides,
   * and one of the 3 built-in archetypes into a normalized CharacterProfile.
   */
  function resolveCharacterProfile(manifest, overrides) {
    manifest = manifest && typeof manifest === 'object' ? manifest : {};
    overrides = overrides && typeof overrides === 'object' ? overrides : {};

    var rawCombat = manifest.combat && typeof manifest.combat === 'object' ? manifest.combat : {};
    var archKey = normalizeArchetypeKey(overrides.combatArchetype || overrides.archetype || rawCombat.archetype || 'shoto');
    var arch = DEFAULT_ARCHETYPES[archKey];

    var rawPersona = manifest.persona && typeof manifest.persona === 'object' ? manifest.persona : {};
    var rawTraits = rawPersona.traits && typeof rawPersona.traits === 'object' ? rawPersona.traits : {};
    var ovTraits = overrides.traits && typeof overrides.traits === 'object' ? overrides.traits : {};

    var persona = {
      defaultName: String(overrides.name || rawPersona.defaultName || manifest.displayName || arch.persona.defaultName),
      systemPrompt: String(
        overrides.personaPrompt !== undefined && overrides.personaPrompt !== ''
          ? overrides.personaPrompt
          : (rawPersona.systemPrompt || arch.persona.systemPrompt)
      ),
      traits: {
        liveliness: clampNumber(ovTraits.liveliness !== undefined ? ovTraits.liveliness : rawTraits.liveliness, 0, 1, arch.persona.traits.liveliness),
        aggression: clampNumber(ovTraits.aggression !== undefined ? ovTraits.aggression : rawTraits.aggression, 0, 1, arch.persona.traits.aggression),
        sociability: clampNumber(ovTraits.sociability !== undefined ? ovTraits.sociability : rawTraits.sociability, 0, 1, arch.persona.traits.sociability),
        caution: clampNumber(ovTraits.caution !== undefined ? ovTraits.caution : rawTraits.caution, 0, 1, arch.persona.traits.caution)
      },
      catchphrases: Array.isArray(rawPersona.catchphrases) && rawPersona.catchphrases.length > 0
        ? rawPersona.catchphrases.slice(0, 8)
        : arch.persona.catchphrases.slice(),
      dialogueHooks: rawPersona.dialogueHooks && typeof rawPersona.dialogueHooks === 'object'
        ? deepClone(rawPersona.dialogueHooks)
        : {}
    };

    var rawStats = manifest.stats && typeof manifest.stats === 'object' ? manifest.stats : {};
    var ovStats = overrides.stats && typeof overrides.stats === 'object' ? overrides.stats : {};
    var stats = {
      maxHp: clampNumber(ovStats.maxHp !== undefined ? ovStats.maxHp : rawStats.maxHp, 400, 3000, arch.stats.maxHp),
      maxMeter: clampNumber(ovStats.maxMeter !== undefined ? ovStats.maxMeter : rawStats.maxMeter, 50, 300, arch.stats.maxMeter),
      meterStocks: Math.round(clampNumber(ovStats.meterStocks !== undefined ? ovStats.meterStocks : rawStats.meterStocks, 1, 5, arch.stats.meterStocks)),
      walkSpeed: clampNumber(ovStats.walkSpeed !== undefined ? ovStats.walkSpeed : rawStats.walkSpeed, 40, 800, arch.stats.walkSpeed),
      backWalkSpeed: clampNumber(ovStats.backWalkSpeed !== undefined ? ovStats.backWalkSpeed : rawStats.backWalkSpeed, 40, 800, arch.stats.backWalkSpeed),
      dashSpeed: clampNumber(ovStats.dashSpeed !== undefined ? ovStats.dashSpeed : rawStats.dashSpeed, 120, 1200, arch.stats.dashSpeed),
      jumpVelocity: clampNumber(ovStats.jumpVelocity !== undefined ? ovStats.jumpVelocity : rawStats.jumpVelocity, 200, 1600, arch.stats.jumpVelocity),
      gravity: clampNumber(ovStats.gravity !== undefined ? ovStats.gravity : rawStats.gravity, 200, 5000, arch.stats.gravity),
      weight: clampNumber(ovStats.weight !== undefined ? ovStats.weight : rawStats.weight, 0.5, 2.0, arch.stats.weight),
      attackPower: clampNumber(ovStats.attackPower !== undefined ? ovStats.attackPower : rawStats.attackPower, 0.5, 2.0, arch.stats.attackPower),
      defensePower: clampNumber(ovStats.defensePower !== undefined ? ovStats.defensePower : rawStats.defensePower, 0.5, 2.0, arch.stats.defensePower)
    };

    var combat = {
      archetype: archKey,
      buttonLayout: rawCombat.buttonLayout === '6btn' ? '6btn' : '4btn',
      pushbox: normalizePushbox(rawCombat.pushbox, arch.combat.pushbox),
      hurtboxStand: normalizeBox(rawCombat.hurtboxStand, arch.combat.hurtboxStand),
      hurtboxCrouch: normalizeBox(rawCombat.hurtboxCrouch, arch.combat.hurtboxCrouch),
      hurtboxAir: normalizeBox(rawCombat.hurtboxAir, arch.combat.hurtboxAir),
      zDepthDefault: clampNumber(rawCombat.zDepthDefault, 8, 120, arch.combat.zDepthDefault),
      aiStyle: rawCombat.aiStyle && typeof rawCombat.aiStyle === 'object'
        ? deepClone(rawCombat.aiStyle)
        : deepClone(arch.combat.aiStyle)
    };

    var skills = deepClone(arch.skills);
    if (Array.isArray(manifest.skills) && manifest.skills.length > 0) {
      var byId = {};
      var merged = [];
      for (var s = 0; s < skills.length; s++) {
        byId[skills[s].id] = s;
        merged.push(skills[s]);
      }
      for (var m = 0; m < manifest.skills.length; m++) {
        var sk = manifest.skills[m];
        if (!sk || typeof sk !== 'object' || !sk.id) continue;
        if (byId[sk.id] !== undefined) {
          merged[byId[sk.id]] = deepClone(sk);
        } else {
          merged.push(deepClone(sk));
        }
      }
      // If manifest provides a custom skills array with specials/normals, keep overrides ahead cleanly
      skills = merged;
    }

    var spriteSource = manifest.sprite || manifest;
    var sprite = applyCodexDefaults(spriteSource);

    var triggers = manifest.triggers && typeof manifest.triggers === 'object'
      ? deepClone(manifest.triggers)
      : (spriteSource && spriteSource.triggers && typeof spriteSource.triggers === 'object' ? deepClone(spriteSource.triggers) : {});

    return {
      schemaVersion: typeof manifest.schemaVersion === 'number' ? manifest.schemaVersion : (Array.isArray(manifest.skills) ? 3 : 1),
      id: String(overrides.id || manifest.id || 'pet'),
      displayName: String(overrides.name || manifest.displayName || persona.defaultName),
      description: String(manifest.description || ''),
      sprite: sprite,
      defaultAnimation: sprite.defaultAnimation || 'idle',
      animations: sprite.animations || {},
      sheets: sprite.sheets || {},
      defaultSheet: sprite.defaultSheet || '',
      triggers: triggers,
      persona: persona,
      stats: stats,
      combat: combat,
      skills: skills,
      puzzle: manifest.puzzle && typeof manifest.puzzle === 'object' ? deepClone(manifest.puzzle) : null,
      rpg: manifest.rpg && typeof manifest.rpg === 'object' ? deepClone(manifest.rpg) : null
    };
  }

  function resolveAnimationNameWithFallback(profile, requested) {
    var anims = (profile && profile.animations) || {};
    var name = requested || (profile && profile.defaultAnimation) || 'idle';
    if (anims[name]) return name;

    // Check trigger map aliases first
    var triggers = (profile && profile.triggers) || {};
    var trig = triggers[name];
    if (typeof trig === 'string' && anims[trig]) return trig;
    if (Array.isArray(trig)) {
      for (var t = 0; t < trig.length; t++) {
        if (anims[trig[t]]) return trig[t];
      }
    }

    // Fallback chain walk
    var chain = ANIMATION_FALLBACK_CHAINS[name];
    if (chain) {
      for (var i = 0; i < chain.length; i++) {
        if (anims[chain[i]]) return chain[i];
      }
    }
    var defName = (profile && profile.defaultAnimation) || 'idle';
    if (anims[defName]) return defName;
    if (anims.idle) return 'idle';
    var keys = Object.keys(anims);
    return keys.length > 0 ? keys[0] : 'idle';
  }

  function getAnimationSpec(profile, animName) {
    var sprite = (profile && profile.sprite) || {};
    var anims = (profile && profile.animations) || sprite.animations || {};
    var resolvedName = resolveAnimationNameWithFallback(profile, animName);
    var anim = anims[resolvedName] || { row: 0, col: 0, frames: 1, loop: true };
    var sheets = (profile && profile.sheets) || sprite.sheets || {};
    var sheetKey = anim.sheet || (profile && profile.defaultSheet) || sprite.defaultSheet || '';
    var sheet = (sheetKey && sheets[sheetKey]) ? sheets[sheetKey] : null;
    var fw = (sheet && sheet.frameWidth) || sprite.frameWidth || DEFAULT_FRAME.width;
    var fh = (sheet && sheet.frameHeight) || sprite.frameHeight || DEFAULT_FRAME.height;
    var cols = (sheet && sheet.columns) || sprite.columns || Math.max(anim.col + anim.frames, 1);
    var rows = (sheet && sheet.rows) || sprite.rows || Math.max(anim.row + 1, 1);
    var sw = (sheet && sheet.sheetWidth) || sprite.sheetWidth || (cols * fw);
    var sh = (sheet && sheet.sheetHeight) || sprite.sheetHeight || (rows * fh);
    var fps = anim.fps || (sheet && sheet.fps) || sprite.fps || DEFAULT_FPS;
    if (typeof fps !== 'number' || !isFinite(fps) || fps <= 0) fps = DEFAULT_FPS;

    var frames = Math.max(1, Math.floor(anim.frames || 1));
    var durations = new Array(frames);
    var totalMs = 0;
    var customDurs = Array.isArray(anim.frameDurationsMs) && anim.frameDurationsMs.length === frames
      ? anim.frameDurationsMs
      : null;
    for (var i = 0; i < frames; i++) {
      var d = customDurs ? customDurs[i] : (1000 / fps);
      if (typeof d !== 'number' || !isFinite(d) || d <= 0) d = 1000 / DEFAULT_FPS;
      if (d > MAX_FRAME_DURATION_MS) d = MAX_FRAME_DURATION_MS;
      durations[i] = d;
      totalMs += d;
    }

    return {
      name: resolvedName,
      sheet: sheetKey,
      row: Math.max(0, Math.floor(anim.row || 0)),
      col: Math.max(0, Math.floor(anim.col || 0)),
      frames: frames,
      durations: durations,
      totalMs: totalMs,
      loop: anim.loop !== false,
      next: anim.next || '',
      frameWidth: fw,
      frameHeight: fh,
      sheetWidth: sw,
      sheetHeight: sh,
      fps: fps
    };
  }

  /**
   * Pure JS fixed-clock sprite animation player supporting uneven frameDurationsMs,
   * col offsets, loop:false + next transitions, pause/replay, and normalized seeking.
   */
  function createSpriteClock(profile, opts) {
    opts = opts || {};
    var onAnimationEnd = typeof opts.onAnimationEnd === 'function' ? opts.onAnimationEnd : null;
    var requestedAnim = opts.initialAnimation || (profile && profile.defaultAnimation) || 'idle';
    var spec = getAnimationSpec(profile, requestedAnim);
    var frameIndex = 0;
    var elapsedMs = 0;
    var paused = !!opts.paused;
    var finished = false;
    var manualProgress = null;

    function switchTo(name, switchOpts) {
      switchOpts = switchOpts || {};
      var nextSpec = getAnimationSpec(profile, name);
      var sameAnim = (requestedAnim === name && spec.name === nextSpec.name);
      requestedAnim = name;
      if (!sameAnim || switchOpts.restart || switchOpts.force) {
        spec = nextSpec;
        frameIndex = 0;
        elapsedMs = 0;
        finished = false;
        manualProgress = null;
      }
      return getCurrentFrame();
    }

    function step(dtMs) {
      if (paused || finished || manualProgress !== null) return getCurrentFrame();
      if (typeof dtMs !== 'number' || !isFinite(dtMs) || dtMs <= 0) return getCurrentFrame();

      var remaining = dtMs;
      var guard = 0;
      while (remaining > 0 && guard < 1024) {
        guard++;
        var dur = spec.durations[frameIndex] || (1000 / DEFAULT_FPS);
        var need = dur - elapsedMs;
        if (remaining < need) {
          elapsedMs += remaining;
          remaining = 0;
          break;
        }
        remaining -= need;
        elapsedMs = 0;
        if (frameIndex + 1 < spec.frames) {
          frameIndex++;
          continue;
        }
        if (spec.loop) {
          frameIndex = 0;
          continue;
        }
        // One-shot animation reached final frame
        var endedName = spec.name;
        var nextTarget = spec.next;
        if (nextTarget && nextTarget !== endedName) {
          if (onAnimationEnd) onAnimationEnd(endedName, nextTarget);
          requestedAnim = nextTarget;
          spec = getAnimationSpec(profile, nextTarget);
          frameIndex = 0;
          elapsedMs = 0;
          finished = false;
          continue;
        }
        frameIndex = spec.frames - 1;
        elapsedMs = dur;
        finished = true;
        if (onAnimationEnd) onAnimationEnd(endedName, '');
        break;
      }
      return getCurrentFrame();
    }

    // Scrubs directly to normalized progress t in [0, 1]. Locks step(dtMs) progression
    // until replay(), setAnimation() (with a different target or restart:true) is called.
    function setNormalizedProgress(t) {
      var clamped = clampNumber(t, 0, 1, 0);
      manualProgress = clamped;
      var idx = Math.floor(clamped * spec.frames);
      if (idx >= spec.frames) idx = spec.frames - 1;
      if (idx < 0) idx = 0;
      frameIndex = idx;
      finished = clamped >= 1 && !spec.loop;
      return getCurrentFrame();
    }

    function getCurrentFrame() {
      var col = spec.col + frameIndex;
      var row = spec.row;
      var dur = spec.durations[frameIndex] || (1000 / DEFAULT_FPS);
      var progress = manualProgress !== null
        ? manualProgress
        : (spec.frames <= 1 ? (finished ? 1 : 0) : (frameIndex / (spec.frames - 1)));
      return {
        animation: requestedAnim,
        resolvedAnimation: spec.name,
        sheet: spec.sheet,
        row: row,
        col: col,
        frameIndex: frameIndex,
        frameCount: spec.frames,
        durationMs: dur,
        progress: progress,
        loop: spec.loop,
        finished: finished,
        paused: paused,
        frameWidth: spec.frameWidth,
        frameHeight: spec.frameHeight,
        sheetWidth: spec.sheetWidth,
        sheetHeight: spec.sheetHeight,
        sx: col * spec.frameWidth,
        sy: row * spec.frameHeight,
        sw: spec.frameWidth,
        sh: spec.frameHeight
      };
    }

    return {
      setAnimation: switchTo,
      step: step,
      setNormalizedProgress: setNormalizedProgress,
      getCurrentFrame: getCurrentFrame,
      setPaused: function (flag) { paused = !!flag; },
      isPaused: function () { return paused; },
      replay: function () {
        frameIndex = 0;
        elapsedMs = 0;
        finished = false;
        manualProgress = null;
        return getCurrentFrame();
      },
      getState: function () {
        return {
          requestedAnimation: requestedAnim,
          resolvedAnimation: spec.name,
          frameIndex: frameIndex,
          elapsedMs: elapsedMs,
          paused: paused,
          finished: finished
        };
      }
    };
  }

  /**
   * Adapter-driven LRU asset loader with optional magenta chroma keying.
   * Zero hardcoded URLs or host globals.
   */
  function createAssetLoader(adapter) {
    if (!adapter || typeof adapter.resolveUrl !== 'function' || typeof adapter.loadImage !== 'function') {
      throw new Error('pet-kit AssetLoader requires adapter.resolveUrl and adapter.loadImage');
    }
    var maxEntries = typeof adapter.maxEntries === 'number' && adapter.maxEntries > 0
      ? Math.floor(adapter.maxEntries)
      : 16;
    var keyChroma = adapter.keyChroma !== false;
    var createCanvas = typeof adapter.createCanvas === 'function'
      ? adapter.createCanvas
      : function (w, h) {
          if (typeof document === 'undefined' || !document.createElement) return null;
          var c = document.createElement('canvas');
          c.width = w;
          c.height = h;
          return c;
        };
    var revokeUrl = typeof adapter.revokeObjectURL === 'function'
      ? adapter.revokeObjectURL
      : function (u) {
          if (typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function' && String(u).indexOf('blob:') === 0) {
            try { URL.revokeObjectURL(u); } catch (_) {}
          }
        };

    var cache = new Map();
    var inflight = new Map();

    function releaseEntry(entry) {
      if (!entry) return;
      if (entry.bitmap && typeof entry.bitmap.close === 'function') {
        try { entry.bitmap.close(); } catch (_) {}
      }
      if (entry.objectUrl) {
        revokeUrl(entry.objectUrl);
      }
    }

    function evict() {
      while (cache.size > maxEntries) {
        var oldestKey = cache.keys().next().value;
        var oldest = cache.get(oldestKey);
        cache.delete(oldestKey);
        releaseEntry(oldest);
      }
    }

    async function load(petId, fileName, opts) {
      opts = opts || {};
      var key = String(petId || '') + ':' + String(fileName || '');
      if (cache.has(key)) {
        var hit = cache.get(key);
        // Refresh LRU order
        cache.delete(key);
        cache.set(key, hit);
        return hit;
      }
      if (inflight.has(key)) return inflight.get(key);

      var promise = (async function () {
        var url = adapter.resolveUrl(petId, fileName);
        var img = await adapter.loadImage(url);
        var width = img.naturalWidth || img.width || 0;
        var height = img.naturalHeight || img.height || 0;
        var source = img;
        var detected = null;

        if (keyChroma && width > 0 && height > 0) {
          var canvas = createCanvas(width, height);
          if (canvas && typeof canvas.getContext === 'function') {
            var ctx = canvas.getContext('2d', { willReadFrequently: true });
            if (ctx && typeof ctx.getImageData === 'function' && typeof ctx.putImageData === 'function') {
              ctx.drawImage(img, 0, 0);
              var imgData = ctx.getImageData(0, 0, width, height);
              keyMagenta(imgData.data);
              ctx.putImageData(imgData, 0, 0);
              source = canvas;
              if (opts.detectFrames) {
                detected = detectFramesFromImageData(imgData);
              }
            }
          }
        }

        var entry = {
          petId: String(petId || ''),
          fileName: String(fileName || ''),
          url: url,
          width: width,
          height: height,
          source: source,
          detected: detected,
          bitmap: null,
          objectUrl: ''
        };
        cache.set(key, entry);
        evict();
        return entry;
      })().finally(function () {
        inflight.delete(key);
      });

      inflight.set(key, promise);
      return promise;
    }

    function revoke(petId) {
      var prefix = String(petId || '') + ':';
      var keys = [];
      cache.forEach(function (_, k) {
        if (k.indexOf(prefix) === 0) keys.push(k);
      });
      for (var i = 0; i < keys.length; i++) {
        var entry = cache.get(keys[i]);
        cache.delete(keys[i]);
        releaseEntry(entry);
      }
    }

    function clear() {
      cache.forEach(function (entry) { releaseEntry(entry); });
      cache.clear();
    }

    return {
      load: load,
      revoke: revoke,
      clear: clear,
      size: function () { return cache.size; }
    };
  }

  return {
    DEFAULT_ARCHETYPES: DEFAULT_ARCHETYPES,
    CODEX_DEFAULT_ANIMATIONS: CODEX_DEFAULT_ANIMATIONS,
    ANIMATION_FALLBACK_CHAINS: ANIMATION_FALLBACK_CHAINS,
    magentaScore: magentaScore,
    keyMagenta: keyMagenta,
    detectFramesFromImageData: detectFramesFromImageData,
    applyCodexDefaults: applyCodexDefaults,
    resolveCharacterProfile: resolveCharacterProfile,
    resolveAnimationNameWithFallback: resolveAnimationNameWithFallback,
    getAnimationSpec: getAnimationSpec,
    createSpriteClock: createSpriteClock,
    createAssetLoader: createAssetLoader
  };
});
