// ===================== Desktop Pet Settings Modal =====================
// Provides the control UI for TinyLab's Assistant desktop pet companion:
//   - Master enable toggle, temporary visibility toggle, standalone window toggle
//   - Size slider (60-360 px)
//   - Live Assistant status readout + Wake / Acknowledge actions
//   - Built-in & custom pet gallery selector + safe deletion
//   - Single image upload (PNG/APNG/GIF/WebP/SVG/JPEG)
//   - .codex-pet bundle import (ZIP upload OR native OS directory picker)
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
var _petPreviewRenderer = null;
var _petPreviewPetId = '';
var _petPreviewAnimName = '';
var _petPreviewPaused = false;
var _petPreviewGen = 0;
var _petPreviewObserver = null;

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

function cleanupPetModalState() {
  _petModalGen += 1;
  window.__petModalOnSnapshot = null;
  _petModalAdvDraft = null;
  _petModalAdvDirty = false;
  destroyPetModalPreview();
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
  var advHost = document.getElementById('pet-modal-adv-host');
  if (!live || live.parentNode !== body || !advHost || advHost.parentNode !== body) {
    body.textContent = '';
    live = document.createElement('div');
    live.id = 'pet-modal-live-body';
    live.className = 'pet-modal-live-body';
    advHost = document.createElement('div');
    advHost.id = 'pet-modal-adv-host';
    body.appendChild(live);
    body.appendChild(advHost);
  }
  return { live: live, advHost: advHost };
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

async function openPetModal() {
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

  _petModalAdvDirty = false;
  var initialAdv = (window.__settings && window.__settings.assistant && window.__settings.assistant.advancedMode) || {};
  _petModalAdvDraft = normalizePetAdvDraft(initialAdv);

  renderPetModalBody(snap);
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

function renderPetModalBody(snap) {
  var outerBody = document.getElementById('pet-modal-body');
  if (!outerBody || !snap) return;

  var cfg = snap.config || {};
  var enabled = !!cfg.enabled;
  var visible = cfg.visible !== false;
  var outsideWindow = !!cfg.outsideWindow;
  var size = cfg.size || 180;
  var activeId = cfg.petId || 'builtin-tinylab';
  var baseAnim = snap.baseAnimation || 'idle';
  var builtins = snap.builtinPets || [];
  var customs = cfg.customPets || [];
  var winSupported = !!snap.windowSupported;

  // Split modal into persistent live-pet and Advanced Mode subtrees so live
  // SSE snapshots never destroy/blur in-progress Advanced Mode inputs or
  // overwrite asynchronously refreshed server settings.
  var containers = ensurePetModalContainers(outerBody);
  var body = containers.live;
  var advHost = containers.advHost;

  if (!_petModalAdvDraft) {
    _petModalAdvDraft = normalizePetAdvDraft(window.__settings && window.__settings.assistant && window.__settings.assistant.advancedMode);
  }

  body.textContent = '';

  // 1. Live Assistant State Bar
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
    apiPost('/pet/wake', {}).then(function(res) {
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
      apiPost('/pet/ack', {}).then(function(res) {
        if (res && !res.error && typeof window.__petApplySnapshot === 'function') window.__petApplySnapshot(res);
      }).catch(function(e) { toast(t('failed', [e.message]), 'error'); });
    });
    statusActions.appendChild(ackBtn);
  }
  statusBar.appendChild(statusLeft);
  statusBar.appendChild(statusActions);
  body.appendChild(statusBar);

  // 2. Toggle Controls
  var controls = document.createElement('div');
  controls.className = 'pet-controls-list';

  function addToggleRow(id, label, desc, checked, disabled, onChange) {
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
    controls.appendChild(row);
  }

  addToggleRow('pet-modal-enabled', t('petMasterEnable'), t('petMasterEnableDesc'), enabled, false, async function(val, inp) {
    try {
      var res = await apiPatch('/pet/config', { enabled: val });
      if (typeof window.__petApplySnapshot === 'function') window.__petApplySnapshot(res);
    } catch (e) {
      inp.checked = !val;
      toast(t('failed', [e.message]), 'error');
    }
  });

  addToggleRow('pet-modal-visible', t('petVisible'), t('petVisibleDesc'), visible, !enabled, async function(val, inp) {
    try {
      var res = await apiPatch('/pet/config', { visible: val });
      if (typeof window.__petApplySnapshot === 'function') window.__petApplySnapshot(res);
    } catch (e) {
      inp.checked = !val;
      toast(t('failed', [e.message]), 'error');
    }
  });

  addToggleRow(
    'pet-modal-outside',
    t('petOutsideWindow'),
    winSupported ? t('petOutsideWindowDesc') : t('petOutsideWindowUnsupported'),
    outsideWindow,
    !winSupported,
    async function(val, inp) {
      try {
        var res = await apiPatch('/pet/config', { outsideWindow: val });
        if (typeof window.__petApplySnapshot === 'function') window.__petApplySnapshot(res);
      } catch (e) {
        inp.checked = !val;
        toast(t('failed', [e.message]), 'error');
      }
    }
  );

  // Size slider row
  var sizeRow = document.createElement('div');
  sizeRow.className = 'pet-control-row pet-size-row';
  var sizeText = document.createElement('div');
  sizeText.className = 'pet-control-text';
  var sizeLbl = document.createElement('div');
  sizeLbl.className = 'pet-control-label';
  sizeLbl.textContent = t('petSize');
  var sizeVal = document.createElement('span');
  sizeVal.className = 'pet-size-value code';
  sizeVal.textContent = size + ' px';
  sizeLbl.appendChild(document.createTextNode(' '));
  sizeLbl.appendChild(sizeVal);
  sizeText.appendChild(sizeLbl);

  var range = document.createElement('input');
  range.type = 'range';
  range.min = '60';
  range.max = '360';
  range.step = '4';
  range.value = String(size);
  range.className = 'pet-size-slider';
  range.addEventListener('input', function() {
    sizeVal.textContent = range.value + ' px';
  });
  range.addEventListener('change', async function() {
    var nextSize = parseInt(range.value, 10) || 180;
    try {
      var res = await apiPatch('/pet/config', { size: nextSize });
      if (typeof window.__petApplySnapshot === 'function') window.__petApplySnapshot(res);
    } catch (e) {
      toast(t('failed', [e.message]), 'error');
    }
  });

  sizeRow.appendChild(sizeText);
  sizeRow.appendChild(range);
  controls.appendChild(sizeRow);

  // Default Chat Model selector row
  var configuredModel = typeof cfg.model === 'string' ? cfg.model.trim() : '';
  var resolvedInfo = { model: '', source: 'none', invalidConfigured: false };
  if (typeof petResolveModel === 'function') {
    resolvedInfo = petResolveModel(configuredModel, _petModalModels, _petModalQuickSlots);
  }
  var modelRow = document.createElement('div');
  modelRow.className = 'pet-control-row pet-model-row';
  var modelText = document.createElement('div');
  modelText.className = 'pet-control-text';
  var modelLbl = document.createElement('div');
  modelLbl.className = 'pet-control-label';
  modelLbl.textContent = t('petDefaultModel');
  var modelValWrap = document.createElement('div');
  modelValWrap.className = 'pet-model-value-wrap';
  var modelValSpan = document.createElement('span');
  modelValSpan.className = 'code muted';
  modelValSpan.id = 'pet-default-model-display';
  if (!configuredModel) {
    var autoTarget = resolvedInfo.model || t('petModelNoneAvailable');
    modelValSpan.textContent = t('petModelAutoLabel', [autoTarget]);
  } else {
    modelValSpan.textContent = configuredModel;
  }
  modelValWrap.appendChild(modelValSpan);

  if (_petModalModelsLoaded && configuredModel && resolvedInfo.invalidConfigured) {
    var warnBadge = document.createElement('span');
    warnBadge.className = 'pet-model-warn-badge';
    warnBadge.id = 'pet-default-model-warning';
    warnBadge.textContent = t('petModelInvalidWarning');
    modelValWrap.appendChild(warnBadge);
  }

  var modelDesc = document.createElement('div');
  modelDesc.className = 'pet-control-desc muted';
  modelDesc.textContent = t('petDefaultModelDesc');
  modelText.appendChild(modelLbl);
  modelText.appendChild(modelValWrap);
  modelText.appendChild(modelDesc);

  var modelPickBtn = document.createElement('button');
  modelPickBtn.type = 'button';
  modelPickBtn.className = 'btn btn-sm';
  modelPickBtn.id = 'pet-default-model-btn';
  modelPickBtn.textContent = t('petDefaultModelSelect');
  modelPickBtn.addEventListener('click', async function() {
    await refreshPetModalModels();
    if (typeof openPetModelPicker !== 'function') {
      toast(t('failed', ['model picker unavailable']), 'error');
      return;
    }
    openPetModelPicker({
      currentModel: configuredModel,
      models: _petModalModels,
      quickslots: _petModalQuickSlots,
      onSelect: async function(selectedModel) {
        try {
          var res = await apiPatch('/pet/config', { model: selectedModel || '' });
          if (res && !res.error && typeof window.__petApplySnapshot === 'function') {
            window.__petApplySnapshot(res);
          } else {
            renderPetModalBody(res && res.config ? res : snap);
          }
          toast(t('petModelSaved'), 'success');
        } catch (e) {
          toast(t('failed', [e.message]), 'error');
        }
      }
    });
  });

  modelRow.appendChild(modelText);
  modelRow.appendChild(modelPickBtn);
  controls.appendChild(modelRow);

  body.appendChild(controls);

  // 3. Pet Gallery Section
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
    var img = document.createElement('img');
    img.src = item.thumbUrl;
    img.alt = item.label;
    img.draggable = false;
    thumb.appendChild(img);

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
    grid.appendChild(makePetCard({
      id: b.id,
      label: b.label,
      thumbUrl: b.url,
      badge: t('petKindBuiltin'),
      removable: false
    }));
  });

  customs.forEach(function(cp) {
    var thumbUrl = '/api/pet/assets/' + encodeURIComponent(cp.id) + '/' + encodeURIComponent(cp.fileName);
    grid.appendChild(makePetCard({
      id: cp.id,
      label: cp.label || 'Custom Pet',
      thumbUrl: thumbUrl,
      badge: cp.kind === 'bundle' ? '.codex-pet' : t('petKindImage'),
      removable: true
    }));
  });

  body.appendChild(grid);

  // 3.5 Dynamic Animation List & Live Preview for Selected Pet
  var previewSec = buildPetAnimationPreviewSection(snap, activeId, enabled);
  if (previewSec) body.appendChild(previewSec);

  // 4. Import Actions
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

  var btnCopySkill = document.createElement('button');
  btnCopySkill.type = 'button';
  btnCopySkill.className = 'btn btn-sm pet-copy-skill-btn';
  btnCopySkill.id = 'pet-copy-skill-btn';
  btnCopySkill.textContent = t('petCopyAuthoringSkill');
  btnCopySkill.title = t('petCopyAuthoringSkillHint');
  btnCopySkill.addEventListener('click', function() {
    copyPetAuthoringSkill().catch(function() {});
  });

  importBar.appendChild(imgInput);
  importBar.appendChild(zipInput);
  importBar.appendChild(btnImg);
  importBar.appendChild(btnZip);
  importBar.appendChild(btnDir);
  importBar.appendChild(btnCopySkill);
  body.appendChild(importBar);

  var hint = document.createElement('div');
  hint.className = 'pet-import-hint muted';
  hint.textContent = t('petImportHint');
  body.appendChild(hint);

  // 5. Assistant Advanced Mode (Local Automation) — mounted once in its own
  // persistent host so live pet SSE refreshes never interrupt editing.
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

  // Master enable switch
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

  // 2-column grid for Workspace Root / Shell / Default Timeout / Stall Timeout
  var grid = document.createElement('div');
  grid.className = 'pet-adv-grid';

  // Workspace Root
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

  // Shell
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

  // Default Timeout (s)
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

  // Stall Guard Timeout (s)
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

  // Safety policy checkboxes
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

  // Save bar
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
    } catch (_) {
      // Fall through to execCommand fallback
    }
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
