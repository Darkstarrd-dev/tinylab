// ===================== Desktop Pet Settings Modal =====================
// Provides the control UI for TinyLab's multi-pet ecosystem & Assistant companion:
//   - Persistent global & autonomous social control bar (#pet-modal-global-host)
//   - Persistent multi-instance editor & memory panel (#pet-modal-instances-host)
//     protected from high-frequency SSE re-renders so editing personaPrompt never blurs
//   - Live Assistant status readout, companion gallery, dynamic animation preview & imports
//   - Persistent Assistant Advanced Mode section (#pet-modal-adv-host)
'use strict';

async function toggleDesktopPet(enabled) {
  try {
    var snap = await apiPatch('/pet/config', { enabled: !!enabled });
    if (typeof window.__petApplySnapshot === 'function') window.__petApplySnapshot(snap);
    toast(enabled ? t('petEnabledOn') : t('petEnabledOff'), 'success');
  } catch (e) {
    toast(t('failed', [e.message]), 'error');
    var toggle = document.getElementById('pet-enabled-toggle');
    if (toggle) toggle.checked = !enabled;
  }
}

var _petModalModels = [];
var _petModalQuickSlots = [];
var _petModalModelsLoaded = false;
var _petModalGen = 0;

var _petModalAdvDraft = null;
var _petModalAdvDirty = false;

var _petGlobalDraft = null;
var _petGlobalDirty = false;

var _petSelectedInstanceId = '';
var _petInstDraft = null;
var _petInstDirty = false;
var _petInstRenderedId = '';
var _petMemoryState = { instanceId: '', loading: false, data: null };

var _petPreviewRenderer = null;
var _petPreviewPetId = '';
var _petPreviewAnimName = '';
var _petPreviewPaused = false;
var _petPreviewGen = 0;
var _petPreviewObserver = null;

var _petPersonaGenSeq = 0;
var _petPersonaGenAbort = null;
var _petPersonaGenTimer = null;
var _petPersonaGenBusy = false;
var PET_PERSONA_GEN_TIMEOUT_MS = 90000;

function trPet(key, fallback, args) {
  var val = '';
  if (typeof t === 'function') {
    val = args ? t(key, args) : t(key);
  }
  if (!val || val === key) val = fallback || key;
  if (Array.isArray(args)) {
    args.forEach(function(a, i) {
      val = val.replace('{' + i + '}', String(a == null ? '' : a));
    });
  }
  return val;
}

function destroyPetModalPreview() {
  _petPreviewGen += 1;
  if (_petPreviewRenderer) {
    try { _petPreviewRenderer.destroy(); } catch (_) {}
    _petPreviewRenderer = null;
  }
  if (_petPreviewObserver) {
    try { _petPreviewObserver.disconnect(); } catch (_) {}
    _petPreviewObserver = null;
  }
}

function cancelPersonaGeneration() {
  _petPersonaGenSeq += 1;
  if (_petPersonaGenTimer) {
    try { clearTimeout(_petPersonaGenTimer); } catch (_) {}
    _petPersonaGenTimer = null;
  }
  if (_petPersonaGenAbort) {
    try { _petPersonaGenAbort.abort(); } catch (_) {}
    _petPersonaGenAbort = null;
  }
  _petPersonaGenBusy = false;
  var ta = (typeof document !== 'undefined' && typeof document.getElementById === 'function')
    ? document.getElementById('pet-inst-persona')
    : null;
  if (ta) ta.readOnly = false;
  syncPersonaGeneratorButton();
}

function cleanupPetModalState() {
  _petModalGen += 1;
  cancelPersonaGeneration();
  window.__petModalOnSnapshot = null;
  _petModalAdvDraft = null;
  _petModalAdvDirty = false;
  _petGlobalDraft = null;
  _petGlobalDirty = false;
  _petInstDraft = null;
  _petInstDirty = false;
  _petInstRenderedId = '';
  _petMemoryState = { instanceId: '', loading: false, data: null };
  destroyPetModalPreview();
}

function openPetConfirmDialog(message) {
  return new Promise(function(resolve) {
    if (typeof document === 'undefined' || !document.body || typeof document.createElement !== 'function') {
      if (typeof confirm === 'function') {
        resolve(!!confirm(message));
      } else {
        resolve(true);
      }
      return;
    }
    var overlay = document.createElement('div');
    overlay.className = 'pet-confirm-overlay';
    overlay.setAttribute('role', 'dialog');
    overlay.setAttribute('aria-modal', 'true');

    var dlg = document.createElement('div');
    dlg.className = 'pet-confirm-dialog';
    var msgEl = document.createElement('div');
    msgEl.className = 'pet-confirm-message';
    msgEl.textContent = message;

    var actions = document.createElement('div');
    actions.className = 'pet-confirm-actions';

    var cancelBtn = document.createElement('button');
    cancelBtn.type = 'button';
    cancelBtn.className = 'btn btn-sm';
    cancelBtn.textContent = trPet('petCancel', 'Cancel');

    var okBtn = document.createElement('button');
    okBtn.type = 'button';
    okBtn.className = 'btn btn-sm btn-danger';
    okBtn.textContent = trPet('petConfirm', 'Confirm');

    function finish(ok) {
      if (typeof document.removeEventListener === 'function') {
        document.removeEventListener('keydown', onKey, true);
      }
      if (overlay.parentNode && typeof overlay.parentNode.removeChild === 'function') {
        try { overlay.parentNode.removeChild(overlay); } catch (_) {}
      } else if (typeof overlay.remove === 'function') {
        try { overlay.remove(); } catch (_) {}
      }
      resolve(!!ok);
    }

    function onKey(e) {
      if (e.key === 'Escape') {
        if (typeof e.preventDefault === 'function') e.preventDefault();
        if (typeof e.stopImmediatePropagation === 'function') e.stopImmediatePropagation();
        finish(false);
      }
    }

    cancelBtn.addEventListener('click', function() { finish(false); });
    okBtn.addEventListener('click', function() { finish(true); });
    overlay.addEventListener('click', function(ev) {
      if (ev.target === overlay) finish(false);
    });
    if (typeof document.addEventListener === 'function') {
      document.addEventListener('keydown', onKey, true);
    }

    actions.appendChild(cancelBtn);
    actions.appendChild(okBtn);
    dlg.appendChild(msgEl);
    dlg.appendChild(actions);
    overlay.appendChild(dlg);
    document.body.appendChild(overlay);
  });
}

var DEFAULT_BUILTIN_PET_ID = 'builtin-neko-ojousama';
var DEFAULT_BUILTIN_PET_URL = '/api/pet/assets/builtin-neko-ojousama/spritesheet.webp';
var PET_CREATION_GUIDE_URL = 'https://darkstarrd-dev.github.io/tinylab/pet-creation-guide/';

function getInstancesList(snap) {
  var cfg = (snap && snap.config) || {};
  if (Array.isArray(cfg.instances) && cfg.instances.length > 0) {
    return cfg.instances;
  }
  return [{
    id: 'default',
    petId: cfg.petId || DEFAULT_BUILTIN_PET_ID,
    name: '',
    enabled: true,
    isPrimary: true,
    size: cfg.size || 180,
    model: cfg.model || '',
    personaPrompt: '',
    traits: { liveliness: 0.6, aggression: 0.4, sociability: 0.7, caution: 0.5 },
    webSearchEnabled: false,
    harnessEnabled: true,
    combatArchetype: ''
  }];
}

function findInstanceById(snap, id) {
  var list = getInstancesList(snap);
  for (var i = 0; i < list.length; i++) {
    if (list[i].id === id) return list[i];
  }
  return list[0] || null;
}

function allAppearances(snap) {
  var out = [];
  var builtins = (snap && snap.builtinPets) || [];
  var customs = (snap && snap.config && snap.config.customPets) || [];
  builtins.forEach(function(b) {
    var sheetUrls = null;
    if (b.sprite && b.sprite.sheets && typeof b.sprite.sheets === 'object') {
      sheetUrls = {};
      Object.keys(b.sprite.sheets).forEach(function(k) {
        var sh = b.sprite.sheets[k];
        if (sh && sh.fileName) {
          sheetUrls[k] = '/api/pet/assets/' + encodeURIComponent(b.id) + '/' + encodeURIComponent(sh.fileName);
        }
      });
    }
    out.push({
      id: b.id,
      label: b.label || b.id,
      thumbUrl: b.url || (b.fileName ? ('/api/pet/assets/' + encodeURIComponent(b.id) + '/' + encodeURIComponent(b.fileName)) : DEFAULT_BUILTIN_PET_URL),
      sprite: b.sprite || null,
      sheetUrls: sheetUrls
    });
  });
  customs.forEach(function(cp) {
    var sheetUrls = null;
    if (cp.sprite && cp.sprite.sheets && typeof cp.sprite.sheets === 'object') {
      sheetUrls = {};
      Object.keys(cp.sprite.sheets).forEach(function(k) {
        var sh = cp.sprite.sheets[k];
        if (sh && sh.fileName) {
          sheetUrls[k] = '/api/pet/assets/' + encodeURIComponent(cp.id) + '/' + encodeURIComponent(sh.fileName);
        }
      });
    }
    out.push({
      id: cp.id,
      label: cp.label || cp.id,
      thumbUrl: '/api/pet/assets/' + encodeURIComponent(cp.id) + '/' + encodeURIComponent(cp.fileName),
      sprite: cp.sprite || null,
      sheetUrls: sheetUrls
    });
  });
  return out;
}

function appearanceById(snap, petId) {
  var list = allAppearances(snap);
  for (var i = 0; i < list.length; i++) {
    if (list[i].id === petId) return list[i];
  }
  return list[0] || { id: DEFAULT_BUILTIN_PET_ID, label: 'Neko Ojousama', thumbUrl: DEFAULT_BUILTIN_PET_URL, sprite: null, sheetUrls: null };
}

function appearanceThumbFor(snap, petId) {
  return appearanceById(snap, petId).thumbUrl || DEFAULT_BUILTIN_PET_URL;
}

function buildAppearanceThumbEl(item, size, extraClass, altText) {
  var Pet = (typeof window !== 'undefined' && window.TinyLabPet) ? window.TinyLabPet : null;
  var thumbStyle = (Pet && typeof Pet.getSpriteThumbStyle === 'function' && item && item.sprite)
    ? Pet.getSpriteThumbStyle({ url: item.thumbUrl, sprite: item.sprite, sheetUrls: item.sheetUrls }, size)
    : null;
  if (thumbStyle) {
    var div = document.createElement('div');
    div.className = (extraClass ? extraClass + ' ' : '') + 'pet-thumb-sprite';
    div.style.width = thumbStyle.width + 'px';
    div.style.height = thumbStyle.height + 'px';
    div.style.backgroundImage = 'url(' + JSON.stringify(thumbStyle.url) + ')';
    div.style.backgroundSize = thumbStyle.bgWidth + 'px ' + thumbStyle.bgHeight + 'px';
    div.style.backgroundPosition = thumbStyle.bgX + 'px ' + thumbStyle.bgY + 'px';
    if (typeof div.setAttribute === 'function') {
      div.setAttribute('role', 'img');
      div.setAttribute('aria-label', altText || (item && item.label) || '');
    }
    return div;
  }
  var img = document.createElement('img');
  if (extraClass) img.className = extraClass;
  img.src = (item && item.thumbUrl) || DEFAULT_BUILTIN_PET_URL;
  img.alt = altText !== undefined ? altText : ((item && item.label) || '');
  img.draggable = false;
  return img;
}

function normalizeGlobalDraft(cfg) {
  cfg = cfg && typeof cfg === 'object' ? cfg : {};
  var social = cfg.social && typeof cfg.social === 'object' ? cfg.social : {};
  var cooldown = parseInt(social.cooldownSec, 10);
  if (!(cooldown >= 30 && cooldown <= 3600)) cooldown = 120;
  var maxTurns = parseInt(social.maxTurns, 10);
  if (!(maxTurns >= 2 && maxTurns <= 6)) maxTurns = 3;
  var compactAt = parseInt(social.memoryCompactAt, 10);
  if (!(compactAt >= 6 && compactAt <= 32)) compactAt = 12;
  return {
    stageMode: cfg.stageMode === 'free2d' ? 'free2d' : 'ground',
    autonomousEnabled: social.autonomousEnabled === true,
    cooldownSec: String(cooldown),
    maxTurns: String(maxTurns),
    memoryCompactAt: String(compactAt)
  };
}

function normalizeInstDraft(inst) {
  inst = inst && typeof inst === 'object' ? inst : {};
  var tr = inst.traits && typeof inst.traits === 'object' ? inst.traits : {};
  function unit(v, fb) {
    var n = typeof v === 'number' && isFinite(v) ? v : fb;
    if (n < 0) n = 0;
    if (n > 1) n = 1;
    return n;
  }
  return {
    id: inst.id || 'default',
    petId: inst.petId || DEFAULT_BUILTIN_PET_ID,
    name: typeof inst.name === 'string' ? inst.name : '',
    enabled: inst.enabled !== false,
    isPrimary: !!inst.isPrimary,
    size: Math.min(360, Math.max(60, parseInt(inst.size, 10) || 180)),
    model: typeof inst.model === 'string' ? inst.model : '',
    personaPrompt: typeof inst.personaPrompt === 'string' ? inst.personaPrompt : '',
    traits: {
      liveliness: unit(tr.liveliness, 0.6),
      aggression: unit(tr.aggression, 0.4),
      sociability: unit(tr.sociability, 0.7),
      caution: unit(tr.caution, 0.5)
    },
    webSearchEnabled: !!inst.webSearchEnabled,
    harnessEnabled: inst.harnessEnabled !== undefined ? !!inst.harnessEnabled : !!inst.isPrimary,
    combatArchetype: (inst.combatArchetype === 'shoto' || inst.combatArchetype === 'rushdown' || inst.combatArchetype === 'heavy') ? inst.combatArchetype : ''
  };
}

function normalizePetAdvDraft(raw) {
  var adv = (raw && typeof raw === 'object') ? raw : {};
  var sh = typeof adv.shell === 'string' ? adv.shell.trim().toLowerCase() : 'auto';
  if (sh !== 'auto' && sh !== 'powershell' && sh !== 'bash') sh = 'auto';
  var timeout = parseInt(adv.defaultTimeoutSec, 10);
  if (!(timeout >= 5 && timeout <= 600)) timeout = 120;
  var stall = parseInt(adv.stallTimeoutSec, 10);
  if (!(stall >= 10 && stall <= 300)) stall = 90;
  return {
    enabled: !!adv.enabled,
    workspaceRoot: typeof adv.workspaceRoot === 'string' ? adv.workspaceRoot : '',
    shell: sh,
    defaultTimeoutSec: String(timeout),
    stallTimeoutSec: String(stall),
    autoApproveReadOnlyShell: adv.autoApproveReadOnlyShell !== false,
    requireConfirmOnDestructive: adv.requireConfirmOnDestructive !== false,
    allowOutsideWorkspace: !!adv.allowOutsideWorkspace
  };
}

function readPetAdvFromDom() {
  var enabledEl = document.getElementById('settings-assistant-adv-enabled');
  if (!enabledEl) return null;
  var wsEl = document.getElementById('settings-assistant-adv-workspace');
  var shEl = document.getElementById('settings-assistant-adv-shell');
  var toEl = document.getElementById('settings-assistant-adv-timeout');
  var stEl = document.getElementById('settings-assistant-adv-stall');
  var roEl = document.getElementById('settings-assistant-adv-autoro');
  var deEl = document.getElementById('settings-assistant-adv-reqdest');
  var outEl = document.getElementById('settings-assistant-adv-outside');
  return {
    enabled: !!enabledEl.checked,
    workspaceRoot: wsEl ? String(wsEl.value !== undefined && wsEl.value !== null ? wsEl.value : '') : '',
    shell: shEl ? String(shEl.value || 'auto') : 'auto',
    defaultTimeoutSec: toEl ? String(toEl.value !== undefined && toEl.value !== null ? toEl.value : '') : '',
    stallTimeoutSec: stEl ? String(stEl.value !== undefined && stEl.value !== null ? stEl.value : '') : '',
    autoApproveReadOnlyShell: roEl ? !!roEl.checked : true,
    requireConfirmOnDestructive: deEl ? !!deEl.checked : true,
    allowOutsideWorkspace: outEl ? !!outEl.checked : false
  };
}

function ensurePetModalContainers(body) {
  var live = document.getElementById('pet-modal-live-body');
  var globalHost = document.getElementById('pet-modal-global-host');
  var instHost = document.getElementById('pet-modal-instances-host');
  var advHost = document.getElementById('pet-modal-adv-host');
  if (
    !live || live.parentNode !== body ||
    !globalHost || globalHost.parentNode !== body ||
    !instHost || instHost.parentNode !== body ||
    !advHost || advHost.parentNode !== body
  ) {
    body.textContent = '';
    live = document.createElement('div');
    live.id = 'pet-modal-live-body';
    live.className = 'pet-modal-live-body';
    globalHost = document.createElement('div');
    globalHost.id = 'pet-modal-global-host';
    instHost = document.createElement('div');
    instHost.id = 'pet-modal-instances-host';
    advHost = document.createElement('div');
    advHost.id = 'pet-modal-adv-host';
    body.appendChild(globalHost);
    body.appendChild(instHost);
    body.appendChild(live);
    body.appendChild(advHost);
  }
  return { live: live, globalHost: globalHost, instHost: instHost, advHost: advHost };
}

function renderPetAdvancedModeHost() {
  var advHost = document.getElementById('pet-modal-adv-host');
  if (!advHost) return;
  advHost.textContent = '';
  advHost.appendChild(buildPetAdvancedModeSection());
}

async function refreshPetModalSettings(expectedGen) {
  try {
    var s = await apiGet('/settings');
    if (expectedGen !== undefined && expectedGen !== _petModalGen) return;
    if (s && typeof s === 'object' && !s.error) {
      window.__settings = Object.assign({}, window.__settings || {}, s);
      if (!_petModalAdvDirty) {
        _petModalAdvDraft = normalizePetAdvDraft(s.assistant && s.assistant.advancedMode);
        if (document.getElementById('pet-modal-adv-host')) {
          renderPetAdvancedModeHost();
        }
      }
    }
  } catch (_) {}
}

async function refreshPetModalModels() {
  try {
    var results = await Promise.all([
      apiGet('/models').catch(function() { return { models: [] }; }),
      apiGet('/quickslots').catch(function() { return { quickslots: [] }; })
    ]);
    _petModalModels = (results[0] && Array.isArray(results[0].models)) ? results[0].models : [];
    _petModalQuickSlots = (results[1] && Array.isArray(results[1].quickslots)) ? results[1].quickslots : [];
    _petModalModelsLoaded = true;
  } catch (e) {
    _petModalModelsLoaded = true;
  }
}

async function loadInstanceMemory(instanceId) {
  if (!instanceId) return;
  _petMemoryState = { instanceId: instanceId, loading: true, data: null };
  renderMemoryPanelOnly();
  try {
    var res = await apiGet('/pet/instances/' + encodeURIComponent(instanceId) + '/memory');
    if (_petMemoryState.instanceId !== instanceId) return;
    if (res && !res.error) {
      _petMemoryState = { instanceId: instanceId, loading: false, data: res };
    } else {
      _petMemoryState = { instanceId: instanceId, loading: false, data: { relations: {}, longTermNotes: [], recentMemories: [] } };
    }
  } catch (_) {
    if (_petMemoryState.instanceId !== instanceId) return;
    _petMemoryState = { instanceId: instanceId, loading: false, data: { relations: {}, longTermNotes: [], recentMemories: [] } };
  }
  renderMemoryPanelOnly();
}

async function openPetModal(opts) {
  opts = opts && typeof opts === 'object' ? opts : {};
  var snap = window.__petStateSnapshot;
  if (!snap || !snap.config) {
    snap = await apiGet('/pet/state');
    if (snap && !snap.error && typeof window.__petApplySnapshot === 'function') {
      window.__petApplySnapshot(snap);
    }
  }
  if (!snap || snap.error) {
    toast(t('failed', [(snap && snap.error) || 'unavailable']), 'error');
    return;
  }

  var overlay = document.getElementById('modal-overlay');
  if (!overlay) return;

  overlay.innerHTML =
    '<div class="modal pet-settings-modal">' +
      '<div class="modal-title">' + escapeHtml(t('desktopPet')) + '</div>' +
      '<div class="modal-body" id="pet-modal-body"></div>' +
      '<div class="modal-footer">' +
        '<button type="button" class="btn btn-primary" id="pet-modal-close-btn">' + escapeHtml(t('close')) + '</button>' +
      '</div>' +
    '</div>';

  cleanupPetModalState();
  var myModalGen = _petModalGen;
  var closeBtn = document.getElementById('pet-modal-close-btn');
  if (closeBtn) {
    closeBtn.addEventListener('click', function() {
      cleanupPetModalState();
      closeModalOverlay();
    });
  }

  if (typeof MutationObserver === 'function') {
    var modalWasShown = overlay.classList.contains('show');
    _petPreviewObserver = new MutationObserver(function() {
      var isShown = overlay.classList.contains('show');
      if (isShown) modalWasShown = true;
      if (!document.getElementById('pet-modal-body') || (modalWasShown && !isShown)) {
        cleanupPetModalState();
      }
    });
    _petPreviewObserver.observe(overlay, { attributes: true, attributeFilter: ['class'], childList: true });
  }

  window.__petModalOnSnapshot = function(nextSnap) {
    if (!document.getElementById('pet-modal-body')) {
      cleanupPetModalState();
      return;
    }
    renderPetModalBody(nextSnap);
  };

  var targetInst = opts.selectInstanceId ? findInstanceById(snap, opts.selectInstanceId) : findInstanceById(snap, _petSelectedInstanceId);
  _petSelectedInstanceId = targetInst ? targetInst.id : 'default';
  _petInstDraft = targetInst ? normalizeInstDraft(targetInst) : null;
  _petGlobalDraft = normalizeGlobalDraft(snap.config);
  _petModalAdvDirty = false;
  var initialAdv = (window.__settings && window.__settings.assistant && window.__settings.assistant.advancedMode) || {};
  _petModalAdvDraft = normalizePetAdvDraft(initialAdv);

  renderPetModalBody(snap);
  loadInstanceMemory(_petSelectedInstanceId);
  refreshPetModalModels().then(function() {
    if (myModalGen === _petModalGen && document.getElementById('pet-modal-body')) {
      renderPetModalBody(window.__petStateSnapshot || snap);
    }
  });
  refreshPetModalSettings(myModalGen);
  requestAnimationFrame(function() { overlay.classList.add('show'); });
}

function petStateLabel(stateName) {
  var map = {
    waiting: 'petStateWaiting',
    running: 'petStateRunning',
    failed: 'petStateFailed',
    review: 'petStateReview',
    waving: 'petStateWaving',
    idle: 'petStateIdle'
  };
  if (map[stateName]) return t(map[stateName]);
  return stateName || t('petStateIdle');
}

function addPetToggleRow(container, id, label, desc, checked, disabled, onChange) {
  var row = document.createElement('div');
  row.className = 'pet-control-row';
  var textCol = document.createElement('div');
  textCol.className = 'pet-control-text';
  var lblEl = document.createElement('div');
  lblEl.className = 'pet-control-label';
  lblEl.textContent = label;
  var descEl = document.createElement('div');
  descEl.className = 'pet-control-desc muted';
  descEl.textContent = desc;
  textCol.appendChild(lblEl);
  textCol.appendChild(descEl);

  var sw = document.createElement('label');
  sw.className = 'toggle-switch';
  var inp = document.createElement('input');
  inp.type = 'checkbox';
  inp.id = id;
  inp.checked = checked;
  inp.disabled = !!disabled;
  inp.addEventListener('change', function() { onChange(inp.checked, inp); });
  var slider = document.createElement('span');
  slider.className = 'toggle-slider';
  sw.appendChild(inp);
  sw.appendChild(slider);

  row.appendChild(textCol);
  row.appendChild(sw);
  container.appendChild(row);
  return inp;
}

function createPetSelectControl(wrapperId, selectId, options, selectedValue, onChange, hostClass) {
  var list = Array.isArray(options) ? options : [];
  if (typeof renderCustomSelectHtml === 'function') {
    var host = document.createElement('div');
    if (hostClass) host.className = hostClass;
    host.innerHTML = renderCustomSelectHtml(wrapperId, selectId, list, selectedValue);
    var hiddenSel = host.querySelector ? host.querySelector('#' + selectId) : null;
    if (hiddenSel && typeof onChange === 'function') {
      hiddenSel.addEventListener('change', function() { onChange(hiddenSel.value, hiddenSel); });
    }
    return { el: host, selectEl: hiddenSel };
  }
  var sel = document.createElement('select');
  sel.id = selectId;
  sel.className = 'form-input';
  if (hostClass) sel.className += ' ' + hostClass;
  list.forEach(function(opt) {
    var o = document.createElement('option');
    o.value = opt.value;
    o.textContent = opt.label;
    if (String(selectedValue) === String(opt.value)) o.selected = true;
    sel.appendChild(o);
  });
  sel.value = selectedValue;
  if (typeof onChange === 'function') {
    sel.addEventListener('change', function() { onChange(sel.value, sel); });
  }
  return { el: sel, selectEl: sel };
}

function appearanceSelectOptions(snap) {
  return allAppearances(snap).map(function(item) {
    return { value: item.id, label: item.label };
  });
}

function syncAppearanceSelectOptions(snap) {
  var appOptions = appearanceSelectOptions(snap);
  var sig = JSON.stringify(appOptions);
  var targetVal = _petInstDraft ? _petInstDraft.petId : '';
  var hasTarget = appOptions.some(function(o) { return String(o.value) === String(targetVal); });
  if (!hasTarget && snap) {
    var curInst = findInstanceById(snap, _petSelectedInstanceId);
    if (curInst && curInst.petId && appOptions.some(function(o) { return String(o.value) === String(curInst.petId); })) {
      targetVal = curInst.petId;
      if (_petInstDraft) _petInstDraft.petId = targetVal;
    } else if (appOptions.length > 0) {
      targetVal = appOptions[0].value;
      if (_petInstDraft) _petInstDraft.petId = targetVal;
    }
  }
  var appWrap = document.getElementById('pet-inst-petid-wrap');
  if (appWrap) {
    if (appWrap.dataset && appWrap.dataset.optionsSig === sig) return;
    if (appWrap.dataset) appWrap.dataset.optionsSig = sig;
    if (typeof rebuildCustomSelectOptions === 'function') {
      rebuildCustomSelectOptions('pet-inst-petid-wrap', 'pet-inst-petid', appOptions, targetVal);
      return;
    }
  }
  var appSel = document.getElementById('pet-inst-petid');
  if (appSel && appSel.tagName === 'SELECT') {
    if (appSel.dataset && appSel.dataset.optionsSig === sig) return;
    if (appSel.dataset) appSel.dataset.optionsSig = sig;
    appSel.textContent = '';
    appOptions.forEach(function(opt) {
      var o = document.createElement('option');
      o.value = opt.value;
      o.textContent = opt.label;
      if (String(targetVal) === String(opt.value)) o.selected = true;
      appSel.appendChild(o);
    });
    appSel.value = targetVal;
  }
}

// ===================== Global & Social Controls Host =====================

function renderGlobalHost(globalHost, snap) {
  if (!globalHost) return;
  var cfg = (snap && snap.config) || {};
  var enabled = !!cfg.enabled;
  var visible = cfg.visible !== false;

  if (!_petGlobalDraft) _petGlobalDraft = normalizeGlobalDraft(cfg);

  // 只要 #pet-modal-global-bar 已挂载，无论是否脏状态均就地同步控件值且跳过聚焦元素，避免高频 SSE 销毁输入框失焦
  var existingBar = document.getElementById('pet-modal-global-bar');
  if (existingBar && existingBar.parentNode === globalHost) {
    var activeEl = (typeof document !== 'undefined' && document.activeElement) ? document.activeElement : null;
    var enEl = document.getElementById('pet-modal-enabled');
    var visEl = document.getElementById('pet-modal-visible');
    if (enEl && enEl !== activeEl) enEl.checked = enabled;
    if (visEl) {
      if (visEl !== activeEl) visEl.checked = visible;
      visEl.disabled = !enabled;
    }
    if (!_petGlobalDirty) {
      _petGlobalDraft = normalizeGlobalDraft(cfg);
      var modeEl = document.getElementById('pet-stage-mode-select');
      var autoEl = document.getElementById('pet-social-autonomous');
      var cdEl = document.getElementById('pet-social-cooldown');
      var mtEl = document.getElementById('pet-social-maxturns');
      var caEl = document.getElementById('pet-social-compactat');
      if (modeEl && modeEl !== activeEl) {
        modeEl.value = _petGlobalDraft.stageMode;
        if (typeof syncCustomSelect === 'function') syncCustomSelect(modeEl);
      }
      if (autoEl && autoEl !== activeEl) autoEl.checked = !!_petGlobalDraft.autonomousEnabled;
      if (cdEl && cdEl !== activeEl) cdEl.value = String(_petGlobalDraft.cooldownSec);
      if (mtEl && mtEl !== activeEl) mtEl.value = String(_petGlobalDraft.maxTurns);
      if (caEl && caEl !== activeEl) caEl.value = String(_petGlobalDraft.memoryCompactAt);
    }
    return;
  }

  if (!_petGlobalDirty) {
    _petGlobalDraft = normalizeGlobalDraft(cfg);
  }

  globalHost.textContent = '';
  var bar = document.createElement('div');
  bar.id = 'pet-modal-global-bar';
  bar.className = 'pet-global-bar';

  addPetToggleRow(bar, 'pet-modal-enabled', t('petMasterEnable'), t('petMasterEnableDesc'), enabled, false, async function(val, inp) {
    try {
      var res = await apiPatch('/pet/config', { enabled: val });
      if (typeof window.__petApplySnapshot === 'function') window.__petApplySnapshot(res);
    } catch (e) {
      inp.checked = !val;
      toast(t('failed', [e.message]), 'error');
    }
  });

  addPetToggleRow(bar, 'pet-modal-visible', t('petVisible'), t('petVisibleDesc'), visible, !enabled, async function(val, inp) {
    try {
      var res = await apiPatch('/pet/config', { visible: val });
      if (typeof window.__petApplySnapshot === 'function') window.__petApplySnapshot(res);
    } catch (e) {
      inp.checked = !val;
      toast(t('failed', [e.message]), 'error');
    }
  });

  // 活动空间模式切换
  var modeRow = document.createElement('div');
  modeRow.className = 'pet-control-row pet-stage-mode-row';
  var modeText = document.createElement('div');
  modeText.className = 'pet-control-text';
  var modeLbl = document.createElement('div');
  modeLbl.className = 'pet-control-label';
  modeLbl.textContent = trPet('petStageMode', 'Stage Mode');
  var modeDesc = document.createElement('div');
  modeDesc.className = 'pet-control-desc muted';
  modeDesc.textContent = trPet('petStageModeDesc', 'Choose bottom-horizon patrol or full-viewport 2D free roaming.');
  modeText.appendChild(modeLbl);
  modeText.appendChild(modeDesc);

  var modeCtrl = createPetSelectControl(
    'pet-stage-mode-wrap',
    'pet-stage-mode-select',
    [
      { value: 'ground', label: trPet('petStageModeGround', 'Ground Patrol (ground)') },
      { value: 'free2d', label: trPet('petStageModeFree2D', 'Full 2D Roaming (free2d)') }
    ],
    _petGlobalDraft.stageMode,
    async function(val, selEl) {
      var prevMode = _petGlobalDraft.stageMode;
      var nextMode = val === 'free2d' ? 'free2d' : 'ground';
      _petGlobalDraft.stageMode = nextMode;
      try {
        var res = await apiPatch('/pet/config', { stageMode: nextMode });
        if (typeof window.__petApplySnapshot === 'function') window.__petApplySnapshot(res);
      } catch (e) {
        _petGlobalDraft.stageMode = prevMode;
        if (selEl) {
          selEl.value = prevMode;
          if (typeof syncCustomSelect === 'function') syncCustomSelect(selEl);
        }
        toast(t('failed', [e.message]), 'error');
      }
    },
    'pet-stage-mode-host'
  );
  modeRow.appendChild(modeText);
  modeRow.appendChild(modeCtrl.el);
  bar.appendChild(modeRow);

  // 高自治社交互动设置行
  var socialTitle = document.createElement('div');
  socialTitle.className = 'pet-section-title';
  socialTitle.textContent = trPet('petSocialTitle', 'Autonomous Social Loop');
  bar.appendChild(socialTitle);

  var markGlobalDirty = function() { _petGlobalDirty = true; };

  addPetToggleRow(
    bar,
    'pet-social-autonomous',
    trPet('petSocialAutonomous', 'Enable Autonomous Social'),
    trPet('petSocialDesc', 'Throttled idle banter between pets. Off by default and paused when hidden to prevent token burn.'),
    !!_petGlobalDraft.autonomousEnabled,
    false,
    function(val) {
      _petGlobalDraft.autonomousEnabled = !!val;
      markGlobalDirty();
    }
  );

  var socialGrid = document.createElement('div');
  socialGrid.className = 'pet-social-grid';

  function makeNumField(id, labelText, val, min, max, onInput) {
    var grp = document.createElement('div');
    grp.className = 'form-group';
    var lbl = document.createElement('label');
    lbl.className = 'pet-adv-field-label';
    lbl.htmlFor = id;
    lbl.textContent = labelText;
    var inp = document.createElement('input');
    inp.type = 'number';
    inp.id = id;
    inp.className = 'form-input';
    inp.min = String(min);
    inp.max = String(max);
    inp.value = String(val);
    inp.addEventListener('input', function() {
      onInput(inp.value);
      markGlobalDirty();
    });
    grp.appendChild(lbl);
    grp.appendChild(inp);
    return grp;
  }

  socialGrid.appendChild(makeNumField('pet-social-cooldown', trPet('petSocialCooldown', 'Cooldown (s)'), _petGlobalDraft.cooldownSec, 30, 3600, function(v) { _petGlobalDraft.cooldownSec = v; }));
  socialGrid.appendChild(makeNumField('pet-social-maxturns', trPet('petSocialMaxTurns', 'Turns per Chat'), _petGlobalDraft.maxTurns, 2, 6, function(v) { _petGlobalDraft.maxTurns = v; }));
  socialGrid.appendChild(makeNumField('pet-social-compactat', trPet('petSocialCompactAt', 'Memory Compact At'), _petGlobalDraft.memoryCompactAt, 6, 32, function(v) { _petGlobalDraft.memoryCompactAt = v; }));
  bar.appendChild(socialGrid);

  var socialActions = document.createElement('div');
  socialActions.className = 'pet-adv-actions';
  var saveSocialBtn = document.createElement('button');
  saveSocialBtn.type = 'button';
  saveSocialBtn.id = 'pet-social-save-btn';
  saveSocialBtn.className = 'btn btn-sm btn-primary';
  saveSocialBtn.textContent = trPet('petSocialSave', 'Save Social Settings');
  saveSocialBtn.addEventListener('click', function() { savePetGlobalSocialSettings(); });
  socialActions.appendChild(saveSocialBtn);
  bar.appendChild(socialActions);

  globalHost.appendChild(bar);
}

async function savePetGlobalSocialSettings() {
  var d = _petGlobalDraft || normalizeGlobalDraft((window.__petStateSnapshot && window.__petStateSnapshot.config) || {});
  var cooldown = Math.min(3600, Math.max(30, parseInt(d.cooldownSec, 10) || 120));
  var maxTurns = Math.min(6, Math.max(2, parseInt(d.maxTurns, 10) || 3));
  var compactAt = Math.min(32, Math.max(6, parseInt(d.memoryCompactAt, 10) || 12));
  var payload = {
    stageMode: d.stageMode === 'free2d' ? 'free2d' : 'ground',
    social: {
      autonomousEnabled: !!d.autonomousEnabled,
      cooldownSec: cooldown,
      maxTurns: maxTurns,
      memoryCompactAt: compactAt
    }
  };
  try {
    var res = await apiPatch('/pet/config', payload);
    _petGlobalDraft = normalizeGlobalDraft(res && res.config ? res.config : payload);
    _petGlobalDirty = false;
    if (typeof window.__petApplySnapshot === 'function' && res && res.config) {
      window.__petApplySnapshot(res);
    }
    toast(trPet('petSocialSaved', 'Global & social settings saved'), 'success');
  } catch (e) {
    toast(t('failed', [e.message]), 'error');
  }
}

// ===================== Multi-Instance Manager Host =====================

function renderInstancesHost(instHost, snap, forceRebuild) {
  if (!instHost) return;
  var list = getInstancesList(snap);
  var selected = findInstanceById(snap, _petSelectedInstanceId);
  if (!selected) return;
  _petSelectedInstanceId = selected.id;

  // 抗 SSE 重绘核心：同一实例编辑区已挂载且非强制重建时，仅刷新卡片状态徽标，绝不破坏表单焦点与草稿
  var existingEditor = document.getElementById('pet-instance-editor');
  if (!forceRebuild && existingEditor && _petInstRenderedId === selected.id && instHost.children && instHost.children.length > 0) {
    updateInstanceStripBadges(snap);
    syncAppearanceSelectOptions(snap);
    syncInstanceModelWarning();
    syncPersonaGeneratorButton();
    return;
  }

  if (!_petInstDraft || _petInstDraft.id !== selected.id || forceRebuild) {
    _petInstDraft = normalizeInstDraft(selected);
    _petInstDirty = false;
  }
  _petInstRenderedId = selected.id;

  instHost.textContent = '';
  var sec = document.createElement('div');
  sec.className = 'pet-instances-section';

  var headRow = document.createElement('div');
  headRow.className = 'pet-instance-editor-head';
  var title = document.createElement('div');
  title.className = 'pet-section-title';
  title.textContent = trPet('petInstancesTitle', 'Active Pet Instances');
  var addBtn = document.createElement('button');
  addBtn.type = 'button';
  addBtn.id = 'pet-instance-add-btn';
  addBtn.className = 'btn btn-sm btn-primary';
  addBtn.textContent = trPet('petInstanceAdd', '+ Add Pet Instance');
  addBtn.addEventListener('click', function() { addPetInstance(snap); });
  headRow.appendChild(title);
  headRow.appendChild(addBtn);
  sec.appendChild(headRow);

  // 实例卡片条
  var strip = document.createElement('div');
  strip.id = 'pet-instance-strip';
  strip.className = 'pet-instance-strip';
  list.forEach(function(inst) {
    var chip = document.createElement('div');
    chip.className = 'pet-instance-chip' + (inst.id === selected.id ? ' active' : '') + (inst.enabled === false ? ' is-disabled' : '');
    chip.dataset.instanceId = inst.id;

    var img = buildAppearanceThumbEl(appearanceById(snap, inst.petId), 32, 'pet-instance-chip-avatar', '');

    var meta = document.createElement('div');
    meta.className = 'pet-instance-chip-meta';
    var nameEl = document.createElement('div');
    nameEl.className = 'pet-instance-chip-name';
    nameEl.textContent = (inst.name && inst.name.trim()) || inst.petId || inst.id;
    var tags = document.createElement('div');
    tags.className = 'pet-instance-chip-tags';
    if (inst.isPrimary) {
      var pBadge = document.createElement('span');
      pBadge.className = 'badge';
      pBadge.textContent = trPet('petInstancePrimary', 'Primary');
      tags.appendChild(pBadge);
    }
    if (inst.enabled === false) {
      var dBadge = document.createElement('span');
      dBadge.className = 'badge';
      dBadge.textContent = trPet('petInstanceDisabled', 'Disabled');
      tags.appendChild(dBadge);
    }
    meta.appendChild(nameEl);
    meta.appendChild(tags);

    chip.appendChild(img);
    chip.appendChild(meta);
    chip.addEventListener('click', function() {
      if (inst.id === _petSelectedInstanceId) return;
      cancelPersonaGeneration();
      _petSelectedInstanceId = inst.id;
      _petInstDraft = normalizeInstDraft(inst);
      _petInstDirty = false;
      renderInstancesHost(instHost, window.__petStateSnapshot || snap, true);
      loadInstanceMemory(inst.id);
    });
    strip.appendChild(chip);
  });
  sec.appendChild(strip);

  // 单实例编辑表单
  var d = _petInstDraft;
  var markDirty = function() { _petInstDirty = true; };

  var editor = document.createElement('div');
  editor.id = 'pet-instance-editor';
  editor.className = 'pet-instance-editor';

  var edHead = document.createElement('div');
  edHead.className = 'pet-instance-editor-head';
  var enLblWrap = document.createElement('label');
  enLblWrap.className = 'pet-adv-check';
  var enCb = document.createElement('input');
  enCb.type = 'checkbox';
  enCb.id = 'pet-inst-enabled';
  enCb.checked = !!d.enabled;
  enCb.addEventListener('change', function() { d.enabled = !!enCb.checked; markDirty(); });
  enLblWrap.appendChild(enCb);
  enLblWrap.appendChild(document.createTextNode(' ' + trPet('petInstanceEnabledToggle', 'Active on Stage')));

  var edHeadBtns = document.createElement('div');
  edHeadBtns.style.display = 'flex';
  edHeadBtns.style.gap = '6px';
  var openChatBtn = document.createElement('button');
  openChatBtn.type = 'button';
  openChatBtn.id = 'pet-inst-open-chat-btn';
  openChatBtn.className = 'btn btn-sm';
  openChatBtn.textContent = trPet('petInstanceOpenChat', 'Open Chat Window');
  openChatBtn.addEventListener('click', function() {
    if (window.PetChat && typeof window.PetChat.openForPet === 'function') {
      window.PetChat.openForPet(d.id);
    } else if (typeof window.openPetChatModal === 'function') {
      window.openPetChatModal(d.id);
    }
  });
  var delBtn = document.createElement('button');
  delBtn.type = 'button';
  delBtn.id = 'pet-inst-delete-btn';
  delBtn.className = 'btn btn-sm btn-danger';
  delBtn.textContent = trPet('delete', 'Delete');
  delBtn.disabled = list.length <= 1;
  delBtn.addEventListener('click', function() { deletePetInstance(d); });
  edHeadBtns.appendChild(openChatBtn);
  edHeadBtns.appendChild(delBtn);

  edHead.appendChild(enLblWrap);
  edHead.appendChild(edHeadBtns);
  editor.appendChild(edHead);

  // 基础字段网格：昵称 / 外观 / 尺寸 / 格斗原型
  var formGrid = document.createElement('div');
  formGrid.className = 'pet-instance-form-grid';

  var nameGrp = document.createElement('div');
  nameGrp.className = 'form-group';
  var nameLbl = document.createElement('label');
  nameLbl.className = 'pet-adv-field-label';
  nameLbl.htmlFor = 'pet-inst-name';
  nameLbl.textContent = trPet('petInstanceName', 'Nickname');
  var nameInp = document.createElement('input');
  nameInp.type = 'text';
  nameInp.id = 'pet-inst-name';
  nameInp.className = 'form-input';
  nameInp.maxLength = 24;
  nameInp.value = d.name;
  nameInp.addEventListener('input', function() { d.name = nameInp.value; markDirty(); });
  nameGrp.appendChild(nameLbl);
  nameGrp.appendChild(nameInp);
  formGrid.appendChild(nameGrp);

  var appGrp = document.createElement('div');
  appGrp.className = 'form-group';
  var appLbl = document.createElement('label');
  appLbl.className = 'pet-adv-field-label';
  appLbl.htmlFor = 'pet-inst-petid';
  appLbl.textContent = trPet('petInstanceAppearance', 'Appearance');
  var appOptions = appearanceSelectOptions(snap);
  var appCtrl = createPetSelectControl(
    'pet-inst-petid-wrap',
    'pet-inst-petid',
    appOptions,
    d.petId,
    function(val) { d.petId = val; markDirty(); }
  );
  var appWrapNode = appCtrl.el.querySelector ? appCtrl.el.querySelector('#pet-inst-petid-wrap') : null;
  if (appWrapNode && appWrapNode.dataset) {
    appWrapNode.dataset.optionsSig = JSON.stringify(appOptions);
  } else if (appCtrl.selectEl && appCtrl.selectEl.dataset) {
    appCtrl.selectEl.dataset.optionsSig = JSON.stringify(appOptions);
  }
  appGrp.appendChild(appLbl);
  appGrp.appendChild(appCtrl.el);
  formGrid.appendChild(appGrp);

  var sizeGrp = document.createElement('div');
  sizeGrp.className = 'form-group';
  var sizeLbl = document.createElement('label');
  sizeLbl.className = 'pet-adv-field-label';
  sizeLbl.textContent = trPet('petInstanceSize', 'Instance Size') + ' (' + d.size + ' px)';
  var sizeInp = document.createElement('input');
  sizeInp.type = 'range';
  sizeInp.id = 'pet-inst-size';
  sizeInp.min = '60';
  sizeInp.max = '360';
  sizeInp.step = '4';
  sizeInp.value = String(d.size);
  sizeInp.className = 'pet-size-slider';
  sizeInp.addEventListener('input', function() {
    d.size = parseInt(sizeInp.value, 10) || 180;
    sizeLbl.textContent = trPet('petInstanceSize', 'Instance Size') + ' (' + d.size + ' px)';
    markDirty();
  });
  sizeGrp.appendChild(sizeLbl);
  sizeGrp.appendChild(sizeInp);
  formGrid.appendChild(sizeGrp);

  var archGrp = document.createElement('div');
  archGrp.className = 'form-group';
  var archLbl = document.createElement('label');
  archLbl.className = 'pet-adv-field-label';
  archLbl.htmlFor = 'pet-inst-archetype';
  archLbl.textContent = trPet('petInstanceArchetype', 'Combat Archetype');
  var archCtrl = createPetSelectControl(
    'pet-inst-archetype-wrap',
    'pet-inst-archetype',
    [
      { value: '', label: trPet('petArchetypeFollow', 'Follow Appearance Default') },
      { value: 'shoto', label: trPet('petArchetypeShoto', 'Balanced Shoto (shoto)') },
      { value: 'rushdown', label: trPet('petArchetypeRushdown', 'Agile Rushdown (rushdown)') },
      { value: 'heavy', label: trPet('petArchetypeHeavy', 'Heavy Bruiser (heavy)') }
    ],
    d.combatArchetype,
    function(val) { d.combatArchetype = val; markDirty(); }
  );
  archGrp.appendChild(archLbl);
  archGrp.appendChild(archCtrl.el);
  formGrid.appendChild(archGrp);
  editor.appendChild(formGrid);

  // 独立模型选择行
  var modelRow = document.createElement('div');
  modelRow.className = 'pet-control-row pet-model-row';
  var modelText = document.createElement('div');
  modelText.className = 'pet-control-text';
  var modelLbl = document.createElement('div');
  modelLbl.className = 'pet-control-label';
  modelLbl.textContent = trPet('petInstanceModel', 'Instance Model');
  var modelValWrap = document.createElement('div');
  modelValWrap.className = 'pet-model-value-wrap';
  var modelDisplay = document.createElement('span');
  modelDisplay.id = 'pet-inst-model-display';
  modelDisplay.className = 'code muted';
  var resolvedInfo = { model: '', invalidConfigured: false };
  if (typeof petResolveModel === 'function') {
    resolvedInfo = petResolveModel(d.model, _petModalModels, _petModalQuickSlots);
  }
  modelDisplay.textContent = d.model ? d.model : trPet('petInstanceModelMissing', 'No model configured (required for chat & social)');
  modelValWrap.appendChild(modelDisplay);
  if (_petModalModelsLoaded && d.model && resolvedInfo.invalidConfigured) {
    var warn = document.createElement('span');
    warn.id = 'pet-inst-model-warning';
    warn.className = 'pet-model-warn-badge';
    warn.textContent = t('petModelInvalidWarning');
    modelValWrap.appendChild(warn);
  }
  modelText.appendChild(modelLbl);
  modelText.appendChild(modelValWrap);

  var pickBtn = document.createElement('button');
  pickBtn.type = 'button';
  pickBtn.id = 'pet-inst-model-btn';
  pickBtn.className = 'btn btn-sm';
  pickBtn.textContent = t('petDefaultModelSelect');
  pickBtn.addEventListener('click', async function() {
    await refreshPetModalModels();
    if (typeof openPetModelPicker !== 'function') {
      toast(t('failed', ['model picker unavailable']), 'error');
      return;
    }
    openPetModelPicker({
      currentModel: d.model,
      models: _petModalModels,
      quickslots: _petModalQuickSlots,
      onSelect: function(selectedModel) {
        cancelPersonaGeneration();
        d.model = selectedModel || '';
        modelDisplay.textContent = d.model ? d.model : trPet('petInstanceModelMissing', 'No model configured (required for chat & social)');
        markDirty();
        syncInstanceModelWarning();
        syncPersonaGeneratorButton();
      }
    });
  });
  modelRow.appendChild(modelText);
  modelRow.appendChild(pickBtn);
  modelValWrap.id = 'pet-inst-model-val-wrap';
  editor.appendChild(modelRow);

  // 性格 Prompt
  var personaWrap = document.createElement('div');
  personaWrap.className = 'form-group';
  var personaHead = document.createElement('div');
  personaHead.className = 'pet-persona-head';
  var personaLbl = document.createElement('label');
  personaLbl.className = 'pet-adv-field-label';
  personaLbl.htmlFor = 'pet-inst-persona';
  personaLbl.style.marginBottom = '0';
  personaLbl.textContent = trPet('petInstancePersona', 'Persona Prompt');
  var personaActions = document.createElement('div');
  personaActions.className = 'pet-persona-actions';
  var loadPersonaBtn = document.createElement('button');
  loadPersonaBtn.type = 'button';
  loadPersonaBtn.id = 'pet-inst-load-persona-btn';
  loadPersonaBtn.className = 'btn btn-sm';
  loadPersonaBtn.textContent = trPet('petInstanceLoadDefaultPersona', 'Fill from Default Persona');
  loadPersonaBtn.addEventListener('click', function() { fillPersonaFromManifest(d); });
  var genPersonaWrap = document.createElement('span');
  genPersonaWrap.id = 'pet-inst-gen-persona-tip-wrap';
  genPersonaWrap.className = 'pet-btn-tip-wrap';
  var genPersonaBtn = document.createElement('button');
  genPersonaBtn.type = 'button';
  genPersonaBtn.id = 'pet-inst-gen-persona-btn';
  genPersonaBtn.className = 'btn btn-sm';
  genPersonaBtn.textContent = trPet('petInstanceGeneratePersona', 'Persona Generator');
  genPersonaBtn.addEventListener('click', function() { generatePersonaFromPrompt(d); });
  genPersonaWrap.appendChild(genPersonaBtn);
  personaActions.appendChild(loadPersonaBtn);
  personaActions.appendChild(genPersonaWrap);
  personaHead.appendChild(personaLbl);
  personaHead.appendChild(personaActions);

  var personaTa = document.createElement('textarea');
  personaTa.id = 'pet-inst-persona';
  personaTa.className = 'form-input pet-persona-textarea';
  personaTa.value = d.personaPrompt;
  personaTa.addEventListener('input', function() {
    d.personaPrompt = personaTa.value;
    markDirty();
  });
  personaWrap.appendChild(personaHead);
  personaWrap.appendChild(personaTa);
  editor.appendChild(personaWrap);

  // 4 项性格滑块
  var traitsHead = document.createElement('div');
  traitsHead.className = 'pet-traits-head';
  var traitsTitle = document.createElement('div');
  traitsTitle.className = 'pet-adv-field-label';
  traitsTitle.style.marginBottom = '0';
  traitsTitle.textContent = trPet('petInstanceTraits', 'Personality Traits (0..1)');
  var traitsRandomBtn = document.createElement('button');
  traitsRandomBtn.type = 'button';
  traitsRandomBtn.id = 'pet-inst-traits-random-btn';
  traitsRandomBtn.className = 'btn btn-sm';
  traitsRandomBtn.textContent = trPet('petTraitsRandom', 'Random');
  traitsRandomBtn.addEventListener('click', function() { randomizeInstanceTraits(d); });
  traitsHead.appendChild(traitsTitle);
  traitsHead.appendChild(traitsRandomBtn);
  editor.appendChild(traitsHead);

  var traitsGrid = document.createElement('div');
  traitsGrid.className = 'pet-traits-grid';
  [
    { key: 'liveliness', label: trPet('petTraitLiveliness', 'Liveliness') },
    { key: 'aggression', label: trPet('petTraitAggression', 'Aggression') },
    { key: 'sociability', label: trPet('petTraitSociability', 'Sociability') },
    { key: 'caution', label: trPet('petTraitCaution', 'Caution') }
  ].forEach(function(item) {
    var box = document.createElement('div');
    box.className = 'pet-trait-item';
    var lblRow = document.createElement('div');
    lblRow.className = 'pet-trait-label';
    var nameSpan = document.createElement('span');
    nameSpan.textContent = item.label;
    var valSpan = document.createElement('span');
    valSpan.id = 'pet-inst-trait-val-' + item.key;
    valSpan.className = 'code';
    valSpan.textContent = d.traits[item.key].toFixed(2);
    lblRow.appendChild(nameSpan);
    lblRow.appendChild(valSpan);
    var slider = document.createElement('input');
    slider.type = 'range';
    slider.id = 'pet-inst-trait-' + item.key;
    slider.min = '0';
    slider.max = '1';
    slider.step = '0.05';
    slider.value = String(d.traits[item.key]);
    slider.addEventListener('input', function() {
      var v = parseFloat(slider.value);
      d.traits[item.key] = isFinite(v) ? v : 0.5;
      valSpan.textContent = d.traits[item.key].toFixed(2);
      markDirty();
    });
    box.appendChild(lblRow);
    box.appendChild(slider);
    traitsGrid.appendChild(box);
  });
  editor.appendChild(traitsGrid);

  // 能力权限开关
  var permWrap = document.createElement('div');
  permWrap.className = 'pet-adv-checks';
  var webLbl = document.createElement('label');
  webLbl.className = 'pet-adv-check';
  var webCb = document.createElement('input');
  webCb.type = 'checkbox';
  webCb.id = 'pet-inst-websearch';
  webCb.checked = !!d.webSearchEnabled;
  webCb.addEventListener('change', function() { d.webSearchEnabled = !!webCb.checked; markDirty(); });
  webLbl.appendChild(webCb);
  webLbl.appendChild(document.createTextNode(' ' + trPet('petInstanceWebSearch', 'Allow Web Search (AnySearch)')));
  permWrap.appendChild(webLbl);

  var harLbl = document.createElement('label');
  harLbl.className = 'pet-adv-check is-warning';
  var harCb = document.createElement('input');
  harCb.type = 'checkbox';
  harCb.id = 'pet-inst-harness';
  harCb.checked = !!d.harnessEnabled;
  harCb.addEventListener('change', function() { d.harnessEnabled = !!harCb.checked; markDirty(); });
  harLbl.appendChild(harCb);
  harLbl.appendChild(document.createTextNode(' ' + trPet('petInstanceHarness', 'Allow TinyLab Control (Harness / Advanced Mode)')));
  permWrap.appendChild(harLbl);

  var harWarn = document.createElement('div');
  harWarn.className = 'pet-control-desc muted';
  harWarn.textContent = trPet('petInstanceHarnessWarn', 'Warning: grants access to TinyLab management tools (and local automation when Advanced Mode is enabled).');
  permWrap.appendChild(harWarn);
  editor.appendChild(permWrap);

  var instActions = document.createElement('div');
  instActions.className = 'pet-instance-actions';
  var saveInstBtn = document.createElement('button');
  saveInstBtn.type = 'button';
  saveInstBtn.id = 'pet-inst-save-btn';
  saveInstBtn.className = 'btn btn-sm btn-primary';
  saveInstBtn.textContent = trPet('petInstanceSave', 'Save Instance Settings');
  saveInstBtn.addEventListener('click', function() { saveSelectedPetInstance(); });
  instActions.appendChild(document.createElement('span'));
  instActions.appendChild(saveInstBtn);
  editor.appendChild(instActions);

  sec.appendChild(editor);

  // 独立记忆面板容器（只随切换实例/记忆刷新重绘）
  var memHost = document.createElement('div');
  memHost.id = 'pet-memory-panel-host';
  sec.appendChild(memHost);

  instHost.appendChild(sec);
  syncPersonaGeneratorButton();
  renderMemoryPanelOnly();
}

function syncPersonaGeneratorButton() {
  var btn = (typeof document !== 'undefined' && typeof document.getElementById === 'function')
    ? document.getElementById('pet-inst-gen-persona-btn')
    : null;
  if (!btn) return;
  var tipWrap = (typeof document !== 'undefined' && typeof document.getElementById === 'function')
    ? document.getElementById('pet-inst-gen-persona-tip-wrap')
    : null;
  var hasModel = !!(_petInstDraft && String(_petInstDraft.model || '').trim());
  btn.disabled = !hasModel || _petPersonaGenBusy;
  btn.textContent = _petPersonaGenBusy
    ? trPet('petInstanceGenPersonaLoading', 'Generating...')
    : trPet('petInstanceGeneratePersona', 'Persona Generator');
  var tip = hasModel
    ? trPet('petInstanceGenPersonaHint', 'Expand the Persona Prompt using the selected Instance Model')
    : trPet('petInstanceGenPersonaNeedModel', 'Select an Instance Model first');
  var tipTarget = tipWrap || btn;
  if (typeof tipTarget.setAttribute === 'function') {
    tipTarget.setAttribute('data-tooltip', tip);
  }
  if (tipWrap && tipWrap.classList && typeof tipWrap.classList.toggle === 'function') {
    tipWrap.classList.toggle('is-disabled', !!btn.disabled);
  }
  if (tipWrap && typeof btn.removeAttribute === 'function') {
    btn.removeAttribute('data-tooltip');
  }
  btn.title = '';
}

function randomizeInstanceTraits(draft) {
  if (!draft || !draft.traits) return;
  ['liveliness', 'aggression', 'sociability', 'caution'].forEach(function(k) {
    var v = Math.floor(Math.random() * 21) / 20;
    draft.traits[k] = v;
    var el = document.getElementById('pet-inst-trait-' + k);
    if (el) el.value = String(v);
    var vEl = document.getElementById('pet-inst-trait-val-' + k);
    if (vEl) vEl.textContent = v.toFixed(2);
  });
  _petInstDirty = true;
}

function extractPersonaReplyText(data) {
  var choice = data && Array.isArray(data.choices) ? data.choices[0] : null;
  if (!choice) return '';
  var msg = choice.message || choice.delta || null;
  var text = '';
  if (msg && typeof msg.content === 'string') {
    text = msg.content;
  } else if (msg && Array.isArray(msg.content)) {
    var parts = [];
    for (var i = 0; i < msg.content.length; i++) {
      var part = msg.content[i];
      if (typeof part === 'string') parts.push(part);
      else if (part && typeof part.text === 'string') parts.push(part.text);
    }
    text = parts.join('');
  } else if (typeof choice.text === 'string') {
    text = choice.text;
  }
  // 1) Strip paired <think>...</think> blocks
  text = text.replace(/<think\b[^>]*>[\s\S]*?<\/think>/gi, '');
  // 2) Strip trailing unclosed <think>... (e.g. truncated at max_tokens)
  text = text.replace(/<think\b[^>]*>[\s\S]*$/gi, '');
  // 3) If upstream prefilled <think>, drop everything up to the last orphan </think>
  var closeThinkRe = /<\/think>/gi;
  var lastCloseEnd = -1;
  var match;
  while ((match = closeThinkRe.exec(text)) !== null) {
    lastCloseEnd = match.index + match[0].length;
  }
  if (lastCloseEnd >= 0) {
    text = text.slice(lastCloseEnd);
  }
  return text.trim();
}

async function generatePersonaFromPrompt(draft) {
  if (!draft || _petPersonaGenBusy) return;
  var model = String(draft.model || '').trim();
  if (!model) {
    toast(trPet('petInstanceGenPersonaNeedModel', 'Select an Instance Model first'), 'info');
    return;
  }
  if (typeof fetch !== 'function') {
    toast(t('failed', ['fetch unavailable']), 'error');
    return;
  }

  var ta = document.getElementById('pet-inst-persona');
  var origRaw = ta ? String(ta.value || '') : String(draft.personaPrompt || '');
  var seedPrompt = origRaw.trim();

  var appearanceLabel = draft.petId || '';
  var snap = (typeof window !== 'undefined' && window.__petStateSnapshot) || null;
  if (snap) {
    var list = allAppearances(snap);
    for (var i = 0; i < list.length; i++) {
      if (list[i].id === draft.petId) {
        appearanceLabel = list[i].label || draft.petId;
        break;
      }
    }
  }

  var tr = draft.traits || {};
  var profileLines = [];
  if (String(draft.name || '').trim()) {
    profileLines.push('- Nickname: ' + String(draft.name).trim());
  }
  if (appearanceLabel) {
    profileLines.push('- Appearance: ' + appearanceLabel);
  }
  profileLines.push(
    '- Personality Traits (0..1): liveliness=' + (typeof tr.liveliness === 'number' ? tr.liveliness.toFixed(2) : '0.60') +
    ', aggression=' + (typeof tr.aggression === 'number' ? tr.aggression.toFixed(2) : '0.40') +
    ', sociability=' + (typeof tr.sociability === 'number' ? tr.sociability.toFixed(2) : '0.70') +
    ', caution=' + (typeof tr.caution === 'number' ? tr.caution.toFixed(2) : '0.50')
  );

  var uiLang = (typeof document !== 'undefined' && document.documentElement && typeof document.documentElement.getAttribute === 'function' && document.documentElement.getAttribute('data-lang') === 'cn')
    ? 'Chinese'
    : 'English';

  var messages = [
    {
      role: 'system',
      content: 'You are a character persona prompt writer for a desktop pet AI companion. ' +
        'Write a vivid, concise, ready-to-use system prompt covering: identity & role, personality & temperament, speaking style & tone, quirky habits, and how it interacts with the user and other desktop pets. ' +
        (seedPrompt
          ? 'Expand and enrich the user\'s seed Persona Prompt while preserving its core intent, tone, and language. '
          : 'Draft a starter Persona Prompt in ' + uiLang + ' based on the provided pet profile and personality traits. ') +
        'Output ONLY the persona prompt text itself — no preamble, no explanation, no markdown code fences, and do not repeat the original seed verbatim.'
    },
    {
      role: 'user',
      content: 'Pet Profile:\n' + profileLines.join('\n') +
        (seedPrompt
          ? ('\n\nSeed Persona Prompt:\n' + seedPrompt)
          : '\n\n(No existing Persona Prompt yet. Create a fitting starter persona.)')
    }
  ];

  var mySeq = ++_petPersonaGenSeq;
  var controller = (typeof AbortController === 'function') ? new AbortController() : null;
  var timedOut = false;
  _petPersonaGenAbort = controller;
  if (controller && typeof setTimeout === 'function') {
    _petPersonaGenTimer = setTimeout(function() {
      if (mySeq !== _petPersonaGenSeq) return;
      timedOut = true;
      try { controller.abort(); } catch (_) {}
    }, PET_PERSONA_GEN_TIMEOUT_MS);
  }
  _petPersonaGenBusy = true;
  if (ta) ta.readOnly = true;
  syncPersonaGeneratorButton();

  try {
    var fetchOpts = {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        model: model,
        messages: messages,
        stream: false,
        max_tokens: 1024
      })
    };
    if (controller) fetchOpts.signal = controller.signal;
    var resp = await fetch('/v1/chat/completions', fetchOpts);
    var data = null;
    try { data = await resp.json(); } catch (_) { data = null; }
    if (mySeq !== _petPersonaGenSeq || draft !== _petInstDraft) return;
    if (!resp.ok) {
      var errMsg = 'HTTP ' + resp.status;
      if (data && data.error) {
        if (typeof data.error === 'string' && data.error.trim()) {
          errMsg = data.error.trim();
        } else if (typeof data.error === 'object' && typeof data.error.message === 'string' && data.error.message.trim()) {
          errMsg = data.error.message.trim();
        }
      }
      toast(t('failed', [errMsg]), 'error');
      return;
    }
    var generated = extractPersonaReplyText(data);
    if (!generated) {
      toast(t('failed', ['empty response']), 'error');
      return;
    }
    var nextText = seedPrompt
      ? (origRaw.replace(/\s+$/, '') + '\n\n' + generated)
      : generated;
    draft.personaPrompt = nextText;
    var curTa = document.getElementById('pet-inst-persona');
    if (curTa) {
      curTa.value = nextText;
      if (typeof curTa.scrollTop === 'number' && typeof curTa.scrollHeight === 'number') {
        curTa.scrollTop = curTa.scrollHeight;
      }
    }
    _petInstDirty = true;
    toast(trPet('petInstancePersonaGenerated', 'Persona prompt expanded'), 'success');
  } catch (e) {
    if (mySeq !== _petPersonaGenSeq || draft !== _petInstDraft) return;
    if (e && e.name === 'AbortError') {
      if (timedOut) {
        toast(t('failed', ['timeout']), 'error');
      }
      return;
    }
    toast(t('failed', [(e && e.message) || String(e)]), 'error');
  } finally {
    if (mySeq === _petPersonaGenSeq) {
      if (_petPersonaGenTimer) {
        try { clearTimeout(_petPersonaGenTimer); } catch (_) {}
        _petPersonaGenTimer = null;
      }
      _petPersonaGenBusy = false;
      _petPersonaGenAbort = null;
      var endTa = document.getElementById('pet-inst-persona');
      if (endTa) endTa.readOnly = false;
      syncPersonaGeneratorButton();
    }
  }
}

function syncInstanceModelWarning() {
  var d = _petInstDraft;
  var wrap = document.getElementById('pet-inst-model-val-wrap');
  if (!d || !wrap) return;
  var existingWarn = document.getElementById('pet-inst-model-warning');
  var invalid = false;
  if (_petModalModelsLoaded && d.model && typeof petResolveModel === 'function') {
    invalid = !!petResolveModel(d.model, _petModalModels, _petModalQuickSlots).invalidConfigured;
  }
  if (invalid && !existingWarn) {
    var warn = document.createElement('span');
    warn.id = 'pet-inst-model-warning';
    warn.className = 'pet-model-warn-badge';
    warn.textContent = t('petModelInvalidWarning');
    wrap.appendChild(warn);
  } else if (!invalid && existingWarn && typeof existingWarn.remove === 'function') {
    existingWarn.remove();
  }
}

function updateInstanceStripBadges(snap) {
  var strip = document.getElementById('pet-instance-strip');
  if (!strip || !Array.isArray(strip.children)) return;
  var list = getInstancesList(snap);
  var byId = {};
  list.forEach(function(it) { byId[it.id] = it; });
  for (var i = 0; i < strip.children.length; i++) {
    var chip = strip.children[i];
    var id = chip.dataset && chip.dataset.instanceId;
    var inst = id ? byId[id] : null;
    if (!inst) continue;
    if (chip.classList && typeof chip.classList.toggle === 'function') {
      chip.classList.toggle('is-disabled', inst.enabled === false);
      chip.classList.toggle('active', inst.id === _petSelectedInstanceId);
    }
  }
}

function renderMemoryPanelOnly() {
  var memHost = document.getElementById('pet-memory-panel-host');
  if (!memHost) return;
  memHost.textContent = '';

  var panel = document.createElement('div');
  panel.className = 'pet-memory-panel';
  panel.id = 'pet-memory-panel';

  var head = document.createElement('div');
  head.className = 'pet-instance-editor-head';
  var title = document.createElement('div');
  title.className = 'pet-adv-field-label';
  title.style.marginBottom = '0';
  title.textContent = trPet('petMemoryTitle', 'Social Memory & Relations');

  var btns = document.createElement('div');
  btns.style.display = 'flex';
  btns.style.gap = '6px';

  var compactBtn = document.createElement('button');
  compactBtn.type = 'button';
  compactBtn.id = 'pet-memory-compact-btn';
  compactBtn.className = 'btn btn-sm';
  compactBtn.textContent = trPet('petMemoryCompactNow', 'Compact Now');
  compactBtn.addEventListener('click', function() { compactSelectedInstanceMemory(); });

  var resetBtn = document.createElement('button');
  resetBtn.type = 'button';
  resetBtn.id = 'pet-memory-reset-btn';
  resetBtn.className = 'btn btn-sm btn-danger';
  resetBtn.textContent = trPet('petMemoryReset', 'Reset Memory');
  resetBtn.addEventListener('click', function() { resetSelectedInstanceMemory(); });

  btns.appendChild(compactBtn);
  btns.appendChild(resetBtn);
  head.appendChild(title);
  head.appendChild(btns);
  panel.appendChild(head);

  if (_petMemoryState.loading) {
    var loadEl = document.createElement('div');
    loadEl.className = 'muted';
    loadEl.textContent = trPet('petMemoryLoading', 'Loading memory...');
    panel.appendChild(loadEl);
    memHost.appendChild(panel);
    return;
  }

  var mem = _petMemoryState.data || {};
  var relKeys = mem.relations ? Object.keys(mem.relations) : [];
  var notes = Array.isArray(mem.longTermNotes) ? mem.longTermNotes : [];
  var recents = Array.isArray(mem.recentMemories) ? mem.recentMemories : [];

  if (relKeys.length === 0 && notes.length === 0 && recents.length === 0) {
    var emptyEl = document.createElement('div');
    emptyEl.className = 'muted';
    emptyEl.textContent = trPet('petMemoryEmpty', 'No social memories yet.');
    panel.appendChild(emptyEl);
    memHost.appendChild(panel);
    return;
  }

  if (relKeys.length > 0) {
    var relTitle = document.createElement('div');
    relTitle.className = 'pet-adv-field-label';
    relTitle.textContent = trPet('petMemoryRelations', 'Relations');
    panel.appendChild(relTitle);
    var relList = document.createElement('div');
    relList.className = 'pet-memory-list';
    relKeys.forEach(function(k) {
      var r = mem.relations[k];
      if (!r) return;
      var row = document.createElement('div');
      row.className = 'pet-memory-rel-row';
      var left = document.createElement('span');
      left.textContent = (r.targetName || r.targetId || k) + (r.label ? (' · ' + r.label) : '');
      var right = document.createElement('span');
      right.className = 'code muted';
      right.textContent = trPet('petMemoryAffinity', 'Affinity') + ' ' + (r.affinity >= 0 ? ('+' + r.affinity) : String(r.affinity)) + ' · ' + trPet('petMemoryInteractions', '{0} chats', [r.interactions || 0]);
      row.appendChild(left);
      row.appendChild(right);
      relList.appendChild(row);
    });
    panel.appendChild(relList);
  }

  if (notes.length > 0) {
    var noteTitle = document.createElement('div');
    noteTitle.className = 'pet-adv-field-label';
    noteTitle.textContent = trPet('petMemoryLongTerm', 'Long-Term Notes');
    panel.appendChild(noteTitle);
    var noteList = document.createElement('div');
    noteList.className = 'pet-memory-list';
    notes.forEach(function(n) {
      var item = document.createElement('div');
      item.className = 'muted';
      item.textContent = '• ' + n;
      noteList.appendChild(item);
    });
    panel.appendChild(noteList);
  }

  if (recents.length > 0) {
    var recTitle = document.createElement('div');
    recTitle.className = 'pet-adv-field-label';
    recTitle.textContent = trPet('petMemoryRecent', 'Recent Memories');
    panel.appendChild(recTitle);
    var recList = document.createElement('div');
    recList.className = 'pet-memory-list';
    recents.slice(-8).reverse().forEach(function(entry) {
      var row = document.createElement('div');
      row.className = 'muted';
      row.textContent = (entry.peerName ? ('[' + entry.peerName + '] ') : '') + (entry.summary || '');
      recList.appendChild(row);
    });
    panel.appendChild(recList);
  }

  memHost.appendChild(panel);
}

async function fillPersonaFromManifest(draft) {
  if (!draft || !draft.petId) return;
  cancelPersonaGeneration();
  try {
    var extras = await apiGet('/pet/manifest/' + encodeURIComponent(draft.petId));
    if (draft !== _petInstDraft) return;
    if (!extras || extras.error) {
      toast(trPet('petInstancePersonaEmpty', 'No default persona defined on this appearance'), 'info');
      return;
    }
    var persona = extras.persona || {};
    var text = (typeof persona.systemPrompt === 'string' && persona.systemPrompt.trim())
      ? persona.systemPrompt.trim()
      : (typeof extras.description === 'string' ? extras.description.trim() : '');
    if (!text) {
      toast(trPet('petInstancePersonaEmpty', 'No default persona defined on this appearance'), 'info');
      return;
    }
    cancelPersonaGeneration();
    draft.personaPrompt = text;
    var ta = document.getElementById('pet-inst-persona');
    if (ta) ta.value = text;
    if (persona.traits && typeof persona.traits === 'object') {
      ['liveliness', 'aggression', 'sociability', 'caution'].forEach(function(k) {
        if (typeof persona.traits[k] === 'number' && isFinite(persona.traits[k])) {
          draft.traits[k] = Math.max(0, Math.min(1, persona.traits[k]));
          var el = document.getElementById('pet-inst-trait-' + k);
          if (el) el.value = String(draft.traits[k]);
          var vEl = document.getElementById('pet-inst-trait-val-' + k);
          if (vEl) vEl.textContent = draft.traits[k].toFixed(2);
        }
      });
    }
    _petInstDirty = true;
    toast(trPet('petInstancePersonaFilled', 'Loaded default persona from manifest'), 'success');
  } catch (e) {
    toast(t('failed', [e.message]), 'error');
  }
}

async function addPetInstance(snap) {
  var list = getInstancesList(snap);
  var defaultAppearance = (snap && snap.builtinPets && snap.builtinPets[0] && snap.builtinPets[0].id) || DEFAULT_BUILTIN_PET_ID;
  var payload = {
    petId: defaultAppearance,
    name: 'Pet ' + (list.length + 1),
    enabled: true,
    size: 180,
    harnessEnabled: false
  };
  try {
    var res = await apiPost('/pet/instances', payload);
    if (!res || res.error) {
      toast(t('failed', [(res && res.error) || 'create failed']), 'error');
      return;
    }
    if (res.instance && res.instance.id) {
      cancelPersonaGeneration();
      _petSelectedInstanceId = res.instance.id;
      _petInstDraft = normalizeInstDraft(res.instance);
      _petInstDirty = false;
    }
    if (res.state && typeof window.__petApplySnapshot === 'function') {
      window.__petApplySnapshot(res.state);
    }
    var instHost = document.getElementById('pet-modal-instances-host');
    if (instHost && res.state) renderInstancesHost(instHost, res.state, true);
    if (res.instance && res.instance.id) loadInstanceMemory(res.instance.id);
    toast(trPet('petInstanceAdded', 'Pet instance added'), 'success');
  } catch (e) {
    toast(t('failed', [e.message]), 'error');
  }
}

async function saveSelectedPetInstance() {
  var d = _petInstDraft;
  if (!d || !d.id) return;
  cancelPersonaGeneration();
  var payload = {
    name: String(d.name || '').trim(),
    petId: d.petId,
    enabled: !!d.enabled,
    size: Math.min(360, Math.max(60, parseInt(d.size, 10) || 180)),
    model: String(d.model || '').trim(),
    personaPrompt: String(d.personaPrompt || ''),
    traits: {
      liveliness: d.traits.liveliness,
      aggression: d.traits.aggression,
      sociability: d.traits.sociability,
      caution: d.traits.caution
    },
    webSearchEnabled: !!d.webSearchEnabled,
    harnessEnabled: !!d.harnessEnabled,
    combatArchetype: d.combatArchetype || ''
  };
  try {
    var res = await apiPatch('/pet/instances/' + encodeURIComponent(d.id), payload);
    if (res && res.instance) {
      _petInstDraft = normalizeInstDraft(res.instance);
    }
    _petInstDirty = false;
    if (res && res.state && typeof window.__petApplySnapshot === 'function') {
      window.__petApplySnapshot(res.state);
    }
    var instHost = document.getElementById('pet-modal-instances-host');
    if (instHost && res && res.state) renderInstancesHost(instHost, res.state, true);
    toast(trPet('petInstanceSaved', 'Pet instance settings saved'), 'success');
  } catch (e) {
    toast(t('failed', [e.message]), 'error');
  }
}

async function deletePetInstance(draft) {
  var snap = window.__petStateSnapshot;
  var list = getInstancesList(snap);
  if (list.length <= 1) {
    toast(trPet('petInstanceDeleteLast', 'At least one pet instance must remain'), 'error');
    return;
  }
  var ok = await openPetConfirmDialog(trPet('petInstanceDeleteConfirm', 'Delete pet instance "{0}" and its memory?', [draft.name || draft.id]));
  if (!ok) return;
  try {
    var res = await apiDelete('/pet/instances/' + encodeURIComponent(draft.id));
    if (!res || res.error) {
      toast(t('failed', [(res && res.error) || 'delete failed']), 'error');
      return;
    }
    if (window.__petSocial && typeof window.__petSocial.resetMemoryCache === 'function') {
      window.__petSocial.resetMemoryCache(draft.id);
    }
    if (res.state) {
      cancelPersonaGeneration();
      var nextList = getInstancesList(res.state);
      _petSelectedInstanceId = nextList[0] ? nextList[0].id : 'default';
      _petInstDraft = nextList[0] ? normalizeInstDraft(nextList[0]) : null;
      _petInstDirty = false;
      if (typeof window.__petApplySnapshot === 'function') window.__petApplySnapshot(res.state);
      var instHost = document.getElementById('pet-modal-instances-host');
      if (instHost) renderInstancesHost(instHost, res.state, true);
      loadInstanceMemory(_petSelectedInstanceId);
    }
    toast(trPet('petInstanceDeleted', 'Pet instance deleted'), 'success');
  } catch (e) {
    toast(t('failed', [e.message]), 'error');
  }
}

async function compactSelectedInstanceMemory() {
  var d = _petInstDraft;
  if (!d || !d.id) return;
  var mm = (window.__petSocial && typeof window.__petSocial.getMemoryManager === 'function')
    ? window.__petSocial.getMemoryManager()
    : null;
  if (!mm || !String(d.model || '').trim()) {
    toast(trPet('petMemoryCompactNeedModel', 'Configure a model for this pet (or open stage) to run LLM compaction'), 'info');
    return;
  }
  try {
    var beforeDoc = await mm.get(d.id);
    var beforeAt = (beforeDoc && beforeDoc.lastCompactedAt) || 0;
    var afterDoc = await mm.compact(d.id, String(d.model).trim(), { force: true });
    var afterAt = (afterDoc && afterDoc.lastCompactedAt) || 0;
    await loadInstanceMemory(d.id);
    if (afterAt > beforeAt) {
      toast(trPet('petMemoryCompacted', 'Memory compacted'), 'success');
    } else {
      toast(trPet('petMemoryCompactNotNeeded', 'Not enough older memories to compact yet'), 'info');
    }
  } catch (e) {
    toast(t('failed', [e.message]), 'error');
  }
}

async function resetSelectedInstanceMemory() {
  var d = _petInstDraft;
  if (!d || !d.id) return;
  var ok = await openPetConfirmDialog(trPet('petMemoryResetConfirm', 'Clear all relations and memories for "{0}"? This cannot be undone.', [d.name || d.id]));
  if (!ok) return;
  try {
    var res = await apiPost('/pet/instances/' + encodeURIComponent(d.id) + '/memory/reset', {});
    if (!res || res.error) {
      toast(t('failed', [(res && res.error) || 'reset failed']), 'error');
      return;
    }
    if (window.__petSocial && typeof window.__petSocial.resetMemoryCache === 'function') {
      window.__petSocial.resetMemoryCache(d.id);
    }
    _petMemoryState = { instanceId: d.id, loading: false, data: res };
    renderMemoryPanelOnly();
    toast(trPet('petMemoryResetDone', 'Pet memory cleared'), 'success');
  } catch (e) {
    toast(t('failed', [e.message]), 'error');
  }
}

// ===================== Main Modal Body Renderer =====================

function renderPetModalBody(snap) {
  var outerBody = document.getElementById('pet-modal-body');
  if (!outerBody || !snap) return;

  var cfg = snap.config || {};
  var enabled = !!cfg.enabled;
  var size = cfg.size || 180;
  var activeId = cfg.petId || DEFAULT_BUILTIN_PET_ID;
  var baseAnim = snap.baseAnimation || 'idle';
  var builtins = snap.builtinPets || [];
  var customs = cfg.customPets || [];

  var containers = ensurePetModalContainers(outerBody);
  var body = containers.live;
  var globalHost = containers.globalHost;
  var instHost = containers.instHost;
  var advHost = containers.advHost;

  if (!_petModalAdvDraft) {
    _petModalAdvDraft = normalizePetAdvDraft(window.__settings && window.__settings.assistant && window.__settings.assistant.advancedMode);
  }

  // 1. 持久全局控制与自治社交区（独立于 SSE 重绘）
  renderGlobalHost(globalHost, snap);

  // 2. 持久多实例编辑器与记忆面板（打字编辑 personaPrompt 不丢字/不失焦）
  renderInstancesHost(instHost, snap, false);

  // 3. 实时状态条 + 外观画廊 + 动态动画预览 + 导入动作
  body.textContent = '';

  var statusBar = document.createElement('div');
  statusBar.className = 'pet-status-bar';

  var statusLeft = document.createElement('div');
  statusLeft.className = 'pet-status-left';
  var dot = document.createElement('span');
  dot.className = 'pet-status-dot pet-state-' + baseAnim;
  var statusLbl = document.createElement('span');
  statusLbl.className = 'pet-status-text';
  statusLbl.textContent = t('petCurrentState') + ': ' + petStateLabel(baseAnim);
  statusLeft.appendChild(dot);
  statusLeft.appendChild(statusLbl);

  var statusActions = document.createElement('div');
  statusActions.className = 'pet-status-actions';

  var wakeBtn = document.createElement('button');
  wakeBtn.type = 'button';
  wakeBtn.className = 'btn btn-sm';
  wakeBtn.textContent = t('petWake');
  wakeBtn.addEventListener('click', function() {
    apiPost('/pet/wake', { instanceId: _petSelectedInstanceId || '' }).then(function(res) {
      if (res && !res.error && typeof window.__petApplySnapshot === 'function') window.__petApplySnapshot(res);
    }).catch(function(e) { toast(t('failed', [e.message]), 'error'); });
  });
  statusActions.appendChild(wakeBtn);

  if (baseAnim === 'review' || baseAnim === 'failed') {
    var ackBtn = document.createElement('button');
    ackBtn.type = 'button';
    ackBtn.className = 'btn btn-sm btn-primary';
    ackBtn.textContent = t('petAcknowledge');
    ackBtn.addEventListener('click', function() {
      apiPost('/pet/ack', { instanceId: _petSelectedInstanceId || '' }).then(function(res) {
        if (res && !res.error && typeof window.__petApplySnapshot === 'function') window.__petApplySnapshot(res);
      }).catch(function(e) { toast(t('failed', [e.message]), 'error'); });
    });
    statusActions.appendChild(ackBtn);
  }
  statusBar.appendChild(statusLeft);
  statusBar.appendChild(statusActions);
  body.appendChild(statusBar);

  // 兼容顶层主实例尺寸与默认模型快捷入口
  var galTitle = document.createElement('div');
  galTitle.className = 'pet-section-title';
  galTitle.textContent = t('petChooseCompanion');
  body.appendChild(galTitle);

  var grid = document.createElement('div');
  grid.className = 'pet-gallery-grid';

  function makePetCard(item) {
    var card = document.createElement('div');
    card.className = 'pet-card' + (item.id === activeId ? ' active' : '');
    card.dataset.petId = item.id;

    var thumb = document.createElement('div');
    thumb.className = 'pet-card-thumb';
    thumb.appendChild(buildAppearanceThumbEl(item, 60, '', item.label));

    var info = document.createElement('div');
    info.className = 'pet-card-info';
    var nameEl = document.createElement('div');
    nameEl.className = 'pet-card-name';
    nameEl.textContent = item.label;
    nameEl.title = item.label;
    var badge = document.createElement('span');
    badge.className = 'badge pet-card-badge';
    badge.textContent = item.badge;
    info.appendChild(nameEl);
    info.appendChild(badge);

    card.appendChild(thumb);
    card.appendChild(info);

    card.addEventListener('click', async function() {
      if (item.id === activeId) return;
      try {
        var res = await apiPatch('/pet/config', { petId: item.id });
        if (typeof window.__petApplySnapshot === 'function') window.__petApplySnapshot(res);
      } catch (e) {
        toast(t('failed', [e.message]), 'error');
      }
    });

    if (item.removable) {
      var delBtn = document.createElement('button');
      delBtn.type = 'button';
      delBtn.className = 'pet-card-delete';
      delBtn.title = t('delete');
      delBtn.textContent = '×';
      delBtn.addEventListener('click', async function(ev) {
        ev.stopPropagation();
        try {
          var res = await apiDelete('/pet/custom/' + encodeURIComponent(item.id));
          if (res && res.error) {
            toast(t('failed', [res.error]), 'error');
            return;
          }
          if (window.TinyLabPet && typeof window.TinyLabPet.revokePetAssetCache === 'function') {
            window.TinyLabPet.revokePetAssetCache(item.id);
          }
          if (res && res.state && typeof window.__petApplySnapshot === 'function') {
            window.__petApplySnapshot(res.state);
          }
          toast(t('petDeleted'), 'success');
        } catch (e) {
          toast(t('failed', [e.message]), 'error');
        }
      });
      card.appendChild(delBtn);
    }
    return card;
  }

  builtins.forEach(function(b) {
    var bInfo = appearanceById(snap, b.id);
    grid.appendChild(makePetCard({
      id: b.id,
      label: b.label,
      thumbUrl: bInfo.thumbUrl,
      sprite: bInfo.sprite,
      sheetUrls: bInfo.sheetUrls,
      badge: b.kind === 'bundle' ? (t('petKindBuiltin') + ' · .codex-pet') : t('petKindBuiltin'),
      removable: false
    }));
  });

  customs.forEach(function(cp) {
    var cpInfo = appearanceById(snap, cp.id);
    grid.appendChild(makePetCard({
      id: cp.id,
      label: cp.label || 'Custom Pet',
      thumbUrl: cpInfo.thumbUrl,
      sprite: cpInfo.sprite,
      sheetUrls: cpInfo.sheetUrls,
      badge: cp.kind === 'bundle' ? '.codex-pet' : t('petKindImage'),
      removable: true
    }));
  });

  body.appendChild(grid);

  var previewSec = buildPetAnimationPreviewSection(snap, activeId, enabled);
  if (previewSec) body.appendChild(previewSec);

  var importBar = document.createElement('div');
  importBar.className = 'pet-import-bar';

  var imgInput = document.createElement('input');
  imgInput.type = 'file';
  imgInput.accept = '.png,.apng,.gif,.webp,.svg,.jpg,.jpeg,image/*';
  imgInput.hidden = true;
  imgInput.addEventListener('change', function() {
    if (imgInput.files && imgInput.files[0]) {
      uploadPetImageFile(imgInput.files[0]);
      imgInput.value = '';
    }
  });

  var zipInput = document.createElement('input');
  zipInput.type = 'file';
  zipInput.accept = '.zip,.codex-pet';
  zipInput.hidden = true;
  zipInput.addEventListener('change', function() {
    if (zipInput.files && zipInput.files[0]) {
      uploadPetBundleZip(zipInput.files[0]);
      zipInput.value = '';
    }
  });

  var btnImg = document.createElement('button');
  btnImg.type = 'button';
  btnImg.className = 'btn btn-sm';
  btnImg.textContent = t('petUploadImage');
  btnImg.addEventListener('click', function() { imgInput.click(); });

  var btnZip = document.createElement('button');
  btnZip.type = 'button';
  btnZip.className = 'btn btn-sm';
  btnZip.textContent = t('petImportBundleZip');
  btnZip.addEventListener('click', function() { zipInput.click(); });

  var btnDir = document.createElement('button');
  btnDir.type = 'button';
  btnDir.className = 'btn btn-sm';
  btnDir.textContent = t('petImportBundleFolder');
  btnDir.addEventListener('click', importPetBundleViaBrowse);

  var btnExport = document.createElement('button');
  btnExport.type = 'button';
  btnExport.className = 'btn btn-sm';
  btnExport.id = 'pet-export-btn';
  btnExport.textContent = trPet('petExportBundle', 'Export .codex-pet');
  btnExport.title = trPet('petExportBundleHint', 'Export the selected pet as a reusable .codex-pet bundle archive.');
  btnExport.addEventListener('click', function() {
    exportSelectedPetBundle(activeId, btnExport).catch(function() {});
  });

  var btnCopySkill = document.createElement('button');
  btnCopySkill.type = 'button';
  btnCopySkill.className = 'btn btn-sm pet-copy-skill-btn';
  btnCopySkill.id = 'pet-copy-skill-btn';
  btnCopySkill.textContent = t('petCopyAuthoringSkill');
  btnCopySkill.title = t('petCopyAuthoringSkillHint');
  btnCopySkill.addEventListener('click', function() {
    copyPetAuthoringSkill().catch(function() {});
  });

  var btnGuide = document.createElement('button');
  btnGuide.type = 'button';
  btnGuide.className = 'btn btn-sm';
  btnGuide.id = 'pet-open-guide-btn';
  btnGuide.textContent = trPet('petShowGuide', 'Show Pet Creation Guide');
  btnGuide.title = trPet('petShowGuideHint', 'Open the interactive pet creation guide in your default browser.');
  btnGuide.addEventListener('click', function() {
    openPetCreationGuide(btnGuide).catch(function() {});
  });

  importBar.appendChild(imgInput);
  importBar.appendChild(zipInput);
  importBar.appendChild(btnImg);
  importBar.appendChild(btnZip);
  importBar.appendChild(btnDir);
  importBar.appendChild(btnExport);
  importBar.appendChild(btnCopySkill);
  importBar.appendChild(btnGuide);
  body.appendChild(importBar);

  var hint = document.createElement('div');
  hint.className = 'pet-import-hint muted';
  hint.textContent = t('petImportHint');
  body.appendChild(hint);

  // 4. Assistant Advanced Mode（独立持久容器，绝不随 SSE 重建）
  if (!advHost.children || advHost.children.length === 0) {
    advHost.appendChild(buildPetAdvancedModeSection());
  }
}

function buildPetAdvancedModeSection() {
  var adv = _petModalAdvDraft || normalizePetAdvDraft(window.__settings && window.__settings.assistant && window.__settings.assistant.advancedMode);
  var markDirty = function() {
    _petModalAdvDirty = true;
    var cur = readPetAdvFromDom();
    if (cur) _petModalAdvDraft = cur;
  };

  var sec = document.createElement('div');
  sec.className = 'pet-adv-section';
  sec.id = 'assistant-section-advanced';

  var head = document.createElement('div');
  head.className = 'pet-adv-header';
  var title = document.createElement('div');
  title.className = 'pet-section-title';
  title.textContent = t('assistantAdvTitle') || 'Advanced Mode (Local Automation)';
  head.appendChild(title);
  sec.appendChild(head);

  var desc = document.createElement('div');
  desc.className = 'pet-control-desc muted';
  desc.textContent = t('assistantAdvDesc') || 'Allow opt-in local workspace file tools and shell commands. Off by default and strictly local-only.';
  sec.appendChild(desc);

  var enRow = document.createElement('div');
  enRow.className = 'pet-control-row';
  var enText = document.createElement('div');
  enText.className = 'pet-control-text';
  var enLbl = document.createElement('div');
  enLbl.className = 'pet-control-label';
  enLbl.textContent = t('assistantAdvEnabled') || 'Enable Advanced Mode';
  var enHint = document.createElement('div');
  enHint.className = 'pet-control-desc muted';
  enHint.textContent = t('assistantAdvEnabledHint') || 'Master switch required before chat sessions can toggle Advanced Mode.';
  enText.appendChild(enLbl);
  enText.appendChild(enHint);

  var enSw = document.createElement('label');
  enSw.className = 'toggle-switch';
  var enInp = document.createElement('input');
  enInp.type = 'checkbox';
  enInp.id = 'settings-assistant-adv-enabled';
  enInp.checked = !!adv.enabled;
  enInp.addEventListener('change', markDirty);
  var enSlider = document.createElement('span');
  enSlider.className = 'toggle-slider';
  enSw.appendChild(enInp);
  enSw.appendChild(enSlider);
  enRow.appendChild(enText);
  enRow.appendChild(enSw);
  sec.appendChild(enRow);

  var grid = document.createElement('div');
  grid.className = 'pet-adv-grid';

  var wsGroup = document.createElement('div');
  wsGroup.className = 'form-group';
  var wsLbl = document.createElement('label');
  wsLbl.className = 'pet-adv-field-label';
  wsLbl.htmlFor = 'settings-assistant-adv-workspace';
  wsLbl.textContent = t('assistantAdvWorkspace') || 'Workspace Root';
  var wsRow = document.createElement('div');
  wsRow.className = 'pet-adv-ws-row';
  var wsInp = document.createElement('input');
  wsInp.type = 'text';
  wsInp.id = 'settings-assistant-adv-workspace';
  wsInp.className = 'form-input';
  wsInp.value = adv.workspaceRoot || '';
  wsInp.placeholder = 'workspace';
  wsInp.addEventListener('input', markDirty);
  var wsBtn = document.createElement('button');
  wsBtn.type = 'button';
  wsBtn.className = 'btn btn-sm';
  wsBtn.id = 'settings-assistant-adv-workspace-browse';
  wsBtn.textContent = t('browse') || 'Browse';
  wsBtn.addEventListener('click', function() { browseAssistantWorkspaceRoot(); });
  wsRow.appendChild(wsInp);
  wsRow.appendChild(wsBtn);
  wsGroup.appendChild(wsLbl);
  wsGroup.appendChild(wsRow);
  grid.appendChild(wsGroup);

  var shGroup = document.createElement('div');
  shGroup.className = 'form-group';
  var shLbl = document.createElement('label');
  shLbl.className = 'pet-adv-field-label';
  shLbl.htmlFor = 'settings-assistant-adv-shell';
  shLbl.textContent = t('assistantAdvShell') || 'Shell';
  shGroup.appendChild(shLbl);
  if (typeof renderCustomSelectHtml === 'function') {
    var shHost = document.createElement('div');
    shHost.innerHTML = renderCustomSelectHtml('settings-assistant-adv-shell-wrap', 'settings-assistant-adv-shell', [
      { value: 'auto', label: 'auto' },
      { value: 'powershell', label: 'powershell' },
      { value: 'bash', label: 'bash' }
    ], adv.shell || 'auto');
    var hiddenSh = shHost.querySelector('#settings-assistant-adv-shell');
    if (hiddenSh) hiddenSh.addEventListener('change', markDirty);
    shGroup.appendChild(shHost);
  } else {
    var shSel = document.createElement('select');
    shSel.id = 'settings-assistant-adv-shell';
    shSel.className = 'form-input';
    ['auto', 'powershell', 'bash'].forEach(function(optVal) {
      var opt = document.createElement('option');
      opt.value = optVal;
      opt.textContent = optVal;
      if ((adv.shell || 'auto') === optVal) opt.selected = true;
      shSel.appendChild(opt);
    });
    shSel.value = adv.shell || 'auto';
    shSel.addEventListener('change', markDirty);
    shGroup.appendChild(shSel);
  }
  grid.appendChild(shGroup);

  var toGroup = document.createElement('div');
  toGroup.className = 'form-group';
  var toLbl = document.createElement('label');
  toLbl.className = 'pet-adv-field-label';
  toLbl.htmlFor = 'settings-assistant-adv-timeout';
  toLbl.textContent = t('assistantAdvTimeout') || 'Default Timeout (s)';
  var toInp = document.createElement('input');
  toInp.type = 'number';
  toInp.id = 'settings-assistant-adv-timeout';
  toInp.className = 'form-input';
  toInp.min = '5';
  toInp.max = '600';
  toInp.value = String(adv.defaultTimeoutSec !== undefined && adv.defaultTimeoutSec !== null ? adv.defaultTimeoutSec : 120);
  toInp.addEventListener('input', markDirty);
  toGroup.appendChild(toLbl);
  toGroup.appendChild(toInp);
  grid.appendChild(toGroup);

  var stGroup = document.createElement('div');
  stGroup.className = 'form-group';
  var stLbl = document.createElement('label');
  stLbl.className = 'pet-adv-field-label';
  stLbl.htmlFor = 'settings-assistant-adv-stall';
  stLbl.textContent = t('assistantAdvStall') || 'Stall Guard Timeout (s)';
  var stInp = document.createElement('input');
  stInp.type = 'number';
  stInp.id = 'settings-assistant-adv-stall';
  stInp.className = 'form-input';
  stInp.min = '10';
  stInp.max = '300';
  stInp.value = String(adv.stallTimeoutSec !== undefined && adv.stallTimeoutSec !== null ? adv.stallTimeoutSec : 90);
  stInp.addEventListener('input', markDirty);
  stGroup.appendChild(stLbl);
  stGroup.appendChild(stInp);
  grid.appendChild(stGroup);

  sec.appendChild(grid);

  var checks = document.createElement('div');
  checks.className = 'pet-adv-checks';

  function addAdvCheck(id, text, checked, isWarning) {
    var lbl = document.createElement('label');
    lbl.className = 'pet-adv-check' + (isWarning ? ' is-warning' : '');
    var cb = document.createElement('input');
    cb.type = 'checkbox';
    cb.id = id;
    cb.checked = !!checked;
    cb.addEventListener('change', markDirty);
    lbl.appendChild(cb);
    lbl.appendChild(document.createTextNode(' ' + text));
    checks.appendChild(lbl);
  }

  addAdvCheck('settings-assistant-adv-autoro', t('assistantAdvAutoRO') || 'Auto-approve strict read-only shell commands in tiered policy', adv.autoApproveReadOnlyShell !== false, false);
  addAdvCheck('settings-assistant-adv-reqdest', t('assistantAdvReqDest') || 'Require confirmation for destructive commands even in auto policy', adv.requireConfirmOnDestructive !== false, false);
  addAdvCheck('settings-assistant-adv-outside', t('assistantAdvOutside') || 'Allow paths outside Workspace Root (sensitive system paths remain blocked)', !!adv.allowOutsideWorkspace, true);
  sec.appendChild(checks);

  var actions = document.createElement('div');
  actions.className = 'pet-adv-actions';
  var saveBtn = document.createElement('button');
  saveBtn.type = 'button';
  saveBtn.className = 'btn btn-sm btn-primary';
  saveBtn.id = 'pet-adv-save-btn';
  saveBtn.textContent = t('save') || 'Save';
  saveBtn.addEventListener('click', function() {
    if (typeof withLoading === 'function') {
      withLoading(saveBtn, function() { return savePetAdvancedMode(); });
    } else {
      savePetAdvancedMode();
    }
  });
  actions.appendChild(saveBtn);
  sec.appendChild(actions);

  return sec;
}

async function browseAssistantWorkspaceRoot() {
  if (typeof beginNativePickerLock === 'function' && !beginNativePickerLock('directory')) return;
  try {
    var picked = await apiPost('/browse', { mode: 'directory' });
    if (!picked || !picked.path) return;
    var el = document.getElementById('settings-assistant-adv-workspace');
    if (el) el.value = picked.path;
    _petModalAdvDirty = true;
    var cur = readPetAdvFromDom();
    if (cur) {
      cur.workspaceRoot = picked.path;
      _petModalAdvDraft = cur;
    } else if (_petModalAdvDraft) {
      _petModalAdvDraft.workspaceRoot = picked.path;
    }
  } catch (e) {
    toast(t('failed', [e.message]), 'error');
  } finally {
    if (typeof endNativePickerLock === 'function') endNativePickerLock();
  }
}

async function savePetAdvancedMode() {
  var adv = readPetAdvFromDom() || _petModalAdvDraft;
  if (!adv) return;
  var payload = {
    enabled: !!adv.enabled,
    workspaceRoot: String(adv.workspaceRoot || '').trim(),
    shell: String(adv.shell || 'auto'),
    defaultTimeoutSec: parseInt(adv.defaultTimeoutSec, 10) || 120,
    stallTimeoutSec: parseInt(adv.stallTimeoutSec, 10) || 90,
    autoApproveReadOnlyShell: adv.autoApproveReadOnlyShell !== false,
    requireConfirmOnDestructive: adv.requireConfirmOnDestructive !== false,
    allowOutsideWorkspace: !!adv.allowOutsideWorkspace
  };
  try {
    await apiPatch('/settings', { assistant: { advancedMode: payload } });
    if (!window.__settings) window.__settings = {};
    window.__settings.assistant = Object.assign({}, window.__settings.assistant || {}, { advancedMode: payload });
    _petModalAdvDraft = normalizePetAdvDraft(payload);
    _petModalAdvDirty = false;
    if (document.getElementById('pet-modal-adv-host')) {
      renderPetAdvancedModeHost();
    }
    toast(t('assistantSaved'), 'success');
  } catch (e) {
    toast(t('failed', [e.message]), 'error');
  }
}

function buildPetAnimationPreviewSection(snap, activeId, petEnabled) {
  var Pet = window.TinyLabPet;
  if (!Pet || typeof Pet.resolvePetModel !== 'function' || typeof Pet.createPetRenderer !== 'function') {
    return null;
  }
  if (_petPreviewRenderer) {
    try { _petPreviewRenderer.destroy(); } catch (_) {}
    _petPreviewRenderer = null;
  }
  var model = Pet.resolvePetModel(snap, '');
  var anims = typeof Pet.listPetAnimations === 'function' ? Pet.listPetAnimations(model) : [];
  var sheetCount = (model.sprite && model.sprite.sheets) ? Object.keys(model.sprite.sheets).length : 0;

  if (_petPreviewPetId !== activeId) {
    _petPreviewPetId = activeId;
    _petPreviewAnimName = anims.length > 0 ? anims[0].name : '';
    _petPreviewPaused = false;
  } else if (anims.length > 0) {
    var exists = false;
    for (var i = 0; i < anims.length; i++) {
      if (anims[i].name === _petPreviewAnimName) { exists = true; break; }
    }
    if (!exists) _petPreviewAnimName = anims[0].name;
  } else {
    _petPreviewAnimName = '';
  }

  var sec = document.createElement('div');
  sec.className = 'pet-preview-section';
  sec.id = 'pet-anim-preview-section';

  var header = document.createElement('div');
  header.className = 'pet-preview-header';
  var title = document.createElement('div');
  title.className = 'pet-section-title';
  title.textContent = t('petAnimPreviewTitle');
  var badges = document.createElement('div');
  badges.className = 'pet-preview-badges';
  if (sheetCount > 1) {
    var shBadge = document.createElement('span');
    shBadge.className = 'badge';
    shBadge.textContent = t('petSheetCount', [sheetCount]);
    badges.appendChild(shBadge);
  }
  if (anims.length > 0) {
    var animBadge = document.createElement('span');
    animBadge.className = 'badge';
    animBadge.id = 'pet-anim-count-badge';
    animBadge.textContent = t('petAnimCount', [anims.length]);
    badges.appendChild(animBadge);
  }
  header.appendChild(title);
  header.appendChild(badges);
  sec.appendChild(header);

  var card = document.createElement('div');
  card.className = 'pet-preview-card';

  var stage = document.createElement('div');
  stage.className = 'pet-preview-stage';
  var stageHost = document.createElement('div');
  stageHost.id = 'pet-preview-host';
  stage.appendChild(stageHost);

  var info = document.createElement('div');
  info.className = 'pet-preview-info';
  var animTitleEl = document.createElement('div');
  animTitleEl.className = 'pet-preview-anim-title';
  animTitleEl.id = 'pet-preview-anim-title';
  var metaEl = document.createElement('div');
  metaEl.className = 'pet-preview-meta';
  metaEl.id = 'pet-preview-meta';

  var controlsBar = document.createElement('div');
  controlsBar.className = 'pet-preview-controls';

  var pauseBtn = document.createElement('button');
  pauseBtn.type = 'button';
  pauseBtn.className = 'btn btn-sm';
  pauseBtn.id = 'pet-preview-pause-btn';

  var replayBtn = document.createElement('button');
  replayBtn.type = 'button';
  replayBtn.className = 'btn btn-sm';
  replayBtn.id = 'pet-preview-replay-btn';
  replayBtn.textContent = t('petAnimPreviewReplay');

  var triggerBtn = document.createElement('button');
  triggerBtn.type = 'button';
  triggerBtn.className = 'btn btn-sm';
  triggerBtn.id = 'pet-preview-trigger-btn';
  triggerBtn.textContent = t('petAnimPreviewTrigger');
  triggerBtn.disabled = !petEnabled || anims.length === 0;

  controlsBar.appendChild(pauseBtn);
  controlsBar.appendChild(replayBtn);
  if (anims.length > 0) {
    controlsBar.appendChild(triggerBtn);
  }

  info.appendChild(animTitleEl);
  info.appendChild(metaEl);
  info.appendChild(controlsBar);

  card.appendChild(stage);
  card.appendChild(info);
  sec.appendChild(card);

  var renderer = Pet.createPetRenderer(stageHost, { steppedBob: false, followNext: false });
  _petPreviewRenderer = renderer;

  function findAnimByName(name) {
    for (var k = 0; k < anims.length; k++) {
      if (anims[k].name === name) return anims[k];
    }
    return null;
  }

  var chipEls = [];

  function syncPreviewInfo() {
    pauseBtn.textContent = _petPreviewPaused ? t('petAnimPreviewPlay') : t('petAnimPreviewPause');
    animTitleEl.textContent = '';
    metaEl.textContent = '';
    var curAnim = findAnimByName(_petPreviewAnimName);
    if (!curAnim) {
      animTitleEl.textContent = model.label || activeId;
      return;
    }
    var mainLbl = document.createElement('span');
    mainLbl.textContent = curAnim.label;
    animTitleEl.appendChild(mainLbl);
    if (curAnim.label !== curAnim.name) {
      var keySpan = document.createElement('span');
      keySpan.className = 'pet-preview-anim-key code';
      keySpan.textContent = curAnim.name;
      animTitleEl.appendChild(keySpan);
    }

    function addPill(text) {
      var p = document.createElement('span');
      p.className = 'pet-preview-meta-pill';
      p.textContent = text;
      metaEl.appendChild(p);
    }
    addPill(curAnim.frames + 'f');
    if (curAnim.frameDurationsMs && curAnim.frameDurationsMs.length === curAnim.frames) {
      var totalMs = 0;
      for (var d = 0; d < curAnim.frameDurationsMs.length; d++) totalMs += curAnim.frameDurationsMs[d];
      addPill(Math.round(totalMs) + ' ms · ' + t('petAnimCustomTiming'));
    } else {
      addPill(curAnim.fps + ' fps');
    }
    if (sheetCount > 1 && curAnim.sheet) {
      addPill(curAnim.sheet);
    }
    addPill(curAnim.loop ? t('petAnimLoopInfinite') : (t('petAnimLoopOnce') + (curAnim.next ? ' → ' + curAnim.next : '')));
    if (curAnim.tags && curAnim.tags.length > 0) {
      for (var ti = 0; ti < curAnim.tags.length; ti++) {
        addPill('#' + curAnim.tags[ti]);
      }
    }

    for (var ci = 0; ci < chipEls.length; ci++) {
      var isAct = chipEls[ci].dataset.animName === curAnim.name;
      chipEls[ci].classList.toggle('active', isAct);
      chipEls[ci].setAttribute('aria-pressed', isAct ? 'true' : 'false');
    }
  }

  pauseBtn.addEventListener('click', function() {
    _petPreviewPaused = !_petPreviewPaused;
    syncPreviewInfo();
    if (_petPreviewRenderer === renderer) {
      renderer.update({ paused: _petPreviewPaused });
    }
  });

  replayBtn.addEventListener('click', function() {
    _petPreviewPaused = false;
    syncPreviewInfo();
    if (_petPreviewRenderer === renderer) {
      renderer.update({ paused: false });
      if (typeof renderer.replay === 'function') renderer.replay();
    }
  });

  triggerBtn.addEventListener('click', function() {
    if (!_petPreviewAnimName) return;
    apiPost('/pet/action', { action: _petPreviewAnimName, durationMs: 4000 }).then(function(res) {
      if (res && !res.error && typeof window.__petApplySnapshot === 'function') {
        window.__petApplySnapshot(res);
      }
      var curAnim = findAnimByName(_petPreviewAnimName);
      toast(t('petAnimTriggered', [(curAnim && curAnim.label) || _petPreviewAnimName]), 'success');
    }).catch(function(e) { toast(t('failed', [e.message]), 'error'); });
  });

  if (anims.length > 0) {
    var listEl = document.createElement('div');
    listEl.className = 'pet-anim-list';
    listEl.id = 'pet-anim-list';
    for (var ai = 0; ai < anims.length; ai++) {
      (function(anim) {
        var chip = document.createElement('button');
        chip.type = 'button';
        chip.className = 'pet-anim-chip' + (anim.name === _petPreviewAnimName ? ' active' : '');
        chip.dataset.animName = anim.name;
        chip.setAttribute('aria-pressed', anim.name === _petPreviewAnimName ? 'true' : 'false');
        chip.title = anim.name + (anim.sheet && sheetCount > 1 ? ' [' + anim.sheet + ']' : '');
        var textSpan = document.createElement('span');
        textSpan.textContent = anim.label;
        chip.appendChild(textSpan);
        if (sheetCount > 1 && anim.sheet) {
          var shSpan = document.createElement('span');
          shSpan.className = 'pet-anim-chip-sheet';
          shSpan.textContent = anim.sheet;
          chip.appendChild(shSpan);
        }
        chip.addEventListener('click', function() {
          _petPreviewAnimName = anim.name;
          _petPreviewPaused = false;
          syncPreviewInfo();
          if (_petPreviewRenderer === renderer) {
            renderer.update({ overrideAnimation: anim.name, paused: false });
            if (typeof renderer.replay === 'function') renderer.replay();
          }
        });
        chipEls.push(chip);
        listEl.appendChild(chip);
      })(anims[ai]);
    }
    sec.appendChild(listEl);
  } else {
    var emptyEl = document.createElement('div');
    emptyEl.className = 'pet-anim-empty muted';
    emptyEl.textContent = t('petAnimPreviewNone');
    sec.appendChild(emptyEl);
  }

  syncPreviewInfo();

  var myGen = ++_petPreviewGen;
  Pet.resolveRenderablePet(model).then(function(resolved) {
    if (myGen !== _petPreviewGen || _petPreviewRenderer !== renderer) return;
    renderer.update({
      resolved: resolved,
      size: 112,
      baseAnimation: _petPreviewAnimName || 'idle',
      overrideAnimation: _petPreviewAnimName || null,
      paused: _petPreviewPaused
    });
  }).catch(function() {});

  return sec;
}

async function uploadPetImageFile(file) {
  var fd = new FormData();
  fd.append('file', file);
  try {
    var resp = await fetch('/api/pet/import/image', { method: 'POST', body: fd });
    var data = await resp.json();
    if (!resp.ok || data.error) {
      toast(t('failed', [data.error || ('HTTP ' + resp.status)]), 'error');
      return;
    }
    if (data.state && typeof window.__petApplySnapshot === 'function') {
      window.__petApplySnapshot(data.state);
    }
    toast(t('petImported'), 'success');
  } catch (e) {
    toast(t('failed', [e.message]), 'error');
  }
}

async function uploadPetBundleZip(file) {
  var fd = new FormData();
  fd.append('file', file);
  try {
    var resp = await fetch('/api/pet/import/bundle', { method: 'POST', body: fd });
    var data = await resp.json();
    if (!resp.ok || data.error) {
      toast(t('failed', [data.error || ('HTTP ' + resp.status)]), 'error');
      return;
    }
    if (data.state && typeof window.__petApplySnapshot === 'function') {
      window.__petApplySnapshot(data.state);
    }
    toast(t('petImported'), 'success');
  } catch (e) {
    toast(t('failed', [e.message]), 'error');
  }
}

async function importPetBundleViaBrowse() {
  if (typeof beginNativePickerLock === 'function' && !beginNativePickerLock('directory')) return;
  try {
    var picked = await apiPost('/browse', { mode: 'directory' });
    if (!picked || !picked.path) return;
    var data = await apiPost('/pet/import/bundle', { path: picked.path });
    if (!data || data.error) {
      toast(t('failed', [(data && data.error) || 'import failed']), 'error');
      return;
    }
    if (data.state && typeof window.__petApplySnapshot === 'function') {
      window.__petApplySnapshot(data.state);
    }
    toast(t('petImported'), 'success');
  } catch (e) {
    toast(t('failed', [e.message]), 'error');
  } finally {
    if (typeof endNativePickerLock === 'function') endNativePickerLock();
  }
}

async function copyTextWithFallback(text) {
  if (typeof navigator !== 'undefined' && navigator && navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch (_) {}
  }
  if (typeof document !== 'undefined' && document && document.body && typeof document.createElement === 'function') {
    var prevFocus = document.activeElement || null;
    var ta = null;
    try {
      ta = document.createElement('textarea');
      ta.value = text;
      if (typeof ta.setAttribute === 'function') ta.setAttribute('readonly', '');
      if (ta.style) {
        ta.style.position = 'fixed';
        ta.style.top = '-9999px';
        ta.style.left = '-9999px';
        ta.style.opacity = '0';
      }
      document.body.appendChild(ta);
      if (typeof ta.focus === 'function') {
        try { ta.focus({ preventScroll: true }); } catch (_) { ta.focus(); }
      }
      if (typeof ta.select === 'function') ta.select();
      if (typeof ta.setSelectionRange === 'function') ta.setSelectionRange(0, text.length);
      return typeof document.execCommand === 'function' && !!document.execCommand('copy');
    } catch (_) {
      return false;
    } finally {
      if (ta) {
        if (ta.parentNode && typeof ta.parentNode.removeChild === 'function') {
          try { ta.parentNode.removeChild(ta); } catch (_) {}
        } else if (typeof document.body.removeChild === 'function') {
          try { document.body.removeChild(ta); } catch (_) {}
        }
      }
      if (prevFocus && typeof prevFocus.focus === 'function') {
        try { prevFocus.focus({ preventScroll: true }); } catch (_) {
          try { prevFocus.focus(); } catch (__) {}
        }
      }
    }
  }
  return false;
}

async function copyPetAuthoringSkill() {
  try {
    var mod = (typeof window !== 'undefined' && window.TinyLabPetSkill) ? window.TinyLabPetSkill : null;
    var text = '';
    if (mod) {
      text = typeof mod.getSkillMarkdown === 'function' ? mod.getSkillMarkdown() : (mod.SKILL_MARKDOWN || '');
    }
    if (!text) {
      toast(t('petCopyAuthoringSkillFailed'), 'error');
      return false;
    }
    var ok = await copyTextWithFallback(text);
    if (ok) {
      toast(t('petCopyAuthoringSkillCopied'), 'success');
    } else {
      toast(t('petCopyAuthoringSkillFailed'), 'error');
    }
    return ok;
  } catch (_) {
    toast(t('petCopyAuthoringSkillFailed'), 'error');
    return false;
  }
}

function parseExportFilename(disposition, fallbackId) {
  var fallback = String(fallbackId || 'pet').replace(/[^a-zA-Z0-9_-]+/g, '-').replace(/^-+|-+$/g, '') || 'pet';
  if (typeof disposition === 'string' && disposition) {
    var m = disposition.match(/filename="([^"]+)"/i) || disposition.match(/filename=([^;\s]+)/i);
    if (m && m[1]) {
      var raw = m[1].trim().replace(/^["']|["']$/g, '').split(/[\\/]/).pop();
      if (raw && raw.length <= 128) return raw;
    }
  }
  return fallback + '.codex-pet';
}

async function exportSelectedPetBundle(petId, triggerBtn) {
  var targetId = String(petId || '').trim() || DEFAULT_BUILTIN_PET_ID;
  if (triggerBtn) triggerBtn.disabled = true;
  try {
    var resp = await fetch('/api/pet/export/' + encodeURIComponent(targetId), {
      method: 'GET',
      credentials: 'same-origin'
    });
    if (!resp.ok) {
      var errMsg = 'HTTP ' + resp.status;
      try {
        var errJson = await resp.json();
        if (errJson && errJson.error) errMsg = errJson.error;
      } catch (_) {}
      toast(trPet('petExportBundleFailed', 'Export failed: {0}', [errMsg]), 'error');
      return false;
    }
    var disp = (resp.headers && typeof resp.headers.get === 'function') ? resp.headers.get('Content-Disposition') : '';
    var fileName = parseExportFilename(disp, targetId);
    var blob = await resp.blob();
    var objUrl = (typeof URL !== 'undefined' && typeof URL.createObjectURL === 'function')
      ? URL.createObjectURL(blob)
      : '';
    if (!objUrl) {
      toast(trPet('petExportBundleFailed', 'Export failed: {0}', ['Blob URL unavailable']), 'error');
      return false;
    }
    var a = document.createElement('a');
    a.href = objUrl;
    a.download = fileName;
    if (a.style) a.style.display = 'none';
    if (document.body && typeof document.body.appendChild === 'function') {
      document.body.appendChild(a);
    }
    if (typeof a.click === 'function') a.click();
    if (a.parentNode && typeof a.parentNode.removeChild === 'function') {
      try { a.parentNode.removeChild(a); } catch (_) {}
    } else if (document.body && typeof document.body.removeChild === 'function') {
      try { document.body.removeChild(a); } catch (_) {}
    }
    setTimeout(function() {
      if (typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
        try { URL.revokeObjectURL(objUrl); } catch (_) {}
      }
    }, 1000);
    toast(trPet('petExportBundleSuccess', 'Exported {0}', [fileName]), 'success');
    return true;
  } catch (e) {
    toast(trPet('petExportBundleFailed', 'Export failed: {0}', [(e && e.message) || String(e)]), 'error');
    return false;
  } finally {
    if (triggerBtn) triggerBtn.disabled = false;
  }
}

async function openPetCreationGuide(triggerBtn) {
  if (triggerBtn) triggerBtn.disabled = true;
  var fallbackUrl = PET_CREATION_GUIDE_URL;
  try {
    var res = await apiPost('/pet/open-guide', {});
    if (res && res.url) fallbackUrl = res.url;
    if (res && res.ok) {
      toast(trPet('petShowGuideOpened', 'Opened Pet Creation Guide in browser'), 'success');
      return true;
    }
    if (typeof window !== 'undefined' && typeof window.open === 'function') {
      window.open(fallbackUrl, '_blank', 'noopener');
      toast(trPet('petShowGuideOpened', 'Opened Pet Creation Guide in browser'), 'info');
      return true;
    }
    toast(trPet('petShowGuideFailed', 'Could not open guide automatically: {0}', [(res && res.error) || fallbackUrl]), 'error');
    return false;
  } catch (e) {
    if (typeof window !== 'undefined' && typeof window.open === 'function') {
      window.open(fallbackUrl, '_blank', 'noopener');
      toast(trPet('petShowGuideOpened', 'Opened Pet Creation Guide in browser'), 'info');
      return true;
    }
    toast(trPet('petShowGuideFailed', 'Could not open guide automatically: {0}', [(e && e.message) || fallbackUrl]), 'error');
    return false;
  } finally {
    if (triggerBtn) triggerBtn.disabled = false;
  }
}
