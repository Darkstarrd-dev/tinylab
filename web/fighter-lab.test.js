// web/fighter-lab.test.js — Wiring contracts, i18n pairing, VM formatting & lifecycle tests.
// Run: node web/fighter-lab.test.js
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

const ROOT = path.resolve(__dirname, '..');
const read = (rel) => fs.readFileSync(path.join(ROOT, rel), 'utf8');

let passed = 0;
async function check(name, fn) {
  await fn();
  passed += 1;
  console.log('  PASS:', name);
}

(async () => {
console.log('Running fighter-lab tests...');

await check('1. Both index.html and index-nopg.html wire CSS, menu item, and script order', () => {
  for (const rel of ['web/static/index.html', 'web/static/index-nopg.html']) {
    const html = read(rel);
    assert.ok(html.includes('href="/style-fighter-lab.css"'), rel + ' missing style-fighter-lab.css');
    assert.ok(html.includes('data-demo-tool="fighterLab"'), rel + ' missing data-demo-tool="fighterLab"');
    const pkIdx = html.indexOf('src="/pet-kit/index.js"');
    const packIdx = html.indexOf('src="/demo-fighter-lab-pack.js"');
    const labIdx = html.indexOf('src="/demo-fighter-lab.js"');
    assert.ok(pkIdx >= 0 && packIdx > pkIdx && labIdx > packIdx, rel + ' script load order must be pet-kit/index.js -> demo-fighter-lab-pack.js -> demo-fighter-lab.js');
  }
});

await check('2. app-demo, app-router, app-ui-bridge, harness ui_control, and feature manifest wire fighterLab', () => {
  const appDemo = read('web/static/app-demo.js');
  assert.ok(appDemo.includes("id: 'fighterLab'"));
  assert.ok(appDemo.includes("labelKey: 'fighterLab'"));
  assert.ok(appDemo.includes("cleanupFighterLab"));
  assert.ok(appDemo.includes('FighterLab.render'));

  const appRouter = read('web/static/app-router.js');
  assert.ok(appRouter.includes("case 'fighterLab':"));
  assert.ok(appRouter.includes('cleanupFighterLab'));
  assert.ok(appRouter.includes("demoTool === 'fighterLab'"));

  const bridge = read('web/static/app-ui-bridge.js');
  assert.ok(bridge.includes("'fighterLab'"));

  const uiControl = read('internal/harness/ui_control.go');
  assert.ok(uiControl.includes('"fighterLab"'));

  const featureGo = read('internal/feature/feature.go');
  assert.ok(featureGo.includes('"style-fighter-lab.css"'));
  assert.ok(featureGo.includes('"demo-fighter-lab-pack.js"'));
  assert.ok(featureGo.includes('"demo-fighter-lab.js"'));
});

await check('3. i18n.js has paired en and cn entries for fighterLab and core flab* keys', () => {
  const src = read('web/static/i18n.js');
  const cnStart = src.indexOf('\n  cn: {');
  assert.ok(cnStart > 0, 'cn locale block not found');
  const enBlock = src.slice(0, cnStart);
  const cnBlock = src.slice(cnStart);

  const requiredKeys = [
    'fighterLab',
    'flabLayerHitbox', 'flabLayerHurtbox', 'flabLayerPushbox', 'flabLayerProjectiles',
    'flabLayerAnchor', 'flabLayerFrameBorder', 'flabLayerInputHud', 'flabLayerFrameBadge',
    'flabModeCombat', 'flabModePreview', 'flabOpenZip', 'flabOpenFolder',
    'flabTabSkills', 'flabTabDummy', 'flabTabHits', 'flabTabQa', 'flabTabTune',
    'flabCast', 'flabPreviewAnim', 'flabLoopCast', 'flabKeyRemap'
  ];
  for (const key of requiredKeys) {
    assert.ok(new RegExp('\\b' + key + '\\s*:').test(enBlock), 'en missing key: ' + key);
    assert.ok(new RegExp('\\b' + key + '\\s*:').test(cnBlock), 'cn missing key: ' + key);
  }
});

await check('4. No raw innerHTML injection or backend upload endpoints in Fighter Lab files', () => {
  for (const rel of ['web/static/demo-fighter-lab-pack.js', 'web/static/demo-fighter-lab.js']) {
    const src = read(rel);
    assert.ok(!/\.innerHTML\s*=/.test(src), rel + ' must not assign innerHTML');
    assert.ok(!/\/api\/pet\/import/.test(src), rel + ' must not upload to backend import endpoint');
    assert.ok(!/\b(POST|PUT|PATCH|DELETE)\b/.test(src.replace(/\/\/.*$/gm, '')), rel + ' must not perform backend mutating requests');
    assert.ok(!/\bapi(?:Post|Put|Patch|Delete)\b/.test(src), rel + ' must not call mutating api helpers');
  }
});

await check('5. VM sandbox: exports, notation/keyMap formatting, Phase 4 slot, and clean teardown', () => {
  const listeners = new Map();
  let rafSeq = 0;
  const activeRafs = new Set();
  const cancelledRafs = [];
  let revokeCalls = 0;

  function makeEl(tag) {
    const attrs = new Map();
    const classes = new Set();
    const node = {
      tagName: String(tag || 'DIV').toUpperCase(),
      className: '',
      textContent: '',
      value: '',
      type: '',
      hidden: false,
      checked: false,
      title: '',
      children: [],
      style: {},
      parentNode: null,
      firstChild: null,
      width: 800,
      height: 450,
      _listeners: [],
      classList: {
        add(c) { classes.add(c); },
        remove(c) { classes.delete(c); },
        toggle(c, f) { const on = f === undefined ? !classes.has(c) : !!f; if (on) classes.add(c); else classes.delete(c); return on; },
        contains(c) { return classes.has(c); }
      },
      setAttribute(k, v) { attrs.set(k, String(v)); },
      getAttribute(k) { return attrs.get(k); },
      appendChild(ch) {
        ch.parentNode = node;
        node.children.push(ch);
        node.firstChild = node.children[0] || null;
        return ch;
      },
      removeChild(ch) {
        const idx = node.children.indexOf(ch);
        if (idx >= 0) node.children.splice(idx, 1);
        ch.parentNode = null;
        node.firstChild = node.children[0] || null;
      },
      addEventListener(type, fn) { node._listeners.push({ type, fn }); },
      removeEventListener(type, fn) { node._listeners = node._listeners.filter((l) => !(l.type === type && l.fn === fn)); },
      querySelectorAll() { return []; },
      getBoundingClientRect() { return { width: 800, height: 450 }; },
      getContext() {
        return {
          save() {}, restore() {}, setTransform() {}, fillRect() {}, strokeRect() {},
          beginPath() {}, moveTo() {}, lineTo() {}, stroke() {}, fill() {}, arc() {},
          ellipse() {}, translate() {}, scale() {}, rotate() {}, drawImage() {},
          fillText() {}, strokeText() {}, setLineDash() {}, measureText() { return { width: 40 }; },
          createLinearGradient() { return { addColorStop() {} }; },
          createRadialGradient() { return { addColorStop() {} }; }
        };
      }
    };
    return node;
  }

  const bodyEl = makeEl('body');
  const storage = new Map();
  const sandbox = {
    console,
    Math,
    Date,
    Object,
    Array,
    Number,
    String,
    Boolean,
    JSON,
    Set,
    Map,
    Promise,
    Uint8Array,
    ArrayBuffer,
    TextDecoder,
    TextEncoder,
    Error,
    isFinite,
    encodeURIComponent,
    setTimeout,
    clearTimeout,
    devicePixelRatio: 1,
    document: {
      body: bodyEl,
      createElement: makeEl
    },
    localStorage: {
      getItem: (k) => storage.has(k) ? storage.get(k) : null,
      setItem: (k, v) => storage.set(k, String(v))
    },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, new Set());
      listeners.get(type).add(fn);
    },
    removeEventListener(type, fn) {
      if (listeners.has(type)) listeners.get(type).delete(fn);
    },
    requestAnimationFrame() {
      const id = ++rafSeq;
      activeRafs.add(id);
      return id;
    },
    cancelAnimationFrame(id) {
      activeRafs.delete(id);
      cancelledRafs.push(id);
    },
    fetch: async () => ({ ok: false, json: async () => null }),
    URL: {
      createObjectURL: () => 'blob:mock',
      revokeObjectURL: () => { revokeCalls += 1; }
    }
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;
  sandbox.PetKit = require(path.join(ROOT, 'web/static/pet-kit/index.js'));

  const ctx = vm.createContext(sandbox);
  vm.runInContext(read('web/static/demo-fighter-lab-pack.js'), ctx, { filename: 'demo-fighter-lab-pack.js' });
  vm.runInContext(read('web/static/demo-fighter-lab.js'), ctx, { filename: 'demo-fighter-lab.js' });

  // Wrap revokeAll to assert cleanup invokes it
  const origRevokeAll = sandbox.FighterLabPack.revokeAll;
  sandbox.FighterLabPack.revokeAll = function () {
    revokeCalls += 1;
    return origRevokeAll.apply(this, arguments);
  };

  assert.strictEqual(typeof sandbox.FighterLab.render, 'function');
  assert.strictEqual(typeof sandbox.FighterLab.cleanup, 'function');
  assert.strictEqual(typeof sandbox.renderFighterLab, 'function');
  assert.strictEqual(typeof sandbox.cleanupFighterLab, 'function');
  assert.ok(sandbox.__flab && typeof sandbox.__flab.formatNotation === 'function');
  assert.strictEqual(sandbox.__flab.LAYER_DEFS.length, 8);

  // Verify 3-format notation helpers
  const kmDefault = {
    up: ['KeyW'], down: ['KeyS'], left: ['KeyA'], right: ['KeyD'],
    LP: ['KeyU'], HP: ['KeyI'], LK: ['KeyJ'], HK: ['KeyK']
  };
  const qcf = { motion: '236', buttons: ['P'] };
  assert.strictEqual(sandbox.__flab.formatNotation(qcf), '236 + P');
  assert.strictEqual(sandbox.__flab.formatArrows(qcf), '↓ ↘ → + P');
  assert.strictEqual(sandbox.__flab.formatMappedKeys(qcf, kmDefault), 'S SD D + U/I');

  const kmCustom = Object.assign({}, kmDefault, { down: ['ArrowDown'], right: ['ArrowRight'], LP: ['KeyZ'], HP: ['KeyX'] });
  assert.strictEqual(sandbox.__flab.formatMappedKeys(qcf, kmCustom), '↓ ↓→ → + Z/X');

  const charge = { motion: '[4]6', buttons: ['P'] };
  assert.strictEqual(sandbox.__flab.formatNotation(charge), '[4]6 + P');
  assert.ok(sandbox.__flab.formatArrows(charge).includes('[←]→ + P'));
  assert.strictEqual(sandbox.__flab.formatMappedKeys(charge, kmDefault), '[A]→D + U/I');

  // Render and verify reserved Phase 4 mount slots
  const container = makeEl('div');
  sandbox.FighterLab.render(container);
  assert.ok(container.children.length === 1, 'Should mount .flab-root');
  assert.ok(activeRafs.size > 0, 'Should start rAF loop');
  assert.ok(listeners.get('keydown') && listeners.get('keydown').size >= 1, 'Should attach keydown listeners');
  assert.ok(listeners.get('resize') && listeners.get('resize').size >= 1, 'Should attach resize listener');

  function findByAttr(node, k, v) {
    if (node.getAttribute && node.getAttribute(k) === v) return node;
    for (const ch of (node.children || [])) {
      const hit = findByAttr(ch, k, v);
      if (hit) return hit;
    }
    return null;
  }
  assert.ok(findByAttr(container, 'data-flab-tab-slot', 'tune'), 'Phase 4 tab slot missing');
  assert.ok(findByAttr(container, 'data-flab-editor-slot', 'tune'), 'Phase 4 editor pane slot missing');

  // Simulate fullscreen flag then cleanup
  bodyEl.classList.add('flab-stage-fullscreen');
  sandbox.FighterLab.cleanup();
  assert.strictEqual(activeRafs.size, 0, 'cleanup must cancel all rAF handles');
  assert.ok(cancelledRafs.length >= 1, 'cancelAnimationFrame should be called');
  assert.strictEqual(listeners.get('keydown').size, 0, 'cleanup must remove all keydown listeners');
  assert.strictEqual(listeners.get('resize').size, 0, 'cleanup must remove resize listener');
  assert.ok(revokeCalls >= 1, 'cleanup must call FighterLabPack.revokeAll()');
  assert.strictEqual(bodyEl.classList.contains('flab-stage-fullscreen'), false, 'cleanup must exit fullscreen class');
  assert.strictEqual(container.children.length, 0, 'cleanup must clear container DOM');
});

await check('6. P0-1: selectDemoTool from currentPage="demo" (restored fighterLab) triggers cleanupFighterLab', () => {
  let cleaned = 0;
  let rendered = '';
  const navBtn = { textContent: '', setAttribute() {}, classList: { toggle() {} } };
  const pageContainer = { innerHTML: '', style: {}, classList: { remove() {}, add() {} }, querySelector() { return null; } };
  const navSandbox = {
    console,
    Array,
    Object,
    String,
    Boolean,
    Number,
    currentPage: 'demo',
    utilityActiveTool: 'editor',
    galleryActiveTool: 'gallery',
    utilityMenuOpen: false,
    galleryMenuOpen: false,
    demoMenuOpen: false,
    navGen: 0,
    currentProviderId: null,
    t: (k) => k,
    escapeHtml: (s) => String(s),
    setTimeout,
    clearTimeout,
    requestAnimationFrame: () => 1,
    document: {
      body: { classList: { contains: () => false, add() {} } },
      getElementById: (id) => (id === 'page-content' ? pageContainer : null),
      querySelector: (sel) => (sel.includes('demo') ? navBtn : null),
      querySelectorAll: () => [],
      addEventListener() {}
    },
    renderAssistantDemo: () => {},
    GameDesigner: { render: () => { rendered = 'design'; } },
    FighterLab: { render: () => { rendered = 'fighterLab'; }, cleanup: () => { cleaned += 1; } },
    cleanupFighterLab: () => { cleaned += 1; },
    cleanupGameDesigner: () => {}
  };
  navSandbox.window = navSandbox;
  const navCtx = vm.createContext(navSandbox);
  vm.runInContext(read('web/static/app-demo.js'), navCtx, { filename: 'app-demo.js' });
  vm.runInContext(read('web/static/app-router.js'), navCtx, { filename: 'app-router.js' });

  navSandbox.demoActiveTool = 'fighterLab';
  navSandbox.currentPage = 'demo';
  navSandbox.selectDemoTool('design');
  assert.ok(cleaned >= 1, 'cleanupFighterLab MUST run when switching from restored demo->fighterLab to design');
  assert.strictEqual(rendered, 'design');
  assert.strictEqual(navSandbox.demoActiveTool, 'design');
});

await check('7. P0-2 / P1-2 / P1-3 / P2-1 / P2-3: capture Escape, single-image QA, Full HP KO recovery, paused Cast, crouch/air notation', async () => {
  const winListeners = new Map();
  const docListeners = new Map();
  let shutdownCalled = 0;

  function addMap(map, type, fn, opts) {
    const cap = opts === true || (opts && opts.capture === true);
    if (!map.has(type)) map.set(type, []);
    map.get(type).push({ fn, capture: !!cap });
  }
  function remMap(map, type, fn, opts) {
    const cap = opts === true || (opts && opts.capture === true);
    if (!map.has(type)) return;
    map.set(type, map.get(type).filter((x) => !(x.fn === fn && x.capture === !!cap)));
  }
  function dispatchKey(ev) {
    let stoppedImmediate = false;
    let prevented = false;
    const e = Object.assign({
      preventDefault() { prevented = true; },
      stopPropagation() {},
      stopImmediatePropagation() { stoppedImmediate = true; }
    }, ev);
    for (const entry of (winListeners.get('keydown') || []).filter((x) => x.capture)) {
      entry.fn(e); if (stoppedImmediate) return { prevented, stoppedImmediate };
    }
    for (const entry of (docListeners.get('keydown') || []).filter((x) => x.capture)) {
      entry.fn(e); if (stoppedImmediate) return { prevented, stoppedImmediate };
    }
    for (const entry of (docListeners.get('keydown') || []).filter((x) => !x.capture)) {
      entry.fn(e); if (stoppedImmediate) return { prevented, stoppedImmediate };
    }
    for (const entry of (winListeners.get('keydown') || []).filter((x) => !x.capture)) {
      entry.fn(e); if (stoppedImmediate) return { prevented, stoppedImmediate };
    }
    return { prevented, stoppedImmediate };
  }

  function makeEl(tag) {
    const attrs = new Map();
    const classes = new Set();
    const listeners = new Map();
    const node = {
      tagName: String(tag || 'DIV').toUpperCase(),
      className: '',
      textContent: '',
      value: '',
      type: '',
      hidden: false,
      checked: false,
      children: [],
      style: {},
      parentNode: null,
      firstChild: null,
      width: 800,
      height: 450,
      classList: {
        add(c) { classes.add(c); },
        remove(c) { classes.delete(c); },
        toggle(c, f) { const on = f === undefined ? !classes.has(c) : !!f; if (on) classes.add(c); else classes.delete(c); return on; },
        contains(c) { return classes.has(c); }
      },
      setAttribute(k, v) { attrs.set(k, String(v)); },
      getAttribute(k) { return attrs.get(k); },
      appendChild(ch) { ch.parentNode = node; node.children.push(ch); node.firstChild = node.children[0] || null; return ch; },
      removeChild(ch) { const i = node.children.indexOf(ch); if (i >= 0) node.children.splice(i, 1); ch.parentNode = null; node.firstChild = node.children[0] || null; },
      addEventListener(t, f) { if (!listeners.has(t)) listeners.set(t, []); listeners.get(t).push(f); },
      removeEventListener(t, f) { if (listeners.has(t)) listeners.set(t, listeners.get(t).filter((x) => x !== f)); },
      click() { for (const f of (listeners.get('click') || [])) f({ target: node, preventDefault() {}, stopPropagation() {} }); },
      querySelectorAll() { return []; },
      getBoundingClientRect() { return { width: 800, height: 450 }; },
      getContext() {
        return {
          save() {}, restore() {}, setTransform() {}, fillRect() {}, strokeRect() {},
          beginPath() {}, moveTo() {}, lineTo() {}, stroke() {}, fill() {}, arc() {},
          ellipse() {}, translate() {}, scale() {}, rotate() {}, drawImage() {},
          fillText() {}, strokeText() {}, setLineDash() {}, measureText() { return { width: 40 }; },
          createLinearGradient() { return { addColorStop() {} }; },
          createRadialGradient() { return { addColorStop() {} }; }
        };
      }
    };
    return node;
  }
  function findText(node, text) {
    if (!node) return null;
    if (node.textContent === text) return node;
    for (const ch of (node.children || [])) {
      const hit = findText(ch, text);
      if (hit) return hit;
    }
    return null;
  }
  function findAttr(node, k, v) {
    if (!node) return null;
    if (node.getAttribute && node.getAttribute(k) === v) return node;
    for (const ch of (node.children || [])) {
      const hit = findAttr(ch, k, v);
      if (hit) return hit;
    }
    return null;
  }
  function collectText(node) {
    let out = node.textContent || '';
    for (const ch of (node.children || [])) out += ' ' + collectText(ch);
    return out;
  }

  const bodyEl = makeEl('body');
  let modalOpen = false;
  const sb = {
    console, Math, Date, Object, Array, Number, String, Boolean, JSON, Set, Map, Promise,
    Uint8Array, ArrayBuffer, TextDecoder, TextEncoder, Error, isFinite, encodeURIComponent,
    setTimeout, clearTimeout, devicePixelRatio: 1,
    document: {
      body: bodyEl,
      createElement: makeEl,
      addEventListener: (t, f, o) => addMap(docListeners, t, f, o),
      removeEventListener: (t, f, o) => remMap(docListeners, t, f, o)
    },
    localStorage: { getItem: () => null, setItem() {} },
    addEventListener: (t, f, o) => addMap(winListeners, t, f, o),
    removeEventListener: (t, f, o) => remMap(winListeners, t, f, o),
    requestAnimationFrame: () => 1,
    cancelAnimationFrame() {},
    fetch: async () => ({ ok: false, json: async () => null }),
    URL: { createObjectURL: () => 'blob:mock', revokeObjectURL() {} },
    topOpenModal: () => (modalOpen ? {} : null)
  };
  sb.window = sb;
  sb.globalThis = sb;
  sb.PetKit = require(path.join(ROOT, 'web/static/pet-kit/index.js'));
  const ctx = vm.createContext(sb);
  vm.runInContext(read('web/static/demo-fighter-lab-pack.js'), ctx, { filename: 'demo-fighter-lab-pack.js' });
  vm.runInContext(read('web/static/demo-fighter-lab.js'), ctx, { filename: 'demo-fighter-lab.js' });

  // Simulate app-shortcuts.js bubble listener on document
  addMap(docListeners, 'keydown', (e) => {
    if (e.key === 'Escape') shutdownCalled += 1;
  }, false);

  const container = makeEl('div');
  sb.FighterLab.render(container);
  await new Promise((r) => setTimeout(r, 15));

  // P2-3: crouchOnly / airOnly prefixes
  const km = sb.PetKit.InputCore.DEFAULT_KEY_MAPS['keyboard-p1'];
  assert.strictEqual(sb.__flab.formatNotation({ motion: '', buttons: ['LK'] }, { crouchOnly: true }), '2 + LK');
  assert.strictEqual(sb.__flab.formatArrows({ motion: '', buttons: ['LK'] }, { crouchOnly: true }), '↓ + LK');
  assert.strictEqual(sb.__flab.formatMappedKeys({ motion: '', buttons: ['LK'] }, km, { crouchOnly: true }), 'S + J');
  assert.strictEqual(sb.__flab.formatNotation({ motion: '', buttons: ['HP'] }, { airOnly: true }), 'j.HP');

  // P0-2: Fullscreen Escape must be intercepted before bubble shutdownServer listener
  const fsBtn = findText(container, 'Fullscreen');
  assert.ok(fsBtn);
  fsBtn.click();
  assert.strictEqual(bodyEl.classList.contains('flab-stage-fullscreen'), true);
  const escFs = dispatchKey({ key: 'Escape', code: 'Escape' });
  assert.strictEqual(escFs.stoppedImmediate, true);
  assert.strictEqual(bodyEl.classList.contains('flab-stage-fullscreen'), false);
  assert.strictEqual(shutdownCalled, 0, 'Fullscreen Escape must NOT trigger shutdownServer bubble handler');

  // P0-2: Remap modal Escape (non-capturing + capturing + topOpenModal yield)
  const remapBtn = findText(container, 'Key Remap');
  assert.ok(remapBtn);
  remapBtn.click();
  assert.ok(sb.__flab.getSession().remapModal);
  const lpBtn = findText(sb.__flab.getSession().remapModal, 'LP');
  assert.ok(lpBtn && lpBtn.parentNode);
  // Click action button to enter capturing state
  const kbItem = sb.__flab.getSession().remapModal.children[0].children[3].children[4];
  kbItem.click();
  assert.strictEqual(sb.__flab.getSession().remapCapturing, true);
  const escCap = dispatchKey({ key: 'Escape', code: 'Escape' });
  assert.strictEqual(escCap.stoppedImmediate, true);
  assert.strictEqual(sb.__flab.getSession().remapCapturing, false, 'First Esc cancels capture');
  assert.ok(sb.__flab.getSession().remapModal, 'Modal stays open after cancelling capture');
  assert.strictEqual(shutdownCalled, 0);

  modalOpen = true;
  const escSys = dispatchKey({ key: 'Escape', code: 'Escape' });
  assert.strictEqual(escSys.stoppedImmediate, false, 'Must yield Escape when system topOpenModal() is open');
  assert.ok(sb.__flab.getSession().remapModal);
  modalOpen = false;
  shutdownCalled = 0;

  const escModal = dispatchKey({ key: 'Escape', code: 'Escape' });
  assert.strictEqual(escModal.stoppedImmediate, true);
  assert.strictEqual(sb.__flab.getSession().remapModal, null);
  assert.strictEqual(shutdownCalled, 0, 'Remap modal Escape must NOT trigger shutdownServer bubble handler');

  // P1-2: Pack QA on builtin-tinylab (isSingleImage) reports 0 errors and no SHEET_FILE_MISSING
  const qaBtn = findAttr(container, 'data-flab-tab', 'qa');
  const qaPane = findAttr(container, 'data-flab-pane', 'qa');
  qaBtn.click();
  const qaText = collectText(qaPane);
  assert.ok(qaText.includes('Errors: 0'), 'Built-in single-image pet QA must report Errors: 0');
  assert.ok(!qaText.includes('SHEET_FILE_MISSING'), 'Built-in pet QA must not emit SHEET_FILE_MISSING');

  // P2-1: Paused Cast immediately syncs p1Clock animation
  const sess = sb.__flab.getSession();
  const pauseBtn = findText(container, 'Pause');
  pauseBtn.click();
  const castBtn = findText(container, 'Cast');
  castBtn.click();
  assert.strictEqual(sess.p1Clock.getState().requestedAnimation, sess.match.getState().p1.displayAnim);

  // P1-3: Full HP exits round_end/match_end and Reset Round resets match on match_end
  sess.match.setTrainingOptions({ autoRefillHp: false, fixedHp: 50 });
  const fighters = sess.match.getFighters();
  fighters.p2.hp = 1;
  sess.match.setDistancePreset('close');
  sess.match.forceSkill('p1', sess.p1Profile.skills[0].id, { ignoreMeter: true, allowInterrupt: true });
  for (let i = 0; i < 20; i++) sess.match.stepFrame({ rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] });
  assert.strictEqual(sess.match.getState().phase, 'round_end');
  const dummyTabBtn = findAttr(container, 'data-flab-tab', 'dummy');
  dummyTabBtn.click();
  const fullHpBtn = findText(container, 'Full HP');
  fullHpBtn.click();
  assert.strictEqual(sess.match.getState().phase, 'fighting', 'Full HP must restore fighting phase after KO');
  assert.strictEqual(sess.match.getState().p2.hp, sess.match.getState().p2.maxHp);

  // P1-3: Reset Round calls resetMatch() when phase === 'match_end'
  sess.match.setTrainingMode(false);
  const f2 = sess.match.getFighters();
  f2.p1.roundWins = 1;
  f2.p2.hp = 1;
  sess.match.setDistancePreset('close');
  sess.match.forceSkill('p1', sess.p1Profile.skills[0].id, { ignoreMeter: true, allowInterrupt: true });
  for (let i = 0; i < 20; i++) sess.match.stepFrame({ rawDir: 5, buttons: [] }, { rawDir: 5, buttons: [] });
  assert.strictEqual(sess.match.getState().phase, 'match_end');
  const resetRndBtn = findText(container, 'Reset Round');
  resetRndBtn.click();
  assert.strictEqual(sess.match.getState().phase, 'fighting');
  assert.strictEqual(sess.match.getState().p1.roundWins, 0, 'Reset Round in match_end must call resetMatch()');

  // Cleanup removes capture Escape listener cleanly
  sb.FighterLab.cleanup();
  const remainingDocCap = (docListeners.get('keydown') || []).filter((x) => x.capture);
  assert.strictEqual(remainingDocCap.length, 0, 'cleanup must remove capture-phase Escape listener');
});

console.log(`\nALL ${passed} fighter-lab tests PASSED`);
})().catch((err) => {
  console.error('TEST FAILED:', err);
  process.exit(1);
});
