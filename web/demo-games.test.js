// web/demo-games.test.js
// Zero-dependency Node behavioral test for the Demo Games plugin host
// (web/static/demo-games.js). Loads the REAL script in a VM sandbox and
// drives the exposed __dgames / TRGames seams — proving:
//   1. Registry contract: register validates id/launch, rejects duplicates.
//   2. Host adapter: saveState/loadState wire shapes, 404 -> null, URL
//      encoding, llmChat passthrough body.
//   3. Stop semantics: handles disposed via .dispose() (with .destroy(true)
//      fallback), disposal errors swallowed, testbed unpaused either way.
// Also guards the page wiring: script tags in both index variants, app.js
// render/cleanup calls, i18n keys (en+zh), the :has() CSS layout gate,
// removal of vendored Phaser, and the __ademo.setPaused seam.
//
// Run:  node web/demo-games.test.js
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
function pcheck(name, fn) {
  return Promise.resolve().then(fn).then(
    () => console.log('  ok  ' + name),
    (err) => { failures++; console.error('FAIL  ' + name + ': ' + (err && err.message)); }
  );
}

const STATIC = path.join(__dirname, 'static');
const src = fs.readFileSync(path.join(STATIC, 'demo-games.js'), 'utf8');

console.log('demo games wiring:');

check('both index variants load demo-games.js after assistant-demo.js', () => {
  for (const f of ['index.html', 'index-nopg.html']) {
    const html = fs.readFileSync(path.join(STATIC, f), 'utf8');
    const a = html.indexOf('<script src="/assistant-demo.js"></script>');
    const g = html.indexOf('<script src="/demo-games.js"></script>');
    assert.ok(a > 0, f + ' missing assistant-demo.js tag');
    assert.ok(g > a, f + ' missing demo-games.js tag (or wrong order)');
  }
});

check('app.js renders and cleans up the games section with the demo page', () => {
  const appDemo = fs.readFileSync(path.join(STATIC, 'app-demo.js'), 'utf8');
  const appRouter = fs.readFileSync(path.join(STATIC, 'app-router.js'), 'utf8');
  assert.ok(appDemo.includes("renderAssistantDemo(container)") && appDemo.includes("renderDemoGames(container)"), 'app-demo.js missing demo games render (shell)');
  assert.ok(appRouter.includes("typeof cleanupDemoGames === 'function') cleanupDemoGames();"), 'app-router.js missing demo games cleanup');
});

check('i18n defines demoGames* keys in en and zh', () => {
  const i18n = fs.readFileSync(path.join(STATIC, 'i18n.js'), 'utf8');
  for (const k of ['demoGamesTitle', 'demoGamesLaunch', 'demoGamesStop', 'demoGamesReload', 'demoGamesLoading', 'demoGamesEmpty', 'demoGamesLoadError']) {
    const n = i18n.split(k + ':').length - 1;
    assert.ok(n >= 2, k + ' defined ' + n + ' time(s), expected en+zh');
  }
});

check('style.css gates the two-panel demo layout behind :has(.dg-root)', () => {
  const css = fs.readFileSync(path.join(STATIC, 'style-demo.css'), 'utf8');
  assert.ok(css.includes('#page-content:has(.dg-root)'), 'style-demo.css missing :has(.dg-root) layout gate');
  assert.ok(css.includes('.dg-stage-wrap'), 'style-demo.css missing .dg-stage-wrap rule');
});

check('vendored Phaser directory is removed', () => {
  assert.strictEqual(fs.existsSync(path.join(STATIC, 'vendor/phaser')), false, 'vendor/phaser must be removed');
});

check('assistant-demo.js exposes the setPaused/isPaused seam', () => {
  const ad = fs.readFileSync(path.join(STATIC, 'assistant-demo.js'), 'utf8');
  assert.ok(ad.includes('setPaused: function (v) { ademoPaused = !!v; }'), 'missing setPaused seam');
  assert.ok(ad.includes('!ademoPaused'), 'ademoLoop does not honor ademoPaused');
});

// --- VM sandbox: real script, no DOM (load-time code touches only window) ---
const fetches = [];
function stubFetch(impl) {
  fetches.length = 0;
  return function (url, opts) {
    fetches.push({ url, opts });
    return impl(url, opts);
  };
}
const ctx = vm.createContext({ window: {}, console, fetch: null });
vm.runInContext(src, ctx, { filename: 'demo-games.js' });
const TR = ctx.window.TRGames;
const dg = ctx.window.__dgames;

check('__dgames exposes injectScript and removes loadPhaser', () => {
  assert.strictEqual(dg.loadPhaser, undefined, 'loadPhaser must be removed from __dgames seam');
  assert.ok(typeof dg.injectScript === 'function', 'injectScript missing from __dgames seam');
});

console.log('registry contract:');

check('register accepts a valid def and stores it', () => {
  TR.register({ id: 'alpha', title: 'Alpha', launch: function () {} });
  assert.ok(dg.registry.alpha, 'alpha not registered');
});

check('register rejects duplicate id', () => {
  assert.throws(() => TR.register({ id: 'alpha', launch: function () {} }), /duplicate id/);
});

check('register rejects invalid ids and missing launch', () => {
  for (const bad of ['', '../x', 'a b', 'x'.repeat(65)]) {
    assert.throws(() => TR.register({ id: bad, launch: function () {} }), /invalid id/, 'id ' + JSON.stringify(bad));
  }
  assert.throws(() => TR.register({ id: 'nolaunch' }), /launch must be a function/);
  assert.throws(() => TR.register(null), /must be an object/);
});

console.log('host adapter:');

async function hostTests() {
  const stage = { clientWidth: 960, clientHeight: 540 };

  await pcheck('makeHost reports stage geometry without phaser property', () => {
    ctx.window.PetKit = { VERSION: '0.4.0' };
    const host = dg.makeHost('alpha', stage);
    assert.strictEqual(host.container, stage);
    assert.strictEqual(host.width, 960);
    assert.strictEqual(host.height, 540);
    assert.strictEqual(host.phaser, undefined);
    assert.strictEqual(host.petKit, ctx.window.PetKit);
  });

  await pcheck('saveState PUTs JSON to the per-game endpoint', async () => {
    ctx.fetch = stubFetch(() => Promise.resolve({ ok: true }));
    const host = dg.makeHost('alpha', stage);
    await host.saveState({ best: 7 });
    assert.strictEqual(fetches.length, 1);
    assert.strictEqual(fetches[0].url, '/api/games/alpha/state');
    assert.strictEqual(fetches[0].opts.method, 'PUT');
    assert.strictEqual(fetches[0].opts.body, '{"best":7}');
  });

  await pcheck('loadState maps 404 to null and 200 to parsed JSON', async () => {
    const host = dg.makeHost('alpha', stage);
    ctx.fetch = stubFetch(() => Promise.resolve({ ok: false, status: 404 }));
    assert.strictEqual(await host.loadState(), null);
    ctx.fetch = stubFetch(() => Promise.resolve({ ok: true, status: 200, json: () => Promise.resolve({ best: 3 }) }));
    assert.deepStrictEqual(await host.loadState(), { best: 3 });
    assert.strictEqual(fetches[0].url, '/api/games/alpha/state');
  });

  await pcheck('petAssetUrl, getPetState, getPetManifest, getPetInstances, petKit and llmChat wire shapes', async () => {
    ctx.window.PetKit = { VERSION: '0.3.0' };
    const host = dg.makeHost('alpha', stage);
    assert.strictEqual(host.petKit, ctx.window.PetKit);
    assert.strictEqual(host.petAssetUrl('pet 1', 'main.webp'), '/api/pet/assets/pet%201/main.webp');
    ctx.fetch = stubFetch(() => Promise.resolve({ ok: true, json: () => Promise.resolve({ config: { petId: 'pet 1' } }) }));
    const petState = await host.getPetState();
    assert.deepStrictEqual(petState, { config: { petId: 'pet 1' } });
    assert.strictEqual(fetches[0].url, '/api/pet/state');
    const petInst = await host.getPetInstances();
    assert.deepStrictEqual(petInst, { config: { petId: 'pet 1' } });
    assert.strictEqual(fetches[1].url, '/api/pet/state');
    ctx.fetch = stubFetch(() => Promise.resolve({ ok: true, json: () => Promise.resolve({ combat: { archetype: 'shoto' } }) }));
    const manifest = await host.getPetManifest('builtin tinylab');
    assert.deepStrictEqual(manifest, { combat: { archetype: 'shoto' } });
    assert.strictEqual(fetches[0].url, '/api/pet/manifest/builtin%20tinylab');
    ctx.fetch = stubFetch(() => Promise.resolve({ ok: true, json: () => Promise.resolve({ choices: [] }) }));
    const out = await host.llmChat({ model: 'm1', messages: [{ role: 'user', content: 'hi' }] });
    assert.deepStrictEqual(out, { choices: [] });
    assert.strictEqual(fetches[0].url, '/v1/chat/completions');
    assert.strictEqual(fetches[0].opts.signal, undefined);
    const body = JSON.parse(fetches[0].opts.body);
    assert.deepStrictEqual(body, { model: 'm1', messages: [{ role: 'user', content: 'hi' }], stream: false });
    const fakeSignal = { aborted: false };
    await host.llmChat({ model: 'm2', messages: [{ role: 'user', content: 'ping' }], signal: fakeSignal });
    assert.strictEqual(fetches[1].opts.signal, fakeSignal);
  });

  await pcheck('launch injects game entry directly without Phaser and calls dispose on stop', async () => {
    const injected = [];
    let disposed = false;
    const pauses = [];
    const origDoc = ctx.document;
    const origT = ctx.t;
    ctx.t = (k) => k;
    ctx.window.__ademo = { setPaused: (v) => pauses.push(v) };
    ctx.document = {
      querySelector: () => null,
      head: {
        appendChild(s) {
          injected.push(s.src);
          TR.register({ id: 'native-demo', title: 'Native Demo', launch: () => ({ dispose() { disposed = true; } }) });
          s.onload();
        }
      },
      createElement() { return { src: '', onload: null, onerror: null }; }
    };
    const fakeStage = { clientWidth: 640, clientHeight: 360, innerHTML: '' };
    dg.setUi({ stage: fakeStage });
    try {
      dg.setGames([{ id: 'native-demo', title: 'Native Demo', entry: 'main.js', v: 42 }]);
      await dg.launch('native-demo');
      assert.strictEqual(injected.length, 1, 'expected exactly one injected script');
      assert.strictEqual(injected[0], '/games/native-demo/main.js?v=42');
      assert.strictEqual(injected.some((u) => u.includes('phaser.min.js')), false, 'must never inject phaser.min.js');
      assert.deepStrictEqual(pauses, [true]);
      dg.stop();
      assert.strictEqual(disposed, true, 'dispose() must be called on stop');
      assert.deepStrictEqual(pauses, [true, false]);
    } finally {
      ctx.document = origDoc;
      ctx.t = origT;
      dg.setUi(null);
    }
  });

  console.log('stop semantics:');

  await pcheck('stop prefers .dispose() and swallows disposal errors', () => {
    let disposed = false;
    let destroyed = false;
    const pauses = [];
    ctx.window.__ademo = { setPaused: (v) => pauses.push(v) };
    dg.setCurrent({ id: 'beta', handle: { dispose: () => { disposed = true; }, destroy: () => { destroyed = true; } } });
    TR.stop();
    assert.strictEqual(disposed, true);
    assert.strictEqual(destroyed, false);
    assert.strictEqual(dg.current(), null);
    assert.deepStrictEqual(pauses, [false]);
    dg.setCurrent({ id: 'gamma', handle: { dispose: () => { throw new Error('boom'); } } });
    dg.stop(); // must not throw
    assert.strictEqual(dg.current(), null);
  });

  await pcheck('stop falls back to .destroy(true) for legacy handles', () => {
    let destroyed = null;
    const pauses = [];
    ctx.window.__ademo = { setPaused: (v) => pauses.push(v) };
    dg.setCurrent({ id: 'alpha', handle: { destroy: (v) => { destroyed = v; } } });
    TR.stop();
    assert.strictEqual(destroyed, true);
    assert.strictEqual(dg.current(), null);
    assert.deepStrictEqual(pauses, [false]);
  });

  await pcheck('PetFighter and PetBeatEmUp switch multi-sheet sources via frame.sheet and drop Phaser', () => {
    for (const dir of ['PetFighter', 'PetBeatEmUp']) {
      const base = path.join(__dirname, 'games', dir);
      const manifest = JSON.parse(fs.readFileSync(path.join(base, 'game.json'), 'utf8'));
      assert.strictEqual(Object.prototype.hasOwnProperty.call(manifest, 'phaser'), false, dir + '/game.json must not declare phaser');
      const code = fs.readFileSync(path.join(base, 'main.js'), 'utf8');
      assert.strictEqual(/phaser/i.test(code), false, dir + '/main.js must not mention Phaser');
      assert.ok(code.includes('sheets'), dir + '/main.js must track multi-sheet metadata');
      assert.ok(code.includes('frame.sheet') || code.includes('fr.sheet'), dir + '/main.js must resolve active sheet from current frame');
    }
  });

  await pcheck('PetFighter & PetBeatEmUp default single-instance roster yields distinct P1/P2 and clean 13-skill rushdown/heavy variants', async () => {
    const PetKit = require(path.join(__dirname, 'static/pet-kit'));
    const realManifest = JSON.parse(fs.readFileSync(path.join(__dirname, 'static/pet/builtin/neko-ojousama/pet.json'), 'utf8'));
    const extras = {
      schemaVersion: realManifest.schemaVersion,
      description: realManifest.description,
      locomotion: realManifest.locomotion,
      persona: realManifest.persona,
      stats: realManifest.stats,
      combat: realManifest.combat,
      skills: realManifest.skills,
      rpg: realManifest.rpg
    };
    const spriteMeta = {
      frameWidth: 192, frameHeight: 208, columns: 8, rows: 9, sheetWidth: 1536, sheetHeight: 1872, fps: 8,
      defaultAnimation: 'idle', defaultSheet: 'base',
      sheets: {
        base: { fileName: 'spritesheet.webp', frameWidth: 192, frameHeight: 208, columns: 8, rows: 9, sheetWidth: 1536, sheetHeight: 1872, fps: 8 },
        combat: { fileName: 'sheet-1-combat.webp', frameWidth: 256, frameHeight: 256, columns: 8, rows: 32, sheetWidth: 2048, sheetHeight: 8192, fps: 12 }
      },
      animations: realManifest.animations
    };
    const defaultPetSnap = {
      builtinPets: [{
        id: 'builtin-neko-ojousama',
        label: 'Neko Ojousama',
        url: '/api/pet/assets/builtin-neko-ojousama/spritesheet.webp',
        mimeType: 'image/webp',
        kind: 'bundle',
        fileName: 'spritesheet.webp',
        sprite: spriteMeta
      }],
      config: {
        petId: 'builtin-neko-ojousama',
        customPets: [],
        instances: [{ id: 'default', petId: 'builtin-neko-ojousama', name: 'Neko Ojousama', isPrimary: true, enabled: true }]
      }
    };

    function makeGameDomHarness() {
      const registered = [];
      const mockCtx = {
        save() {}, restore() {}, clearRect() {}, fillRect() {}, strokeRect() {}, beginPath() {},
        moveTo() {}, lineTo() {}, arc() {}, ellipse() {}, fill() {}, stroke() {}, closePath() {},
        fillText() {}, measureText() { return { width: 20 }; }, translate() {}, scale() {}, rotate() {},
        setTransform() {}, setLineDash() {}, drawImage() {},
        createLinearGradient() { return { addColorStop() {} }; },
        createRadialGradient() { return { addColorStop() {} }; },
        filter: 'none'
      };
      function makeEl(tag) {
        const listeners = new Map();
        const el = {
          tagName: String(tag || 'div').toUpperCase(),
          className: '',
          textContent: '',
          value: '',
          type: '',
          style: {},
          dataset: {},
          children: [],
          options: [],
          width: 960,
          height: 540,
          clientWidth: 960,
          clientHeight: 540,
          parentNode: null,
          get innerHTML() { return ''; },
          set innerHTML(v) { if (v === '') { el.children = []; el.options = []; } },
          appendChild(c) {
            if (c) {
              c.parentNode = el;
              el.children.push(c);
              if (el.tagName === 'SELECT' && c.tagName === 'OPTION') el.options.push(c);
            }
            return c;
          },
          removeChild(c) { el.children = el.children.filter((x) => x !== c); return c; },
          setAttribute() {},
          addEventListener(type, fn) {
            if (!listeners.has(type)) listeners.set(type, []);
            listeners.get(type).push(fn);
          },
          removeEventListener(type, fn) {
            if (!listeners.has(type)) return;
            listeners.set(type, listeners.get(type).filter((x) => x !== fn));
          },
          dispatchEvent(type) {
            (listeners.get(type) || []).forEach((fn) => fn({ target: el }));
          },
          getContext() { return mockCtx; },
          getBoundingClientRect() { return { left: 0, top: 0, width: 960, height: 540 }; },
          querySelector() { return null; },
          querySelectorAll() { return []; },
          classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } }
        };
        return el;
      }
      const win = {
        console,
        Math,
        JSON,
        Object,
        Array,
        String,
        Number,
        Boolean,
        Date,
        Map,
        Set,
        Promise,
        RegExp,
        Error,
        parseInt,
        parseFloat,
        isFinite,
        isNaN,
        encodeURIComponent,
        setTimeout,
        clearTimeout,
        requestAnimationFrame() { return 1; },
        cancelAnimationFrame() {},
        addEventListener() {},
        removeEventListener() {},
        devicePixelRatio: 1,
        navigator: { getGamepads: () => [] },
        Image: function MockImage() {
          this.onload = null;
          this.onerror = null;
          this.naturalWidth = 128;
          this.naturalHeight = 128;
          Object.defineProperty(this, 'src', { set() {} });
        },
        TRGames: { register(def) { registered.push(def); } },
        document: {
          createElement: makeEl,
          createTextNode(t) { return { textContent: t }; },
          body: makeEl('body'),
          addEventListener() {},
          removeEventListener() {}
        }
      };
      win.window = win;
      win.globalThis = win;
      win.document = win.document;
      return { win, makeEl, registered };
    }

    const archRush = PetKit.Runtime.DEFAULT_ARCHETYPES.rushdown;
    const archHeavy = PetKit.Runtime.DEFAULT_ARCHETYPES.heavy;

    // 1) PetFighter: default single-instance must pick distinct P1 (shoto) vs P2 (noir rushdown) & clean 13-skill variants
    const pfH = makeGameDomHarness();
    const pfCtx = vm.createContext(pfH.win);
    vm.runInContext(fs.readFileSync(path.join(__dirname, 'games/PetFighter/main.js'), 'utf8'), pfCtx, { filename: 'PetFighter/main.js' });
    const pfContainer = pfH.makeEl('div');
    const pfHandle = pfH.registered[0].launch({
      container: pfContainer,
      petKit: PetKit,
      loadState: async () => null,
      saveState: async () => {},
      getPetState: async () => defaultPetSnap,
      getPetManifest: async (id) => (id === 'builtin-neko-ojousama' ? extras : null),
      petAssetUrl: (id, fn) => '/api/pet/assets/' + encodeURIComponent(id) + '/' + encodeURIComponent(fn)
    });
    await new Promise((r) => setTimeout(r, 25));
    const pfState = pfHandle.getState();
    assert.strictEqual(pfState.p1.archetype, 'shoto', 'PetFighter P1 defaults to shoto Neko Ojousama');
    assert.strictEqual(pfState.p2.archetype, 'rushdown', 'PetFighter P2 must auto-pick visually distinct rushdown Noir Ojousama');
    assert.notStrictEqual(pfState.p1.name, pfState.p2.name, 'PetFighter P1 and P2 display names must differ');

    const pfSelects = [];
    (function collect(node) {
      if (!node) return;
      if (node.tagName === 'SELECT') pfSelects.push(node);
      (node.children || []).forEach(collect);
    })(pfContainer);
    const p1Sel = pfSelects.find((s) => (s.options || []).some((o) => o.value === 'builtin-neko-ojousama:noir'));
    assert.ok(p1Sel, 'PetFighter toolbar select must expose noir variant');
    const p2Sel = pfSelects.find((s) => s !== p1Sel && (s.options || []).some((o) => o.value === 'builtin-neko-ojousama:crimson'));
    assert.ok(p2Sel, 'PetFighter P2 select must expose crimson variant');
    assert.strictEqual(p1Sel.value, 'builtin-neko-ojousama', 'P1 select value is base shoto');
    assert.strictEqual(p2Sel.value, 'builtin-neko-ojousama:noir', 'P2 select value is noir rushdown (not inst:default)');
    assert.strictEqual(pfHandle.match.getFighters().p2.maxHp, archRush.stats.maxHp, 'PetFighter Noir P2 must use rushdown maxHp');
    assert.strictEqual(pfHandle.match.getFighters().p2.profile.skills.length, 13, 'PetFighter Noir P2 must have exactly 13 skills');
    assert.ok(!pfHandle.match.getFighters().p2.profile.skills.some((s) => s.id.startsWith('shoto-')), 'PetFighter Noir P2 must not inherit shoto-* skills');
    assert.strictEqual(pfHandle.match.getFighters().p2.profile.stats.walkSpeed, archRush.stats.walkSpeed, 'PetFighter Noir P2 must use rushdown walkSpeed');
    assert.strictEqual(pfHandle.match.getFighters().p2.profile.combat.aiStyle.preferRange, archRush.combat.aiStyle.preferRange, 'PetFighter Noir P2 must use rushdown aiStyle');

    // Switch P2 to crimson (heavy) and verify clean heavy profile at runtime
    p2Sel.value = 'builtin-neko-ojousama:crimson';
    p2Sel.dispatchEvent('change');
    const pfP2Heavy = pfHandle.match.getFighters().p2;
    assert.strictEqual(pfP2Heavy.archetype, 'heavy');
    assert.strictEqual(pfP2Heavy.maxHp, archHeavy.stats.maxHp, 'PetFighter Crimson P2 must use heavy maxHp');
    assert.strictEqual(pfP2Heavy.profile.skills.length, 13, 'PetFighter Crimson P2 must have exactly 13 skills');
    assert.ok(!pfP2Heavy.profile.skills.some((s) => s.id.startsWith('shoto-')), 'PetFighter Crimson P2 must not inherit shoto-* skills');
    assert.strictEqual(pfP2Heavy.profile.stats.walkSpeed, archHeavy.stats.walkSpeed);
    assert.strictEqual(pfP2Heavy.profile.combat.aiStyle.preferRange, archHeavy.combat.aiStyle.preferRange);
    pfHandle.dispose();

    // 2) PetBeatEmUp: switch hero to noir/crimson variants and verify clean 13-skill profiles at runtime
    const beuH = makeGameDomHarness();
    const beuCtx = vm.createContext(beuH.win);
    vm.runInContext(fs.readFileSync(path.join(__dirname, 'games/PetBeatEmUp/main.js'), 'utf8'), beuCtx, { filename: 'PetBeatEmUp/main.js' });
    const beuContainer = beuH.makeEl('div');
    const beuHandle = beuH.registered[0].launch({
      container: beuContainer,
      petKit: PetKit,
      loadState: async () => null,
      saveState: async () => {},
      getPetState: async () => defaultPetSnap,
      getPetManifest: async (id) => (id === 'builtin-neko-ojousama' ? extras : null),
      petAssetUrl: (id, fn) => '/api/pet/assets/' + encodeURIComponent(id) + '/' + encodeURIComponent(fn)
    });
    await new Promise((r) => setTimeout(r, 25));
    const beuSelects = [];
    (function collect(node) {
      if (!node) return;
      if (node.tagName === 'SELECT') beuSelects.push(node);
      (node.children || []).forEach(collect);
    })(beuContainer);
    const heroSel = beuSelects.find((s) => (s.options || []).some((o) => o.value === 'builtin-neko-ojousama:noir'));
    assert.ok(heroSel, 'PetBeatEmUp hero select must expose noir variant');
    assert.ok(heroSel.options.some((o) => o.value === 'builtin-neko-ojousama:crimson'), 'PetBeatEmUp hero select must expose crimson variant');

    heroSel.value = 'builtin-neko-ojousama:noir';
    heroSel.dispatchEvent('change');
    const beuNoirHero = beuHandle.session.getActorById('player');
    assert.strictEqual(beuNoirHero.archetype, 'rushdown');
    assert.strictEqual(beuNoirHero.maxHp, Math.max(1000, archRush.stats.maxHp), 'PetBeatEmUp Noir hero keeps >=1000 floor over rushdown maxHp');
    assert.strictEqual(beuNoirHero.profile.skills.length, 13, 'PetBeatEmUp Noir hero must have exactly 13 skills');
    assert.ok(!beuNoirHero.profile.skills.some((s) => s.id.startsWith('shoto-')), 'PetBeatEmUp Noir hero must not inherit shoto-* skills');
    assert.strictEqual(beuNoirHero.profile.stats.walkSpeed, archRush.stats.walkSpeed);
    assert.strictEqual(beuNoirHero.profile.combat.aiStyle.preferRange, archRush.combat.aiStyle.preferRange);

    heroSel.value = 'builtin-neko-ojousama:crimson';
    heroSel.dispatchEvent('change');
    const beuHeavyHero = beuHandle.session.getActorById('player');
    assert.strictEqual(beuHeavyHero.archetype, 'heavy');
    assert.strictEqual(beuHeavyHero.maxHp, Math.max(1000, archHeavy.stats.maxHp), 'PetBeatEmUp Crimson hero must use heavy maxHp');
    assert.strictEqual(beuHeavyHero.profile.skills.length, 13, 'PetBeatEmUp Crimson hero must have exactly 13 skills');
    assert.ok(!beuHeavyHero.profile.skills.some((s) => s.id.startsWith('shoto-')), 'PetBeatEmUp Crimson hero must not inherit shoto-* skills');
    assert.strictEqual(beuHeavyHero.profile.stats.walkSpeed, archHeavy.stats.walkSpeed);
    assert.strictEqual(beuHeavyHero.profile.combat.aiStyle.preferRange, archHeavy.combat.aiStyle.preferRange);
    beuHandle.dispose();
  });

  await pcheck('stop is a no-op when nothing runs', () => {
    dg.stop();
    assert.strictEqual(dg.current(), null);
  });

  await pcheck('dgRenderSelect defaults custom-select label to first game when initial select is empty', () => {
    let rendered = null;
    let syncedId = null;
    const origRender = ctx.renderCustomSelectHtml;
    const origSync = ctx.syncCustomSelect;
    const origDoc = ctx.document;
    const fakeSel = { value: '', innerHTML: '', options: [], appendChild(o) { this.options.push(o); } };
    const fakeWrap = { innerHTML: '', querySelector(q) { if (q === '#dg-select') return fakeSel; return null; } };
    ctx.document = { createElement() { return { value: '', textContent: '' }; } };
    ctx.renderCustomSelectHtml = (wrapId, selId, opts, cur) => {
      rendered = { wrapId, selId, opts, cur };
      return '<div class="custom-select-wrapper"></div>';
    };
    ctx.syncCustomSelect = (el) => { syncedId = el === fakeSel ? fakeSel.value : null; };
    try {
      dg.setGames([
        { id: 'PetBeatEmUp', title: 'Pet BeatEmUp', version: '1.0.0' },
        { id: 'PetFighter', title: 'Pet Fighter', version: '1.0.0' }
      ]);
      dg.setUi({ select: fakeSel, selWrap: fakeWrap });
      dg.renderSelect();
      assert.strictEqual(rendered.cur, 'PetBeatEmUp', 'first load must select first game instead of blank string');
      assert.strictEqual(fakeSel.value, 'PetBeatEmUp');
      assert.strictEqual(syncedId, 'PetBeatEmUp');

      // Preserves valid selection across refresh
      fakeSel.value = 'PetFighter';
      dg.renderSelect();
      assert.strictEqual(rendered.cur, 'PetFighter', 'preserves existing valid selection');
    } finally {
      ctx.renderCustomSelectHtml = origRender;
      ctx.syncCustomSelect = origSync;
      ctx.document = origDoc;
      dg.setUi(null);
    }
  });

  console.log(failures ? ('FAILED: ' + failures + ' check(s)') : 'all checks passed');
  process.exit(failures ? 1 : 0);
}
hostTests();
