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

function createRendererHarness({ reducedMotion = false, visibilityState = 'visible' } = {}) {
  const docListeners = new Map();
  const winListeners = new Map();
  const mqListeners = new Map();
  const rafQueue = new Map();
  const canceledRafs = [];
  let nextRafId = 1;
  let now = 1000;
  let mqMatches = !!reducedMotion;
  let docVis = visibilityState;
  let mqCalls = 0;

  function addListener(map, type, fn) {
    if (!map.has(type)) map.set(type, []);
    map.get(type).push(fn);
  }
  function removeListener(map, type, fn) {
    const list = map.get(type);
    if (!list) return;
    const idx = list.indexOf(fn);
    if (idx >= 0) list.splice(idx, 1);
  }
  function dispatch(map, type, evt) {
    const list = (map.get(type) || []).slice();
    for (const fn of list) fn(evt || { type });
  }

  function makeEl(tag) {
    const attrs = {};
    const children = [];
    const drawCalls = [];
    const el = {
      tagName: tag.toUpperCase(),
      style: {},
      children,
      width: 0,
      height: 0,
      id: '',
      textContent: '',
      setAttribute(k, v) { attrs[k] = String(v); },
      getAttribute(k) { return Object.prototype.hasOwnProperty.call(attrs, k) ? attrs[k] : null; },
      appendChild(child) { children.push(child); return child; },
      getContext() {
        return {
          imageSmoothingEnabled: true,
          clearRect() {},
          drawImage(bmp, x, y, w, h) { drawCalls.push({ bmp, x, y, w, h }); }
        };
      },
      _drawCalls: drawCalls,
      _attrs: attrs
    };
    Object.defineProperty(el, 'src', {
      get() { return attrs.src || ''; },
      set(v) { attrs.src = String(v); }
    });
    Object.defineProperty(el, 'textContent', {
      get() { return el._text || ''; },
      set(v) {
        el._text = String(v);
        if (v === '') children.length = 0;
      }
    });
    return el;
  }

  const head = makeEl('head');
  const document = {
    head,
    get visibilityState() { return docVis; },
    createElement(tag) { return makeEl(tag); },
    addEventListener(type, fn) { addListener(docListeners, type, fn); },
    removeEventListener(type, fn) { removeListener(docListeners, type, fn); }
  };

  const mqObj = {
    get matches() { return mqMatches; },
    addEventListener(type, fn) { addListener(mqListeners, type, fn); },
    removeEventListener(type, fn) { removeListener(mqListeners, type, fn); }
  };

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
    document,
    performance: { now: () => now },
    matchMedia() { mqCalls++; return mqObj; },
    requestAnimationFrame(cb) {
      const id = nextRafId++;
      rafQueue.set(id, cb);
      return id;
    },
    cancelAnimationFrame(id) {
      canceledRafs.push(id);
      rafQueue.delete(id);
    },
    addEventListener(type, fn) { addListener(winListeners, type, fn); },
    removeEventListener(type, fn) { removeListener(winListeners, type, fn); }
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  const src = fs.readFileSync(path.join(__dirname, 'static/pet/pet-engine.js'), 'utf8');
  vm.runInContext(src, sandbox, { filename: 'pet-engine.js' });

  const hostEl = makeEl('div');
  return {
    Pet: sandbox.TinyLabPet,
    hostEl,
    docListeners,
    winListeners,
    mqListeners,
    rafQueue,
    canceledRafs,
    getMqCalls: () => mqCalls,
    setVisibility(v) { docVis = v; },
    setReducedMotion(v, emit = false) {
      mqMatches = !!v;
      if (emit) dispatch(mqListeners, 'change', { matches: mqMatches });
    },
    dispatchDoc(type, evt) { dispatch(docListeners, type, evt); },
    dispatchWin(type, evt) { dispatch(winListeners, type, evt); },
    stepRaf(deltaMs) {
      now += deltaMs;
      const entries = Array.from(rafQueue.entries());
      rafQueue.clear();
      for (const [, cb] of entries) cb(now);
    },
    listenerCount(map, type) { return (map.get(type) || []).length; }
  };
}

function makeSpriteResolved(animations) {
  return {
    url: '/api/pet/assets/p1/sheet.png',
    sprite: {
      frameWidth: 100,
      frameHeight: 100,
      columns: 4,
      rows: 2,
      sheetWidth: 400,
      sheetHeight: 200,
      fps: 8,
      defaultAnimation: 'idle',
      animations: animations || {
        idle: { row: 0, frames: 4 },
        running: { row: 1, frames: 4 }
      }
    },
    detected: null
  };
}

function makeDetectedResolved(fps = 10, url = '/api/pet/assets/p2/sheet.png') {
  return {
    url,
    sprite: null,
    detected: {
      fps,
      frames: [
        { x: 0, y: 0, w: 32, h: 32 },
        { x: 32, y: 0, w: 32, h: 32 },
        { x: 64, y: 0, w: 32, h: 32 }
      ],
      bitmaps: [{ id: 0 }, { id: 1 }, { id: 2 }]
    }
  };
}

check('prefers-reduced-motion is ignored by default for L1/L2/L3 and honored when respectReducedMotion=true', () => {
  // 默认忽略 reduced-motion
  const h = createRendererHarness({ reducedMotion: true, visibilityState: 'visible' });
  const r = h.Pet.createPetRenderer(h.hostEl);
  assert.strictEqual(h.getMqCalls(), 0, 'default renderer does not subscribe to matchMedia');

  // L1
  r.update({ resolved: { url: '/pet/builtin-tinylab.svg', sprite: null, detected: null }, size: 120 });
  assert.ok(h.hostEl.style.animation.includes('pet-bob') && h.hostEl.style.animation.includes('running'), 'L1 pet-bob running');

  // L2
  r.update({ resolved: makeSpriteResolved(), size: 120, baseAnimation: 'idle' });
  const spriteDiv = h.hostEl.children.find((c) => c.tagName === 'DIV');
  assert.strictEqual(spriteDiv.style.animationPlayState, 'running', 'L2 running under reduced-motion by default');

  // L3
  r.update({ resolved: makeDetectedResolved(10), size: 120 });
  const canvas = h.hostEl.children.find((c) => c.tagName === 'CANVAS');
  assert.strictEqual(h.rafQueue.size, 1, 'L3 rAF started under reduced-motion by default');
  assert.strictEqual(canvas._drawCalls[canvas._drawCalls.length - 1].bmp.id, 0, 'L3 drew frame 0');
  h.stepRaf(120);
  assert.strictEqual(canvas._drawCalls[canvas._drawCalls.length - 1].bmp.id, 1, 'L3 advanced to frame 1');
  r.destroy();

  // 显式开启 respectReducedMotion: true 时暂停
  const h2 = createRendererHarness({ reducedMotion: true, visibilityState: 'visible' });
  const r2 = h2.Pet.createPetRenderer(h2.hostEl, { respectReducedMotion: true });
  assert.strictEqual(h2.getMqCalls(), 1, 'opt-in renderer queries matchMedia');

  r2.update({ resolved: { url: '/pet/builtin-tinylab.svg', sprite: null, detected: null }, size: 120 });
  assert.ok(h2.hostEl.style.animation.includes('paused'), 'L1 paused when respectReducedMotion=true');

  r2.update({ resolved: makeSpriteResolved(), size: 120, baseAnimation: 'idle' });
  const spriteDiv2 = h2.hostEl.children.find((c) => c.tagName === 'DIV');
  assert.strictEqual(spriteDiv2.style.animationPlayState, 'paused', 'L2 paused when respectReducedMotion=true');

  r2.update({ resolved: makeDetectedResolved(10), size: 120 });
  assert.strictEqual(h2.rafQueue.size, 0, 'L3 rAF skipped when respectReducedMotion=true');

  // reduced-motion 变为 false 时恢复
  h2.setReducedMotion(false, true);
  assert.strictEqual(h2.rafQueue.size, 1, 'L3 rAF resumes when reduced-motion clears');
  r2.destroy();
});

check('hidden initial visibility resumes on visibilitychange, focus, and pageshow', () => {
  for (const eventName of ['visibilitychange', 'focus', 'pageshow']) {
    const h = createRendererHarness({ visibilityState: 'hidden' });
    const r = h.Pet.createPetRenderer(h.hostEl);
    r.update({ resolved: makeSpriteResolved(), size: 120, baseAnimation: 'idle' });
    const spriteDiv = h.hostEl.children.find((c) => c.tagName === 'DIV');
    assert.strictEqual(spriteDiv.style.animationPlayState, 'paused', eventName + ': initially paused when hidden');

    h.setVisibility('visible');
    if (eventName === 'visibilitychange') h.dispatchDoc(eventName);
    else h.dispatchWin(eventName);
    assert.strictEqual(spriteDiv.style.animationPlayState, 'running', eventName + ': resumed when visible');
    r.destroy();
  }
});

check('L3 duplicate render with identical params preserves running rAF loop', () => {
  const h = createRendererHarness({ visibilityState: 'visible' });
  const r = h.Pet.createPetRenderer(h.hostEl);
  const det = makeDetectedResolved(10);
  r.update({ resolved: det, size: 120, baseAnimation: 'idle' });
  const canvas = h.hostEl.children.find((c) => c.tagName === 'CANVAS');
  assert.strictEqual(h.rafQueue.size, 1, 'initial rAF scheduled');
  assert.strictEqual(h.canceledRafs.length, 0, 'no cancel yet');

  // 相同参数重复 update（例如外部高频状态刷新）
  h.stepRaf(60);
  r.update({ resolved: det, size: 120, baseAnimation: 'idle' });
  assert.strictEqual(h.canceledRafs.length, 0, 'duplicate render did not cancel active rAF');
  assert.strictEqual(h.rafQueue.size, 1, 'rAF still active');
  // 再经过 60ms（累计 120ms >= 100ms 帧间隔），应推进到 frame 1（证明 lastFrameAt 未被重置）
  h.stepRaf(60);
  assert.strictEqual(canvas._drawCalls[canvas._drawCalls.length - 1].bmp.id, 1, 'frame advanced without lastFrameAt reset');

  // 参数变化（size 改变）时正确重启 rAF
  r.update({ resolved: det, size: 160, baseAnimation: 'idle' });
  assert.ok(h.canceledRafs.length >= 1, 'size change restarted rAF');
  assert.strictEqual(h.rafQueue.size, 1, 'new rAF scheduled after size change');

  // 暂停（隐藏）时停止 rAF
  const cancelsBeforeHide = h.canceledRafs.length;
  h.setVisibility('hidden');
  h.dispatchDoc('visibilitychange');
  assert.strictEqual(h.rafQueue.size, 0, 'rAF stopped when hidden');
  assert.ok(h.canceledRafs.length > cancelsBeforeHide, 'cancelAnimationFrame called on hide');
  r.destroy();
});

check('L2 generates distinct sanitized @keyframes names per animName including special chars', () => {
  const h = createRendererHarness({ visibilityState: 'visible' });
  const r = h.Pet.createPetRenderer(h.hostEl);
  const resolved = makeSpriteResolved({
    idle: { row: 0, frames: 2 },
    'a/b': { row: 0, frames: 2 },
    'a:b': { row: 0, frames: 2 },
    'a_b': { row: 0, frames: 2 }
  });

  const seen = new Set();
  for (const name of ['idle', 'a/b', 'a:b', 'a_b']) {
    r.update({ resolved, size: 120, baseAnimation: name });
    const styleEl = h.hostEl.children.find((c) => c.tagName === 'STYLE');
    const spriteDiv = h.hostEl.children.find((c) => c.tagName === 'DIV');
    const m = /@keyframes\s+([a-zA-Z0-9_-]+)\s*\{/.exec(styleEl.textContent);
    assert.ok(m, 'valid @keyframes identifier for ' + name + ': ' + styleEl.textContent);
    assert.ok(!seen.has(m[1]), 'unique @keyframes name for ' + name + ': ' + m[1]);
    assert.ok(spriteDiv.style.animation.startsWith(m[1] + ' '), 'animation references generated keyframes for ' + name);
    seen.add(m[1]);
  }
  r.destroy();
});

check('destroy cleans up visibility/focus/pageshow/matchMedia listeners and cancels rAF', () => {
  const h = createRendererHarness({ reducedMotion: false, visibilityState: 'visible' });
  const r = h.Pet.createPetRenderer(h.hostEl, { respectReducedMotion: true });
  r.update({ resolved: makeDetectedResolved(10), size: 120 });

  assert.strictEqual(h.listenerCount(h.docListeners, 'visibilitychange'), 1);
  assert.strictEqual(h.listenerCount(h.winListeners, 'focus'), 1);
  assert.strictEqual(h.listenerCount(h.winListeners, 'pageshow'), 1);
  assert.strictEqual(h.listenerCount(h.mqListeners, 'change'), 1);
  assert.strictEqual(h.rafQueue.size, 1);

  r.destroy();
  assert.strictEqual(h.listenerCount(h.docListeners, 'visibilitychange'), 0);
  assert.strictEqual(h.listenerCount(h.winListeners, 'focus'), 0);
  assert.strictEqual(h.listenerCount(h.winListeners, 'pageshow'), 0);
  assert.strictEqual(h.listenerCount(h.mqListeners, 'change'), 0);
  assert.strictEqual(h.rafQueue.size, 0);
  assert.ok(h.canceledRafs.length >= 1, 'rAF canceled on destroy');
});

if (failures > 0) {
  console.error('\n' + failures + ' check(s) FAILED');
  process.exit(1);
}
console.log('\nall desktop-pet frontend checks passed');
