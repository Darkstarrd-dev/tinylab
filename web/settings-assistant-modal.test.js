// web/settings-assistant-modal.test.js
// Zero-dependency Node behavioral test for the Assistant Advanced Mode settings
// hosted inside the Desktop Pet settings modal (web/static/settings/settings_pet.js),
// covering:
//   - Removal of legacy openAssistantModal/saveAssistantModal & settings_assistant.js
//   - openPetModal() async GET /settings hydration when window.__settings is empty
//   - SSE re-render isolation (persistent #pet-modal-adv-host preserves DOM identity,
//     trailing spaces, and cleared numeric inputs without blur/destruction)
//   - Custom select (renderCustomSelectHtml) integration + change event propagation
//   - browseAssistantWorkspaceRoot() + savePetAdvancedMode() PATCH shape & failure handling
//
// Run:  node web/settings-assistant-modal.test.js
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

function makeElement(tag) {
  const listeners = {};
  const attrs = {};
  let _innerHTML = '';
  let _textContent = '';
  const el = {
    tagName: String(tag || 'div').toUpperCase(),
    id: '',
    className: '',
    type: '',
    value: '',
    checked: false,
    disabled: false,
    readOnly: false,
    placeholder: '',
    title: '',
    min: '',
    max: '',
    step: '',
    dataset: {},
    style: {},
    children: [],
    classList: {
      _set: new Set(),
      add(c) { this._set.add(c); },
      remove(c) { this._set.delete(c); },
      contains(c) { return this._set.has(c); },
      toggle(c, on) { if (on === undefined ? !this._set.has(c) : on) this._set.add(c); else this._set.delete(c); }
    },
    get textContent() { return _textContent; },
    set textContent(v) {
      _textContent = String(v === undefined || v === null ? '' : v);
      if (_textContent === '') this.children = [];
    },
    get innerHTML() { return _innerHTML; },
    set innerHTML(v) {
      _innerHTML = String(v || '');
      this.children = [];
      // Parse key container ids used by openPetModal & renderCustomSelectHtml
      if (_innerHTML.includes('id="pet-modal-body"')) {
        const body = makeElement('div');
        body.id = 'pet-modal-body';
        this.appendChild(body);
        const closeBtn = makeElement('button');
        closeBtn.id = 'pet-modal-close-btn';
        this.appendChild(closeBtn);
      }
      const wrapMatch = _innerHTML.match(/<div[^>]*class="([^"]*custom-select-wrapper[^"]*)"[^>]*id="([^"]+)"/);
      const selMatch = _innerHTML.match(/<select[^>]*id="([^"]+)"[^>]*data-val="([^"]*)"/);
      if (wrapMatch && selMatch) {
        const wrap = makeElement('div');
        wrap.className = wrapMatch[1];
        wrap.id = wrapMatch[2];
        const sel = makeElement('select');
        sel.id = selMatch[1];
        sel.value = selMatch[2];
        wrap.appendChild(sel);
        this.appendChild(wrap);
      } else if (selMatch) {
        const sel = makeElement('select');
        sel.id = selMatch[1];
        sel.value = selMatch[2];
        this.appendChild(sel);
      }
    },
    appendChild(child) {
      if (child && typeof child === 'object') {
        child.parentNode = this;
        this.children.push(child);
      }
      return child;
    },
    setAttribute(k, v) { attrs[k] = String(v); },
    getAttribute(k) { return attrs[k]; },
    addEventListener(ev, fn) { (listeners[ev] = listeners[ev] || []).push(fn); },
    dispatchEvent(ev) {
      const name = typeof ev === 'string' ? ev : (ev && ev.type);
      (listeners[name] || []).forEach(fn => fn({ target: el, type: name }));
    },
    querySelector(sel) {
      if (sel.startsWith('#')) return findById(this, sel.slice(1));
      return null;
    }
  };
  return el;
}

function findById(node, id) {
  if (!node || typeof node !== 'object') return null;
  if (node.id === id) return node;
  for (const ch of (node.children || [])) {
    const hit = findById(ch, id);
    if (hit) return hit;
  }
  return null;
}

function hasClassRecursive(node, cls) {
  if (!node || typeof node !== 'object') return false;
  if (typeof node.className === 'string' && node.className.split(/\s+/).includes(cls)) return true;
  for (const ch of (node.children || [])) {
    if (hasClassRecursive(ch, cls)) return true;
  }
  return false;
}

function createHarness(opts) {
  opts = opts || {};
  const overlay = makeElement('div');
  overlay.id = 'modal-overlay';
  const modalBody = makeElement('div');
  modalBody.id = 'pet-modal-body';
  overlay.appendChild(modalBody);

  const apiCalls = [];
  const postCalls = [];
  const toasts = [];
  let serverSettings = opts.serverSettings || {
    assistant: {
      advancedMode: {
        enabled: true,
        workspaceRoot: 'C:/Work',
        shell: 'bash',
        defaultTimeoutSec: 90,
        stallTimeoutSec: 60,
        autoApproveReadOnlyShell: true,
        requireConfirmOnDestructive: true,
        allowOutsideWorkspace: false
      }
    }
  };
  let patchShouldFail = false;

  let lang = opts.lang || 'en';
  let customApiGet = typeof opts.apiGetImpl === 'function' ? opts.apiGetImpl : null;
  const documentStub = {
    documentElement: {
      getAttribute(k) { return k === 'data-lang' ? lang : null; },
      setAttribute(k, v) { if (k === 'data-lang') lang = String(v); }
    },
    createElement: makeElement,
    createTextNode(txt) { return { nodeType: 3, textContent: String(txt || '') }; },
    getElementById(id) { return findById(overlay, id); },
    querySelector() { return null; }
  };

  const sandbox = {
    document: documentStub,
    window: {
      __settings: opts.initialSettings !== undefined ? opts.initialSettings : serverSettings,
      __petStateSnapshot: opts.initialSnap || null
    },
    apiGet(url) {
      if (customApiGet) {
        const res = customApiGet(url);
        if (res !== undefined) return res;
      }
      if (url === '/settings') {
        if (typeof opts.settingsPromise === 'function') return opts.settingsPromise();
        return Promise.resolve(serverSettings);
      }
      if (url === '/pet/state') return Promise.resolve(opts.initialSnap || sampleSnap);
      if (url === '/models') return Promise.resolve({ models: [] });
      if (url === '/quickslots') return Promise.resolve({ quickslots: [] });
      return Promise.resolve({});
    },
    apiPatch(url, body) {
      apiCalls.push({ url, body });
      if (patchShouldFail) return Promise.reject(new Error('invalid workspaceRoot'));
      return Promise.resolve({ ok: true });
    },
    apiPost(url, body) {
      postCalls.push({ url, body });
      return Promise.resolve({ path: 'C:/Picked/Workspace' });
    },
    t(key) { return key; },
    toast(msg, kind) { toasts.push({ msg, kind }); },
    closeModalOverlay() {},
    escapeHtml(s) { return String(s || ''); },
    withLoading(btn, fn) { return fn(); },
    beginNativePickerLock() { return true; },
    endNativePickerLock() {},
    requestAnimationFrame(fn) { if (typeof fn === 'function') fn(); },
    setTimeout,
    clearTimeout,
    AbortController,
    Event: function(type) { this.type = type; },
    console,
  };
  if (opts.customMath) sandbox.Math = opts.customMath;
  if (opts.withCustomSelect) {
    sandbox._customSelectCalls = [];
    sandbox._syncSelectCalls = [];
    sandbox._rebuildSelectCalls = [];
    sandbox.renderCustomSelectHtml = function(wrapId, selId, options, currentVal) {
      sandbox._customSelectCalls.push({ wrapId, selId, options, currentVal });
      return '<div class="custom-select-wrapper" id="' + wrapId + '"><select id="' + selId + '" data-val="' + String(currentVal || '') + '"></select></div>';
    };
    sandbox.syncCustomSelect = function(el) {
      sandbox._syncSelectCalls.push(el && el.id ? el.id : el);
    };
    sandbox.rebuildCustomSelectOptions = function(wrapId, selId, options, currentVal) {
      sandbox._rebuildSelectCalls.push({ wrapId, selId, options, currentVal });
      const sel = documentStub.getElementById(selId);
      if (sel) sel.value = String(currentVal || '');
    };
  }
  if (opts.fetchImpl) {
    sandbox.fetch = opts.fetchImpl;
  }
  if (opts.withModelPicker) {
    sandbox._pickerOpts = null;
    sandbox.openPetModelPicker = function(pickerOpts) {
      sandbox._pickerOpts = pickerOpts;
    };
  }
  vm.createContext(sandbox);
  const PET_SRC = fs.readFileSync(path.join(__dirname, 'static/settings/settings_pet.js'), 'utf8');
  vm.runInContext(PET_SRC, sandbox, { filename: 'settings_pet.js' });
  return {
    sandbox,
    documentStub,
    apiCalls,
    postCalls,
    toasts,
    setPatchShouldFail(v) { patchShouldFail = !!v; }
  };
}

const MODAL_SRC = fs.readFileSync(path.join(__dirname, 'static/settings/settings_modal.js'), 'utf8');

const sampleSnap = {
  config: { enabled: true, visible: true, size: 180, petId: 'builtin-neko-ojousama', customPets: [] },
  baseAnimation: 'idle',
  builtinPets: [{ id: 'builtin-neko-ojousama', label: 'Neko Ojousama', url: '/api/pet/assets/builtin-neko-ojousama/spritesheet.webp', mimeType: 'image/webp', kind: 'bundle', fileName: 'spritesheet.webp' }]
};

(async () => {
  let failures = 0;
  async function check(name, fn) {
    try { await fn(); console.log('  ok  ' + name); }
    catch (err) { failures++; console.error('FAIL  ' + name + ': ' + (err && err.message)); }
  }

  console.log('Desktop Pet modal Advanced Mode behavioral tests:');

  await check('legacy openAssistantModal/saveAssistantModal removed from settings_modal.js', async () => {
    assert.ok(!MODAL_SRC.includes('function openAssistantModal'), 'openAssistantModal should be removed');
    assert.ok(!MODAL_SRC.includes('function saveAssistantModal'), 'saveAssistantModal should be removed');
    assert.ok(!fs.existsSync(path.join(__dirname, 'static/settings/settings_assistant.js')), 'settings_assistant.js should be deleted');
  });

  await check('openPetModal hydrates Advanced Mode from async GET /settings when window.__settings is initially empty', async () => {
    let resolveSettings;
    const settingsDeferred = new Promise(r => { resolveSettings = r; });
    const h = createHarness({
      initialSettings: {},
      initialSnap: sampleSnap,
      settingsPromise: () => settingsDeferred
    });

    await h.sandbox.openPetModal();
    // Before GET /settings resolves, defaults are shown.
    assert.strictEqual(h.documentStub.getElementById('settings-assistant-adv-enabled').checked, false);
    assert.strictEqual(h.documentStub.getElementById('settings-assistant-adv-workspace').value, '');

    // Resolve async GET /settings with real server config.
    resolveSettings({
      assistant: {
        advancedMode: {
          enabled: true,
          workspaceRoot: 'D:/ServerRepo',
          shell: 'bash',
          defaultTimeoutSec: 210,
          stallTimeoutSec: 75,
          autoApproveReadOnlyShell: false,
          requireConfirmOnDestructive: true,
          allowOutsideWorkspace: true
        }
      }
    });
    await new Promise(r => setTimeout(r, 10));

    assert.strictEqual(h.documentStub.getElementById('settings-assistant-adv-enabled').checked, true, 'async enabled applied');
    assert.strictEqual(h.documentStub.getElementById('settings-assistant-adv-workspace').value, 'D:/ServerRepo', 'async workspaceRoot applied');
    assert.strictEqual(h.documentStub.getElementById('settings-assistant-adv-shell').value, 'bash', 'async shell applied');
    assert.strictEqual(h.documentStub.getElementById('settings-assistant-adv-timeout').value, '210', 'async timeout applied');
    assert.strictEqual(h.documentStub.getElementById('settings-assistant-adv-stall').value, '75', 'async stall applied');
    assert.strictEqual(h.documentStub.getElementById('settings-assistant-adv-autoro').checked, false);
    assert.strictEqual(h.documentStub.getElementById('settings-assistant-adv-outside').checked, true);
  });

  await check('live SSE re-renders do not destroy #assistant-section-advanced or clobber in-progress edits', async () => {
    const h = createHarness({ initialSnap: sampleSnap });
    h.sandbox.renderPetModalBody(sampleSnap);
    const secBefore = h.documentStub.getElementById('assistant-section-advanced');
    assert.ok(secBefore, 'advancedMode section rendered');
    assert.ok(hasClassRecursive(secBefore, 'is-warning'), 'allowOutsideWorkspace uses warning class');

    const wsInp = h.documentStub.getElementById('settings-assistant-adv-workspace');
    const toInp = h.documentStub.getElementById('settings-assistant-adv-timeout');
    wsInp.value = 'C:/My Folder '; // trailing space while typing
    wsInp.dispatchEvent('input');
    toInp.value = ''; // user cleared field before typing new number
    toInp.dispatchEvent('input');

    // Simulate incoming SSE pet state update triggering renderPetModalBody.
    h.sandbox.renderPetModalBody(Object.assign({}, sampleSnap, { baseAnimation: 'running' }));
    const secAfter = h.documentStub.getElementById('assistant-section-advanced');
    assert.strictEqual(secAfter, secBefore, 'Advanced Mode DOM subtree must remain intact across SSE re-renders');
    assert.strictEqual(h.documentStub.getElementById('settings-assistant-adv-workspace').value, 'C:/My Folder ', 'trailing space preserved');
    assert.strictEqual(h.documentStub.getElementById('settings-assistant-adv-timeout').value, '', 'cleared numeric input not reset mid-typing');
  });

  await check('custom-select shell change, browseAssistantWorkspaceRoot, and savePetAdvancedMode PATCH shape + error handling', async () => {
    const h = createHarness({ initialSnap: sampleSnap, withCustomSelect: true });
    h.sandbox.renderPetModalBody(sampleSnap);

    // Simulate app.js selectCustomOption updating hidden select and dispatching change.
    const shEl = h.documentStub.getElementById('settings-assistant-adv-shell');
    assert.strictEqual(shEl.value, 'bash');
    shEl.value = 'powershell';
    shEl.dispatchEvent(new h.sandbox.Event('change'));

    h.documentStub.getElementById('settings-assistant-adv-timeout').value = '150';
    h.documentStub.getElementById('settings-assistant-adv-stall').value = '45';
    h.documentStub.getElementById('settings-assistant-adv-autoro').checked = false;
    h.documentStub.getElementById('settings-assistant-adv-outside').checked = true;

    await h.sandbox.browseAssistantWorkspaceRoot();
    assert.strictEqual(h.postCalls.length, 1, 'called /browse');
    assert.strictEqual(h.documentStub.getElementById('settings-assistant-adv-workspace').value, 'C:/Picked/Workspace');

    // Failed PATCH must not mutate window.__settings.assistant.advancedMode and must keep DOM edits.
    h.setPatchShouldFail(true);
    await h.sandbox.savePetAdvancedMode();
    assert.strictEqual(h.sandbox.window.__settings.assistant.advancedMode.workspaceRoot, 'C:/Work', 'failed PATCH must not corrupt cached settings');
    assert.strictEqual(h.documentStub.getElementById('settings-assistant-adv-workspace').value, 'C:/Picked/Workspace', 'DOM draft preserved after error');
    assert.ok(h.toasts.some(x => x.kind === 'error'), 'error toast emitted on failed PATCH');

    // Succeeding PATCH sends only advancedMode (no legacy actions/presets) and updates cache.
    h.setPatchShouldFail(false);
    h.apiCalls.length = 0;
    await h.sandbox.savePetAdvancedMode();
    assert.strictEqual(h.apiCalls.length, 1);
    assert.strictEqual(h.apiCalls[0].url, '/settings');
    assert.strictEqual('actions' in h.apiCalls[0].body.assistant, false, 'legacy actions not sent');
    assert.strictEqual('presets' in h.apiCalls[0].body.assistant, false, 'legacy presets not sent');
    const adv = h.apiCalls[0].body.assistant.advancedMode;
    assert.strictEqual(adv.enabled, true);
    assert.strictEqual(adv.workspaceRoot, 'C:/Picked/Workspace');
    assert.strictEqual(adv.shell, 'powershell');
    assert.strictEqual(adv.defaultTimeoutSec, 150);
    assert.strictEqual(adv.stallTimeoutSec, 45);
    assert.strictEqual(adv.autoApproveReadOnlyShell, false);
    assert.strictEqual(adv.requireConfirmOnDestructive, true);
    assert.strictEqual(adv.allowOutsideWorkspace, true);
    assert.strictEqual(h.sandbox.window.__settings.assistant.advancedMode.workspaceRoot, 'C:/Picked/Workspace');
  });

  await check('multi-instance personaPrompt edit survives SSE re-renders and resetMemory invokes API + cache invalidation', async () => {
    const multiSnap = {
      config: {
        enabled: true,
        visible: true,
        stageMode: 'ground',
        social: { autonomousEnabled: false, cooldownSec: 120, maxTurns: 3, memoryCompactAt: 12 },
        size: 180,
        petId: 'builtin-neko-ojousama',
        customPets: [],
        instances: [
          { id: 'default', petId: 'builtin-neko-ojousama', name: 'Alpha', enabled: true, isPrimary: true, size: 180, model: 'm1', personaPrompt: 'Initial', traits: { liveliness: 0.6, aggression: 0.4, sociability: 0.7, caution: 0.5 }, webSearchEnabled: false, harnessEnabled: true },
          { id: 'inst-2', petId: 'builtin-neko-ojousama', name: 'Beta', enabled: true, isPrimary: false, size: 160, model: 'm2', personaPrompt: 'Shy', traits: { liveliness: 0.8, aggression: 0.3, sociability: 0.9, caution: 0.4 }, webSearchEnabled: true, harnessEnabled: false }
        ]
      },
      baseAnimation: 'idle',
      builtinPets: [
        { id: 'builtin-neko-ojousama', label: 'Neko Ojousama', url: '/api/pet/assets/builtin-neko-ojousama/spritesheet.webp', mimeType: 'image/webp', kind: 'bundle', fileName: 'spritesheet.webp' }
      ]
    };
    const h = createHarness({ initialSnap: multiSnap });
    const resetCacheCalls = [];
    h.sandbox.window.__petSocial = {
      resetMemoryCache(id) { resetCacheCalls.push(id); }
    };
    h.sandbox.confirm = () => true;

    h.sandbox.renderPetModalBody(multiSnap);
    const taBefore = h.documentStub.getElementById('pet-inst-persona');
    assert.ok(taBefore, 'personaPrompt textarea rendered');
    taBefore.value = 'Drafting persona prompt ';
    taBefore.dispatchEvent('input');

    // Trigger SSE snapshot re-render -> editor DOM node & draft must survive intact
    h.sandbox.renderPetModalBody(Object.assign({}, multiSnap, { baseAnimation: 'running' }));
    const taAfter = h.documentStub.getElementById('pet-inst-persona');
    assert.strictEqual(taAfter, taBefore, 'instance editor textarea must not be rebuilt on SSE push');
    assert.strictEqual(taAfter.value, 'Drafting persona prompt ', 'in-progress personaPrompt edit preserved');

    // Reset memory calls POST /pet/instances/default/memory/reset and clears frontend memory cache
    await h.sandbox.resetSelectedInstanceMemory();
    assert.ok(h.postCalls.some(c => c.url === '/pet/instances/default/memory/reset'), 'called reset memory endpoint');
    assert.deepStrictEqual(resetCacheCalls, ['default'], 'invalidated frontend social memory cache');

    // Global bar must update in-place without destroying focused input even when _petGlobalDirty === false
    const cooldownBefore = h.documentStub.getElementById('pet-social-cooldown');
    assert.ok(cooldownBefore, 'cooldown input rendered');
    h.documentStub.activeElement = cooldownBefore;
    h.sandbox.renderPetModalBody(Object.assign({}, multiSnap, {
      config: Object.assign({}, multiSnap.config, {
        social: { autonomousEnabled: false, cooldownSec: 240, maxTurns: 3, memoryCompactAt: 12 }
      })
    }));
    const cooldownAfter = h.documentStub.getElementById('pet-social-cooldown');
    assert.strictEqual(cooldownAfter, cooldownBefore, 'global bar must not rebuild focused input on clean SSE update');
    assert.strictEqual(cooldownAfter.value, '120', 'focused input value preserved during SSE update');
    h.documentStub.activeElement = null;

    // Compact Now distinguishes no-op (<=3 memories) from actual compaction
    h.toasts.length = 0;
    let fakeCompactedAt = 0;
    h.sandbox.window.__petSocial.getMemoryManager = () => ({
      get: async () => ({ lastCompactedAt: fakeCompactedAt, recentMemories: [{ id: '1', summary: 'hi' }] }),
      compact: async () => ({ lastCompactedAt: fakeCompactedAt, recentMemories: [{ id: '1', summary: 'hi' }] })
    });
    await h.sandbox.compactSelectedInstanceMemory();
    assert.ok(h.toasts.some(x => x.msg === 'Not enough older memories to compact yet'), 'reports not-needed when no compaction occurred');
  });

  await check('Stage Mode, Appearance, and Combat Archetype use renderCustomSelectHtml, sync on SSE, and rebuild on customPets changes', async () => {
    const baseSnap = {
      config: {
        enabled: true,
        visible: true,
        stageMode: 'ground',
        social: { autonomousEnabled: false, cooldownSec: 120, maxTurns: 3, memoryCompactAt: 12 },
        size: 180,
        petId: 'builtin-neko-ojousama',
        customPets: [],
        instances: [
          { id: 'default', petId: 'builtin-neko-ojousama', name: 'Alpha', enabled: true, isPrimary: true, size: 180, model: '', personaPrompt: '', traits: { liveliness: 0.6, aggression: 0.4, sociability: 0.7, caution: 0.5 }, webSearchEnabled: false, harnessEnabled: true, combatArchetype: '' }
        ]
      },
      baseAnimation: 'idle',
      builtinPets: [
        { id: 'builtin-neko-ojousama', label: 'Neko Ojousama', url: '/api/pet/assets/builtin-neko-ojousama/spritesheet.webp', mimeType: 'image/webp', kind: 'bundle', fileName: 'spritesheet.webp' },
        { id: 'builtin-alt', label: 'Alt Companion', url: '/api/pet/assets/builtin-alt/spritesheet.webp', mimeType: 'image/webp', kind: 'bundle', fileName: 'spritesheet.webp' }
      ]
    };
    const h = createHarness({ initialSnap: baseSnap, withCustomSelect: true });
    h.sandbox.renderPetModalBody(baseSnap);

    const renderedSelectIds = h.sandbox._customSelectCalls.map(c => c.selId);
    assert.ok(renderedSelectIds.includes('pet-stage-mode-select'), 'stageMode uses renderCustomSelectHtml');
    assert.ok(renderedSelectIds.includes('pet-inst-petid'), 'appearance uses renderCustomSelectHtml');
    assert.ok(renderedSelectIds.includes('pet-inst-archetype'), 'combatArchetype uses renderCustomSelectHtml');
    assert.ok(renderedSelectIds.includes('settings-assistant-adv-shell'), 'shell uses renderCustomSelectHtml');

    // Stage Mode change triggers PATCH /pet/config
    const stageSel = h.documentStub.getElementById('pet-stage-mode-select');
    stageSel.value = 'free2d';
    stageSel.dispatchEvent(new h.sandbox.Event('change'));
    await new Promise(r => setTimeout(r, 5));
    assert.ok(h.apiCalls.some(c => c.url === '/pet/config' && c.body.stageMode === 'free2d'), 'stageMode change patches config');

    // Clean SSE update syncs visible custom select label
    h.sandbox._syncSelectCalls.length = 0;
    h.sandbox.renderPetModalBody(Object.assign({}, baseSnap, {
      config: Object.assign({}, baseSnap.config, { stageMode: 'ground' })
    }));
    assert.ok(h.sandbox._syncSelectCalls.includes('pet-stage-mode-select'), 'clean SSE update calls syncCustomSelect for stageMode');

    // Failed Stage Mode PATCH rolls back draft, hidden select value, and calls syncCustomSelect
    h.sandbox._syncSelectCalls.length = 0;
    h.setPatchShouldFail(true);
    stageSel.value = 'free2d';
    stageSel.dispatchEvent(new h.sandbox.Event('change'));
    await new Promise(r => setTimeout(r, 10));
    assert.strictEqual(stageSel.value, 'ground', 'failed Stage Mode PATCH rolls back hidden select');
    assert.ok(h.sandbox._syncSelectCalls.includes('pet-stage-mode-select'), 'failed Stage Mode PATCH calls syncCustomSelect');
    h.setPatchShouldFail(false);

    // Unchanged appearances do not rebuild; newly added custom pet triggers rebuildCustomSelectOptions
    h.sandbox._rebuildSelectCalls.length = 0;
    h.sandbox.renderPetModalBody(baseSnap);
    assert.strictEqual(h.sandbox._rebuildSelectCalls.length, 0, 'identical appearances skip rebuild');

    const withCustom = Object.assign({}, baseSnap, {
      config: Object.assign({}, baseSnap.config, {
        customPets: [{ id: 'cp-1', label: 'My "Quoted" Pet', fileName: 'sheet.png' }]
      })
    });
    h.sandbox.renderPetModalBody(withCustom);
    assert.strictEqual(h.sandbox._rebuildSelectCalls.length, 1, 'changed appearances trigger rebuildCustomSelectOptions');
    assert.strictEqual(h.sandbox._rebuildSelectCalls[0].wrapId, 'pet-inst-petid-wrap');
    assert.ok(h.sandbox._rebuildSelectCalls[0].options.some(o => o.value === 'cp-1' && o.label === 'My "Quoted" Pet'));

    // Select cp-1, then simulate transitional snapshot where cp-1 is gone from BOTH customPets and instance.petId
    const appSel = h.documentStub.getElementById('pet-inst-petid');
    appSel.value = 'cp-1';
    appSel.dispatchEvent(new h.sandbox.Event('change'));
    h.sandbox._rebuildSelectCalls.length = 0;
    const orphanSnap = Object.assign({}, baseSnap, {
      config: Object.assign({}, baseSnap.config, {
        customPets: [],
        instances: [Object.assign({}, baseSnap.config.instances[0], { petId: 'deleted-id-missing' })]
      })
    });
    h.sandbox.renderPetModalBody(orphanSnap);
    assert.strictEqual(h.sandbox._rebuildSelectCalls.length, 1, 'removed custom pet triggers rebuild');
    assert.strictEqual(h.sandbox._rebuildSelectCalls[0].currentVal, 'builtin-neko-ojousama', 'falls back to first available appearance');
    assert.strictEqual(appSel.value, 'builtin-neko-ojousama', 'hidden select synced to fallback appearance');

    // Switching appearance & archetype via hidden select change persists on Save Instance Settings
    appSel.value = 'builtin-alt';
    appSel.dispatchEvent(new h.sandbox.Event('change'));
    const archSel = h.documentStub.getElementById('pet-inst-archetype');
    archSel.value = 'rushdown';
    archSel.dispatchEvent(new h.sandbox.Event('change'));

    h.apiCalls.length = 0;
    await h.sandbox.saveSelectedPetInstance();
    assert.strictEqual(h.apiCalls.length, 1);
    assert.strictEqual(h.apiCalls[0].url, '/pet/instances/default');
    assert.strictEqual(h.apiCalls[0].body.petId, 'builtin-alt');
    assert.strictEqual(h.apiCalls[0].body.combatArchetype, 'rushdown');
  });

  await check('Personality Traits Random button updates all 4 traits uniformly on 0.05 grid', async () => {
    const traitSnap = {
      config: {
        enabled: true, visible: true, stageMode: 'ground',
        social: { autonomousEnabled: false, cooldownSec: 120, maxTurns: 3, memoryCompactAt: 12 },
        size: 180, petId: 'builtin-neko-ojousama', customPets: [],
        instances: [
          { id: 'default', petId: 'builtin-neko-ojousama', name: 'Alpha', enabled: true, isPrimary: true, size: 180, model: 'm1', personaPrompt: '', traits: { liveliness: 0.6, aggression: 0.4, sociability: 0.7, caution: 0.5 }, webSearchEnabled: false, harnessEnabled: true }
        ]
      },
      baseAnimation: 'idle',
      builtinPets: [{ id: 'builtin-neko-ojousama', label: 'Neko Ojousama', url: '/api/pet/assets/builtin-neko-ojousama/spritesheet.webp', mimeType: 'image/webp', kind: 'bundle', fileName: 'spritesheet.webp' }]
    };
    const samples = [0, 0.999999, 0.5, 0.24];
    let sampleIdx = 0;
    const customMath = Object.create(Math);
    customMath.random = () => samples[sampleIdx++ % samples.length];
    const h = createHarness({ initialSnap: traitSnap, customMath });
    h.sandbox.renderPetModalBody(traitSnap);
    const randBtn = h.documentStub.getElementById('pet-inst-traits-random-btn');
    assert.ok(randBtn, 'random traits button rendered');
    randBtn.click ? randBtn.click() : randBtn.dispatchEvent('click');

    const expectedByKey = { liveliness: 0, aggression: 1, sociability: 0.5, caution: 0.25 };
    ['liveliness', 'aggression', 'sociability', 'caution'].forEach(k => {
      const inp = h.documentStub.getElementById('pet-inst-trait-' + k);
      const lbl = h.documentStub.getElementById('pet-inst-trait-val-' + k);
      const v = parseFloat(inp.value);
      assert.strictEqual(v, expectedByKey[k], k + ' uses uniform 21-step mapping');
      assert.strictEqual(lbl.textContent, expectedByKey[k].toFixed(2), k + ' label matches value');
    });

    h.apiCalls.length = 0;
    await h.sandbox.saveSelectedPetInstance();
    assert.strictEqual(h.apiCalls.length, 1);
    ['liveliness', 'aggression', 'sociability', 'caution'].forEach(k => {
      assert.strictEqual(h.apiCalls[0].body.traits[k], expectedByKey[k], 'saved ' + k + ' matches randomized draft');
    });
  });

  await check('Persona Generator is gated by Instance Model, appends after blank line, supports empty seed (EN/CN), strips all <think> forms, and handles errors/races/timeout', async () => {
    const fetchCalls = [];
    let nextFetchHandler = null;
    let nextManifest = { persona: { systemPrompt: 'Manifest default persona' } };
    const genSnap = {
      config: {
        enabled: true, visible: true, stageMode: 'ground',
        social: { autonomousEnabled: false, cooldownSec: 120, maxTurns: 3, memoryCompactAt: 12 },
        size: 180, petId: 'builtin-neko-ojousama', customPets: [],
        instances: [
          { id: 'default', petId: 'builtin-neko-ojousama', name: 'Pip', enabled: true, isPrimary: true, size: 180, model: '', personaPrompt: 'Cheerful coding buddy', traits: { liveliness: 0.8, aggression: 0.1, sociability: 0.9, caution: 0.3 }, webSearchEnabled: false, harnessEnabled: true },
          { id: 'inst-2', petId: 'builtin-neko-ojousama', name: 'Mimi', enabled: true, isPrimary: false, size: 160, model: 'm2', personaPrompt: 'Quiet', traits: { liveliness: 0.3, aggression: 0.2, sociability: 0.4, caution: 0.8 }, webSearchEnabled: false, harnessEnabled: false }
        ]
      },
      baseAnimation: 'idle',
      builtinPets: [
        { id: 'builtin-neko-ojousama', label: 'Neko Ojousama', url: '/api/pet/assets/builtin-neko-ojousama/spritesheet.webp', mimeType: 'image/webp', kind: 'bundle', fileName: 'spritesheet.webp' }
      ]
    };
    const h = createHarness({
      initialSnap: genSnap,
      withModelPicker: true,
      apiGetImpl(url) {
        if (String(url).startsWith('/pet/manifest/')) return Promise.resolve(nextManifest);
        return undefined;
      },
      fetchImpl(url, opts) {
        fetchCalls.push({ url, opts, body: JSON.parse(opts.body) });
        return nextFetchHandler(url, opts);
      }
    });
    h.sandbox.window.__petStateSnapshot = genSnap;
    h.sandbox.renderPetModalBody(genSnap);

    // Disabled when no Instance Model selected + themed data-tooltip set on wrapper (for disabled hover)
    const genBtn = h.documentStub.getElementById('pet-inst-gen-persona-btn');
    const genTipWrap = h.documentStub.getElementById('pet-inst-gen-persona-tip-wrap');
    assert.ok(genBtn, 'Persona Generator button rendered');
    assert.ok(genTipWrap, 'Persona Generator tooltip wrapper rendered');
    assert.strictEqual(genBtn.disabled, true, 'disabled without model');
    assert.strictEqual(genTipWrap.getAttribute('data-tooltip'), 'Select an Instance Model first', 'missing-model tooltip set on wrapper');
    assert.strictEqual(genTipWrap.classList.contains('is-disabled'), true, 'wrapper reflects disabled cursor state');
    assert.strictEqual(genBtn.title, '', 'native title cleared to avoid double tooltip');

    // Selecting a model enables it immediately
    const pickBtn = h.documentStub.getElementById('pet-inst-model-btn');
    pickBtn.dispatchEvent('click');
    await new Promise(r => setTimeout(r, 5));
    assert.ok(h.sandbox._pickerOpts && typeof h.sandbox._pickerOpts.onSelect === 'function');
    h.sandbox._pickerOpts.onSelect('prov/test-model');
    assert.strictEqual(genBtn.disabled, false, 'enabled once model selected');
    assert.strictEqual(genTipWrap.getAttribute('data-tooltip'), 'Expand the Persona Prompt using the selected Instance Model', 'hint tooltip set when enabled');
    assert.strictEqual(genTipWrap.classList.contains('is-disabled'), false, 'wrapper clears disabled cursor state');

    // 1) Non-empty seed: strips paired <think>, handles array content, appends after one blank line
    nextFetchHandler = async () => ({
      ok: true,
      status: 200,
      async json() {
        return {
          choices: [{
            message: {
              content: [
                { type: 'text', text: '<think>planning...</think>\n' },
                { type: 'text', text: 'You love debugging late at night and cheering the user on.' }
              ]
            }
          }]
        };
      }
    });
    const ta = h.documentStub.getElementById('pet-inst-persona');
    ta.value = 'Cheerful coding buddy   \n';
    ta.dispatchEvent('input');
    genBtn.dispatchEvent('click');
    await new Promise(r => setTimeout(r, 15));

    assert.strictEqual(fetchCalls.length, 1);
    assert.strictEqual(fetchCalls[0].url, '/v1/chat/completions');
    assert.strictEqual(fetchCalls[0].body.model, 'prov/test-model');
    assert.strictEqual(fetchCalls[0].body.stream, false);
    assert.strictEqual(fetchCalls[0].body.max_tokens, 1024);
    assert.strictEqual('temperature' in fetchCalls[0].body, false, 'temperature omitted for model compatibility');
    assert.strictEqual(ta.value, 'Cheerful coding buddy\n\nYou love debugging late at night and cheering the user on.', 'generated content appended after one blank line');
    assert.strictEqual(ta.readOnly, false, 'textarea readOnly restored');
    assert.strictEqual(h.apiCalls.length, 0, 'not auto-saved');

    // 2) <think> edge cases: paired + unclosed trailing, orphan </think>, and pure unclosed <think>
    ta.value = '   ';
    ta.dispatchEvent('input');
    h.documentStub.documentElement.setAttribute('data-lang', 'cn');
    nextFetchHandler = async () => ({
      ok: true, status: 200,
      async json() { return { choices: [{ message: { content: '<think>a</think>Starter CN<think>truncated at max_tokens' } }] }; }
    });
    genBtn.dispatchEvent('click');
    await new Promise(r => setTimeout(r, 15));
    assert.ok(fetchCalls[fetchCalls.length - 1].body.messages[0].content.includes('in Chinese'), 'empty seed respects data-lang=cn');
    assert.strictEqual(ta.value, 'Starter CN', 'strips paired and unclosed trailing <think>');
    h.documentStub.documentElement.setAttribute('data-lang', 'en');

    nextFetchHandler = async () => ({
      ok: true, status: 200,
      async json() { return { choices: [{ message: { content: 'hidden reasoning</think>\nAfter close tag' } }] }; }
    });
    ta.value = '';
    ta.dispatchEvent('input');
    genBtn.dispatchEvent('click');
    await new Promise(r => setTimeout(r, 15));
    assert.strictEqual(ta.value, 'After close tag', 'drops orphan text before </think>');

    nextFetchHandler = async () => ({
      ok: true, status: 200,
      async json() { return { choices: [{ message: { content: '<think>never closed reasoning only' } }] }; }
    });
    h.toasts.length = 0;
    genBtn.dispatchEvent('click');
    await new Promise(r => setTimeout(r, 15));
    assert.strictEqual(ta.value, 'After close tag', 'pure unclosed <think> leaves prompt untouched');
    assert.ok(h.toasts.some(x => x.kind === 'error'), 'pure unclosed <think> reports error');

    // 3) Error variants: non-JSON 502, object error without message (no [object Object]), empty choices
    nextFetchHandler = async () => ({ ok: false, status: 502, async json() { throw new Error('not json'); } });
    h.toasts.length = 0;
    genBtn.dispatchEvent('click');
    await new Promise(r => setTimeout(r, 15));
    assert.strictEqual(ta.value, 'After close tag');
    assert.ok(h.toasts.some(x => x.kind === 'error'), 'non-JSON 502 emits error toast');

    nextFetchHandler = async () => ({ ok: false, status: 500, async json() { return { error: { code: 500 } }; } });
    h.toasts.length = 0;
    genBtn.dispatchEvent('click');
    await new Promise(r => setTimeout(r, 15));
    assert.strictEqual(ta.value, 'After close tag');
    assert.ok(h.toasts.every(x => !String(x.msg).includes('[object Object]')), 'never shows [object Object]');

    nextFetchHandler = async () => ({ ok: true, status: 200, async json() { return { choices: [] }; } });
    h.toasts.length = 0;
    genBtn.dispatchEvent('click');
    await new Promise(r => setTimeout(r, 15));
    assert.strictEqual(ta.value, 'After close tag', 'empty choices preserves prompt');

    // 4) cancelPersonaGeneration() immediately unlocks textarea and button
    let resolveStale;
    nextFetchHandler = () => new Promise(r => { resolveStale = r; });
    genBtn.dispatchEvent('click');
    await new Promise(r => setTimeout(r, 5));
    assert.strictEqual(genBtn.disabled, true, 'busy state disables button');
    assert.strictEqual(ta.readOnly, true, 'textarea readOnly while generating');
    h.sandbox.cancelPersonaGeneration();
    assert.strictEqual(ta.readOnly, false, 'cancel immediately unlocks textarea');
    assert.strictEqual(genBtn.disabled, false, 'cancel immediately re-enables button');
    assert.strictEqual(genBtn.textContent, 'Persona Generator', 'cancel restores button text');
    resolveStale({ ok: true, status: 200, async json() { return { choices: [{ message: { content: 'STALE REPLY' } }] }; } });
    await new Promise(r => setTimeout(r, 15));
    assert.strictEqual(ta.value, 'After close tag', 'stale reply discarded after cancel');

    // 5) Clicking Fill from Default Persona cancels in-flight generation so stale reply cannot overwrite it
    let resolveManifestRace;
    nextFetchHandler = () => new Promise(r => { resolveManifestRace = r; });
    genBtn.dispatchEvent('click');
    await new Promise(r => setTimeout(r, 5));
    h.documentStub.getElementById('pet-inst-load-persona-btn').dispatchEvent('click');
    await new Promise(r => setTimeout(r, 15));
    assert.strictEqual(ta.value, 'Manifest default persona', 'manifest persona filled');
    assert.strictEqual(ta.readOnly, false, 'unlocked after manifest cancel');
    resolveManifestRace({ ok: true, status: 200, async json() { return { choices: [{ message: { content: 'RACE OVERWRITE' } }] }; } });
    await new Promise(r => setTimeout(r, 15));
    assert.strictEqual(ta.value, 'Manifest default persona', 'stale reply did not overwrite manifest persona');

    // 6) Saving instance cancels in-flight generation and leaves rebuilt button unlocked
    let resolveSaveRace;
    nextFetchHandler = () => new Promise(r => { resolveSaveRace = r; });
    genBtn.dispatchEvent('click');
    await new Promise(r => setTimeout(r, 5));
    await h.sandbox.saveSelectedPetInstance();
    resolveSaveRace({ ok: true, status: 200, async json() { return { choices: [{ message: { content: 'POST SAVE' } }] }; } });
    await new Promise(r => setTimeout(r, 15));
    assert.strictEqual(h.documentStub.getElementById('pet-inst-gen-persona-btn').disabled, false, 'button unlocked after save');
    assert.strictEqual(h.documentStub.getElementById('pet-inst-persona').readOnly, false, 'textarea unlocked after save');

    // 7) Clearing model via picker cancels generation, disables button, and updates tooltip
    let resolveClearRace;
    nextFetchHandler = () => new Promise(r => { resolveClearRace = r; });
    genBtn.dispatchEvent('click');
    await new Promise(r => setTimeout(r, 5));
    h.sandbox._pickerOpts.onSelect('');
    assert.strictEqual(genBtn.disabled, true, 'cleared model disables button');
    assert.strictEqual(genTipWrap.getAttribute('data-tooltip'), 'Select an Instance Model first', 'cleared model updates wrapper tooltip');
    assert.strictEqual(ta.readOnly, false, 'clearing model unlocks textarea');
    resolveClearRace({ ok: true, status: 200, async json() { return { choices: [{ message: { content: 'AFTER CLEAR' } }] }; } });
    await new Promise(r => setTimeout(r, 15));
    assert.strictEqual(ta.value, 'Manifest default persona', 'stale reply ignored after clearing model');

    // 8) Switching instance chip aborts in-flight generation and ignores stale reply
    h.sandbox._pickerOpts.onSelect('prov/test-model');
    let resolveSwitchRace;
    let abortedOnSwitch = false;
    nextFetchHandler = (url, opts) => new Promise((r) => {
      if (opts.signal) opts.signal.addEventListener('abort', () => { abortedOnSwitch = true; });
      resolveSwitchRace = r;
    });
    genBtn.dispatchEvent('click');
    await new Promise(r => setTimeout(r, 5));
    const strip = h.documentStub.getElementById('pet-instance-strip');
    const chip2 = strip.children.find(c => c.dataset && c.dataset.instanceId === 'inst-2');
    assert.ok(chip2, 'inst-2 chip exists');
    chip2.dispatchEvent('click');
    await new Promise(r => setTimeout(r, 5));
    assert.strictEqual(abortedOnSwitch, true, 'switching instance aborts AbortController');
    resolveSwitchRace({ ok: true, status: 200, async json() { return { choices: [{ message: { content: 'WRONG PET' } }] }; } });
    await new Promise(r => setTimeout(r, 15));
    assert.strictEqual(h.documentStub.getElementById('pet-inst-persona').value, 'Quiet', 'inst-2 prompt untouched by stale reply');
    assert.strictEqual(h.documentStub.getElementById('pet-inst-persona').readOnly, false, 'inst-2 textarea unlocked');
    assert.strictEqual(h.documentStub.getElementById('pet-inst-gen-persona-btn').disabled, false, 'inst-2 button enabled');

    // 9) Timeout aborts request, emits error toast, and unlocks UI
    const origTimeout = h.sandbox.PET_PERSONA_GEN_TIMEOUT_MS;
    h.sandbox.PET_PERSONA_GEN_TIMEOUT_MS = 20;
    nextFetchHandler = (url, opts) => new Promise((resolve, reject) => {
      if (opts.signal) {
        opts.signal.addEventListener('abort', () => {
          const err = new Error('aborted');
          err.name = 'AbortError';
          reject(err);
        });
      }
    });
    h.toasts.length = 0;
    h.documentStub.getElementById('pet-inst-gen-persona-btn').dispatchEvent('click');
    await new Promise(r => setTimeout(r, 50));
    h.sandbox.PET_PERSONA_GEN_TIMEOUT_MS = origTimeout;
    assert.ok(h.toasts.some(x => x.kind === 'error'), 'timeout emits error toast');
    assert.strictEqual(h.documentStub.getElementById('pet-inst-persona').readOnly, false, 'timeout unlocks textarea');
    assert.strictEqual(h.documentStub.getElementById('pet-inst-gen-persona-btn').disabled, false, 'timeout re-enables button');
  });

  if (failures) { console.error('\n' + failures + ' check(s) FAILED'); process.exit(1); }
  console.log('\nall Desktop Pet Advanced Mode modal checks passed');
})();
