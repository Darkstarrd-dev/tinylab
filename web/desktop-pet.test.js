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
const pendingChecks = [];
function check(name, fn) {
  try {
    const res = fn();
    if (res && typeof res.then === 'function') {
      pendingChecks.push(res.then(
        () => { console.log('  ok  ' + name); },
        (err) => {
          failures++;
          console.error('FAIL  ' + name + ': ' + (err && err.stack || err));
        }
      ));
      return;
    }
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
  r.update({ resolved: { url: '/api/pet/assets/single-1/avatar.png', sprite: null, detected: null }, size: 120 });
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

  r2.update({ resolved: { url: '/api/pet/assets/single-1/avatar.png', sprite: null, detected: null }, size: 120 });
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

check('listPetAnimations and resolveScenarioAnimation handle dynamic multi-sheet manifests without hardcoding', () => {
  const multiSprite = {
    frameWidth: 32,
    frameHeight: 32,
    columns: 4,
    rows: 2,
    sheetWidth: 128,
    sheetHeight: 64,
    fps: 8,
    defaultAnimation: 'stand',
    defaultSheet: 'base',
    sheets: {
      base: { fileName: 'spritesheet.png', frameWidth: 32, frameHeight: 32, columns: 4, rows: 2, sheetWidth: 128, sheetHeight: 64, fps: 8 },
      emo: { fileName: 'sheet-1-emo.png', frameWidth: 64, frameHeight: 64, columns: 3, rows: 1, sheetWidth: 192, sheetHeight: 64, fps: 12 }
    },
    animations: {
      celebrate: { sheet: 'emo', row: 0, col: 1, frames: 2, fps: 15, loop: false, next: 'stand', label: 'Celebrate!', tags: ['emotion'] },
      stand: { sheet: 'base', row: 0, frames: 4, label: 'Stand' },
      nap: { sheet: 'base', row: 1, col: 2, frames: 2 }
    },
    triggers: {
      hover: ['missing_anim', 'celebrate'],
      'chat.done': ['celebrate', 'stand']
    }
  };

  const list = Pet.listPetAnimations({ sprite: multiSprite });
  assert.strictEqual(list.length, 3, 'lists all 3 dynamic animations');
  assert.strictEqual(list[0].name, 'stand', 'defaultAnimation placed first');
  assert.strictEqual(list[0].isDefault, true);
  const celeb = list.find((a) => a.name === 'celebrate');
  assert.ok(celeb, 'celebrate listed');
  assert.strictEqual(celeb.label, 'Celebrate!');
  assert.strictEqual(celeb.sheet, 'emo');
  assert.strictEqual(celeb.col, 1);
  assert.strictEqual(celeb.fps, 15);
  assert.strictEqual(celeb.loop, false);
  assert.strictEqual(celeb.next, 'stand');
  assert.deepStrictEqual(plain(celeb.tags), ['emotion']);

  assert.strictEqual(Pet.resolveScenarioAnimation(multiSprite, 'hover', ['jumping']), 'celebrate', 'trigger skips missing candidate and picks celebrate');
  assert.strictEqual(Pet.resolveScenarioAnimation(multiSprite, 'chat.done', []), 'celebrate', 'custom scenario resolves via triggers');
  assert.strictEqual(Pet.resolveScenarioAnimation(multiSprite, 'nap', []), 'nap', 'direct animation name resolves');
  assert.strictEqual(Pet.resolveScenarioAnimation(multiSprite, 'unknown_event', []), 'stand', 'falls back to defaultAnimation');
  assert.strictEqual(Pet.resolvePetAnimationName('stand', { hovering: true }, multiSprite), 'celebrate', 'hover uses triggers');
  assert.strictEqual(Pet.resolvePetAnimationName('stand', { overrideAnimation: 'nap' }, multiSprite), 'nap', 'overrideAnimation wins');
});

check('buildSpriteAnimationCss supports col offset and one-shot loop=false', () => {
  const oneShot = Pet.buildSpriteAnimationCss({
    keyframesId: 'os1',
    frames: 3,
    fps: 10,
    frameWidth: 64,
    scale: 1,
    rowOffsetY: -64,
    col: 2,
    loop: false
  });
  assert.ok(oneShot.keyframesCss.includes('from { background-position: -128px -64px; }'), 'starts at col=2 (-128px)');
  assert.ok(oneShot.keyframesCss.includes('to { background-position: -256px -64px; }'), 'ends on last frame col=4 (-256px)');
  assert.ok(oneShot.animationCss.includes('steps(2) 1 forwards'), 'one-shot uses steps(frames-1) 1 forwards');

  const unevenCol = Pet.buildSpriteAnimationCss({
    keyframesId: 'uc1',
    frames: 2,
    fps: 8,
    frameWidth: 50,
    scale: 1,
    rowOffsetY: 0,
    col: 1,
    loop: false,
    frameDurationsMs: [200, 300]
  });
  assert.ok(unevenCol.keyframesCss.includes('0% { background-position: -50px 0px; }'), 'uneven starts at col=1');
  assert.ok(unevenCol.keyframesCss.includes('40% { background-position: -100px 0px; }'), 'uneven advances to col=2');
  assert.ok(unevenCol.animationCss.includes('step-end 1 forwards'), 'uneven one-shot uses step-end 1 forwards');
});

check('L2 renderer switches sheets, frame dimensions, col offset, paused state, and replay dynamically', () => {
  const h = createRendererHarness({ visibilityState: 'visible' });
  const r = h.Pet.createPetRenderer(h.hostEl, { followNext: false });

  const multiResolved = {
    url: 'blob:base',
    sheetUrls: {
      base: 'blob:base',
      emo: 'blob:emo'
    },
    sprite: {
      frameWidth: 32,
      frameHeight: 32,
      columns: 4,
      rows: 1,
      sheetWidth: 128,
      sheetHeight: 32,
      fps: 8,
      defaultAnimation: 'idle',
      defaultSheet: 'base',
      sheets: {
        base: { fileName: 'spritesheet.png', frameWidth: 32, frameHeight: 32, columns: 4, rows: 1, sheetWidth: 128, sheetHeight: 32, fps: 8 },
        emo: { fileName: 'sheet-1-emo.png', frameWidth: 64, frameHeight: 32, columns: 3, rows: 1, sheetWidth: 192, sheetHeight: 32, fps: 12 }
      },
      animations: {
        idle: { sheet: 'base', row: 0, frames: 4 },
        cheer: { sheet: 'emo', row: 0, col: 1, frames: 2, loop: false }
      }
    },
    detected: null
  };

  r.update({ resolved: multiResolved, size: 128, baseAnimation: 'idle' });
  const spriteDiv = h.hostEl.children.find((c) => c.tagName === 'DIV');
  assert.ok(spriteDiv.style.backgroundImage.includes('blob:base'), 'idle uses base sheet');
  assert.strictEqual(spriteDiv.style.width, '128px', 'base 32x32 scaled to 128x128');
  assert.strictEqual(spriteDiv.style.height, '128px');

  // Switch to cheer on secondary sheet with different aspect ratio (64x32 -> 128x64) and col=1
  r.update({ overrideAnimation: 'cheer' });
  assert.ok(spriteDiv.style.backgroundImage.includes('blob:emo'), 'cheer switches to emo sheet');
  assert.strictEqual(spriteDiv.style.width, '128px', 'emo 64x32 scaled to 128x64');
  assert.strictEqual(spriteDiv.style.height, '64px');
  assert.strictEqual(spriteDiv.style.backgroundPosition, '-128px 0px', 'starts at col=1 (-64*2)');

  // Pause & resume
  r.update({ paused: true });
  assert.strictEqual(spriteDiv.style.animationPlayState, 'paused', 'paused stops CSS playback');
  const animBeforeReplay = spriteDiv.style.animation;
  r.update({ paused: false });
  r.replay();
  assert.strictEqual(spriteDiv.style.animationPlayState, 'running', 'resumed runs CSS playback');
  assert.notStrictEqual(spriteDiv.style.animation, animBeforeReplay, 'replay bumps keyframe id to restart one-shot');

  r.destroy();
});

check('resolvePetModel builds sheetUrls for multi-sheet custom pets', () => {
  const snap = {
    config: {
      petId: 'p-multi',
      customPets: [
        {
          id: 'p-multi',
          label: 'Multi',
          fileName: 'spritesheet.png',
          mimeType: 'image/png',
          kind: 'bundle',
          sprite: {
            frameWidth: 32, frameHeight: 32, columns: 2, rows: 1, sheetWidth: 64, sheetHeight: 32, fps: 8,
            defaultSheet: 'base',
            sheets: {
              base: { fileName: 'spritesheet.png', frameWidth: 32, frameHeight: 32, columns: 2, rows: 1, sheetWidth: 64, sheetHeight: 32 },
              alt: { fileName: 'sheet-1-alt.png', frameWidth: 32, frameHeight: 32, columns: 2, rows: 1, sheetWidth: 64, sheetHeight: 32 }
            },
            animations: { idle: { sheet: 'base', row: 0, frames: 2 }, wave: { sheet: 'alt', row: 0, frames: 2 } }
          }
        }
      ]
    }
  };
  const m = Pet.resolvePetModel(snap);
  assert.strictEqual(m.sheetUrls.base, '/api/pet/assets/p-multi/spritesheet.png');
  assert.strictEqual(m.sheetUrls.alt, '/api/pet/assets/p-multi/sheet-1-alt.png');
  // 忽略历史多余的第 2 个 token 参数，保持前向兼容
  const mCompat = Pet.resolvePetModel(snap, 'tok123');
  assert.strictEqual(mCompat.sheetUrls.base, '/api/pet/assets/p-multi/spritesheet.png');
});

check('settings_pet modal dynamically lists selected pet animations, previews them, and resets on pet switch', () => {
  const nodesById = new Map();
  function makeDomEl(tag) {
    const listeners = {};
    const attrs = {};
    const classes = new Set();
    const children = [];
    const el = {
      tagName: tag.toUpperCase(),
      style: {},
      dataset: {},
      children,
      disabled: false,
      checked: false,
      hidden: false,
      value: '',
      title: '',
      _id: '',
      _text: '',
      get id() { return this._id; },
      set id(v) {
        if (this._id && nodesById.get(this._id) === this) nodesById.delete(this._id);
        this._id = String(v);
        if (this._id) nodesById.set(this._id, this);
      },
      get className() { return Array.from(classes).join(' '); },
      set className(v) {
        classes.clear();
        String(v || '').split(/\s+/).filter(Boolean).forEach((c) => classes.add(c));
      },
      classList: {
        add(c) { classes.add(c); },
        remove(c) { classes.delete(c); },
        contains(c) { return classes.has(c); },
        toggle(c, force) {
          const on = force === undefined ? !classes.has(c) : !!force;
          if (on) classes.add(c); else classes.delete(c);
          return on;
        }
      },
      setAttribute(k, v) { attrs[k] = String(v); },
      getAttribute(k) { return Object.prototype.hasOwnProperty.call(attrs, k) ? attrs[k] : null; },
      appendChild(child) { children.push(child); return child; },
      addEventListener(type, fn) {
        if (!listeners[type]) listeners[type] = [];
        listeners[type].push(fn);
      },
      removeEventListener(type, fn) {
        if (!listeners[type]) return;
        const idx = listeners[type].indexOf(fn);
        if (idx >= 0) listeners[type].splice(idx, 1);
      },
      click() {
        const list = (listeners.click || []).slice();
        list.forEach((fn) => fn({ stopPropagation() {}, preventDefault() {} }));
      },
      _listeners: listeners
    };
    function unregisterTree(node) {
      if (!node) return;
      if (node._id && nodesById.get(node._id) === node) {
        nodesById.delete(node._id);
      }
      if (Array.isArray(node.children)) {
        for (const ch of node.children) unregisterTree(ch);
      }
    }
    Object.defineProperty(el, 'textContent', {
      get() { return el._text; },
      set(v) {
        el._text = String(v);
        for (const ch of children) unregisterTree(ch);
        children.length = 0;
      }
    });
    return el;
  }

  const bodyEl = makeDomEl('div');
  bodyEl.id = 'pet-modal-body';

  const rendererUpdates = [];
  let rendererDestroys = 0;
  let rendererReplays = 0;
  const postedActions = [];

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
    Promise,
    encodeURIComponent,
    JSON,
    t(key, args) {
      if (args && args.length) return key + ':' + args.join(',');
      return key;
    },
    escapeHtml(s) { return String(s); },
    toast() {},
    apiPost(url, body) {
      postedActions.push({ url, body });
      return Promise.resolve({ baseAnimation: body.action, config: {} });
    },
    apiPatch() { return Promise.resolve({}); },
    apiGet() { return Promise.resolve({}); },
    apiDelete() { return Promise.resolve({}); },
    closeModalOverlay() {},
    document: {
      getElementById(id) { return nodesById.get(id) || null; },
      createElement(tag) { return makeDomEl(tag); },
      createTextNode(txt) { return { nodeType: 3, textContent: String(txt) }; }
    },
    TinyLabPet: Object.assign({}, Pet, {
      resolveRenderablePet(model) {
        return Promise.resolve({ url: model.url, sheetUrls: model.sheetUrls || null, sprite: model.sprite || null, detected: null });
      },
      createPetRenderer() {
        return {
          update(next) { rendererUpdates.push(next); },
          replay() { rendererReplays++; },
          destroy() { rendererDestroys++; }
        };
      }
    })
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  const settingsPetSrc = fs.readFileSync(path.join(__dirname, 'static/settings/settings_pet.js'), 'utf8');
  vm.runInContext(settingsPetSrc, sandbox, { filename: 'settings_pet.js' });

  const multiSnap = {
    baseAnimation: 'idle',
    builtinPets: [{
      id: 'builtin-neko-ojousama',
      label: 'Neko Ojousama',
      url: '/api/pet/assets/builtin-neko-ojousama/spritesheet.webp',
      mimeType: 'image/webp',
      kind: 'bundle',
      fileName: 'spritesheet.webp'
    }],
    config: {
      enabled: true,
      visible: true,
      size: 180,
      petId: 'p-multi',
      customPets: [
        {
          id: 'p-multi',
          label: 'Multi Neko',
          fileName: 'spritesheet.png',
          mimeType: 'image/png',
          kind: 'bundle',
          sprite: {
            frameWidth: 32, frameHeight: 32, columns: 4, rows: 2, sheetWidth: 128, sheetHeight: 64, fps: 10,
            defaultAnimation: 'idle',
            defaultSheet: 'base',
            sheets: {
              base: { fileName: 'spritesheet.png', frameWidth: 32, frameHeight: 32, columns: 4, rows: 2, sheetWidth: 128, sheetHeight: 64, fps: 10 },
              emo: { fileName: 'sheet-1-emo.png', frameWidth: 64, frameHeight: 64, columns: 2, rows: 1, sheetWidth: 128, sheetHeight: 64, fps: 12 }
            },
            animations: {
              idle: { sheet: 'base', row: 0, frames: 4, label: 'Idle' },
              happy: { sheet: 'emo', row: 0, frames: 2, loop: false, next: 'idle', label: 'Happy' },
              sleepy: { sheet: 'base', row: 1, frames: 3, label: 'Sleepy' }
            }
          }
        }
      ]
    }
  };

  sandbox.renderPetModalBody(multiSnap);
  const animList = nodesById.get('pet-anim-list');
  assert.ok(animList, 'pet-anim-list rendered');
  assert.strictEqual(animList.children.length, 3, 'all 3 dynamic animations shown as chips');
  assert.strictEqual(animList.children[0].dataset.animName, 'idle', 'default animation first');
  assert.strictEqual(animList.children[0].classList.contains('active'), true, 'default animation active');

  // Click "happy" chip -> switches preview animation and replays
  const happyChip = animList.children.find((c) => c.dataset.animName === 'happy');
  assert.ok(happyChip, 'happy chip exists');
  happyChip.click();
  assert.strictEqual(happyChip.classList.contains('active'), true, 'happy chip becomes active');
  assert.strictEqual(rendererUpdates[rendererUpdates.length - 1].overrideAnimation, 'happy', 'renderer updated to happy');
  assert.strictEqual(rendererReplays, 1, 'clicking chip replays animation');

  // Click Pause -> pauses preview
  const pauseBtn = nodesById.get('pet-preview-pause-btn');
  pauseBtn.click();
  assert.strictEqual(rendererUpdates[rendererUpdates.length - 1].paused, true, 'pause button pauses renderer');

  // Click Play on Pet -> calls POST /pet/action with "happy"
  const triggerBtn = nodesById.get('pet-preview-trigger-btn');
  triggerBtn.click();
  assert.strictEqual(postedActions.length, 1, 'trigger button calls apiPost');
  assert.strictEqual(postedActions[0].url, '/pet/action');
  assert.strictEqual(postedActions[0].body.action, 'happy');

  // Switch to builtin pet (without sprite metadata in mock) -> destroys previous renderer and shows no-animation state
  const builtinSnap = Object.assign({}, multiSnap, {
    config: Object.assign({}, multiSnap.config, { petId: 'builtin-neko-ojousama' })
  });
  sandbox.renderPetModalBody(builtinSnap);
  assert.ok(rendererDestroys >= 1, 'previous preview renderer destroyed on re-render');
  assert.strictEqual(nodesById.get('pet-anim-list'), undefined, 'no animation list for builtin pet');
});

check('pet-authoring-skill module exports complete SKILL.md for Node and browser with protocol & limits', () => {
  const skillMod = require(path.join(__dirname, 'static/pet/pet-authoring-skill.js'));
  assert.ok(skillMod && typeof skillMod.getSkillMarkdown === 'function', 'Node CommonJS export provides getSkillMarkdown');
  assert.strictEqual(skillMod.SKILL_VERSION, '3.1.0', 'SKILL_VERSION upgraded to 3.1.0');
  const md = skillMod.getSkillMarkdown();
  assert.strictEqual(md, skillMod.SKILL_MARKDOWN, 'getSkillMarkdown matches SKILL_MARKDOWN');
  assert.ok(md.startsWith('---\nname: tinylab-hatch-pet\n'), 'starts with SKILL.md YAML frontmatter');

  // Browser global mounting check
  const skillSrc = fs.readFileSync(path.join(__dirname, 'static/pet/pet-authoring-skill.js'), 'utf8');
  const browserSandbox = {};
  browserSandbox.window = browserSandbox;
  browserSandbox.globalThis = browserSandbox;
  vm.createContext(browserSandbox);
  vm.runInContext(skillSrc, browserSandbox, { filename: 'pet-authoring-skill.js' });
  assert.ok(browserSandbox.TinyLabPetSkill, 'browser attaches window.TinyLabPetSkill');
  assert.strictEqual(browserSandbox.TinyLabPetSkill.getSkillMarkdown(), md, 'browser and Node skill markdown match');

  // Verify both index.html and index-nopg.html load pet-authoring-skill.js before settings_pet.js
  for (const htmlFile of ['static/index.html', 'static/index-nopg.html']) {
    const html = fs.readFileSync(path.join(__dirname, htmlFile), 'utf8');
    const skillIdx = html.indexOf('/pet/pet-authoring-skill.js');
    const settingsIdx = html.indexOf('/settings/settings_pet.js');
    assert.ok(skillIdx > 0 && settingsIdx > skillIdx, htmlFile + ' loads pet-authoring-skill.js before settings_pet.js');
  }

  // Verify canonical 9 Codex states, pet-safe styles, extended protocol fields, locomotion v3.1, and validation limits
  const requiredTokens = [
    'v3.1.0', 'sheets.locomotion', 'sheets/locomotion.webp', '"locomotion"',
    'supportedModes', 'defaultMode', 'facingPolicies', 'symmetricMirror', 'projectileStyle',
    'crouch-walk', 'aim-right', 'aim-diag-up', 'stg-side-idle', 'stg-vert-idle', 'walk-up-right',
    'Export `.codex-pet`', 'Show Pet Creation Guide', 'Contact Sheet',
    'idle', 'running-right', 'running-left', 'waving', 'jumping', 'failed', 'waiting', 'running', 'review',
    '192×208', 'spritesheet.webp', '[1680, 660, 660, 840, 840, 1920]',
    'auto', 'pixel', 'plush', 'clay', 'sticker', 'flat-vector', '3d-toy', 'painterly', 'brand-inspired',
    'schemaVersion', '"sheets"', '"animations"', '"triggers"', '"frameDurationsMs"', '"loop"', '"next"', '"label"', '"tags"', '"col"',
    'POST /api/pet/action', 'keyMagenta', 'UTF-8 bytes',
    '64 MiB', '128 MiB', '256 KiB', '<= 32', '<= 256', '1 .. 512', '1 .. 1024', '60000', '<= 128', '<= 16', '40', '.svg'
  ];
  for (const tok of requiredTokens) {
    assert.ok(md.includes(tok), 'SKILL.md includes required spec token: ' + tok);
  }
});

check('settings_pet copy skill button copies via navigator.clipboard, falls back to execCommand, and toasts errors', async () => {
  const skillMod = require(path.join(__dirname, 'static/pet/pet-authoring-skill.js'));
  const expectedSkill = skillMod.getSkillMarkdown();

  function createCopyTestHarness({ clipboardImpl, execCommandResult, withSkill = true }) {
    const nodesById = new Map();
    const toasts = [];
    let execCopyCalls = 0;
    let bodyAppendCalls = 0;
    let copiedTextareaValue = '';

    function makeEl(tag) {
      const listeners = {};
      const attrs = {};
      const classes = new Set();
      const children = [];
      const el = {
        tagName: tag.toUpperCase(),
        style: {},
        dataset: {},
        children,
        parentNode: null,
        value: '',
        title: '',
        _id: '',
        _text: '',
        get id() { return this._id; },
        set id(v) {
          if (this._id && nodesById.get(this._id) === this) nodesById.delete(this._id);
          this._id = String(v);
          if (this._id) nodesById.set(this._id, this);
        },
        get className() { return Array.from(classes).join(' '); },
        set className(v) {
          classes.clear();
          String(v || '').split(/\s+/).filter(Boolean).forEach((c) => classes.add(c));
        },
        classList: {
          add(c) { classes.add(c); },
          remove(c) { classes.delete(c); },
          contains(c) { return classes.has(c); },
          toggle(c, force) {
            const on = force === undefined ? !classes.has(c) : !!force;
            if (on) classes.add(c); else classes.delete(c);
            return on;
          }
        },
        setAttribute(k, v) { attrs[k] = String(v); },
        getAttribute(k) { return Object.prototype.hasOwnProperty.call(attrs, k) ? attrs[k] : null; },
        appendChild(child) {
          if (this === docBody) bodyAppendCalls++;
          child.parentNode = this;
          children.push(child);
          return child;
        },
        removeChild(child) {
          const idx = children.indexOf(child);
          if (idx >= 0) children.splice(idx, 1);
          child.parentNode = null;
          return child;
        },
        addEventListener(type, fn) {
          if (!listeners[type]) listeners[type] = [];
          listeners[type].push(fn);
        },
        focus() {},
        select() { copiedTextareaValue = this.value; },
        setSelectionRange() {},
        click() {
          const list = (listeners.click || []).slice();
          list.forEach((fn) => fn({ stopPropagation() {}, preventDefault() {} }));
        }
      };
      Object.defineProperty(el, 'textContent', {
        get() { return el._text; },
        set(v) {
          el._text = String(v);
          if (v === '') children.length = 0;
        }
      });
      return el;
    }

    const modalBody = makeEl('div');
    modalBody.id = 'pet-modal-body';
    const docBody = makeEl('body');
    let restoredFocusCalls = 0;
    const prevActiveEl = { focus() { restoredFocusCalls++; } };

    const sandbox = {
      console, Math, Number, Array, Object, String, Boolean, Date, Map, Promise, encodeURIComponent, JSON,
      t(key, args) { return args && args.length ? key + ':' + args.join(',') : key; },
      escapeHtml(s) { return String(s); },
      toast(msg, level) { toasts.push({ msg, level }); },
      apiPost() { return Promise.resolve({}); },
      apiPatch() { return Promise.resolve({}); },
      apiGet() { return Promise.resolve({}); },
      apiDelete() { return Promise.resolve({}); },
      closeModalOverlay() {},
      navigator: clipboardImpl ? { clipboard: { writeText: clipboardImpl } } : {},
      document: {
        body: docBody,
        activeElement: prevActiveEl,
        getElementById(id) { return nodesById.get(id) || null; },
        createElement(tag) { return makeEl(tag); },
        createTextNode(txt) { return { nodeType: 3, textContent: String(txt) }; },
        execCommand(cmd) {
          if (cmd === 'copy') {
            execCopyCalls++;
            return !!execCommandResult;
          }
          return false;
        }
      },
      TinyLabPet: Object.assign({}, Pet, {
        resolveRenderablePet(model) { return Promise.resolve({ url: model.url, sprite: null, detected: null }); },
        createPetRenderer() { return { update() {}, replay() {}, destroy() {} }; }
      })
    };
    if (withSkill) sandbox.TinyLabPetSkill = skillMod;
    sandbox.window = sandbox;
    sandbox.globalThis = sandbox;
    vm.createContext(sandbox);
    const settingsPetSrc = fs.readFileSync(path.join(__dirname, 'static/settings/settings_pet.js'), 'utf8');
    vm.runInContext(settingsPetSrc, sandbox, { filename: 'settings_pet.js' });

    sandbox.renderPetModalBody({
      baseAnimation: 'idle',
      builtinPets: [{
        id: 'builtin-neko-ojousama',
        label: 'Neko Ojousama',
        url: '/api/pet/assets/builtin-neko-ojousama/spritesheet.webp',
        mimeType: 'image/webp',
        kind: 'bundle',
        fileName: 'spritesheet.webp'
      }],
      config: { enabled: true, visible: true, size: 180, petId: 'builtin-neko-ojousama', customPets: [] }
    });
    return {
      sandbox,
      nodesById,
      toasts,
      docBody,
      getBodyAppendCalls: () => bodyAppendCalls,
      getExecCopyCalls: () => execCopyCalls,
      getCopiedTextareaValue: () => copiedTextareaValue,
      getRestoredFocusCalls: () => restoredFocusCalls
    };
  }

  // 1) Primary path: navigator.clipboard.writeText succeeds
  let written = '';
  const h1 = createCopyTestHarness({
    clipboardImpl: (txt) => { written = txt; return Promise.resolve(); },
    execCommandResult: false
  });
  const btn1 = h1.nodesById.get('pet-copy-skill-btn');
  assert.ok(btn1, 'pet-copy-skill-btn rendered');
  assert.strictEqual(btn1.textContent, 'petCopyAuthoringSkill');
  btn1.click();
  await new Promise((r) => setImmediate(r));
  assert.strictEqual(written, expectedSkill, 'navigator.clipboard.writeText received full SKILL.md');
  assert.strictEqual(h1.getExecCopyCalls(), 0, 'did not invoke execCommand when clipboard API succeeded');
  assert.deepStrictEqual(h1.toasts[h1.toasts.length - 1], { msg: 'petCopyAuthoringSkillCopied', level: 'success' });

  // 2) Fallback path: navigator.clipboard.writeText rejects -> textarea + execCommand('copy') succeeds
  const h2 = createCopyTestHarness({
    clipboardImpl: () => Promise.reject(new Error('denied')),
    execCommandResult: true
  });
  h2.nodesById.get('pet-copy-skill-btn').click();
  await new Promise((r) => setImmediate(r));
  assert.strictEqual(h2.getBodyAppendCalls(), 1, 'fallback appended temporary textarea to document.body');
  assert.strictEqual(h2.getExecCopyCalls(), 1, 'fallback invoked document.execCommand(copy)');
  assert.strictEqual(h2.getCopiedTextareaValue(), expectedSkill, 'fallback textarea selected full SKILL.md');
  assert.strictEqual(h2.docBody.children.length, 0, 'temporary textarea removed from document.body');
  assert.strictEqual(h2.getRestoredFocusCalls(), 1, 'fallback restored previous activeElement focus');
  assert.deepStrictEqual(h2.toasts[h2.toasts.length - 1], { msg: 'petCopyAuthoringSkillCopied', level: 'success' });

  // 3) Failure path: both clipboard API and execCommand fail -> error toast
  const h3 = createCopyTestHarness({
    clipboardImpl: () => Promise.reject(new Error('denied')),
    execCommandResult: false
  });
  h3.nodesById.get('pet-copy-skill-btn').click();
  await new Promise((r) => setImmediate(r));
  assert.deepStrictEqual(h3.toasts[h3.toasts.length - 1], { msg: 'petCopyAuthoringSkillFailed', level: 'error' });

  // 4) Missing skill module -> error toast
  const h4 = createCopyTestHarness({ clipboardImpl: null, execCommandResult: true, withSkill: false });
  h4.nodesById.get('pet-copy-skill-btn').click();
  await new Promise((r) => setImmediate(r));
  assert.deepStrictEqual(h4.toasts[h4.toasts.length - 1], { msg: 'petCopyAuthoringSkillFailed', level: 'error' });
});

check('Export .codex-pet and Show Pet Creation Guide buttons wire to backend endpoints with Blob revoke & window.open fallback', async () => {
  const nodesById = new Map();
  const toasts = [];
  const fetchCalls = [];
  const apiPostCalls = [];
  const windowOpenCalls = [];
  const revokedUrls = [];
  const clickedDownloads = [];
  let postImpl = async () => ({ ok: true, url: 'https://darkstarrd-dev.github.io/tinylab/pet-creation-guide/' });

  function makeEl(tag) {
    let idVal = '';
    const listeners = new Map();
    const el = {
      tagName: String(tag || 'div').toUpperCase(),
      className: '',
      textContent: '',
      style: {},
      dataset: {},
      children: [],
      parentNode: null,
      disabled: false,
      href: '',
      download: '',
      get id() { return idVal; },
      set id(v) { idVal = String(v || ''); if (idVal) nodesById.set(idVal, el); },
      classList: { toggle() {}, add() {}, remove() {}, contains() { return false; } },
      appendChild(ch) { if (ch) { ch.parentNode = el; el.children.push(ch); } return ch; },
      removeChild(ch) { el.children = el.children.filter((x) => x !== ch); if (ch) ch.parentNode = null; return ch; },
      setAttribute() {},
      addEventListener(type, fn) { if (!listeners.has(type)) listeners.set(type, []); listeners.get(type).push(fn); },
      click() {
        if (el.tagName === 'A' && el.download) clickedDownloads.push({ href: el.href, download: el.download });
        (listeners.get('click') || []).forEach((fn) => fn({ preventDefault() {}, stopPropagation() {} }));
      },
      querySelector() { return null; }
    };
    return el;
  }

  const docBody = makeEl('body');
  const modalBody = makeEl('div');
  modalBody.id = 'pet-modal-body';
  const origSetTimeout = setTimeout;

  const sandbox = {
    console,
    Math,
    JSON,
    Object,
    Array,
    Number,
    String,
    Boolean,
    Promise,
    Date,
    RegExp,
    encodeURIComponent,
    parseInt,
    isFinite,
    setTimeout(fn, ms) {
      if (ms === 1000) { fn(); return 0; }
      return origSetTimeout(fn, ms);
    },
    clearTimeout,
    URL: {
      createObjectURL() { return 'blob:pet-export-1'; },
      revokeObjectURL(u) { revokedUrls.push(u); }
    },
    fetch(url, opts) {
      fetchCalls.push({ url, opts });
      return Promise.resolve({
        ok: true,
        status: 200,
        headers: { get: (k) => (k.toLowerCase() === 'content-disposition' ? 'attachment; filename="neko-ojousama.codex-pet"' : '') },
        blob: () => Promise.resolve({ size: 128 })
      });
    },
    document: {
      body: docBody,
      getElementById: (id) => nodesById.get(id) || null,
      createElement: makeEl,
      createTextNode: (txt) => ({ textContent: txt })
    },
    window: null,
    globalThis: null,
    t: (k, args) => (args ? k + ':' + args.join(',') : k),
    toast: (msg, level) => toasts.push({ msg, level }),
    apiGet: () => Promise.resolve({}),
    apiPost: (url, body) => { apiPostCalls.push({ url, body }); return postImpl(url, body); },
    apiPatch: () => Promise.resolve({}),
    apiDelete: () => Promise.resolve({}),
    open(url, target, feats) { windowOpenCalls.push({ url, target, feats }); }
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(fs.readFileSync(path.join(__dirname, 'static/settings/settings_pet.js'), 'utf8'), sandbox, { filename: 'settings_pet.js' });

  sandbox.renderPetModalBody({
    baseAnimation: 'idle',
    builtinPets: [{
      id: 'builtin-neko-ojousama',
      label: 'Neko Ojousama',
      url: '/api/pet/assets/builtin-neko-ojousama/spritesheet.webp',
      mimeType: 'image/webp',
      kind: 'bundle',
      fileName: 'spritesheet.webp'
    }],
    config: { enabled: true, visible: true, size: 180, petId: 'builtin-neko-ojousama', customPets: [] }
  });

  const exportBtn = nodesById.get('pet-export-btn');
  const guideBtn = nodesById.get('pet-open-guide-btn');
  assert.ok(exportBtn, 'pet-export-btn rendered');
  assert.ok(guideBtn, 'pet-open-guide-btn rendered');

  exportBtn.click();
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.strictEqual(fetchCalls.length, 1);
  assert.strictEqual(fetchCalls[0].url, '/api/pet/export/builtin-neko-ojousama');
  assert.deepStrictEqual(clickedDownloads, [{ href: 'blob:pet-export-1', download: 'neko-ojousama.codex-pet' }]);
  assert.deepStrictEqual(revokedUrls, ['blob:pet-export-1'], 'export Blob URL revoked');

  guideBtn.click();
  await new Promise((r) => setImmediate(r));
  assert.deepStrictEqual(plain(apiPostCalls[0]), { url: '/pet/open-guide', body: {} });
  assert.strictEqual(windowOpenCalls.length, 0, 'does not call window.open when backend succeeds');

  postImpl = async () => Promise.reject(new Error('offline'));
  guideBtn.click();
  await new Promise((r) => setImmediate(r));
  assert.strictEqual(windowOpenCalls.length, 1, 'falls back to window.open when backend fails');
  assert.strictEqual(windowOpenCalls[0].url, 'https://darkstarrd-dev.github.io/tinylab/pet-creation-guide/');
});

check('pet-overlay mounts multi-pet physics stage, routes double-click to PetChat.toggleForPet(id), renders bubbles via textContent, and pauses rAF when hidden', () => {
  const PetKit = require(path.join(__dirname, 'static/pet-kit'));
  const docListeners = new Map();
  const winListeners = new Map();
  const rafQueue = new Map();
  const canceledRafs = [];
  const toggledPetIds = [];
  const postedCalls = [];
  let nextRaf = 1;
  let docHidden = false;

  function addL(map, k, fn) { if (!map.has(k)) map.set(k, []); map.get(k).push(fn); }
  function rmL(map, k, fn) {
    const arr = map.get(k);
    if (!arr) return;
    const i = arr.indexOf(fn);
    if (i >= 0) arr.splice(i, 1);
  }
  function makeEl(tag) {
    const classes = new Set();
    const listeners = {};
    const attrs = {};
    const children = [];
    const el = {
      tagName: tag.toUpperCase(),
      id: '',
      style: {},
      dataset: {},
      children,
      parentNode: null,
      width: 0,
      height: 0,
      _text: '',
      _innerHTML: '',
      get className() { return Array.from(classes).join(' '); },
      set className(v) { classes.clear(); String(v || '').split(/\s+/).filter(Boolean).forEach((c) => classes.add(c)); },
      get textContent() { return this._text; },
      set textContent(v) { this._text = String(v == null ? '' : v); },
      get innerHTML() { return this._innerHTML; },
      set innerHTML(v) { throw new Error('innerHTML forbidden on pet overlay bubble/stage'); },
      classList: {
        add(c) { classes.add(c); },
        remove(c) { classes.delete(c); },
        contains(c) { return classes.has(c); },
        toggle(c, force) { const on = force === undefined ? !classes.has(c) : !!force; if (on) classes.add(c); else classes.delete(c); return on; }
      },
      setAttribute(k, v) { attrs[k] = String(v); },
      getAttribute(k) { return attrs[k]; },
      appendChild(ch) { ch.parentNode = this; children.push(ch); return ch; },
      remove() {
        if (this.parentNode) {
          const i = this.parentNode.children.indexOf(this);
          if (i >= 0) this.parentNode.children.splice(i, 1);
          this.parentNode = null;
        }
      },
      contains(target) { return target === this || children.some((c) => c.contains && c.contains(target)); },
      addEventListener(type, fn) { (listeners[type] = listeners[type] || []).push(fn); },
      removeEventListener(type, fn) {
        const arr = listeners[type];
        if (!arr) return;
        const i = arr.indexOf(fn);
        if (i >= 0) arr.splice(i, 1);
      },
      getContext() {
        return {
          save() {}, restore() {}, setTransform() {}, clearRect() {},
          translate() {}, scale() {}, beginPath() {}, ellipse() {}, fill() {},
          drawImage() {}, fillRect() {}
        };
      },
      _listeners: listeners
    };
    return el;
  }

  const body = makeEl('body');
  const document = {
    body,
    get hidden() { return docHidden; },
    get visibilityState() { return docHidden ? 'hidden' : 'visible'; },
    createElement: makeEl,
    getElementById(id) {
      function walk(node) {
        if (node.id === id) return node;
        for (const c of (node.children || [])) {
          const hit = walk(c);
          if (hit) return hit;
        }
        return null;
      }
      return walk(body);
    },
    addEventListener(type, fn) { addL(docListeners, type, fn); },
    removeEventListener(type, fn) { rmL(docListeners, type, fn); }
  };

  const dblCallbacks = [];
  let pointerDestroyCalls = 0;
  const overlayPet = Object.assign({}, Pet, {
    resolveRenderablePet(model) { return Promise.resolve({ url: model.url, sprite: null, detected: null }); },
    createPetPointerController(el, opts) {
      dblCallbacks.push({ id: el.dataset.instanceId, opts });
      return {
        getState: () => ({ dragging: false, hovering: false }),
        destroy() { pointerDestroyCalls++; }
      };
    }
  });

  const sandbox = {
    console, Math, Number, Array, Object, String, Boolean, Date, Map, Set, JSON, Promise, encodeURIComponent,
    setTimeout, clearTimeout, setInterval() { return 1; }, clearInterval() {},
    document,
    innerWidth: 1200,
    innerHeight: 800,
    devicePixelRatio: 1,
    performance: { now: () => 1000 },
    localStorage: { getItem: () => null, setItem() {} },
    PetKit,
    TinyLabPet: overlayPet,
    TinyLabPetSocialHost: require(path.join(__dirname, 'static/pet/pet-social-host.js')),
    PetChat: {
      on() {},
      toggleForPet(id) { toggledPetIds.push(id); },
      openForPet(id) { toggledPetIds.push('open:' + id); },
      isPetChatModalOpen: () => false
    },
    apiGet: () => Promise.resolve({ relations: {}, longTermNotes: [], recentMemories: [] }),
    apiPut: () => Promise.resolve({ relations: {}, longTermNotes: [], recentMemories: [] }),
    apiPost: (u, b) => { postedCalls.push({ u, b }); return Promise.resolve({}); },
    apiPatch: () => Promise.resolve({}),
    t: (k) => k,
    toast() {},
    requestAnimationFrame(cb) { const id = nextRaf++; rafQueue.set(id, cb); return id; },
    cancelAnimationFrame(id) { canceledRafs.push(id); rafQueue.delete(id); },
    addEventListener(type, fn) { addL(winListeners, type, fn); },
    removeEventListener(type, fn) { rmL(winListeners, type, fn); }
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  const overlaySrc = fs.readFileSync(path.join(__dirname, 'static/pet/pet-overlay.js'), 'utf8');
  vm.runInContext(overlaySrc, sandbox, { filename: 'pet-overlay.js' });

  sandbox.initPetOverlay();
  sandbox.__petApplySnapshot({
    baseAnimation: 'idle',
    builtinPets: [
      { id: 'builtin-neko-ojousama', label: 'Neko Ojousama', url: '/api/pet/assets/builtin-neko-ojousama/spritesheet.webp', mimeType: 'image/webp', kind: 'bundle', fileName: 'spritesheet.webp' }
    ],
    config: {
      enabled: true,
      visible: true,
      stageMode: 'ground',
      social: { autonomousEnabled: false, cooldownSec: 120, maxTurns: 3, memoryCompactAt: 12 },
      instances: [
        { id: 'inst-1', petId: 'builtin-neko-ojousama', name: 'Alpha', enabled: true, isPrimary: true, size: 120, position: { x: 400, y: 600 } },
        { id: 'inst-2', petId: 'builtin-neko-ojousama', name: 'Beta', enabled: true, isPrimary: false, size: 120, position: { x: 410, y: 600 } }
      ],
      customPets: []
    },
    instanceStates: {
      'inst-1': { baseAnimation: 'idle', activeRuns: 0, pendingApprovals: 0 },
      'inst-2': { baseAnimation: 'idle', activeRuns: 0, pendingApprovals: 0 }
    }
  });

  const stage = document.getElementById('tinylab-pet-stage');
  assert.ok(stage, '#tinylab-pet-stage mounted');
  assert.strictEqual(stage.children.length, 2, 'two active pet actor nodes mounted');
  assert.strictEqual(rafQueue.size, 1, 'single shared rAF loop started');

  // Double-click routes to PetChat.toggleForPet(instanceId)
  const cb2 = dblCallbacks.find((c) => c.id === 'inst-2');
  assert.ok(cb2, 'inst-2 pointer controller mounted');
  cb2.opts.onDoubleClick();
  assert.deepStrictEqual(toggledPetIds, ['inst-2'], 'double-click opens inst-2 dialogue window');

  // Dragging inst-1 onto inst-2 separates them with zero overlap
  const cb1 = dblCallbacks.find((c) => c.id === 'inst-1');
  cb1.opts.moveTo({ x: 410, y: 600 });
  const stateAfterDrag = sandbox.__petSocial.getStageState();
  const a1 = stateAfterDrag.actors.find((a) => a.id === 'inst-1').actor;
  const a2 = stateAfterDrag.actors.find((a) => a.id === 'inst-2').actor;
  assert.ok(Math.abs(a2.x - a1.x) >= 72 - 1e-3, 'dragged actor pushes peer away without overlapping');

  // Bubble uses textContent (innerHTML setter throws above)
  const orch = sandbox.__petSocial.getOrchestrator();
  assert.ok(orch && !orch.canRunAutonomous(), 'autonomous social disabled by default');

  // Edge alignment check: moving inst-1 flush to left edge stays flush after world.step(0)
  cb1.opts.moveTo({ x: 0, y: 600 });
  const leftEdgeState = sandbox.__petSocial.getStageState();
  const a1Edge = leftEdgeState.actors.find((a) => a.id === 'inst-1');
  assert.strictEqual(a1Edge.pos.x, 0, 'visual left edge stays at x=0');
  assert.ok(Math.abs(a1Edge.actor.x - 60) < 2, 'actor center aligns closely with visual left edge');

  // Hide document -> cancels rAF loop immediately
  docHidden = true;
  (docListeners.get('visibilitychange') || []).forEach((fn) => fn());
  assert.strictEqual(rafQueue.size, 0, 'rAF stopped when document is hidden');
  assert.ok(canceledRafs.length >= 1, 'cancelAnimationFrame called on hide');

  // Capture canvases before disabling pets
  const canvases = stage.children.map((node) => node.children.find((ch) => ch.tagName === 'CANVAS'));
  assert.strictEqual(canvases.length, 2, 'each pet actor owns a canvas');

  // Disabling all pets fully destroys stage DOM, zeroes canvases, and calls every pointerCtrl.destroy()
  sandbox.__petApplySnapshot({
    baseAnimation: 'idle',
    config: { enabled: false, visible: false, instances: [] },
    builtinPets: []
  });
  assert.strictEqual(document.getElementById('tinylab-pet-stage'), null, 'stage DOM removed when disabled');
  assert.strictEqual(pointerDestroyCalls, 2, 'all pointer controllers destroyed');
  assert.strictEqual(sandbox.__petSocial.getStageState().count, 0, 'all actors removed from stage');
  canvases.forEach((cv, idx) => {
    assert.strictEqual(cv.width, 0, 'canvas #' + idx + ' width zeroed');
    assert.strictEqual(cv.height, 0, 'canvas #' + idx + ' height zeroed');
  });

  // CSS stacking context guard: stage must not trap actors below .main (z-index:1) or PetChat (9200..9350)
  const css = fs.readFileSync(path.join(__dirname, 'static/style.css'), 'utf8');
  const stageBlock = (css.match(/\.tinylab-pet-stage\{[^}]*\}/) || [''])[0];
  const actorBlock = (css.match(/\.pet-actor-node\{[^}]*\}/) || [''])[0];
  const dockedBlock = (css.match(/\.pet-actor-node\.pet-chat-docked\{[^}]*\}/) || [''])[0];
  assert.ok(stageBlock.includes('position:static'), 'stage container must stay position:static (no stacking context trap)');
  assert.ok(!stageBlock.includes('position:fixed'), 'stage container must not use position:fixed without z-index');
  assert.ok(actorBlock.includes('position:fixed') && actorBlock.includes('z-index:45'), 'pet actor nodes sit at root z-index:45 above .main(1) and .top-header(20)');
  assert.ok(dockedBlock.includes('z-index:9400'), 'docked pet actors sit at root z-index:9400 above PetChat(9200..9350)');
});

Promise.all(pendingChecks).then(() => {
  if (failures > 0) {
    console.error('\n' + failures + ' check(s) FAILED');
    process.exit(1);
  }
  console.log('\nall desktop-pet frontend checks passed');
});
