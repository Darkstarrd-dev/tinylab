// web/pet-kit-debug.test.js — Zero-DOM headless deterministic tests for Phase 2 (pet-kit v0.5.0):
//   1. Runtime diagnostics & immutable edits:
//      - getAnimationSpec / SpriteClock isFallback true/false & requested/resolved names
//      - listAnimations track metadata & resolved sheet fileName
//      - applyProfileEdits immutability + validation (boxes & frameData)
//   2. createFighterMatch debug controls:
//      - forceSkill (ignoreMeter true/false, allowInterrupt, resetToGround, disabled actor, missing skill)
//      - setDistancePreset across all 5 presets + setPositions clamping
//      - setTrainingOptions (autoRefillHp: false + fixedHp -> real KO & non-lethal knockdown->wakeup, restore autoRefillHp -> refill)
//      - setOpponentEnabled(false/true) zero pushbox separation, attack->idle cleanup & zero ghost hits
//      - updateProfile hot-updates hitbox/pushbox/frameData (whiff -> hit, mid-attack live edit, invalid pushbox/NaN stats/alias isolation)
//   3. Exact frameAdvantage math:
//      - shoto-lp hit/block at moveFrame=4 and moveFrame=5 (exact defenderStun - attackerRecoveryLeft)
//      - shoto-hk blocked yields negative frameAdvantage
//      - projectile hit after recovery has attackerRecoveryLeft=0 & mid-flight updateProfile preserves attackerRecoveryLeft
//      - armor event yields armorActive=true and frameAdvantage = 0 - attackerRecoveryLeft
//      - invulnActive / invulnWindow during shoto-rising startup
//   4. createDummyController full matrix (both facing=+1 and facing=-1):
//      - stance stand / crouch / jump (airborne verified)
//      - guard: none / all / high_only / low_only / after_first (true combo, fake reset, self-hit non-arming) / random (no flicker)
//      - reversal: onBlock, onWakeup, onHit, facing=+1, and zero ghost reversal across KO round transitions
//      - mode: 'ai' outputs valid multi-frame movement/attack inputs
//   5. Layered Render2D.drawDebugBoxes isolation & backward compatibility:
//      - hitbox-only draws red strokes without green/yellow
//      - hurtbox + showAnchor + showFrameBorder draws green + cyan crosshair + dashed rect
//      - selectedBox draws 8 resize handles
//      - disabled p2 skipped cleanly; legacy showBoxes: true draws all three boxes
//
// Run: node web/pet-kit-debug.test.js
'use strict';

const assert = require('assert');
const PetKit = require('./static/pet-kit');

const { VERSION, Runtime, InputCore, CombatCore, AiBrain, Render2D } = PetKit;

let passed = 0;
let failures = 0;
function check(name, fn) {
  try {
    fn();
    passed++;
    console.log('  ok  ' + name);
  } catch (err) {
    failures++;
    console.error('FAIL  ' + name + ': ' + (err && err.stack || err));
  }
}

function mirrorDir(relDir, facing) {
  return InputCore.toRelativeDir(relDir, facing);
}

function makeMockCtx() {
  const ops = [];
  const state = {
    globalAlpha: 1,
    fillStyle: '',
    strokeStyle: '',
    lineWidth: 1,
    font: '',
    textAlign: '',
    textBaseline: '',
    lineDash: []
  };
  const ctx = {
    get globalAlpha() { return state.globalAlpha; },
    set globalAlpha(v) { state.globalAlpha = v; },
    get fillStyle() { return state.fillStyle; },
    set fillStyle(v) { state.fillStyle = v; },
    get strokeStyle() { return state.strokeStyle; },
    set strokeStyle(v) { state.strokeStyle = v; },
    get lineWidth() { return state.lineWidth; },
    set lineWidth(v) { state.lineWidth = v; },
    get font() { return state.font; },
    set font(v) { state.font = v; },
    get textAlign() { return state.textAlign; },
    set textAlign(v) { state.textAlign = v; },
    get textBaseline() { return state.textBaseline; },
    set textBaseline(v) { state.textBaseline = v; },
    save() { ops.push({ op: 'save' }); },
    restore() { ops.push({ op: 'restore' }); },
    setLineDash(arr) { state.lineDash = arr.slice(); ops.push({ op: 'setLineDash', arr: arr.slice() }); },
    beginPath() { ops.push({ op: 'beginPath' }); },
    moveTo(x, y) { ops.push({ op: 'moveTo', x, y, strokeStyle: state.strokeStyle }); },
    lineTo(x, y) { ops.push({ op: 'lineTo', x, y, strokeStyle: state.strokeStyle }); },
    arc(x, y, r) { ops.push({ op: 'arc', x, y, r, strokeStyle: state.strokeStyle, fillStyle: state.fillStyle }); },
    fill() { ops.push({ op: 'fill', fillStyle: state.fillStyle }); },
    stroke() { ops.push({ op: 'stroke', strokeStyle: state.strokeStyle, lineWidth: state.lineWidth }); },
    fillRect(x, y, w, h) { ops.push({ op: 'fillRect', x, y, w, h, fillStyle: state.fillStyle }); },
    strokeRect(x, y, w, h) { ops.push({ op: 'strokeRect', x, y, w, h, strokeStyle: state.strokeStyle, lineWidth: state.lineWidth, lineDash: state.lineDash.slice() }); },
    fillText(text, x, y) { ops.push({ op: 'fillText', text, x, y, fillStyle: state.fillStyle }); },
    strokeText(text, x, y) { ops.push({ op: 'strokeText', text, x, y, strokeStyle: state.strokeStyle }); },
    createLinearGradient() { return { addColorStop() {} }; }
  };
  return { ctx, ops };
}

console.log('pet-kit v0.5.0 debug & dummy headless tests:');

// 0. 版本号检查
check('VERSION is 0.5.0', () => {
  assert.strictEqual(VERSION, '0.5.0');
});

// 1. Runtime 诊断与热编辑
check('getAnimationSpec & SpriteClock report isFallback accurately', () => {
  const profile = Runtime.resolveCharacterProfile({
    schemaVersion: 3,
    id: 'diag-pet',
    defaultSheet: 'base',
    sheets: {
      base: { fileName: 'base.png', frameWidth: 64, frameHeight: 64, columns: 8, rows: 9 },
      combat: { fileName: 'combat.png', frameWidth: 96, frameHeight: 96, columns: 6, rows: 4 }
    },
    animations: {
      idle: { sheet: 'base', row: 0, col: 0, frames: 4, fps: 8, loop: true, label: 'Idle', tags: ['core'] },
      waving: { sheet: 'base', row: 3, col: 0, frames: 4, fps: 8, loop: false, next: 'idle' },
      'atk-lp': { sheet: 'combat', row: 0, col: 0, frames: 3, fps: 12, loop: false, next: 'idle', label: 'Jab', tags: ['attack'] }
    }
  });

  // 存在轨：isFallback === false
  const idleSpec = Runtime.getAnimationSpec(profile, 'idle');
  assert.strictEqual(idleSpec.requestedName, 'idle');
  assert.strictEqual(idleSpec.name, 'idle');
  assert.strictEqual(idleSpec.isFallback, false);

  // 原型键名防护（toString 等不得绕过 own-property 判断）
  const protoSpec = Runtime.getAnimationSpec(profile, 'toString');
  assert.strictEqual(protoSpec.name, 'idle');
  assert.strictEqual(protoSpec.isFallback, true);

  const defaultSpec = Runtime.getAnimationSpec(profile, '');
  assert.strictEqual(defaultSpec.requestedName, 'idle');
  assert.strictEqual(defaultSpec.isFallback, false);

  // 缺失轨回退：sp-projectile -> waving -> isFallback === true
  const missSpec = Runtime.getAnimationSpec(profile, 'sp-projectile');
  assert.strictEqual(missSpec.requestedName, 'sp-projectile');
  assert.strictEqual(missSpec.name, 'waving');
  assert.strictEqual(missSpec.isFallback, true);

  // SpriteClock 透出 isFallback / requestedAnimation / resolvedAnimation
  const clock = Runtime.createSpriteClock(profile, { initialAnimation: 'sp-projectile' });
  assert.strictEqual(clock.getCurrentFrame().isFallback, true);
  assert.strictEqual(clock.getCurrentFrame().requestedAnimation, 'sp-projectile');
  assert.strictEqual(clock.getCurrentFrame().resolvedAnimation, 'waving');
  assert.strictEqual(clock.getState().isFallback, true);

  clock.setAnimation('atk-lp');
  assert.strictEqual(clock.getCurrentFrame().isFallback, false);
  assert.strictEqual(clock.getCurrentFrame().requestedAnimation, 'atk-lp');
  assert.strictEqual(clock.getCurrentFrame().resolvedAnimation, 'atk-lp');
  assert.strictEqual(clock.getState().isFallback, false);

  // listAnimations 枚举轨道与图集文件名
  const list = Runtime.listAnimations(profile);
  assert.strictEqual(list.length, 3);
  const lpRow = list.find((item) => item.name === 'atk-lp');
  assert.ok(lpRow);
  assert.strictEqual(lpRow.sheet, 'combat');
  assert.strictEqual(lpRow.fileName, 'combat.png');
  assert.strictEqual(lpRow.frames, 3);
  assert.strictEqual(lpRow.fps, 12);
  assert.strictEqual(lpRow.totalMs, 250);
  assert.strictEqual(lpRow.loop, false);
  assert.strictEqual(lpRow.next, 'idle');
  assert.strictEqual(lpRow.frameWidth, 96);
  assert.strictEqual(lpRow.frameHeight, 96);
  assert.strictEqual(lpRow.label, 'Jab');
  assert.deepStrictEqual(lpRow.tags, ['attack']);
});

check('applyProfileEdits is immutable and sanitizes boxes and frameData', () => {
  const base = Runtime.resolveCharacterProfile({ id: 'imm-pet' }, { archetype: 'shoto' });
  const baseSnapshot = JSON.stringify(base);

  const edited = Runtime.applyProfileEdits(base, {
    combat: {
      pushbox: { w: -10, h: 130 }, // invalid w falls back to base 56
      hurtboxStand: { x: -40, y: -160, w: 80, h: 160 }
    },
    skillsById: {
      'shoto-lp': {
        frameData: { startup: 0, active: 0, recovery: 0 }, // sum < 1 forced to active=1
        hit: { hitbox: { x: 10, y: -120, w: 180, h: 48 }, damage: 55 }
      },
      'shoto-hp': {
        hit: { hitbox: { x: 30, y: -120, w: NaN, h: 0 } } // invalid w/h keeps base positive dims
      }
    }
  });

  // 原 baseProfile 绝不被原地修改
  assert.strictEqual(JSON.stringify(base), baseSnapshot);
  assert.deepStrictEqual(edited.combat.pushbox, { w: 56, h: 130 });
  assert.deepStrictEqual(edited.combat.hurtboxStand, { x: -40, y: -160, w: 80, h: 160 });

  const lp = edited.skills.find((s) => s.id === 'shoto-lp');
  assert.strictEqual(lp.frameData.startup, 0);
  assert.strictEqual(lp.frameData.active, 1);
  assert.strictEqual(lp.frameData.recovery, 0);
  assert.strictEqual(lp.hit.hitbox.w, 180);
  assert.strictEqual(lp.hit.damage, 55);
  assert.strictEqual(lp.hit.hitstun, 13); // untouched nested field preserved

  const hp = edited.skills.find((s) => s.id === 'shoto-hp');
  assert.strictEqual(hp.hit.hitbox.w, 94);
  assert.strictEqual(hp.hit.hitbox.h, 48);

  // 修改返回对象的嵌套结构不影响 base
  lp.hit.hitbox.w = 999;
  assert.strictEqual(base.skills.find((s) => s.id === 'shoto-lp').hit.hitbox.w, 74);
});

// 2. createFighterMatch 调试接口
check('forceSkill enforces ignoreMeter, missing skill, disabled actor, and allowInterrupt', () => {
  const match = CombatCore.createFighterMatch({ p1Archetype: 'shoto', p2Archetype: 'shoto', mode: 'versus', seed: 10 });
  assert.strictEqual(match.getState().p1.meter, 0);

  // 0 气 ignoreMeter: false 拒绝
  const denied = match.forceSkill('p1', 'shoto-super', { ignoreMeter: false });
  assert.deepStrictEqual(denied, { ok: false, reason: 'insufficient_meter' });

  // 不存在的技能
  assert.deepStrictEqual(match.forceSkill('p1', 'no-such-skill'), { ok: false, reason: 'skill_not_found' });

  // 0 气 ignoreMeter: true 直接释放超杀
  const forced = match.forceSkill('p1', 'shoto-super', { ignoreMeter: true });
  assert.strictEqual(forced.ok, true);
  assert.strictEqual(forced.skillId, 'shoto-super');
  assert.strictEqual(match.getState().p1.moveId, 'shoto-super');
  assert.strictEqual(match.getState().p1.meter, 0); // not drained into negative

  // allowInterrupt: false 在攻击态中拒绝
  assert.deepStrictEqual(match.forceSkill('p1', 'shoto-lp', { allowInterrupt: false }), { ok: false, reason: 'not_actionable' });

  // 禁用 P2 后 forceSkill 返回 actor_disabled；攻击中禁用应退出 attack 状态
  match.forceSkill('p2', 'shoto-lp');
  match.setOpponentEnabled(false);
  assert.strictEqual(match.getState().p2.state, 'idle');
  assert.strictEqual(match.getState().p2.moveId, '');
  assert.deepStrictEqual(match.forceSkill('p2', 'shoto-lp'), { ok: false, reason: 'actor_disabled' });
  match.setOpponentEnabled(true);

  // P0-1 回归：空中角色 + resetToGround:true + allowInterrupt:false 不得陷入 { state:'jump', grounded:true } 软锁
  const mAir = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto', seed: 12 });
  mAir.setPositions(380, 900);
  mAir.stepFrame({ rawDir: 8, buttons: [] }, { rawDir: 5, buttons: [] });
  mAir.stepFrame({ rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] });
  const beforeAir = mAir.getState().p1;
  assert.strictEqual(beforeAir.state, 'jump');
  assert.strictEqual(beforeAir.grounded, false);
  const airRes = mAir.forceSkill('p1', 'shoto-lp', { resetToGround: true, allowInterrupt: false });
  assert.strictEqual(airRes.ok, true);
  assert.strictEqual(mAir.getState().p1.grounded, true);
  assert.strictEqual(mAir.getState().p1.state, 'attack');
  for (let i = 0; i < 25; i++) mAir.stepFrame({ rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] });
  assert.strictEqual(mAir.getState().p1.state, 'idle');
  const startWalkX = mAir.getState().p1.x;
  for (let i = 0; i < 15; i++) mAir.stepFrame({ rawDir: 6, buttons: [] }, { rawDir: 5, buttons: [] });
  assert.ok(mAir.getState().p1.x > startWalkX, 'P1 must walk normally after airborne resetToGround forceSkill');

  // 空中受击态拒绝时零副作用（不得瞬移落地）
  const mAirHit = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto', seed: 13 });
  const f1Air = mAirHit.getFighters().p1;
  f1Air.actor.y = 48;
  f1Air.actor.vy = 120;
  f1Air.actor.grounded = false;
  f1Air.state = 'hitstun';
  f1Air.stateTimer = 15;
  const deniedAirHit = mAirHit.forceSkill('p1', 'shoto-lp', { resetToGround: true, allowInterrupt: false });
  assert.deepStrictEqual(deniedAirHit, { ok: false, reason: 'not_actionable' });
  assert.strictEqual(f1Air.actor.grounded, false, 'rejected forceSkill must not ground airborne actor');
  assert.strictEqual(f1Air.actor.y, 48, 'rejected forceSkill must not mutate actor.y');
  assert.strictEqual(f1Air.state, 'hitstun');
});

check('setDistancePreset covers all 5 presets and setPositions clamps bounds', () => {
  const match = CombatCore.createFighterMatch({ stageWidth: 1280, p1Archetype: 'shoto', p2Archetype: 'shoto' });
  const presets = [
    { name: 'close', p1X: 582.5, p2X: 697.5, gap: 115 },
    { name: 'mid', p1X: 495, p2X: 785, gap: 290 },
    { name: 'far', p1X: 360, p2X: 920, gap: 560 },
    { name: 'corner-right', p1X: 1085, p2X: 1210, gap: 125 },
    { name: 'corner-left', p1X: 195, p2X: 70, gap: 125 }
  ];
  for (const pr of presets) {
    const res = match.setDistancePreset(pr.name);
    assert.strictEqual(res.ok, true);
    const st = match.getState();
    assert.strictEqual(st.p1.x, pr.p1X, pr.name + ' p1X');
    assert.strictEqual(st.p2.x, pr.p2X, pr.name + ' p2X');
    assert.strictEqual(Math.abs(st.p2.x - st.p1.x), pr.gap, pr.name + ' gap');
  }
  assert.strictEqual(match.setDistancePreset('invalid').ok, false);
  assert.strictEqual(match.getState().p1.facing, -1, 'corner-left must flip P1 facing left');
  assert.strictEqual(match.getState().p2.facing, 1, 'corner-left must flip P2 facing right');

  // 边界夹紧
  match.setPositions(-999, 9999);
  const clamped = match.getState();
  assert.strictEqual(clamped.p1.x, clamped.p1.halfW);
  assert.strictEqual(clamped.p2.x, 1280 - clamped.p2.halfW);
});

check('setTrainingOptions allows real KO with autoRefillHp:false + fixedHp and restores refill', () => {
  const match = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto', seed: 11 });
  match.setDistancePreset('close');
  match.setTrainingOptions({ autoRefillHp: false, fixedHp: 120 });
  assert.strictEqual(match.getState().p2.hp, 120);

  let sawKo = false;
  let hpCount = 0;
  for (let i = 0; i < 120; i++) {
    const st = match.getState();
    let p1In = { rawDir: 5, buttons: [] };
    if (st.phase === 'fighting' && st.p1.state === 'idle' && st.hitstop === 0) {
      if (Math.abs(st.p2.x - st.p1.x) > 110) {
        p1In = { rawDir: 6, buttons: [] };
      } else if (hpCount < 3) {
        p1In = { rawDir: 5, buttons: ['HP'] };
        hpCount++;
      }
    }
    const r = match.stepFrame(p1In, { rawDir: 5, buttons: [] });
    if (r.events.some((e) => e.type === 'ko' && e.winner === 'p1')) sawKo = true;
    if (sawKo) break;
  }
  assert.strictEqual(sawKo, true, 'expected real KO event in training mode with autoRefillHp:false');
  assert.strictEqual(match.getState().p2.hp, 0);
  assert.strictEqual(match.getState().p2.state, 'ko');

  // 多步推进 30 帧仍保持 KO 不自动回血
  for (let j = 0; j < 30; j++) match.stepFrame({ rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] });
  assert.strictEqual(match.getState().p2.hp, 0);

  // 恢复 autoRefillHp: true 后自动回血且回到 fighting
  match.setTrainingOptions({ autoRefillHp: true });
  assert.strictEqual(match.getState().phase, 'fighting');
  assert.strictEqual(match.getState().p2.hp, match.getState().p2.maxHp);

  // 非致命扫倒：autoRefillHp:false + fixedHp:300 下走完 knockdown -> wakeup 且血量不自动回满
  const mKd = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto', seed: 14 });
  mKd.setDistancePreset('close');
  mKd.setTrainingOptions({ autoRefillHp: false, fixedHp: 300 });
  let sawKd = false;
  let sawWk = false;
  for (let i = 0; i < 150; i++) {
    const r = mKd.stepFrame(i === 0 ? { rawDir: 2, buttons: ['HK'] } : { rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] });
    if (r.state.p2.state === 'knockdown') sawKd = true;
    if (r.state.p2.state === 'wakeup') sawWk = true;
  }
  assert.strictEqual(sawKd, true, 'sweep must enter knockdown');
  assert.strictEqual(sawWk, true, 'sweep must transition through wakeup');
  assert.strictEqual(mKd.getState().p2.state, 'idle');
  assert.ok(mKd.getState().p2.hp > 0 && mKd.getState().p2.hp < 300, 'non-lethal knockdown must retain damage without auto-refill');
});

check('setOpponentEnabled(false) removes pushbox & hurtbox interaction and restores cleanly', () => {
  const match = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto' });
  match.setPositions(500, 560);
  match.setOpponentEnabled(false);
  assert.strictEqual(match.getState().p2.enabled, false);

  let sawHit = false;
  for (let i = 0; i < 40; i++) {
    const r = match.stepFrame({ rawDir: 6, buttons: i === 20 ? ['HP'] : [] }, { rawDir: 5, buttons: [] });
    if (r.events.some((e) => e.type === 'hit' || e.type === 'block')) sawHit = true;
  }
  assert.strictEqual(sawHit, false, 'attacks must pass through disabled P2');
  assert.ok(match.getState().p1.x > 560, 'P1 must walk straight past disabled P2 coordinate');
  assert.strictEqual(match.getState().p2.x, 560, 'disabled P2 must stay completely frozen');

  // 重新启用后恢复碰撞与受击
  match.setOpponentEnabled(true);
  assert.strictEqual(match.getState().p2.enabled, true);
  match.setPositions(500, 560);
  let sawHitAfter = false;
  for (let i = 0; i < 20; i++) {
    const r = match.stepFrame(i === 1 ? { rawDir: 5, buttons: ['HP'] } : { rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] });
    if (r.events.some((e) => e.type === 'hit')) sawHitAfter = true;
  }
  assert.strictEqual(sawHitAfter, true, 're-enabled P2 must take hits again');
});

check('updateProfile hot-updates hitbox width turning whiff into hit immediately', () => {
  const base = Runtime.resolveCharacterProfile({}, { archetype: 'shoto' });
  const match = CombatCore.createFighterMatch({ mode: 'training', p1Profile: base, p2Archetype: 'shoto' });
  match.setPositions(400, 620); // gap = 220px -> shoto-lp (hitbox x:26, w:74 -> reaches 100px) whiffs completely

  let whiffHit = false;
  for (let i = 0; i < 20; i++) {
    const r = match.stepFrame(i === 0 ? { rawDir: 5, buttons: ['LP'] } : { rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] });
    if (r.events.some((e) => e.type === 'hit')) whiffHit = true;
  }
  assert.strictEqual(whiffHit, false, 'baseline LP must whiff at 220px');

  // 热更新：将 shoto-lp hitbox.w 从 74 扩至 240
  const edited = Runtime.applyProfileEdits(base, {
    skillsById: {
      'shoto-lp': { hit: { hitbox: { x: 26, y: -116, w: 240, h: 36 } } }
    }
  });
  match.setPositions(400, 620);
  match.updateProfile('p1', edited);

  let editedHit = false;
  for (let i = 0; i < 20; i++) {
    const r = match.stepFrame(i === 0 ? { rawDir: 5, buttons: ['LP'] } : { rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] });
    if (r.events.some((e) => e.type === 'hit')) editedHit = true;
  }
  assert.strictEqual(editedHit, true, 'hot-updated LP hitbox.w=240 must hit at 220px');

  // 攻击进行中热更新 f.move 引用：不打断姿态且下一帧立即生效
  const mMid = CombatCore.createFighterMatch({ mode: 'training', p1Profile: base, p2Archetype: 'shoto' });
  mMid.setPositions(400, 620);
  mMid.forceSkill('p1', 'shoto-lp');
  mMid.stepFrame({ rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] }); // moveFrame=1
  mMid.updateProfile('p1', edited);
  assert.strictEqual(mMid.getState().p1.state, 'attack');
  assert.strictEqual(mMid.getState().p1.moveId, 'shoto-lp');
  let midHit = false;
  for (let i = 0; i < 10; i++) {
    const r = mMid.stepFrame({ rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] });
    if (r.events.some((e) => e.type === 'hit')) midHit = true;
  }
  assert.strictEqual(midHit, true, 'mid-attack updateProfile must apply expanded hitbox without interrupting swing');

  // P0-3 回归：直接向 updateProfile 传非法 pushbox / NaN stats / 外部引用不得坍缩 halfW、不得泄漏 NaN、不得共享引用
  const badProfile = Runtime.resolveCharacterProfile({}, { archetype: 'shoto' });
  const prevHalfW = match.getState().p1.halfW;
  badProfile.combat.pushbox = { w: -50, h: -20 };
  badProfile.stats = { walkSpeed: NaN, maxHp: 1000, maxMeter: 100 };
  badProfile.skills[0].hit.hitbox.w = -99;
  match.updateProfile('p1', badProfile);
  // 外部篡改原对象不得影响角色运行时档案
  badProfile.skills[0].hit.hitbox.w = 888;
  badProfile.combat.pushbox.w = 999;
  assert.strictEqual(match.getState().p1.halfW, prevHalfW, 'invalid negative pushbox must fall back to previous positive width');
  for (let i = 0; i < 12; i++) {
    const r = match.stepFrame({ rawDir: 6, buttons: [] }, { rawDir: 5, buttons: [] });
    assert.ok(Number.isFinite(r.state.p1.vx) && Number.isFinite(r.state.p1.x), `frame ${i}: vx/x must remain finite after NaN stats update`);
  }
  assert.ok(match.getFighters().p1.skills[0].hit.hitbox.w > 0, 'invalid negative hitbox must be sanitized');
  assert.notStrictEqual(match.getFighters().p1.skills[0].hit.hitbox.w, 888, 'updateProfile must deep-clone incoming profile');
});

// 3. frameAdvantage 精确数学校验（hit / block / negative HK / projectile / armor / invuln）
check('frameAdvantage math is exact for hit, block, negative HK, projectile, and armor', () => {
  // (a) shoto-lp (startup=4, active=3, recovery=8, total=15, hitstun=13, blockstun=10)
  // 在首 active 帧 (moveFrame=4) 命中：attackerRecoveryLeft=11 -> hit +2, block -1
  const mLpHit4 = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto' });
  mLpHit4.setPositions(500, 580);
  let lpHit4Ev = null;
  for (let i = 0; i < 12; i++) {
    const r = mLpHit4.stepFrame(i === 0 ? { rawDir: 5, buttons: ['LP'] } : { rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] });
    const h = r.events.find((e) => e.type === 'hit');
    if (h) {
      lpHit4Ev = { ev: h, moveFrame: r.state.p1.moveFrame };
      break;
    }
  }
  assert.ok(lpHit4Ev);
  assert.strictEqual(lpHit4Ev.moveFrame, 4);
  assert.strictEqual(lpHit4Ev.ev.hitstun, 13);
  assert.strictEqual(lpHit4Ev.ev.attackerRecoveryLeft, 15 - 4);
  assert.strictEqual(lpHit4Ev.ev.frameAdvantage, 13 - 11);

  // (b) 刻意让 P2 在 moveFrame=5 才进入攻击范围：attackerRecoveryLeft=15-5=10 -> hit === +3, block === 0
  const mLpHit5 = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto' });
  mLpHit5.setPositions(500, 660); // moveFrame=4 时 x=500+100=600 < p2 hurtbox left=626 -> 挥空
  mLpHit5.forceSkill('p1', 'shoto-lp');
  let lpHit5Ev = null;
  for (let i = 1; i <= 8; i++) {
    if (i === 5) mLpHit5.getFighters().p2.actor.x = 580; // moveFrame=5 时就位
    const r = mLpHit5.stepFrame({ rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] });
    const h = r.events.find((e) => e.type === 'hit');
    if (h) {
      lpHit5Ev = { ev: h, moveFrame: r.state.p1.moveFrame };
      break;
    }
  }
  assert.ok(lpHit5Ev);
  assert.strictEqual(lpHit5Ev.moveFrame, 5);
  assert.strictEqual(lpHit5Ev.ev.attackerRecoveryLeft, 10);
  assert.strictEqual(lpHit5Ev.ev.frameAdvantage, 3);

  const mLpBlk5 = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto' });
  mLpBlk5.setPositions(500, 660);
  mLpBlk5.forceSkill('p1', 'shoto-lp');
  let lpBlk5Ev = null;
  for (let i = 1; i <= 8; i++) {
    if (i === 5) mLpBlk5.getFighters().p2.actor.x = 580;
    const r = mLpBlk5.stepFrame({ rawDir: 5, buttons: [] }, { rawDir: 6, buttons: [] }); // P2 facing=-1, raw 6 = block
    const b = r.events.find((e) => e.type === 'block');
    if (b) {
      lpBlk5Ev = { ev: b, moveFrame: r.state.p1.moveFrame };
      break;
    }
  }
  assert.ok(lpBlk5Ev);
  assert.strictEqual(lpBlk5Ev.moveFrame, 5);
  assert.strictEqual(lpBlk5Ev.ev.blockstun, 10);
  assert.strictEqual(lpBlk5Ev.ev.attackerRecoveryLeft, 10);
  assert.strictEqual(lpBlk5Ev.ev.frameAdvantage, 0);

  // (c) 高后摇重招 shoto-hk (startup=10, active=4, recovery=20, total=34, blockstun=15) 被防 -> 必负帧
  const mHk = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto' });
  mHk.setPositions(500, 580);
  let hkBlock = null;
  for (let i = 0; i < 20; i++) {
    const r = mHk.stepFrame(i === 0 ? { rawDir: 5, buttons: ['HK'] } : { rawDir: 5, buttons: [] }, { rawDir: 6, buttons: [] });
    const b = r.events.find((e) => e.type === 'block');
    if (b) { hkBlock = b; break; }
  }
  assert.ok(hkBlock);
  assert.strictEqual(hkBlock.skillId, 'shoto-hk');
  assert.strictEqual(hkBlock.frameAdvantage, hkBlock.blockstun - hkBlock.attackerRecoveryLeft);
  assert.ok(hkBlock.frameAdvantage < 0, `expected negative frameAdvantage on blocked HK, got ${hkBlock.frameAdvantage}`);

  // (d) 飞行道具命中时攻方已收招 -> attackerRecoveryLeft === 0
  const mProj = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto' });
  mProj.setPositions(260, 960);
  mProj.forceSkill('p1', 'shoto-wave');
  let projHit = null;
  for (let i = 0; i < 120; i++) {
    const r = mProj.stepFrame({ rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] });
    const h = r.events.find((e) => e.type === 'hit');
    if (h) { projHit = h; break; }
  }
  assert.ok(projHit);
  assert.strictEqual(projHit.skillId, 'shoto-wave');
  assert.strictEqual(projHit.attackerRecoveryLeft, 0);
  assert.strictEqual(projHit.frameAdvantage, projHit.hitstun);

  // 飞行道具在途期间热更新攻方档案（保持同一 move.id）：仍须正确扣除攻方剩余后摇
  const p1Base = Runtime.resolveCharacterProfile({}, { archetype: 'shoto' });
  const mProjHot = CombatCore.createFighterMatch({ mode: 'training', p1Profile: p1Base, p2Archetype: 'shoto' });
  mProjHot.setPositions(500, 580);
  mProjHot.forceSkill('p1', 'shoto-wave');
  let projHotHit = null;
  for (let i = 0; i < 30; i++) {
    if (i === 13) mProjHot.updateProfile('p1', Runtime.applyProfileEdits(p1Base, null));
    const r = mProjHot.stepFrame({ rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] });
    const h = r.events.find((e) => e.type === 'hit');
    if (h) { projHotHit = { ev: h, p1: r.state.p1 }; break; }
  }
  assert.ok(projHotHit && projHotHit.p1.state === 'attack');
  assert.strictEqual(projHotHit.ev.attackerRecoveryLeft, projHotHit.p1.moveTotal - projHotHit.p1.moveFrame);

  // (e) 霸体受击 armorActive & frameAdvantage === 0 - attackerRecoveryLeft；invulnActive / invulnWindow
  const mArmor = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'heavy' });
  mArmor.setPositions(500, 580);
  mArmor.forceSkill('p2', 'heavy-quake'); // armorFrames: [1, 15]
  mArmor.forceSkill('p1', 'shoto-lp');
  let armorEv = null;
  let sawArmorSnap = false;
  for (let i = 0; i < 10; i++) {
    const r = mArmor.stepFrame({ rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] });
    if (r.state.p2.armorActive) {
      sawArmorSnap = true;
      assert.deepStrictEqual(r.state.p2.armorWindow, [1, 15]);
    }
    const a = r.events.find((e) => e.type === 'armor');
    if (a) { armorEv = a; break; }
  }
  assert.strictEqual(sawArmorSnap, true);
  assert.ok(armorEv);
  assert.strictEqual(armorEv.frameAdvantage, 0 - armorEv.attackerRecoveryLeft);
  assert.ok(armorEv.frameAdvantage < 0);

  const mInv = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto' });
  mInv.forceSkill('p1', 'shoto-rising');
  const invRes = mInv.stepFrame({ rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] });
  assert.strictEqual(invRes.state.p1.invulnActive, true);
  assert.deepStrictEqual(invRes.state.p1.invulnWindow, [1, 8]);
});

// 4. createDummyController 全矩阵（含左右换边镜像）
check('DummyController stances: stand=5, crouch=2, jump leaves ground', () => {
  const match = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto' });
  const dummy = AiBrain.createDummyController({ stance: 'stand' });
  assert.strictEqual(dummy.nextInput(match.getState(), 'p2').rawDir, 5);

  dummy.setConfig({ stance: 'crouch' });
  assert.strictEqual(dummy.nextInput(match.getState(), 'p2').rawDir, 2);

  dummy.setConfig({ stance: 'jump' });
  let wentAirborne = false;
  for (let i = 0; i < 12; i++) {
    const r = match.stepFrame({ rawDir: 5, buttons: [] }, dummy.nextInput(match.getState(), 'p2'));
    if (!r.state.p2.grounded) wentAirborne = true;
  }
  assert.strictEqual(wentAirborne, true, 'jump stance must make dummy leave ground');
});

check('DummyController guard modes none / all / high_only / low_only work on BOTH facings', () => {
  function runCase({ guard, preset, attackType }) {
    const match = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto' });
    if (preset === 'corner-left') match.setPositions(700, 628); // P2 on left (facing=+1), P1 on right (facing=-1)
    else match.setPositions(500, 572); // P2 on right (facing=-1), P1 on left (facing=+1)

    if (attackType === 'overhead') {
      const f1 = match.getFighters().p1;
      f1.actor.y = 70;
      f1.actor.grounded = false;
      f1.state = 'jump';
    }

    const dummy = AiBrain.createDummyController({ guard, stance: 'stand' });
    const events = [];
    for (let i = 0; i < 24; i++) {
      let p1In = { rawDir: 5, buttons: [] };
      if (attackType === 'low') p1In = i === 1 ? { rawDir: 2, buttons: ['LK'] } : { rawDir: 2, buttons: [] };
      else if (attackType === 'overhead') p1In = i === 0 ? { rawDir: 5, buttons: ['HP'] } : { rawDir: 5, buttons: [] };
      const r = match.stepFrame(p1In, dummy.nextInput(match.getState(), 'p2'));
      events.push(...r.events);
    }
    return events;
  }

  for (const preset of ['normal', 'corner-left']) {
    // none: 必吃下段与上段
    assert.ok(runCase({ guard: 'none', preset, attackType: 'low' }).some((e) => e.type === 'hit' && e.level === 'low'), `${preset} none low`);
    assert.ok(runCase({ guard: 'none', preset, attackType: 'overhead' }).some((e) => e.type === 'hit' && e.level === 'high'), `${preset} none high`);

    // all: 全挡
    assert.ok(runCase({ guard: 'all', preset, attackType: 'low' }).some((e) => e.type === 'block' && e.level === 'low'), `${preset} all low`);
    assert.ok(runCase({ guard: 'all', preset, attackType: 'overhead' }).some((e) => e.type === 'block' && e.level === 'high'), `${preset} all high`);

    // high_only: 挡上吃下
    assert.ok(runCase({ guard: 'high_only', preset, attackType: 'overhead' }).some((e) => e.type === 'block' && e.level === 'high'), `${preset} high_only high`);
    assert.ok(runCase({ guard: 'high_only', preset, attackType: 'low' }).some((e) => e.type === 'hit' && e.level === 'low'), `${preset} high_only low`);

    // low_only: 挡下吃上
    assert.ok(runCase({ guard: 'low_only', preset, attackType: 'low' }).some((e) => e.type === 'block' && e.level === 'low'), `${preset} low_only low`);
    assert.ok(runCase({ guard: 'low_only', preset, attackType: 'overhead' }).some((e) => e.type === 'hit' && e.level === 'high'), `${preset} low_only high`);
  }
});

check('DummyController guard after_first eats 1st hit, blocks fake combo 2nd hit, and resets after gap', () => {
  const match = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto' });
  match.setPositions(500, 570);
  const dummy = AiBrain.createDummyController({ guard: 'after_first', stance: 'stand' });

  // 1st hit -> must hit
  let firstEv = null;
  for (let i = 0; i < 15; i++) {
    const r = match.stepFrame(i === 0 ? { rawDir: 5, buttons: ['LP'] } : { rawDir: 5, buttons: [] }, dummy.nextInput(match.getState(), 'p2'));
    const ev = r.events.find((e) => e.type === 'hit' || e.type === 'block');
    if (ev) { firstEv = ev; break; }
  }
  assert.strictEqual(firstEv && firstEv.type, 'hit', 'first attack must hit after_first dummy');

  // Wait until both actors are free (<= 18 calm frames) and push P2 back into close range, then throw 2nd LP (fake combo)
  for (let w = 0; w < 22; w++) {
    if (match.getState().p1.state === 'idle' && match.getState().p2.state === 'idle') break;
    match.stepFrame({ rawDir: 5, buttons: [] }, dummy.nextInput(match.getState(), 'p2'));
  }
  match.getFighters().p2.actor.x = 570;
  let secondEv = null;
  for (let i = 0; i < 15; i++) {
    const r = match.stepFrame(i === 0 ? { rawDir: 5, buttons: ['LP'] } : { rawDir: 5, buttons: [] }, dummy.nextInput(match.getState(), 'p2'));
    const ev = r.events.find((e) => e.type === 'hit' || e.type === 'block');
    if (ev) { secondEv = ev; break; }
  }
  assert.strictEqual(secondEv && secondEv.type, 'block', 'second fake-combo attack must be blocked by after_first dummy');

  // Wait > 18 calm frames after both recover -> guard resets -> 3rd hit lands
  for (let w = 0; w < 45; w++) {
    match.stepFrame({ rawDir: 5, buttons: [] }, dummy.nextInput(match.getState(), 'p2'));
  }
  match.getFighters().p2.actor.x = 570;
  let thirdEv = null;
  for (let i = 0; i < 15; i++) {
    const r = match.stepFrame(i === 0 ? { rawDir: 5, buttons: ['LP'] } : { rawDir: 5, buttons: [] }, dummy.nextInput(match.getState(), 'p2'));
    const ev = r.events.find((e) => e.type === 'hit' || e.type === 'block');
    if (ev) { thirdEv = ev; break; }
  }
  assert.strictEqual(thirdEv && thirdEv.type, 'hit', 'after >18 calm frames after_first must reset and get hit again');

  // 真连断言：HP 取消 shoto-rising（真实搓招 623+HP）第 2 击在 hitstun 中必须真实命中，不得被格挡
  const mTrue = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto' });
  mTrue.setPositions(500, 560);
  const dTrue = AiBrain.createDummyController({ guard: 'after_first', stance: 'stand' });
  const trueHits = [];
  const dpSeq = [[6, []], [2, []], [3, ['HP']]];
  let dpIdx = 0;
  let sawHpHit = false;
  for (let i = 0; i < 45; i++) {
    const stBefore = mTrue.getState();
    let p1In = i === 0 ? { rawDir: 5, buttons: ['HP'] } : { rawDir: 5, buttons: [] };
    if (sawHpHit && stBefore.hitstop === 0 && dpIdx < dpSeq.length) {
      p1In = { rawDir: dpSeq[dpIdx][0], buttons: dpSeq[dpIdx][1] };
      dpIdx++;
    }
    const r = mTrue.stepFrame(p1In, dTrue.nextInput(stBefore, 'p2'));
    for (const ev of r.events) {
      if (ev.type === 'hit') {
        trueHits.push(ev.skillId);
        if (ev.skillId === 'shoto-hp') sawHpHit = true;
      }
      assert.notStrictEqual(ev.type, 'block', 'true combo hit must never be blocked by after_first dummy');
    }
  }
  assert.deepStrictEqual(trueHits, ['shoto-hp', 'shoto-rising'], 'true combo must connect both hits on after_first dummy');

  // P1-2 回归：Dummy 自身击中对手（opp.comboCount > 0）不得误将自身 guardArmed 置 true
  const mSelfHit = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto' });
  mSelfHit.setPositions(500, 570);
  const dSelf = AiBrain.createDummyController({ guard: 'after_first', stance: 'stand' });
  mSelfHit.forceSkill('p2', 'shoto-lp');
  for (let i = 0; i < 12; i++) {
    mSelfHit.stepFrame({ rawDir: 5, buttons: [] }, dSelf.nextInput(mSelfHit.getState(), 'p2'));
  }
  assert.ok(mSelfHit.getState().p1.comboCount > 0 || mSelfHit.getState().p1.state === 'hitstun', 'precondition: P1 was hit by P2');
  for (let w = 0; w < 20; w++) {
    if (mSelfHit.getState().p1.state === 'idle' && mSelfHit.getState().p2.state === 'idle') break;
    mSelfHit.stepFrame({ rawDir: 5, buttons: [] }, dSelf.nextInput(mSelfHit.getState(), 'p2'));
  }
  mSelfHit.setPositions(500, 570);
  let p1CounterEv = null;
  for (let i = 0; i < 15; i++) {
    const r = mSelfHit.stepFrame(i === 0 ? { rawDir: 5, buttons: ['LP'] } : { rawDir: 5, buttons: [] }, dSelf.nextInput(mSelfHit.getState(), 'p2'));
    const ev = r.events.find((e) => e.type === 'hit' || e.type === 'block');
    if (ev) { p1CounterEv = ev; break; }
  }
  assert.strictEqual(p1CounterEv && p1CounterEv.type, 'hit', 'dummy hitting opponent must NOT arm dummy own after_first guard');
});

check('DummyController guard random produces both hits and blocks and locks choice per attack', () => {
  const match = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto' });
  const dummy = AiBrain.createDummyController({
    guard: 'random',
    stance: 'stand',
    rng: CombatCore.createMulberry32(12345)
  });

  let hits = 0;
  let blocks = 0;
  for (let trial = 0; trial < 12; trial++) {
    match.setPositions(500, 570);
    const dirSamples = new Set();
    let seenOutcome = false;
    for (let i = 0; i < 16; i++) {
      const dIn = dummy.nextInput(match.getState(), 'p2');
      if (match.getState().p1.state === 'attack' && match.getState().p1.movePhase !== 'recovery' && !seenOutcome) {
        dirSamples.add(dIn.rawDir);
      }
      const r = match.stepFrame(i === 0 ? { rawDir: 5, buttons: ['LP'] } : { rawDir: 5, buttons: [] }, dIn);
      for (const ev of r.events) {
        if (ev.type === 'hit') { hits++; seenOutcome = true; }
        if (ev.type === 'block') { blocks++; seenOutcome = true; }
      }
    }
    assert.ok(dirSamples.size <= 1, `trial ${trial}: random guard must not flicker within one attack, saw ${Array.from(dirSamples)}`);
  }
  assert.ok(hits > 0 && blocks > 0, `expected both hits and blocks across 12 random trials, got hits=${hits} blocks=${blocks}`);
});

check('DummyController reversal triggers on exact 1st actionable frame after block and wakeup without looping', () => {
  // (a) onBlock reversal
  const mBlk = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto' });
  mBlk.setPositions(500, 570);
  const dBlk = AiBrain.createDummyController({
    guard: 'all',
    reversal: { enabled: true, onBlock: true, onWakeup: false, onHit: false, skillId: 'shoto-rising' }
  });
  let sawBlock = false;
  let blockstunEndFrame = -1;
  let revStartFrame = -1;
  let revStarts = 0;
  let prevP2State = 'idle';
  for (let i = 0; i < 110; i++) {
    const stBefore = mBlk.getState();
    const dIn = dBlk.nextInput(stBefore, 'p2');
    const r = mBlk.stepFrame(i === 0 ? { rawDir: 5, buttons: ['LP'] } : { rawDir: 5, buttons: [] }, dIn);
    if (r.events.some((e) => e.type === 'block')) sawBlock = true;
    if (prevP2State === 'blockstun' && r.state.p2.state === 'idle' && blockstunEndFrame < 0) {
      blockstunEndFrame = r.frame;
    }
    for (const ev of r.events) {
      if (ev.type === 'skill_start' && ev.slot === 'p2' && ev.skillId === 'shoto-rising') {
        revStarts++;
        revStartFrame = r.frame;
        assert.strictEqual(prevP2State, 'idle', 'reversal must trigger only after leaving blockstun');
      }
    }
    prevP2State = r.state.p2.state;
  }
  assert.strictEqual(sawBlock, true);
  assert.ok(blockstunEndFrame > 0, 'blockstun must end cleanly');
  assert.strictEqual(revStarts, 1, 'onBlock reversal must fire exactly once (no loop)');
  assert.strictEqual(revStartFrame, blockstunEndFrame + 1, 'onBlock reversal must fire on the exact first frame after blockstun ends');

  // (b) onWakeup reversal
  const mWk = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto' });
  mWk.setPositions(500, 570);
  const dWk = AiBrain.createDummyController({
    guard: 'none',
    reversal: { enabled: true, onBlock: false, onWakeup: true, onHit: false, skillId: 'shoto-rising' }
  });
  let sawWakeupState = false;
  let wakeupEndFrame = -1;
  let wkRevStartFrame = -1;
  let wkRevStarts = 0;
  let lastWkState = '';
  for (let i = 0; i < 140; i++) {
    const stBefore = mWk.getState();
    if (stBefore.p2.state === 'wakeup') sawWakeupState = true;
    const dIn = dWk.nextInput(stBefore, 'p2');
    const r = mWk.stepFrame(i === 0 ? { rawDir: 2, buttons: ['HK'] } : { rawDir: 5, buttons: [] }, dIn);
    if (lastWkState === 'wakeup' && r.state.p2.state === 'idle' && wakeupEndFrame < 0) {
      wakeupEndFrame = r.frame;
    }
    for (const ev of r.events) {
      if (ev.type === 'skill_start' && ev.slot === 'p2' && ev.skillId === 'shoto-rising') {
        wkRevStarts++;
        wkRevStartFrame = r.frame;
        assert.strictEqual(lastWkState, 'idle', 'onWakeup reversal must trigger on the first idle frame after wakeup');
      }
    }
    lastWkState = r.state.p2.state;
  }
  assert.strictEqual(sawWakeupState, true, 'sweep must knock down and pass through wakeup');
  assert.ok(wakeupEndFrame > 0, 'wakeup must end cleanly');
  assert.strictEqual(wkRevStarts, 1, 'onWakeup reversal must fire exactly once');
  assert.strictEqual(wkRevStartFrame, wakeupEndFrame + 1, 'onWakeup reversal must fire on the exact first frame after wakeup ends');

  // (c) onHit reversal + 换边 (P2 facing=+1)
  const mHitRev = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto' });
  mHitRev.setPositions(650, 580); // P2 on left (facing=+1)
  assert.strictEqual(mHitRev.getState().p2.facing, 1);
  const dHitRev = AiBrain.createDummyController({
    guard: 'none',
    reversal: { enabled: true, onBlock: false, onWakeup: false, onHit: true, skillId: 'shoto-rising' }
  });
  let hitstunEndFrame = -1;
  let hitRevStartFrame = -1;
  let hitRevStarts = 0;
  let prevHitState = 'idle';
  for (let i = 0; i < 60; i++) {
    const stBefore = mHitRev.getState();
    const r = mHitRev.stepFrame(i === 0 ? { rawDir: 5, buttons: ['LP'] } : { rawDir: 5, buttons: [] }, dHitRev.nextInput(stBefore, 'p2'));
    if (prevHitState === 'hitstun' && r.state.p2.state === 'idle' && hitstunEndFrame < 0) hitstunEndFrame = r.frame;
    for (const ev of r.events) {
      if (ev.type === 'skill_start' && ev.slot === 'p2' && ev.skillId === 'shoto-rising') {
        hitRevStarts++;
        hitRevStartFrame = r.frame;
      }
    }
    prevHitState = r.state.p2.state;
  }
  assert.ok(hitstunEndFrame > 0);
  assert.strictEqual(hitRevStarts, 1, 'onHit reversal on facing=+1 must fire exactly once');
  assert.strictEqual(hitRevStartFrame, hitstunEndFrame + 1, 'onHit reversal must fire on exact 1st actionable frame');

  // (d) P0-2 回归：Training 与 Versus 模式下 KO 跨回合后第 2 回合首帧绝不得触发幽灵 Reversal
  const mTrainKo = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto', seed: 21 });
  mTrainKo.setDistancePreset('close');
  mTrainKo.setTrainingOptions({ autoRefillHp: false, fixedHp: 80 });
  const dTrainKo = AiBrain.createDummyController({
    guard: 'none',
    reversal: { enabled: true, onHit: true, onBlock: true, onWakeup: true, skillId: 'shoto-rising' }
  });
  let round2GhostRev = false;
  let sawRoundReset = false;
  let prevPhase = 'fighting';
  for (let i = 0; i < 160; i++) {
    const stBefore = mTrainKo.getState();
    const r = mTrainKo.stepFrame(i === 0 ? { rawDir: 5, buttons: ['HP'] } : { rawDir: 5, buttons: [] }, dTrainKo.nextInput(stBefore, 'p2'));
    if (prevPhase === 'round_end' && r.state.phase === 'fighting') sawRoundReset = true;
    if (sawRoundReset && r.events.some((e) => e.type === 'skill_start' && e.slot === 'p2' && e.skillId === 'shoto-rising')) {
      round2GhostRev = true;
    }
    prevPhase = r.state.phase;
  }
  assert.strictEqual(sawRoundReset, true, 'training KO must advance back to fighting after round_end');
  assert.strictEqual(round2GhostRev, false, 'training KO must not trigger ghost reversal on round 2 start');

  const mVsKo = CombatCore.createFighterMatch({ mode: 'versus', p1Archetype: 'shoto', p2Archetype: 'shoto', seed: 22 });
  mVsKo.setDistancePreset('close');
  mVsKo.getFighters().p2.hp = 10;
  mVsKo.getFighters().p2.damageLagHp = 10;
  mVsKo.getFighters().p1.meter = 100;
  const dVsKo = AiBrain.createDummyController({
    guard: 'all',
    reversal: { enabled: true, onBlock: true, onHit: true, onWakeup: true, skillId: 'shoto-rising' }
  });
  let vsSawRound2 = false;
  let vsGhostRev = false;
  let vsPrevPhase = 'fighting';
  for (let i = 0; i < 200; i++) {
    const stBefore = mVsKo.getState();
    const p1In = (i === 0) ? { rawDir: 5, buttons: [], forceSkillId: 'shoto-super' } : { rawDir: 5, buttons: [] };
    const r = mVsKo.stepFrame(p1In, dVsKo.nextInput(stBefore, 'p2'));
    if (vsPrevPhase === 'round_end' && r.state.phase === 'fighting') vsSawRound2 = true;
    if (vsSawRound2 && r.events.some((e) => e.type === 'skill_start' && e.slot === 'p2' && e.skillId === 'shoto-rising')) {
      vsGhostRev = true;
    }
    vsPrevPhase = r.state.phase;
  }
  assert.strictEqual(vsSawRound2, true, 'versus block-chip KO must transition to round 2');
  assert.strictEqual(vsGhostRev, false, 'versus KO must not trigger ghost reversal on round 2 start');
});

check('DummyController mode ai delegates to FighterAI and outputs real multi-frame inputs', () => {
  const shoto = Runtime.resolveCharacterProfile({}, { archetype: 'shoto' });
  const match = CombatCore.createFighterMatch({ mode: 'training', p1Profile: shoto, p2Profile: shoto });
  const dummy = AiBrain.createDummyController({
    mode: 'ai',
    aiDifficulty: 'hard',
    profile: shoto,
    rng: CombatCore.createMulberry32(7)
  });
  let movedOrAttacked = false;
  for (let i = 0; i < 120; i++) {
    const inp = dummy.nextInput(match.getState(), 'p2');
    if (inp.rawDir !== 5 || (inp.buttons && inp.buttons.length > 0)) movedOrAttacked = true;
    match.stepFrame({ rawDir: 5, buttons: [] }, inp);
  }
  assert.strictEqual(movedOrAttacked, true, 'ai mode must emit active movement/attack inputs');
});

// 5. 分层 drawDebugBoxes 渲染隔离与向后兼容
check('drawDebugBoxes isolates layers, renders anchor/frameBorder/8 handles, skips disabled actor, and keeps legacy true compat', () => {
  const match = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto' });
  match.setPositions(500, 580);
  match.forceSkill('p1', 'shoto-lp');
  for (let i = 0; i < 4; i++) match.stepFrame({ rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] });
  const st = match.getState();
  assert.ok(st.p1.boxes.hitbox, 'test requires active hitbox');
  const toScreen = (x, y) => ({ x, y: 400 - y, zoom: 1 });

  // (a) Hitbox-only
  const m1 = makeMockCtx();
  Render2D.drawDebugBoxes(m1.ctx, st, toScreen, {
    showHitbox: true,
    showHurtbox: false,
    showPushbox: false,
    showProjectiles: false,
    showFrameBadge: false
  });
  const s1 = m1.ops.filter((o) => o.op === 'strokeRect').map((o) => o.strokeStyle);
  assert.strictEqual(s1.length, 1, 'hitbox-only must draw exactly 1 strokeRect');
  assert.ok(s1[0].includes('248, 113, 113'), 'hitbox must be red');
  assert.strictEqual(m1.ops.some((o) => o.op === 'fillText'), false, 'frame badge must be hidden');

  // (b) Hurtbox + anchor crosshair + dashed sprite frame border + 8 resize handles on P1 hurtbox
  const m2 = makeMockCtx();
  Render2D.drawDebugBoxes(m2.ctx, st, toScreen, {
    showHitbox: false,
    showHurtbox: true,
    showPushbox: false,
    showProjectiles: false,
    showFrameBadge: false,
    showAnchor: true,
    showFrameBorder: true,
    spriteRects: { p1: { x: 450, y: 240, w: 100, h: 160 } },
    selectedBox: { slot: 'p1', kind: 'hurtbox' }
  });
  const rectOps2 = m2.ops.filter((o) => o.op === 'strokeRect');
  assert.ok(rectOps2.some((o) => o.strokeStyle.includes('74, 222, 128') && o.lineWidth === 2.5), 'selected hurtbox must be highlighted green');
  assert.ok(rectOps2.some((o) => o.strokeStyle.includes('148, 163, 184') && o.lineDash.length === 2), 'frame border must be dashed');
  const handleRects = rectOps2.filter((o) => o.strokeStyle === '#ffffff' && o.w === 6 && o.h === 6);
  assert.strictEqual(handleRects.length, 8, 'selected box must draw 8 6x6 white-stroked resize handles');
  const cyanMoves = m2.ops.filter((o) => o.op === 'moveTo' && o.strokeStyle === '#22d3ee');
  assert.strictEqual(cyanMoves.length, 4, 'anchor crosshair must draw 2 lines per enabled actor (4 total)');

  // (c) Disabled P2 skipped completely
  match.setOpponentEnabled(false);
  const stOff = match.getState();
  const m3 = makeMockCtx();
  Render2D.drawDebugBoxes(m3.ctx, stOff, toScreen, {
    showHitbox: false,
    showHurtbox: true,
    showPushbox: false,
    showProjectiles: false,
    showFrameBadge: false,
    showAnchor: true
  });
  assert.strictEqual(m3.ops.filter((o) => o.op === 'strokeRect').length, 1, 'disabled P2 hurtbox must be skipped');
  assert.strictEqual(m3.ops.filter((o) => o.op === 'moveTo' && o.strokeStyle === '#22d3ee').length, 2, 'disabled P2 anchor must be skipped');

  // (d) Legacy boolean true draws pushbox + hurtbox + hitbox for P1
  const m4 = makeMockCtx();
  Render2D.drawDebugBoxes(m4.ctx, st, toScreen, true);
  const s4 = m4.ops.filter((o) => o.op === 'strokeRect').map((o) => o.strokeStyle);
  assert.ok(s4.some((c) => c.includes('250, 204, 21')), 'legacy true must draw yellow pushbox');
  assert.ok(s4.some((c) => c.includes('74, 222, 128')), 'legacy true must draw green hurtbox');
  assert.ok(s4.some((c) => c.includes('248, 113, 113')), 'legacy true must draw red hitbox');
});

console.log(failures ? (`FAILED: ${failures} check(s)`) : `All ${passed} pet-kit debug checks passed.`);
process.exit(failures ? 1 : 0);
