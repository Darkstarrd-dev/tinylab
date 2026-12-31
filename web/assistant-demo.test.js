// web/assistant-demo.test.js
// Zero-dependency Node behavioral test for the Assistant Demo page
// (web/static/assistant-demo.js, header nav F6). Loads the REAL script in a
// VM sandbox and drives the exposed __ademo test seam — proving:
//   1. SM alias resolution: events fall back through aliases to the default.
//   2. SM frame stepping honors fps and loops inside [start, end].
//   3. Physics: gravity pulls the entity to the stage floor (onGround),
//      jump rises and lands back, walk/Shift-slow/Ctrl-run speeds differ.
//   4. Colliders: landing on a body top, side blocking, head bump.
//   5. Right-click move target: walks to x and clears; manual keys cancel it.
// Also guards the page wiring: nav button, F6 preset, navigateTo case, and
// script tags in both index variants.
//
// Run:  node web/assistant-demo.test.js
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

let failures = 0;
function check(name, fn) {
  try { fn(); console.log('  ok  ' + name); }
  catch (err) { failures++; console.error('FAIL  ' + name + ': ' + (err && err.message)); }
}

const JS_PATH = path.join(__dirname, 'static/assistant-demo.js');
const src = fs.readFileSync(JS_PATH, 'utf8');

console.log('assistant demo page wiring:');

check('index.html has Demo nav button + script tag', () => {
  const html = fs.readFileSync(path.join(__dirname, 'static/index.html'), 'utf8');
  assert.ok(html.includes('data-page="demo"'), 'index.html missing data-page="demo" nav button');
  assert.ok(html.includes('<script src="/assistant-demo.js"></script>'), 'index.html missing assistant-demo.js script tag');
});

check('index-nopg.html has Demo nav button + script tag', () => {
  const html = fs.readFileSync(path.join(__dirname, 'static/index-nopg.html'), 'utf8');
  assert.ok(html.includes('data-page="demo"'), 'index-nopg.html missing data-page="demo" nav button');
  assert.ok(html.includes('<script src="/assistant-demo.js"></script>'), 'index-nopg.html missing assistant-demo.js script tag');
});

check('shortcuts.js binds F6 to global.goto-demo; app.js routes demo page', () => {
  const sc = fs.readFileSync(path.join(__dirname, 'static/shortcuts.js'), 'utf8');
  assert.ok(/'global\.goto-demo':\s*\{\s*key:\s*'F6'/.test(sc), 'shortcuts.js missing F6 goto-demo preset');
  const appRouter = fs.readFileSync(path.join(__dirname, 'static/app-router.js'), 'utf8');
  const appDemo = fs.readFileSync(path.join(__dirname, 'static/app-demo.js'), 'utf8');
  const appShortcuts = fs.readFileSync(path.join(__dirname, 'static/app-shortcuts.js'), 'utf8');
  // Shell toggle refactor (2026-08-29): demo renders via two panes, not a single return.
  assert.ok(appRouter.includes("case 'demo':") && appRouter.includes('renderDemoWithMenu(container)'), 'app-router.js missing demo route');
  assert.ok(appDemo.includes('renderAssistantDemo(container)') || appRouter.includes('renderAssistantDemo'), 'demo shell missing Assistant render');
  assert.ok(appDemo.includes('renderDemoGames(container)') || appRouter.includes('renderDemoGames'), 'demo shell missing Games render');
  assert.ok(appShortcuts.includes("matchEvent('global.goto-demo'") || appShortcuts.includes('global.goto-demo'), 'app-shortcuts.js missing F6 keydown binding');
  assert.ok(appRouter.includes('cleanupAssistantDemo'), 'app-router.js missing demo cleanup on navigate-away');
});

check('style.css places demo button at grid slot col3/row2 with active color', () => {
  const css = fs.readFileSync(path.join(__dirname, 'static/style.css'), 'utf8');
  assert.ok(css.includes('.nav-item[data-page="demo"]{grid-column:3;grid-row:2}'), 'missing demo grid slot');
  assert.ok(css.includes('--nav-demo-color'), 'missing demo nav color');
});

// --- VM sandbox: real script, no DOM (load-time code touches only window) ---
const ctx = vm.createContext({ window: {}, console });
vm.runInContext(src, ctx, { filename: 'assistant-demo.js' });
const demo = ctx.window.__ademo;

function resetEnt(x, y) {
  demo.setType('scroller', 'Platformer');
  demo.sm.reset();
  demo.applyLocomotion(null);
  demo.applyScale(1);
  const e = demo.ent;
  e.x = x; e.y = y; e.w = 48; e.h = 64;
  e.vx = 0; e.vy = 0; e.z = 0; e.vz = 0; e.jumpY = 0; e.jumpVy = 0;
  e.facing = 1; e.onGround = false; e.crouching = false; e.blocking = false;
  e.moveTarget = null; e.attackUntil = 0; e.dashUntil = 0; e.dashCooldownUntil = 0; e.shootCooldownUntil = 0;
  e.lastDir8.x = 0; e.lastDir8.y = 1;
  demo.keys.left = demo.keys.right = demo.keys.up = demo.keys.down = demo.keys.shift = demo.keys.ctrl = demo.keys.shoot = demo.keys.block = false;
  demo.aim.active = false;
  demo.clearBodies();
  demo.clearPools();
  demo.stage.w = 800; demo.stage.h = 450;
}
// advance the world in 16ms slices (step clamps to 50ms internally)
function run(seconds) {
  let t = 0;
  while (t < seconds) { demo.step(0.016); t += 0.016; }
}

console.log('assistant demo state machine:');

check('SM: default falls back to first registered when no idle alias configured', () => {
  demo.sm.reset();
  demo.sm.register('walk', { cols: 1, rows: 1, start: 0, end: 0, fps: 8, frameW: 32, frameH: 32 });
  assert.strictEqual(demo.sm.current(), 'walk', 'first registered should become current');
  demo.sm.setEvent('jump'); // no jump/leap configured -> default
  assert.strictEqual(demo.sm.current(), 'walk', 'unconfigured event must fall back to default');
});

check('SM: alias resolution picks first configured candidate', () => {
  demo.sm.reset();
  demo.sm.register('idle', { cols: 1, rows: 1, start: 0, end: 0, fps: 8, frameW: 32, frameH: 32 });
  demo.sm.register('run', { cols: 1, rows: 1, start: 0, end: 0, fps: 8, frameW: 32, frameH: 32 });
  demo.sm.setEvent('walk'); // walk aliases [walk, move, run] -> only run configured
  assert.strictEqual(demo.sm.current(), 'run', 'walk event should resolve to run action');
  demo.sm.setEvent('idle');
  assert.strictEqual(demo.sm.current(), 'idle');
});

check('SM: tick advances frames at fps and loops inside [start,end]', () => {
  demo.sm.reset();
  const img = { naturalWidth: 128, naturalHeight: 32 };
  demo.sm.register('idle', { img, cols: 4, rows: 1, start: 0, end: 3, fps: 10 });
  demo.sm.setEvent('idle');
  let fr = demo.sm.frame();
  assert.strictEqual(fr.sx, 0, 'frame 0 at sx=0');
  assert.strictEqual(fr.w, 32, 'frameW = sheet width / cols');
  demo.sm.tick(100); // 1000/10 = 100ms per frame -> frame 1
  fr = demo.sm.frame();
  assert.strictEqual(fr.sx, 32, 'frame 1 at sx=32 after 100ms');
  demo.sm.tick(300); // frames 2, 3, then loop to 0
  fr = demo.sm.frame();
  assert.strictEqual(fr.sx, 0, 'frames must loop back to start');
});

console.log('assistant demo physics:');

check('gravity: airborne entity falls to the stage floor and lands', () => {
  resetEnt(40, 100);
  run(1.0);
  const e = demo.ent;
  assert.strictEqual(e.y, 450 - 64, 'must rest on the floor');
  assert.strictEqual(e.vy, 0);
  assert.strictEqual(e.onGround, true);
});

check('jump: rises then lands back on the floor', () => {
  resetEnt(40, 450 - 64);
  demo.step(0.016); // settle -> onGround
  assert.strictEqual(demo.tryJump(), true, 'jump must fire while grounded');
  let minY = demo.ent.y;
  run(1.5);
  // track during a second pass for min height
  resetEnt(40, 450 - 64);
  demo.step(0.016);
  demo.tryJump();
  for (let i = 0; i < 100; i++) { demo.step(0.016); if (demo.ent.y < minY) minY = demo.ent.y; }
  assert.ok(minY < 450 - 64 - 80, 'jump should rise at least 80px, rose ' + (450 - 64 - minY));
  assert.strictEqual(demo.ent.y, 450 - 64, 'must land back on the floor');
  assert.strictEqual(demo.ent.onGround, true);
});

check('jump blocked while airborne', () => {
  resetEnt(40, 100); // in the air
  assert.strictEqual(demo.tryJump(), false, 'no double jump');
});

check('walk / Shift slow / Ctrl run speeds are distinct and ordered', () => {
  function distance(mod) {
    resetEnt(40, 450 - 64);
    demo.step(0.016);
    demo.keys.right = true;
    if (mod === 'shift') demo.keys.shift = true;
    if (mod === 'ctrl') demo.keys.ctrl = true;
    run(1.0);
    return demo.ent.x - 40;
  }
  const slow = distance('shift');
  const walk = distance(null);
  const fast = distance('ctrl');
  assert.ok(Math.abs(slow - 70) < 8, 'slow ~= 70px/s, got ' + slow);
  assert.ok(Math.abs(walk - 160) < 8, 'walk ~= 160px/s, got ' + walk);
  assert.ok(Math.abs(fast - 340) < 8, 'run ~= 340px/s, got ' + fast);
  assert.ok(slow < walk && walk < fast, 'speeds must be ordered slow < walk < run');
});

check('walls clamp horizontal movement', () => {
  resetEnt(40, 450 - 64);
  demo.step(0.016);
  demo.keys.left = true;
  run(1.0);
  assert.strictEqual(demo.ent.x, 0, 'left wall clamps at x=0');
});

check('collider: falling entity lands on body top', () => {
  resetEnt(40, 100);
  demo.addBody({ x: 0, y: 300, w: 800, h: 20 });
  run(1.0);
  const e = demo.ent;
  assert.strictEqual(e.y, 300 - 64, 'must rest on the body top');
  assert.strictEqual(e.onGround, true);
});

check('collider: side blocks horizontal walk', () => {
  resetEnt(40, 450 - 64);
  demo.step(0.016);
  demo.addBody({ x: 200, y: 300, w: 20, h: 150 }); // wall from floor up
  demo.keys.right = true;
  run(1.5);
  const e = demo.ent;
  assert.ok(e.x <= 200 - 48 + 0.5, 'must not penetrate the wall, x=' + e.x);
  assert.ok(e.x >= 200 - 48 - 1, 'should be pushed against the wall, x=' + e.x);
});

check('collider: head bump stops upward motion', () => {
  resetEnt(40, 450 - 64);
  demo.step(0.016);
  demo.addBody({ x: 0, y: 250, w: 800, h: 20 }); // ceiling slab, bottom at 270
  demo.tryJump();
  let minY = 1e9;
  for (let i = 0; i < 100; i++) { demo.step(0.016); if (demo.ent.y < minY) minY = demo.ent.y; }
  assert.ok(minY >= 269.5, 'head must not pass the slab bottom (270), minY=' + minY);
  assert.strictEqual(demo.ent.onGround, true, 'must land back');
});

console.log('assistant demo move target (right-click):');

check('move target: walks to x and clears on arrival', () => {
  resetEnt(100, 450 - 64);
  demo.step(0.016);
  demo.ent.moveTarget = { x: 300, y: null };
  run(2.0);
  const e = demo.ent;
  assert.strictEqual(e.x, 300, 'must arrive exactly at the target');
  assert.strictEqual(e.moveTarget, null, 'target must clear after arrival');
  assert.strictEqual(Math.round(e.vx), 0, 'stops after arrival');
});

check('move target: manual arrow key cancels it', () => {
  resetEnt(100, 450 - 64);
  demo.step(0.016);
  demo.ent.moveTarget = { x: 300, y: null };
  demo.step(0.016);
  demo.keys.right = true;
  demo.step(0.016);
  assert.strictEqual(demo.ent.moveTarget, null, 'manual input must cancel the target');
});

check('move target: direction left sets facing', () => {
  resetEnt(400, 450 - 64);
  demo.step(0.016);
  demo.ent.moveTarget = { x: 100, y: null };
  demo.step(0.016);
  assert.strictEqual(demo.ent.facing, -1, 'walking left must face left');
});

console.log('assistant demo motion events:');

check('motionEvent maps movement state to animation events', () => {
  resetEnt(40, 450 - 64);
  demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'idle');
  demo.keys.right = true;
  demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'move_right');
  demo.keys.ctrl = true;
  demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'run');
  demo.keys.ctrl = false; demo.keys.right = false;
  demo.tryJump();
  demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'jump');
});

console.log('assistant demo topdown (Survivor):');

function resetTopdown(x, y, sub) {
  demo.setType('topdown', sub || 'Survivor');
  demo.sm.reset();
  demo.applyLocomotion(null);
  demo.applyScale(1);
  const e = demo.ent;
  e.x = x; e.y = y; e.w = 48; e.h = 64;
  e.vx = 0; e.vy = 0; e.facing = 1; e.crouching = false; e.blocking = false;
  e.attackUntil = 0; e.dashUntil = 0; e.dashCooldownUntil = 0; e.shootCooldownUntil = 0;
  e.moveTarget = null;
  e.lastDir8.x = 0; e.lastDir8.y = 1;
  demo.keys.left = demo.keys.right = demo.keys.up = demo.keys.down = demo.keys.shift = demo.keys.ctrl = demo.keys.shoot = demo.keys.block = false;
  demo.aim.active = false;
  demo.clearBodies();
  demo.clearPools();
  demo.stage.w = 800; demo.stage.h = 450;
}

check('topdown: no gravity — idle entity floats, up key moves up', () => {
  resetTopdown(100, 200);
  run(1.0);
  assert.strictEqual(demo.ent.y, 200, 'no gravity: y must not change while idle');
  assert.strictEqual(demo.ent.onGround, true, 'topdown reports grounded for HUD/jump consistency');
  demo.keys.up = true;
  run(0.5);
  const moved = 200 - demo.ent.y;
  assert.ok(Math.abs(moved - 160 * 0.5) < 2, 'up key walks up at walk speed, got ' + moved);
});

check('topdown: diagonal movement is normalized to walk speed', () => {
  resetTopdown(100, 200);
  demo.keys.right = true; demo.keys.down = true;
  run(1.0);
  const dx = demo.ent.x - 100, dy = demo.ent.y - 200;
  const expect = 160 * Math.SQRT1_2;
  assert.ok(Math.abs(dx - expect) < 2 && Math.abs(dy - expect) < 2,
    'diagonal axes must each move walk/sqrt(2), got dx=' + dx + ' dy=' + dy);
});

check('topdown: mouse aim drives facing, movement is the fallback', () => {
  resetTopdown(100, 200);
  demo.aim.active = true; demo.aim.x = 10; // left of the entity center
  run(0.05);
  assert.strictEqual(demo.ent.facing, -1, 'aim left of the sprite must face left');
  demo.aim.x = 700;
  run(0.05);
  assert.strictEqual(demo.ent.facing, 1, 'aim right of the sprite must face right');
  demo.aim.active = false;
  demo.keys.left = true;
  run(0.05);
  assert.strictEqual(demo.ent.facing, -1, 'without aim, movement direction drives facing');
});

check('topdown: attack holds the attack event then falls back to idle', () => {
  resetTopdown(100, 200);
  assert.strictEqual(demo.attack(), true, 'attack must fire in topdown');
  assert.strictEqual(demo.motionEvent(), 'attack', 'attack window must surface the attack event');
  demo.ent.attackUntil = 0; // expire
  assert.strictEqual(demo.motionEvent(), 'idle', 'expired attack falls back to idle');
  demo.setType('scroller', 'Platformer');
  assert.strictEqual(demo.attack(), true, 'Platformer also supports attack');
  assert.strictEqual(demo.motionEvent(), 'atk-hp', 'Platformer standing attack emits atk-hp');
  demo.setType('isometric', 'Tactic');
  assert.strictEqual(demo.attack(), false, 'attack is disabled in isometric tactic');
});

check('topdown: collider blocks horizontal walk', () => {
  resetTopdown(100, 300);
  demo.addBody({ x: 200, y: 200, w: 20, h: 200 });
  demo.keys.right = true;
  run(2.0);
  assert.ok(demo.ent.x + demo.ent.w <= 200 + 0.5, 'body side must stop the entity, got x=' + demo.ent.x);
  assert.strictEqual(demo.ent.y, 300, 'blocked on X must not push on Y');
});

check('topdown: jump is disabled (scroller-only)', () => {
  resetTopdown(100, 200);
  demo.step(0.016);
  assert.strictEqual(demo.tryJump(), false, 'tryJump must refuse outside scroller');
  assert.strictEqual(demo.ent.vy, 0);
});

console.log('assistant demo types & scale:');

check('setType: level-1 switch resets subtype and respawns centered (topdown)', () => {
  assert.deepStrictEqual(Array.from(Object.keys(demo.types)), ['scroller', 'topdown', 'isometric']);
  assert.deepStrictEqual(Array.from(demo.types.scroller), ['Platformer', 'RunAndGun', 'BeatEmUp', 'SideSTG']);
  assert.deepStrictEqual(Array.from(demo.types.topdown), ['ARPG', 'VertSTG', 'Survivor']);
  assert.deepStrictEqual(Array.from(demo.types.isometric), ['Tactic']);

  demo.setType('topdown');
  assert.strictEqual(demo.persist.type2, 'ARPG');
  const e = demo.ent;
  assert.ok(Math.abs(e.x - (800 - e.w) / 2) < 1 && Math.abs(e.y - (450 - e.h) / 2) < 1,
    'topdown spawn must center the entity');
  demo.setType('isometric');
  assert.strictEqual(demo.persist.type2, 'Tactic');
  demo.setType('scroller');
  assert.strictEqual(demo.persist.type2, 'Platformer');
  const e2 = demo.ent;
  assert.strictEqual(e2.x, 40, 'scroller spawn returns to the left');
  assert.ok(Math.abs(e2.y - (450 - e2.h)) < 1, 'scroller spawn rests on the floor');
});

check('scale: applyScale clamps into 0.01-1.00 and resizes the entity', () => {
  demo.setType('scroller');
  demo.applyScale(5);
  assert.strictEqual(demo.persist.scale, 1, 'scale must clamp to the 1.00 slider max');
  demo.applyScale(0.001);
  assert.strictEqual(demo.persist.scale, 0.01, 'scale must clamp to the 0.01 slider min');
  demo.applyScale(0.5);
  const ref = demo.frameRef();
  assert.ok(Math.abs(demo.ent.w - ref.w * 0.5) < 0.001 && Math.abs(demo.ent.h - ref.h * 0.5) < 0.001,
    'entity box must follow frame size x scale (ScaleTo semantics)');
  demo.applyScale(1); // restore for any later checks
});

check('wiring: i18n defines demo-type / ScaleTo / Desktop Pet guidance keys in en+cn', () => {
  const i18n = fs.readFileSync(path.join(__dirname, 'static/i18n.js'), 'utf8');
  ['demoTypeTopdown', 'demoTypeIsometric',
   'demoSubPlatformer', 'demoSubRunAndGun', 'demoSubBeatEmUp', 'demoSubSideSTG',
   'demoSubARPG', 'demoSubVertSTG', 'demoSubSurvivor', 'demoSubTactic',
   'demoHint', 'demoHintRunAndGun', 'demoHintBeatEmUp', 'demoHintSideSTG',
   'demoHintARPG', 'demoHintVertSTG', 'demoHintTopdown', 'demoHintTactic',
   'demoScaleToW', 'demoScaleToH',
   'demoBgMode', 'demoBgFitWidth', 'demoBgFitHeight', 'demoBgPixel',
   'demoNoActions', 'petChatAdvDisabledTip', 'assistantAdvTitle'
  ].forEach(k => {
    const hits = i18n.split(k + ':').length - 1;
    assert.ok(hits >= 2, k + ' must exist in both en and cn (found ' + hits + ')');
  });
});

check('topdown: right-click move target walks to the 2D point and clears', () => {
  resetTopdown(100, 300);
  demo.ent.moveTarget = { x: 400, y: 100 };
  run(4.0);
  const e = demo.ent;
  assert.ok(Math.abs(e.x - 400) < 2 && Math.abs(e.y - 100) < 2,
    'must arrive at the clicked point, got x=' + e.x + ' y=' + e.y);
  assert.strictEqual(e.moveTarget, null, 'target must clear after arrival');
  assert.ok(Math.abs(e.vx) < 1 && Math.abs(e.vy) < 1, 'stops after arrival');
});

check('topdown: manual keys cancel the move target', () => {
  resetTopdown(100, 300);
  demo.ent.moveTarget = { x: 400, y: 100 };
  demo.step(0.016);
  demo.keys.down = true;
  demo.step(0.016);
  assert.strictEqual(demo.ent.moveTarget, null, 'manual input must cancel the target');
});

console.log('assistant demo directional events:');

check('topdown: movement direction maps to directional events', () => {
  resetTopdown(400, 200);
  const cases = [
    { keys: { up: true, left: true }, ev: 'move_up_left' },
    { keys: { down: true, left: true }, ev: 'move_down_left' },
    { keys: { up: true }, ev: 'move_up' },
    { keys: { down: true }, ev: 'move_down' },
    { keys: { left: true }, ev: 'move_left' },
    { keys: { right: true }, ev: 'move_right' }
  ];
  for (const c of cases) {
    resetTopdown(400, 200);
    Object.assign(demo.keys, c.keys);
    demo.step(0.016);
    assert.strictEqual(demo.motionEvent(), c.ev, 'expected ' + c.ev + ' for ' + JSON.stringify(c.keys));
  }
  resetTopdown(400, 200);
  demo.keys.right = true; demo.keys.ctrl = true;
  demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'run', 'ctrl still maps to run');
});

check('scroller: left movement maps to left-variant events', () => {
  demo.setType('scroller');
  resetEnt(400, 450 - 64);
  demo.keys.left = true;
  demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'move_left', 'walking left must emit move_left');
  demo.keys.ctrl = true;
  demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'run_left', 'running left must emit run_left');
  demo.keys.ctrl = false; demo.keys.left = false;
  demo.keys.right = true;
  demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'move_right', 'walking right must emit move_right');
});

check('SM: left-variant states are flagged so the renderer skips mirroring', () => {
  demo.sm.reset();
  demo.sm.register('walk_left', { cols: 1, rows: 1, start: 0, end: 0, fps: 8, frameW: 32, frameH: 32 });
  demo.sm.register('idle', { cols: 1, rows: 1, start: 0, end: 0, fps: 8, frameW: 32, frameH: 32 });
  demo.sm.setEvent('walk_left');
  assert.strictEqual(demo.sm.currentIsLeftVariant(), true, 'walk_left must be a left variant');
  demo.sm.setEvent('idle');
  assert.strictEqual(demo.sm.currentIsLeftVariant(), false, 'idle is not a left variant');
});

console.log('assistant demo Desktop Pet asset extraction:');

check('extractPetSprites: supports builtin bundle (backend url/sprite fields), single-image, and multi-sheet .codex-pet bundle', () => {
  // Contract check: internal/pet/types.go serializes BuiltinPet.URL as json:"url".
  const petTypesGo = fs.readFileSync(path.join(__dirname, '../internal/pet/types.go'), 'utf8');
  assert.ok(/URL\s+string\s+`json:"url"`/.test(petTypesGo), 'internal/pet/types.go must serialize BuiltinPet.URL as json:"url"');

  const builtinSnap = {
    config: { petId: 'builtin-neko-ojousama', customPets: [] },
    builtinPets: [{
      id: 'builtin-neko-ojousama',
      url: '/api/pet/assets/builtin-neko-ojousama/spritesheet.webp',
      mimeType: 'image/webp',
      kind: 'bundle',
      fileName: 'spritesheet.webp',
      sprite: {
        frameWidth: 192, frameHeight: 208, columns: 8, rows: 9, sheetWidth: 1536, sheetHeight: 1872, fps: 8,
        defaultAnimation: 'idle', defaultSheet: 'base',
        sheets: {
          base: { fileName: 'spritesheet.webp', columns: 8, rows: 9, fps: 8 },
          locomotion: { fileName: 'sheet-2-locomotion.webp', columns: 8, rows: 16, fps: 8 }
        },
        animations: {
          idle: { sheet: 'base', row: 0, col: 0, frames: 6 },
          crouch: { sheet: 'locomotion', row: 0, col: 0, frames: 4 }
        }
      }
    }]
  };
  const bOut = demo.extractPetSprites(builtinSnap);
  assert.strictEqual(bOut.length, 2);
  assert.strictEqual(bOut[0].name, 'idle');
  assert.strictEqual(bOut[0].src, '/api/pet/assets/builtin-neko-ojousama/spritesheet.webp');
  assert.strictEqual(bOut[1].src, '/api/pet/assets/builtin-neko-ojousama/sheet-2-locomotion.webp');

  const imgSnap = {
    config: {
      petId: 'p1',
      customPets: [{ id: 'p1', kind: 'image', fileName: 'hero.png' }]
    },
    builtinPets: []
  };
  const iOut = demo.extractPetSprites(imgSnap);
  assert.strictEqual(iOut.length, 1);
  assert.strictEqual(iOut[0].src, '/api/pet/assets/p1/hero.png');

  const bundleSnap = {
    config: {
      petId: 'b1',
      customPets: [{
        id: 'b1',
        kind: 'bundle',
        fileName: 'main.webp',
        sprite: {
          columns: 8, rows: 9, fps: 8, defaultSheet: 'main',
          sheets: {
            main: { fileName: 'main.webp', columns: 8, rows: 9, fps: 8 },
            extra: { fileName: 'extra.png', columns: 4, rows: 2, fps: 12 }
          },
          animations: {
            idle: { row: 0, col: 0, frames: 4 },
            'running-left': { sheet: 'extra', row: 1, col: 1, frames: 3, fps: 10 },
            jumping: { row: 2, col: 0, frames: 5 }
          }
        }
      }]
    },
    builtinPets: []
  };
  const mOut = demo.extractPetSprites(bundleSnap);
  assert.strictEqual(mOut.length, 3);
  const runLeft = mOut.find(x => x.name === 'running-left');
  assert.ok(runLeft, 'running-left animation extracted');
  assert.strictEqual(runLeft.src, '/api/pet/assets/b1/extra.png');
  assert.strictEqual(runLeft.cols, 4);
  assert.strictEqual(runLeft.rows, 2);
  assert.strictEqual(runLeft.start, 5);
  assert.strictEqual(runLeft.end, 7);
  assert.strictEqual(runLeft.fps, 10);

  // Verify Codex Pet animation names resolve via EVENT_ALIASES and left-variant flag
  demo.sm.reset();
  demo.sm.register('idle', { cols: 8, rows: 9, start: 0, end: 3, fps: 8, frameW: 192, frameH: 208 });
  demo.sm.register('running-left', { cols: 4, rows: 2, start: 5, end: 7, fps: 10, frameW: 192, frameH: 208 });
  demo.sm.register('jumping', { cols: 8, rows: 9, start: 16, end: 20, fps: 8, frameW: 192, frameH: 208 });
  demo.sm.setEvent('move_left');
  assert.strictEqual(demo.sm.current(), 'running-left');
  assert.strictEqual(demo.sm.currentIsLeftVariant(), true, 'running-left must be treated as left variant');
  demo.sm.setEvent('jump');
  assert.strictEqual(demo.sm.current(), 'jumping');
});

check('extractPetSprites & SM.register clamp out-of-bounds/cross-row/non-numeric animation coords without NaN', () => {
  const badSnap = {
    config: {
      petId: 'bad1',
      customPets: [{
        id: 'bad1',
        kind: 'bundle',
        fileName: 'sheet.png',
        sprite: {
          columns: 4, rows: 2, fps: 8,
          animations: {
            overflowRow: { row: 99, col: 1, frames: 2 },
            crossRow: { row: 0, col: 2, frames: 10 },
            nonNumeric: { row: 'bad', col: 'nope', frames: -5, fps: 'bad' }
          }
        }
      }]
    },
    builtinPets: []
  };
  const out = demo.extractPetSprites(badSnap);
  const ov = out.find(x => x.name === 'overflowRow');
  assert.strictEqual(ov.start, 5, 'row=99 clamped to rows-1=1 -> 1*4+1=5');
  assert.strictEqual(ov.end, 6, 'frames=2 -> end=6');

  const cr = out.find(x => x.name === 'crossRow');
  assert.strictEqual(cr.start, 2, 'row=0,col=2 -> start=2');
  assert.strictEqual(cr.end, 3, 'frames=10 clamped to single row end (cols-col=2 -> end=3)');

  const nn = out.find(x => x.name === 'nonNumeric');
  assert.strictEqual(nn.start, 0);
  assert.strictEqual(nn.end, 0);
  assert.strictEqual(nn.fps, 8);

  // Direct SM.register out-of-bounds start must never yield end < start or NaN frame coords.
  demo.sm.reset();
  const img = { naturalWidth: 128, naturalHeight: 64 };
  demo.sm.register('idle', { img, cols: 4, rows: 2, start: 99, end: 120, fps: 10 });
  demo.sm.setEvent('idle');
  demo.sm.tick(250);
  const fr = demo.sm.frame();
  assert.ok(fr && Number.isFinite(fr.sx) && Number.isFinite(fr.sy), 'frame coords must be finite, got ' + JSON.stringify(fr));
  assert.strictEqual(fr.sx, 96, 'clamped to last cell col=3 -> sx=96');
  assert.strictEqual(fr.sy, 32, 'clamped to last cell row=1 -> sy=32');
});

console.log('assistant demo background modes:');

check('bgScale: fit-width / fit-height / pixel map to the right scale', () => {
  assert.strictEqual(demo.bgScale('fit-width', 200, 100, 800, 450), 4, 'fit-width = W/iw');
  assert.strictEqual(demo.bgScale('fit-height', 200, 100, 800, 450), 4.5, 'fit-height = H/ih');
  assert.strictEqual(demo.bgScale('pixel', 200, 100, 800, 450), 1, 'pixel = 1:1');
  assert.strictEqual(demo.bgScale('bogus', 200, 100, 800, 450), 4, 'unknown mode falls back to fit-width');
});

console.log('assistant demo Phase 4 (7+1 modes, locomotion, mirror, pools, iso):');

check('aliases & mirror: hyphen/underscore bidirectional + left-native never double-flips + locomotion fallback', () => {
  demo.setType('topdown', 'ARPG');
  demo.applyLocomotion({
    facingPolicies: { 'arpg-8dir': '8dir' },
    symmetricMirror: { horizontalMirrorRightToLeft: true, leftNativeAnimations: ['running-left', 'custom-flip-guard'] },
    projectileStyle: { color: '#ec4899', accentColor: '#fbcfe8', shape: 'rose-orb' }
  });
  assert.strictEqual(demo.locomotion().projectileStyle.color, '#ec4899');
  demo.sm.reset();
  demo.sm.register('walk-up', { cols: 1, rows: 1, start: 0, end: 0, fps: 8, frameW: 192, frameH: 208 });
  demo.sm.register('walk-up-right', { cols: 1, rows: 1, start: 0, end: 0, fps: 8, frameW: 192, frameH: 208 });
  demo.sm.register('stg-side-idle', { cols: 1, rows: 1, start: 0, end: 0, fps: 8, frameW: 192, frameH: 208 });
  demo.sm.register('running-left', { cols: 1, rows: 1, start: 0, end: 0, fps: 8, frameW: 192, frameH: 208 });
  demo.sm.register('custom-flip-guard', { cols: 1, rows: 1, start: 0, end: 0, fps: 8, frameW: 192, frameH: 208 });
  demo.sm.register('atk-hp', { cols: 1, rows: 1, start: 0, end: 0, fps: 12, frameW: 256, frameH: 256 });

  // 在被 __proto__ 用例重置 locomotion 前，先验证 leftNativeAnimations 中的非 -left 后缀动作不触发镜像
  demo.ent.facing = -1;
  demo.sm.setEvent('custom-flip-guard');
  assert.strictEqual(demo.isMirroring(), false, 'custom-flip-guard in leftNativeAnimations must NOT mirror');
  demo.ent.facing = 1;

  // 防止原型污染
  demo.applyLocomotion({ facingPolicies: JSON.parse('{"__proto__":{"polluted":true}}') });
  assert.strictEqual(({}).polluted, undefined, 'must ignore __proto__ keys');

  demo.sm.setEvent('walk_up');
  assert.strictEqual(demo.sm.current(), 'walk-up', 'underscore walk_up resolves to hyphen walk-up');
  demo.sm.setEvent('walk-up-right');
  assert.strictEqual(demo.sm.current(), 'walk-up-right');
  demo.sm.setEvent('stg-side-idle');
  assert.strictEqual(demo.sm.current(), 'stg-side-idle');

  // 双向反向匹配：注册下划线 walk_down，用连字符 walk-down 查询
  demo.sm.register('walk_down', { cols: 1, rows: 1, start: 0, end: 0, fps: 8, frameW: 192, frameH: 208 });
  demo.sm.setEvent('walk-down');
  assert.strictEqual(demo.sm.current(), 'walk_down', 'hyphen walk-down resolves to underscore walk_down');

  // 自动水平镜像：facing=-1 时右向动作镜像，原生左向绝不二次翻转
  demo.ent.facing = -1;
  demo.sm.setEvent('walk-up-right');
  assert.strictEqual(demo.isMirroring(), true, 'walk-up-right facing=-1 must mirror');
  demo.sm.setEvent('atk-hp');
  assert.strictEqual(demo.isMirroring(), true, 'atk-hp facing=-1 must mirror');
  demo.sm.setEvent('running-left');
  assert.strictEqual(demo.isMirroring(), false, 'running-left must NOT double-mirror');
  demo.ent.facing = 1;
  demo.sm.setEvent('walk-up-right');
  assert.strictEqual(demo.isMirroring(), false, 'facing=+1 must never mirror');
});

check('multi-sheet anchor: switching 192x208 idle to 256x256 atk-hp preserves entity box and foot Y', () => {
  demo.setType('scroller', 'Platformer');
  demo.sm.reset();
  demo.applyScale(0.5);
  demo.sm.register('idle', { cols: 1, rows: 1, start: 0, end: 0, fps: 8, frameW: 192, frameH: 208 });
  demo.sm.register('atk-hp', { cols: 1, rows: 1, start: 0, end: 0, fps: 12, frameW: 256, frameH: 256 });
  demo.spawn();
  const baseW = demo.ent.w;
  const baseH = demo.ent.h;
  const baseBottom = demo.ent.y + demo.ent.h;
  assert.strictEqual(demo.frameRef().w, 192);
  assert.strictEqual(demo.frameRef().h, 208);

  demo.sm.setEvent('atk-hp');
  assert.strictEqual(demo.sm.current(), 'atk-hp');
  assert.strictEqual(demo.ent.w, baseW, 'wide sheet must not bloat entity collider width');
  assert.strictEqual(demo.ent.h, baseH, 'wide sheet must not bloat entity collider height');
  assert.strictEqual(demo.ent.y + demo.ent.h, baseBottom, 'foot Y must remain anchored');
  demo.applyScale(1);
});

check('Platformer: crouch shrinks box keeping foot Y, blocks stand-up under ceiling, ignores air down', () => {
  resetEnt(100, 450 - 64);
  demo.step(0.016); // land on floor
  const standH = demo.ent.h;
  const footY = demo.ent.y + demo.ent.h;

  // 空中按 down 只加速下落，不进入下蹲
  demo.ent.y = 100; demo.ent.onGround = false; demo.ent.vy = 0;
  demo.keys.down = true;
  demo.step(0.016);
  assert.strictEqual(demo.crouching(), false, 'holding down in mid-air must not crouch');
  assert.ok(demo.ent.vy > 0, 'fast-fall applies downward velocity');

  // 落地进入下蹲
  run(1.0);
  assert.strictEqual(demo.ent.onGround, true);
  assert.strictEqual(demo.crouching(), true, 'holding down on ground enters crouch');
  assert.ok(demo.ent.h < standH * 0.72, 'crouch collider height shrinks ~35%, got ' + demo.ent.h + ' vs ' + standH);
  assert.strictEqual(demo.ent.y + demo.ent.h, footY, 'foot Y stays grounded while crouching');
  assert.strictEqual(demo.motionEvent(), 'crouch');

  // 蹲走慢速
  demo.keys.right = true;
  demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'crouch-walk');
  assert.ok(Math.abs(demo.ent.vx - 70) < 1, 'crouch-walk speed capped to slow speed');
  demo.keys.right = false;

  // 头顶放碰撞体：松开 down 时仍保持下蹲，不穿顶
  const lowCeilY = demo.ent.y - 8;
  demo.addBody({ x: 0, y: lowCeilY - 16, w: 800, h: 16 });
  demo.keys.down = false;
  demo.step(0.016);
  assert.strictEqual(demo.crouching(), true, 'ceiling blocks stand-up');

  // 移除碰撞体后恢复站立
  demo.clearBodies();
  demo.step(0.016);
  assert.strictEqual(demo.crouching(), false, 'stands up once ceiling cleared');
  assert.strictEqual(demo.ent.h, standH);
  assert.strictEqual(demo.ent.y + demo.ent.h, footY);

  // 蹲走离开平台边缘进入空中时（即使仍按住 down）自动退出下蹲并切换 fall
  demo.addBody({ x: 80, y: 200, w: 60, h: 20 });
  demo.ent.x = 90; demo.ent.y = 200 - standH; demo.ent.onGround = true; demo.ent.vy = 0;
  demo.keys.down = true;
  demo.step(0.016);
  assert.strictEqual(demo.crouching(), true, 'crouches on platform top');
  demo.keys.right = true;
  run(0.85); // 蹲走走出平台右边缘并处于下落空中
  assert.strictEqual(demo.ent.onGround, false, 'walked off platform edge');
  assert.strictEqual(demo.crouching(), false, 'exits crouch when walking off platform ledge');
  assert.strictEqual(demo.motionEvent(), 'fall', 'airborne after ledge emits fall');
  demo.keys.right = false; demo.keys.down = false;
});

check('RunAndGun: 5 aim modes emit right events & projectile vectors; collider destroys shot + pool cap', () => {
  demo.setType('scroller', 'RunAndGun');
  demo.sm.reset();
  demo.clearBodies();
  demo.clearPools();
  demo.ent.x = 120; demo.ent.y = 450 - 64; demo.ent.w = 48; demo.ent.h = 64; demo.ent.onGround = true; demo.ent.facing = 1;
  demo.keys.left = demo.keys.right = demo.keys.up = demo.keys.down = demo.keys.shoot = false;

  // 1) 水平瞄准射击
  demo.shoot(true);
  assert.strictEqual(demo.motionEvent(), 'aim-right');
  assert.ok(demo.projectiles[0].vx > 0 && Math.abs(demo.projectiles[0].vy) < 1);
  demo.clearPools();

  // 2) 正上瞄准
  demo.keys.up = true;
  demo.shoot(true);
  assert.strictEqual(demo.motionEvent(), 'aim-up');
  assert.ok(Math.abs(demo.projectiles[0].vx) < 1 && demo.projectiles[0].vy < 0);
  demo.clearPools();

  // 3) 斜上瞄准
  demo.keys.right = true;
  demo.shoot(true);
  assert.strictEqual(demo.motionEvent(), 'aim-diag-up');
  assert.ok(demo.projectiles[0].vx > 0 && demo.projectiles[0].vy < 0);
  demo.keys.up = false; demo.keys.right = false;
  demo.clearPools();

  // 4) 空中斜下瞄准
  demo.ent.onGround = false; demo.ent.y = 200;
  demo.keys.down = true; demo.keys.right = true;
  demo.shoot(true);
  assert.strictEqual(demo.motionEvent(), 'aim-diag-down');
  assert.ok(demo.projectiles[0].vx > 0 && demo.projectiles[0].vy > 0);
  demo.keys.down = false; demo.keys.right = false;
  demo.clearPools();

  // 5) 地面蹲平射
  demo.ent.y = 450 - 64; demo.ent.onGround = true;
  demo.keys.down = true;
  demo.step(0.016);
  assert.strictEqual(demo.crouching(), true);
  demo.shoot(true);
  assert.strictEqual(demo.motionEvent(), 'crouch-shoot');
  assert.ok(demo.projectiles[0].vx > 0 && Math.abs(demo.projectiles[0].vy) < 1);

  // 碰墙销毁并产生火花
  demo.addBody({ x: demo.projectiles[0].x + 25, y: 0, w: 40, h: 450 });
  run(0.3);
  assert.strictEqual(demo.projectiles.length, 0, 'projectile must be destroyed on collider impact');
  assert.ok(demo.sparks.length > 0, 'impact spawns rose sparks');

  // 池上限与切换清理（且 RunAndGun 不误开启冲刺）
  assert.strictEqual(demo.dash(1, 0), false, 'RunAndGun does not enable dash');
  for (let i = 0; i < 80; i++) demo.shoot(true);
  assert.ok(demo.projectiles.length <= 48, 'projectile pool must be capped at 48');
  demo.setType('scroller', 'Platformer');
  assert.strictEqual(demo.projectiles.length, 0, 'setType clears projectiles');
  assert.strictEqual(demo.sparks.length, 0, 'setType clears sparks');
});

check('BeatEmUp: lock-lr-on-z strictly locks facing on pure Z move, Y jump lands on same Z plane', () => {
  demo.setType('scroller', 'BeatEmUp');
  demo.clearBodies();
  demo.keys.left = demo.keys.right = demo.keys.up = demo.keys.down = false;
  const startZ = demo.ent.z;

  // 向右建立 facing=+1
  demo.keys.right = true; demo.step(0.032); demo.keys.right = false;
  assert.strictEqual(demo.ent.facing, 1);

  // 纯上下移动严格锁定 facing=+1
  const zBeforeUp = demo.ent.z;
  demo.keys.up = true; run(0.2); demo.keys.up = false;
  assert.ok(demo.ent.z < zBeforeUp, 'Z moves up');
  assert.strictEqual(demo.ent.facing, 1, 'pure Z up must keep facing=+1');
  demo.keys.down = true; run(0.2); demo.keys.down = false;
  assert.strictEqual(demo.ent.facing, 1, 'pure Z down must keep facing=+1');

  // 向左建立 facing=-1 后纯上下仍严格锁定 facing=-1
  demo.keys.left = true; demo.step(0.032); demo.keys.left = false;
  assert.strictEqual(demo.ent.facing, -1);
  demo.keys.up = true; run(0.15); demo.keys.up = false;
  assert.strictEqual(demo.ent.facing, -1, 'pure Z up must keep facing=-1');
  demo.keys.down = true; run(0.15); demo.keys.down = false;
  assert.strictEqual(demo.ent.facing, -1, 'pure Z down must keep facing=-1');

  // Y 轴跳跃离地后精确落回当前 Z 平面
  const jumpZ = demo.ent.z;
  assert.strictEqual(demo.tryJump(), true);
  let maxJumpY = 0;
  for (let i = 0; i < 80; i++) {
    demo.step(0.016);
    if (demo.ent.jumpY > maxJumpY) maxJumpY = demo.ent.jumpY;
  }
  assert.ok(maxJumpY > 80, 'jumpY must rise above 80px, got ' + maxJumpY);
  assert.strictEqual(demo.ent.jumpY, 0, 'lands back on ground');
  assert.strictEqual(demo.ent.z, jumpZ, 'Z plane unchanged after jump');
  assert.ok(startZ > 0);
});

check('SideSTG: lock-right never flips/mirrors on backward move, climbs/dives & shoots right', () => {
  demo.setType('scroller', 'SideSTG');
  demo.sm.reset();
  demo.sm.register('stg-side-idle', { cols: 1, rows: 1, start: 0, end: 0, fps: 8, frameW: 192, frameH: 208 });
  demo.sm.register('stg-side-up', { cols: 1, rows: 1, start: 0, end: 0, fps: 8, frameW: 192, frameH: 208 });
  demo.sm.register('stg-side-down', { cols: 1, rows: 1, start: 0, end: 0, fps: 8, frameW: 192, frameH: 208 });
  const x0 = demo.ent.x;
  demo.keys.left = true;
  run(0.2);
  assert.ok(demo.ent.x < x0, 'moves left backward');
  assert.strictEqual(demo.ent.facing, 1, 'SideSTG facing locked right');
  assert.strictEqual(demo.isMirroring(), false, 'SideSTG never mirrors');
  demo.keys.left = false;

  demo.keys.up = true; demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'stg-side-up');
  demo.keys.up = false; demo.keys.down = true; demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'stg-side-down');
  demo.keys.down = false; demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'stg-side-idle');

  demo.shoot(true);
  assert.ok(demo.projectiles.length >= 1);
  demo.projectiles.forEach(p => assert.ok(p.vx > 0, 'SideSTG shots must travel right, got vx=' + p.vx));
});

check('ARPG: 8-dir normalized move ignores mouse aim, holds last facing on stop (idle-up or freeze walk-up frame 0)', () => {
  resetTopdown(400, 220, 'ARPG');
  demo.sm.register('idle', { cols: 1, rows: 1, start: 0, end: 0, fps: 8, frameW: 192, frameH: 208 });
  demo.sm.register('walk-up', { img: { naturalWidth: 768, naturalHeight: 208 }, cols: 4, rows: 1, start: 0, end: 3, fps: 8 });
  demo.sm.register('atk-up', { cols: 1, rows: 1, start: 0, end: 0, fps: 10, frameW: 192, frameH: 208 });
  demo.sm.register('atk-down', { cols: 1, rows: 1, start: 0, end: 0, fps: 10, frameW: 192, frameH: 208 });
  demo.sm.register('atk-hp', { cols: 1, rows: 1, start: 0, end: 0, fps: 12, frameW: 256, frameH: 256 });

  // 鼠标在左侧也不覆盖 ARPG 朝向
  demo.aim.active = true; demo.aim.x = 10;
  demo.keys.right = true; demo.keys.down = true;
  run(0.5);
  assert.strictEqual(demo.ent.facing, 1, 'mouse hover must NOT override ARPG facing');
  const d = Math.hypot(demo.ent.x - 400, demo.ent.y - 220);
  assert.ok(Math.abs(d - 160 * 0.5) < 3, 'diagonal move normalized to walk speed, got ' + d);
  demo.keys.right = false; demo.keys.down = false;

  // 向上走并推进帧到 > 0，然后松键停步：无 idle-up 时定格 walk-up 第 0 帧
  demo.keys.up = true; demo.step(0.016);
  let rm = demo.resolveMotion();
  assert.strictEqual(rm.event, 'move_up');
  demo.sm.setEvent(rm.event, { freezeFrame0: rm.freezeFrame0 });
  demo.sm.tick(250);
  assert.ok(demo.sm.frameIndex() > 0, 'walk-up animates while moving');
  demo.keys.up = false; demo.step(0.016);
  rm = demo.resolveMotion();
  assert.strictEqual(rm.event, 'walk-up', 'must hold back facing, not snap to front idle');
  assert.strictEqual(rm.freezeFrame0, true);
  demo.sm.setEvent(rm.event, { freezeFrame0: rm.freezeFrame0 });
  assert.strictEqual(demo.sm.current(), 'walk-up');
  assert.strictEqual(demo.sm.frameIndex(), 0, 'freezes at frame 0');
  assert.strictEqual(demo.sm.isFrozen(), true);
  demo.sm.tick(500);
  assert.strictEqual(demo.sm.frameIndex(), 0, 'remains frozen at frame 0');

  // 朝上攻击 -> atk-up
  demo.attack();
  assert.strictEqual(demo.motionEvent(), 'atk-up');
  demo.ent.attackUntil = 0;

  // 若包内存在 idle-up，则停步优先播放 idle-up（不定格）
  demo.sm.register('idle-up', { cols: 1, rows: 1, start: 0, end: 0, fps: 8, frameW: 192, frameH: 208 });
  rm = demo.resolveMotion();
  assert.strictEqual(rm.event, 'idle-up');
  assert.strictEqual(rm.freezeFrame0, false);
});

check('VertSTG: lock-up banks left/right without flipping and shoots upward', () => {
  resetTopdown(400, 250, 'VertSTG');
  demo.keys.left = true; demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'stg-vert-left');
  assert.strictEqual(demo.ent.facing, 1, 'VertSTG stays locked up');
  assert.strictEqual(demo.isMirroring(), false);
  demo.keys.left = false; demo.keys.right = true; demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'stg-vert-right');
  demo.keys.right = false; demo.keys.up = true; demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'stg-vert-idle');
  demo.keys.up = false; demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'stg-vert-idle');

  demo.shoot(true);
  assert.ok(demo.projectiles.length >= 1);
  demo.projectiles.forEach(p => assert.ok(p.vy < 0, 'VertSTG shots must travel up, got vy=' + p.vy));
});

check('Survivor: mouse aim left drives facing=-1 + mirror and shoots toward cursor', () => {
  resetTopdown(400, 200, 'Survivor');
  demo.sm.register('idle', { cols: 1, rows: 1, start: 0, end: 0, fps: 8, frameW: 192, frameH: 208 });
  demo.sm.setEvent('idle');
  demo.aim.active = true;
  demo.aim.x = 100;
  demo.aim.y = 232;
  demo.step(0.016);
  assert.strictEqual(demo.ent.facing, -1);
  assert.strictEqual(demo.isMirroring(), true, 'Survivor mirrors idle when aiming left');
  demo.shoot(true);
  assert.ok(demo.projectiles[0].vx < 0, 'projectile aims left toward cursor');

  // 鼠标悬停在右侧（facing=+1）且按 ← 后退移动时，水平动画方向跟随鼠标朝向（move_right）
  demo.ent.attackUntil = 0;
  demo.aim.x = 700;
  demo.keys.left = true;
  demo.step(0.016);
  assert.strictEqual(demo.ent.facing, 1);
  assert.strictEqual(demo.motionEvent(), 'move_right', 'Survivor moving left while aiming right emits move_right');
  demo.keys.left = false;
});

check('Isometric / Tactic: projection error <1px, A* pathfinds around obstacles, ignores blocked target', () => {
  demo.setType('isometric', 'Tactic');
  demo.stage.w = 800; demo.stage.h = 450;
  demo.clearBodies();
  demo.spawn();

  // 正反换算精度 < 1px
  for (let r = 0; r < demo.isoGrid.rows; r++) {
    for (let c = 0; c < demo.isoGrid.cols; c++) {
      const s = demo.isoGrid.toScreen(c, r);
      const back = demo.isoGrid.fromScreen(s.x, s.y);
      assert.strictEqual(back.col, c, 'iso round-trip col mismatch');
      assert.strictEqual(back.row, r, 'iso round-trip row mismatch');
      const s2 = demo.isoGrid.toScreen(back.col, back.row);
      assert.ok(Math.hypot(s2.x - s.x, s2.y - s.y) < 1, 'projection error must be < 1px');
    }
  }

  // 在 (5,4) 放置障碍格
  const obs = demo.isoGrid.toScreen(5, 4);
  demo.addBody({ x: obs.x - 10, y: obs.y - 10, w: 20, h: 20 });
  assert.strictEqual(demo.isoGrid.isBlocked(5, 4), true);
  assert.strictEqual(demo.moveToIsoCell(5, 4), false, 'blocked target safely ignored');
  assert.strictEqual(demo.moveToIsoCell(99, 99), false, 'out-of-bounds target safely ignored');

  // 寻路绕过 (5,4) 抵达 (6,4)
  demo.ent.isoCol = 4; demo.ent.isoRow = 4;
  const path = demo.isoGrid.findPath(4, 4, 6, 4);
  assert.ok(path.length > 0, 'A* must find path around single obstacle');
  assert.ok(!path.some(p => p.col === 5 && p.row === 4), 'path must avoid blocked cell');
  assert.strictEqual(demo.moveToIsoCell(6, 4), true);
  run(3.0);
  assert.strictEqual(demo.ent.isoCol, 6, 'arrives at target col');
  assert.strictEqual(demo.ent.isoRow, 4, 'arrives at target row');
  assert.strictEqual(demo.ent.isoPath.length, 0);

  // 等距视角下 (0, -1) 指向屏幕右上 -> 停步保持 walk-up-right；(-1, -1) 指向屏幕正上 -> 停步保持 walk-up
  assert.strictEqual(demo.stepIsoDir(0, -1), true);
  run(1.0);
  assert.strictEqual(demo.ent.isoRow, 3);
  const stopDiagRm = demo.resolveMotion();
  assert.strictEqual(stopDiagRm.event, 'walk-up-right', 'Tactic (0,-1) holds up-right facing on stop');
  assert.strictEqual(stopDiagRm.freezeFrame0, true);

  assert.strictEqual(demo.stepIsoDir(-1, -1), true);
  run(1.0);
  assert.strictEqual(demo.ent.isoCol, 5);
  assert.strictEqual(demo.ent.isoRow, 2);
  const stopUpRm = demo.resolveMotion();
  assert.strictEqual(stopUpRm.event, 'walk-up', 'Tactic (-1,-1) holds pure back facing on stop');
  assert.strictEqual(stopUpRm.freezeFrame0, true);

  // 目标格本身未阻挡，但四周被障碍墙完全隔断：findPath / moveToIsoCell 安全返回无解不死循环
  demo.clearBodies();
  const wallCoords = [[7, 7], [8, 7], [9, 7], [7, 8], [9, 8], [7, 9], [8, 9], [9, 9]];
  wallCoords.forEach(([wc, wr]) => {
    const wp = demo.isoGrid.toScreen(wc, wr);
    demo.addBody({ x: wp.x - 10, y: wp.y - 10, w: 20, h: 20 });
  });
  assert.strictEqual(demo.isoGrid.isBlocked(8, 8), false, 'isolated target tile itself is unblocked');
  assert.strictEqual(demo.isoGrid.findPath(4, 4, 8, 8).length, 0, 'unreachable unblocked target returns empty path');
  assert.strictEqual(demo.moveToIsoCell(8, 8), false, 'moveToIsoCell rejects unreachable target');

  // stepIsoDir 斜向逐格步进禁止穿过相邻两个正交障碍的夹角
  demo.clearBodies();
  const o1 = demo.isoGrid.toScreen(5, 4);
  const o2 = demo.isoGrid.toScreen(4, 5);
  demo.addBody({ x: o1.x - 10, y: o1.y - 10, w: 20, h: 20 });
  demo.addBody({ x: o2.x - 10, y: o2.y - 10, w: 20, h: 20 });
  demo.ent.isoCol = 4; demo.ent.isoRow = 4;
  assert.strictEqual(demo.stepIsoDir(1, 1), false, 'stepIsoDir must block diagonal corner-cutting');
});

check('dash & block: Platformer/BeatEmUp/ARPG burst speed + block-high / block-low events', () => {
  // Platformer dash + block-high / block-low
  resetEnt(100, 450 - 64);
  demo.step(0.016);
  assert.strictEqual(demo.dash(1, 0), true);
  demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'dash');
  assert.strictEqual(demo.ent.vx, 560, 'dash burst speed applied');
  assert.strictEqual(demo.dash(1, 0), false, 'dash respects cooldown');
  run(0.7); // expire dash + cooldown
  demo.keys.block = true;
  demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'block-high', 'standing block emits block-high');
  demo.keys.down = true;
  demo.step(0.016);
  assert.strictEqual(demo.crouching(), true);
  assert.strictEqual(demo.motionEvent(), 'block-low', 'crouching block emits block-low');

  // BeatEmUp dash + block-high
  demo.setType('scroller', 'BeatEmUp');
  assert.strictEqual(demo.dash(1, 0), true);
  demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'dash');
  run(0.7);
  demo.keys.block = true;
  demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'block-high');

  // ARPG dash + block-high
  resetTopdown(400, 220, 'ARPG');
  assert.strictEqual(demo.dash(0, -1), true);
  demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'dash');
  assert.ok(demo.ent.vy < -500, 'ARPG dash moves along dash dir');
  run(0.7);
  demo.keys.block = true;
  demo.step(0.016);
  assert.strictEqual(demo.motionEvent(), 'block-high');
});

check('cleanup clears projectile and spark pools', () => {
  demo.setType('scroller', 'SideSTG');
  demo.shoot(true);
  assert.ok(demo.projectiles.length > 0);
  demo.cleanup();
  assert.strictEqual(demo.projectiles.length, 0);
  assert.strictEqual(demo.sparks.length, 0);
});

if (failures) { console.error(failures + ' check(s) failed'); process.exit(1); }
console.log('all assistant demo checks passed');
