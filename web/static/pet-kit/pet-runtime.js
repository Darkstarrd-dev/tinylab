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
    'walk-up-right':   ['walk-up', 'running-right', 'idle'],
    'walk-down-right': ['walk-down', 'running-right', 'idle'],
    'walk-up-left':    ['walk-up', 'running-left', 'idle'],
    'walk-down-left':  ['walk-down', 'running-left', 'idle'],
    'atk-up':          ['atk-hp', 'waving', 'idle'],
    'atk-down':        ['atk-hp', 'waving', 'idle'],
    'crouch-walk':     ['crouch', 'running-right', 'idle'],
    'aim-right':       ['atk-hp', 'waving', 'idle'],
    'aim-up':          ['aim-right', 'jumping', 'waving', 'idle'],
    'aim-diag-up':     ['aim-up', 'aim-right', 'waving', 'idle'],
    'aim-diag-down':   ['aim-right', 'crouch', 'waving', 'idle'],
    'crouch-shoot':    ['crouch', 'aim-right', 'idle'],
    'stg-side-idle':   ['jumping', 'fight-idle', 'idle'],
    'stg-side-up':     ['stg-side-idle', 'jumping', 'idle'],
    'stg-side-down':   ['stg-side-idle', 'crouch', 'idle'],
    'stg-vert-idle':   ['walk-up', 'jumping', 'idle'],
    'stg-vert-left':   ['stg-vert-idle', 'walk-up', 'idle'],
    'stg-vert-right':  ['stg-vert-idle', 'walk-up', 'idle'],
    'idle-up':         ['walk-up', 'idle'],
    'idle-down':       ['idle'],
    'idle-right':      ['fight-idle', 'idle'],
    climb:             ['walk-up', 'jumping', 'idle'],
    swim:              ['stg-side-idle', 'running-right', 'idle'],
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
        hit: { level: 'mid', damage: cfg.lpDmg, chipDamage: 0, hitstun: 13, blockstun: 10, hitstop: 5, knockback: { vx: 120, vy: 0 }, zDepth: cfg.zDepth, hitbox: { x: 26, y: -116, w: 74, h: 36 } },
        cancelInto: cfg.lpCancels || ['normal', 'special', 'super'],
        fx: { type: 'impact', color: cfg.color }
      },
      {
        id: prefix + '-hp',
        name: 'Heavy Strike',
        category: 'normal',
        input: { motion: '', buttons: ['HP'], priority: 12 },
        animation: 'atk-hp',
        frameData: { startup: cfg.hpStartup, active: 4, recovery: cfg.hpRecovery },
        hit: { level: 'mid', damage: cfg.hpDmg, chipDamage: 0, hitstun: 18, blockstun: 14, hitstop: 8, knockback: { vx: 210, vy: 0 }, zDepth: cfg.zDepth, hitbox: { x: 30, y: -120, w: 94, h: 48 } },
        cancelInto: ['special', 'super'],
        fx: { type: 'slash', color: cfg.color }
      },
      {
        id: prefix + '-lk',
        name: 'Forward Kick',
        category: 'normal',
        input: { motion: '', buttons: ['LK'], priority: 10 },
        animation: 'atk-lk',
        frameData: { startup: cfg.lkStartup, active: 3, recovery: cfg.lkRecovery },
        hit: { level: 'mid', damage: cfg.lkDmg, chipDamage: 0, hitstun: 13, blockstun: 10, hitstop: 5, knockback: { vx: 130, vy: 0 }, zDepth: cfg.zDepth, hitbox: { x: 24, y: -82, w: 82, h: 40 } },
        cancelInto: cfg.lkCancels || ['normal', 'special', 'super'],
        fx: { type: 'impact', color: cfg.color }
      },
      {
        id: prefix + '-hk',
        name: 'High Roundhouse',
        category: 'normal',
        input: { motion: '', buttons: ['HK'], priority: 12 },
        animation: 'atk-hk',
        frameData: { startup: cfg.hkStartup, active: 4, recovery: cfg.hkRecovery },
        hit: { level: 'mid', damage: cfg.hkDmg, chipDamage: 0, hitstun: 20, blockstun: 15, hitstop: 9, knockback: { vx: 250, vy: 0 }, knockdown: cfg.hkKnockdown, zDepth: cfg.zDepth, hitbox: { x: 28, y: -108, w: 102, h: 56 } },
        cancelInto: ['super'],
        fx: { type: 'impact', color: cfg.color }
      },
      {
        id: prefix + '-crouch-lk',
        name: 'Low Quick Kick',
        category: 'normal',
        crouchOnly: true,
        input: { motion: '', buttons: ['LK'], priority: 14 },
        animation: 'atk-crouch-lk',
        frameData: { startup: cfg.lkStartup, active: 3, recovery: cfg.lkRecovery },
        hit: { level: 'low', damage: Math.max(24, Math.round(cfg.lkDmg * 0.92)), chipDamage: 0, hitstun: 13, blockstun: 10, hitstop: 5, knockback: { vx: 120, vy: 0 }, zDepth: cfg.zDepth, hitbox: { x: 22, y: -42, w: 82, h: 36 } },
        cancelInto: ['normal', 'special', 'super'],
        fx: { type: 'impact', color: cfg.color }
      },
      {
        id: prefix + '-crouch-hk',
        name: 'Leg Sweep',
        category: 'normal',
        crouchOnly: true,
        input: { motion: '', buttons: ['HK'], priority: 15 },
        animation: 'atk-crouch-hk',
        frameData: { startup: cfg.hkStartup + 1, active: 4, recovery: cfg.hkRecovery + 4 },
        hit: { level: 'low', damage: Math.round(cfg.hkDmg * 0.95), chipDamage: 0, hitstun: 22, blockstun: 14, hitstop: 9, knockback: { vx: 180, vy: 210 }, knockdown: true, zDepth: cfg.zDepth, hitbox: { x: 26, y: -38, w: 104, h: 38 } },
        cancelInto: ['super'],
        fx: { type: 'slash', color: cfg.color }
      },
      {
        id: prefix + '-air-hp',
        name: 'Jump Punch',
        category: 'normal',
        airOk: true,
        airOnly: true,
        input: { motion: '', buttons: ['LP', 'HP'], priority: 13 },
        animation: 'atk-air-p',
        frameData: { startup: 5, active: 6, recovery: 12 },
        hit: { level: 'high', damage: Math.round(cfg.hpDmg * 0.8), chipDamage: 0, hitstun: 16, blockstun: 12, hitstop: 7, knockback: { vx: 150, vy: 0 }, zDepth: cfg.zDepth, hitbox: { x: 20, y: -96, w: 80, h: 64 } },
        fx: { type: 'impact', color: cfg.color }
      },
      {
        id: prefix + '-air-hk',
        name: 'Jump Kick',
        category: 'normal',
        airOk: true,
        airOnly: true,
        input: { motion: '', buttons: ['LK', 'HK'], priority: 13 },
        animation: 'atk-air-k',
        frameData: { startup: 6, active: 7, recovery: 12 },
        hit: { level: 'high', damage: Math.round(cfg.hkDmg * 0.78), chipDamage: 0, hitstun: 17, blockstun: 13, hitstop: 7, knockback: { vx: 165, vy: 0 }, zDepth: cfg.zDepth, hitbox: { x: 22, y: -82, w: 88, h: 60 } },
        fx: { type: 'slash', color: cfg.color }
      },
      {
        id: prefix + '-throw',
        name: 'Throw',
        category: 'throw',
        input: { motion: '', buttons: ['LP+LK'], priority: 30 },
        animation: 'throw-exec',
        frameData: { startup: 5, active: 3, recovery: 18 },
        hit: { level: 'throw', damage: cfg.throwDmg, chipDamage: 0, hitstun: 24, blockstun: 0, hitstop: 8, knockback: { vx: 290, vy: 260 }, knockdown: true, zDepth: cfg.zDepth, hitbox: { x: 12, y: -120, w: 66, h: 100 } },
        fx: { type: 'impact', color: '#ffffff' }
      }
    ].concat(cfg.extras || []);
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
        aiStyle: { preferRange: 'mid', antiAirSkillId: 'shoto-rising', projectileSkillId: 'shoto-wave', rushSkillId: 'shoto-hurricane', superSkillId: 'shoto-super' }
      },
      skills: makeBaseSkills('shoto', {
        lpStartup: 4, lpRecovery: 8, lpDmg: 40,
        hpStartup: 8, hpRecovery: 16, hpDmg: 85,
        lkStartup: 5, lkRecovery: 9, lkDmg: 42,
        hkStartup: 10, hkRecovery: 20, hkDmg: 95, hkKnockdown: false,
        throwDmg: 110, zDepth: 28, color: '#58b7ff',
        extras: [
          {
            id: 'shoto-wave', name: 'Energy Wave', category: 'special',
            input: { motion: '236', buttons: ['P'], priority: 50 },
            meterGain: { use: 6, hit: 12, block: 4 },
            animation: 'sp-projectile',
            frameData: { startup: 13, active: 4, recovery: 24 },
            hit: { level: 'mid', damage: 80, chipDamage: 12, hitstun: 18, blockstun: 14, hitstop: 7, knockback: { vx: 230, vy: 0 }, zDepth: 30 },
            projectile: { speed: 500, radius: 24, spawnOffset: { x: 56, y: -92 }, ttlFrames: 95, hits: 1, color: '#58b7ff', style: 'energy-orb' },
            cancelInto: ['super'],
            fx: { type: 'fire-burst', color: '#58b7ff' }
          },
          {
            id: 'shoto-rising', name: 'Flame Upper', category: 'special',
            input: { motion: '623', buttons: ['P'], priority: 60 },
            meterGain: { use: 8, hit: 14, block: 5 },
            animation: 'sp-anti-air',
            frameData: { startup: 5, active: 9, recovery: 28, invulnFrames: [1, 8] },
            movement: { onFrame: 5, vx: 135, vy: 660 },
            hit: { level: 'mid', damage: 115, chipDamage: 14, hitstun: 24, blockstun: 16, hitstop: 9, knockback: { vx: 210, vy: 460 }, knockdown: true, zDepth: 34, hitbox: { x: 16, y: -172, w: 78, h: 142 } },
            cancelInto: ['super'],
            fx: { type: 'uppercut-flame', color: '#ff6a2b' }
          },
          {
            id: 'shoto-hurricane', name: 'Cyclone Kick', category: 'special',
            input: { motion: '214', buttons: ['K'], priority: 52 },
            meterGain: { use: 7, hit: 10, block: 4 },
            animation: 'sp-rush',
            frameData: { startup: 8, active: 16, recovery: 20 },
            movement: { onFrame: 8, vx: 360, vy: 90 },
            multiHit: { count: 2, interval: 7 },
            hit: { level: 'mid', damage: 52, chipDamage: 8, hitstun: 18, blockstun: 13, hitstop: 6, knockback: { vx: 190, vy: 120 }, zDepth: 32, hitbox: { x: 8, y: -112, w: 92, h: 66 } },
            cancelInto: ['super'],
            fx: { type: 'dash-afterimage', color: '#58b7ff' }
          },
          {
            id: 'shoto-super', name: 'Vacuum Beam', category: 'super',
            input: { motion: '236236', buttons: ['P'], priority: 90 },
            meterCost: 100,
            animation: 'super-art',
            frameData: { startup: 8, active: 10, recovery: 30, invulnFrames: [1, 12] },
            hit: { level: 'mid', damage: 56, chipDamage: 9, hitstun: 28, blockstun: 20, hitstop: 9, knockback: { vx: 280, vy: 220 }, knockdown: true, zDepth: 42 },
            projectile: { speed: 680, radius: 40, spawnOffset: { x: 64, y: -96 }, ttlFrames: 105, hits: 5, hitCooldown: 6, color: '#38b6ff', style: 'beam' },
            fx: { type: 'super-flash', color: '#38b6ff' }
          }
        ]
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
        maxHp: 920, maxMeter: 100, meterStocks: 3,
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
        aiStyle: { preferRange: 'close', antiAirSkillId: 'rush-claw-up', projectileSkillId: 'rush-flurry', rushSkillId: 'rush-blink', superSkillId: 'rush-super' }
      },
      skills: makeBaseSkills('rush', {
        lpStartup: 3, lpRecovery: 6, lpDmg: 34, lpCancels: ['normal', 'special', 'super'],
        hpStartup: 6, hpRecovery: 13, hpDmg: 72,
        lkStartup: 4, lkRecovery: 7, lkDmg: 36, lkCancels: ['normal', 'special', 'super'],
        hkStartup: 8, hkRecovery: 16, hkDmg: 82, hkKnockdown: false,
        throwDmg: 95, zDepth: 26, color: '#39d9a9',
        extras: [
          {
            id: 'rush-flurry', name: 'Gale Claw Thrust', category: 'special',
            input: { motion: '236', buttons: ['P'], priority: 52 },
            meterGain: { use: 6, hit: 8, block: 3 },
            animation: 'sp-rush',
            frameData: { startup: 6, active: 15, recovery: 16 },
            movement: { onFrame: 6, vx: 400, vy: 0 },
            multiHit: { count: 3, interval: 5 },
            hit: { level: 'mid', damage: 34, chipDamage: 5, hitstun: 18, blockstun: 11, hitstop: 5, knockback: { vx: 150, vy: 0 }, zDepth: 28, hitbox: { x: 22, y: -112, w: 86, h: 66 } },
            cancelInto: ['super'],
            fx: { type: 'slash', color: '#39d9a9' }
          },
          {
            id: 'rush-claw-up', name: 'Rising Cat Slash', category: 'special',
            input: { motion: '214', buttons: ['P'], priority: 60 },
            meterGain: { use: 7, hit: 13, block: 5 },
            animation: 'sp-anti-air',
            frameData: { startup: 4, active: 9, recovery: 23, invulnFrames: [1, 6] },
            movement: { onFrame: 4, vx: 165, vy: 690 },
            hit: { level: 'mid', damage: 98, chipDamage: 12, hitstun: 22, blockstun: 14, hitstop: 8, knockback: { vx: 190, vy: 430 }, knockdown: true, zDepth: 30, hitbox: { x: 14, y: -164, w: 76, h: 134 } },
            cancelInto: ['super'],
            fx: { type: 'uppercut-flame', color: '#2bd9a9' }
          },
          {
            id: 'rush-blink', name: 'Shadow Blink', category: 'special',
            input: { motion: '623', buttons: ['K'], priority: 55 },
            meterGain: { use: 6, hit: 11, block: 4 },
            animation: 'dash',
            frameData: { startup: 5, active: 10, recovery: 14, invulnFrames: [1, 5] },
            movement: { onFrame: 5, vx: 560, vy: 0 },
            hit: { level: 'low', damage: 64, chipDamage: 7, hitstun: 18, blockstun: 12, hitstop: 6, knockback: { vx: 170, vy: 0 }, zDepth: 28, hitbox: { x: 20, y: -64, w: 80, h: 52 } },
            cancelInto: ['super'],
            fx: { type: 'dash-afterimage', color: '#39d9a9' }
          },
          {
            id: 'rush-super', name: 'Phantom Flurry', category: 'super',
            input: { motion: '214214', buttons: ['P'], priority: 92 },
            meterCost: 100,
            animation: 'super-art',
            frameData: { startup: 6, active: 25, recovery: 22, invulnFrames: [1, 10] },
            movement: { onFrame: 6, vx: 520, vy: 0 },
            multiHit: { count: 5, interval: 5 },
            hit: { level: 'mid', damage: 52, chipDamage: 7, hitstun: 26, blockstun: 16, hitstop: 7, knockback: { vx: 210, vy: 120 }, knockdown: true, zDepth: 36, hitbox: { x: 18, y: -128, w: 108, h: 96 } },
            fx: { type: 'super-flash', color: '#39d9a9' }
          }
        ]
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
        maxHp: 1200, maxMeter: 100, meterStocks: 3,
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
        aiStyle: { preferRange: 'close', antiAirSkillId: 'heavy-quake', projectileSkillId: 'heavy-cannon', rushSkillId: 'heavy-command-grab', superSkillId: 'heavy-super' }
      },
      skills: makeBaseSkills('heavy', {
        lpStartup: 6, lpRecovery: 10, lpDmg: 52,
        hpStartup: 12, hpRecovery: 22, hpDmg: 118,
        lkStartup: 7, lkRecovery: 12, lkDmg: 56,
        hkStartup: 14, hkRecovery: 26, hkDmg: 132, hkKnockdown: true,
        throwDmg: 160, zDepth: 38, color: '#ff8a3d',
        extras: [
          {
            id: 'heavy-cannon', name: 'Charged Cannon', category: 'special',
            input: { motion: '[4]6', buttons: ['P'], chargeFrames: 30, priority: 55 },
            meterGain: { use: 9, hit: 15, block: 6 },
            animation: 'sp-projectile',
            frameData: { startup: 12, active: 6, recovery: 24 },
            hit: { level: 'mid', damage: 135, chipDamage: 20, hitstun: 24, blockstun: 16, hitstop: 12, knockback: { vx: 330, vy: 220 }, knockdown: true, zDepth: 42 },
            projectile: { speed: 460, radius: 38, spawnOffset: { x: 64, y: -100 }, ttlFrames: 110, hits: 2, hitCooldown: 10, color: '#ff8a3d', style: 'fire-wave' },
            cancelInto: ['super'],
            fx: { type: 'fire-burst', color: '#ff8a3d' }
          },
          {
            id: 'heavy-quake', name: 'Armor Quake', category: 'special',
            input: { motion: '22', buttons: ['P'], priority: 58 },
            meterGain: { use: 10, hit: 16, block: 6 },
            animation: 'atk-hp',
            frameData: { startup: 13, active: 6, recovery: 28, armorFrames: [1, 15] },
            hit: { level: 'low', damage: 140, chipDamage: 18, hitstun: 26, blockstun: 16, hitstop: 13, knockback: { vx: 260, vy: 360 }, knockdown: true, zDepth: 48, hitbox: { x: -30, y: -96, w: 162, h: 96 } },
            cancelInto: ['super'],
            fx: { type: 'impact', color: '#ff6a1a' }
          },
          {
            id: 'heavy-command-grab', name: 'Titan Suplex', category: 'throw',
            input: { motion: '41236', buttons: ['P'], priority: 62 },
            meterGain: { use: 10, hit: 18, block: 0 },
            animation: 'throw-exec',
            frameData: { startup: 6, active: 4, recovery: 24, armorFrames: [1, 6] },
            hit: { level: 'throw', damage: 185, chipDamage: 0, hitstun: 28, blockstun: 0, hitstop: 13, knockback: { vx: 340, vy: 380 }, knockdown: true, zDepth: 42, hitbox: { x: 10, y: -136, w: 86, h: 120 } },
            fx: { type: 'impact', color: '#ffb74d' }
          },
          {
            id: 'heavy-super', name: 'Doomsday Hammer', category: 'super',
            input: { motion: '632146', buttons: ['P'], priority: 95 },
            meterCost: 100,
            animation: 'super-art',
            frameData: { startup: 10, active: 10, recovery: 34, invulnFrames: [1, 12], armorFrames: [1, 18] },
            hit: { level: 'mid', damage: 310, chipDamage: 42, hitstun: 34, blockstun: 22, hitstop: 16, knockback: { vx: 430, vy: 380 }, knockdown: true, zDepth: 50, hitbox: { x: 18, y: -172, w: 134, h: 146 } },
            fx: { type: 'super-flash', color: '#ff5c1a' }
          }
        ]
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

  function isSafeObjectKey(key) {
    return typeof key === 'string' && key.length > 0 && key !== '__proto__' && key !== 'constructor' && key !== 'prototype';
  }

  function sanitizeTrimmedString(raw, maxLen) {
    if (typeof raw !== 'string') return '';
    var s = raw.trim();
    if (!s) return '';
    return maxLen && s.length > maxLen ? s.slice(0, maxLen) : s;
  }

  function sanitizeStringList(raw, maxItems, maxLen) {
    if (!Array.isArray(raw)) return [];
    var out = [];
    var seen = Object.create(null);
    for (var i = 0; i < raw.length && out.length < maxItems; i++) {
      var item = sanitizeTrimmedString(raw[i], maxLen);
      if (!item || !isSafeObjectKey(item) || seen[item]) continue;
      seen[item] = true;
      out.push(item);
    }
    return out;
  }

  // 将 manifest.locomotion 深度清洗为稳定结构，缺失或非对象时返回 null，
  // 严格过滤危险键以防原型污染。
  function normalizeLocomotion(raw) {
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
    var supportedModes = sanitizeStringList(raw.supportedModes, 32, 64);
    var defaultMode = sanitizeTrimmedString(raw.defaultMode, 64);
    if (!isSafeObjectKey(defaultMode)) defaultMode = '';
    if (!defaultMode && supportedModes.length > 0) defaultMode = supportedModes[0];

    var facingPolicies = {};
    if (raw.facingPolicies && typeof raw.facingPolicies === 'object' && !Array.isArray(raw.facingPolicies)) {
      var fpKeys = Object.keys(raw.facingPolicies);
      for (var i = 0; i < fpKeys.length; i++) {
        var k = sanitizeTrimmedString(fpKeys[i], 64);
        if (!isSafeObjectKey(k)) continue;
        var val = sanitizeTrimmedString(raw.facingPolicies[fpKeys[i]], 64);
        if (!val) continue;
        facingPolicies[k] = val;
      }
    }

    var rawMirror = raw.symmetricMirror && typeof raw.symmetricMirror === 'object' && !Array.isArray(raw.symmetricMirror)
      ? raw.symmetricMirror
      : null;
    var symmetricMirror = {
      horizontalMirrorRightToLeft: rawMirror && typeof rawMirror.horizontalMirrorRightToLeft === 'boolean'
        ? rawMirror.horizontalMirrorRightToLeft
        : true,
      leftNativeAnimations: rawMirror ? sanitizeStringList(rawMirror.leftNativeAnimations, 64, 64) : []
    };

    var projectileStyle = null;
    if (raw.projectileStyle && typeof raw.projectileStyle === 'object' && !Array.isArray(raw.projectileStyle)) {
      var color = sanitizeTrimmedString(raw.projectileStyle.color, 64);
      var accentColor = sanitizeTrimmedString(raw.projectileStyle.accentColor, 64);
      var shape = sanitizeTrimmedString(raw.projectileStyle.shape, 64);
      if (color || accentColor || shape) {
        projectileStyle = {
          color: color,
          accentColor: accentColor,
          shape: shape
        };
      }
    }

    return {
      supportedModes: supportedModes,
      defaultMode: defaultMode,
      facingPolicies: facingPolicies,
      symmetricMirror: symmetricMirror,
      projectileStyle: projectileStyle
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
      locomotion: normalizeLocomotion(manifest.locomotion),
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
    if (Object.prototype.hasOwnProperty.call(anims, name) && anims[name]) return name;

    // Check trigger map aliases first
    var triggers = (profile && profile.triggers) || {};
    var trig = Object.prototype.hasOwnProperty.call(triggers, name) ? triggers[name] : undefined;
    if (typeof trig === 'string' && Object.prototype.hasOwnProperty.call(anims, trig) && anims[trig]) return trig;
    if (Array.isArray(trig)) {
      for (var t = 0; t < trig.length; t++) {
        if (Object.prototype.hasOwnProperty.call(anims, trig[t]) && anims[trig[t]]) return trig[t];
      }
    }

    // Fallback chain walk
    var chain = Object.prototype.hasOwnProperty.call(ANIMATION_FALLBACK_CHAINS, name) ? ANIMATION_FALLBACK_CHAINS[name] : null;
    if (chain) {
      for (var i = 0; i < chain.length; i++) {
        if (Object.prototype.hasOwnProperty.call(anims, chain[i]) && anims[chain[i]]) return chain[i];
      }
    }
    var defName = (profile && profile.defaultAnimation) || 'idle';
    if (Object.prototype.hasOwnProperty.call(anims, defName) && anims[defName]) return defName;
    if (Object.prototype.hasOwnProperty.call(anims, 'idle') && anims.idle) return 'idle';
    var keys = Object.keys(anims);
    return keys.length > 0 ? keys[0] : 'idle';
  }

  function resolveSheetFileName(profile, sheetKey) {
    if (!profile || typeof profile !== 'object') return '';
    var sheets = profile.sheets || (profile.sprite && profile.sprite.sheets) || {};
    var key = sheetKey || profile.defaultSheet || (profile.sprite && profile.sprite.defaultSheet) || '';
    if (key && sheets[key]) {
      return String(sheets[key].fileName || sheets[key].path || '');
    }
    var keys = Object.keys(sheets);
    if (keys.length > 0 && sheets[keys[0]]) {
      return String(sheets[keys[0]].fileName || sheets[keys[0]].path || '');
    }
    return '';
  }

  function getAnimationSpec(profile, animName) {
    var sprite = (profile && profile.sprite) || {};
    var anims = (profile && profile.animations) || sprite.animations || {};
    var rawStr = (animName !== undefined && animName !== null) ? String(animName).trim() : '';
    var requestedName = rawStr || (profile && profile.defaultAnimation) || 'idle';
    var hasDirect = Object.prototype.hasOwnProperty.call(anims, requestedName) && !!anims[requestedName];
    var isFallback = !hasDirect;
    var resolvedName = resolveAnimationNameWithFallback(profile, requestedName);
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
      requestedName: requestedName,
      isFallback: isFallback,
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
   * Lists every animation track defined in profile.animations in order,
   * enriched with resolved sheet fileName, timing totals, and optional metadata.
   */
  function listAnimations(profile) {
    if (!profile || typeof profile !== 'object') return [];
    var sprite = profile.sprite || {};
    var anims = profile.animations || sprite.animations || {};
    var keys = Object.keys(anims);
    var out = [];
    for (var i = 0; i < keys.length; i++) {
      var name = keys[i];
      var raw = anims[name];
      if (!raw || typeof raw !== 'object') continue;
      var spec = getAnimationSpec(profile, name);
      out.push({
        name: name,
        sheet: spec.sheet,
        fileName: resolveSheetFileName(profile, spec.sheet),
        row: spec.row,
        col: spec.col,
        frames: spec.frames,
        fps: spec.fps,
        totalMs: spec.totalMs,
        loop: spec.loop,
        next: spec.next,
        frameWidth: spec.frameWidth,
        frameHeight: spec.frameHeight,
        label: typeof raw.label === 'string' ? raw.label : '',
        tags: Array.isArray(raw.tags) ? raw.tags.slice() : []
      });
    }
    return out;
  }

  function isPositiveFinite(v) {
    return typeof v === 'number' && isFinite(v) && v > 0;
  }

  function isPlainObject(v) {
    return !!v && typeof v === 'object' && !Array.isArray(v);
  }

  function mergeDeep(target, patch) {
    if (!isPlainObject(patch)) return deepClone(patch);
    var out = isPlainObject(target) ? deepClone(target) : {};
    var keys = Object.keys(patch);
    for (var i = 0; i < keys.length; i++) {
      var k = keys[i];
      var pv = patch[k];
      if (pv === undefined) continue;
      if (isPlainObject(pv) && isPlainObject(out[k])) {
        out[k] = mergeDeep(out[k], pv);
      } else {
        out[k] = deepClone(pv);
      }
    }
    return out;
  }

  function sanitizeFrameWindow(pair) {
    if (!Array.isArray(pair) || pair.length < 2) return undefined;
    var s = Math.floor(typeof pair[0] === 'number' && isFinite(pair[0]) ? pair[0] : 0);
    var e = Math.floor(typeof pair[1] === 'number' && isFinite(pair[1]) ? pair[1] : 0);
    if (s <= 0 || e < s) return undefined;
    return [s, e];
  }

  function sanitizeSkill(skill, fallbackSkill) {
    var out = isPlainObject(skill) ? deepClone(skill) : {};
    var fb = isPlainObject(fallbackSkill) ? fallbackSkill : {};
    var fbFd = isPlainObject(fb.frameData) ? fb.frameData : {};
    var fd = isPlainObject(out.frameData) ? out.frameData : {};

    var startup = (typeof fd.startup === 'number' && isFinite(fd.startup) && fd.startup >= 0)
      ? Math.floor(fd.startup)
      : ((typeof fbFd.startup === 'number' && isFinite(fbFd.startup) && fbFd.startup >= 0) ? Math.floor(fbFd.startup) : 6);
    var active = (typeof fd.active === 'number' && isFinite(fd.active) && fd.active >= 0)
      ? Math.floor(fd.active)
      : ((typeof fbFd.active === 'number' && isFinite(fbFd.active) && fbFd.active >= 0) ? Math.floor(fbFd.active) : 4);
    var recovery = (typeof fd.recovery === 'number' && isFinite(fd.recovery) && fd.recovery >= 0)
      ? Math.floor(fd.recovery)
      : ((typeof fbFd.recovery === 'number' && isFinite(fbFd.recovery) && fbFd.recovery >= 0) ? Math.floor(fbFd.recovery) : 12);

    if (startup + active + recovery < 1) {
      active = 1;
    }

    var cleanFd = deepClone(fd);
    cleanFd.startup = startup;
    cleanFd.active = active;
    cleanFd.recovery = recovery;
    if (fd.invulnFrames !== undefined) {
      var inv = sanitizeFrameWindow(fd.invulnFrames);
      if (inv) cleanFd.invulnFrames = inv;
      else delete cleanFd.invulnFrames;
    }
    if (fd.armorFrames !== undefined) {
      var arm = sanitizeFrameWindow(fd.armorFrames);
      if (arm) cleanFd.armorFrames = arm;
      else delete cleanFd.armorFrames;
    }
    out.frameData = cleanFd;

    if (isPlainObject(out.hit)) {
      var fbHit = isPlainObject(fb.hit) ? fb.hit : {};
      if (out.hit.hitbox !== undefined) {
        var fbHb = isPlainObject(fbHit.hitbox) ? fbHit.hitbox : { x: 20, y: -110, w: 60, h: 40 };
        if (isPlainObject(out.hit.hitbox)) {
          var hb = out.hit.hitbox;
          out.hit.hitbox = {
            x: (typeof hb.x === 'number' && isFinite(hb.x)) ? hb.x : fbHb.x,
            y: (typeof hb.y === 'number' && isFinite(hb.y)) ? hb.y : fbHb.y,
            w: isPositiveFinite(hb.w) ? hb.w : (isPositiveFinite(fbHb.w) ? fbHb.w : 1),
            h: isPositiveFinite(hb.h) ? hb.h : (isPositiveFinite(fbHb.h) ? fbHb.h : 1)
          };
        } else {
          out.hit.hitbox = deepClone(fbHb);
        }
      }
      if (out.hit.damage !== undefined && !(typeof out.hit.damage === 'number' && isFinite(out.hit.damage) && out.hit.damage >= 0)) {
        out.hit.damage = (typeof fbHit.damage === 'number' && isFinite(fbHit.damage) && fbHit.damage >= 0) ? fbHit.damage : 0;
      }
      if (out.hit.chipDamage !== undefined && !(typeof out.hit.chipDamage === 'number' && isFinite(out.hit.chipDamage) && out.hit.chipDamage >= 0)) {
        out.hit.chipDamage = (typeof fbHit.chipDamage === 'number' && isFinite(fbHit.chipDamage) && fbHit.chipDamage >= 0) ? fbHit.chipDamage : 0;
      }
      if (out.hit.hitstun !== undefined && !(typeof out.hit.hitstun === 'number' && isFinite(out.hit.hitstun) && out.hit.hitstun >= 0)) {
        out.hit.hitstun = (typeof fbHit.hitstun === 'number' && isFinite(fbHit.hitstun) && fbHit.hitstun >= 0) ? fbHit.hitstun : 12;
      }
      if (out.hit.blockstun !== undefined && !(typeof out.hit.blockstun === 'number' && isFinite(out.hit.blockstun) && out.hit.blockstun >= 0)) {
        out.hit.blockstun = (typeof fbHit.blockstun === 'number' && isFinite(fbHit.blockstun) && fbHit.blockstun >= 0) ? fbHit.blockstun : 10;
      }
      if (out.hit.hitstop !== undefined && !(typeof out.hit.hitstop === 'number' && isFinite(out.hit.hitstop) && out.hit.hitstop >= 0)) {
        out.hit.hitstop = (typeof fbHit.hitstop === 'number' && isFinite(fbHit.hitstop) && fbHit.hitstop >= 0) ? fbHit.hitstop : 6;
      }
    }

    if (isPlainObject(out.projectile)) {
      var fbProj = isPlainObject(fb.projectile) ? fb.projectile : {};
      if (out.projectile.radius !== undefined && !isPositiveFinite(out.projectile.radius)) {
        out.projectile.radius = isPositiveFinite(fbProj.radius) ? fbProj.radius : 20;
      }
      if (out.projectile.speed !== undefined && !isPositiveFinite(out.projectile.speed)) {
        out.projectile.speed = isPositiveFinite(fbProj.speed) ? fbProj.speed : 480;
      }
    }

    return out;
  }

  /**
   * Returns a deep-cloned, normalized CharacterProfile with in-memory edits applied.
   * Never mutates baseProfile. Validates positive finite box dimensions and non-negative
   * integer frameData segments with startup + active + recovery >= 1.
   */
  function applyProfileEdits(baseProfile, edits) {
    var base = isPlainObject(baseProfile) ? deepClone(baseProfile) : resolveCharacterProfile({}, {});
    var archKey = normalizeArchetypeKey(base.combat && base.combat.archetype);
    var arch = DEFAULT_ARCHETYPES[archKey];

    if (!isPlainObject(base.combat)) base.combat = deepClone(arch.combat);
    if (!Array.isArray(base.skills)) base.skills = deepClone(arch.skills);
    if (!isPlainObject(base.stats)) base.stats = deepClone(arch.stats);

    var patch = isPlainObject(edits) ? edits : {};
    var prevCombat = deepClone(base.combat);

    if (isPlainObject(patch.combat)) {
      var pc = patch.combat;
      if (pc.pushbox !== undefined) {
        base.combat.pushbox = normalizePushbox(pc.pushbox, normalizePushbox(prevCombat.pushbox, arch.combat.pushbox));
      }
      if (pc.hurtboxStand !== undefined) {
        base.combat.hurtboxStand = normalizeBox(pc.hurtboxStand, normalizeBox(prevCombat.hurtboxStand, arch.combat.hurtboxStand));
      }
      if (pc.hurtboxCrouch !== undefined) {
        base.combat.hurtboxCrouch = normalizeBox(pc.hurtboxCrouch, normalizeBox(prevCombat.hurtboxCrouch, arch.combat.hurtboxCrouch));
      }
      if (pc.hurtboxAir !== undefined) {
        base.combat.hurtboxAir = normalizeBox(pc.hurtboxAir, normalizeBox(prevCombat.hurtboxAir, arch.combat.hurtboxAir));
      }
      if (pc.zDepthDefault !== undefined) {
        base.combat.zDepthDefault = clampNumber(pc.zDepthDefault, 8, 120, clampNumber(prevCombat.zDepthDefault, 8, 120, arch.combat.zDepthDefault));
      }
      if (pc.buttonLayout !== undefined) {
        base.combat.buttonLayout = pc.buttonLayout === '6btn' ? '6btn' : '4btn';
      }
      if (isPlainObject(pc.aiStyle)) {
        base.combat.aiStyle = mergeDeep(base.combat.aiStyle, pc.aiStyle);
      }
    }

    // Ensure baseline combat boxes remain valid positive finite numbers
    base.combat.pushbox = normalizePushbox(base.combat.pushbox, arch.combat.pushbox);
    base.combat.hurtboxStand = normalizeBox(base.combat.hurtboxStand, arch.combat.hurtboxStand);
    base.combat.hurtboxCrouch = normalizeBox(base.combat.hurtboxCrouch, arch.combat.hurtboxCrouch);
    base.combat.hurtboxAir = normalizeBox(base.combat.hurtboxAir, arch.combat.hurtboxAir);

    var indexById = {};
    var origById = {};
    for (var i = 0; i < base.skills.length; i++) {
      var sk = base.skills[i];
      if (sk && sk.id) {
        indexById[sk.id] = i;
        origById[sk.id] = deepClone(sk);
      }
    }

    if (isPlainObject(patch.skillsById)) {
      var sKeys = Object.keys(patch.skillsById);
      for (var s = 0; s < sKeys.length; s++) {
        var sid = sKeys[s];
        var sPatch = patch.skillsById[sid];
        if (!isPlainObject(sPatch)) continue;
        if (indexById[sid] !== undefined) {
          var mergedSkill = mergeDeep(base.skills[indexById[sid]], sPatch);
          if (!mergedSkill.id) mergedSkill.id = sid;
          base.skills[indexById[sid]] = sanitizeSkill(mergedSkill, origById[sid]);
        } else {
          var created = deepClone(sPatch);
          created.id = created.id || sid;
          base.skills.push(sanitizeSkill(created, null));
          indexById[sid] = base.skills.length - 1;
        }
      }
    }

    for (var k = 0; k < base.skills.length; k++) {
      if (isPlainObject(base.skills[k])) {
        base.skills[k] = sanitizeSkill(base.skills[k], origById[base.skills[k].id] || null);
      }
    }

    return base;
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
        requestedAnimation: spec.requestedName,
        resolvedAnimation: spec.name,
        isFallback: !!spec.isFallback,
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
          requestedAnimation: spec.requestedName,
          resolvedAnimation: spec.name,
          isFallback: !!spec.isFallback,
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
    resolveSheetFileName: resolveSheetFileName,
    getAnimationSpec: getAnimationSpec,
    listAnimations: listAnimations,
    applyProfileEdits: applyProfileEdits,
    createSpriteClock: createSpriteClock,
    createAssetLoader: createAssetLoader
  };
});
