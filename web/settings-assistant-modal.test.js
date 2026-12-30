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
      const selMatch = _innerHTML.match(/<select[^>]*id="([^"]+)"[^>]*data-val="([^"]*)"/);
      if (selMatch) {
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

  const documentStub = {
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
    Event: function(type) { this.type = type; },
    console,
  };
  if (opts.withCustomSelect) {
    sandbox.renderCustomSelectHtml = function(wrapId, selId, options, currentVal) {
      return '<div class="custom-select-wrapper" id="' + wrapId + '"><select id="' + selId + '" data-val="' + String(currentVal || '') + '"></select></div>';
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
  config: { enabled: true, visible: true, size: 180, petId: 'builtin-tinylab', customPets: [] },
  baseAnimation: 'idle',
  builtinPets: [{ id: 'builtin-tinylab', label: 'TinyLab', url: '/pet/builtin-tinylab.svg' }]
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
        petId: 'builtin-tinylab',
        customPets: [],
        instances: [
          { id: 'default', petId: 'builtin-tinylab', name: 'Alpha', enabled: true, isPrimary: true, size: 180, model: 'm1', personaPrompt: 'Initial', traits: { liveliness: 0.6, aggression: 0.4, sociability: 0.7, caution: 0.5 }, webSearchEnabled: false, harnessEnabled: true },
          { id: 'inst-2', petId: 'builtin-neko', name: 'Beta', enabled: true, isPrimary: false, size: 160, model: 'm2', personaPrompt: 'Shy', traits: { liveliness: 0.8, aggression: 0.3, sociability: 0.9, caution: 0.4 }, webSearchEnabled: true, harnessEnabled: false }
        ]
      },
      baseAnimation: 'idle',
      builtinPets: [
        { id: 'builtin-tinylab', label: 'TinyLab', url: '/pet/builtin-tinylab.svg' },
        { id: 'builtin-neko', label: 'Neko', url: '/pet/builtin-neko.svg' }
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

  if (failures) { console.error('\n' + failures + ' check(s) FAILED'); process.exit(1); }
  console.log('\nall Desktop Pet Advanced Mode modal checks passed');
})();
