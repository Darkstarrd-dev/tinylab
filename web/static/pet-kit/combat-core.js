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

  function boxesOverlap(a, b, checkZ, defenderZHalf) {
    if (!a || !b) return false;
    if (a.right <= b.left || b.right <= a.left) return false;
    if (a.top <= b.bottom || b.top <= a.bottom) return false;
    if (checkZ) {
      var dz = Math.abs(num(a.z, 0) - num(b.z, 0));
      var maxZ = Math.max(0, num(a.zDepth, DEFAULT_Z_DEPTH)) + Math.max(0, num(defenderZHalf, 0));
      if (dz > maxZ) return false;
    }
    return true;
  }

  function circleIntersectsBox(cx, cy, r, box, z, zDepth, defenderZHalf, checkZ) {
    if (!box) return false;
    if (checkZ) {
      var dz = Math.abs(num(z, 0) - num(box.z, 0));
      if (dz > Math.max(0, num(zDepth, DEFAULT_Z_DEPTH)) + Math.max(0, num(defenderZHalf, 0))) {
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
      var defZHalf = defender && defender.actor ? num(defender.actor.zHalf, 0) : num(defender && defender.zHalf, 0);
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
    if (level !== 'throw' && canDefendState && holdingBack) {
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

    function createFighter(slot, profile, startX, facing) {
      var pushbox = profile.combat.pushbox || { w: 56, h: 120 };
      var actor = world.addActor({
        id: slot,
        x: startX,
        y: 0,
        z: 0,
        halfW: Math.max(16, pushbox.w / 2),
        height: Math.max(60, pushbox.h),
        zHalf: Math.max(12, num(profile.combat.zDepthDefault, DEFAULT_Z_DEPTH)),
        facing: facing,
        grounded: true,
        mass: Math.max(0.6, num(profile.stats.weight, 1))
      });
      var maxHp = Math.max(400, Math.round(num(profile.stats.maxHp, 1000)));
      var maxMeter = Math.max(50, Math.round(num(profile.stats.maxMeter, 100)));
      return {
        slot: slot,
        id: slot,
        name: (profile.persona && profile.persona.defaultName) || profile.displayName || slot.toUpperCase(),
        archetype: (profile.combat && profile.combat.archetype) || 'shoto',
        profile: profile,
        stats: profile.stats,
        combat: profile.combat,
        skills: profile.skills || [],
        actor: actor,
        facing: facing,
        hp: maxHp,
        maxHp: maxHp,
        damageLagHp: maxHp,
        meter: mode === 'training' ? maxMeter : 0,
        maxMeter: maxMeter,
        roundWins: 0,
        state: 'idle',
        stateFrame: 0,
        stateTimer: 0,
        move: null,
        moveFrame: 0,
        hasConnected: false,
        hitIds: {},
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
        inputBuffer: deps.InputCore.createInputBuffer({ capacity: 60, historyCapacity: 64 })
      };
    }

    var startOffset = Math.min(260, stageWidth * 0.22);
    var p1Start = Math.round(stageWidth / 2 - startOffset);
    var p2Start = Math.round(stageWidth / 2 + startOffset);
    var p1 = createFighter('p1', p1Profile, p1Start, 1);
    var p2 = createFighter('p2', p2Profile, p2Start, -1);

    function emit(type, payload) {
      if (frameEvents.length >= MAX_FRAME_EVENTS) return;
      var ev = Object.assign({ type: type, frame: frame }, payload || {});
      frameEvents.push(ev);
    }

    function addMeter(f, amount) {
      if (!amount || amount <= 0) return;
      f.meter = clamp(f.meter + amount, 0, f.maxMeter);
    }

    function resetFighterForRound(f, x, facing, preserveMeter) {
      f.actor.x = x;
      f.actor.y = 0;
      f.actor.z = 0;
      f.actor.vx = 0;
      f.actor.vy = 0;
      f.actor.vz = 0;
      f.actor.grounded = true;
      f.actor.facing = facing;
      f.facing = facing;
      f.hp = f.maxHp;
      f.damageLagHp = f.maxHp;
      if (mode === 'training') {
        f.meter = f.maxMeter;
      } else if (!preserveMeter) {
        f.meter = 0;
      }
      f.state = 'idle';
      f.stateFrame = 0;
      f.stateTimer = 0;
      f.move = null;
      f.moveFrame = 0;
      f.hasConnected = false;
      f.hitIds = {};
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
      resetFighterForRound(p1, p1Start, 1, preserveMeter);
      resetFighterForRound(p2, p2Start, -1, preserveMeter);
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
        p1.meter = p1.maxMeter;
        p2.meter = p2.maxMeter;
        phase = 'fighting';
        winner = '';
        roundEndTimer = 0;
      }
    }

    function startSkill(f, skill, cancelled) {
      var cost = Math.max(0, num(skill.meterCost, 0));
      f.meter = Math.max(0, f.meter - cost);
      var gainUse = skill.meterGain ? num(skill.meterGain.use, 0) : 0;
      if (cost === 0 && gainUse > 0) addMeter(f, gainUse);

      f.state = 'attack';
      f.stateFrame = 0;
      f.move = skill;
      f.moveFrame = 0;
      f.hasConnected = false;
      f.hitIds = {};
      f.hitWindowIdx = 0;
      f.armorHitConsumed = false;
      f.projectileSpawned = false;
      f.lastSkillName = skill.name || skill.id;
      f.lastSkillFrame = frame;
      f.crouching = !!skill.crouchOnly;

      if (f.actor.grounded) {
        f.actor.vx = 0;
      }
      idleSinceAction = 0;

      emit('skill_start', {
        slot: f.slot,
        skillId: skill.id,
        skillName: skill.name || skill.id,
        category: skill.category || 'normal',
        cancelled: !!cancelled,
        x: f.actor.x,
        y: f.actor.y,
        facing: f.facing,
        color: (skill.fx && skill.fx.color) || '#ffffff',
        fxType: (skill.fx && skill.fx.type) || 'impact'
      });

      if (skill.category === 'super') {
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
    }

    function tryTriggerSkill(f, canCancel) {
      if (canCancel && f.state === 'attack' && f.move && f.hasConnected) {
        var cancelSkill = deps.InputCore.matchCommands(f.inputBuffer, f.skills, {
          meter: f.meter,
          grounded: f.actor.grounded,
          isCrouching: isDownDir(f.lastRelDir),
          negativeEdge: true,
          consume: true,
          filter: function (cand) {
            return canSkillCancelInto(f.move, cand);
          }
        });
        if (cancelSkill) {
          startSkill(f, cancelSkill, true);
          return true;
        }
        return false;
      }

      var canAct = f.actor.grounded
        ? (f.state === 'idle' || f.state === 'walk_f' || f.state === 'walk_b' || f.state === 'crouch' || f.state === 'dash_f')
        : (f.state === 'jump');

      if (!canAct) return false;
      var skill = deps.InputCore.matchCommands(f.inputBuffer, f.skills, {
        meter: f.meter,
        grounded: f.actor.grounded,
        isCrouching: isDownDir(f.lastRelDir),
        negativeEdge: true,
        consume: true
      });
      if (skill) {
        startSkill(f, skill, false);
        return true;
      }
      return false;
    }

    function spawnProjectile(owner, skill) {
      var pSpec = skill.projectile;
      if (!pSpec) return;
      projectileSeq += 1;
      var off = pSpec.spawnOffset || { x: 56, y: -92 };
      var px = owner.actor.x + owner.facing * num(off.x, 56);
      var py = owner.actor.y + Math.max(20, -num(off.y, -92));
      var radius = Math.max(8, num(pSpec.radius, 24));
      var speed = Math.max(60, num(pSpec.speed, 500));
      var hits = Math.max(1, Math.floor(num(pSpec.hits, 1)));
      var proj = {
        id: 'proj-' + projectileSeq,
        ownerSlot: owner.slot,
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
        zDepth: num(skill.hit && skill.hit.zDepth, owner.combat.zDepthDefault || DEFAULT_Z_DEPTH),
        color: pSpec.color || '#58b7ff',
        style: pSpec.style || 'energy-orb',
        skillSpec: skill
      };
      projectiles.push(proj);
      emit('projectile_spawn', {
        id: proj.id,
        slot: owner.slot,
        x: proj.x,
        y: proj.y,
        style: proj.style,
        color: proj.color,
        radius: proj.radius,
        facing: proj.facing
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
      f.stateFrame += 1;
      if (f.invulnFrames > 0) f.invulnFrames -= 1;
      if (f.flashFrames > 0) f.flashFrames -= 1;
      if (f.comboTimer > 0) {
        f.comboTimer -= 1;
        if (f.comboTimer === 0 && f.state !== 'hitstun') {
          f.comboCount = 0;
        }
      }

      if (phase !== 'fighting') {
        if (f.actor.grounded) f.actor.vx *= 0.85;
        return;
      }

      // 攻击状态推进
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
          spawnProjectile(f, f.move);
        }

        // 多段近战窗口索引刷新
        if (f.move.multiHit && f.move.multiHit.count > 1 && f.moveFrame >= timing.startup && f.moveFrame < timing.startup + timing.active) {
          var interval = Math.max(2, Math.floor(num(f.move.multiHit.interval, 5)));
          var rel = f.moveFrame - timing.startup;
          var winIdx = Math.min(f.move.multiHit.count - 1, Math.floor(rel / interval));
          if (winIdx > f.hitWindowIdx) {
            f.hitWindowIdx = winIdx;
            f.hitIds = {};
          }
        }

        // 地面招式位移摩擦
        if (f.actor.grounded && !(f.move.movement && f.moveFrame <= timing.startup + timing.active)) {
          f.actor.vx *= 0.82;
        }

        if (f.moveFrame >= timing.total) {
          f.move = null;
          f.moveFrame = 0;
          f.hasConnected = false;
          f.hitIds = {};
          f.hitWindowIdx = 0;
          f.armorHitConsumed = false;
          f.projectileSpawned = false;
          if (f.actor.grounded) {
            f.crouching = isDownDir(f.lastRelDir);
            f.state = f.crouching ? 'crouch' : 'idle';
          } else {
            f.state = 'jump';
          }
          f.stateFrame = 0;
        }
        return;
      }

      if (f.state === 'hitstun') {
        if (f.actor.grounded) f.actor.vx *= 0.84;
        f.stateTimer -= 1;
        if (f.stateTimer <= 0 && f.actor.grounded) {
          f.comboCount = 0;
          opp.comboDisplay = 0;
          opp.comboDamage = 0;
          f.crouching = isDownDir(f.lastRelDir);
          f.state = f.crouching ? 'crouch' : 'idle';
          f.stateFrame = 0;
        }
        return;
      }

      if (f.state === 'blockstun') {
        if (f.actor.grounded) f.actor.vx *= 0.82;
        f.stateTimer -= 1;
        if (f.stateTimer <= 0) {
          f.crouching = isDownDir(f.lastRelDir);
          f.state = f.crouching ? 'crouch' : 'idle';
          f.stateFrame = 0;
        }
        return;
      }

      if (f.state === 'knockdown') {
        f.actor.vx *= 0.78;
        if (f.actor.grounded) {
          f.stateTimer -= 1;
          if (f.stateTimer <= 0) {
            f.state = 'wakeup';
            f.stateFrame = 0;
            f.stateTimer = DEFAULT_WAKEUP_FRAMES;
            f.invulnFrames = DEFAULT_WAKEUP_INVULN;
            f.comboCount = 0;
            opp.comboDisplay = 0;
            opp.comboDamage = 0;
          }
        }
        return;
      }

      if (f.state === 'wakeup') {
        f.actor.vx = 0;
        f.stateTimer -= 1;
        if (f.stateTimer <= 0) {
          f.crouching = false;
          f.state = 'idle';
          f.stateFrame = 0;
        }
        return;
      }

      if (f.state === 'dash_f') {
        f.actor.vx = f.facing * f.stats.dashSpeed;
        f.stateTimer -= 1;
        if (isUpDir(f.lastRelDir) && f.actor.grounded) {
          f.state = 'jump';
          f.stateFrame = 0;
          f.actor.vy = f.stats.jumpVelocity;
          f.actor.grounded = false;
          return;
        }
        if (f.stateTimer <= 0 || isBackDir(f.lastRelDir)) {
          f.state = 'idle';
          f.stateFrame = 0;
          f.actor.vx = 0;
        }
        return;
      }

      if (f.state === 'dash_b') {
        f.actor.vx = -f.facing * (f.stats.backWalkSpeed * 1.9);
        f.stateTimer -= 1;
        if (f.stateTimer <= 0) {
          f.state = 'idle';
          f.stateFrame = 0;
          f.actor.vx = 0;
        }
        return;
      }

      if (f.state === 'jump') {
        return;
      }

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

    function applyHitResult(attacker, defender, skillSpec, res, isProjectile) {
      if (!res || res.outcome === 'whiff') return false;
      idleSinceAction = 0;

      var hitX = (attacker.actor.x + defender.actor.x) / 2;
      var hitY = Math.max(defender.actor.y + 56, (defender.actor.y + 92));
      if (isProjectile && typeof isProjectile === 'object') {
        hitX = isProjectile.x;
        hitY = isProjectile.y;
      }

      addMeter(attacker, res.attackerMeterGain);
      addMeter(defender, res.defenderMeterGain);

      if (res.outcome === 'block') {
        defender.hp = Math.max(0, defender.hp - res.chip);
        defender.state = 'blockstun';
        defender.stateFrame = 0;
        defender.stateTimer = res.blockstun;
        defender.crouching = !!res.crouchBlock;
        defender.actor.vx = attacker.facing * res.knockback.vx;
        hitstop = Math.max(hitstop, res.hitstop);
        emit('block', {
          attacker: attacker.slot,
          defender: defender.slot,
          x: hitX,
          y: hitY,
          chip: res.chip,
          level: res.level,
          skillName: skillSpec.name || skillSpec.id,
          hitstop: res.hitstop
        });
        return true;
      }

      if (res.outcome === 'armor') {
        defender.hp = Math.max(1, defender.hp - res.damage);
        defender.armorHitConsumed = true;
        defender.flashFrames = 6;
        hitstop = Math.max(hitstop, res.hitstop);
        emit('armor', {
          attacker: attacker.slot,
          defender: defender.slot,
          x: hitX,
          y: hitY,
          damage: res.damage,
          skillName: skillSpec.name || skillSpec.id
        });
        return true;
      }

      // 真实命中
      defender.hp = Math.max(0, defender.hp - res.damage);
      defender.comboCount += 1;
      defender.comboTimer = 45;
      attacker.comboDisplay = defender.comboCount;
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

      hitstop = Math.max(hitstop, res.hitstop);
      emit('hit', {
        attacker: attacker.slot,
        defender: defender.slot,
        x: hitX,
        y: hitY,
        damage: res.damage,
        level: res.level,
        combo: defender.comboCount,
        knockdown: !!res.knockdown,
        skillName: skillSpec.name || skillSpec.id,
        color: (skillSpec.fx && skillSpec.fx.color) || '#ffd166',
        fxType: (skillSpec.fx && skillSpec.fx.type) || 'impact',
        hitstop: res.hitstop,
        isThrow: res.level === 'throw'
      });
      return true;
    }

    function getMeleeHitboxWorld(f) {
      if (f.state !== 'attack' || !f.move || !f.move.hit || !f.move.hit.hitbox) return null;
      var timing = getMoveTiming(f.move);
      if (f.moveFrame < timing.startup || f.moveFrame >= timing.startup + timing.active) return null;
      var zDepth = num(f.move.hit.zDepth, f.combat.zDepthDefault || DEFAULT_Z_DEPTH);
      return worldBoxFromLocal(f.actor, f.move.hit.hitbox, zDepth);
    }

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

      // 拆投弹开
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
      if (checkThrowTech()) return;

      var h1 = getMeleeHitboxWorld(p1);
      var h2 = getMeleeHitboxWorld(p2);
      var b1 = worldBoxFromLocal(p1.actor, getActiveHurtboxLocal(p1));
      var b2 = worldBoxFromLocal(p2.actor, getActiveHurtboxLocal(p2));

      var pending = [];

      if (h1 && !p1.hitIds[p2.slot] && boxesOverlap(h1, b2, true, p2.actor.zHalf)) {
        var r1 = resolveAttackHit(p1, p2, p1.move, { defenderRelDir: p2.lastRelDir, checkZ: true });
        if (r1.outcome !== 'whiff') {
          pending.push({ atk: p1, def: p2, skill: p1.move, res: r1 });
        }
      }
      if (h2 && !p2.hitIds[p1.slot] && boxesOverlap(h2, b1, true, p1.actor.zHalf)) {
        var r2 = resolveAttackHit(p2, p1, p2.move, { defenderRelDir: p1.lastRelDir, checkZ: true });
        if (r2.outcome !== 'whiff') {
          pending.push({ atk: p2, def: p1, skill: p2.move, res: r2 });
        }
      }

      for (var i = 0; i < pending.length; i++) {
        var item = pending[i];
        item.atk.hitIds[item.def.slot] = true;
        item.atk.hasConnected = true;
        applyHitResult(item.atk, item.def, item.skill, item.res, false);
      }
    }

    function stepProjectiles() {
      if (projectiles.length === 0) return;

      // 推进位置
      for (var i = 0; i < projectiles.length; i++) {
        var p = projectiles[i];
        p.x += p.vx * FIXED_DT;
        p.ttlFrames -= 1;
      }

      // 双方飞行道具碰撞互消
      for (var a = 0; a < projectiles.length; a++) {
        var pa = projectiles[a];
        if (pa.hitsLeft <= 0 || pa.ttlFrames <= 0) continue;
        for (var b = a + 1; b < projectiles.length; b++) {
          var pb = projectiles[b];
          if (pb.hitsLeft <= 0 || pb.ttlFrames <= 0) continue;
          if (pa.ownerSlot === pb.ownerSlot) continue;
          var dx = pa.x - pb.x;
          var dy = pa.y - pb.y;
          var rr = pa.radius + pb.radius;
          if ((dx * dx + dy * dy) <= rr * rr) {
            var cancel = Math.min(pa.hitsLeft, pb.hitsLeft);
            pa.hitsLeft -= cancel;
            pb.hitsLeft -= cancel;
            emit('projectile_clash', {
              x: (pa.x + pb.x) / 2,
              y: (pa.y + pb.y) / 2,
              colorA: pa.color,
              colorB: pb.color
            });
          }
        }
      }

      // 命中角色 Hurtbox
      for (var k = 0; k < projectiles.length; k++) {
        var pr = projectiles[k];
        if (pr.hitsLeft <= 0 || pr.ttlFrames <= 0) continue;
        if (pr.x < -120 || pr.x > stageWidth + 120) {
          pr.ttlFrames = 0;
          continue;
        }
        if (frame - pr.lastHitFrame < pr.hitCooldown) continue;
        var attacker = pr.ownerSlot === 'p1' ? p1 : p2;
        var defender = pr.ownerSlot === 'p1' ? p2 : p1;
        var defBox = worldBoxFromLocal(defender.actor, getActiveHurtboxLocal(defender));
        if (circleIntersectsBox(pr.x, pr.y, pr.radius, defBox, pr.z, pr.zDepth, defender.actor.zHalf, true)) {
          var res = resolveAttackHit(attacker, defender, pr.skillSpec, {
            defenderRelDir: defender.lastRelDir,
            attackerZ: pr.z,
            checkZ: true
          });
          if (res.outcome !== 'whiff') {
            pr.hitsLeft -= 1;
            pr.lastHitFrame = frame;
            applyHitResult(attacker, defender, pr.skillSpec, res, pr);
          }
        }
      }

      projectiles = projectiles.filter(function (item) {
        return item.hitsLeft > 0 && item.ttlFrames > 0;
      });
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
        round: roundNumber,
        winner: roundWinner,
        reason: reason,
        p1Wins: p1.roundWins,
        p2Wins: p2.roundWins
      });

      if (p1.roundWins >= roundsToWin || p2.roundWins >= roundsToWin) {
        phase = 'match_end';
        winner = p1.roundWins > p2.roundWins ? 'p1' : (p2.roundWins > p1.roundWins ? 'p2' : 'draw');
        emit('match_end', { winner: winner, p1Wins: p1.roundWins, p2Wins: p2.roundWins });
      }
    }

    function stepFrame(p1Input, p2Input) {
      frame += 1;
      frameEvents = [];

      // 滞后扣血红条平滑追赶
      [p1, p2].forEach(function (f) {
        if (f.damageLagHp > f.hp) {
          f.damageLagHp = Math.max(f.hp, f.damageLagHp - Math.max(2, (f.damageLagHp - f.hp) * 0.08));
        } else {
          f.damageLagHp = f.hp;
        }
      });

      // Step 2 预处理：即使在超级闪光/打击顿帧中仍持续缓冲玩家输入！
      var in1 = p1Input || { rawDir: 5, buttons: [] };
      var in2 = p2Input || { rawDir: 5, buttons: [] };
      var b1 = p1.inputBuffer.pushFrame({ rawDir: in1.rawDir, buttons: in1.buttons, facing: p1.facing });
      var b2 = p2.inputBuffer.pushFrame({ rawDir: in2.rawDir, buttons: in2.buttons, facing: p2.facing });
      p1.lastRawDir = b1.rawDir;
      p1.lastRelDir = b1.relDir;
      p2.lastRawDir = b2.rawDir;
      p2.lastRelDir = b2.relDir;

      // Step 1：超级闪光或打击顿帧冻结角色动作与物理，暂存期间新按下的按键以防解冻首帧漏触发
      if (superFlashFrames > 0 || hitstop > 0) {
        for (var i1 = 0; i1 < b1.pressed.length; i1++) hitstopQueued.p1[b1.pressed[i1]] = true;
        for (var i2 = 0; i2 < b2.pressed.length; i2++) hitstopQueued.p2[b2.pressed[i2]] = true;
        if (superFlashFrames > 0) superFlashFrames -= 1;
        else hitstop -= 1;
        return { frame: frame, events: frameEvents.slice(), state: getState() };
      }

      // 合并刚刚在顿帧/超闪期间缓冲的新按下按键至当前解冻首帧
      [
        { slot: 'p1', fr: b1 },
        { slot: 'p2', fr: b2 }
      ].forEach(function (pair) {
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
        // Step 3：先检查取消链与新招触发
        tryTriggerSkill(p1, p1.state === 'attack');
        tryTriggerSkill(p2, p2.state === 'attack');

        stepFighterState(p1, p2);
        stepFighterState(p2, p1);
      } else if (phase === 'round_end') {
        roundEndTimer -= 1;
        if (roundEndTimer <= 0) {
          roundNumber += 1;
          resetRound(true);
        }
      }

      // Step 4：ActorWorld side2d 物理推进与防穿透分离
      var wasAir1 = !p1.actor.grounded;
      var wasAir2 = !p2.actor.grounded;
      world.step(FIXED_DT);

      [
        { f: p1, wasAir: wasAir1 },
        { f: p2, wasAir: wasAir2 }
      ].forEach(function (pair) {
        var f = pair.f;
        if (pair.wasAir && f.actor.grounded) {
          f.actor.vx = 0;
          if (f.state === 'jump' || (f.state === 'attack' && f.move && f.move.airOk)) {
            f.move = null;
            f.moveFrame = 0;
            f.hasConnected = false;
            f.hitIds = {};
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

      // 地面自由态自动面向彼此
      updateFacing(p1, p2);
      updateFacing(p2, p1);

      if (phase === 'fighting') {
        // Step 5 & 6：飞行道具与近战判定
        stepProjectiles();
        resolveMeleePair();

        // Step 7：回合结束与 Training 自动回血回气
        if (mode === 'training') {
          p1.meter = p1.maxMeter;
          p2.meter = p2.maxMeter;
          var calm = (p1.state === 'idle' || p1.state === 'crouch' || p1.state === 'walk_f' || p1.state === 'walk_b') &&
                     (p2.state === 'idle' || p2.state === 'crouch' || p2.state === 'walk_f' || p2.state === 'walk_b');
          if (p1.hp <= 0 || p2.hp <= 0 || (calm && idleSinceAction >= DEFAULT_TRAINING_REFILL_FRAMES)) {
            p1.hp = p1.maxHp;
            p2.hp = p2.maxHp;
            p1.damageLagHp = p1.maxHp;
            p2.damageLagHp = p2.maxHp;
          }
        } else {
          if (roundTimerFrames > 0) roundTimerFrames -= 1;
          if (p1.hp <= 0 && p2.hp <= 0) {
            concludeRound('draw', 'ko');
          } else if (p1.hp <= 0) {
            concludeRound('p2', 'ko');
          } else if (p2.hp <= 0) {
            concludeRound('p1', 'ko');
          } else if (roundTimerFrames <= 0) {
            var r1 = p1.hp / p1.maxHp;
            var r2 = p2.hp / p2.maxHp;
            var tw = Math.abs(r1 - r2) < 1e-6 ? 'draw' : (r1 > r2 ? 'p1' : 'p2');
            concludeRound(tw, 'time_over');
          }
        }
      }

      return {
        frame: frame,
        events: frameEvents.slice(),
        state: getState()
      };
    }

    function snapshotFighter(f) {
      var hurtLocal = getActiveHurtboxLocal(f);
      var hurtWorld = worldBoxFromLocal(f.actor, hurtLocal);
      var hitWorld = getMeleeHitboxWorld(f);
      var pushW = f.actor.halfW * 2;
      var pushH = f.actor.height;
      var pushWorld = {
        left: f.actor.x - f.actor.halfW,
        right: f.actor.x + f.actor.halfW,
        bottom: f.actor.y,
        top: f.actor.y + pushH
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
        name: f.name,
        archetype: f.archetype,
        x: f.actor.x,
        y: f.actor.y,
        z: f.actor.z,
        vx: f.actor.vx,
        vy: f.actor.vy,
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
        displayAnim: resolveAnimForState(f),
        moveId: f.move ? f.move.id : '',
        moveName: f.move ? (f.move.name || f.move.id) : '',
        moveFrame: f.moveFrame,
        moveTotal: moveTiming ? moveTiming.total : 0,
        moveStartup: moveTiming ? moveTiming.startup : 0,
        movePhase: movePhase,
        hasConnected: f.hasConnected,
        invulnFrames: f.invulnFrames,
        flashFrames: f.flashFrames,
        comboDisplay: f.comboDisplay,
        comboDamage: f.comboDamage,
        comboCount: f.comboCount,
        lastSkillName: f.lastSkillName,
        lastSkillFrame: f.lastSkillFrame,
        boxes: {
          pushbox: pushWorld,
          hurtbox: hurtWorld,
          hitbox: hitWorld
        },
        inputHistory: f.inputBuffer.getHistory(14)
      };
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
        p1: snapshotFighter(p1),
        p2: snapshotFighter(p2),
        projectiles: projectiles.map(function (p) {
          return {
            id: p.id,
            ownerSlot: p.ownerSlot,
            x: p.x,
            y: p.y,
            z: p.z,
            radius: p.radius,
            facing: p.facing,
            style: p.style,
            color: p.color,
            hitsLeft: p.hitsLeft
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
      getFighters: function () { return { p1: p1, p2: p2 }; },
      getWorld: function () { return world; },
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
    createFighterMatch: createFighterMatch
  };
});
