'use strict';

const assert = require('assert');
const PetKit = require('./static/pet-kit');

let passed = 0;
function check(name, fn) {
  fn();
  passed++;
  console.log('  ok  ' + name);
}

console.log('pet-kit core headless tests:');

check('exports VERSION, Runtime, ActorWorld, Render2D, AiBrain, InputCore, CombatCore', () => {
  assert.strictEqual(typeof PetKit.VERSION, 'string');
  assert.ok(PetKit.Runtime);
  assert.ok(PetKit.ActorWorld);
  assert.ok(PetKit.Render2D);
  assert.ok(PetKit.AiBrain);
  assert.ok(PetKit.InputCore);
  assert.ok(PetKit.CombatCore);
  assert.deepStrictEqual(Object.keys(PetKit), ['VERSION', 'Runtime', 'ActorWorld', 'Render2D', 'AiBrain', 'InputCore', 'CombatCore']);
});

check('resolveCharacterProfile merges v1/v2/v3 manifests with 3 built-in archetypes', () => {
  const { Runtime } = PetKit;
  assert.deepStrictEqual(Object.keys(Runtime.DEFAULT_ARCHETYPES).sort(), ['heavy', 'rushdown', 'shoto']);

  // v1 minimal manifest falls back cleanly to shoto defaults + 9 codex animations
  const v1 = Runtime.resolveCharacterProfile({ id: 'simple-bot', displayName: 'Simple' });
  assert.strictEqual(v1.combat.archetype, 'shoto');
  assert.strictEqual(v1.stats.maxHp, 1000);
  assert.strictEqual(Object.keys(v1.animations).length, 9);
  assert.ok(v1.skills.length >= 8);

  // v3 manifest with overrides + rushdown archetype
  const v3 = Runtime.resolveCharacterProfile({
    schemaVersion: 3,
    id: 'mint-cat',
    displayName: 'Mint Cat',
    persona: { defaultName: '薄荷喵', traits: { liveliness: 0.9, caution: 0.2 } },
    stats: { maxHp: 940, walkSpeed: 290 },
    combat: { archetype: 'rushdown', zDepthDefault: 32 },
    skills: [{ id: 'custom-slash', name: 'Mint Slash', category: 'special', input: { motion: '236', buttons: ['HP'] } }],
    puzzle: { pattern: 'speed' },
    rpg: { role: 'assassin' }
  }, {
    name: 'Mint Prime',
    traits: { aggression: 0.95 },
    combatArchetype: 'heavy'
  });
  assert.strictEqual(v3.displayName, 'Mint Prime');
  assert.strictEqual(v3.combat.archetype, 'heavy');
  assert.strictEqual(v3.persona.traits.liveliness, 0.9);
  assert.strictEqual(v3.persona.traits.aggression, 0.95);
  assert.strictEqual(v3.stats.maxHp, 940);
  assert.strictEqual(v3.stats.weight, 1.35);
  assert.ok(v3.skills.some((s) => s.id === 'custom-slash'));
  assert.deepStrictEqual(v3.puzzle, { pattern: 'speed' });
  assert.deepStrictEqual(v3.rpg, { role: 'assassin' });
});

check('resolveCharacterProfile normalizes locomotion safely and guards against prototype pollution', () => {
  const { Runtime } = PetKit;

  // 缺失或非法类型时安全返回 null
  assert.strictEqual(Runtime.resolveCharacterProfile({ id: 'no-loc' }).locomotion, null);
  assert.strictEqual(Runtime.resolveCharacterProfile({ id: 'arr-loc', locomotion: ['bad'] }).locomotion, null);
  assert.strictEqual(Runtime.resolveCharacterProfile({ id: 'str-loc', locomotion: 'platformer' }).locomotion, null);

  // 正常输入 + 去重裁剪 + 原型污染键过滤
  const rawLoc = JSON.parse(`{
    "supportedModes": [" platformer ", "side-stg", "platformer", "", 123, "__proto__", "arpg-8dir"],
    "defaultMode": "  side-stg ",
    "facingPolicies": {
      "side-stg": " lock-right ",
      "arpg-8dir": "8dir",
      "bad": 42,
      "__proto__": "evil",
      "constructor": "evil",
      "prototype": "evil"
    },
    "symmetricMirror": {
      "horizontalMirrorRightToLeft": false,
      "leftNativeAnimations": [" running-left ", "running-left", "", 99, "constructor"]
    },
    "projectileStyle": {
      "color": " #f43f5e ",
      "accentColor": "#fda4af",
      "shape": "rose-orb"
    }
  }`);
  const profile = Runtime.resolveCharacterProfile({ id: 'neko-v3', locomotion: rawLoc });
  assert.deepStrictEqual(profile.locomotion, {
    supportedModes: ['platformer', 'side-stg', 'arpg-8dir'],
    defaultMode: 'side-stg',
    facingPolicies: { 'side-stg': 'lock-right', 'arpg-8dir': '8dir' },
    symmetricMirror: {
      horizontalMirrorRightToLeft: false,
      leftNativeAnimations: ['running-left']
    },
    projectileStyle: {
      color: '#f43f5e',
      accentColor: '#fda4af',
      shape: 'rose-orb'
    }
  });
  assert.strictEqual(({}).polluted, undefined);
  assert.strictEqual(Object.prototype.hasOwnProperty.call(profile.locomotion.facingPolicies, 'constructor'), false);
  assert.strictEqual(Object.prototype.hasOwnProperty.call(profile.locomotion.facingPolicies, 'prototype'), false);

  // defaultMode 缺失时回退 supportedModes 首项；symmetricMirror 缺失时给安全默认值
  const minimal = Runtime.resolveCharacterProfile({
    id: 'min-loc',
    locomotion: { supportedModes: ['arpg-8dir', 'iso-tactic'], projectileStyle: {} }
  });
  assert.strictEqual(minimal.locomotion.defaultMode, 'arpg-8dir');
  assert.deepStrictEqual(minimal.locomotion.symmetricMirror, {
    horizontalMirrorRightToLeft: true,
    leftNativeAnimations: []
  });
  assert.strictEqual(minimal.locomotion.projectileStyle, null);
});

check('ANIMATION_FALLBACK_CHAINS covers 2D locomotion tracks, stays acyclic, and resolves fallback flags', () => {
  const { Runtime } = PetKit;
  const chains = Runtime.ANIMATION_FALLBACK_CHAINS;
  const baseAnims = Runtime.CODEX_DEFAULT_ANIMATIONS;
  const expectedNewTracks = [
    'crouch-walk', 'aim-right', 'aim-up', 'aim-diag-up', 'aim-diag-down', 'crouch-shoot',
    'walk-up-right', 'walk-down-right', 'walk-up-left', 'walk-down-left', 'atk-up', 'atk-down',
    'stg-side-idle', 'stg-side-up', 'stg-side-down',
    'stg-vert-idle', 'stg-vert-left', 'stg-vert-right',
    'idle-up', 'idle-down', 'idle-right', 'climb', 'swim'
  ];

  const baseOnly = Runtime.resolveCharacterProfile({ id: 'base-only-2d' });
  for (const track of expectedNewTracks) {
    assert.ok(Array.isArray(chains[track]) && chains[track].length > 0, `missing fallback chain for ${track}`);
    const spec = Runtime.getAnimationSpec(baseOnly, track);
    assert.strictEqual(spec.isFallback, true, `expected ${track} to fall back on base-only sheet`);
    assert.ok(Object.prototype.hasOwnProperty.call(baseAnims, spec.name), `${track} resolved to non-base anim ${spec.name}`);
  }

  // 直接声明新动作时 isFallback 必须为 false
  const withLocomotion = Runtime.resolveCharacterProfile({
    schemaVersion: 3,
    frame: { width: 192, height: 208 },
    animations: {
      idle: { row: 0, frames: 4 },
      crouch: { row: 0, frames: 2 },
      'crouch-walk': { row: 0, frames: 4 },
      'stg-side-idle': { row: 0, frames: 4 },
      'stg-vert-idle': { row: 0, frames: 4 },
      'walk-up-right': { row: 0, frames: 4 }
    }
  });
  for (const direct of ['crouch', 'crouch-walk', 'stg-side-idle', 'stg-vert-idle', 'walk-up-right']) {
    const spec = Runtime.getAnimationSpec(withLocomotion, direct);
    assert.strictEqual(spec.name, direct);
    assert.strictEqual(spec.isFallback, false, `expected direct hit for ${direct}`);
  }

  // 全表无环路且每条链都能直接命中至少一个基础态
  for (const key of Object.keys(chains)) {
    const visiting = new Set();
    const visit = (node) => {
      if (Object.prototype.hasOwnProperty.call(baseAnims, node)) return true;
      assert.strictEqual(visiting.has(node), false, `cycle detected in fallback chain at ${node}`);
      const next = chains[node];
      assert.ok(Array.isArray(next) && next.length > 0, `dead end fallback node ${node}`);
      visiting.add(node);
      const reachable = next.every((target) => visit(target));
      visiting.delete(node);
      return reachable;
    };
    assert.strictEqual(visit(key), true, `fallback chain ${key} does not converge to base animations`);
    assert.ok(chains[key].some((t) => Object.prototype.hasOwnProperty.call(baseAnims, t)), `${key} must have a single-hop base fallback`);
  }
});

check('SpriteClock handles uneven durations, col offsets, loop:false->next, pause, replay, and seek', () => {
  const { Runtime } = PetKit;
  const ends = [];
  const profile = Runtime.resolveCharacterProfile({
    schemaVersion: 2,
    frame: { width: 64, height: 64 },
    fps: 10,
    defaultAnimation: 'idle',
    sheets: {
      main: { fileName: 'main.png', frameWidth: 64, frameHeight: 64, columns: 8, rows: 2, sheetWidth: 512, sheetHeight: 128, fps: 10 }
    },
    animations: {
      idle: { sheet: 'main', row: 0, col: 0, frames: 2, frameDurationsMs: [100, 300], loop: true },
      burst: { sheet: 'main', row: 1, col: 3, frames: 3, frameDurationsMs: [50, 75, 100], loop: false, next: 'idle' },
      ko: { sheet: 'main', row: 1, col: 0, frames: 2, frameDurationsMs: [60, 60], loop: false }
    }
  });

  const clock = Runtime.createSpriteClock(profile, {
    onAnimationEnd: (from, to) => ends.push({ from, to })
  });

  // Uneven idle frames
  assert.strictEqual(clock.getCurrentFrame().frameIndex, 0);
  clock.step(90);
  assert.strictEqual(clock.getCurrentFrame().frameIndex, 0);
  clock.step(20); // 110ms total -> frame 1 (needs 300ms)
  assert.strictEqual(clock.getCurrentFrame().frameIndex, 1);
  clock.step(250); // still on frame 1 (260/300ms)
  assert.strictEqual(clock.getCurrentFrame().frameIndex, 1);
  clock.step(40); // wraps to frame 0
  assert.strictEqual(clock.getCurrentFrame().frameIndex, 0);

  // Pause stops clock progression
  clock.setPaused(true);
  clock.step(500);
  assert.strictEqual(clock.getCurrentFrame().frameIndex, 0);
  clock.setPaused(false);

  // col offset + loop:false -> next transition
  clock.setAnimation('burst');
  const b0 = clock.getCurrentFrame();
  assert.strictEqual(b0.row, 1);
  assert.strictEqual(b0.col, 3);
  assert.strictEqual(b0.sx, 3 * 64);
  clock.step(60); // 10ms into frame 1
  assert.strictEqual(clock.getCurrentFrame().col, 4);
  clock.step(200); // finishes burst (remaining 100 -> 0ms into idle frame 0 -> 35ms into idle)
  assert.strictEqual(clock.getCurrentFrame().resolvedAnimation, 'idle');
  assert.deepStrictEqual(ends, [{ from: 'burst', to: 'idle' }]);

  // One-shot without next stops at final frame and replay resets
  clock.setAnimation('ko');
  clock.step(500);
  assert.strictEqual(clock.getCurrentFrame().finished, true);
  assert.strictEqual(clock.getCurrentFrame().frameIndex, 1);
  clock.replay();
  assert.strictEqual(clock.getCurrentFrame().finished, false);
  assert.strictEqual(clock.getCurrentFrame().frameIndex, 0);

  // Normalized progress seek
  clock.setAnimation('burst');
  assert.strictEqual(clock.setNormalizedProgress(0).frameIndex, 0);
  assert.strictEqual(clock.setNormalizedProgress(0.5).frameIndex, 1);
  assert.strictEqual(clock.setNormalizedProgress(0.99).frameIndex, 2);
});

check('SpriteClock resolves combat fallback aliases cleanly', () => {
  const { Runtime } = PetKit;
  const profile = Runtime.resolveCharacterProfile({ id: 'base-only' });
  const clock = Runtime.createSpriteClock(profile, { initialAnimation: 'sp-projectile' });
  assert.strictEqual(clock.getCurrentFrame().resolvedAnimation, 'waving');
  clock.setAnimation('fight-idle');
  assert.strictEqual(clock.getCurrentFrame().resolvedAnimation, 'idle');
});

check('ActorWorld ground & side2d separate overlaps deterministically, respect pinned actors, and clamp bounds', () => {
  const { ActorWorld } = PetKit;
  for (const mode of ['ground', 'side2d']) {
    const hits = [];
    const world = ActorWorld.createWorld({
      mode,
      bounds: { minX: 0, maxX: 400, minY: 0, maxY: 300 },
      onCollision: (a, b, info) => hits.push({ a: a.id, b: b.id, mode: info.mode, depth: info.depth })
    });

    const a = world.addActor({ id: 'a', x: 200, y: 0, halfW: 30, height: 100 });
    const b = world.addActor({ id: 'b', x: 210, y: 0, halfW: 30, height: 100 });
    world.step(1 / 60);
    assert.ok(Math.abs(b.x - a.x) >= a.halfW + b.halfW - 1e-4, mode + ' overlap remained');
    assert.ok(hits.length === 1 && hits[0].mode === mode, mode + ' expected collision callback');
    assert.ok(!Number.isNaN(a.x) && !Number.isNaN(b.x));

    // Pinned dragged actor pushes unpinned actor out without moving itself
    a.pinned = true;
    a.x = 220;
    b.x = 230;
    world.step(1 / 60);
    assert.strictEqual(a.x, 220, mode + ' pinned actor must stay put');
    assert.ok(b.x >= a.x + a.halfW + b.halfW - 1e-4, mode + ' unpinned actor must be pushed away');

    // Bounds clamping
    b.x = 9999;
    world.step(1 / 60);
    assert.strictEqual(b.x, 400 - b.halfW, mode + ' right edge clamp failed');
  }
});

check('ActorWorld free2d & belt25d resolve elliptical (x,z) MTV with zero overlap and no NaN', () => {
  const { ActorWorld } = PetKit;

  // free2d: zero gravity, full (x, z) separation
  const free = ActorWorld.createWorld({
    mode: 'free2d',
    bounds: { minX: 0, maxX: 500, minY: 0, maxY: 500, minZ: 0, maxZ: 400 }
  });
  const f1 = free.addActor({ id: 'p1', x: 200, y: 120, z: 200, halfW: 30, zHalf: 24 });
  const f2 = free.addActor({ id: 'p2', x: 200, y: 120, z: 200, halfW: 30, zHalf: 24 });
  free.step(1 / 60);
  const fnx = (f2.x - f1.x) / (f1.halfW + f2.halfW);
  const fnz = (f2.z - f1.z) / (f1.zHalf + f2.zHalf);
  assert.ok(fnx * fnx + fnz * fnz >= 1 - 1e-3, 'free2d actors still overlapping');
  assert.strictEqual(f1.y, 0);
  assert.strictEqual(free.getGravity(), 0);

  // belt25d: gravity active, airborne actor passes over grounded actor on y axis
  const belt = ActorWorld.createWorld({
    mode: 'belt25d',
    bounds: { minX: 0, maxX: 800, minY: 0, maxY: 500, minZ: 100, maxZ: 300 }
  });
  const g1 = belt.addActor({ id: 'g1', x: 300, y: 0, z: 200, halfW: 32, zHalf: 20, height: 100 });
  const air = belt.addActor({ id: 'air', x: 300, y: 200, vy: 0, z: 200, halfW: 32, zHalf: 20, height: 100 });
  belt.step(1 / 60);
  assert.strictEqual(g1.x, 300, 'grounded actor should not separate from high airborne actor');
  assert.ok(air.y < 200, 'belt25d gravity must pull airborne actor down');
  assert.ok(!Number.isNaN(air.y));
});

check('Render2D draws flipped bottom-center frame and height-aware ground shadow safely', () => {
  const ops = [];
  const ctx = {
    globalAlpha: 1,
    globalCompositeOperation: 'source-over',
    fillStyle: '#000',
    save() { ops.push(['save']); },
    restore() { ops.push(['restore']); },
    translate(x, y) { ops.push(['translate', x, y]); },
    scale(x, y) { ops.push(['scale', x, y]); },
    drawImage(img, sx, sy, sw, sh, dx, dy, dw, dh) { ops.push(['drawImage', sx, sy, sw, sh, dx, dy, dw, dh]); },
    fillRect(x, y, w, h) { ops.push(['fillRect', x, y, w, h]); },
    beginPath() { ops.push(['beginPath']); },
    ellipse(x, y, rx, ry) { ops.push(['ellipse', x, y, rx, ry]); },
    fill() { ops.push(['fill']); }
  };
  const ok = PetKit.Render2D.drawPetFrame(ctx, { image: { width: 256, height: 64 }, sx: 64, sy: 0, sw: 64, sh: 64 }, {
    x: 150, y: 300, facing: -1, scale: 2, flashAlpha: 0.5
  });
  assert.strictEqual(ok, true);
  assert.ok(ops.some((o) => o[0] === 'scale' && o[1] === -1 && o[2] === 1));
  assert.ok(ops.some((o) => o[0] === 'drawImage' && o[5] === -64 && o[6] === -128 && o[7] === 128 && o[8] === 128));
  assert.ok(ops.some((o) => o[0] === 'fillRect'));

  assert.strictEqual(PetKit.Render2D.drawGroundShadow(ctx, 150, 300, 40, 160), true);
  const elOp = ops.find((o) => o[0] === 'ellipse');
  assert.ok(elOp && elOp[3] === 20, 'shadow radius should shrink to 50% at y=160 (maxHeight=320)');
});

check('keyMagenta strips pure magenta and leaves non-magenta pixels intact', () => {
  const px = new Uint8ClampedArray([
    255, 0, 255, 255,
    40, 180, 90, 255
  ]);
  PetKit.Runtime.keyMagenta(px);
  assert.strictEqual(px[3], 0);
  assert.strictEqual(px[0], 0);
  assert.strictEqual(px[7], 255);
  assert.strictEqual(px[5], 180);
});

check('resolveSheetFileName resolves explicit, default, fallback, and empty sheet maps', () => {
  const { resolveSheetFileName } = PetKit.Runtime;
  const profile = {
    defaultSheet: 'main',
    sheets: {
      main: { fileName: 'sheet-0-main.png' },
      combat: { fileName: 'sheet-1-combat.png' },
      legacy: { path: 'legacy-path.png' }
    }
  };
  assert.strictEqual(resolveSheetFileName(profile, 'combat'), 'sheet-1-combat.png');
  assert.strictEqual(resolveSheetFileName(profile, 'legacy'), 'legacy-path.png');
  assert.strictEqual(resolveSheetFileName(profile, ''), 'sheet-0-main.png');
  assert.strictEqual(resolveSheetFileName({ sprite: profile }, 'combat'), 'sheet-1-combat.png');
  assert.strictEqual(resolveSheetFileName({ sheets: { only: { fileName: 'only.png' } } }, 'missing'), 'only.png');
  assert.strictEqual(resolveSheetFileName({}, 'combat'), '');
  assert.strictEqual(resolveSheetFileName(null, 'combat'), '');
});

console.log(`All ${passed} pet-kit core checks passed.`);
