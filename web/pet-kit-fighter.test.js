// web/pet-kit-fighter.test.js — Zero-DOM headless deterministic tests for Phase 4:
//   1. InputCore: SOCD, facing-mirrored motions (236/214/623/323/41236/632146/236236/214214/22/[4]6),
//      charge negative control, negative edge, priority arbitration, single-fire consumption,
//      history coalescing/bounding, and Gamepad deadzone + no-navigator degradation.
//   2. CombatCore: Pushbox anti-overlap, low vs stand/crouch block, air overhead vs stand/crouch block,
//      throw unblockable & throw tech, cancel chain (connect vs whiff), projectile clash & hit,
//      combo damage scaling, armor absorption, training auto-refill, and reserved zDepth check.
//   3. Archetypes & AIvAI stress: 3 distinct default archetypes (shoto/rushdown/heavy) running
//      5 full deterministic AIvAI matches with zero NaN, zero HP overflow, and zero deadlocks.
//
// Run: node web/pet-kit-fighter.test.js
'use strict';

const assert = require('assert');
const PetKit = require('./static/pet-kit');

const { Runtime, InputCore, CombatCore, AiBrain } = PetKit;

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

function pushSeq(buf, seq, facing) {
  for (const [relDir, buttons] of seq) {
    buf.pushFrame({ rawDir: mirrorDir(relDir, facing), buttons: buttons || [], facing });
  }
}

function makeTestSkills() {
  return [
    { id: 'jab', name: 'Jab', category: 'normal', input: { motion: '', buttons: ['LP'], priority: 10 }, frameData: { startup: 4, active: 3, recovery: 8 } },
    { id: 'hp', name: 'Heavy', category: 'normal', input: { motion: '', buttons: ['HP'], priority: 12 }, frameData: { startup: 8, active: 4, recovery: 16 } },
    { id: 'throw', name: 'Throw', category: 'throw', input: { motion: '', buttons: ['LP+LK'], priority: 30 }, frameData: { startup: 5, active: 3, recovery: 18 } },
    { id: 'wave', name: 'Wave', category: 'special', input: { motion: '236', buttons: ['P'], priority: 50 }, frameData: { startup: 12, active: 4, recovery: 20 } },
    { id: 'tatsu', name: 'Tatsu', category: 'special', input: { motion: '214', buttons: ['K'], priority: 52 }, frameData: { startup: 8, active: 10, recovery: 18 } },
    { id: 'dp', name: 'Upper', category: 'special', input: { motion: '623', buttons: ['P'], priority: 60 }, frameData: { startup: 5, active: 8, recovery: 24 } },
    { id: 'hcb', name: 'HalfCircle', category: 'special', input: { motion: '41236', buttons: ['P'], priority: 62 }, frameData: { startup: 6, active: 4, recovery: 20 } },
    { id: 'double-down', name: 'Quake', category: 'special', input: { motion: '22', buttons: ['P'], priority: 58 }, frameData: { startup: 10, active: 5, recovery: 22 } },
    { id: 'charge', name: 'Cannon', category: 'special', input: { motion: '[4]6', buttons: ['P'], chargeFrames: 30, priority: 55 }, frameData: { startup: 10, active: 5, recovery: 22 } },
    { id: 'kof-super', name: 'KOF Super', category: 'super', meterCost: 100, input: { motion: '632146', buttons: ['P'], priority: 95 }, frameData: { startup: 8, active: 8, recovery: 28 } },
    { id: 'dbl-qcf-super', name: 'Beam Super', category: 'super', meterCost: 100, input: { motion: '236236', buttons: ['P'], priority: 90 }, frameData: { startup: 8, active: 8, recovery: 28 } },
    { id: 'dbl-qcb-super', name: 'Flurry Super', category: 'super', meterCost: 100, input: { motion: '214214', buttons: ['P'], priority: 92 }, frameData: { startup: 8, active: 8, recovery: 28 } }
  ];
}

console.log('pet-kit fighter headless tests:');

// 1. 导出完整性与 SOCD / 双向搓招全矩阵
check('exports all 6 modules including InputCore and CombatCore', () => {
  assert.ok(PetKit.Runtime && PetKit.ActorWorld && PetKit.Render2D && PetKit.AiBrain && PetKit.InputCore && PetKit.CombatCore);
});

check('SOCD resolution cancels L+R to neutral and prioritizes Up over Down', () => {
  assert.strictEqual(InputCore.resolveSOCD({ left: true, right: true }), 5);
  assert.strictEqual(InputCore.resolveSOCD({ up: true, down: true }), 8);
  assert.strictEqual(InputCore.resolveSOCD({ up: true, down: true, right: true }), 9);
  assert.strictEqual(InputCore.resolveSOCD({ down: true, left: true }), 1);
  assert.strictEqual(InputCore.toRelativeDir(6, -1), 4);
  assert.strictEqual(InputCore.toRelativeDir(3, -1), 1);
  assert.strictEqual(InputCore.toRelativeDir(9, -1), 7);
});

check('all SF/KOF motions work for BOTH facing=+1 and facing=-1', () => {
  const skills = makeTestSkills();
  const cases = [
    { name: '236', seq: [[2], [3], [6, ['HP']]], want: 'wave' },
    { name: '214', seq: [[2], [1], [4, ['HK']]], want: 'tatsu' },
    { name: '623', seq: [[6], [2], [3, ['HP']]], want: 'dp' },
    { name: '323 shortcut', seq: [[3], [2], [3, ['LP']]], want: 'dp' },
    { name: '41236', seq: [[4], [1], [2], [3], [6, ['HP']]], want: 'hcb' },
    { name: '632146', seq: [[6], [3], [2], [1], [4], [6, ['HP']]], want: 'kof-super', meter: 100 },
    { name: '236236', seq: [[2], [3], [6], [2], [3], [6, ['LP']]], want: 'dbl-qcf-super', meter: 100 },
    { name: '214214', seq: [[2], [1], [4], [2], [1], [4, ['HP']]], want: 'dbl-qcb-super', meter: 100 },
    { name: '22', seq: [[2], [5], [2, ['HP']]], want: 'double-down' }
  ];

  for (const facing of [1, -1]) {
    for (const c of cases) {
      const buf = InputCore.createInputBuffer();
      pushSeq(buf, c.seq, facing);
      const hit = InputCore.matchCommands(buf, skills, { meter: c.meter || 0, grounded: true });
      assert.strictEqual(hit && hit.id, c.want, `facing=${facing} motion=${c.name} got ${hit && hit.id}`);
    }
  }
});

check('charge [4]6 rejects <30 frames and succeeds >=30 frames (both facings)', () => {
  const skills = makeTestSkills();
  for (const facing of [1, -1]) {
    // 反例：仅蓄力 20 帧不得触发蓄力技（应落回普通重拳）
    const shortBuf = InputCore.createInputBuffer();
    for (let i = 0; i < 20; i++) pushSeq(shortBuf, [[4]], facing);
    pushSeq(shortBuf, [[6, ['HP']]], facing);
    const shortHit = InputCore.matchCommands(shortBuf, skills, { meter: 0, grounded: true });
    assert.notStrictEqual(shortHit && shortHit.id, 'charge', `facing=${facing} 20f charge must fail`);

    // 正例：后下 1 蓄力 32 帧（同步累计 4 与 2 蓄力）再拉 6+HP 必触发
    const okBuf = InputCore.createInputBuffer();
    for (let i = 0; i < 32; i++) pushSeq(okBuf, [[1]], facing);
    pushSeq(okBuf, [[6, ['HP']]], facing);
    const okHit = InputCore.matchCommands(okBuf, skills, { meter: 0, grounded: true });
    assert.strictEqual(okHit && okHit.id, 'charge', `facing=${facing} 32f down-back charge must trigger`);
  }
});

check('negative edge triggers special on button release and never double-fires', () => {
  const skills = makeTestSkills();
  const buf = InputCore.createInputBuffer();
  pushSeq(buf, [[5, ['HP']], [2, ['HP']], [3, ['HP']], [6, []]], 1); // 松开 HP 的帧触发 236+P
  const hit = InputCore.matchCommands(buf, skills, { negativeEdge: true });
  assert.strictEqual(hit && hit.id, 'wave', 'release of HP after 236 should trigger wave via negative edge');

  // 下一帧保持中立/按住也不得重复触发
  pushSeq(buf, [[6, []]], 1);
  const dup = InputCore.matchCommands(buf, skills, { negativeEdge: true });
  assert.strictEqual(dup, null, 'consumed motion must not fire twice');
});

check('priority arbitration picks super > special > normal and prevents repeat trigger', () => {
  const skills = makeTestSkills();
  const buf = InputCore.createInputBuffer();
  pushSeq(buf, [[2], [3], [6], [2], [3], [6, ['HP']]], 1);
  const best = InputCore.matchCommands(buf, skills, { meter: 100 });
  assert.strictEqual(best && best.id, 'dbl-qcf-super', 'super must beat wave and normal HP on same frame');

  // 下一帧仍按住 HP 不得触发 5HP 或 236+P
  pushSeq(buf, [[6, ['HP']]], 1);
  const next = InputCore.matchCommands(buf, skills, { meter: 100 });
  assert.strictEqual(next, null, 'holding button on next frame must not re-fire');
});

check('input history coalesces consecutive identical frames and caps length strictly', () => {
  const buf = InputCore.createInputBuffer({ capacity: 60, historyCapacity: 12 });
  for (let i = 0; i < 10; i++) buf.pushFrame({ rawDir: 6, buttons: [], facing: 1 });
  buf.pushFrame({ rawDir: 2, buttons: ['LP'], facing: 1 });
  for (let j = 0; j < 40; j++) {
    buf.pushFrame({ rawDir: (j % 2 === 0 ? 4 : 6), buttons: [], facing: 1 });
  }
  const hist = buf.getHistory(30);
  assert.ok(hist.length <= 12, 'history must respect historyCapacity bound');
  const buf2 = InputCore.createInputBuffer();
  for (let k = 0; k < 5; k++) buf2.pushFrame({ rawDir: 6, buttons: ['HP'], facing: 1 });
  const h2 = buf2.getHistory(5);
  assert.strictEqual(h2.length, 1);
  assert.strictEqual(h2[0].frames, 5);
  assert.deepStrictEqual(h2[0].buttons, ['HP']);
});

check('Gamepad sampling applies deadzone, supports multi-pad indices, and degrades safely without navigator', () => {
  const origNav = global.navigator;
  // 无 navigator 环境不抛错
  delete global.navigator;
  assert.deepStrictEqual(InputCore.listConnectedGamepads(), []);
  const offlinePad = InputCore.createInputDevice({ type: 'gamepad', gamepadIndex: 0 });
  assert.deepStrictEqual(offlinePad.sample(), { rawDir: 5, buttons: [] });
  offlinePad.destroy();

  // 模拟双手柄：#0 左摇杆微漂移(0.2 < 0.35 死区) + 按 A(LK)；#1 推右(0.9) + 按 Y(HP)；断连安全
  const mockPads = [
    {
      index: 0, id: 'Pad Zero', connected: true, mapping: 'standard',
      axes: [0.2, -0.15],
      buttons: [{ pressed: true }, { pressed: false }, { pressed: false }, { pressed: false }]
    },
    {
      index: 1, id: 'Pad One', connected: true, mapping: 'standard',
      axes: [0.9, 0],
      buttons: [{ pressed: false }, { pressed: false }, { pressed: false }, { pressed: true }]
    }
  ];
  global.navigator = { getGamepads: () => mockPads };

  const list = InputCore.listConnectedGamepads();
  assert.strictEqual(list.length, 2);
  const d0 = InputCore.createInputDevice({ type: 'gamepad', gamepadIndex: 0, axisDeadzone: 0.35 });
  const d1 = InputCore.createInputDevice({ type: 'gamepad', gamepadIndex: 1, axisDeadzone: 0.35 });
  assert.deepStrictEqual(d0.sample(), { rawDir: 5, buttons: ['LK'] });
  assert.deepStrictEqual(d1.sample(), { rawDir: 6, buttons: ['HP'] });

  // 断连不抛错
  mockPads[1].connected = false;
  assert.deepStrictEqual(d1.sample(), { rawDir: 5, buttons: [] });
  d0.destroy();
  d1.destroy();

  if (origNav !== undefined) global.navigator = origNav;
  else delete global.navigator;
});

// 2. CombatCore 确定性判定验证
check('Pushbox prevents fighters from passing through each other over 120 frames of running together', () => {
  const match = CombatCore.createFighterMatch({ p1Archetype: 'shoto', p2Archetype: 'rushdown', seed: 42 });
  const fighters = match.getFighters();
  const minSep = fighters.p1.actor.halfW + fighters.p2.actor.halfW;

  for (let i = 0; i < 120; i++) {
    const res = match.stepFrame({ rawDir: 6, buttons: [] }, { rawDir: 4, buttons: [] });
    assert.ok(!Number.isNaN(res.state.p1.x) && !Number.isNaN(res.state.p2.x));
    const sep = Math.abs(res.state.p2.x - res.state.p1.x);
    assert.ok(sep >= minSep - 1e-3, `frame ${i}: pushbox violated sep=${sep} < ${minSep}`);
  }
});

check('low attacks break stand-block and are blocked by crouch-block', () => {
  // 站防吃下段 2LK -> 必破
  const m1 = CombatCore.createFighterMatch({ p1Archetype: 'shoto', p2Archetype: 'shoto', seed: 1 });
  m1.getFighters().p1.actor.x = 600;
  m1.getFighters().p2.actor.x = 672;
  const events1 = [];
  for (let i = 0; i < 20; i++) {
    const p1In = i === 1 ? { rawDir: 2, buttons: ['LK'] } : { rawDir: 2, buttons: [] };
    events1.push(...m1.stepFrame(p1In, { rawDir: 6, buttons: [] }).events); // P2 facing=-1, raw 6 = rel 4 (站防)
  }
  assert.ok(events1.some((e) => e.type === 'hit' && e.level === 'low'), '2LK must break standing block');

  // 蹲防挡下段 2LK -> 必挡
  const m2 = CombatCore.createFighterMatch({ p1Archetype: 'shoto', p2Archetype: 'shoto', seed: 1 });
  m2.getFighters().p1.actor.x = 600;
  m2.getFighters().p2.actor.x = 672;
  const events2 = [];
  for (let i = 0; i < 20; i++) {
    const p1In = i === 1 ? { rawDir: 2, buttons: ['LK'] } : { rawDir: 2, buttons: [] };
    events2.push(...m2.stepFrame(p1In, { rawDir: 3, buttons: [] }).events); // P2 facing=-1, raw 3 = rel 1 (蹲防)
  }
  assert.ok(events2.some((e) => e.type === 'block' && e.level === 'low'), 'crouch block must stop 2LK');
});

check('air overhead breaks crouch-block and is blocked by stand-block', () => {
  const m1 = CombatCore.createFighterMatch({ p1Archetype: 'shoto', p2Archetype: 'shoto', seed: 2 });
  m1.getFighters().p1.actor.x = 600;
  m1.getFighters().p2.actor.x = 670;
  m1.getFighters().p1.actor.y = 70;
  m1.getFighters().p1.actor.grounded = false;
  m1.getFighters().p1.state = 'jump';
  const evCrouch = [];
  for (let i = 0; i < 22; i++) {
    const p1In = i === 0 ? { rawDir: 5, buttons: ['HP'] } : { rawDir: 5, buttons: [] };
    evCrouch.push(...m1.stepFrame(p1In, { rawDir: 3, buttons: [] }).events); // P2 蹲防
  }
  assert.ok(evCrouch.some((e) => e.type === 'hit' && e.level === 'high'), 'air overhead must break crouch block');

  const m2 = CombatCore.createFighterMatch({ p1Archetype: 'shoto', p2Archetype: 'shoto', seed: 2 });
  m2.getFighters().p1.actor.x = 600;
  m2.getFighters().p2.actor.x = 670;
  m2.getFighters().p1.actor.y = 70;
  m2.getFighters().p1.actor.grounded = false;
  m2.getFighters().p1.state = 'jump';
  const evStand = [];
  for (let i = 0; i < 22; i++) {
    const p1In = i === 0 ? { rawDir: 5, buttons: ['HP'] } : { rawDir: 5, buttons: [] };
    evStand.push(...m2.stepFrame(p1In, { rawDir: 6, buttons: [] }).events); // P2 站防
  }
  assert.ok(evStand.some((e) => e.type === 'block' && e.level === 'high'), 'stand block must stop air overhead');
});

check('throw breaks block and simultaneous throws trigger throw_tech with zero damage', () => {
  const mBreak = CombatCore.createFighterMatch({ p1Archetype: 'shoto', p2Archetype: 'shoto', seed: 3 });
  mBreak.getFighters().p1.actor.x = 600;
  mBreak.getFighters().p2.actor.x = 665;
  const evBreak = [];
  for (let i = 0; i < 16; i++) {
    const p1In = i === 0 ? { rawDir: 5, buttons: ['LP', 'LK'] } : { rawDir: 5, buttons: [] };
    evBreak.push(...mBreak.stepFrame(p1In, { rawDir: 6, buttons: [] }).events); // P2 站防
  }
  assert.ok(evBreak.some((e) => e.type === 'hit' && e.isThrow), 'throw must break standing guard');
  assert.ok(mBreak.getState().p2.hp < mBreak.getState().p2.maxHp);

  const mTech = CombatCore.createFighterMatch({ p1Archetype: 'shoto', p2Archetype: 'shoto', seed: 3 });
  mTech.getFighters().p1.actor.x = 600;
  mTech.getFighters().p2.actor.x = 665;
  const evTech = [];
  for (let i = 0; i < 12; i++) {
    const both = i === 0 ? { rawDir: 5, buttons: ['LP', 'LK'] } : { rawDir: 5, buttons: [] };
    evTech.push(...mTech.stepFrame(both, both).events);
  }
  assert.ok(evTech.some((e) => e.type === 'throw_tech'), 'simultaneous throws must trigger throw_tech');
  assert.strictEqual(mTech.getState().p1.hp, mTech.getState().p1.maxHp);
  assert.strictEqual(mTech.getState().p2.hp, mTech.getState().p2.maxHp);
});

check('normal cancels into special on hit/block, but whiffed normal cannot cancel', () => {
  // 命中后取消必杀成功
  const mHit = CombatCore.createFighterMatch({ p1Archetype: 'shoto', p2Archetype: 'shoto', seed: 4 });
  mHit.getFighters().p1.actor.x = 600;
  mHit.getFighters().p2.actor.x = 670;
  const evHit = [];
  evHit.push(...mHit.stepFrame({ rawDir: 5, buttons: ['LP'] }, { rawDir: 5, buttons: [] }).events);
  let sawHit = false;
  let sawCancel = false;
  for (let i = 0; i < 20; i++) {
    let p1In = { rawDir: 5, buttons: [] };
    if (sawHit && mHit.getState().hitstop === 0) {
      // 直接在命中恢复阶段注入 236+HP
      const seq = [[2], [3], [6, ['HP']]];
      for (const [d, b] of seq) {
        const res = mHit.stepFrame({ rawDir: d, buttons: b || [] }, { rawDir: 5, buttons: [] });
        evHit.push(...res.events);
        if (res.events.some((e) => e.type === 'skill_start' && e.skillId === 'shoto-wave' && e.cancelled)) {
          sawCancel = true;
        }
      }
      break;
    }
    const r = mHit.stepFrame(p1In, { rawDir: 5, buttons: [] });
    evHit.push(...r.events);
    if (r.events.some((e) => e.type === 'hit')) sawHit = true;
  }
  assert.ok(sawHit, 'LP should hit close opponent');
  assert.ok(sawCancel, 'shoto 5LP must cancel into shoto-wave after connecting');

  // 被防后取消必杀成功
  const mBlock = CombatCore.createFighterMatch({ p1Archetype: 'shoto', p2Archetype: 'shoto', seed: 4 });
  mBlock.getFighters().p1.actor.x = 600;
  mBlock.getFighters().p2.actor.x = 670;
  let sawBlock = false;
  let sawBlockCancel = false;
  mBlock.stepFrame({ rawDir: 5, buttons: ['LP'] }, { rawDir: 6, buttons: [] }); // P2 facing=-1, raw 6 = 站防
  for (let i = 0; i < 20; i++) {
    if (sawBlock && mBlock.getState().hitstop === 0) {
      for (const [d, b] of [[2], [3], [6, ['HP']]]) {
        const res = mBlock.stepFrame({ rawDir: d, buttons: b || [] }, { rawDir: 6, buttons: [] });
        if (res.events.some((e) => e.type === 'skill_start' && e.skillId === 'shoto-wave' && e.cancelled)) {
          sawBlockCancel = true;
        }
      }
      break;
    }
    const r = mBlock.stepFrame({ rawDir: 5, buttons: [] }, { rawDir: 6, buttons: [] });
    if (r.events.some((e) => e.type === 'block')) sawBlock = true;
  }
  assert.ok(sawBlock, 'P2 should block close LP');
  assert.ok(sawBlockCancel, 'shoto 5LP must cancel into shoto-wave on block');

  // 顿帧结束前按键缓冲不丢帧（顿帧期间输入 236+HP，解冻首帧仍能触发取消）
  const mHs = CombatCore.createFighterMatch({ p1Archetype: 'shoto', p2Archetype: 'shoto', seed: 4 });
  mHs.getFighters().p1.actor.x = 600;
  mHs.getFighters().p2.actor.x = 670;
  mHs.stepFrame({ rawDir: 5, buttons: ['LP'] }, { rawDir: 5, buttons: [] });
  let hsHit = false;
  let hsCancel = false;
  for (let i = 0; i < 20; i++) {
    const r = mHs.stepFrame({ rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] });
    if (r.events.some((e) => e.type === 'hit')) {
      hsHit = true;
      break;
    }
  }
  assert.ok(hsHit && mHs.getState().hitstop >= 3, 'LP hit should enter hitstop');
  const seqHs = [[2], [3], [6, ['HP']]];
  for (const [d, b] of seqHs) {
    const r = mHs.stepFrame({ rawDir: d, buttons: b || [] }, { rawDir: 5, buttons: [] });
    if (r.events.some((e) => e.type === 'skill_start' && e.skillId === 'shoto-wave' && e.cancelled)) hsCancel = true;
  }
  for (let i = 0; i < 10 && !hsCancel; i++) {
    const r = mHs.stepFrame({ rawDir: 6, buttons: [] }, { rawDir: 5, buttons: [] });
    if (r.events.some((e) => e.type === 'skill_start' && e.skillId === 'shoto-wave' && e.cancelled)) hsCancel = true;
  }
  assert.ok(hsCancel, 'buffered special pressed during hitstop must fire on unfreeze');

  // 挥空（距离远）不可取消
  const mWhiff = CombatCore.createFighterMatch({ p1Archetype: 'shoto', p2Archetype: 'shoto', seed: 4 });
  mWhiff.getFighters().p1.actor.x = 200;
  mWhiff.getFighters().p2.actor.x = 900;
  const evWhiff = [];
  evWhiff.push(...mWhiff.stepFrame({ rawDir: 5, buttons: ['LP'] }, { rawDir: 5, buttons: [] }).events);
  for (const [d, b] of [[5], [2], [3], [6, ['HP']]]) {
    evWhiff.push(...mWhiff.stepFrame({ rawDir: d, buttons: b || [] }, { rawDir: 5, buttons: [] }).events);
  }
  assert.strictEqual(evWhiff.some((e) => e.type === 'skill_start' && e.skillId === 'shoto-wave'), false, 'whiffed LP must NOT cancel into special');
});

check('projectiles clash cleanly and single projectile deals hit damage', () => {
  const mClash = CombatCore.createFighterMatch({ p1Archetype: 'shoto', p2Archetype: 'shoto', seed: 5 });
  mClash.getFighters().p1.actor.x = 300;
  mClash.getFighters().p2.actor.x = 980;
  const evClash = [];
  for (const [d, b] of [[2], [3], [6, ['HP']]]) {
    evClash.push(...mClash.stepFrame({ rawDir: d, buttons: b || [] }, { rawDir: mirrorDir(d, -1), buttons: b || [] }).events);
  }
  for (let i = 0; i < 80; i++) {
    evClash.push(...mClash.stepFrame({ rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] }).events);
  }
  assert.ok(evClash.some((e) => e.type === 'projectile_clash'), 'opposing waves must clash');
  assert.strictEqual(mClash.getState().p1.hp, mClash.getState().p1.maxHp);
  assert.strictEqual(mClash.getState().p2.hp, mClash.getState().p2.maxHp);

  // 单波命中对手
  const mSingle = CombatCore.createFighterMatch({ p1Archetype: 'shoto', p2Archetype: 'shoto', seed: 5 });
  mSingle.getFighters().p1.actor.x = 300;
  mSingle.getFighters().p2.actor.x = 680;
  for (const [d, b] of [[2], [3], [6, ['HP']]]) {
    mSingle.stepFrame({ rawDir: d, buttons: b || [] }, { rawDir: 5, buttons: [] });
  }
  for (let i = 0; i < 90; i++) {
    mSingle.stepFrame({ rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] });
  }
  assert.ok(mSingle.getState().p2.hp < mSingle.getState().p2.maxHp, 'single fireball must damage opponent');
});

check('combo scaling reduces damage, armor absorbs hit without stun, training refills, and zDepth gates hits', () => {
  const atk = Runtime.resolveCharacterProfile({ combat: { archetype: 'shoto' } });
  const def = Runtime.resolveCharacterProfile({ combat: { archetype: 'heavy' } });
  const wave = atk.skills.find((s) => s.id === 'shoto-wave');

  // 连段补正递减
  const r0 = CombatCore.resolveAttackHit(atk, { ...def, hp: 1000, state: 'idle', comboCount: 0, grounded: true }, wave, {});
  const r3 = CombatCore.resolveAttackHit(atk, { ...def, hp: 1000, state: 'hitstun', comboCount: 4, grounded: true }, wave, {});
  assert.ok(r3.damage < r0.damage, `expected scaled dmg ${r3.damage} < ${r0.damage}`);
  assert.ok(r3.comboScaling < 1 && r3.comboScaling >= 0.35);

  // 霸体帧抗受击
  const quake = def.skills.find((s) => s.id === 'heavy-quake');
  const armorRes = CombatCore.resolveAttackHit(atk, {
    ...def, hp: 1000, state: 'attack', move: quake, moveFrame: 5, armorHitConsumed: false, grounded: true
  }, wave, {});
  assert.strictEqual(armorRes.outcome, 'armor');
  assert.strictEqual(armorRes.hitstun, 0);

  // 预留 zDepth 门控（供 Phase 5 2.5D 清版零重构复用）
  const zMiss = CombatCore.resolveAttackHit(atk, { ...def, hp: 1000, state: 'idle', z: 100, zHalf: 20, grounded: true }, wave, { attackerZ: 0, checkZ: true });
  assert.strictEqual(zMiss.outcome, 'whiff');
  assert.strictEqual(zMiss.reason, 'z_depth');

  // Training 自动回血与满气维持
  const mt = CombatCore.createFighterMatch({ mode: 'training', p1Archetype: 'shoto', p2Archetype: 'shoto', seed: 9 });
  mt.getFighters().p2.hp = 200;
  mt.getFighters().p1.meter = 10;
  for (let i = 0; i < 100; i++) {
    mt.stepFrame({ rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] });
  }
  assert.strictEqual(mt.getState().p2.hp, mt.getState().p2.maxHp, 'training must refill HP after idle');
  assert.strictEqual(mt.getState().p1.meter, mt.getState().p1.maxMeter, 'training must keep meter full');
});

// 3. 3 套原型差异化与 AIvAI 5 场压力仿真
check('3 default archetypes have distinct stats, skills, and FX configurations', () => {
  const s = Runtime.resolveCharacterProfile({ combat: { archetype: 'shoto' } });
  const r = Runtime.resolveCharacterProfile({ combat: { archetype: 'rushdown' } });
  const h = Runtime.resolveCharacterProfile({ combat: { archetype: 'heavy' } });

  assert.strictEqual(s.stats.maxHp, 1000);
  assert.strictEqual(r.stats.maxHp, 920);
  assert.strictEqual(h.stats.maxHp, 1200);
  assert.ok(r.stats.walkSpeed > s.stats.walkSpeed && s.stats.walkSpeed > h.stats.walkSpeed);

  assert.ok(s.skills.some((k) => k.id === 'shoto-wave' && k.projectile));
  assert.ok(r.skills.some((k) => k.id === 'rush-super' && k.input.motion === '214214'));
  assert.ok(h.skills.some((k) => k.id === 'heavy-cannon' && k.input.motion === '[4]6'));
  assert.ok(h.skills.some((k) => k.id === 'heavy-command-grab' && k.input.motion === '41236'));
  assert.ok(h.skills.some((k) => k.id === 'heavy-super' && k.input.motion === '632146'));
});

check('AIvAI stress: 5 full matches across all 3 archetypes finish cleanly with zero NaN or deadlocks', () => {
  const matchups = [
    ['shoto', 'rushdown', 'normal', 'hard'],
    ['rushdown', 'heavy', 'hard', 'normal'],
    ['heavy', 'shoto', 'normal', 'normal'],
    ['shoto', 'shoto', 'hard', 'hard'],
    ['rushdown', 'heavy', 'easy', 'hard']
  ];

  let totalFrames = 0;
  for (let mIdx = 0; mIdx < matchups.length; mIdx++) {
    const [a1, a2, d1, d2] = matchups[mIdx];
    const p1Prof = Runtime.resolveCharacterProfile({ combat: { archetype: a1 } });
    const p2Prof = Runtime.resolveCharacterProfile({ combat: { archetype: a2 } });
    const match = CombatCore.createFighterMatch({
      mode: 'versus',
      roundsToWin: 2,
      roundTimeSec: 25,
      p1Profile: p1Prof,
      p2Profile: p2Prof,
      seed: 1000 + mIdx
    });
    const ai1 = AiBrain.createFighterAI({ difficulty: d1, profile: p1Prof, rng: CombatCore.createMulberry32(2000 + mIdx) });
    const ai2 = AiBrain.createFighterAI({ difficulty: d2, profile: p2Prof, rng: CombatCore.createMulberry32(3000 + mIdx) });

    let finished = false;
    for (let f = 0; f < 15000; f++) {
      totalFrames++;
      const st = match.getState();
      if (st.phase === 'match_end') {
        finished = true;
        break;
      }
      const in1 = ai1.nextInput(st, 'p1');
      const in2 = ai2.nextInput(st, 'p2');
      const res = match.stepFrame(in1, in2);
      for (const side of [res.state.p1, res.state.p2]) {
        assert.ok(Number.isFinite(side.x) && Number.isFinite(side.y), `match ${mIdx} frame ${f}: NaN position`);
        assert.ok(side.hp >= 0 && side.hp <= side.maxHp, `match ${mIdx} frame ${f}: HP out of bounds ${side.hp}`);
        assert.ok(side.meter >= 0 && side.meter <= side.maxMeter, `match ${mIdx} frame ${f}: meter out of bounds`);
      }
    }
    assert.ok(finished, `match ${mIdx} (${a1} vs ${a2}) did not finish within 15000 frames`);
    assert.ok(['p1', 'p2', 'draw'].includes(match.getState().winner));
  }
  assert.ok(totalFrames >= 5000, `stress test expected >= 5000 frames, got ${totalFrames}`);
});

console.log(failures ? (`FAILED: ${failures} check(s)`) : `All ${passed} pet-kit fighter checks passed.`);
process.exit(failures ? 1 : 0);
