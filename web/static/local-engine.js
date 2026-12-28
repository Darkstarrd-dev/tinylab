// Local Engine Manager Modal (opened from Settings left sidebar).
// Mirrors the full Local Engine API surface: config CRUD (EngineSpec),
// lifecycle controls (start/stop/stop-all/logs), and editable API calls.

var localEnginesModalState = {
  enabled: false,
  controlEnabled: false,
  readOnly: false,
  engines: []
};

async function localEngineApiFetch(path, options) {
  options = options || {};
  var headers = { 'Content-Type': 'application/json' };
  if (typeof getCsrfToken === 'function') {
    var csrf = getCsrfToken();
    if (csrf) headers['X-CSRF-Token'] = csrf;
  }
  var init = { method: options.method || 'GET', headers: headers };
  if (options.body !== undefined) {
    init.body = typeof options.body === 'string' ? options.body : JSON.stringify(options.body);
  }
  var response = await fetch('/api/local-engines' + path, init);
  var text = await response.text();
  var data = null;
  try { data = text ? JSON.parse(text) : null; } catch (e) { data = null; }
  if (!response.ok || (data && data.error)) {
    var msg = data && (typeof data.error === 'string' ? data.error : (data.error.message || data.error.code)) || response.statusText || text;
    if (data && data.details && data.details.hint) {
      msg += ' — ' + data.details.hint;
    }
    throw new Error(msg || ('HTTP ' + response.status));
  }
  return data;
}

function openLocalEngineModal() {
  var overlay = document.getElementById('modal-overlay');
  if (!overlay) return;
  overlay.innerHTML = '\
    <div class="modal-box" style="max-width:860px;width:94vw">\
      <div class="flex mb-12" style="justify-content:space-between;align-items:center;gap:8px">\
        <div class="flex" style="align-items:center;gap:8px">\
          <h3 id="le-modal-title" style="margin:0">' + t('localEngine') + '</h3>\
          <span id="le-enabled-badge" class="badge"></span>\
        </div>\
        <button type="button" class="btn btn-sm" onclick="closeModalOverlay()">' + t('close') + '</button>\
      </div>\
      <div id="le-modal-body" style="max-height:74vh;overflow-y:auto;padding-right:2px"></div>\
    </div>';
  requestAnimationFrame(function() { overlay.classList.add('show'); });
  refreshLocalEngineModal();
}

async function refreshLocalEngineModal() {
  var body = document.getElementById('le-modal-body');
  if (body) body.innerHTML = '<p class="muted">' + t('loading') + '...</p>';
  try {
    var data = await localEngineApiFetch('');
    localEnginesModalState = {
      enabled: !!(data && data.enabled),
      controlEnabled: !!(data && data.controlEnabled),
      readOnly: !!(data && data.readOnly),
      engines: (data && data.engines) || []
    };
    syncLocalEngineToggleState(localEnginesModalState.enabled);
    renderLocalEngineListView();
  } catch (e) {
    if (body) body.innerHTML = '<div class="badge badge-invalid">' + escapeHtml(e.message || String(e)) + '</div>';
  }
}

function syncLocalEngineToggleState(enabled) {
  var badge = document.getElementById('le-enabled-badge');
  if (badge) {
    badge.className = 'badge ' + (enabled ? 'badge-active' : 'badge-inactive');
    badge.textContent = enabled ? t('localEngineEnabledBadge') : t('localEngineDisabledBadge');
  }
  var toggle = document.getElementById('local-engine-toggle');
  if (toggle) toggle.checked = !!enabled;
  if (window.__settings) {
    window.__settings.localEngines = Object.assign({}, window.__settings.localEngines, { enabled: !!enabled });
  }
}

function renderLocalEngineListView() {
  var titleEl = document.getElementById('le-modal-title');
  if (titleEl) titleEl.textContent = t('localEngine');
  var body = document.getElementById('le-modal-body');
  if (!body) return;

  var st = localEnginesModalState;
  var html = '<div class="flex mb-12" style="gap:8px;align-items:center;flex-wrap:wrap">' +
    '<button type="button" class="btn btn-sm btn-primary" onclick="openLocalEngineForm()">' + t('localEngineAdd') + '</button>' +
    '<button type="button" class="btn btn-sm" onclick="refreshLocalEngineModal()">' + t('refresh') + '</button>' +
    '<span style="flex:1"></span>' +
    '<button type="button" class="btn btn-sm btn-danger" ' + (st.controlEnabled ? '' : 'disabled') + ' onclick="withLoading(this, () => stopAllLocalEngines())">' + t('stopAll') + '</button>' +
    '</div>';

  if (!st.enabled) {
    html += '<p class="form-hint mb-12">' + t('localEngineDisabledHint') + '</p>';
  }

  if (!st.engines.length) {
    html += emptyState(t('noLocalEngines'));
  } else {
    html += st.engines.map(function(item) {
      var spec = item.spec || {};
      var inst = item.instance || {};
      var id = item.id || spec.id || inst.engineId || '';
      var eid = escapeForJsString(id);
      var isEnabled = spec.enabled !== false;
      var callName = 'localengine/' + id;
      var state = inst.state || 'stopped';
      var endpoint = inst.endpoint || ((spec.host || '127.0.0.1') + ':' + (spec.port || ''));
      var stateCls = state === 'ready' ? 'badge-active' : (state === 'error' || state === 'external_occupied' ? 'badge-invalid' : '');
      return '<div class="card local-engine-instance" style="margin-bottom:10px;padding:12px;' + (isEnabled ? '' : 'opacity:0.65;') + '">' +
        '<div class="flex" style="gap:8px;align-items:center;flex-wrap:wrap">' +
          '<label class="toggle-switch" data-tooltip="' + escapeHtml(t('localEngineToggleItemDesc')) + '"><input type="checkbox" class="local-engine-item-toggle"' + (isEnabled ? ' checked' : '') + ' onchange="toggleLocalEngineItem(\'' + eid + '\', this.checked, this)"><span class="toggle-slider"></span></label>' +
          '<strong>' + escapeHtml(id) + '</strong>' +
          '<span class="badge ' + stateCls + '">' + escapeHtml(state) + '</span>' +
          '<span class="code">' + escapeHtml(callName) + '</span>' +
          (endpoint ? '<span class="muted code">' + escapeHtml(endpoint) + '</span>' : '') +
          (spec.exclusiveGroup ? '<span class="badge">' + escapeHtml(spec.exclusiveGroup) + '</span>' : '') +
          (!isEnabled ? '<span class="badge badge-inactive">' + t('localEngineDisabledBadge') + '</span>' : '') +
          '<span style="flex:1"></span>' +
          '<button type="button" class="btn btn-sm btn-primary" ' + (st.controlEnabled && isEnabled ? '' : 'disabled') + ' onclick="openLocalEngineStartView(\'' + eid + '\')">' + t('start') + '</button>' +
          '<button type="button" class="btn btn-sm" ' + (st.controlEnabled ? '' : 'disabled') + ' onclick="withLoading(this, () => stopLocalEngine(\'' + eid + '\'))">' + t('stop') + '</button>' +
          '<button type="button" class="btn btn-sm" onclick="showLocalEngineLogs(\'' + eid + '\')">' + t('logs') + '</button>' +
          '<button type="button" class="btn btn-sm" ' + (isEnabled ? '' : 'disabled') + ' onclick="openLocalEngineCallView(\'' + eid + '\')">' + t('call') + '</button>' +
          '<button type="button" class="btn btn-sm" onclick="openLocalEngineForm(\'' + eid + '\')">' + t('edit') + '</button>' +
          '<button type="button" class="btn btn-sm btn-danger" onclick="withLoading(this, () => deleteLocalEngine(\'' + eid + '\'))">' + t('delete') + '</button>' +
        '</div>' +
        (spec.executable ? '<div class="form-hint mt-8" style="word-break:break-all">' + escapeHtml(spec.executable) + (spec.workingDir ? ' @ ' + escapeHtml(spec.workingDir) : '') + '</div>' : '') +
        (inst.error ? '<div class="badge badge-invalid mt-8">' + escapeHtml(inst.error) + '</div>' : '') +
        '</div>';
    }).join('');
  }
  body.innerHTML = html;
}

function refreshGlobalModelSelectors() {
  if (typeof pgLoadModels === 'function') {
    try { pgLoadModels(); } catch (e) {}
  }
}

async function toggleLocalEngineItem(engineId, enabled, checkboxEl) {
  try {
    await localEngineApiFetch('/' + encodeURIComponent(engineId) + '/enabled', {
      method: 'PUT',
      body: { enabled: !!enabled }
    });
    toast(enabled ? t('localEngineItemEnabled', [engineId]) : t('localEngineItemDisabled', [engineId]), 'success');
    refreshGlobalModelSelectors();
    await refreshLocalEngineModal();
  } catch (e) {
    if (checkboxEl) checkboxEl.checked = !enabled;
    toast(e.message || String(e), 'error');
  }
}

function findLocalEngineItem(engineId) {
  return (localEnginesModalState.engines || []).find(function(item) {
    return (item.id || (item.spec && item.spec.id)) === engineId;
  }) || null;
}

function formatEnvLines(envObj) {
  if (!envObj || typeof envObj !== 'object') return '';
  return Object.keys(envObj).sort().map(function(k) { return k + '=' + envObj[k]; }).join('\n');
}

function parseEnvLines(text) {
  var env = {};
  String(text || '').split(/\r?\n/).forEach(function(line) {
    var trimmed = line.trim();
    if (!trimmed) return;
    var idx = trimmed.indexOf('=');
    if (idx > 0) {
      env[trimmed.slice(0, idx).trim()] = trimmed.slice(idx + 1).trim();
    }
  });
  return env;
}

function parseLineList(text) {
  return String(text || '').split(/\r?\n/).map(function(s) { return s.trim(); }).filter(Boolean);
}

function parseTokenList(text) {
  return String(text || '').split(/[\r\n,]+/).map(function(s) { return s.trim(); }).filter(Boolean);
}

function openLocalEngineForm(engineId) {
  var item = engineId ? findLocalEngineItem(engineId) : null;
  var spec = (item && item.spec) || {};
  var hc = spec.healthCheck || {};
  var isEdit = !!engineId;

  var titleEl = document.getElementById('le-modal-title');
  if (titleEl) titleEl.textContent = isEdit ? (t('localEngineEdit') + ' - ' + engineId) : t('localEngineAdd');
  var body = document.getElementById('le-modal-body');
  if (!body) return;

  var profilesText = spec.profiles && Object.keys(spec.profiles).length ? JSON.stringify(spec.profiles, null, 2) : '';
  body.innerHTML = '\
    <div class="form-row-grid mb-12">\
      <div class="form-group" style="margin-bottom:0"><label for="le-id">Engine ID *</label><input id="le-id" class="input" value="' + escapeHtml(spec.id || engineId || '') + '" ' + (isEdit ? 'readonly' : '') + ' placeholder="llama-qwen35-256"><div class="form-hint">' + t('localEngineIdNamingHint') + '</div></div>\
      <div class="form-group" style="margin-bottom:0"><label for="le-group">' + t('localEngineExclusiveGroup') + '</label><input id="le-group" class="input" value="' + escapeHtml(spec.exclusiveGroup || '') + '" placeholder="gpu0"></div>\
    </div>\
    <div class="form-row-grid mb-12">\
      <div class="form-group" style="margin-bottom:0"><label for="le-host">' + t('localEngineHost') + '</label><input id="le-host" class="input" value="' + escapeHtml(spec.host || '127.0.0.1') + '" placeholder="127.0.0.1"></div>\
      <div class="form-group" style="margin-bottom:0"><label for="le-port">' + t('localEnginePort') + ' *</label><input id="le-port" type="number" min="1" max="65535" class="input" value="' + escapeHtml(spec.port || '') + '" placeholder="8080"></div>\
    </div>\
    <div class="form-row-grid mb-12">\
      <div class="form-group" style="margin-bottom:0"><label for="le-timeout">' + t('localEngineStartTimeout') + '</label><input id="le-timeout" type="number" min="0" class="input" value="' + escapeHtml(spec.startTimeoutSec || '') + '" placeholder="120"></div>\
      <div class="form-group" style="margin-bottom:0"><label for="le-upstream-model">' + t('localEngineUpstreamModel') + '</label><input id="le-upstream-model" class="input" value="' + escapeHtml(spec.upstreamModel || '') + '" placeholder="qwen4-35b-a3b"></div>\
    </div>\
    <div class="form-group"><label for="le-exe">' + t('localEngineExecutable') + ' *</label><input id="le-exe" class="input" value="' + escapeHtml(spec.executable || '') + '" placeholder="C:\\Strata\\.venv\\Scripts\\python.exe"></div>\
    <div class="form-group"><label for="le-workdir">' + t('localEngineWorkingDir') + '</label><input id="le-workdir" class="input" value="' + escapeHtml(spec.workingDir || '') + '" placeholder="C:\\Strata"></div>\
    <div class="form-group"><label for="le-args">' + t('localEngineArgs') + '</label><textarea id="le-args" class="input" rows="4" style="width:100%;font-family:monospace">' + escapeHtml((spec.args || []).join('\n')) + '</textarea></div>\
    <div class="form-row-grid mb-12">\
      <div class="form-group" style="margin-bottom:0"><label for="le-env">' + t('localEngineEnv') + '</label><textarea id="le-env" class="input" rows="3" style="width:100%;font-family:monospace">' + escapeHtml(formatEnvLines(spec.env)) + '</textarea></div>\
      <div class="form-group" style="margin-bottom:0"><label for="le-req-paths">' + t('localEngineRequiredPaths') + '</label><textarea id="le-req-paths" class="input" rows="3" style="width:100%;font-family:monospace">' + escapeHtml((spec.requiredPaths || []).join('\n')) + '</textarea></div>\
    </div>\
    <div class="form-group"><label for="le-overrides">' + t('localEngineAllowedOverrides') + '</label><input id="le-overrides" class="input" value="' + escapeHtml((spec.allowedOverrides || []).join(', ')) + '" placeholder="--model, --ctx-size"></div>\
    <div class="card mb-12" style="padding:10px">\
      <div class="section-title mb-8" style="font-size:var(--font-body)">' + t('localEngineHealthCheck') + '</div>\
      <div class="form-row-grid mb-8">\
        <div class="form-group" style="margin-bottom:0"><label for="le-hc-type">' + t('localEngineHealthType') + '</label>' + (typeof renderCustomSelectHtml === 'function' ? renderCustomSelectHtml('le-hc-type-wrap', 'le-hc-type', [{ value: '', label: 'auto' }, { value: 'http', label: 'http' }, { value: 'tcp', label: 'tcp' }], hc.type || '') : '<select id="le-hc-type" class="input"><option value=""' + (!hc.type ? ' selected' : '') + '>auto</option><option value="http"' + (hc.type === 'http' ? ' selected' : '') + '>http</option><option value="tcp"' + (hc.type === 'tcp' ? ' selected' : '') + '>tcp</option></select>') + '</div>\
        <div class="form-group" style="margin-bottom:0"><label for="le-hc-path">' + t('localEngineHealthPath') + '</label><input id="le-hc-path" class="input" value="' + escapeHtml(hc.path || '') + '" placeholder="/v1/models"></div>\
      </div>\
      <div class="form-row-grid">\
        <div class="form-group" style="margin-bottom:0"><label for="le-hc-timeout">' + t('localEngineHealthTimeout') + '</label><input id="le-hc-timeout" type="number" min="0" class="input" value="' + escapeHtml(hc.timeoutSec || '') + '" placeholder="120"></div>\
        <div class="form-group" style="margin-bottom:0"><label for="le-hc-interval">' + t('localEngineHealthInterval') + '</label><input id="le-hc-interval" type="number" min="0" class="input" value="' + escapeHtml(hc.intervalMs || '') + '" placeholder="1000"></div>\
        <div class="form-group" style="margin-bottom:0"><label for="le-hc-status">' + t('localEngineHealthStatus') + '</label><input id="le-hc-status" type="number" min="0" class="input" value="' + escapeHtml(hc.expectedStatus || '') + '" placeholder="200"></div>\
      </div>\
    </div>\
    <div class="form-group"><label for="le-profiles">' + t('localEngineProfilesJson') + '</label><textarea id="le-profiles" class="input" rows="4" style="width:100%;font-family:monospace" placeholder=\'{"fast":{"args":["--fast"],"env":{}}}\'>' + escapeHtml(profilesText) + '</textarea></div>\
    <div class="modal-footer">\
      <button type="button" class="btn" onclick="renderLocalEngineListView()">' + t('back') + '</button>\
      <button type="button" class="btn btn-primary" onclick="withLoading(this, () => saveLocalEngineForm())">' + t('save') + '</button>\
    </div>';
}

async function saveLocalEngineForm() {
  try {
    var id = document.getElementById('le-id').value.trim();
    var exe = document.getElementById('le-exe').value.trim();
    var port = parseInt(document.getElementById('le-port').value, 10);
    if (!id || !exe || isNaN(port) || port < 1 || port > 65535) {
      throw new Error(t('localEngineRequiredFields'));
    }

    var profiles = {};
    var profilesText = document.getElementById('le-profiles').value.trim();
    if (profilesText) {
      profiles = JSON.parse(profilesText);
      if (!profiles || Array.isArray(profiles) || typeof profiles !== 'object') {
        throw new Error(t('localEngineProfilesJsonInvalid'));
      }
    }

    var existing = findLocalEngineItem(id);
    var spec = {
      id: id,
      enabled: existing && existing.spec && existing.spec.enabled === false ? false : true,
      executable: exe,
      workingDir: document.getElementById('le-workdir').value.trim(),
      upstreamModel: document.getElementById('le-upstream-model').value.trim(),
      exclusiveGroup: document.getElementById('le-group').value.trim(),
      host: document.getElementById('le-host').value.trim() || '127.0.0.1',
      port: port,
      startTimeoutSec: parseInt(document.getElementById('le-timeout').value, 10) || 0,
      args: parseLineList(document.getElementById('le-args').value),
      env: parseEnvLines(document.getElementById('le-env').value),
      requiredPaths: parseLineList(document.getElementById('le-req-paths').value),
      allowedOverrides: parseTokenList(document.getElementById('le-overrides').value),
      healthCheck: {
        type: document.getElementById('le-hc-type').value,
        path: document.getElementById('le-hc-path').value.trim(),
        timeoutSec: parseInt(document.getElementById('le-hc-timeout').value, 10) || 0,
        intervalMs: parseInt(document.getElementById('le-hc-interval').value, 10) || 0,
        expectedStatus: parseInt(document.getElementById('le-hc-status').value, 10) || 0
      },
      profiles: profiles
    };

    await localEngineApiFetch('/' + encodeURIComponent(id), { method: 'PUT', body: spec });
    toast(t('localEngineSaved'), 'success');
    refreshGlobalModelSelectors();
    await refreshLocalEngineModal();
  } catch (e) {
    toast(e.message || String(e), 'error');
  }
}

async function deleteLocalEngine(engineId) {
  try {
    if (typeof confirm === 'function' && !confirm(t('localEngineDeleteConfirm', [engineId]))) return;
    await localEngineApiFetch('/' + encodeURIComponent(engineId), { method: 'DELETE' });
    toast(t('localEngineDeleted'), 'success');
    refreshGlobalModelSelectors();
    await refreshLocalEngineModal();
  } catch (e) {
    toast(e.message || String(e), 'error');
  }
}

function openLocalEngineStartView(engineId) {
  var item = findLocalEngineItem(engineId);
  var spec = (item && item.spec) || {};
  var profiles = spec.profiles ? Object.keys(spec.profiles).sort() : [];
  var titleEl = document.getElementById('le-modal-title');
  if (titleEl) titleEl.textContent = t('startLocalEngine') + ' - ' + engineId;
  var body = document.getElementById('le-modal-body');
  if (!body) return;

  var profileHint = profiles.length ? '<div class="form-hint">Profiles: ' + escapeHtml(profiles.join(', ')) + '</div>' : '';
  var overridesHint = (spec.allowedOverrides && spec.allowedOverrides.length)
    ? '<div class="form-hint">Allowed: ' + escapeHtml(spec.allowedOverrides.join(', ')) + '</div>' : '';
  var eid = escapeForJsString(engineId);
  body.innerHTML = '\
    <div class="form-group"><label for="local-engine-start-profile">' + t('profile') + '</label><input id="local-engine-start-profile" class="input" value="' + escapeHtml(profiles[0] || '') + '">' + profileHint + '</div>\
    <div class="form-group"><label for="local-engine-start-model">' + t('modelIdLabel') + '</label><input id="local-engine-start-model" class="input"></div>\
    <div class="form-group"><label for="local-engine-start-overrides">' + t('overridesJson') + '</label><textarea id="local-engine-start-overrides" class="input" rows="4" style="width:100%;font-family:monospace" placeholder=\'{"key":"value"}\'></textarea>' + overridesHint + '</div>\
    <label class="flex mb-12" style="gap:8px;align-items:center"><input type="checkbox" id="local-engine-start-force"> ' + t('forceSwitch') + '</label>\
    <div class="modal-footer">\
      <button type="button" class="btn" onclick="renderLocalEngineListView()">' + t('back') + '</button>\
      <button type="button" class="btn btn-primary" onclick="withLoading(this, () => startLocalEngine(\'' + eid + '\'))">' + t('start') + '</button>\
    </div>';
}

async function startLocalEngine(engineId) {
  try {
    var overrides = {};
    var overrideText = document.getElementById('local-engine-start-overrides').value.trim();
    if (overrideText) {
      overrides = JSON.parse(overrideText);
      if (!overrides || Array.isArray(overrides) || typeof overrides !== 'object') {
        throw new Error(t('overridesJsonObject'));
      }
    }
    await localEngineApiFetch('/' + encodeURIComponent(engineId) + '/start', {
      method: 'POST',
      body: {
        profile: document.getElementById('local-engine-start-profile').value.trim(),
        modelId: document.getElementById('local-engine-start-model').value.trim(),
        forceSwitch: document.getElementById('local-engine-start-force').checked,
        overrides: overrides
      }
    });
    toast(t('localEngineStarted'), 'success');
    await refreshLocalEngineModal();
  } catch (e) {
    toast(e.message || String(e), 'error');
  }
}

async function stopLocalEngine(engineId) {
  try {
    await localEngineApiFetch('/' + encodeURIComponent(engineId) + '/stop', { method: 'POST', body: {} });
    toast(t('localEngineStopped'), 'success');
    await refreshLocalEngineModal();
  } catch (e) {
    toast(e.message || String(e), 'error');
  }
}

async function stopAllLocalEngines() {
  try {
    await localEngineApiFetch('/stop-all', { method: 'POST', body: {} });
    toast(t('localEngineStopped'), 'success');
    await refreshLocalEngineModal();
  } catch (e) {
    toast(e.message || String(e), 'error');
  }
}

async function showLocalEngineLogs(engineId) {
  var titleEl = document.getElementById('le-modal-title');
  if (titleEl) titleEl.textContent = t('logs') + ' - ' + engineId;
  var body = document.getElementById('le-modal-body');
  if (body) body.innerHTML = '<p class="muted">' + t('loading') + '...</p>';
  try {
    var data = await localEngineApiFetch('/' + encodeURIComponent(engineId) + '/logs');
    var logs = (data && data.logs) || [];
    var text = logs.map(function(entry) {
      return (entry.timestamp || '') + ' ' + (entry.level || '') + ' ' + (entry.message || '');
    }).join('\n');
    if (body) {
      body.innerHTML = '<pre style="white-space:pre-wrap;max-height:460px;overflow:auto">' + escapeHtml(text || t('noLogs')) + '</pre>' +
        '<div class="modal-footer"><button type="button" class="btn" onclick="renderLocalEngineListView()">' + t('back') + '</button></div>';
    }
  } catch (e) {
    toast(e.message || String(e), 'error');
    renderLocalEngineListView();
  }
}

function openLocalEngineCallView(engineId) {
  var titleEl = document.getElementById('le-modal-title');
  if (titleEl) titleEl.textContent = t('callLocalEngineApi') + ' - ' + engineId;
  var bodyEl = document.getElementById('le-modal-body');
  if (!bodyEl) return;

  var sampleBody = {
    model: 'localengine/' + engineId,
    messages: [{ role: 'user', content: 'Hello' }]
  };
  bodyEl.innerHTML = '\
    <div class="form-group"><label for="local-engine-call-endpoint">' + t('apiEndpoint') + '</label><input id="local-engine-call-endpoint" class="input" value="/v1/chat/completions"></div>\
    <div class="form-group"><label for="local-engine-call-method">' + t('httpMethod') + '</label><input id="local-engine-call-method" class="input" value="POST"></div>\
    <div class="form-group"><label for="local-engine-call-body">' + t('jsonBody') + '</label><textarea id="local-engine-call-body" class="input" rows="8" style="width:100%;font-family:monospace">' + escapeHtml(JSON.stringify(sampleBody, null, 2)) + '</textarea></div>\
    <div id="le-call-response" class="mb-12"></div>\
    <div class="modal-footer">\
      <button type="button" class="btn" onclick="renderLocalEngineListView()">' + t('back') + '</button>\
      <button type="button" class="btn btn-primary" onclick="withLoading(this, () => callLocalEngineApi())">' + t('call') + '</button>\
    </div>';
}

async function callLocalEngineApi() {
  try {
    var endpoint = document.getElementById('local-engine-call-endpoint').value.trim();
    var method = document.getElementById('local-engine-call-method').value.trim().toUpperCase() || 'POST';
    var bodyText = document.getElementById('local-engine-call-body').value;
    if (!endpoint) throw new Error(t('apiEndpointRequired'));
    if (method !== 'GET' && method !== 'HEAD' && bodyText.trim()) {
      JSON.parse(bodyText);
    }
    var url = endpoint.charAt(0) === '/' ? endpoint : '/' + endpoint;
    if (url.indexOf('/v1/') !== 0 && url.indexOf('/api/') !== 0) url = '/api' + url;
    var init = { method: method, headers: { 'Content-Type': 'application/json' } };
    if (method !== 'GET' && method !== 'HEAD') init.body = bodyText;
    var response = await fetch(url, init);
    var text = await response.text();
    var respEl = document.getElementById('le-call-response');
    if (respEl) {
      respEl.innerHTML = '<pre style="white-space:pre-wrap;max-height:220px;overflow:auto">' + escapeHtml('HTTP ' + response.status + '\n' + text) + '</pre>';
    }
    if (!response.ok) throw new Error(text || ('HTTP ' + response.status));
    toast(t('localEngineCallSucceeded'), 'success');
  } catch (e) {
    toast(e.message || String(e), 'error');
  }
}
