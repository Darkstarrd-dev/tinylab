// Local Engine provider detail: Harness lifecycle controls, provider binding,
// editable API calls, and model records discovered through successful calls.

function localEnginePrefix(p) {
  return p.prefix || p.id;
}

function localEnginePanelHtml(p) {
  return '<div class="detail-block local-engine-panel">' +
    '<div class="section-title">Local Engine</div>' +
    '<p class="muted">' + t('localEnginePanelHint') + '</p>' +
    '<div class="form-group"><label for="local-engine-token">' + t('harnessToken') + '</label>' +
    '<input type="password" id="local-engine-token" class="input" autocomplete="off" placeholder="' + t('harnessTokenOptional') + '"></div>' +
    '<div class="flex mb-12" style="gap:8px;align-items:center">' +
    '<button type="button" class="btn btn-sm" onclick="refreshLocalEngines()">' + t('refresh') + '</button>' +
    '<button type="button" class="btn btn-sm btn-danger" onclick="withLoading(this, () => stopAllLocalEngines())">' + t('stopAll') + '</button>' +
    '</div>' +
    '<div id="local-engine-status" class="form-hint"></div>' +
    '<div id="local-engine-list"></div>' +
    '<div class="form-group mt-12"><label for="local-engine-bind-id">' + t('bindEngineId') + '</label>' +
    '<div class="flex" style="gap:8px;align-items:center"><input id="local-engine-bind-id" class="input" value="' + escapeHtml(p.localEngineId || '') + '" placeholder="engine-id">' +
    '<button type="button" class="btn btn-sm btn-primary" onclick="bindLocalEngineProvider(\'' + escapeForJsString(p.id) + '\')">' + t('bind') + '</button></div>' +
    '<div class="form-hint">' + t('localEngineBindHint') + '</div></div>' +
    '</div>';
}

function renderLocalEnginePanel(p) {
  var el = document.getElementById('detail-keys');
  if (!el) return;
  el.innerHTML = localEnginePanelHtml(p);
  refreshLocalEngines();
}

async function localEngineHarnessFetch(path, options) {
  options = options || {};
  var headers = { 'Content-Type': 'application/json' };
  var tokenEl = document.getElementById('local-engine-token');
  var token = tokenEl ? tokenEl.value.trim() : '';
  if (token) headers.Authorization = 'Bearer ' + token;
  var init = { method: options.method || 'GET', headers: headers };
  if (options.body !== undefined) {
    init.body = typeof options.body === 'string' ? options.body : JSON.stringify(options.body);
  }
  var response = await fetch('/api/harness' + path, init);
  var text = await response.text();
  var data = null;
  try { data = text ? JSON.parse(text) : null; } catch (e) { data = null; }
  if (!response.ok || (data && data.ok === false)) {
    var message = data && data.error && (data.error.message || data.error.code) || data && data.message || response.statusText || text;
    throw new Error(message || ('HTTP ' + response.status));
  }
  return data && Object.prototype.hasOwnProperty.call(data, 'data') ? data.data : data;
}

async function refreshLocalEngines() {
  var status = document.getElementById('local-engine-status');
  var list = document.getElementById('local-engine-list');
  if (status) status.textContent = t('loading') + '...';
  try {
    var data = await localEngineHarnessFetch('/engines');
    if (status) status.textContent = '';
    if (!list) return;
    var engines = data && data.engines || [];
    var html = '';
    if (!data || !data.controlEnabled) {
      html += '<p class="muted">' + t('localEngineControlDisabled') + '</p>';
    }
    if (engines.length === 0) {
      html += emptyState(t('noLocalEngines'));
    } else {
      html += engines.map(function(engine) {
        var id = escapeForJsString(engine.engineId);
        return '<div class="card local-engine-instance" style="margin-bottom:8px;padding:10px">' +
          '<div class="flex" style="gap:8px;align-items:center;flex-wrap:wrap">' +
          '<strong>' + escapeHtml(engine.engineId) + '</strong>' +
          '<span class="badge">' + escapeHtml(engine.state || '') + '</span>' +
          (engine.endpoint ? '<span class="code">' + escapeHtml(engine.endpoint) + '</span>' : '') +
          '<span style="flex:1"></span>' +
          '<button type="button" class="btn btn-sm" onclick="startLocalEngineDialog(\'' + id + '\')">' + t('start') + '</button>' +
          '<button type="button" class="btn btn-sm" onclick="withLoading(this, () => stopLocalEngine(\'' + id + '\'))">' + t('stop') + '</button>' +
          '<button type="button" class="btn btn-sm" onclick="showLocalEngineLogs(\'' + id + '\')">' + t('logs') + '</button>' +
          '</div>' + (engine.error ? '<div class="badge badge-invalid mt-8">' + escapeHtml(engine.error) + '</div>' : '') +
          '</div>';
      }).join('');
    }
    list.innerHTML = html;
  } catch (e) {
    if (status) status.textContent = e.message || String(e);
    if (list) list.innerHTML = '';
  }
}

function startLocalEngineDialog(engineId) {
  openSettingsModal(t('startLocalEngine'),
    '<div class="form-group"><label for="local-engine-start-profile">' + t('profile') + '</label><input id="local-engine-start-profile" class="input"></div>' +
    '<div class="form-group"><label for="local-engine-start-model">' + t('modelIdLabel') + '</label><input id="local-engine-start-model" class="input"></div>' +
    '<div class="form-group"><label for="local-engine-start-overrides">' + t('overridesJson') + '</label><textarea id="local-engine-start-overrides" class="input" rows="4" style="width:100%;resize:vertical" placeholder=\'{"key":"value"}\'></textarea></div>' +
    '<label class="flex" style="gap:8px;align-items:center"><input type="checkbox" id="local-engine-start-force"> ' + t('forceSwitch') + '</label>'
  );
  var save = document.getElementById('settings-modal-save');
  save.textContent = t('start');
  save.onclick = function() { withLoading(this, function() { return startLocalEngine(engineId); }); };
}

async function startLocalEngine(engineId) {
  try {
    var overrides = {};
    var overrideText = document.getElementById('local-engine-start-overrides').value.trim();
    if (overrideText) {
      overrides = JSON.parse(overrideText);
      if (!overrides || Array.isArray(overrides) || typeof overrides !== 'object') throw new Error(t('overridesJsonObject'));
    }
    await localEngineHarnessFetch('/engines/' + encodeURIComponent(engineId) + '/start', {
      method: 'POST',
      body: {
        profile: document.getElementById('local-engine-start-profile').value.trim(),
        modelId: document.getElementById('local-engine-start-model').value.trim(),
        forceSwitch: document.getElementById('local-engine-start-force').checked,
        overrides: overrides
      }
    });
    closeModalOverlay();
    toast(t('localEngineStarted'), 'success');
    refreshLocalEngines();
  } catch (e) {
    toast(e.message || String(e), 'error');
  }
}

async function stopLocalEngine(engineId) {
  try {
    await localEngineHarnessFetch('/engines/' + encodeURIComponent(engineId) + '/stop', { method: 'POST', body: {} });
    toast(t('localEngineStopped'), 'success');
    refreshLocalEngines();
  } catch (e) {
    toast(e.message || String(e), 'error');
  }
}

async function stopAllLocalEngines() {
  try {
    await localEngineHarnessFetch('/engines/stop-all', { method: 'POST', body: {} });
    toast(t('localEngineStopped'), 'success');
    refreshLocalEngines();
  } catch (e) {
    toast(e.message || String(e), 'error');
  }
}

async function showLocalEngineLogs(engineId) {
  var data;
  try {
    data = await localEngineHarnessFetch('/engines/' + encodeURIComponent(engineId) + '/logs');
  } catch (e) {
    toast(e.message || String(e), 'error');
    return;
  }
  var logs = data && data.logs || [];
  var text = logs.map(function(entry) {
    return (entry.timestamp || '') + ' ' + (entry.level || '') + ' ' + (entry.message || '');
  }).join('\n');
  openSettingsModal(t('logs') + ' - ' + engineId, '<pre style="white-space:pre-wrap;max-height:420px;overflow:auto">' + escapeHtml(text || t('noLogs')) + '</pre>');
  var save = document.getElementById('settings-modal-save');
  save.textContent = t('close');
  save.onclick = closeModalOverlay;
}

async function bindLocalEngineProvider(providerId) {
  var engineId = document.getElementById('local-engine-bind-id').value.trim();
  if (!engineId) { toast(t('engineIdRequired'), 'error'); return; }
  try {
    var result = await apiPost('/providers/' + encodeURIComponent(providerId) + '/local-engine/bind', { engineId: engineId });
    if (result && result.error) throw new Error(result.error);
    toast(t('localEngineRestartRequired'), 'success');
    await reloadProviderDetail(providerId);
  } catch (e) {
    toast(e.message || String(e), 'error');
  }
}

function localEngineCallDialog(providerId, modelId, alias) {
  var p = providerDetailCache || (providersCache || []).find(function(item) { return item.id === providerId; });
  if (!p) return;
  var prefix = localEnginePrefix(p);
  var calledModel = alias || modelId || '';
  var body = {
    model: prefix + '/' + calledModel,
    messages: [{ role: 'user', content: 'Hello' }]
  };
  openSettingsModal(t('callLocalEngineApi'),
    '<div class="form-group"><label for="local-engine-call-endpoint">' + t('apiEndpoint') + '</label><input id="local-engine-call-endpoint" class="input" value="/v1/chat/completions"></div>' +
    '<div class="form-group"><label for="local-engine-call-method">' + t('httpMethod') + '</label><input id="local-engine-call-method" class="input" value="POST"></div>' +
    '<div class="form-group"><label for="local-engine-call-body">' + t('jsonBody') + '</label><textarea id="local-engine-call-body" class="input" rows="10" style="width:100%;resize:vertical;font-family:monospace">' + escapeHtml(JSON.stringify(body, null, 2)) + '</textarea></div>' +
    '<div class="form-hint">' + t('localEngineCallHint') + '</div>'
  );
  var save = document.getElementById('settings-modal-save');
  save.textContent = t('call');
  save.onclick = function() { withLoading(this, function() { return callLocalEngineApi(providerId, modelId); }); };
}

async function callLocalEngineApi(providerId, modelId) {
  try {
    var endpoint = document.getElementById('local-engine-call-endpoint').value.trim();
    var method = document.getElementById('local-engine-call-method').value.trim().toUpperCase() || 'POST';
    var bodyText = document.getElementById('local-engine-call-body').value;
    var payload = JSON.parse(bodyText);
    if (!endpoint) throw new Error(t('apiEndpointRequired'));
    var url = endpoint.charAt(0) === '/' ? endpoint : '/' + endpoint;
    if (url.indexOf('/v1/') !== 0 && url.indexOf('/api/') !== 0) url = '/api' + url;
    var init = { method: method, headers: { 'Content-Type': 'application/json' } };
    if (method !== 'GET' && method !== 'HEAD') init.body = bodyText;
    var response = await fetch(url, init);
    var text = await response.text();
    if (!response.ok) throw new Error(text || ('HTTP ' + response.status));

    var p = providerDetailCache || (providersCache || []).find(function(item) { return item.id === providerId; });
    var calledModel = payload && payload.model ? String(payload.model) : modelId;
    if (p && calledModel && calledModel.indexOf(localEnginePrefix(p) + '/') === 0) {
      calledModel = calledModel.slice(localEnginePrefix(p).length + 1);
    }
    var alreadyKnown = p && (p.models || []).some(function(m) {
      return m && (m.id === calledModel || (m.alias && m.alias === calledModel));
    });
    if (calledModel && !alreadyKnown) {
      try { await apiPost('/providers/' + encodeURIComponent(providerId) + '/models', { model: calledModel }); } catch (e) { /* The proxy may already have recorded it. */ }
    }
    closeModalOverlay();
    toast(t('localEngineCallSucceeded'), 'success');
    await reloadProviderDetail(providerId);
  } catch (e) {
    toast(e.message || String(e), 'error');
  }
}

function renderLocalEngineModels(p) {
  var el = document.getElementById('detail-models');
  if (!el) return;
  var models = p.models || [];
  var pid = escapeForJsString(p.id);
  var rows = models.map(function(m) {
    var mid = escapeForJsString(m.id);
    var display = m.alias || m.id;
    return '<div class="model-row local-engine-model-row">' +
      '<div class="model-row-main" style="display:flex;gap:8px;align-items:center;flex-wrap:wrap">' +
      '<span class="model-id">' + escapeHtml(localEnginePrefix(p)) + '/' + escapeHtml(display) + '</span>' +
      (m.alias ? '<span class="muted">' + escapeHtml(m.id) + '</span>' : '') +
      '<span style="flex:1"></span>' +
      '<button type="button" class="btn btn-sm btn-primary" onclick="localEngineCallDialog(\'' + pid + '\', \'' + mid + '\', \'' + escapeForJsString(m.alias || '') + '\')">' + t('call') + '</button>' +
      '<button type="button" class="btn btn-sm" data-alias="' + escapeHtml(m.alias || '') + '" onclick="showModelAliasModal(\'' + pid + '\', \'' + mid + '\', this.getAttribute(\'data-alias\'))">' + t('alias') + '</button>' +
      '<button type="button" class="btn btn-sm btn-danger" onclick="deleteModelDetail(\'' + pid + '\', \'' + mid + '\')">' + t('delete') + '</button>' +
      '</div></div>';
  }).join('');
  el.innerHTML = '<div class="detail-block">' +
    '<div class="flex mb-12 model-create-row" style="gap:8px;align-items:center">' +
    '<span class="models-title-inline" style="font-size:var(--font-section-title);font-weight:600">' + t('modelsTitle') + ' (' + models.length + ')</span>' +
    '<button type="button" class="btn btn-sm btn-primary btn-create-action" onclick="withLoading(this, () => addModelDetail(\'' + pid + '\'))">' + t('add') + '</button>' +
    '<input id="m-input" class="input model-create-input" placeholder="' + t('modelPlaceholder') + '" onkeydown="if(event.key===\'Enter\'){event.preventDefault();var btn=this.parentElement.querySelector(\'.btn-primary\');if(btn)btn.click();}">' +
    '</div>' +
    '<p class="form-hint">' + t('localEngineModelsHint') + '</p>' +
    '<div id="model-list">' + (models.length ? rows : emptyState(t('noModels'))) + '</div></div>';
}
