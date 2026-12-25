// web/desktop-pet.test.js — Zero-dependency Node VM tests for the Desktop Pet
// 3-tier animation engine, state reducer, magenta chroma keying, gutter frame
// detection, Codex sprite defaults, and pointer interaction controller.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

function loadPetEngine() {
  const src = fs.readFileSync(path.join(__dirname, 'static/pet/pet-engine.js'), 'utf8');
  const sandbox = {
    console,
    Math,
    Number,
    Array,
    Object,
    String,
    Boolean,
    Date,
    Map,
    Uint8Array,
    Uint8ClampedArray,
    encodeURIComponent,
    JSON,
    Promise,
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(src, sandbox, { filename: 'pet-engine.js' });
  return sandbox.TinyLabPet;
}

const Pet = loadPetEngine();
const plain = (v) => JSON.parse(JSON.stringify(v));

let failures = 0;
function check(name, fn) {
  try {
    fn();
    console.log('  ok  ' + name);
  } catch (err) {
    failures++;
    console.error('FAIL  ' + name + ': ' + (err && err.stack || err));
  }
}

console.log('desktop-pet frontend engine behavioral tests:');

check('reducePetBaseAnimation enforces waiting > running > failed > review > waving > idle', () => {
  const now = 50000;
  assert.strictEqual(Pet.reducePetBaseAnimation({
    pendingApprovals: 1, activeRuns: 1, lastErrorAt: now - 10, errorHoldMs: 15000,
    lastCompletedAt: now - 10, wavingUntil: now + 5000, now
  }), 'waiting');
  assert.strictEqual(Pet.reducePetBaseAnimation({
    pendingApprovals: 0, activeRuns: 2, lastErrorAt: now - 10, errorHoldMs: 15000,
    lastCompletedAt: now - 10, wavingUntil: now + 5000, now
  }), 'running');
  assert.strictEqual(Pet.reducePetBaseAnimation({
    activeRuns: 0, lastErrorAt: now - 1000, errorHoldMs: 15000,
    lastCompletedAt: now - 10, wavingUntil: now + 5000, now
  }), 'failed');
  assert.strictEqual(Pet.reducePetBaseAnimation({
    lastErrorAt: now - 20000, errorHoldMs: 15000,
    lastCompletedAt: now - 10, wavingUntil: now + 5000, now
  }), 'review');
  assert.strictEqual(Pet.reducePetBaseAnimation({
    lastCompletedAt: now - 100, lastReviewedAt: now - 50,
    wavingUntil: now + 5000, now
  }), 'waving');
  assert.strictEqual(Pet.reducePetBaseAnimation({
    wavingUntil: now - 1, now
  }), 'idle');
});

check('nextPetDragAnimation applies ±4px hysteresis and resolvePetAnimationName honors drag > hover > base', () => {
  assert.deepStrictEqual(plain(Pet.nextPetDragAnimation(null, 3)), { animation: null, accepted: false });
  assert.deepStrictEqual(plain(Pet.nextPetDragAnimation(null, 4)), { animation: 'running-right', accepted: true });
  assert.deepStrictEqual(plain(Pet.nextPetDragAnimation('running-right', -3)), { animation: 'running-right', accepted: false });
  assert.deepStrictEqual(plain(Pet.nextPetDragAnimation('running-right', -4)), { animation: 'running-left', accepted: true });

  assert.strictEqual(Pet.resolvePetAnimationName('waiting', { dragging: true, dragAnimation: 'running-left', hovering: true }), 'running-left');
  assert.strictEqual(Pet.resolvePetAnimationName('waiting', { dragging: true, dragAnimation: null, hovering: true }), 'waiting');
  assert.strictEqual(Pet.resolvePetAnimationName('idle', { dragging: false, dragAnimation: null, hovering: true }), 'jumping');
  assert.strictEqual(Pet.resolvePetAnimationName('review', { dragging: false, dragAnimation: null, hovering: false }), 'review');
});

check('buildSpriteAnimationCss generates uniform steps(N) and uneven step-end keyframes', () => {
  const uniform = Pet.buildSpriteAnimationCss({
    keyframesId: 'u1',
    frames: 6,
    fps: 12,
    frameWidth: 192,
    scale: 0.5,
    rowOffsetY: -104,
    frameDurationsMs: undefined
  });
  assert.ok(uniform.animationCss.includes('steps(6)'), 'uniform uses steps(6)');
  assert.ok(uniform.keyframesCss.includes('background-position: -576px -104px'), 'endX = -6*192*0.5');

  const uneven = Pet.buildSpriteAnimationCss({
    keyframesId: 'e1',
    frames: 3,
    fps: 8,
    frameWidth: 100,
    scale: 1,
    rowOffsetY: 0,
    frameDurationsMs: [500, 250, 250]
  });
  assert.ok(uneven.animationCss.includes('step-end'), 'uneven uses step-end');
  assert.ok(uneven.keyframesCss.includes('0% { background-position: 0px 0px; }'));
  assert.ok(uneven.keyframesCss.includes('50% { background-position: -100px 0px; }'));
  assert.ok(uneven.keyframesCss.includes('75% { background-position: -200px 0px; }'));

  // Out-of-range duration (>60000ms) falls back safely to uniform steps()
  const badDur = Pet.buildSpriteAnimationCss({
    keyframesId: 'b1',
    frames: 2,
    fps: 8,
    frameWidth: 64,
    scale: 1,
    rowOffsetY: 0,
    frameDurationsMs: [999999, 100]
  });
  assert.ok(badDur.animationCss.includes('steps(2)'), 'invalid duration falls back to steps(2)');
});

check('applyCodexSpriteTimingDefaults upgrades legacy flat-8fps codex fingerprint only', () => {
  const legacyAnims = {};
  for (const [k, v] of Object.entries(Pet.CODEX_PET_ANIMATIONS)) {
    legacyAnims[k] = { row: v.row, frames: v.frames };
  }
  const legacy = {
    frameWidth: 192, frameHeight: 208, columns: 8, rows: 9,
    sheetWidth: 1536, sheetHeight: 1872, fps: 8, defaultAnimation: 'idle',
    animations: legacyAnims
  };
  const upgraded = Pet.applyCodexSpriteTimingDefaults(legacy);
  assert.deepStrictEqual(plain(upgraded.animations.idle.frameDurationsMs), [1680, 660, 660, 840, 840, 1920]);

  // Custom fps opts out
  const custom = Object.assign({}, legacy, { fps: 12 });
  const untouched = Pet.applyCodexSpriteTimingDefaults(custom);
  assert.strictEqual(untouched.animations.idle.frameDurationsMs, undefined);
});

check('keyMagenta removes pure magenta, fades fringe, and preserves artwork purple/pink', () => {
  const px = new Uint8ClampedArray([
    255, 0, 255, 255,   // pure magenta -> alpha 0
    180, 110, 180, 255, // soft purple (dom = 70/255 = 0.27 <= 0.4) -> preserved
    40, 200, 120, 255   // green pixel -> preserved
  ]);
  Pet.keyMagenta(px);
  assert.strictEqual(px[3], 0, 'pure magenta keyed out');
  assert.strictEqual(px[7], 255, 'legitimate purple preserved');
  assert.strictEqual(px[11], 255, 'non-magenta pixel preserved');
});

check('detectFramesFromImageData splits transparent gutters and picks band with most frames', () => {
  // 40x30 image: band 1 (y 0..9) has 1 frame; band 2 (y 15..24) has 3 frames (x 0..9, 14..23, 28..37)
  const w = 40, h = 30;
  const data = new Uint8ClampedArray(w * h * 4);
  function fillRect(x0, y0, rw, rh) {
    for (let y = y0; y < y0 + rh; y++) {
      for (let x = x0; x < x0 + rw; x++) {
        const idx = (y * w + x) * 4;
        data[idx] = 255; data[idx + 1] = 255; data[idx + 2] = 255; data[idx + 3] = 255;
      }
    }
  }
  fillRect(0, 0, 10, 10);
  fillRect(0, 15, 10, 10);
  fillRect(14, 15, 10, 10);
  fillRect(28, 15, 10, 10);

  const res = Pet.detectFramesFromImageData({ width: w, height: h, data });
  assert.ok(res, 'detected sprite');
  assert.strictEqual(res.frames.length, 3, 'chose band with 3 frames');
  assert.deepStrictEqual(plain(res.frames[0]), { x: 0, y: 15, w: 10, h: 10 });
  assert.deepStrictEqual(plain(res.frames[1]), { x: 14, y: 15, w: 10, h: 10 });
  assert.deepStrictEqual(plain(res.frames[2]), { x: 28, y: 15, w: 10, h: 10 });
});

check('createPetPointerController distinguishes short click from >=4px drag and tracks direction', () => {
  const listeners = {};
  let captured = null;
  const el = {
    addEventListener(type, fn) { listeners[type] = fn; },
    removeEventListener(type) { delete listeners[type]; },
    setPointerCapture(id) { captured = id; },
    hasPointerCapture(id) { return captured === id; },
    releasePointerCapture() { captured = null; }
  };
  const moves = [];
  const states = [];
  let clicks = 0;
  let dragEnds = 0;

  Pet.createPetPointerController(el, {
    getPosition: () => ({ x: 100, y: 100 }),
    moveTo: (pt) => moves.push(pt),
    onStateChange: (st) => states.push(st),
    onDragEnd: () => { dragEnds++; },
    onClick: () => { clicks++; }
  });

  // Short click (2px jitter < 4px threshold)
  listeners.pointerdown({ button: 0, pointerId: 1, clientX: 110, clientY: 110, preventDefault() {} });
  listeners.pointermove({ pointerId: 1, clientX: 112, clientY: 111 });
  listeners.pointerup({ type: 'pointerup', pointerId: 1 });
  assert.strictEqual(moves.length, 0, 'sub-threshold move ignored');
  assert.strictEqual(clicks, 1, 'short click fired');
  assert.strictEqual(dragEnds, 0, 'dragEnd not fired on click');

  // Real drag (>= 4px right)
  listeners.pointerdown({ button: 0, pointerId: 2, clientX: 110, clientY: 110, preventDefault() {} });
  listeners.pointermove({ pointerId: 2, clientX: 120, clientY: 110 });
  assert.strictEqual(moves.length, 1, 'drag committed');
  assert.strictEqual(states[states.length - 1].dragAnimation, 'running-right');
  listeners.pointerup({ type: 'pointerup', pointerId: 2 });
  assert.strictEqual(dragEnds, 1, 'dragEnd fired');
  assert.strictEqual(clicks, 1, 'click not fired after drag');
});

if (failures > 0) {
  console.error('\n' + failures + ' check(s) FAILED');
  process.exit(1);
}
console.log('\nall desktop-pet frontend checks passed');
