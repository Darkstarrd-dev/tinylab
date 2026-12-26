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

  var closeBtn = document.getElementById('pet-modal-close-btn');
  if (closeBtn) {
    closeBtn.addEventListener('click', function() {
      window.__petModalOnSnapshot = null;
      closeModalOverlay();
    });
  }

  window.__petModalOnSnapshot = function(nextSnap) {
    if (!document.getElementById('pet-modal-body')) {
      window.__petModalOnSnapshot = null;
      return;
    }
    renderPetModalBody(nextSnap);
  };

  renderPetModalBody(snap);
  refreshPetModalModels().then(function() {
    if (document.getElementById('pet-modal-body')) {
      renderPetModalBody(window.__petStateSnapshot || snap);
    }
  });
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
  var key = map[stateName] || 'petStateIdle';
  return t(key);
}

function renderPetModalBody(snap) {
  var body = document.getElementById('pet-modal-body');
  if (!body || !snap) return;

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

  importBar.appendChild(imgInput);
  importBar.appendChild(zipInput);
  importBar.appendChild(btnImg);
  importBar.appendChild(btnZip);
  importBar.appendChild(btnDir);
  body.appendChild(importBar);

  var hint = document.createElement('div');
  hint.className = 'pet-import-hint muted';
  hint.textContent = t('petImportHint');
  body.appendChild(hint);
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
