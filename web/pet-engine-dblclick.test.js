'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function makeEnv() {
  let nextId = 1;
  const timers = new Map();
  const fakeSetTimeout = (fn, ms) => {
    const id = nextId++;
    timers.set(id, { fn, ms });
    return id;
  };
  const fakeClearTimeout = (id) => {
    timers.delete(id);
  };
  const flushTimers = () => {
    const list = Array.from(timers.values());
    timers.clear();
    list.forEach((t) => t.fn());
  };

  const src = fs.readFileSync(path.join(__dirname, 'static/pet/pet-engine.js'), 'utf8');
  const sb = {
    console, Math, Number, Array, Object, String, Boolean, Date, Map,
    Uint8Array, Uint8ClampedArray, encodeURIComponent, JSON, Promise,
    setTimeout: fakeSetTimeout,
    clearTimeout: fakeClearTimeout,
  };
  sb.window = sb;
  sb.globalThis = sb;
  vm.createContext(sb);
  vm.runInContext(src, sb, { filename: 'pet-engine.js' });
  return { Pet: sb.TinyLabPet, timers, flushTimers };
}

function makeFakeElement() {
  const listeners = new Map();
  return {
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    removeEventListener(type, fn) {
      const arr = listeners.get(type) || [];
      listeners.set(type, arr.filter((x) => x !== fn));
    },
    dispatch(type, ev) {
      (listeners.get(type) || []).forEach((fn) => fn(ev));
    },
    setPointerCapture() {},
    releasePointerCapture() {},
    hasPointerCapture() { return false; },
  };
}

function tap(el, x = 10, y = 10) {
  el.dispatch('pointerdown', { button: 0, pointerId: 1, clientX: x, clientY: y, preventDefault() {} });
  el.dispatch('pointerup', { type: 'pointerup', button: 0, pointerId: 1, clientX: x, clientY: y });
}

test('single click waits for 230ms debounce then triggers onClick', () => {
  const { Pet, timers, flushTimers } = makeEnv();
  const el = makeFakeElement();
  let clicks = 0;
  let dblClicks = 0;

  Pet.createPetPointerController(el, {
    onClick: () => { clicks++; },
    onDoubleClick: () => { dblClicks++; },
  });

  tap(el);
  assert.equal(clicks, 0);
  assert.equal(dblClicks, 0);
  assert.equal(timers.size, 1);
  assert.equal(Array.from(timers.values())[0].ms, 230);

  flushTimers();
  assert.equal(clicks, 1);
  assert.equal(dblClicks, 0);
});

test('two taps within 230ms cancel single click and fire onDoubleClick immediately', () => {
  const { Pet, timers, flushTimers } = makeEnv();
  const el = makeFakeElement();
  let clicks = 0;
  let dblClicks = 0;

  Pet.createPetPointerController(el, {
    onClick: () => { clicks++; },
    onDoubleClick: () => { dblClicks++; },
  });

  tap(el);
  assert.equal(timers.size, 1);
  tap(el);
  assert.equal(timers.size, 0);
  assert.equal(dblClicks, 1);
  assert.equal(clicks, 0);
  flushTimers();
  assert.equal(clicks, 0);
});

test('drag movement never triggers click or double-click, and destroy clears pending timer', () => {
  const { Pet, timers, flushTimers } = makeEnv();
  const el = makeFakeElement();
  let clicks = 0;
  let dblClicks = 0;
  let drags = 0;

  const ctrl = Pet.createPetPointerController(el, {
    onClick: () => { clicks++; },
    onDoubleClick: () => { dblClicks++; },
    onDragEnd: () => { drags++; },
  });

  // 拖拽
  el.dispatch('pointerdown', { button: 0, pointerId: 1, clientX: 0, clientY: 0, preventDefault() {} });
  el.dispatch('pointermove', { pointerId: 1, clientX: 40, clientY: 0 });
  el.dispatch('pointerup', { type: 'pointerup', button: 0, pointerId: 1, clientX: 40, clientY: 0 });
  assert.equal(drags, 1);
  assert.equal(clicks, 0);
  assert.equal(dblClicks, 0);

  // 未触发定时器时卸载必须清理
  tap(el);
  assert.equal(timers.size, 1);
  ctrl.destroy();
  assert.equal(timers.size, 0);
  flushTimers();
  assert.equal(clicks, 0);
});

test('contextmenu, right-click, and pointercancel clear pending single-click debounce timer', () => {
  const { Pet, timers, flushTimers } = makeEnv();
  const el = makeFakeElement();
  let clicks = 0;

  Pet.createPetPointerController(el, {
    onClick: () => { clicks++; },
    onDoubleClick: () => {},
  });

  // contextmenu 取消单击定时器
  tap(el);
  assert.equal(timers.size, 1);
  el.dispatch('contextmenu', {});
  assert.equal(timers.size, 0);
  flushTimers();
  assert.equal(clicks, 0);

  // pointerdown button===2 取消单击定时器
  tap(el);
  assert.equal(timers.size, 1);
  el.dispatch('pointerdown', { button: 2, pointerId: 2, clientX: 10, clientY: 10 });
  assert.equal(timers.size, 0);

  // pointercancel 取消单击定时器
  tap(el);
  assert.equal(timers.size, 1);
  el.dispatch('pointercancel', { type: 'pointercancel', pointerId: 99 });
  assert.equal(timers.size, 0);
});
