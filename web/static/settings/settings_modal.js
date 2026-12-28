// ===================== Settings Modal Functions =====================
// All open*/save* settings modals (port / proxy / rotation / timeouts /
// password / path / appearance) plus the shared modal shells and the
// port-change restart polling flow. Split from endpoint.js (2026-07-31).

function openSettingsModal(title, bodyHtml) {
  var overlay = document.getElementById('modal-overlay');
  overlay.innerHTML = '\
    <div class="modal" style="min-width:400px;max-width:520px">\
      <div class="modal-title">' + escapeHtml(title) + '</div>\
      <div class="modal-body">' + bodyHtml + '</div>\
      <div class="modal-footer">\
        <button type="button" class="btn btn-ghost" onclick="closeModalOverlay()">' + t('cancel') + '</button>\
        <button type="button" class="btn btn-primary" id="settings-modal-save">' + t('save') + '</button>\
      </div>\
    </div>';
  requestAnimationFrame(function() {
    overlay.classList.add('show');
    var input = overlay.querySelector('input:not([type="hidden"]), textarea, select');
    if (input) {
      if (input.type === 'checkbox' || input.type === 'radio') {
        var textInput = overlay.querySelector('input[type="text"], input[type="number"], textarea');
        if (textInput) input = textInput;
      }
      input.focus();
      if (typeof input.select === 'function' && input.tagName === 'INPUT' && (input.type === 'text' || input.type === 'number' || input.type === '' || !input.type)) {
        input.select();
      }
    }
  });
}

function changeStepper(inputId, delta) {
  var input = document.getElementById(inputId);
  if (!input) return;
  var min = input.hasAttribute('min') ? parseInt(input.getAttribute('min'), 10) : null;
  var max = input.hasAttribute('max') ? parseInt(input.getAttribute('max'), 10) : null;
  var hasVal = input.value !== '' && input.value !== null && !isNaN(parseInt(input.value, 10));
  var step = delta || 1;
  var val = hasVal ? parseInt(input.value, 10) : (step > 0 && min !== null && min > 0 ? min - step : 0);
  var newVal = val + step;
  if (input.hasAttribute('placeholder') && min !== null && newVal < min) {
    input.value = '';
  } else {
    if (min !== null && !isNaN(min) && newVal < min) newVal = min;
    if (max !== null && !isNaN(max) && newVal > max) newVal = max;
    input.value = newVal;
  }
  input.dispatchEvent(new Event('input', { bubbles: true }));
  input.dispatchEvent(new Event('change', { bubbles: true }));
}

function openPortModal() {
  var s = window.__settings;
  openSettingsModal(t('listenPort'),
    '<p class="muted">' + escapeHtml(t('listenPortDesc')) + '</p>\
    <div class="form-group" style="margin-top:16px">\
      <label>' + escapeHtml(t('listenPort')) + '</label>\
      ' + renderStepperHtml('settings-modal-port', s.port, { min: 1, max: 65535, style: 'max-width:200px' }) + '\
    </div>'
  );
  document.getElementById('settings-modal-save').onclick = function() {
    withLoading(this, function() { return savePortModal(); });
  };
}

function openProxyModal() {
  var s = window.__settings;
  openSettingsModal(t('proxySettings'),
    '<p class="muted">' + escapeHtml(t('proxyDesc')) + '</p>\
    <div class="settings-form-grid" style="margin-top:16px">\
      <div class="form-group"><label>' + t('proxyHost') + '</label>\
        <input type="text" class="input" id="settings-modal-proxy-host" value="' + (s.proxy ? escapeHtml(s.proxy.host) : '') + '" placeholder="127.0.0.1">\
      </div>\
      <div class="form-group"><label>' + t('proxyPort') + '</label>\
        <input type="text" class="input" id="settings-modal-proxy-port" value="' + (s.proxy ? escapeHtml(s.proxy.port) : '') + '" placeholder="2080">\
      </div>\
    </div>'
  );
  document.getElementById('settings-modal-save').onclick = function() {
    withLoading(this, function() { return saveProxyModal(); });
  };
}

function openPathModal() {
  openPathSettingsModal({ title: t('pathSettings'), sections: { defaultDir: true, docDir: true, imageDir: true, logDir: true, gamesDir: true, musicDir: true, storyDir: true, ytDlpPath: true, ffmpegPath: true } });
}

function openAssistantModal() {
  var s = window.__settings;
  var a = (s && s.assistant) || {};
  // Draft action list for the editor (plain objects, safe to mutate freely).
  window.__assistantActions = (a.actions || []).map(function(x) {
    return {
      name: x.name || '',
      spritesheetPath: x.spritesheetPath || '',
      cols: x.cols || 1,
      rows: x.rows || 1,
      frameStart: x.frameStart || 0,
      frameEnd: (x.frameEnd !== undefined ? x.frameEnd : 0),
      fps: x.fps || 8,
      mirror: !!x.mirror
    };
  });
  // Assistant presets (sprite animations) are now aliases into the inner
  // model-presets store ({configDir}/assistant/model-presets.json). Load
  // them synchronously from that store when available so outer and inner
  // see the same list. Fall back to legacy assistant.presets from config.
  var inner = null;
  try {
    if (typeof __assistantMSLoadForOuter === 'function') {
      var cached = __assistantMSLoadForOuter();
      if (cached && Array.isArray(cached.presets) && cached.presets.length) inner = cached;
    }
  } catch (eOuter) {}
  if (inner) {
    window.__assistantPresets = inner.presets.map(function(p) {
      return { name: p.name || '', actions: (p.actions || []).map(function(x) {
        return { name: x.name || '', spritesheetPath: x.spritesheetPath || '', cols: x.cols || 1, rows: x.rows || 1, frameStart: x.frameStart || 0, frameEnd: (x.frameEnd !== undefined ? x.frameEnd : 0), fps: x.fps || 8, mirror: !!x.mirror };
      })};
    });
    window.__assistantPresetSel = inner.active || (inner.presets[0] ? inner.presets[0].name : '');
    window.__assistantMSOuterBound = true;
  } else {
    window.__assistantPresets = (a.presets || []).map(function(p) {
      return {
        name: p.name || '',
        actions: (p.actions || []).map(function(x) {
          return {
            name: x.name || '',
            spritesheetPath: x.spritesheetPath || '',
            cols: x.cols || 1,
            rows: x.rows || 1,
            frameStart: x.frameStart || 0,
            frameEnd: (x.frameEnd !== undefined ? x.frameEnd : 0),
            fps: x.fps || 8,
            mirror: !!x.mirror
          };
        })
      };
    });
    window.__assistantMSOuterBound = false;
  }
  // Redesigned layout (2026-08-30): matches Appearance/Rotation rhythm —
  // wider modal, section blocks with dividers, two-column grids for
  // settings-like rows, and a clean preset-actions-state progression.
  // Keeps every existing id/class so behavior, tests, and CSS hooks remain intact.
  var assistantBody =
    '<style id="assistant-modal-style">' +
      '.assistant-modal .modal-body{padding-top:10px}' +
      '.assistant-head-desc{margin:4px 0 16px;line-height:1.55}' +
      '.assistant-section{padding:14px 0;border-top:1px solid var(--glass-border)}' +
      '.assistant-section:first-of-type{border-top:none;padding-top:0}' +
      '.assistant-section-head{display:flex;align-items:center;justify-content:space-between;gap:12px;margin-bottom:10px}' +
      '.assistant-section-title{font-size:13px;font-weight:700;letter-spacing:-0.02em;color:var(--text);margin:0}' +
      '.assistant-section-sub{margin:0 0 10px;color:var(--text-muted);font-size:12px;line-height:1.5}' +
      '.assistant-field-label{display:block;font-size:12px;font-weight:600;color:var(--text-secondary);margin-bottom:6px}' +
      '.assistant-hint{margin-top:6px;color:var(--text-muted);font-size:12px;line-height:1.5}' +
      '.assistant-grid-2{display:grid;grid-template-columns:1fr 1fr;gap:14px 16px;align-items:start}' +
      '.assistant-grid-2 .form-group{margin:0}' +
      '.assistant-model-row{display:flex;gap:8px;align-items:center}' +
      '.assistant-model-row #settings-assistant-model-btn{flex:1;min-width:0}' +
      '.assistant-debug-row{display:flex;align-items:center;justify-content:space-between;gap:12px;padding:10px 12px;border:1px solid var(--glass-border);border-radius:var(--radius-md);background:var(--glass-bg)}' +
      '.assistant-debug-row .muted{font-size:12px;line-height:1.5}' +
      '.assistant-actions-shell{border:1px solid var(--glass-border);border-radius:var(--radius-md);background:var(--glass-bg);padding:10px}' +
      '.assistant-preset-quick{display:flex;gap:6px;margin-top:10px;flex-wrap:wrap}' +
      '.assistant-state-card{border:1px solid var(--glass-border);border-radius:var(--radius-md);background:var(--glass-bg);padding:8px;overflow:hidden}' +
      '@media(max-width:640px){.assistant-grid-2{grid-template-columns:1fr}.assistant-modal{max-width:min(94vw,760px)!important}}' +
    '</style>' +
    '<p class="muted assistant-head-desc">' + escapeHtml(t('assistantSettingsDesc')) + '</p>' +
    '<div class="assistant-section" id="assistant-section-preset">' +
      '<div class="assistant-section-head"><h3 class="assistant-section-title">' + escapeHtml(t('assistantPreset') || 'Assistant Preset') + '</h3></div>' +
      '<div id="assistant-preset-bar"></div>' +
    '</div>' +
    '<div class="assistant-section" id="assistant-section-actions">' +
      '<div class="assistant-section-head"><h3 class="assistant-section-title">' + escapeHtml(t('assistantActions')) + '</h3></div>' +
      '<div class="assistant-actions-shell">' +
        '<div id="settings-assistant-actions"></div>' +
        '<div class="assistant-preset-quick">' +
          '<button type="button" class="btn btn-ghost" style="padding:5px 12px;font-size:12px" data-tooltip="' + escapeHtml(t('assistantPresetDesc')) + '" onclick="assistantAddPreset(\'move\')">' + escapeHtml(t('assistantPresetMove') || 'Move preset') + '</button>' +
          '<button type="button" class="btn btn-ghost" style="padding:5px 12px;font-size:12px" data-tooltip="' + escapeHtml(t('assistantPresetDesc')) + '" onclick="assistantAddPreset(\'pet\')">' + escapeHtml(t('assistantPresetPet')) + '</button>' +
          '<button type="button" class="btn btn-ghost" style="padding:5px 12px;font-size:12px" data-tooltip="' + escapeHtml(t('assistantPresetDesc')) + '" onclick="assistantAddPreset(\'platformer\')">' + escapeHtml(t('assistantPresetPlatformer')) + '</button>' +
          '<button type="button" class="btn btn-ghost" style="padding:5px 12px;font-size:12px" data-tooltip="' + escapeHtml(t('assistantPresetDesc')) + '" onclick="assistantAddPreset(\'topdown\')">' + escapeHtml(t('assistantPresetTopdown')) + '</button>' +
        '</div>' +
        '<p class="assistant-hint" style="margin-top:10px">' + escapeHtml(t('assistantActionListHint')) + '</p>' +
      '</div>' +
    '</div>' +
    '<div class="assistant-section" id="assistant-state-matrix-group">' +
      '<div class="assistant-section-head"><h3 class="assistant-section-title">' + escapeHtml(t('assistantStateMatrix')) + '</h3></div>' +
      '<p class="assistant-section-sub">' + escapeHtml(t('assistantStateMatrixDesc')) + '</p>' +
      '<div id="assistant-state-matrix" class="assistant-state-card"></div>' +
    '</div>' +
    (function() {
      var adv = a.advancedMode || {};
      var autoRO = adv.autoApproveReadOnlyShell !== false;
      var reqDest = adv.requireConfirmOnDestructive !== false;
      var sh = adv.shell || 'auto';
      return '<div class="assistant-section" id="assistant-section-advanced">' +
        '<div class="assistant-section-head"><h3 class="assistant-section-title">' + escapeHtml(t('assistantAdvTitle') || 'Advanced Mode (Local Automation)') + '</h3></div>' +
        '<p class="assistant-section-sub">' + escapeHtml(t('assistantAdvDesc') || 'Allow opt-in local workspace file tools and shell commands. Off by default and strictly local-only.') + '</p>' +
        '<div class="assistant-debug-row" style="margin-bottom:12px">' +
          '<div><strong>' + escapeHtml(t('assistantAdvEnabled') || 'Enable Advanced Mode') + '</strong><div class="muted">' + escapeHtml(t('assistantAdvEnabledHint') || 'Master switch required before chat sessions can toggle Advanced Mode.') + '</div></div>' +
          '<label class="toggle-switch"><input type="checkbox" id="settings-assistant-adv-enabled"' + (adv.enabled ? ' checked' : '') + '><span class="toggle-slider"></span></label>' +
        '</div>' +
        '<div class="assistant-grid-2">' +
          '<div class="form-group"><label class="assistant-field-label" for="settings-assistant-adv-workspace">' + escapeHtml(t('assistantAdvWorkspace') || 'Workspace Root') + '</label>' +
            '<div style="display:flex;gap:6px;align-items:center">' +
              '<input type="text" id="settings-assistant-adv-workspace" class="form-input" style="flex:1;min-width:0" value="' + escapeHtml(adv.workspaceRoot || '') + '" placeholder="workspace">' +
              '<button type="button" class="btn btn-sm" id="settings-assistant-adv-workspace-browse" onclick="browseAssistantWorkspaceRoot()">' + escapeHtml(t('browse') || 'Browse') + '</button>' +
            '</div>' +
          '</div>' +
          '<div class="form-group"><label class="assistant-field-label" for="settings-assistant-adv-shell">' + escapeHtml(t('assistantAdvShell') || 'Shell') + '</label>' +
            (typeof renderCustomSelectHtml === 'function'
              ? renderCustomSelectHtml('settings-assistant-adv-shell-wrap', 'settings-assistant-adv-shell', [
                  { value: 'auto', label: 'auto' },
                  { value: 'powershell', label: 'powershell' },
                  { value: 'bash', label: 'bash' }
                ], sh)
              : '<select id="settings-assistant-adv-shell" class="form-input">' +
                  '<option value="auto"' + (sh === 'auto' ? ' selected' : '') + '>auto</option>' +
                  '<option value="powershell"' + (sh === 'powershell' ? ' selected' : '') + '>powershell</option>' +
                  '<option value="bash"' + (sh === 'bash' ? ' selected' : '') + '>bash</option>' +
                '</select>') +
          '</div>' +
          '<div class="form-group"><label class="assistant-field-label" for="settings-assistant-adv-timeout">' + escapeHtml(t('assistantAdvTimeout') || 'Default Timeout (s)') + '</label>' +
            '<input type="number" id="settings-assistant-adv-timeout" class="form-input" min="5" max="600" value="' + escapeHtml(String(adv.defaultTimeoutSec || 120)) + '">' +
          '</div>' +
          '<div class="form-group"><label class="assistant-field-label" for="settings-assistant-adv-stall">' + escapeHtml(t('assistantAdvStall') || 'Stall Guard Timeout (s)') + '</label>' +
            '<input type="number" id="settings-assistant-adv-stall" class="form-input" min="10" max="300" value="' + escapeHtml(String(adv.stallTimeoutSec || 90)) + '">' +
          '</div>' +
        '</div>' +
        '<div style="display:flex;flex-direction:column;gap:8px;margin-top:12px">' +
          '<label style="display:flex;align-items:center;gap:8px;font-size:12px"><input type="checkbox" id="settings-assistant-adv-autoro"' + (autoRO ? ' checked' : '') + '> ' + escapeHtml(t('assistantAdvAutoRO') || 'Auto-approve strict read-only shell commands in tiered policy') + '</label>' +
          '<label style="display:flex;align-items:center;gap:8px;font-size:12px"><input type="checkbox" id="settings-assistant-adv-reqdest"' + (reqDest ? ' checked' : '') + '> ' + escapeHtml(t('assistantAdvReqDest') || 'Require confirmation for destructive commands even in auto policy') + '</label>' +
          '<label style="display:flex;align-items:center;gap:8px;font-size:12px;color:var(--warning, #f59e0b)"><input type="checkbox" id="settings-assistant-adv-outside"' + (adv.allowOutsideWorkspace ? ' checked' : '') + '> ' + escapeHtml(t('assistantAdvOutside') || 'Allow paths outside Workspace Root (sensitive system paths remain blocked)') + '</label>' +
        '</div>' +
      '</div>';
    })()
  openSettingsModal(t('assistantSettings'), assistantBody);
  // Widen to Appearance-like scale: existing modal is 520px, Appearance uses 760px.
  var _amModal = document.querySelector('#modal-overlay .modal');
  if (_amModal) {
    _amModal.classList.add('assistant-modal');
    _amModal.style.maxWidth = '760px';
    _amModal.style.minWidth = '560px';
    _amModal.style.width = 'min(760px, calc(100vw - 32px))';
  }
  try { if (typeof renderAssistantPresetBar === 'function') renderAssistantPresetBar(); } catch(ePB) {}
  renderAssistantActions();
  try { if (typeof renderAssistantStateMatrix === 'function') renderAssistantStateMatrix(); } catch(eSM2) {}
  var _amSave = document.getElementById('settings-modal-save');
  if (_amSave) _amSave.onclick = function() { withLoading(this, function() { return saveAssistantModal(); }); };
}

function openRotationModal() {
  var s = window.__settings;
  var rot = s.rotation || {};
  var strategyOptions = [
    { value: 'fill-first', label: t('fillFirst') },
    { value: 'round-robin', label: t('roundRobin') },
    { value: 'failover', label: t('failover') }
  ];
  openSettingsModal(t('rotationSettings'),
    '<p class="muted">' + escapeHtml(t('rotationDesc')) + '</p>\
    <div class="settings-form-grid" style="margin-top:16px">\
      <div class="form-group form-group-full"><label>' + t('strategy') + '</label>\
        ' + renderCustomSelectHtml('settings-rotation-strategy-wrap', 'settings-modal-strategy', strategyOptions, rot.strategy || 'fill-first') + '\
      </div>\
      <div class="form-group"><label>' + t('stickyLimit') + '</label>\
        ' + renderStepperHtml('settings-modal-stickyLimit', rot.stickyLimit || 3, { min: 1 }) + '\
      </div>\
      <div class="form-group"><label>' + t('maxRetries') + '</label>\
        ' + renderStepperHtml('settings-modal-maxRetries', rot.maxRetries || 5, { min: 1 }) + '\
      </div>\
      <div class="form-group"><label>' + t('retryDelay') + '</label>\
        ' + renderStepperHtml('settings-modal-retryDelaySec', rot.retryDelaySec || 5, { min: 1 }) + '\
      </div>\
      <div class="form-group"><label>' + t('backoffMax') + '</label>\
        ' + renderStepperHtml('settings-modal-backoffMaxSec', rot.backoffMaxSec || 300, { min: 1 }) + '\
      </div>\
    </div>'
  );
  document.getElementById('settings-modal-save').onclick = function() {
    withLoading(this, function() { return saveRotationModal(); });
  };
}

function openServerTimeoutModal() {
  var s = window.__settings;
  var server = s.server || {};
  openSettingsModal(t('serverTimeoutSettings'),
    '<p class="muted">' + escapeHtml(t('serverTimeoutDesc')) + '</p>\
    <div class="settings-form-grid" style="margin-top:16px">\
      <div class="form-group"><label>' + t('readTimeout') + '</label>\
        ' + renderStepperHtml('settings-modal-readTimeoutSec', server.readTimeoutSec || 300, { min: 1 }) + '\
      </div>\
      <div class="form-group"><label>' + t('writeTimeout') + '</label>\
        ' + renderStepperHtml('settings-modal-writeTimeoutSec', server.writeTimeoutSec || 300, { min: 1 }) + '\
      </div>\
      <div class="form-group"><label>' + t('idleTimeout') + '</label>\
        ' + renderStepperHtml('settings-modal-idleTimeoutSec', server.idleTimeoutSec || 120, { min: 1 }) + '\
      </div>\
      <div class="form-group"><label>' + t('upstreamTimeout') + '</label>\
        ' + renderStepperHtml('settings-modal-upstreamTimeoutSec', server.upstreamTimeoutSec || 300, { min: 1 }) + '\
      </div>\
    </div>'
  );
  document.getElementById('settings-modal-save').onclick = function() {
    withLoading(this, function() { return saveServerTimeoutModal(); });
  };
}

function openPasswordModal() {
  var s = window.__settings;
  var hasPassword = s.security && s.security.hasPassword;
  var hint = hasPassword ? '<p class="muted">' + escapeHtml(t('passwordChangeHint')) + '</p>' : '<p class="muted">' + escapeHtml(t('passwordProtectionDesc')) + '</p>';
  openSettingsModal(t('passwordProtection'),
    hint + '\
    <div class="form-group" style="margin-top:16px">\
      <label>' + t('newPassword') + '</label>\
      <input type="password" class="input" id="settings-modal-new-password" placeholder="' + t('newPasswordPlaceholder') + '" autofocus>\
    </div>'
  );
  document.getElementById('settings-modal-save').onclick = function() {
    withLoading(this, function() { return savePasswordModal(); });
  };
}

// ===================== Theme Modal =====================

function openThemeModal() {
  var title = t('appearance');
  var bodyHtml = '<div id="theme-modal-picker-container" class="theme-modal-picker"></div>'
    + '<div class="style-modal-section"><div class="style-modal-title">' + t('themeStyle') + '</div>'
    + '<div id="style-modal-picker-container"></div></div>'
    + '<div class="style-modal-section"><div class="style-modal-title">' + t('langAndFontSize') + '</div>'
    + '<div id="lang-font-modal-container"></div></div>';
  openSettingsModal(title, bodyHtml);
  var modalEl = document.querySelector('#modal-overlay .modal');
  if (modalEl) {
    modalEl.style.maxWidth = '760px';
    modalEl.classList.add('modal-theme-dialog');
  }
  ThemeSystem.renderThemePicker('theme-modal-picker-container');
  ThemeSystem.renderStylePicker('style-modal-picker-container');
  renderLangAndFontSizePicker('lang-font-modal-container');
  var saveBtn = document.getElementById('settings-modal-save');
  if (saveBtn) {
    saveBtn.onclick = function() {
      closeModalOverlay();
    };
  }
  requestAnimationFrame(function() {
    setTimeout(function() {
      var initialFocus = document.querySelector('#theme-modal-picker-container [data-group="dark"] .theme-card.active')
        || document.querySelector('#theme-modal-picker-container [data-group="dark"] .theme-card.selected')
        || document.querySelector('#theme-modal-picker-container [data-group="dark"] .theme-card');
      if (initialFocus) {
        initialFocus.focus();
      }
    }, 60);
  });
}

function renderLangAndFontSizePicker(containerId) {
  var container = typeof containerId === 'string' ? document.getElementById(containerId) : containerId;
  if (!container) return;
  var currLang = typeof currentLang === 'function' ? currentLang() : 'en';
  var currFont = document.documentElement.getAttribute('data-font-size') || 's';

  container.innerHTML = '\
    <div class="lang-font-row">\
      <div class="lang-font-group">\
        <span class="lang-font-label">' + t('language') + '</span>\
        <div class="segmented-control">\
          <button type="button" class="segmented-btn' + (currLang === 'en' ? ' active' : '') + '" onclick="setLang(\'en\');">English</button>\
          <button type="button" class="segmented-btn' + (currLang === 'cn' ? ' active' : '') + '" onclick="setLang(\'cn\');">中文</button>\
        </div>\
      </div>\
      <div class="lang-font-group">\
        <span class="lang-font-label">' + t('fontSize') + '</span>\
        <div class="segmented-control">\
          <button type="button" class="segmented-btn' + (currFont === 's' ? ' active' : '') + '" onclick="setFontSize(\'s\'); renderLangAndFontSizePicker(\'lang-font-modal-container\');">' + t('fontSmall') + '</button>\
          <button type="button" class="segmented-btn' + (currFont === 'm' ? ' active' : '') + '" onclick="setFontSize(\'m\'); renderLangAndFontSizePicker(\'lang-font-modal-container\');">' + t('fontMedium') + '</button>\
          <button type="button" class="segmented-btn' + (currFont === 'l' ? ' active' : '') + '" onclick="setFontSize(\'l\'); renderLangAndFontSizePicker(\'lang-font-modal-container\');">' + t('fontLarge') + '</button>\
        </div>\
      </div>\
    </div>';
}

// ===================== Modal Save Functions =====================

async function savePortModal() {
  var port = parseInt(document.getElementById('settings-modal-port').value);
  if (!port || port < 1 || port > 65535) {
    toast(t('invalidPort'), 'error');
    return;
  }
  var ok = await confirmModal(t('confirmRestart'));
  if (!ok) return;
  try {
    var resp = await apiPatch('/settings', { port: port });
    if (resp.error) {
      toast(resp.error, 'error', 5000);
      return;
    }
    closeModalOverlay();
    if (resp.restart) {
      showRestarting(port);
      pollNewPort(port);
    } else {
      toast(t('portSaved'), 'success');
    }
  } catch (e) {
    toast(t('failed', [e.message]), 'error');
  }
}

async function saveProxyModal() {
  var host = document.getElementById('settings-modal-proxy-host').value.trim();
  var port = document.getElementById('settings-modal-proxy-port').value.trim();
  var enabled = document.getElementById('proxy-toggle').checked;
  if (enabled) {
    if (!host) {
      toast(t('proxyHostRequired') || 'Proxy host is required', 'error');
      return;
    }
    var portNum = parseInt(port, 10);
    if (!port || isNaN(portNum) || portNum < 1 || portNum > 65535) {
      toast(t('invalidPort'), 'error');
      return;
    }
  }
  try {
    await apiPatch('/settings', { proxy: { enabled: enabled, host: host, port: port } });
    if (window.__settings) {
      window.__settings.proxy = { enabled: enabled, host: host, port: port };
    }
    toast(t('proxySaved'), 'success');
    closeModalOverlay();
  } catch (e) {
    toast(t('failed', [e.message]), 'error');
  }
}

async function saveAssistantModal() {
  var actions = (window.__assistantActions || []).map(function(a) {
    return {
      name: a.name || '',
      spritesheetPath: a.spritesheetPath || '',
      cols: Math.max(1, parseInt(a.cols, 10) || 1),
      rows: Math.max(1, parseInt(a.rows, 10) || 1),
      frameStart: Math.max(0, parseInt(a.frameStart, 10) || 0),
      frameEnd: Math.max(0, parseInt(a.frameEnd, 10) || 0),
      fps: Math.max(1, parseInt(a.fps, 10) || 8),
      mirror: !!a.mirror
    };
  });
  var presets = (window.__assistantPresets || []).map(function(p) {
    return {
      name: (p.name || '').trim(),
      actions: (p.actions || []).map(function(a) {
        return {
          name: a.name || '',
          spritesheetPath: a.spritesheetPath || '',
          cols: Math.max(1, parseInt(a.cols, 10) || 1),
          rows: Math.max(1, parseInt(a.rows, 10) || 1),
          frameStart: Math.max(0, parseInt(a.frameStart, 10) || 0),
          frameEnd: Math.max(0, parseInt(a.frameEnd, 10) || 0),
          fps: Math.max(1, parseInt(a.fps, 10) || 8),
          mirror: !!a.mirror
        };
      })
    };
  }).filter(function(p) { return !!p.name; });
  var patchAssistant = { actions: actions, presets: presets };
  var advEnabledEl = document.getElementById('settings-assistant-adv-enabled');
  if (advEnabledEl) {
    var advWsEl = document.getElementById('settings-assistant-adv-workspace');
    var advShEl = document.getElementById('settings-assistant-adv-shell');
    var advToEl = document.getElementById('settings-assistant-adv-timeout');
    var advStEl = document.getElementById('settings-assistant-adv-stall');
    var advRoEl = document.getElementById('settings-assistant-adv-autoro');
    var advDeEl = document.getElementById('settings-assistant-adv-reqdest');
    var advOutEl = document.getElementById('settings-assistant-adv-outside');
    patchAssistant.advancedMode = {
      enabled: !!advEnabledEl.checked,
      workspaceRoot: advWsEl ? String(advWsEl.value || '').trim() : '',
      shell: advShEl ? String(advShEl.value || 'auto') : 'auto',
      defaultTimeoutSec: advToEl ? (parseInt(advToEl.value, 10) || 120) : 120,
      stallTimeoutSec: advStEl ? (parseInt(advStEl.value, 10) || 90) : 90,
      autoApproveReadOnlyShell: advRoEl ? !!advRoEl.checked : true,
      requireConfirmOnDestructive: advDeEl ? !!advDeEl.checked : true,
      allowOutsideWorkspace: advOutEl ? !!advOutEl.checked : false
    };
  }
  try {
    await apiPatch('/settings', { assistant: patchAssistant });
    if (window.__settings) {
      window.__settings.assistant = Object.assign({}, window.__settings.assistant, patchAssistant);
    }
    window.__assistantActions = null;
    window.__assistantPresets = null;
    window.__assistantPresetSel = '';
    toast(t('assistantSaved'), 'success');
    closeModalOverlay();
  } catch (e) {
    toast(t('failed', [e.message]), 'error');
  }
}

async function browseAssistantWorkspaceRoot() {
  if (typeof beginNativePickerLock === 'function' && !beginNativePickerLock('directory')) return;
  try {
    var picked = await apiPost('/browse', { mode: 'directory' });
    if (!picked || !picked.path) return;
    var el = document.getElementById('settings-assistant-adv-workspace');
    if (el) el.value = picked.path;
  } catch (e) {
    toast(t('failed', [e.message]), 'error');
  } finally {
    if (typeof endNativePickerLock === 'function') endNativePickerLock();
  }
}

async function saveRotationModal() {
  var rotation = {
    strategy: document.getElementById('settings-modal-strategy').value,
    stickyLimit: parseInt(document.getElementById('settings-modal-stickyLimit').value),
    maxRetries: parseInt(document.getElementById('settings-modal-maxRetries').value),
    retryDelaySec: parseInt(document.getElementById('settings-modal-retryDelaySec').value),
    backoffMaxSec: parseInt(document.getElementById('settings-modal-backoffMaxSec').value),
  };
  try {
    await apiPatch('/settings', { rotation: rotation });
    if (window.__settings) {
      window.__settings.rotation = Object.assign({}, window.__settings.rotation || {}, rotation);
    }
    toast(t('rotationSaved'), 'success');
    closeModalOverlay();
  } catch (e) {
    toast(t('failed', [e.message]), 'error');
  }
}

async function saveServerTimeoutModal() {
  var server = {
    readTimeoutSec: parseInt(document.getElementById('settings-modal-readTimeoutSec').value) || 300,
    writeTimeoutSec: parseInt(document.getElementById('settings-modal-writeTimeoutSec').value) || 300,
    idleTimeoutSec: parseInt(document.getElementById('settings-modal-idleTimeoutSec').value) || 120,
    upstreamTimeoutSec: parseInt(document.getElementById('settings-modal-upstreamTimeoutSec').value) || 300,
  };
  try {
    var resp = await apiPatch('/settings', { server: server });
    if (window.__settings) {
      window.__settings.server = Object.assign({}, window.__settings.server || {}, server);
    }
    closeModalOverlay();
    if (resp.restart) {
      showRestarting(resp.port);
      pollNewPort(resp.port);
    } else {
      toast(t('serverTimeoutSaved'), 'success');
    }
  } catch (e) {
    toast(t('failed', [e.message]), 'error');
  }
}

async function savePasswordModal() {
  var newPw = document.getElementById('settings-modal-new-password');
  if (!newPw || !newPw.value) {
    toast(t('enterPassword'), 'error');
    return;
  }
  try {
    var result = await apiPatch('/settings', { security: { password: newPw.value } });
    if (result && result.csrfToken) window.__setCsrfToken(result.csrfToken);
    toast(t('passwordSaved'), 'success');
    closeModalOverlay();
    // Update page toggle to reflect enabled state.
    var toggle = document.getElementById('password-toggle');
    if (toggle) toggle.checked = true;
    // Refresh settings cache so hasPassword is updated.
    window.__settings = await apiGet('/settings');
  } catch (e) {
    toast(t('failed', [e.message]), 'error');
  }
}

// ===================== Port-change restart flow =====================

function showRestarting(newPort) {
  var overlay = document.getElementById('modal-overlay');
  overlay.innerHTML = '<div class="modal" style="text-align:center;min-width:280px">' +
    '<div style="margin:16px auto;width:28px;height:28px;border:3px solid var(--border);border-top-color:var(--accent);border-radius:50%;animation:spin .6s linear infinite"></div>' +
    '<div class="modal-title">' + t('restarting') + '</div>' +
    '<p class="muted mt-12">' + t('restartingDesc', [newPort]) + '</p>' +
    '</div>';
  overlay.classList.add('show');
  overlay.onclick = null;
}

async function pollNewPort(newPort) {
  var newBase = 'http://127.0.0.1:' + newPort;
  var startTime = Date.now();
  var timeout = 15000;
  while (Date.now() - startTime < timeout) {
    try {
      await fetch(newBase + '/api/settings');
      window.location.href = newBase + '/';
      return;
    } catch (e) {
      await new Promise(function(r) { setTimeout(r, 500); });
    }
  }
  var overlay = document.getElementById('modal-overlay');
  overlay.innerHTML = '<div class="modal" style="text-align:center;min-width:280px">' +
    '<div class="modal-title">' + t('restartFailed') + '</div>' +
    '<p class="muted mt-12">' + t('restartFailedDesc') + '</p>' +
    '<div class="modal-footer" style="justify-content:center;margin-top:16px"><button type="button" class="btn btn-primary" onclick="location.reload()">' + t('close') + '</button></div>' +
    '</div>';
}

function openInfoModal(title, bodyHtml) {
  var overlay = document.getElementById('modal-overlay');
  overlay.innerHTML = '\
    <div class="modal" style="min-width:400px;max-width:520px">\
      <div class="modal-title">' + escapeHtml(title) + '</div>\
      <div class="modal-body">' + bodyHtml + '</div>\
      <div class="modal-footer" style="justify-content:center">\
        <button type="button" class="btn btn-primary" onclick="closeModalOverlay()">' + t('close') + '</button>\
      </div>\
    </div>';
  requestAnimationFrame(function() { overlay.classList.add('show'); });
}
