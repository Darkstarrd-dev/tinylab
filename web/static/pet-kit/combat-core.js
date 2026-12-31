// ===================== pet-kit / combat-core.js =====================
// Zero-dependency 60Hz deterministic arcade fighting core featuring:
//   - ActorWorld side2d physics & pushbox anti-overlap
//   - Pushbox / Hurtbox / Hitbox (with reserved zDepth for 2.5D beat-em-up)
//   - High / Mid / Low blocking, throws & throw teching, armor & invuln frames
//   - Hitstop, super flash freeze, combo scaling, cancel chains
//   - Multi-hit moves, projectiles & projectile clashing
//   - Versus round timer / KO / match progression & Training auto-refill
//
// Decoupling rule: zero host globals, zero hardcoded endpoints, zero storage.
(function (root, factory) {
  var isCJS = typeof module === 'object' && module.exports && typeof require === 'function';
  var deps = {
    InputCore: (root && root.PetKit && root.PetKit.InputCore) || (isCJS ? require('./input-core.js') : null),
    ActorWorld: (root && root.PetKit && root.PetKit.ActorWorld) || (isCJS ? require('./actor-world.js') : null),
    Runtime: (root && root.PetKit && root.PetKit.Runtime) || (isCJS ? require('./pet-runtime.js') : null)
  };
  var api = factory(deps);
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  }
  if (root) {
    root.PetKit = root.PetKit || {};
    root.PetKit.CombatCore = api;
  }
})(typeof window !== 'undefined' ? window : (typeof globalThis !== 'undefined' ? globalThis : this), function (deps) {
  'use strict';

  var FIXED_DT = 1 / 60;
  var DEFAULT_STAGE_WIDTH = 1280;
  var DEFAULT_ROUND_TIME_SEC = 99;
  var DEFAULT_ROUNDS_TO_WIN = 2;
  var DEFAULT_SUPER_FLASH_FRAMES = 22;
  var DEFAULT_DASH_F_FRAMES = 16;
  var DEFAULT_DASH_B_FRAMES = 12;
  var DEFAULT_DASH_B_INVULN = 5;
  var DEFAULT_KNOCKDOWN_FRAMES = 42;
  var DEFAULT_WAKEUP_FRAMES = 14;
  var DEFAULT_WAKEUP_INVULN = 10;
  var DEFAULT_ROUND_END_FRAMES = 90;
  var DEFAULT_TRAINING_REFILL_FRAMES = 90;
  var DEFAULT_HIT_GRAVITY_FACTOR = 0.85;
  var DEFAULT_THROW_RANGE_BONUS = 20;
  var DEFAULT_Z_DEPTH = 28;
  var MAX_FRAME_EVENTS = 64;

  function num(v, fallback) {
    return (typeof v === 'number' && isFinite(v)) ? v : fallback;
  }

  function clamp(v, min, max) {
    if (v < min) return min;
    if (v > max) return max;
    return v;
  }

  function createMulberry32(seed) {
    var a = (Number(seed) || 1337) >>> 0;
    return function () {
      a = (a + 0x6D2B79F5) >>> 0;
      var t = Math.imul(a ^ (a >>> 15), 1 | a);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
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

  /**
   * Converts a local bottom-center box ({ x, y, w, h }, y upward-negative)
   * into world AABB ({ left, right, bottom, top, z, zDepth }) with y upward-positive.
   */
  function worldBoxFromLocal(entity, box, zDepth) {
    if (!entity || !box) return null;
    var facing = entity.facing === -1 ? -1 : 1;
    var x = num(entity.x, 0);
    var y = num(entity.y, 0);
    var z = num(entity.z, 0);
    var bx = num(box.x, 0);
    var by = num(box.y, 0);
    var bw = Math.max(0, num(box.w, 0));
    var bh = Math.max(0, num(box.h, 0));
    var left = facing === 1 ? (x + bx) : (x - bx - bw);
    var right = facing === 1 ? (x + bx + bw) : (x - bx);
    var bottom = y + (-by - bh);
    var top = y + (-by);
    return {
      left: left,
      right: right,
      bottom: bottom,
      top: top,
      z: z,
      zDepth: num(zDepth, DEFAULT_Z_DEPTH)
    };
  }

  function boxesOverlap(a, b, checkZ, defenderZHalf, strictZ) {
    if (!a || !b) return false;
    if (a.right <= b.left || b.right <= a.left) return false;
    if (a.top <= b.bottom || b.top <= a.bottom) return false;
    if (checkZ) {
      var dz = Math.abs(num(a.z, 0) - num(b.z, 0));
      var maxZ = Math.max(0, num(a.zDepth, DEFAULT_Z_DEPTH)) + (strictZ ? 0 : Math.max(0, num(defenderZHalf, 0)));
      if (dz > maxZ) return false;
    }
    return true;
  }

  function circleIntersectsBox(cx, cy, r, box, z, zDepth, defenderZHalf, checkZ, strictZ) {
    if (!box) return false;
    if (checkZ) {
      var dz = Math.abs(num(z, 0) - num(box.z, 0));
      var maxZ = Math.max(0, num(zDepth, DEFAULT_Z_DEPTH)) + (strictZ ? 0 : Math.max(0, num(defenderZHalf, 0)));
      if (dz > maxZ) {
        return false;
      }
    }
    var closestX = clamp(cx, box.left, box.right);
    var closestY = clamp(cy, box.bottom, box.top);
    var dx = cx - closestX;
    var dy = cy - closestY;
    return (dx * dx + dy * dy) <= r * r;
  }

  function getActiveHurtboxLocal(fighter) {
    var combat = (fighter && fighter.combat) || {};
    var grounded = fighter.actor ? fighter.actor.grounded : (fighter.grounded !== false);
    if (!grounded) {
      return combat.hurtboxAir || { x: -34, y: -130, w: 68, h: 108 };
    }
    if (fighter.state === 'crouch' || (fighter.state === 'blockstun' && fighter.crouching) || (fighter.move && fighter.move.crouchOnly)) {
      return combat.hurtboxCrouch || { x: -36, y: -96, w: 72, h: 96 };
    }
    return combat.hurtboxStand || { x: -34, y: -144, w: 68, h: 144 };
  }

  function getFrameRange(pair) {
    if (!Array.isArray(pair) || pair.length < 2) return null;
    var s = Math.floor(num(pair[0], 0));
    var e = Math.floor(num(pair[1], 0));
    if (s <= 0 || e < s) return null;
    return [s, e];
  }

  function inRange(frame, range) {
    return !!range && frame >= range[0] && frame <= range[1];
  }

  function getMoveTiming(skill) {
    var fd = (skill && skill.frameData) || {};
    var startup = Math.max(1, Math.floor(num(fd.startup, 6)));
    var active = Math.max(1, Math.floor(num(fd.active, 4)));
    var recovery = Math.max(1, Math.floor(num(fd.recovery, 12)));
    return {
      startup: startup,
      active: active,
      recovery: recovery,
      total: startup + active + recovery,
      invuln: getFrameRange(fd.invulnFrames),
      armor: getFrameRange(fd.armorFrames)
    };
  }

  function canSkillCancelInto(currentSkill, candidateSkill) {
    if (!currentSkill || !candidateSkill) return false;
    var cancels = currentSkill.cancelInto;
    if (!Array.isArray(cancels) || cancels.length === 0) return false;
    for (var i = 0; i < cancels.length; i++) {
      var rule = cancels[i];
      if (rule === candidateSkill.id || rule === candidateSkill.category) {
        return true;
      }
    }
    return false;
  }

  /**
   * Pure reusable attack hit/block/armor resolution function.
   * Shared by 2D fighter matches and Phase 5 2.5D beat-em-up / ARPG / Puzzle games.
   */
  function resolveAttackHit(attacker, defender, skillSpec, opts) {
    opts = opts || {};
    var hit = (skillSpec && skillSpec.hit) || {};
    var level = hit.level || 'mid';
    var category = (skillSpec && skillSpec.category) || 'normal';
    var meterGain = (skillSpec && skillSpec.meterGain) || {};
    var atkZ = num(opts.attackerZ, attacker && attacker.actor ? attacker.actor.z : (attacker ? num(attacker.z, 0) : 0));
    var defZ = num(opts.defenderZ, defender && defender.actor ? defender.actor.z : (defender ? num(defender.z, 0) : 0));
    var zDepth = num(hit.zDepth, attacker && attacker.combat ? num(attacker.combat.zDepthDefault, DEFAULT_Z_DEPTH) : DEFAULT_Z_DEPTH);

    if (opts.checkZ) {
      var defZHalf = opts.strictZDepth ? 0 : (defender && defender.actor ? num(defender.actor.zHalf, 0) : num(defender && defender.zHalf, 0));
      if (Math.abs(atkZ - defZ) > zDepth + defZHalf) {
        return { outcome: 'whiff', reason: 'z_depth', level: level, zDepth: zDepth };
      }
    }

    if (!defender || defender.state === 'ko' || defender.state === 'knockdown') {
      return { outcome: 'whiff', reason: 'down', level: level, zDepth: zDepth };
    }
    if ((defender.invulnFrames || 0) > 0) {
      return { outcome: 'whiff', reason: 'invuln', level: level, zDepth: zDepth };
    }

    var defGrounded = defender.actor ? defender.actor.grounded : (defender.grounded !== false);

    // 投技判定：不可抓空中/硬直/起身无敌帧，地面常态与防御态均必破
    if (level === 'throw') {
      if (!defGrounded || defender.state === 'hitstun' || defender.state === 'blockstun' || defender.state === 'wakeup') {
        return { outcome: 'whiff', reason: 'throw_immune', level: level, zDepth: zDepth };
      }
    }

    // 防御判定（仅地面可防御姿态且拉后方向）
    var canDefendState = defGrounded && (
      defender.state === 'idle' ||
      defender.state === 'walk_b' ||
      defender.state === 'crouch' ||
      defender.state === 'blockstun'
    );
    var relDir = opts.defenderRelDir !== undefined ? opts.defenderRelDir : num(defender.lastRelDir, 5);
    var holdingBack = (relDir === 4 || relDir === 1);
    var holdingDownBack = (relDir === 1);
    var holdingStandBack = (relDir === 4);

    var blocked = false;
    if (opts.allowBlock !== false && level !== 'throw' && canDefendState && holdingBack) {
      if (level === 'low') {
        blocked = holdingDownBack;
      } else if (level === 'high') {
        blocked = holdingStandBack;
      } else {
        blocked = true;
      }
    }

    var atkPower = attacker && attacker.stats ? num(attacker.stats.attackPower, 1) : 1;
    var defPower = defender && defender.stats ? num(defender.stats.defensePower, 1) : 1;
    var scale = atkPower / Math.max(0.5, defPower);
    var defWeight = defender && defender.stats ? Math.max(0.5, num(defender.stats.weight, 1)) : 1;

    var rawDmg = Math.max(0, num(hit.damage, 0));
    var kbRaw = hit.knockback || { vx: 160, vy: 0 };
    var hitstop = Math.max(0, Math.floor(num(hit.hitstop, 6)));

    if (blocked) {
      var rawChip = Math.max(0, Math.round(num(hit.chipDamage, 0) * scale));
      var curHp = Math.max(0, num(defender.hp, 0));
      var appliedChip = category === 'super' ? Math.min(curHp, rawChip) : Math.min(Math.max(0, curHp - 1), rawChip);
      return {
        outcome: 'block',
        level: level,
        zDepth: zDepth,
        damage: 0,
        chip: appliedChip,
        hitstun: 0,
        blockstun: Math.max(1, Math.floor(num(hit.blockstun, 12))),
        hitstop: Math.max(2, Math.floor(hitstop * 0.85)),
        knockback: { vx: Math.round(num(kbRaw.vx, 120) * 0.72 / defWeight), vy: 0 },
        knockdown: false,
        attackerMeterGain: Math.max(0, Math.round(num(meterGain.block, category === 'normal' ? 4 : 5))),
        defenderMeterGain: Math.max(0, Math.round(category === 'normal' ? 3 : 6)),
        comboScaling: 1,
        crouchBlock: holdingDownBack
      };
    }

    var comboCount = defender.state === 'hitstun' ? Math.max(0, Math.floor(num(defender.comboCount, 0))) : 0;
    var comboScaling = comboCount > 0 ? Math.max(0.35, 1 - comboCount * 0.08) : 1.0;
    var dmg = Math.max(1, Math.round(rawDmg * scale * comboScaling));

    // 霸体帧抗受击（不进硬直、不击倒、扣血）
    var hasArmor = false;
    if (level !== 'throw' && defender.state === 'attack' && defender.move && !defender.armorHitConsumed) {
      var defTiming = getMoveTiming(defender.move);
      if (inRange(defender.moveFrame, defTiming.armor)) {
        hasArmor = true;
      }
    }
    if (hasArmor) {
      return {
        outcome: 'armor',
        level: level,
        zDepth: zDepth,
        damage: dmg,
        chip: 0,
        hitstun: 0,
        blockstun: 0,
        hitstop: hitstop,
        knockback: { vx: 0, vy: 0 },
        knockdown: false,
        attackerMeterGain: Math.max(0, Math.round(num(meterGain.hit, 8))),
        defenderMeterGain: Math.max(0, Math.round(8)),
        comboScaling: comboScaling
      };
    }

    return {
      outcome: 'hit',
      level: level,
      zDepth: zDepth,
      damage: dmg,
      chip: 0,
      hitstun: Math.max(1, Math.floor(num(hit.hitstun, 16))),
      blockstun: 0,
      hitstop: hitstop,
      knockback: {
        vx: Math.round(num(kbRaw.vx, 180) / defWeight),
        vy: Math.round(num(kbRaw.vy, 0) / Math.max(0.75, defWeight * 0.85))
      },
      knockdown: !!hit.knockdown,
      attackerMeterGain: Math.max(0, Math.round(num(meterGain.hit, category === 'normal' ? 7 : 12))),
      defenderMeterGain: Math.max(0, Math.round(category === 'normal' ? 6 : 10)),
      comboScaling: comboScaling
    };
  }

  function resolveProfile(rawProfile, fallbackArchetype) {
    if (deps.Runtime && typeof deps.Runtime.resolveCharacterProfile === 'function') {
      if (rawProfile && rawProfile.combat && Array.isArray(rawProfile.skills) && rawProfile.skills.length > 0 && rawProfile.stats) {
        return rawProfile;
      }
      return deps.Runtime.resolveCharacterProfile(rawProfile || {}, { archetype: fallbackArchetype || 'shoto' });
    }
    // 极限兜底（理论不会触发，除非极简单独引入 combat-core.js）
    return rawProfile;
  }

  function resolveAnimForState(fighter) {
    switch (fighter.state) {
      case 'idle': return 'fight-idle';
      case 'walk_f': return 'walk-forward';
      case 'walk_b': return 'walk-back';
      case 'crouch': return 'crouch';
      case 'dash_f': return 'dash';
      case 'dash_b': return 'backdash';
      case 'jump': return (fighter.actor && fighter.actor.vy >= 0) ? 'jump-rise' : 'jump-fall';
      case 'attack': return (fighter.move && fighter.move.animation) || 'atk-lp';
      case 'blockstun': return fighter.crouching ? 'block-low' : 'block-high';
      case 'hitstun': return fighter.lastHitHeavy ? 'hit-heavy' : 'hit-light';
      case 'knockdown': return 'knockdown';
      case 'wakeup': return 'wakeup';
      case 'victory': return 'victory';
      case 'ko': return 'ko';
      default: return 'fight-idle';
    }
  }

  // ===================== 共享战斗管线（供 1v1 格斗与 2.5D 清版复用） =====================

  function addActorMeter(f, amount) {
    if (!amount || amount <= 0) return;
    f.meter = clamp(f.meter + amount, 0, f.maxMeter);
  }

  function stepDamageLag(f) {
    if (f.damageLagHp > f.hp) {
      f.damageLagHp = Math.max(f.hp, f.damageLagHp - Math.max(2, (f.damageLagHp - f.hp) * 0.08));
    } else {
      f.damageLagHp = f.hp;
    }
  }

  function createCombatActor(world, spec) {
    var profile = resolveProfile(spec.profile, spec.archetype || 'shoto');
    var pushbox = (profile.combat && profile.combat.pushbox) || { w: 56, h: 120 };
    var zHalfDefault = Math.max(12, num(spec.zHalf, num(profile.combat && profile.combat.zDepthDefault, DEFAULT_Z_DEPTH)));
    var facing = spec.facing === -1 ? -1 : 1;
    var actor = world.addActor({
      id: spec.id,
      x: num(spec.x, 0),
      y: num(spec.y, 0),
      z: num(spec.z, 0),
      halfW: Math.max(14, num(spec.halfW, pushbox.w / 2)),
      height: Math.max(48, num(spec.height, pushbox.h)),
      zHalf: zHalfDefault,
      facing: facing,
      grounded: num(spec.y, 0) <= 0,
      mass: Math.max(0.5, num(spec.mass, num(profile.stats && profile.stats.weight, 1)))
    });
    var minHp = num(spec.minHp, 1);
    var maxHp = Math.max(minHp, Math.round(num(spec.maxHp, num(profile.stats && profile.stats.maxHp, 1000))));
    var startHp = spec.hp !== undefined ? clamp(Math.round(num(spec.hp, maxHp)), 0, maxHp) : maxHp;
    var maxMeter = Math.max(50, Math.round(num(spec.maxMeter, num(profile.stats && profile.stats.maxMeter, 100))));
    var startMeter = spec.meter !== undefined ? clamp(num(spec.meter, 0), 0, maxMeter) : 0;
    return {
      slot: spec.slot || spec.id,
      id: String(spec.id),
      team: spec.team || 'player',
      role: spec.role || (spec.team === 'enemy' ? 'grunt' : 'hero'),
      name: spec.name || (profile.persona && profile.persona.defaultName) || profile.displayName || String(spec.id).toUpperCase(),
      archetype: (profile.combat && profile.combat.archetype) || spec.archetype || 'shoto',
      profile: profile,
      stats: profile.stats,
      combat: profile.combat,
      skills: Array.isArray(profile.skills) ? profile.skills : [],
      actor: actor,
      facing: facing,
      hp: startHp,
      maxHp: maxHp,
      damageLagHp: startHp,
      meter: startMeter,
      maxMeter: maxMeter,
      roundWins: 0,
      state: 'idle',
      stateFrame: 0,
      stateTimer: 0,
      move: null,
      moveFrame: 0,
      hasConnected: false,
      hitIds: {},
      hitTargetIds: new Set(),
      hitWindowIdx: 0,
      armorHitConsumed: false,
      invulnFrames: 0,
      crouching: false,
      lastRelDir: 5,
      lastRawDir: 5,
      comboCount: 0,
      comboDisplay: 0,
      comboDamage: 0,
      comboTimer: 0,
      flashFrames: 0,
      lastHitHeavy: false,
      lastSkillName: '',
      lastSkillFrame: -999,
      projectileSpawned: false,
      koTimer: 0,
      scoreValue: Math.max(0, Math.round(num(spec.scoreValue, spec.role === 'boss' ? 2000 : (spec.role === 'elite' ? 500 : 150)))),
      dropPickup: spec.dropPickup || null,
      visual: spec.visual || null,
      bossPhase: 1,
      enabled: spec.enabled !== false,
      inputBuffer: deps.InputCore.createInputBuffer({ capacity: 60, historyCapacity: 64 })
    };
  }

  function resetCombatActorState(f, x, y, z, facing, preserveMeter, fullMeter) {
    f.actor.x = x;
    f.actor.y = y;
    f.actor.z = z;
    f.actor.vx = 0;
    f.actor.vy = 0;
    f.actor.vz = 0;
    f.actor.grounded = y <= 0;
    f.actor.facing = facing;
    f.facing = facing;
    f.hp = f.maxHp;
    f.damageLagHp = f.maxHp;
    if (fullMeter) f.meter = f.maxMeter;
    else if (!preserveMeter) f.meter = 0;
    f.state = 'idle';
    f.stateFrame = 0;
    f.stateTimer = 0;
    f.move = null;
    f.moveFrame = 0;
    f.hasConnected = false;
    f.hitIds = {};
    if (f.hitTargetIds) f.hitTargetIds.clear();
    f.hitWindowIdx = 0;
    f.armorHitConsumed = false;
    f.invulnFrames = 0;
    f.crouching = false;
    f.comboCount = 0;
    f.comboDisplay = 0;
    f.comboDamage = 0;
    f.comboTimer = 0;
    f.flashFrames = 0;
    f.lastHitHeavy = false;
    f.projectileSpawned = false;
    f.koTimer = 0;
    f.bossPhase = 1;
    f.inputBuffer.clear();
  }

  function clearMoveHitSet(f) {
    f.hitIds = {};
    if (f.hitTargetIds) f.hitTargetIds.clear();
  }

  function recordMoveHitTarget(f, targetId) {
    f.hitIds[targetId] = true;
    if (f.hitTargetIds) f.hitTargetIds.add(targetId);
  }

  function hasMoveHitTarget(f, targetId) {
    return !!(f.hitIds[targetId] || (f.hitTargetIds && f.hitTargetIds.has(targetId)));
  }

  function applyStartSkill(f, skill, cancelled, ctx) {
    var cost = Math.max(0, num(ctx.meterCostOverride, num(skill.meterCost, 0)));
    f.meter = Math.max(0, f.meter - cost);
    var gainUse = skill.meterGain ? num(skill.meterGain.use, 0) : 0;
    if (cost === 0 && gainUse > 0) addActorMeter(f, gainUse);

    f.state = 'attack';
    f.stateFrame = 0;
    f.move = skill;
    f.moveFrame = 0;
    f.hasConnected = false;
    clearMoveHitSet(f);
    f.hitWindowIdx = 0;
    f.armorHitConsumed = false;
    f.projectileSpawned = false;
    f.lastSkillName = skill.name || skill.id;
    f.lastSkillFrame = ctx.frame;
    f.crouching = !!skill.crouchOnly && !ctx.disableCrouch;

    if (f.actor.grounded) {
      f.actor.vx = 0;
      if (ctx.zeroVz) f.actor.vz = 0;
    }
    if (typeof ctx.onAction === 'function') ctx.onAction();

    ctx.emit('skill_start', {
      slot: f.slot,
      actorId: f.id,
      team: f.team,
      skillId: skill.id,
      skillName: skill.name || skill.id,
      category: skill.category || 'normal',
      cancelled: !!cancelled,
      x: f.actor.x,
      y: f.actor.y,
      z: f.actor.z,
      facing: f.facing,
      color: (skill.fx && skill.fx.color) || '#ffffff',
      fxType: (skill.fx && skill.fx.type) || 'impact'
    });

    if (skill.category === 'super' && typeof ctx.onSuperFlash === 'function') {
      ctx.onSuperFlash(f, skill);
    }
  }

  function findQuickSpecialSkill(f) {
    var aiStyle = (f.combat && f.combat.aiStyle) || {};
    var preferId = aiStyle.projectileSkillId || aiStyle.rushSkillId || aiStyle.antiAirSkillId || '';
    if (preferId) {
      for (var i = 0; i < f.skills.length; i++) {
        if (f.skills[i] && f.skills[i].id === preferId) return f.skills[i];
      }
    }
    for (var j = 0; j < f.skills.length; j++) {
      if (f.skills[j] && f.skills[j].category === 'special') return f.skills[j];
    }
    for (var k = 0; k < f.skills.length; k++) {
      if (f.skills[k] && f.skills[k].category === 'super') return f.skills[k];
    }
    return null;
  }

  function tryTriggerActorSkill(f, opts) {
    var canCancel = !!opts.canCancel;
    var isBelt = !!opts.isBelt;
    var ctx = {
      frame: opts.frame,
      emit: opts.emit,
      onAction: opts.onAction,
      onSuperFlash: opts.onSuperFlash,
      disableCrouch: isBelt,
      zeroVz: isBelt
    };

    if (canCancel && f.state === 'attack' && f.move && f.hasConnected) {
      var cancelSkill = deps.InputCore.matchCommands(f.inputBuffer, f.skills, {
        meter: f.meter,
        grounded: f.actor.grounded,
        isCrouching: !isBelt && isDownDir(f.lastRelDir),
        negativeEdge: true,
        consume: true,
        filter: function (cand) {
          return canSkillCancelInto(f.move, cand);
        }
      });
      if (cancelSkill) {
        applyStartSkill(f, cancelSkill, true, ctx);
        return true;
      }
      return false;
    }

    var canAct = f.actor.grounded
      ? (f.state === 'idle' || f.state === 'walk_f' || f.state === 'walk_b' || f.state === 'crouch' || f.state === 'dash_f')
      : (f.state === 'jump');
    if (!canAct) return false;

    // 一键快捷必杀（供 2.5D 清版降低搓招疲劳，仍消耗气槽）
    if (opts.quickSpecial) {
      var qSkill = findQuickSpecialSkill(f);
      if (qSkill) {
        var qCost = Math.max(num(qSkill.meterCost, 0), num(opts.quickSpecialMeterCost, 25));
        if (f.meter >= qCost) {
          ctx.meterCostOverride = qCost;
          applyStartSkill(f, qSkill, false, ctx);
          return true;
        }
      }
    }

    var skill = deps.InputCore.matchCommands(f.inputBuffer, f.skills, {
      meter: f.meter,
      grounded: f.actor.grounded,
      isCrouching: !isBelt && isDownDir(f.lastRelDir),
      negativeEdge: opts.negativeEdge !== false,
      consume: true,
      filter: isBelt ? function (cand) { return !cand.crouchOnly; } : undefined
    });
    if (skill) {
      applyStartSkill(f, skill, false, ctx);
      return true;
    }
    return false;
  }

  function createProjectileEntity(seq, owner, skill) {
    var pSpec = skill.projectile;
    if (!pSpec) return null;
    var off = pSpec.spawnOffset || { x: 56, y: -92 };
    var px = owner.actor.x + owner.facing * num(off.x, 56);
    var py = owner.actor.y + Math.max(20, -num(off.y, -92));
    var radius = Math.max(8, num(pSpec.radius, 24));
    var speed = Math.max(60, num(pSpec.speed, 500));
    var hits = Math.max(1, Math.floor(num(pSpec.hits, 1)));
    return {
      id: 'proj-' + seq,
      ownerSlot: owner.slot,
      ownerId: owner.id,
      team: owner.team || 'player',
      x: px,
      y: py,
      z: owner.actor.z || 0,
      vx: owner.facing * speed,
      facing: owner.facing,
      radius: radius,
      ttlFrames: Math.max(10, Math.floor(num(pSpec.ttlFrames, 95))),
      hitsLeft: hits,
      maxHits: hits,
      hitCooldown: Math.max(4, Math.floor(num(pSpec.hitCooldown, 8))),
      lastHitFrame: -999,
      lastHitByTarget: {},
      hitTargetIds: new Set(),
      zDepth: num(skill.hit && skill.hit.zDepth, owner.combat.zDepthDefault || DEFAULT_Z_DEPTH),
      color: pSpec.color || '#58b7ff',
      style: pSpec.style || 'energy-orb',
      skillSpec: skill
    };
  }

  function getMeleeHitboxWorld(f) {
    if (f.state !== 'attack' || !f.move || !f.move.hit || !f.move.hit.hitbox) return null;
    var timing = getMoveTiming(f.move);
    if (f.moveFrame < timing.startup || f.moveFrame >= timing.startup + timing.active) return null;
    var zDepth = num(f.move.hit.zDepth, f.combat.zDepthDefault || DEFAULT_Z_DEPTH);
    return worldBoxFromLocal(f.actor, f.move.hit.hitbox, zDepth);
  }

  function applyCombatOutcome(attacker, defender, skillSpec, res, hitPos, ctx) {
    if (!res || res.outcome === 'whiff') return false;
    if (typeof ctx.onAction === 'function') ctx.onAction();

    var hitX = hitPos && typeof hitPos.x === 'number' ? hitPos.x : (attacker.actor.x + defender.actor.x) / 2;
    var hitY = hitPos && typeof hitPos.y === 'number' ? hitPos.y : Math.max(defender.actor.y + 56, defender.actor.y + 92);
    var hitZ = defender.actor.z || 0;

    if (ctx.grantAttackerMeter !== false) addActorMeter(attacker, res.attackerMeterGain);
    addActorMeter(defender, res.defenderMeterGain);

    var stopFrames = ctx.hitstopCap > 0 ? Math.min(ctx.hitstopCap, res.hitstop) : res.hitstop;
    var attackerRecoveryLeft = (attacker && attacker.state === 'attack' && attacker.move && (!ctx.isProjectile || attacker.move === skillSpec || (skillSpec && skillSpec.id && attacker.move.id === skillSpec.id)))
      ? Math.max(0, getMoveTiming(attacker.move).total - attacker.moveFrame)
      : 0;
    var skillId = (skillSpec && skillSpec.id) || '';
    var skillName = (skillSpec && (skillSpec.name || skillSpec.id)) || '';
    var hitLevel = res.level || (skillSpec && skillSpec.hit && skillSpec.hit.level) || 'mid';

    if (res.outcome === 'block') {
      var blockAdv = (res.blockstun || 0) - attackerRecoveryLeft;
      defender.hp = Math.max(0, defender.hp - res.chip);
      defender.state = 'blockstun';
      defender.stateFrame = 0;
      defender.stateTimer = res.blockstun;
      defender.crouching = !!res.crouchBlock;
      defender.actor.vx = attacker.facing * res.knockback.vx;
      if (typeof ctx.addHitstop === 'function') ctx.addHitstop(stopFrames);
      ctx.emit('block', {
        attacker: attacker.slot,
        attackerId: attacker.id,
        defender: defender.slot,
        defenderId: defender.id,
        x: hitX,
        y: hitY,
        z: hitZ,
        chip: res.chip || 0,
        hitstun: res.hitstun || 0,
        blockstun: res.blockstun || 0,
        attackerRecoveryLeft: attackerRecoveryLeft,
        frameAdvantage: blockAdv,
        level: hitLevel,
        skillId: skillId,
        skillName: skillName,
        hitstop: stopFrames
      });
      return true;
    }

    if (res.outcome === 'armor') {
      var armorAdv = 0 - attackerRecoveryLeft;
      defender.hp = Math.max(1, defender.hp - res.damage);
      defender.armorHitConsumed = true;
      defender.flashFrames = 6;
      if (typeof ctx.addHitstop === 'function') ctx.addHitstop(stopFrames);
      ctx.emit('armor', {
        attacker: attacker.slot,
        attackerId: attacker.id,
        defender: defender.slot,
        defenderId: defender.id,
        x: hitX,
        y: hitY,
        z: hitZ,
        damage: res.damage,
        chip: res.chip || 0,
        hitstun: res.hitstun || 0,
        blockstun: res.blockstun || 0,
        attackerRecoveryLeft: attackerRecoveryLeft,
        frameAdvantage: armorAdv,
        level: hitLevel,
        skillId: skillId,
        skillName: skillName
      });
      return true;
    }

    // 真实命中
    var hitAdv = res.knockdown
      ? ((DEFAULT_KNOCKDOWN_FRAMES + DEFAULT_WAKEUP_FRAMES) - attackerRecoveryLeft)
      : ((res.hitstun || 0) - attackerRecoveryLeft);
    defender.hp = Math.max(0, defender.hp - res.damage);
    defender.comboCount += 1;
    defender.comboTimer = 45;
    if (ctx.trackAttackerCombo) {
      attacker.comboCount += 1;
      attacker.comboTimer = 90;
      attacker.comboDisplay = attacker.comboCount;
    } else {
      attacker.comboDisplay = defender.comboCount;
    }
    attacker.comboDamage += res.damage;
    defender.flashFrames = 6;
    defender.move = null;
    defender.moveFrame = 0;
    defender.hasConnected = false;
    defender.lastHitHeavy = res.damage >= 75 || res.knockdown;

    defender.actor.vx = attacker.facing * res.knockback.vx;
    if (res.knockback.vy > 0 || !defender.actor.grounded) {
      defender.actor.vy = Math.max(res.knockback.vy, defender.actor.grounded ? 0 : 280);
      defender.actor.grounded = false;
    }

    if (res.knockdown) {
      defender.state = 'knockdown';
      defender.stateFrame = 0;
      defender.stateTimer = DEFAULT_KNOCKDOWN_FRAMES;
    } else {
      defender.state = 'hitstun';
      defender.stateFrame = 0;
      defender.stateTimer = res.hitstun;
    }

    if (typeof ctx.addHitstop === 'function') ctx.addHitstop(stopFrames);
    ctx.emit('hit', {
      attacker: attacker.slot,
      attackerId: attacker.id,
      defender: defender.slot,
      defenderId: defender.id,
      x: hitX,
      y: hitY,
      z: hitZ,
      damage: res.damage,
      chip: res.chip || 0,
      hitstun: res.hitstun || 0,
      blockstun: res.blockstun || 0,
      attackerRecoveryLeft: attackerRecoveryLeft,
      frameAdvantage: hitAdv,
      level: hitLevel,
      combo: ctx.trackAttackerCombo ? attacker.comboDisplay : defender.comboCount,
      knockdown: !!res.knockdown,
      skillId: skillId,
      skillName: skillName,
      color: (skillSpec.fx && skillSpec.fx.color) || '#ffd166',
      fxType: (skillSpec.fx && skillSpec.fx.type) || 'impact',
      hitstop: stopFrames,
      isThrow: res.level === 'throw'
    });
    return true;
  }

  function advanceFighterActionState(f, opts) {
    f.stateFrame += 1;
    if (f.invulnFrames > 0) f.invulnFrames -= 1;
    if (f.flashFrames > 0) f.flashFrames -= 1;
    if (f.comboTimer > 0) {
      f.comboTimer -= 1;
      if (f.comboTimer === 0 && f.state !== 'hitstun') {
        f.comboCount = 0;
        if (opts.clearComboDisplayOnTimeout) f.comboDisplay = 0;
      }
    }

    if (opts.frozenPhase) {
      if (f.actor.grounded) {
        f.actor.vx *= 0.85;
        if (opts.isBelt) f.actor.vz *= 0.85;
      }
      return true;
    }

    if (f.state === 'ko') {
      f.actor.vx *= 0.82;
      if (opts.isBelt) f.actor.vz = 0;
      f.koTimer += 1;
      return true;
    }

    // 攻击状态推进（1v1 与 2.5D 清版共用）
    if (f.state === 'attack' && f.move) {
      f.moveFrame += 1;
      var timing = getMoveTiming(f.move);
      if (timing.invuln && inRange(f.moveFrame, timing.invuln) && f.invulnFrames < 1) {
        f.invulnFrames = 1;
      }
      if (f.move.movement && f.moveFrame === Math.floor(num(f.move.movement.onFrame, timing.startup))) {
        var mv = f.move.movement;
        if (typeof mv.vx === 'number') f.actor.vx = f.facing * mv.vx;
        if (typeof mv.vy === 'number' && mv.vy > 0) {
          f.actor.vy = mv.vy;
          f.actor.grounded = false;
        }
      }
      if (f.move.projectile && !f.projectileSpawned && f.moveFrame >= timing.startup) {
        f.projectileSpawned = true;
        if (typeof opts.spawnProjectile === 'function') {
          opts.spawnProjectile(f, f.move);
        }
      }

      // 多段近战窗口索引刷新
      if (f.move.multiHit && f.move.multiHit.count > 1 && f.moveFrame >= timing.startup && f.moveFrame < timing.startup + timing.active) {
        var interval = Math.max(2, Math.floor(num(f.move.multiHit.interval, 5)));
        var rel = f.moveFrame - timing.startup;
        var winIdx = Math.min(f.move.multiHit.count - 1, Math.floor(rel / interval));
        if (winIdx > f.hitWindowIdx) {
          f.hitWindowIdx = winIdx;
          clearMoveHitSet(f);
        }
      }

      // 地面招式位移摩擦
      if (f.actor.grounded && !(f.move.movement && f.moveFrame <= timing.startup + timing.active)) {
        f.actor.vx *= 0.82;
        if (opts.isBelt) f.actor.vz *= 0.72;
      }

      if (f.moveFrame >= timing.total) {
        f.move = null;
        f.moveFrame = 0;
        f.hasConnected = false;
        clearMoveHitSet(f);
        f.hitWindowIdx = 0;
        f.armorHitConsumed = false;
        f.projectileSpawned = false;
        if (f.actor.grounded) {
          f.crouching = !opts.isBelt && isDownDir(f.lastRelDir);
          f.state = f.crouching ? 'crouch' : 'idle';
        } else {
          f.state = 'jump';
        }
        f.stateFrame = 0;
      }
      return true;
    }

    if (f.state === 'hitstun') {
      if (f.actor.grounded) {
        f.actor.vx *= 0.84;
        if (opts.isBelt) f.actor.vz *= 0.78;
      }
      f.stateTimer -= 1;
      if (f.stateTimer <= 0 && f.actor.grounded) {
        f.comboCount = 0;
        if (typeof opts.onRecover === 'function') opts.onRecover(f);
        f.crouching = !opts.isBelt && isDownDir(f.lastRelDir);
        f.state = f.crouching ? 'crouch' : 'idle';
        f.stateFrame = 0;
      }
      return true;
    }

    if (f.state === 'blockstun') {
      if (f.actor.grounded) {
        f.actor.vx *= 0.82;
        if (opts.isBelt) f.actor.vz *= 0.78;
      }
      f.stateTimer -= 1;
      if (f.stateTimer <= 0) {
        f.crouching = !opts.isBelt && isDownDir(f.lastRelDir);
        f.state = f.crouching ? 'crouch' : 'idle';
        f.stateFrame = 0;
      }
      return true;
    }

    if (f.state === 'knockdown') {
      f.actor.vx *= 0.78;
      if (opts.isBelt) f.actor.vz = 0;
      if (f.actor.grounded) {
        f.stateTimer -= 1;
        if (f.stateTimer <= 0) {
          f.state = 'wakeup';
          f.stateFrame = 0;
          f.stateTimer = DEFAULT_WAKEUP_FRAMES;
          f.invulnFrames = DEFAULT_WAKEUP_INVULN;
          f.comboCount = 0;
          if (typeof opts.onRecover === 'function') opts.onRecover(f);
        }
      }
      return true;
    }

    if (f.state === 'wakeup') {
      f.actor.vx = 0;
      if (opts.isBelt) f.actor.vz = 0;
      f.stateTimer -= 1;
      if (f.stateTimer <= 0) {
        f.crouching = false;
        f.state = 'idle';
        f.stateFrame = 0;
      }
      return true;
    }

    if (f.state === 'dash_f') {
      f.actor.vx = f.facing * f.stats.dashSpeed;
      if (opts.isBelt) f.actor.vz = 0;
      f.stateTimer -= 1;
      if (!opts.isBelt && isUpDir(f.lastRelDir) && f.actor.grounded) {
        f.state = 'jump';
        f.stateFrame = 0;
        f.actor.vy = f.stats.jumpVelocity;
        f.actor.grounded = false;
        return true;
      }
      if (f.stateTimer <= 0 || (!opts.isBelt && isBackDir(f.lastRelDir))) {
        f.state = 'idle';
        f.stateFrame = 0;
        f.actor.vx = 0;
      }
      return true;
    }

    if (f.state === 'dash_b') {
      f.actor.vx = -f.facing * (f.stats.backWalkSpeed * 1.9);
      if (opts.isBelt) f.actor.vz = 0;
      f.stateTimer -= 1;
      if (f.stateTimer <= 0) {
        f.state = 'idle';
        f.stateFrame = 0;
        f.actor.vx = 0;
      }
      return true;
    }

    if (f.state === 'jump') {
      return true;
    }

    return false;
  }

  function stepProjectilePool(ctx) {
    var list = ctx.projectiles;
    if (!list || list.length === 0) return [];

    for (var i = 0; i < list.length; i++) {
      var p = list[i];
      p.x += p.vx * FIXED_DT;
      p.ttlFrames -= 1;
    }

    // 不同阵营 / 不同持有者飞行道具互消（2.5D 清版额外校验纵深）
    for (var a = 0; a < list.length; a++) {
      var pa = list[a];
      if (pa.hitsLeft <= 0 || pa.ttlFrames <= 0) continue;
      for (var b = a + 1; b < list.length; b++) {
        var pb = list[b];
        if (pb.hitsLeft <= 0 || pb.ttlFrames <= 0) continue;
        var sameSide = ctx.useTeams ? (pa.team === pb.team) : (pa.ownerId === pb.ownerId);
        if (sameSide) continue;
        if (ctx.strictZ && Math.abs(pa.z - pb.z) > Math.max(pa.zDepth, pb.zDepth)) continue;
        var dx = pa.x - pb.x;
        var dy = pa.y - pb.y;
        var rr = pa.radius + pb.radius;
        if ((dx * dx + dy * dy) <= rr * rr) {
          var cancel = Math.min(pa.hitsLeft, pb.hitsLeft);
          pa.hitsLeft -= cancel;
          pb.hitsLeft -= cancel;
          ctx.emit('projectile_clash', {
            x: (pa.x + pb.x) / 2,
            y: (pa.y + pb.y) / 2,
            z: (pa.z + pb.z) / 2,
            colorA: pa.color,
            colorB: pb.color
          });
        }
      }
    }

    // 命中目标 Hurtbox
    for (var k = 0; k < list.length; k++) {
      var pr = list[k];
      if (pr.hitsLeft <= 0 || pr.ttlFrames <= 0) continue;
      if (pr.x < ctx.minX - 120 || pr.x > ctx.maxX + 120) {
        pr.ttlFrames = 0;
        continue;
      }
      var attacker = ctx.findById(pr.ownerId);
      if (!attacker) continue;
      var targets = ctx.getTargetsFor(pr);
      for (var t = 0; t < targets.length; t++) {
        var defender = targets[t];
        if (!defender || defender.id === attacker.id || defender.state === 'ko' || defender.hp <= 0) continue;
        if (ctx.useTeams && defender.team === pr.team) continue;
        var lastHitForTarget = pr.lastHitByTarget[defender.id];
        if (lastHitForTarget !== undefined && (ctx.frame - lastHitForTarget < pr.hitCooldown)) continue;
        if (ctx.singleHitPerTarget && pr.hitTargetIds.has(defender.id)) continue;

        var defBox = worldBoxFromLocal(defender.actor, getActiveHurtboxLocal(defender));
        if (circleIntersectsBox(pr.x, pr.y, pr.radius, defBox, pr.z, pr.zDepth, defender.actor.zHalf, true, ctx.strictZ)) {
          var res = resolveAttackHit(attacker, defender, pr.skillSpec, {
            defenderRelDir: defender.lastRelDir,
            attackerZ: pr.z,
            checkZ: true,
            strictZDepth: ctx.strictZ,
            allowBlock: ctx.allowBlock ? ctx.allowBlock(defender) : true
          });
          if (res.outcome !== 'whiff') {
            pr.lastHitByTarget[defender.id] = ctx.frame;
            pr.hitTargetIds.add(defender.id);
            if (!ctx.piercingPerWave) pr.hitsLeft -= 1;
            ctx.onHit(attacker, defender, pr.skillSpec, res, pr);
            if (pr.hitsLeft <= 0) break;
          }
        }
      }
    }

    return list.filter(function (item) {
      return item.hitsLeft > 0 && item.ttlFrames > 0;
    });
  }

  function snapshotCombatActor(f) {
    var hurtLocal = getActiveHurtboxLocal(f);
    var hurtWorld = worldBoxFromLocal(f.actor, hurtLocal);
    var hitWorld = getMeleeHitboxWorld(f);
    var pushW = f.actor.halfW * 2;
    var pushH = f.actor.height;
    var pushWorld = {
      left: f.actor.x - f.actor.halfW,
      right: f.actor.x + f.actor.halfW,
      bottom: f.actor.y,
      top: f.actor.y + pushH,
      z: f.actor.z,
      zHalf: f.actor.zHalf
    };
    var moveTiming = f.move ? getMoveTiming(f.move) : null;
    var movePhase = '';
    if (f.move && moveTiming) {
      if (f.moveFrame < moveTiming.startup) movePhase = 'startup';
      else if (f.moveFrame < moveTiming.startup + moveTiming.active) movePhase = 'active';
      else movePhase = 'recovery';
    }
    return {
      slot: f.slot,
      id: f.id,
      team: f.team,
      role: f.role,
      name: f.name,
      archetype: f.archetype,
      x: f.actor.x,
      y: f.actor.y,
      z: f.actor.z,
      vx: f.actor.vx,
      vy: f.actor.vy,
      vz: f.actor.vz,
      halfW: f.actor.halfW,
      zHalf: f.actor.zHalf,
      facing: f.facing,
      grounded: f.actor.grounded,
      hp: f.hp,
      maxHp: f.maxHp,
      damageLagHp: f.damageLagHp,
      meter: f.meter,
      maxMeter: f.maxMeter,
      roundWins: f.roundWins,
      state: f.state,
      stateFrame: f.stateFrame,
      stateTimer: f.stateTimer,
      displayAnim: resolveAnimForState(f),
      moveId: f.move ? f.move.id : '',
      moveName: f.move ? (f.move.name || f.move.id) : '',
      moveLevel: (f.move && f.move.hit && f.move.hit.level) || '',
      moveFrame: f.moveFrame,
      moveTotal: moveTiming ? moveTiming.total : 0,
      moveStartup: moveTiming ? moveTiming.startup : 0,
      moveActive: moveTiming ? moveTiming.active : 0,
      moveRecovery: moveTiming ? moveTiming.recovery : 0,
      movePhase: movePhase,
      crouching: !!f.crouching,
      hasConnected: f.hasConnected,
      invulnFrames: f.invulnFrames,
      invulnActive: f.invulnFrames > 0 || (f.state === 'attack' && !!(moveTiming && inRange(f.moveFrame, moveTiming.invuln))),
      armorActive: f.state === 'attack' && !!(moveTiming && inRange(f.moveFrame, moveTiming.armor)),
      invulnWindow: (moveTiming && moveTiming.invuln) ? moveTiming.invuln.slice(0, 2) : null,
      armorWindow: (moveTiming && moveTiming.armor) ? moveTiming.armor.slice(0, 2) : null,
      enabled: f.enabled !== false,
      flashFrames: f.flashFrames,
      comboDisplay: f.comboDisplay,
      comboDamage: f.comboDamage,
      comboCount: f.comboCount,
      lastSkillName: f.lastSkillName,
      lastSkillFrame: f.lastSkillFrame,
      bossPhase: f.bossPhase,
      zDepthDefault: num(f.combat && f.combat.zDepthDefault, DEFAULT_Z_DEPTH),
      boxes: {
        pushbox: pushWorld,
        hurtbox: hurtWorld,
        hitbox: hitWorld
      },
      inputHistory: f.inputBuffer.getHistory(14)
    };
  }

  /**
   * Creates a deterministic 60Hz 2D fighter match state machine.
   */
  function createFighterMatch(opts) {
    opts = opts || {};
    if (!deps.InputCore || !deps.ActorWorld) {
      throw new Error('combat-core: InputCore and ActorWorld are required');
    }

    var stageWidth = Math.max(480, Math.round(num(opts.stageWidth, DEFAULT_STAGE_WIDTH)));
    var stageHeight = Math.max(360, Math.round(num(opts.stageHeight, 720)));
    var mode = opts.mode === 'training' ? 'training' : 'versus';
    var roundsToWin = Math.max(1, Math.floor(num(opts.roundsToWin, DEFAULT_ROUNDS_TO_WIN)));
    var roundTimeSec = Math.max(10, Math.floor(num(opts.roundTimeSec, DEFAULT_ROUND_TIME_SEC)));
    var rng = typeof opts.rng === 'function' ? opts.rng : createMulberry32(opts.seed || 1337);

    var p1Profile = resolveProfile(opts.p1Profile || opts.p1, opts.p1Archetype || 'shoto');
    var p2Profile = resolveProfile(opts.p2Profile || opts.p2, opts.p2Archetype || 'rushdown');

    var gravity = Math.max(800, Math.round((p1Profile.stats.gravity + p2Profile.stats.gravity) / 2));
    var world = deps.ActorWorld.createWorld({
      mode: 'side2d',
      gravity: gravity,
      bounds: { minX: 0, maxX: stageWidth, minY: 0, maxY: stageHeight, minZ: 0, maxZ: 0 }
    });

    var frame = 0;
    var roundNumber = 1;
    var phase = 'fighting'; // 'fighting' | 'round_end' | 'match_end'
    var roundTimerFrames = roundTimeSec * 60;
    var roundEndTimer = 0;
    var winner = ''; // '' | 'p1' | 'p2' | 'draw'
    var hitstop = 0;
    var superFlashFrames = 0;
    var superFlashOwner = '';
    var projectileSeq = 0;
    var projectiles = [];
    var frameEvents = [];
    var idleSinceAction = 0;
    var hitstopQueued = { p1: {}, p2: {} };
    var trainingOpts = {
      autoRefillHp: true,
      infiniteMeter: true,
      fixedHp: null,
      refillDelayFrames: DEFAULT_TRAINING_REFILL_FRAMES
    };

    var startOffset = Math.min(260, stageWidth * 0.22);
    var p1Start = Math.round(stageWidth / 2 - startOffset);
    var p2Start = Math.round(stageWidth / 2 + startOffset);
    var p1 = createCombatActor(world, {
      id: 'p1', slot: 'p1', team: 'player', role: 'hero',
      profile: p1Profile, x: p1Start, y: 0, z: 0, facing: 1, minHp: 400,
      meter: mode === 'training' ? num(p1Profile.stats.maxMeter, 100) : 0
    });
    var p2 = createCombatActor(world, {
      id: 'p2', slot: 'p2', team: 'enemy', role: 'hero',
      profile: p2Profile, x: p2Start, y: 0, z: 0, facing: -1, minHp: 400,
      meter: mode === 'training' ? num(p2Profile.stats.maxMeter, 100) : 0
    });

    function emit(type, payload) {
      if (frameEvents.length >= MAX_FRAME_EVENTS) return;
      frameEvents.push(Object.assign({ type: type, frame: frame }, payload || {}));
    }

    function resetRound(preserveMeter) {
      projectiles = [];
      hitstop = 0;
      superFlashFrames = 0;
      superFlashOwner = '';
      roundTimerFrames = roundTimeSec * 60;
      roundEndTimer = 0;
      phase = 'fighting';
      idleSinceAction = 0;
      hitstopQueued = { p1: {}, p2: {} };
      resetCombatActorState(p1, p1Start, 0, 0, 1, preserveMeter, mode === 'training' && trainingOpts.infiniteMeter);
      resetCombatActorState(p2, p2Start, 0, 0, -1, preserveMeter, mode === 'training' && trainingOpts.infiniteMeter);
      if (mode === 'training' && trainingOpts.fixedHp !== null) {
        var fix1 = clamp(trainingOpts.fixedHp, 1, p1.maxHp);
        var fix2 = clamp(trainingOpts.fixedHp, 1, p2.maxHp);
        p1.hp = fix1; p1.damageLagHp = fix1;
        p2.hp = fix2; p2.damageLagHp = fix2;
      }
      p2.actor.solid = p2.enabled !== false;
      p2.actor.pinned = p2.enabled === false;
    }

    function resetMatch() {
      frame = 0;
      roundNumber = 1;
      winner = '';
      p1.roundWins = 0;
      p2.roundWins = 0;
      frameEvents = [];
      resetRound(false);
    }

    function setTrainingMode(enabled) {
      mode = enabled ? 'training' : 'versus';
      if (mode === 'training') {
        if (trainingOpts.infiniteMeter) {
          p1.meter = p1.maxMeter;
          p2.meter = p2.maxMeter;
        }
        phase = 'fighting';
        winner = '';
        roundEndTimer = 0;
      }
    }

    function setTrainingOptions(nextOpts) {
      nextOpts = nextOpts && typeof nextOpts === 'object' ? nextOpts : {};
      var prevAutoRefill = trainingOpts.autoRefillHp;
      if (nextOpts.autoRefillHp !== undefined) {
        trainingOpts.autoRefillHp = !!nextOpts.autoRefillHp;
      }
      if (nextOpts.infiniteMeter !== undefined) {
        trainingOpts.infiniteMeter = !!nextOpts.infiniteMeter;
      }
      if (nextOpts.refillDelayFrames !== undefined && typeof nextOpts.refillDelayFrames === 'number' && isFinite(nextOpts.refillDelayFrames) && nextOpts.refillDelayFrames >= 0) {
        trainingOpts.refillDelayFrames = Math.floor(nextOpts.refillDelayFrames);
      }
      if (nextOpts.fixedHp !== undefined) {
        if (nextOpts.fixedHp === null) {
          trainingOpts.fixedHp = null;
        } else if (typeof nextOpts.fixedHp === 'number' && isFinite(nextOpts.fixedHp) && nextOpts.fixedHp > 0) {
          trainingOpts.fixedHp = Math.round(nextOpts.fixedHp);
          var f1 = clamp(trainingOpts.fixedHp, 1, p1.maxHp);
          var f2 = clamp(trainingOpts.fixedHp, 1, p2.maxHp);
          p1.hp = f1; p1.damageLagHp = f1;
          p2.hp = f2; p2.damageLagHp = f2;
        }
      } else if (trainingOpts.autoRefillHp && !prevAutoRefill) {
        // Re-enabling autoRefillHp without specifying fixedHp restores full maxHp refill behavior
        trainingOpts.fixedHp = null;
      }
      if (mode === 'training' && trainingOpts.infiniteMeter) {
        p1.meter = p1.maxMeter;
        p2.meter = p2.maxMeter;
      }
      if (mode === 'training' && trainingOpts.autoRefillHp && phase !== 'fighting') {
        phase = 'fighting';
        winner = '';
        roundEndTimer = 0;
        var r1 = trainingOpts.fixedHp !== null ? clamp(trainingOpts.fixedHp, 1, p1.maxHp) : p1.maxHp;
        var r2 = trainingOpts.fixedHp !== null ? clamp(trainingOpts.fixedHp, 1, p2.maxHp) : p2.maxHp;
        p1.hp = r1; p1.damageLagHp = r1; p1.state = 'idle'; p1.stateFrame = 0; p1.stateTimer = 0; p1.move = null;
        p2.hp = r2; p2.damageLagHp = r2; p2.state = 'idle'; p2.stateFrame = 0; p2.stateTimer = 0; p2.move = null;
      }
      return Object.assign({}, trainingOpts);
    }

    function getFighterSlot(slot) {
      if (slot === 'p1') return p1;
      if (slot === 'p2') return p2;
      return null;
    }

    function forceSkill(slot, skillId, forceOpts) {
      var f = getFighterSlot(slot);
      if (!f) return { ok: false, reason: 'invalid_slot' };
      if (f.enabled === false) return { ok: false, reason: 'actor_disabled' };
      var fo = forceOpts && typeof forceOpts === 'object' ? forceOpts : {};
      var ignoreMeter = fo.ignoreMeter !== undefined ? !!fo.ignoreMeter : true;
      var allowInterrupt = fo.allowInterrupt !== undefined ? !!fo.allowInterrupt : true;
      var resetToGround = !!fo.resetToGround;

      var skill = null;
      for (var i = 0; i < f.skills.length; i++) {
        if (f.skills[i] && f.skills[i].id === skillId) {
          skill = f.skills[i];
          break;
        }
      }
      if (!skill) return { ok: false, reason: 'skill_not_found' };
      if (!ignoreMeter && f.meter < Math.max(0, num(skill.meterCost, 0))) {
        return { ok: false, reason: 'insufficient_meter' };
      }

      if (!allowInterrupt) {
        var canAct = f.actor.grounded
          ? (f.state === 'idle' || f.state === 'walk_f' || f.state === 'walk_b' || f.state === 'crouch' || f.state === 'dash_f')
          : (f.state === 'jump');
        if (!canAct) return { ok: false, reason: 'not_actionable' };
      }

      if (resetToGround && !f.actor.grounded) {
        f.actor.y = 0;
        f.actor.vy = 0;
        f.actor.grounded = true;
      }

      if (allowInterrupt) {
        hitstop = 0;
        superFlashFrames = 0;
        superFlashOwner = '';
        f.stateTimer = 0;
        f.invulnFrames = 0;
      }

      applyStartSkill(f, skill, false, {
        frame: frame,
        emit: emit,
        onAction: outcomeCtx.onAction,
        onSuperFlash: onSuperFlash,
        meterCostOverride: ignoreMeter ? 0 : undefined
      });
      return { ok: true, skillId: skill.id, animation: skill.animation || '' };
    }

    function clearActorDebugState(f) {
      f.state = 'idle';
      f.stateFrame = 0;
      f.stateTimer = 0;
      f.move = null;
      f.moveFrame = 0;
      f.hasConnected = false;
      clearMoveHitSet(f);
      f.hitWindowIdx = 0;
      f.armorHitConsumed = false;
      f.invulnFrames = 0;
      f.crouching = false;
      f.comboCount = 0;
      f.comboDisplay = 0;
      f.comboDamage = 0;
      f.comboTimer = 0;
      f.flashFrames = 0;
      f.lastHitHeavy = false;
      f.projectileSpawned = false;
      f.inputBuffer.clear();
    }

    function setPositions(p1X, p2X, posOpts) {
      var po = posOpts && typeof posOpts === 'object' ? posOpts : {};
      var doReset = po.resetState !== false;
      var doClearProj = po.clearProjectiles !== false;

      var min1 = p1.actor.halfW;
      var max1 = Math.max(min1, stageWidth - p1.actor.halfW);
      var min2 = p2.actor.halfW;
      var max2 = Math.max(min2, stageWidth - p2.actor.halfW);

      p1.actor.x = clamp(num(p1X, p1.actor.x), min1, max1);
      p1.actor.y = 0; p1.actor.vx = 0; p1.actor.vy = 0; p1.actor.grounded = true;
      p2.actor.x = clamp(num(p2X, p2.actor.x), min2, max2);
      p2.actor.y = 0; p2.actor.vx = 0; p2.actor.vy = 0; p2.actor.grounded = true;

      if (doClearProj) projectiles = [];
      if (doReset) {
        hitstop = 0;
        superFlashFrames = 0;
        superFlashOwner = '';
        hitstopQueued = { p1: {}, p2: {} };
        clearActorDebugState(p1);
        clearActorDebugState(p2);
      }

      if (Math.abs(p2.actor.x - p1.actor.x) > 1) {
        p1.facing = p2.actor.x >= p1.actor.x ? 1 : -1;
        p1.actor.facing = p1.facing;
        p2.facing = p1.actor.x >= p2.actor.x ? 1 : -1;
        p2.actor.facing = p2.facing;
      }
      return { ok: true, p1X: p1.actor.x, p2X: p2.actor.x };
    }

    function setDistancePreset(preset) {
      var cx = stageWidth / 2;
      var p1X, p2X;
      if (preset === 'close') {
        p1X = cx - 57.5;
        p2X = cx + 57.5;
      } else if (preset === 'mid') {
        p1X = cx - 145;
        p2X = cx + 145;
      } else if (preset === 'far') {
        p1X = cx - 280;
        p2X = cx + 280;
      } else if (preset === 'corner-right') {
        p2X = stageWidth - 70;
        p1X = p2X - 125;
      } else if (preset === 'corner-left') {
        p2X = 70;
        p1X = p2X + 125;
      } else {
        return { ok: false, reason: 'unknown_preset' };
      }
      var res = setPositions(p1X, p2X, { resetState: true, clearProjectiles: true });
      return { ok: true, preset: preset, p1X: res.p1X, p2X: res.p2X };
    }

    function setOpponentEnabled(enabled) {
      var flag = enabled !== false;
      p2.enabled = flag;
      p2.actor.solid = flag;
      p2.actor.pinned = !flag;
      if (!flag) {
        p2.actor.vx = 0;
        p2.actor.vy = 0;
        p2.move = null;
        p2.moveFrame = 0;
        if (p2.state === 'attack') {
          p2.state = p2.actor.grounded ? (p2.crouching ? 'crouch' : 'idle') : 'jump';
          p2.stateFrame = 0;
        }
        projectiles = projectiles.filter(function (pr) { return pr.ownerId !== 'p2'; });
      } else {
        world.setBounds(world.getBounds());
        updateFacing(p1, p2);
        updateFacing(p2, p1);
      }
      return flag;
    }

    function sanitizeFighterStats(rawStats, fallbackStats) {
      var src = (rawStats && typeof rawStats === 'object') ? rawStats : {};
      var fb = (fallbackStats && typeof fallbackStats === 'object') ? fallbackStats : {};
      function posRange(key, min, max, defVal) {
        var fbVal = (typeof fb[key] === 'number' && isFinite(fb[key])) ? clamp(fb[key], min, max) : defVal;
        var val = src[key];
        return (typeof val === 'number' && isFinite(val)) ? clamp(val, min, max) : fbVal;
      }
      return {
        maxHp: Math.round(posRange('maxHp', 400, 3000, 1000)),
        maxMeter: Math.round(posRange('maxMeter', 50, 300, 100)),
        meterStocks: Math.round(posRange('meterStocks', 1, 5, 3)),
        walkSpeed: posRange('walkSpeed', 40, 800, 220),
        backWalkSpeed: posRange('backWalkSpeed', 40, 800, 170),
        dashSpeed: posRange('dashSpeed', 120, 1200, 460),
        jumpVelocity: posRange('jumpVelocity', 200, 1600, 780),
        gravity: posRange('gravity', 200, 5000, 2100),
        weight: posRange('weight', 0.5, 2.0, 1.0),
        attackPower: posRange('attackPower', 0.5, 2.0, 1.0),
        defensePower: posRange('defensePower', 0.5, 2.0, 1.0)
      };
    }

    function updateProfile(slot, nextProfile) {
      var f = getFighterSlot(slot);
      if (!f || !nextProfile || typeof nextProfile !== 'object') {
        return { ok: false, reason: 'invalid_args' };
      }
      var prevStats = f.stats;
      var prevPush = (f.combat && f.combat.pushbox) || { w: 56, h: 120 };
      var resolved;
      if (deps.Runtime && typeof deps.Runtime.applyProfileEdits === 'function') {
        // Deep-clone and validate pushbox/hurtbox/hitbox/frameData against existing profile defaults
        var baseClone = deps.Runtime.applyProfileEdits(nextProfile, null);
        resolved = resolveProfile(baseClone, f.archetype);
        if (resolved === baseClone) {
          // ensure stats/combat fields are strictly sanitized even when rawProfile had all top-level keys
          resolved.stats = sanitizeFighterStats(baseClone.stats, prevStats);
          var rawPush = (nextProfile.combat && nextProfile.combat.pushbox) || null;
          if (rawPush) {
            var pw = (typeof rawPush.w === 'number' && isFinite(rawPush.w) && rawPush.w > 0) ? rawPush.w : prevPush.w;
            var ph = (typeof rawPush.h === 'number' && isFinite(rawPush.h) && rawPush.h > 0) ? rawPush.h : prevPush.h;
            resolved.combat.pushbox = {
              w: (typeof pw === 'number' && isFinite(pw) && pw > 0) ? pw : 56,
              h: (typeof ph === 'number' && isFinite(ph) && ph > 0) ? ph : 120
            };
          }
        }
      } else {
        resolved = JSON.parse(JSON.stringify(resolveProfile(nextProfile, f.archetype)));
        resolved.stats = sanitizeFighterStats(resolved.stats, prevStats);
      }

      // Ensure combat.pushbox always remains strictly positive finite even if rawProfile omitted it or passed <= 0
      var pBox = (resolved.combat && resolved.combat.pushbox) || {};
      var safePushW = (typeof pBox.w === 'number' && isFinite(pBox.w) && pBox.w > 0)
        ? pBox.w
        : ((typeof prevPush.w === 'number' && isFinite(prevPush.w) && prevPush.w > 0) ? prevPush.w : 56);
      var safePushH = (typeof pBox.h === 'number' && isFinite(pBox.h) && pBox.h > 0)
        ? pBox.h
        : ((typeof prevPush.h === 'number' && isFinite(prevPush.h) && prevPush.h > 0) ? prevPush.h : 120);
      if (resolved.combat) {
        resolved.combat.pushbox = { w: safePushW, h: safePushH };
      }
      resolved.stats = sanitizeFighterStats(resolved.stats, prevStats);

      f.profile = resolved;
      f.stats = resolved.stats;
      f.combat = resolved.combat;
      f.skills = Array.isArray(resolved.skills) ? resolved.skills : [];
      f.archetype = (resolved.combat && resolved.combat.archetype) || f.archetype;

      f.actor.halfW = Math.max(1, safePushW / 2);
      f.actor.height = Math.max(1, safePushH);
      f.actor.zHalf = Math.max(1, num(f.combat && f.combat.zDepthDefault, DEFAULT_Z_DEPTH));
      f.actor.mass = Math.max(0.5, num(f.stats && f.stats.weight, 1));

      var nextMaxHp = Math.max(1, Math.round(num(f.stats && f.stats.maxHp, f.maxHp)));
      if (nextMaxHp !== f.maxHp) {
        var hpRatio = f.maxHp > 0 ? clamp(f.hp / f.maxHp, 0, 1) : 1;
        f.maxHp = nextMaxHp;
        f.hp = clamp(Math.round(nextMaxHp * hpRatio), 0, nextMaxHp);
        f.damageLagHp = clamp(f.damageLagHp, f.hp, nextMaxHp);
      }
      f.maxMeter = Math.max(50, Math.round(num(f.stats && f.stats.maxMeter, f.maxMeter)));
      f.meter = clamp(f.meter, 0, f.maxMeter);

      if (f.state === 'attack' && f.move && f.move.id) {
        for (var i = 0; i < f.skills.length; i++) {
          if (f.skills[i] && f.skills[i].id === f.move.id) {
            f.move = f.skills[i];
            break;
          }
        }
      }

      world.setBounds(world.getBounds());
      return { ok: true, slot: slot };
    }

    function onSuperFlash(f, skill) {
      superFlashFrames = DEFAULT_SUPER_FLASH_FRAMES;
      superFlashOwner = f.slot;
      emit('super_flash', {
        slot: f.slot,
        skillName: skill.name || skill.id,
        x: f.actor.x,
        y: f.actor.y + 88,
        color: (skill.fx && skill.fx.color) || '#ffd166'
      });
    }

    function spawnProjectile(owner, skill) {
      projectileSeq += 1;
      var proj = createProjectileEntity(projectileSeq, owner, skill);
      if (!proj) return;
      projectiles.push(proj);
      emit('projectile_spawn', {
        id: proj.id, slot: owner.slot, x: proj.x, y: proj.y,
        style: proj.style, color: proj.color, radius: proj.radius, facing: proj.facing
      });
    }

    function updateFacing(a, b) {
      if (a.actor.grounded && a.state !== 'attack' && a.state !== 'hitstun' && a.state !== 'knockdown' && a.state !== 'wakeup' && a.state !== 'dash_f' && a.state !== 'dash_b' && a.state !== 'ko') {
        if (Math.abs(b.actor.x - a.actor.x) > 1) {
          a.facing = b.actor.x >= a.actor.x ? 1 : -1;
          a.actor.facing = a.facing;
        }
      }
    }

    function stepFighterState(f, opp) {
      var handled = advanceFighterActionState(f, {
        isBelt: false,
        frozenPhase: phase !== 'fighting',
        spawnProjectile: spawnProjectile,
        onRecover: function () {
          opp.comboDisplay = 0;
          opp.comboDamage = 0;
        }
      });
      if (handled) return;

      // 地面自由态：检测前冲/后撤、跳跃、蹲姿、行走
      var dash = deps.InputCore.hasDash(f.inputBuffer, { window: 10, consume: true });
      if (dash === 'forward') {
        f.state = 'dash_f';
        f.stateFrame = 0;
        f.stateTimer = DEFAULT_DASH_F_FRAMES;
        f.crouching = false;
        f.actor.vx = f.facing * f.stats.dashSpeed;
        idleSinceAction = 0;
        emit('dash', { slot: f.slot, dir: 'forward', x: f.actor.x, y: f.actor.y, facing: f.facing });
        return;
      }
      if (dash === 'back') {
        f.state = 'dash_b';
        f.stateFrame = 0;
        f.stateTimer = DEFAULT_DASH_B_FRAMES;
        f.invulnFrames = Math.max(f.invulnFrames, DEFAULT_DASH_B_INVULN);
        f.crouching = false;
        f.actor.vx = -f.facing * (f.stats.backWalkSpeed * 1.9);
        idleSinceAction = 0;
        emit('dash', { slot: f.slot, dir: 'back', x: f.actor.x, y: f.actor.y, facing: f.facing });
        return;
      }

      var rel = f.lastRelDir;
      if (isUpDir(rel) && f.actor.grounded) {
        var jumpDir = 0;
        if (rel === 9) jumpDir = f.facing;
        else if (rel === 7) jumpDir = -f.facing;
        f.actor.vx = jumpDir * (jumpDir === f.facing ? f.stats.walkSpeed * 1.12 : f.stats.backWalkSpeed * 1.12);
        f.actor.vy = f.stats.jumpVelocity;
        f.actor.grounded = false;
        f.crouching = false;
        f.state = 'jump';
        f.stateFrame = 0;
        idleSinceAction = 0;
        return;
      }

      if (isDownDir(rel)) {
        f.crouching = true;
        f.state = 'crouch';
        f.actor.vx = 0;
        return;
      }

      f.crouching = false;
      if (rel === 6) {
        f.state = 'walk_f';
        f.actor.vx = f.facing * f.stats.walkSpeed;
      } else if (rel === 4) {
        f.state = 'walk_b';
        f.actor.vx = -f.facing * f.stats.backWalkSpeed;
      } else {
        f.state = 'idle';
        f.actor.vx = 0;
      }
    }

    var outcomeCtx = {
      emit: emit,
      onAction: function () { idleSinceAction = 0; },
      addHitstop: function (frames) { hitstop = Math.max(hitstop, frames); },
      trackAttackerCombo: false
    };

    function checkThrowTech() {
      var p1Throw = p1.state === 'attack' && p1.move && p1.move.category === 'throw';
      var p2Throw = p2.state === 'attack' && p2.move && p2.move.category === 'throw';
      if (!p1Throw || !p2Throw) return false;
      var t1 = getMoveTiming(p1.move);
      var t2 = getMoveTiming(p2.move);
      var in1 = p1.moveFrame >= 1 && p1.moveFrame <= t1.startup + t1.active;
      var in2 = p2.moveFrame >= 1 && p2.moveFrame <= t2.startup + t2.active;
      if (!in1 || !in2) return false;
      var maxDist = p1.actor.halfW + p2.actor.halfW + 76 + DEFAULT_THROW_RANGE_BONUS;
      if (Math.abs(p1.actor.x - p2.actor.x) > maxDist) return false;

      p1.move = null;
      p2.move = null;
      p1.state = 'idle';
      p2.state = 'idle';
      p1.actor.vx = -p1.facing * 260;
      p2.actor.vx = -p2.facing * 260;
      p1.invulnFrames = 10;
      p2.invulnFrames = 10;
      hitstop = 10;
      idleSinceAction = 0;
      emit('throw_tech', { x: (p1.actor.x + p2.actor.x) / 2, y: 96 });
      return true;
    }

    function resolveMeleePair() {
      if (p1.enabled === false || p2.enabled === false) return;
      if (checkThrowTech()) return;
      var h1 = getMeleeHitboxWorld(p1);
      var h2 = getMeleeHitboxWorld(p2);
      var b1 = worldBoxFromLocal(p1.actor, getActiveHurtboxLocal(p1));
      var b2 = worldBoxFromLocal(p2.actor, getActiveHurtboxLocal(p2));
      var pending = [];

      if (h1 && !hasMoveHitTarget(p1, p2.slot) && boxesOverlap(h1, b2, true, p2.actor.zHalf, false)) {
        var r1 = resolveAttackHit(p1, p2, p1.move, { defenderRelDir: p2.lastRelDir, checkZ: true });
        if (r1.outcome !== 'whiff') pending.push({ atk: p1, def: p2, skill: p1.move, res: r1 });
      }
      if (h2 && !hasMoveHitTarget(p2, p1.slot) && boxesOverlap(h2, b1, true, p1.actor.zHalf, false)) {
        var r2 = resolveAttackHit(p2, p1, p2.move, { defenderRelDir: p1.lastRelDir, checkZ: true });
        if (r2.outcome !== 'whiff') pending.push({ atk: p2, def: p1, skill: p2.move, res: r2 });
      }
      for (var i = 0; i < pending.length; i++) {
        var item = pending[i];
        recordMoveHitTarget(item.atk, item.def.slot);
        item.atk.hasConnected = true;
        applyCombatOutcome(item.atk, item.def, item.skill, item.res, null, outcomeCtx);
      }
    }

    function concludeRound(roundWinner, reason) {
      phase = 'round_end';
      roundEndTimer = DEFAULT_ROUND_END_FRAMES;
      if (roundWinner === 'p1') {
        p1.roundWins += 1;
        p1.state = 'victory';
        if (p2.hp <= 0) p2.state = 'ko';
      } else if (roundWinner === 'p2') {
        p2.roundWins += 1;
        p2.state = 'victory';
        if (p1.hp <= 0) p1.state = 'ko';
      } else {
        if (p1.hp <= 0) p1.state = 'ko';
        if (p2.hp <= 0) p2.state = 'ko';
      }
      p1.move = null;
      p2.move = null;

      if (reason === 'ko') {
        emit('ko', { winner: roundWinner, x: roundWinner === 'p1' ? p2.actor.x : p1.actor.x, y: 90 });
      }
      emit('round_end', {
        round: roundNumber, winner: roundWinner, reason: reason,
        p1Wins: p1.roundWins, p2Wins: p2.roundWins
      });

      if (p1.roundWins >= roundsToWin || p2.roundWins >= roundsToWin) {
        if (mode !== 'training') {
          phase = 'match_end';
          winner = p1.roundWins > p2.roundWins ? 'p1' : (p2.roundWins > p1.roundWins ? 'p2' : 'draw');
          emit('match_end', { winner: winner, p1Wins: p1.roundWins, p2Wins: p2.roundWins });
        }
      }
    }

    function stepFrame(p1Input, p2Input) {
      frame += 1;
      frameEvents = [];

      stepDamageLag(p1);
      if (p2.enabled !== false) stepDamageLag(p2);

      var in1 = p1Input || { rawDir: 5, buttons: [] };
      var in2 = (p2.enabled !== false && p2Input) ? p2Input : { rawDir: 5, buttons: [] };
      var b1 = p1.inputBuffer.pushFrame({ rawDir: in1.rawDir, buttons: in1.buttons, facing: p1.facing });
      var b2 = p2.enabled !== false
        ? p2.inputBuffer.pushFrame({ rawDir: in2.rawDir, buttons: in2.buttons, facing: p2.facing })
        : { rawDir: 5, relDir: 5, pressed: [], pressedSet: {} };
      p1.lastRawDir = b1.rawDir;
      p1.lastRelDir = b1.relDir;
      if (p2.enabled !== false) {
        p2.lastRawDir = b2.rawDir;
        p2.lastRelDir = b2.relDir;
      }

      // 超级闪光或打击顿帧冻结动作与物理，暂存期间新按下的按键以防解冻首帧漏触发
      if (superFlashFrames > 0 || hitstop > 0) {
        for (var i1 = 0; i1 < b1.pressed.length; i1++) hitstopQueued.p1[b1.pressed[i1]] = true;
        if (p2.enabled !== false) {
          for (var i2 = 0; i2 < b2.pressed.length; i2++) hitstopQueued.p2[b2.pressed[i2]] = true;
        }
        if (superFlashFrames > 0) superFlashFrames -= 1;
        else hitstop -= 1;
        return { frame: frame, events: frameEvents.slice(), state: getState() };
      }

      [
        { slot: 'p1', fr: b1 },
        { slot: 'p2', fr: b2 }
      ].forEach(function (pair) {
        if (pair.slot === 'p2' && p2.enabled === false) return;
        var q = hitstopQueued[pair.slot];
        var keys = Object.keys(q);
        if (keys.length === 0) return;
        for (var qi = 0; qi < keys.length; qi++) {
          var btn = keys[qi];
          if (!pair.fr.pressedSet[btn]) {
            pair.fr.pressed.push(btn);
            pair.fr.pressedSet[btn] = true;
          }
        }
        hitstopQueued[pair.slot] = {};
      });

      if (phase === 'fighting') {
        idleSinceAction += 1;
        var p1Forced = (typeof in1.forceSkillId === 'string' && in1.forceSkillId)
          ? forceSkill('p1', in1.forceSkillId, { ignoreMeter: false, allowInterrupt: false }).ok
          : false;
        var p2Forced = (p2.enabled !== false && typeof in2.forceSkillId === 'string' && in2.forceSkillId)
          ? forceSkill('p2', in2.forceSkillId, { ignoreMeter: false, allowInterrupt: false }).ok
          : false;
        if (!p1Forced) {
          tryTriggerActorSkill(p1, { frame: frame, canCancel: p1.state === 'attack', emit: emit, onAction: outcomeCtx.onAction, onSuperFlash: onSuperFlash });
        }
        if (p2.enabled !== false && !p2Forced) {
          tryTriggerActorSkill(p2, { frame: frame, canCancel: p2.state === 'attack', emit: emit, onAction: outcomeCtx.onAction, onSuperFlash: onSuperFlash });
        }
        stepFighterState(p1, p2);
        if (p2.enabled !== false) stepFighterState(p2, p1);
      } else if (phase === 'round_end') {
        roundEndTimer -= 1;
        if (roundEndTimer <= 0) {
          roundNumber += 1;
          resetRound(true);
        }
      }

      var wasAir1 = !p1.actor.grounded;
      var wasAir2 = p2.enabled !== false ? !p2.actor.grounded : false;
      world.step(FIXED_DT);

      [
        { f: p1, wasAir: wasAir1 },
        { f: p2, wasAir: wasAir2 }
      ].forEach(function (pair) {
        var f = pair.f;
        if (f.enabled === false) return;
        if (pair.wasAir && f.actor.grounded) {
          f.actor.vx = 0;
          if (f.state === 'jump' || (f.state === 'attack' && f.move && f.move.airOk)) {
            f.move = null;
            f.moveFrame = 0;
            f.hasConnected = false;
            clearMoveHitSet(f);
            f.state = isDownDir(f.lastRelDir) ? 'crouch' : 'idle';
            f.crouching = isDownDir(f.lastRelDir);
            f.stateFrame = 0;
          } else if (f.state === 'hitstun') {
            f.state = 'knockdown';
            f.stateFrame = 0;
            f.stateTimer = Math.round(DEFAULT_KNOCKDOWN_FRAMES * DEFAULT_HIT_GRAVITY_FACTOR);
          }
        }
      });

      if (p2.enabled !== false) {
        updateFacing(p1, p2);
        updateFacing(p2, p1);
      }

      if (phase === 'fighting') {
        projectiles = stepProjectilePool({
          projectiles: projectiles,
          frame: frame,
          minX: 0,
          maxX: stageWidth,
          useTeams: false,
          strictZ: false,
          singleHitPerTarget: false,
          piercingPerWave: false,
          findById: function (id) { return id === 'p1' ? p1 : (id === 'p2' ? p2 : null); },
          getTargetsFor: function (pr) {
            var target = pr.ownerId === 'p1' ? p2 : p1;
            return target.enabled === false ? [] : [target];
          },
          emit: emit,
          onHit: function (atk, def, skillSpec, res, pr) {
            applyCombatOutcome(atk, def, skillSpec, res, { x: pr.x, y: pr.y }, Object.assign({}, outcomeCtx, { isProjectile: true }));
          }
        });
        resolveMeleePair();

        if (mode === 'training') {
          if (trainingOpts.infiniteMeter) {
            p1.meter = p1.maxMeter;
            p2.meter = p2.maxMeter;
          }
          if (trainingOpts.autoRefillHp) {
            var calm = (p1.state === 'idle' || p1.state === 'crouch' || p1.state === 'walk_f' || p1.state === 'walk_b') &&
                       (p2.enabled === false || p2.state === 'idle' || p2.state === 'crouch' || p2.state === 'walk_f' || p2.state === 'walk_b');
            if (p1.hp <= 0 || (p2.enabled !== false && p2.hp <= 0) || (calm && idleSinceAction >= trainingOpts.refillDelayFrames)) {
              var refill1 = trainingOpts.fixedHp !== null ? clamp(trainingOpts.fixedHp, 1, p1.maxHp) : p1.maxHp;
              var refill2 = trainingOpts.fixedHp !== null ? clamp(trainingOpts.fixedHp, 1, p2.maxHp) : p2.maxHp;
              p1.hp = refill1;
              p1.damageLagHp = refill1;
              if (p2.enabled !== false) {
                p2.hp = refill2;
                p2.damageLagHp = refill2;
              }
            }
          } else {
            var p2Down = p2.enabled !== false && p2.hp <= 0;
            if (p1.hp <= 0 && p2Down) concludeRound('draw', 'ko');
            else if (p1.hp <= 0) concludeRound('p2', 'ko');
            else if (p2Down) concludeRound('p1', 'ko');
          }
        } else {
          if (roundTimerFrames > 0) roundTimerFrames -= 1;
          var p2Ko = p2.enabled !== false && p2.hp <= 0;
          if (p1.hp <= 0 && p2Ko) concludeRound('draw', 'ko');
          else if (p1.hp <= 0) concludeRound('p2', 'ko');
          else if (p2Ko) concludeRound('p1', 'ko');
          else if (roundTimerFrames <= 0) {
            var r1 = p1.hp / p1.maxHp;
            var r2 = p2.enabled !== false ? (p2.hp / p2.maxHp) : 0;
            var tw = Math.abs(r1 - r2) < 1e-6 ? 'draw' : (r1 > r2 ? 'p1' : 'p2');
            concludeRound(tw, 'time_over');
          }
        }
      }

      return { frame: frame, events: frameEvents.slice(), state: getState() };
    }

    function getState() {
      return {
        frame: frame,
        mode: mode,
        phase: phase,
        round: roundNumber,
        roundsToWin: roundsToWin,
        timerFrames: roundTimerFrames,
        timerSec: Math.ceil(roundTimerFrames / 60),
        stageWidth: stageWidth,
        stageHeight: stageHeight,
        winner: winner,
        hitstop: hitstop,
        superFlashFrames: superFlashFrames,
        superFlashOwner: superFlashOwner,
        p1: snapshotCombatActor(p1),
        p2: snapshotCombatActor(p2),
        projectiles: projectiles.map(function (p) {
          return {
            id: p.id, ownerSlot: p.ownerSlot, x: p.x, y: p.y, z: p.z,
            radius: p.radius, facing: p.facing, style: p.style, color: p.color, hitsLeft: p.hitsLeft
          };
        }),
        events: frameEvents.slice()
      };
    }

    return {
      FIXED_DT: FIXED_DT,
      stepFrame: stepFrame,
      getState: getState,
      getSnapshot: getState,
      resetRound: resetRound,
      resetMatch: resetMatch,
      setTrainingMode: setTrainingMode,
      setTrainingOptions: setTrainingOptions,
      forceSkill: forceSkill,
      setPositions: setPositions,
      setDistancePreset: setDistancePreset,
      setOpponentEnabled: setOpponentEnabled,
      updateProfile: updateProfile,
      getFighters: function () { return { p1: p1, p2: p2 }; },
      getWorld: function () { return world; },
      rng: rng
    };
  }

  // ===================== 2.5D 街机清版闯关会话（复用全部战斗核心管线） =====================

  /**
   * Creates a deterministic 60Hz 2.5D belt-scroller combat session reusing
   * the shared move timing, cancel chain, projectile, and resolveAttackHit
   * pipeline with team isolation, strict zDepth checks, multi-target dedup,
   * pickups, and wave-locked stage zones.
   */
  function createBrawlerSession(opts) {
    opts = opts || {};
    if (!deps.InputCore || !deps.ActorWorld) {
      throw new Error('combat-core: InputCore and ActorWorld are required');
    }

    var stageWidth = Math.max(640, Math.round(num(opts.stageWidth, 3200)));
    var stageHeight = Math.max(360, Math.round(num(opts.stageHeight, 720)));
    var viewWidth = Math.max(480, Math.round(num(opts.viewWidth, DEFAULT_STAGE_WIDTH)));
    var minZ = num(opts.minZ, 0);
    var maxZ = num(opts.maxZ, 180);
    var gravity = Math.max(800, Math.round(num(opts.gravity, 2100)));
    var zSpeedRatio = clamp(num(opts.zSpeedRatio, 0.72), 0.3, 1.2);
    var quickSpecialMeterCost = Math.max(10, Math.round(num(opts.quickSpecialMeterCost, 25)));
    var enemyKoDespawnFrames = Math.max(6, Math.floor(num(opts.enemyKoDespawnFrames, 42)));
    var rng = typeof opts.rng === 'function' ? opts.rng : createMulberry32(opts.seed || 2026);

    var world = deps.ActorWorld.createWorld({
      mode: 'belt25d',
      gravity: gravity,
      bounds: { minX: 0, maxX: stageWidth, minY: 0, maxY: stageHeight, minZ: minZ, maxZ: maxZ }
    });

    var frame = 0;
    var phase = 'fighting'; // 'fighting' | 'victory' | 'gameover'
    var score = 0;
    var kills = 0;
    var maxCombo = 0;
    var hitstop = 0;
    var superFlashFrames = 0;
    var superFlashOwner = '';
    var camX = 0;
    var projectileSeq = 0;
    var pickupSeq = 0;
    var spawnSeq = 0;
    var projectiles = [];
    var pickups = [];
    var frameEvents = [];
    var actorsMap = new Map();
    var hitstopQueued = new Map();
    var prevQuickSp = new Map();

    // 克隆宣言式区域列表
    var zones = Array.isArray(opts.zones) ? opts.zones.map(function (z, idx) {
      return {
        id: z.id || ('zone-' + (idx + 1)),
        name: z.name || ('Zone ' + (idx + 1)),
        triggerX: num(z.triggerX, 0),
        lockMinX: num(z.lockMinX, 0),
        lockMaxX: num(z.lockMaxX, Math.min(stageWidth, num(z.lockMinX, 0) + viewWidth)),
        waves: Array.isArray(z.waves) ? z.waves.slice() : [],
        active: false,
        cleared: false,
        waveIndex: -1
      };
    }) : [];
    var activeZoneIndex = -1;
    var lockMinX = 0;
    var lockMaxX = stageWidth;

    function emit(type, payload) {
      if (frameEvents.length >= MAX_FRAME_EVENTS) return;
      frameEvents.push(Object.assign({ type: type, frame: frame }, payload || {}));
    }

    function spawnActor(spec) {
      spec = spec || {};
      spawnSeq += 1;
      var id = spec.id ? String(spec.id) : ((spec.team || 'enemy') + '-' + spawnSeq);
      var f = createCombatActor(world, Object.assign({}, spec, {
        id: id,
        slot: spec.slot || id,
        team: spec.team === 'enemy' ? 'enemy' : 'player',
        role: spec.role || (spec.team === 'enemy' ? 'grunt' : 'hero'),
        minHp: 1
      }));
      actorsMap.set(id, f);
      hitstopQueued.set(id, {});
      prevQuickSp.set(id, false);
      return f;
    }

    function spawnPickup(spec) {
      spec = spec || {};
      pickupSeq += 1;
      var p = {
        id: spec.id ? String(spec.id) : ('pickup-' + pickupSeq),
        kind: spec.kind === 'meter' ? 'meter' : 'heal',
        x: clamp(num(spec.x, 100), 20, stageWidth - 20),
        y: Math.max(0, num(spec.y, 0)),
        z: clamp(num(spec.z, (minZ + maxZ) / 2), minZ + 8, maxZ - 8),
        value: Math.max(1, Math.round(num(spec.value, spec.kind === 'meter' ? 50 : 260))),
        radius: Math.max(12, num(spec.radius, 28)),
        zDepth: Math.max(14, num(spec.zDepth, 34)),
        ttlFrames: Math.max(60, Math.floor(num(spec.ttlFrames, 1800)))
      };
      pickups.push(p);
      return p;
    }

    // 初始实体与道具
    if (Array.isArray(opts.actors)) {
      for (var i = 0; i < opts.actors.length; i++) spawnActor(opts.actors[i]);
    }
    if (Array.isArray(opts.pickups)) {
      for (var pi = 0; pi < opts.pickups.length; pi++) spawnPickup(opts.pickups[pi]);
    }

    function listCombatActors() {
      var list = [];
      actorsMap.forEach(function (f) { list.push(f); });
      return list;
    }

    function getPlayers() {
      return listCombatActors().filter(function (f) { return f.team === 'player'; });
    }

    function getLivingEnemies() {
      return listCombatActors().filter(function (f) { return f.team === 'enemy' && f.hp > 0; });
    }

    function getPrimaryPlayer() {
      var ps = getPlayers();
      for (var i = 0; i < ps.length; i++) {
        if (ps[i].hp > 0) return ps[i];
      }
      return ps[0] || null;
    }

    function onSuperFlash(f, skill) {
      superFlashFrames = Math.round(DEFAULT_SUPER_FLASH_FRAMES * 0.72);
      superFlashOwner = f.id;
      emit('super_flash', {
        slot: f.slot,
        actorId: f.id,
        team: f.team,
        skillName: skill.name || skill.id,
        x: f.actor.x,
        y: f.actor.y + 88,
        z: f.actor.z,
        color: (skill.fx && skill.fx.color) || '#ffd166'
      });
    }

    function spawnProjectile(owner, skill) {
      projectileSeq += 1;
      var proj = createProjectileEntity(projectileSeq, owner, skill);
      if (!proj) return;
      // 清版模式下玩家波动允许穿透多名同纵深杂兵（单目标去重）
      if (owner.team === 'player') {
        proj.hitsLeft = Math.max(proj.hitsLeft, 99);
      }
      projectiles.push(proj);
      emit('projectile_spawn', {
        id: proj.id, slot: owner.slot, actorId: owner.id, team: owner.team,
        x: proj.x, y: proj.y, z: proj.z,
        style: proj.style, color: proj.color, radius: proj.radius, facing: proj.facing
      });
    }

    function maybeEmitBossPhase(def) {
      if (def.role === 'boss' && def.bossPhase === 1 && def.hp > 0 && def.hp / def.maxHp < 0.5) {
        def.bossPhase = 2;
        var hooks = def.profile && def.profile.persona && def.profile.persona.dialogueHooks;
        emit('boss_phase', {
          actorId: def.id,
          name: def.name,
          phase: 2,
          line: (hooks && (hooks.rage || hooks.taunt || hooks.intro)) || '全力以赴！'
        });
      }
    }

    var outcomeCtx = {
      emit: emit,
      addHitstop: function (frames) { hitstop = Math.max(hitstop, frames); },
      hitstopCap: 6,
      trackAttackerCombo: true
    };

    function markActorDefeated(attacker, defender) {
      if (defender.state === 'ko') return;
      defender.hp = 0;
      defender.state = 'ko';
      defender.stateFrame = 0;
      defender.move = null;
      defender.moveFrame = 0;
      defender.koTimer = 0;
      defender.actor.solid = false;

      if (defender.team === 'enemy') {
        kills += 1;
        score += defender.scoreValue;
        emit('enemy_ko', {
          actorId: defender.id,
          role: defender.role,
          name: defender.name,
          score: defender.scoreValue,
          x: defender.actor.x,
          y: defender.actor.y + 60,
          z: defender.actor.z
        });
        if (defender.role === 'boss') {
          emit('boss_ko', {
            actorId: defender.id,
            name: defender.name,
            x: defender.actor.x,
            y: defender.actor.y + 80,
            z: defender.actor.z
          });
        }
        if (defender.dropPickup) {
          spawnPickup(Object.assign({ x: defender.actor.x, z: defender.actor.z, y: 0 }, defender.dropPickup));
        }
      } else {
        emit('player_ko', { actorId: defender.id, name: defender.name, x: defender.actor.x, y: defender.actor.y + 60, z: defender.actor.z });
      }
      if (attacker && attacker.team === 'player' && attacker.comboDisplay > maxCombo) {
        maxCombo = attacker.comboDisplay;
      }
    }

    function stepBrawlerMove(f, input) {
      var handled = advanceFighterActionState(f, {
        isBelt: true,
        frozenPhase: phase !== 'fighting',
        clearComboDisplayOnTimeout: true,
        spawnProjectile: spawnProjectile
      });
      if (handled) return;

      // 跳跃输入（独立于 W/S 纵深移动，支持 input.jump 或 buttons 含 'JUMP'）
      var buttons = Array.isArray(input.buttons) ? input.buttons : [];
      var wantJump = !!input.jump || buttons.indexOf('JUMP') >= 0;
      if (wantJump && f.actor.grounded) {
        f.actor.vy = f.stats.jumpVelocity;
        f.actor.grounded = false;
        f.state = 'jump';
        f.stateFrame = 0;
        return;
      }

      // 自由 8 向移动（优先 moveX/moveZ，否则从 rawDir 解码：上下控制纵深 z！）
      var mx = 0;
      var mz = 0;
      if (typeof input.moveX === 'number' && isFinite(input.moveX)) mx = clamp(input.moveX, -1, 1);
      else if (f.lastRawDir === 4 || f.lastRawDir === 1 || f.lastRawDir === 7) mx = -1;
      else if (f.lastRawDir === 6 || f.lastRawDir === 3 || f.lastRawDir === 9) mx = 1;

      if (typeof input.moveZ === 'number' && isFinite(input.moveZ)) mz = clamp(input.moveZ, -1, 1);
      else if (f.lastRawDir === 7 || f.lastRawDir === 8 || f.lastRawDir === 9) mz = -1;
      else if (f.lastRawDir === 1 || f.lastRawDir === 2 || f.lastRawDir === 3) mz = 1;

      var len = Math.hypot(mx, mz);
      if (len > 1) {
        mx /= len;
        mz /= len;
      }

      var speedX = f.stats.walkSpeed * (f.team === 'player' ? 1.12 : 0.85);
      var speedZ = speedX * zSpeedRatio;
      f.actor.vx = mx * speedX;
      f.actor.vz = mz * speedZ;

      if (mx > 0.05) {
        f.facing = 1;
        f.actor.facing = 1;
      } else if (mx < -0.05) {
        f.facing = -1;
        f.actor.facing = -1;
      }

      if (Math.abs(mx) > 0.05 || Math.abs(mz) > 0.05) {
        f.state = 'walk_f';
      } else {
        f.state = 'idle';
      }
    }

    function resolveMeleeMultiTargets() {
      var list = listCombatActors();
      var pending = [];

      for (var i = 0; i < list.length; i++) {
        var atk = list[i];
        if (atk.hp <= 0 || atk.state !== 'attack') continue;
        var hitBox = getMeleeHitboxWorld(atk);
        if (!hitBox) continue;

        for (var j = 0; j < list.length; j++) {
          var def = list[j];
          if (def.id === atk.id || def.team === atk.team || def.hp <= 0 || def.state === 'ko') continue;
          if (hasMoveHitTarget(atk, def.id)) continue;

          var hurtBox = worldBoxFromLocal(def.actor, getActiveHurtboxLocal(def));
          if (!boxesOverlap(hitBox, hurtBox, true, def.actor.zHalf, true)) continue;

          var res = resolveAttackHit(atk, def, atk.move, {
            defenderRelDir: def.lastRelDir,
            checkZ: true,
            strictZDepth: true,
            allowBlock: def.team === 'player'
          });
          if (res.outcome !== 'whiff') {
            pending.push({ atk: atk, def: def, skill: atk.move, res: res });
          }
        }
      }

      for (var p = 0; p < pending.length; p++) {
        var item = pending[p];
        if (item.def.hp <= 0 || hasMoveHitTarget(item.atk, item.def.id)) continue;
        recordMoveHitTarget(item.atk, item.def.id);
        item.atk.hasConnected = true;
        var grantMeter = item.atk.team === 'player' ? true : false;
        applyCombatOutcome(item.atk, item.def, item.skill, item.res, null, Object.assign({}, outcomeCtx, {
          grantAttackerMeter: grantMeter
        }));
        if (item.atk.team === 'player' && item.atk.comboDisplay > maxCombo) {
          maxCombo = item.atk.comboDisplay;
        }
        if (item.def.hp <= 0) {
          markActorDefeated(item.atk, item.def);
        } else {
          maybeEmitBossPhase(item.def);
        }
      }
    }

    function stepPickups() {
      if (pickups.length === 0) return;
      var players = getPlayers();
      for (var i = pickups.length - 1; i >= 0; i--) {
        var pk = pickups[i];
        pk.ttlFrames -= 1;
        if (pk.ttlFrames <= 0) {
          pickups.splice(i, 1);
          continue;
        }
        var consumed = false;
        for (var p = 0; p < players.length; p++) {
          var pl = players[p];
          if (pl.hp <= 0) continue;
          var dz = Math.abs(pl.actor.z - pk.z);
          var dx = Math.abs(pl.actor.x - pk.x);
          var dy = Math.abs(pl.actor.y - pk.y);
          if (dz <= pk.zDepth && dx <= pl.actor.halfW + pk.radius && dy <= 90) {
            if (pk.kind === 'heal') {
              pl.hp = Math.min(pl.maxHp, pl.hp + pk.value);
              pl.damageLagHp = Math.max(pl.damageLagHp, pl.hp);
            } else {
              addActorMeter(pl, pk.value);
            }
            emit('pickup', {
              id: pk.id, kind: pk.kind, value: pk.value,
              actorId: pl.id, x: pk.x, y: pk.y, z: pk.z
            });
            consumed = true;
            break;
          }
        }
        if (consumed) pickups.splice(i, 1);
      }
    }

    function spawnZoneWave(zone, waveIdx) {
      var wave = zone.waves[waveIdx];
      if (!wave) return;
      var enemies = Array.isArray(wave.enemies) ? wave.enemies : [];
      for (var i = 0; i < enemies.length; i++) {
        spawnActor(Object.assign({}, enemies[i], { team: 'enemy' }));
      }
      var wavePickups = Array.isArray(wave.pickups) ? wave.pickups : [];
      for (var j = 0; j < wavePickups.length; j++) {
        spawnPickup(wavePickups[j]);
      }
      emit('wave_spawned', { zoneId: zone.id, waveIndex: waveIdx, count: enemies.length });
    }

    function stepZones() {
      if (zones.length === 0) return;
      var primary = getPrimaryPlayer();
      var livingEnemies = getLivingEnemies();

      if (activeZoneIndex === -1) {
        for (var i = 0; i < zones.length; i++) {
          var z = zones[i];
          if (z.cleared || z.active) continue;
          if (primary && primary.actor.x >= z.triggerX) {
            z.active = true;
            z.waveIndex = 0;
            activeZoneIndex = i;
            lockMinX = z.lockMinX;
            lockMaxX = z.lockMaxX;
            world.setHorizontalBounds(lockMinX, lockMaxX);
            emit('zone_locked', { zoneId: z.id, name: z.name, lockMinX: lockMinX, lockMaxX: lockMaxX });
            spawnZoneWave(z, 0);
            break;
          }
        }
      } else {
        var curZone = zones[activeZoneIndex];
        if (livingEnemies.length === 0) {
          if (curZone.waveIndex + 1 < curZone.waves.length) {
            curZone.waveIndex += 1;
            spawnZoneWave(curZone, curZone.waveIndex);
          } else {
            curZone.active = false;
            curZone.cleared = true;
            activeZoneIndex = -1;
            lockMinX = 0;
            lockMaxX = stageWidth;
            world.setHorizontalBounds(0, stageWidth);
            emit('zone_cleared', { zoneId: curZone.id, name: curZone.name });
          }
        }
      }

      // 判断全部区域是否清空通关
      var allCleared = zones.every(function (z) { return z.cleared; });
      if (allCleared && getLivingEnemies().length === 0 && phase === 'fighting') {
        phase = 'victory';
        emit('stage_cleared', { score: score, kills: kills, maxCombo: maxCombo, frame: frame });
      }
    }

    function updateCamera() {
      var primary = getPrimaryPlayer();
      if (!primary) return;
      var targetCam;
      if (activeZoneIndex >= 0) {
        targetCam = clamp(lockMinX, 0, Math.max(0, stageWidth - viewWidth));
      } else {
        targetCam = clamp(primary.actor.x - viewWidth * 0.36, 0, Math.max(0, stageWidth - viewWidth));
      }
      camX += (targetCam - camX) * 0.16;
      if (Math.abs(targetCam - camX) < 0.5) camX = targetCam;
    }

    function stepFrame(playerInput, enemyInputs) {
      frame += 1;
      frameEvents = [];

      var all = listCombatActors();
      var primary = getPrimaryPlayer();
      var inputMap = new Map();
      var rawBuffers = new Map();
      var spEdges = new Map();
      var cachedEnemyState = (typeof enemyInputs === 'function') ? getState() : null;

      for (var i = 0; i < all.length; i++) {
        var f = all[i];
        stepDamageLag(f);
        var inp = null;
        if (f.team === 'player' && primary && f.id === primary.id) {
          inp = playerInput || { rawDir: 5, buttons: [] };
        } else if (enemyInputs && typeof enemyInputs === 'object' && enemyInputs[f.id]) {
          inp = enemyInputs[f.id];
        } else if (cachedEnemyState && f.team === 'enemy' && f.hp > 0) {
          inp = enemyInputs(cachedEnemyState, f);
        } else {
          inp = { rawDir: 5, buttons: [] };
        }
        inputMap.set(f.id, inp);

        // 剥离清版控制键（JUMP/SP）后推入格斗环形缓冲，并独立检测 QUICK_SP 按下边沿防长按连发
        var rawBtns = Array.isArray(inp.buttons) ? inp.buttons : [];
        var rawSp = !!inp.quickSpecial || rawBtns.indexOf('SP') >= 0 || rawBtns.indexOf('QUICK_SP') >= 0;
        spEdges.set(f.id, rawSp && !prevQuickSp.get(f.id));
        prevQuickSp.set(f.id, rawSp);
        var combatBtns = rawBtns.filter(function (b) { return b !== 'JUMP' && b !== 'SP' && b !== 'QUICK_SP'; });
        var fr = f.inputBuffer.pushFrame({ rawDir: inp.rawDir, buttons: combatBtns, facing: f.facing });
        f.lastRawDir = fr.rawDir;
        f.lastRelDir = fr.relDir;
        rawBuffers.set(f.id, fr);
      }

      // 顿帧 / 超闪期间继续缓存按键（含 QUICK_SP 边沿）
      if (superFlashFrames > 0 || hitstop > 0) {
        all.forEach(function (f) {
          var q = hitstopQueued.get(f.id);
          var fr = rawBuffers.get(f.id);
          if (q && fr) {
            for (var bi = 0; bi < fr.pressed.length; bi++) q[fr.pressed[bi]] = true;
            if (spEdges.get(f.id)) q.QUICK_SP = true;
          }
        });
        if (superFlashFrames > 0) superFlashFrames -= 1;
        else hitstop -= 1;
        return { frame: frame, events: frameEvents.slice(), state: getState() };
      }

      all.forEach(function (f) {
        var q = hitstopQueued.get(f.id);
        var fr = rawBuffers.get(f.id);
        if (!q || !fr) return;
        var qKeys = Object.keys(q);
        for (var qi = 0; qi < qKeys.length; qi++) {
          var k = qKeys[qi];
          if (k === 'QUICK_SP') {
            spEdges.set(f.id, true);
            continue;
          }
          if (!fr.pressedSet[k]) {
            fr.pressed.push(k);
            fr.pressedSet[k] = true;
          }
        }
        hitstopQueued.set(f.id, {});
      });

      if (phase === 'fighting') {
        for (var s = 0; s < all.length; s++) {
          var actor = all[s];
          var inpObj = inputMap.get(actor.id) || {};
          if (actor.hp > 0) {
            var wantQuickSp = !!spEdges.get(actor.id);
            tryTriggerActorSkill(actor, {
              frame: frame,
              isBelt: true,
              canCancel: actor.state === 'attack',
              quickSpecial: wantQuickSp,
              quickSpecialMeterCost: quickSpecialMeterCost,
              emit: emit,
              onSuperFlash: onSuperFlash
            });
          }
          stepBrawlerMove(actor, inpObj);
        }
      }

      // 记录起跳态供落地恢复
      var wasAirMap = {};
      all.forEach(function (f) { wasAirMap[f.id] = !f.actor.grounded; });
      world.step(FIXED_DT);
      all.forEach(function (f) {
        if (wasAirMap[f.id] && f.actor.grounded) {
          f.actor.vx = 0;
          if (f.state === 'jump' || (f.state === 'attack' && f.move && f.move.airOk)) {
            f.move = null;
            f.moveFrame = 0;
            f.hasConnected = false;
            clearMoveHitSet(f);
            f.state = 'idle';
            f.stateFrame = 0;
          } else if (f.state === 'hitstun') {
            f.state = 'knockdown';
            f.stateFrame = 0;
            f.stateTimer = Math.round(DEFAULT_KNOCKDOWN_FRAMES * DEFAULT_HIT_GRAVITY_FACTOR);
          }
        }
      });

      if (phase === 'fighting') {
        projectiles = stepProjectilePool({
          projectiles: projectiles,
          frame: frame,
          minX: lockMinX,
          maxX: lockMaxX,
          useTeams: true,
          strictZ: true,
          singleHitPerTarget: true,
          piercingPerWave: true,
          allowBlock: function (def) { return def.team === 'player'; },
          findById: function (id) { return actorsMap.get(id) || null; },
          getTargetsFor: function (pr) {
            return listCombatActors().filter(function (a) { return a.team !== pr.team && a.hp > 0; });
          },
          emit: emit,
          onHit: function (atk, def, skillSpec, res, pr) {
            applyCombatOutcome(atk, def, skillSpec, res, { x: pr.x, y: pr.y }, Object.assign({}, outcomeCtx, {
              grantAttackerMeter: atk.team === 'player',
              isProjectile: true
            }));
            if (atk.team === 'player' && atk.comboDisplay > maxCombo) {
              maxCombo = atk.comboDisplay;
            }
            // 敌人飞行道具打中玩家即消耗，玩家波动穿透同纵深杂兵
            if (atk.team !== 'player') {
              pr.hitsLeft = 0;
            }
            if (def.hp <= 0) {
              markActorDefeated(atk, def);
            } else {
              maybeEmitBossPhase(def);
            }
          }
        });

        resolveMeleeMultiTargets();
        stepPickups();

        // 清理 KO 超时敌军实体
        var toRemove = [];
        actorsMap.forEach(function (f, id) {
          if (f.team === 'enemy' && f.state === 'ko' && f.koTimer >= enemyKoDespawnFrames) {
            toRemove.push(id);
          }
        });
        for (var r = 0; r < toRemove.length; r++) {
          actorsMap.delete(toRemove[r]);
          hitstopQueued.delete(toRemove[r]);
          prevQuickSp.delete(toRemove[r]);
          world.removeActor(toRemove[r]);
        }

        stepZones();

        // 判负检查
        var alivePlayers = getPlayers().filter(function (p) { return p.hp > 0; });
        if (getPlayers().length > 0 && alivePlayers.length === 0 && phase === 'fighting') {
          phase = 'gameover';
          emit('game_over', { score: score, kills: kills, maxCombo: maxCombo, frame: frame });
        }
      }

      updateCamera();
      return { frame: frame, events: frameEvents.slice(), state: getState() };
    }

    function getState() {
      var sortedActors = world.getDepthSortedActors();
      var snapActors = [];
      for (var i = 0; i < sortedActors.length; i++) {
        var f = actorsMap.get(sortedActors[i].id);
        if (f) snapActors.push(snapshotCombatActor(f));
      }
      var player = snapActors.find(function (a) { return a.team === 'player'; }) || null;
      var boss = snapActors.find(function (a) { return a.team === 'enemy' && a.role === 'boss' && a.hp > 0; }) || null;
      var curZone = activeZoneIndex >= 0 ? zones[activeZoneIndex] : null;
      var clearedCount = zones.filter(function (z) { return z.cleared; }).length;
      return {
        frame: frame,
        phase: phase,
        stageWidth: stageWidth,
        stageHeight: stageHeight,
        viewWidth: viewWidth,
        minZ: minZ,
        maxZ: maxZ,
        camX: camX,
        lockMinX: lockMinX,
        lockMaxX: lockMaxX,
        zoneLocked: activeZoneIndex >= 0,
        activeZoneId: curZone ? curZone.id : '',
        activeZoneName: curZone ? curZone.name : '',
        zonesCleared: clearedCount,
        zonesTotal: zones.length,
        showGoArrow: activeZoneIndex === -1 && phase === 'fighting' && clearedCount < zones.length,
        score: score,
        kills: kills,
        maxCombo: maxCombo,
        hitstop: hitstop,
        superFlashFrames: superFlashFrames,
        superFlashOwner: superFlashOwner,
        player: player,
        boss: boss,
        actors: snapActors,
        pickups: pickups.map(function (p) { return Object.assign({}, p); }),
        projectiles: projectiles.map(function (p) {
          return {
            id: p.id, ownerId: p.ownerId, team: p.team, x: p.x, y: p.y, z: p.z,
            radius: p.radius, facing: p.facing, style: p.style, color: p.color, hitsLeft: p.hitsLeft
          };
        }),
        events: frameEvents.slice()
      };
    }

    return {
      FIXED_DT: FIXED_DT,
      stepFrame: stepFrame,
      getState: getState,
      getSnapshot: getState,
      spawnActor: spawnActor,
      spawnPickup: spawnPickup,
      getWorld: function () { return world; },
      getActors: function () { return listCombatActors(); },
      getDepthSortedActors: function () { return world.getDepthSortedActors(); },
      getActorById: function (id) { return actorsMap.get(String(id)) || null; },
      rng: rng
    };
  }

  return {
    FIXED_DT: FIXED_DT,
    DEFAULT_STAGE_WIDTH: DEFAULT_STAGE_WIDTH,
    worldBoxFromLocal: worldBoxFromLocal,
    boxesOverlap: boxesOverlap,
    resolveAttackHit: resolveAttackHit,
    canSkillCancelInto: canSkillCancelInto,
    createMulberry32: createMulberry32,
    createFighterMatch: createFighterMatch,
    createBrawlerSession: createBrawlerSession
  };
});
