// web/pet-kit-brawler.test.js — Zero-DOM headless deterministic tests for Phase 5:
//   1. ActorWorld belt25d: setHorizontalBounds lock/unlock, same-z horizontal pushbox vs
//      cross-z non-blocking pass-through, and stable z-ASC depth sorting.
//   2. CombatCore createBrawlerSession:
//      - strict zDepth hit gating (same z hits, |dz| > zDepth misses for both melee & projectile)
//      - single melee swing and single player projectile each hit 3 same-z grunts ONCE per window
//      - quickSpecial (SP / quickSpecial: true) spends meter and fires special
//      - pickup heal & meter restore (same z only)
//      - full 3-zone lock/clear/unlock progression -> Boss phase 2 transition -> Boss KO -> victory
//   3. AiBrain createBrawlerEnemyAI:
//      - global Attack Token Pool caps concurrent attackers <= 2 with 5 enemies on screen
//      - boss phase 2 triggers below 50% HP and fires onBossPhaseChange
//   4. Render2D: drawBeltStageBackground & drawBrawlerScene smoke check with mock Canvas 2D ctx.
//
// Run: node web/pet-kit-brawler.test.js
'use strict';

const assert = require('assert');
const PetKit = require('./static/pet-kit');

const { Runtime, ActorWorld, CombatCore, AiBrain, Render2D } = PetKit;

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

console.log('pet-kit brawler (2.5D) headless tests:');

check('belt25d ActorWorld isolates pushbox by z-band, clamps horizontal bounds, and sorts by z ASC', () => {
  const w = ActorWorld.createWorld({
    mode: 'belt25d',
    bounds: { minX: 0, maxX: 2000, minY: 0, maxY: 720, minZ: 0, maxZ: 180 }
  });
  const a = w.addActor({ id: 'a', x: 300, y: 0, z: 90, halfW: 30, zHalf: 20, height: 120 });
  const sameZ = w.addActor({ id: 'b', x: 310, y: 0, z: 95, halfW: 30, zHalf: 20, height: 120 });
  const otherZ = w.addActor({ id: 'c', x: 305, y: 0, z: 20, halfW: 30, zHalf: 20, height: 120 });

  w.step(1 / 60);

  // 同纵深发生水平推挤分离，z 不被扭曲
  assert.ok(Math.abs(sameZ.x - a.x) >= a.halfW + sameZ.halfW - 1e-3, 'same-z actors must separate horizontally');
  assert.strictEqual(a.z, 90, 'belt25d pushbox must not drift z coordinate');
  // 不同纵深绝不互相挡路或产生位移
  assert.strictEqual(otherZ.x, 305, 'different z-lane actor must remain unblocked');

  // 动态锁定水平边界（锁屏）
  w.setHorizontalBounds(400, 900);
  assert.ok(a.x >= 400 + a.halfW - 1e-6, 'actor must clamp to locked minX');
  assert.ok(otherZ.x >= 400 + otherZ.halfW - 1e-6, 'all actors must clamp to locked minX');

  // 稳定按 z ASC 排序
  const sorted = w.getDepthSortedActors();
  assert.deepStrictEqual(sorted.map((x) => x.id), ['c', 'a', 'b']);
});

check('brawler strict zDepth: melee hits same z, strictly misses |dz| > zDepth, hits 3 enemies ONCE each', () => {
  const heroProf = Runtime.resolveCharacterProfile({}, { archetype: 'shoto' });
  const gruntProf = Runtime.resolveCharacterProfile({}, { archetype: 'rushdown' });

  const session = CombatCore.createBrawlerSession({
    stageWidth: 1600,
    minZ: 0,
    maxZ: 180,
    actors: [
      { id: 'hero', team: 'player', role: 'hero', profile: heroProf, x: 300, z: 90, zHalf: 10, facing: 1, maxHp: 1200, meter: 100 },
      { id: 'g1', team: 'enemy', role: 'grunt', profile: gruntProf, x: 372, z: 90, zHalf: 10, facing: -1, maxHp: 500, hp: 500 },
      { id: 'g2', team: 'enemy', role: 'grunt', profile: gruntProf, x: 388, z: 114, zHalf: 10, facing: -1, maxHp: 500, hp: 500 },
      { id: 'g3', team: 'enemy', role: 'grunt', profile: gruntProf, x: 388, z: 66, zHalf: 10, facing: -1, maxHp: 500, hp: 500 },
      // z 差 40 > shoto HP zDepth(28)（strictZDepth 下即使同 x 也必须判定未命中！）
      { id: 'far', team: 'enemy', role: 'grunt', profile: gruntProf, x: 385, z: 130, zHalf: 10, facing: -1, maxHp: 500, hp: 500 }
    ]
  });

  // 挥出一记重拳（HP），确保一帧按压后等待完整攻击窗结束
  const hitCounts = { g1: 0, g2: 0, g3: 0, far: 0 };
  session.stepFrame({ rawDir: 5, buttons: ['HP'] }, {});
  for (let i = 0; i < 40; i++) {
    const res = session.stepFrame({ rawDir: 5, buttons: [] }, {});
    for (const ev of res.events) {
      if (ev.type === 'hit' && ev.attackerId === 'hero') {
        hitCounts[ev.defenderId] = (hitCounts[ev.defenderId] || 0) + 1;
      }
    }
  }

  assert.strictEqual(hitCounts.g1, 1, 'g1 must take damage exactly once per attack window');
  assert.strictEqual(hitCounts.g2, 1, 'g2 must take damage exactly once per attack window');
  assert.strictEqual(hitCounts.g3, 1, 'g3 must take damage exactly once per attack window');
  assert.strictEqual(hitCounts.far, 0, 'out-of-depth enemy must NEVER be hit');
  assert.strictEqual(session.getActorById('far').hp, 500, 'far enemy HP must remain untouched');
});

check('brawler quickSpecial projectile pierces 3 same-z enemies ONCE each and misses far z lane', () => {
  const heroProf = Runtime.resolveCharacterProfile({}, { archetype: 'shoto' });
  const gruntProf = Runtime.resolveCharacterProfile({}, { archetype: 'rushdown' });

  const session = CombatCore.createBrawlerSession({
    stageWidth: 1600,
    minZ: 0,
    maxZ: 180,
    quickSpecialMeterCost: 25,
    actors: [
      { id: 'hero', team: 'player', role: 'hero', profile: heroProf, x: 200, z: 90, facing: 1, maxHp: 1200, meter: 60 },
      { id: 'g1', team: 'enemy', role: 'grunt', profile: gruntProf, x: 420, z: 90, facing: -1, maxHp: 400, hp: 400 },
      { id: 'g2', team: 'enemy', role: 'grunt', profile: gruntProf, x: 520, z: 96, facing: -1, maxHp: 400, hp: 400 },
      { id: 'g3', team: 'enemy', role: 'grunt', profile: gruntProf, x: 620, z: 84, facing: -1, maxHp: 400, hp: 400 },
      // shoto wave zDepth=30，差 46 严格未命中
      { id: 'far', team: 'enemy', role: 'grunt', profile: gruntProf, x: 520, z: 136, facing: -1, maxHp: 400, hp: 400 }
    ]
  });

  const hitCounts = { g1: 0, g2: 0, g3: 0, far: 0 };
  let spawnCount = 0;
  // 连续按住 SP 110 帧：必须仅在按下边沿触发 1 次快捷必杀，防止长按连发烧光气槽
  for (let i = 0; i < 110; i++) {
    const res = session.stepFrame({ rawDir: 5, buttons: ['SP'] }, {});
    for (const ev of res.events) {
      if (ev.type === 'projectile_spawn') spawnCount += 1;
      if (ev.type === 'hit' && ev.attackerId === 'hero') {
        hitCounts[ev.defenderId] = (hitCounts[ev.defenderId] || 0) + 1;
      }
    }
  }
  assert.strictEqual(spawnCount, 1, 'holding SP must trigger quick special exactly once (edge-triggered)');
  assert.strictEqual(hitCounts.g1, 1);
  assert.strictEqual(hitCounts.g2, 1);
  assert.strictEqual(hitCounts.g3, 1);
  assert.strictEqual(hitCounts.far, 0, 'projectile must respect strict zDepth');
  assert.strictEqual(session.getActorById('far').hp, 400);
});

check('brawler Enemy AI Attack Token Pool strictly caps concurrent attackers <= 2 with 5 enemies', () => {
  const heroProf = Runtime.resolveCharacterProfile({}, { archetype: 'shoto' });
  const gruntProf = Runtime.resolveCharacterProfile({}, { archetype: 'rushdown' });
  const ai = AiBrain.createBrawlerEnemyAI({
    maxSimultaneousAttackers: 2,
    rng: CombatCore.createMulberry32(77)
  });

  const actors = [
    { id: 'hero', team: 'player', role: 'hero', profile: heroProf, x: 500, z: 90, facing: 1, maxHp: 5000, hp: 5000 }
  ];
  for (let i = 1; i <= 5; i++) {
    actors.push({
      id: 'grunt-' + i, team: 'enemy', role: 'grunt', profile: gruntProf,
      x: 400 + i * 70, z: 90 + (i - 3) * 8, facing: -1, maxHp: 500, hp: 500
    });
  }
  const session = CombatCore.createBrawlerSession({ stageWidth: 1600, minZ: 0, maxZ: 180, actors });

  let maxObservedActive = 0;
  let maxAttackingSimultaneous = 0;
  for (let f = 0; f < 400; f++) {
    const res = session.stepFrame({ rawDir: 5, buttons: [] }, (st, enemy) => ai.nextInput(st, enemy));
    const held = ai.getActiveAttackerIds().length;
    if (held > maxObservedActive) maxObservedActive = held;
    assert.ok(held <= 2, `frame ${f}: expected <=2 active tokens, got ${held}`);

    const attackingCount = res.state.actors.filter((a) => a.team === 'enemy' && a.state === 'attack').length;
    if (attackingCount > maxAttackingSimultaneous) maxAttackingSimultaneous = attackingCount;
    assert.ok(attackingCount <= 2, `frame ${f}: expected <=2 simultaneously attacking enemies, got ${attackingCount}`);
  }
  assert.ok(maxObservedActive === 2, `expected token pool to reach capacity 2, got ${maxObservedActive}`);
});

check('brawler pickups only collect on matching z-depth and restore HP/meter properly', () => {
  const heroProf = Runtime.resolveCharacterProfile({}, { archetype: 'shoto' });
  const session = CombatCore.createBrawlerSession({
    stageWidth: 1280,
    minZ: 0,
    maxZ: 180,
    actors: [{ id: 'hero', team: 'player', role: 'hero', profile: heroProf, x: 200, z: 90, hp: 500, maxHp: 1000, meter: 10 }],
    pickups: [
      { id: 'wrong-z', kind: 'heal', x: 200, z: 160, value: 300, zDepth: 30 },
      { id: 'heal-ok', kind: 'heal', x: 260, z: 90, value: 300, zDepth: 34 },
      { id: 'meter-ok', kind: 'meter', x: 290, z: 90, value: 45, zDepth: 34 }
    ]
  });

  // 静止一帧不得拾取 wrong-z
  session.stepFrame({ rawDir: 5, buttons: [] }, {});
  assert.strictEqual(session.getState().player.hp, 500);
  assert.strictEqual(session.getState().pickups.length, 3);

  // 向右走到 x >= 290，拾取 heal 与 meter
  const pickupEvents = [];
  for (let i = 0; i < 40; i++) {
    const res = session.stepFrame({ rawDir: 6, buttons: [] }, {});
    res.events.forEach((ev) => { if (ev.type === 'pickup') pickupEvents.push(ev); });
  }
  assert.strictEqual(pickupEvents.length, 2);
  assert.strictEqual(session.getState().player.hp, 800);
  assert.strictEqual(session.getState().player.meter, 55);
  assert.strictEqual(session.getState().pickups.length, 1, 'wrong-z pickup must remain untouched');
});

check('brawler 3-zone lock/unlock/boss phase-2/victory full flow completes with zero NaN and no deadlock', () => {
  const heroProf = Runtime.resolveCharacterProfile({}, { archetype: 'shoto' });
  const gruntProf = Runtime.resolveCharacterProfile({}, { archetype: 'rushdown' });
  const bossProf = Runtime.resolveCharacterProfile({ persona: { defaultName: 'TestBoss' } }, { archetype: 'heavy' });
  let bossPhaseTriggered = false;

  const ai = AiBrain.createBrawlerEnemyAI({
    maxSimultaneousAttackers: 2,
    rng: CombatCore.createMulberry32(99),
    onBossPhaseChange: (_actor, ph) => { if (ph === 2) bossPhaseTriggered = true; }
  });

  const session = CombatCore.createBrawlerSession({
    stageWidth: 3200,
    viewWidth: 1280,
    minZ: 0,
    maxZ: 180,
    enemyKoDespawnFrames: 6,
    actors: [{ id: 'hero', team: 'player', role: 'hero', profile: heroProf, x: 180, z: 90, hp: 2000, maxHp: 2000, meter: 100 }],
    zones: [
      {
        id: 'z1', name: 'Zone 1', triggerX: 250, lockMinX: 0, lockMaxX: 1280,
        waves: [
          { enemies: [{ id: 'e1', role: 'grunt', profile: gruntProf, x: 380, z: 90, hp: 60, maxHp: 60 }] },
          { enemies: [{ id: 'e2', role: 'grunt', profile: gruntProf, x: 420, z: 90, hp: 60, maxHp: 60 }] }
        ]
      },
      {
        id: 'z2', name: 'Zone 2', triggerX: 1200, lockMinX: 900, lockMaxX: 2180,
        waves: [
          { enemies: [{ id: 'e3', role: 'elite', profile: heroProf, x: 1350, z: 90, hp: 80, maxHp: 80 }] }
        ]
      },
      {
        id: 'z3', name: 'Zone 3', triggerX: 2150, lockMinX: 1900, lockMaxX: 3200,
        waves: [
          { enemies: [{ id: 'boss', role: 'boss', profile: bossProf, x: 2350, z: 90, hp: 220, maxHp: 220 }] }
        ]
      }
    ]
  });

  const seenZonesLocked = [];
  const seenZonesCleared = [];
  let sawBossPhaseEvent = false;
  let sawVictory = false;

  for (let f = 0; f < 3000; f++) {
    const cur = session.getState();
    if (cur.phase === 'victory') {
      sawVictory = true;
      break;
    }
    const livingEnemy = cur.actors.find((a) => a.team === 'enemy' && a.hp > 0);
    let inp = { rawDir: 6, buttons: [] };
    if (livingEnemy) {
      const dx = livingEnemy.x - cur.player.x;
      const dz = livingEnemy.z - cur.player.z;
      if (Math.abs(dz) > 16) {
        inp = { rawDir: dz > 0 ? 2 : 8, buttons: [] };
      } else if (Math.abs(dx) > 95) {
        inp = { rawDir: dx > 0 ? 6 : 4, buttons: [] };
      } else {
        inp = { rawDir: dx >= 0 ? 6 : 4, buttons: (f % 3 === 0) ? ['HP'] : [] };
      }
    }

    const res = session.stepFrame(inp, (st, enemy) => ai.nextInput(st, enemy));
    for (const act of res.state.actors) {
      assert.ok(Number.isFinite(act.x) && Number.isFinite(act.y) && Number.isFinite(act.z), `NaN coord on frame ${f}`);
      assert.ok(act.hp >= 0 && act.hp <= act.maxHp, `HP out of bounds on frame ${f}`);
      assert.ok(act.meter >= 0 && act.meter <= act.maxMeter, `meter out of bounds on frame ${f}`);
    }
    for (const ev of res.events) {
      if (ev.type === 'zone_locked') seenZonesLocked.push(ev.zoneId);
      if (ev.type === 'zone_cleared') seenZonesCleared.push(ev.zoneId);
      if (ev.type === 'boss_phase' && ev.phase === 2) sawBossPhaseEvent = true;
      if (ev.type === 'stage_cleared') sawVictory = true;
    }
  }

  assert.deepStrictEqual(seenZonesLocked, ['z1', 'z2', 'z3']);
  assert.deepStrictEqual(seenZonesCleared, ['z1', 'z2', 'z3']);
  assert.ok(sawBossPhaseEvent, 'expected boss_phase event when boss drops below 50% HP');
  assert.ok(bossPhaseTriggered, 'expected AI onBossPhaseChange callback');
  assert.ok(sawVictory, 'expected full 3-zone brawler session to reach victory');
  assert.strictEqual(session.getState().kills, 4);
  assert.ok(session.getState().score > 0);
});

check('Render2D drawBeltStageBackground & drawBrawlerScene execute cleanly on minimal mock ctx', () => {
  const ops = [];
  const grad = { addColorStop() {} };
  const ctx = {
    globalAlpha: 1,
    fillStyle: '',
    strokeStyle: '',
    lineWidth: 1,
    font: '',
    textAlign: '',
    textBaseline: '',
    save() {},
    restore() {},
    translate() {},
    scale() {},
    beginPath() {},
    moveTo() {},
    lineTo() {},
    arc() {},
    ellipse() {},
    fill() {},
    stroke() {},
    fillRect(...args) { ops.push(['fillRect', args]); },
    strokeRect() {},
    fillText(txt) { ops.push(['fillText', txt]); },
    strokeText() {},
    createLinearGradient() { return grad; }
  };

  const heroProf = Runtime.resolveCharacterProfile({}, { archetype: 'shoto' });
  const bossProf = Runtime.resolveCharacterProfile({}, { archetype: 'heavy' });
  const session = CombatCore.createBrawlerSession({
    actors: [
      { id: 'hero', team: 'player', role: 'hero', profile: heroProf, x: 200, z: 90, meter: 40 },
      { id: 'boss', team: 'enemy', role: 'boss', profile: bossProf, x: 600, z: 90, hp: 500, maxHp: 1200 }
    ],
    pickups: [{ id: 'p1', kind: 'heal', x: 350, z: 90, value: 200 }],
    zones: [{ id: 'z1', triggerX: 900, lockMinX: 0, lockMaxX: 1280, waves: [] }]
  });
  const res = session.stepFrame({ rawDir: 6, buttons: [] }, {});
  const out = Render2D.drawBrawlerScene(ctx, res.state, { viewW: 960, viewH: 540, showBoxes: true, showInputHistory: true });
  assert.ok(out && typeof out.toBeltScreen === 'function');
  assert.ok(ops.some((o) => o[0] === 'fillText' && String(o[1]).includes('GO →')));
  assert.ok(ops.some((o) => o[0] === 'fillText' && String(o[1]).includes('BOSS')));
});

console.log(failures ? (`FAILED: ${failures} check(s)`) : `All ${passed} pet-kit brawler checks passed.`);
process.exit(failures ? 1 : 0);
