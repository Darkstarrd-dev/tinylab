// ===== Usage Entry Info Modal (Shared by Monitor & Playground) =====

// openRequestInfoModal is the canonical cross-page Request Info entry point.
// opts: { lightweight?: Entry, localMsg?: object, preferTrace?: boolean }
async function openRequestInfoModal(id, opts) {
  opts = opts || {};
  var lightweight = opts.lightweight || null;
  if (!lightweight && id) {
    if (typeof lastUsageEntries !== 'undefined' && Array.isArray(lastUsageEntries)) {
      lightweight = lastUsageEntries.find(function(x) { return x.id === id; }) || null;
    }
    if (!lightweight && typeof inflightEntries !== 'undefined' && inflightEntries[id]) {
      lightweight = inflightEntries[id];
    }
  }
  var e = null;
  if (id) {
    try {
      var fetched = await apiGet('/monitor/entry/' + encodeURIComponent(id));
      if (fetched && !fetched.error) {
        e = fetched;
      }
    } catch (ex) {
      e = null;
    }
  }
  if (!e) {
    e = lightweight ? Object.assign({}, lightweight) : (id ? { id: id } : null);
  }
  if (!e && opts.localMsg) {
    e = {
      id: opts.localMsg.reqId || '',
      provider: opts.localMsg.provider || '',
      model: opts.localMsg.model || '',
      keyName: opts.localMsg.keyName || '',
      status: opts.localMsg.error ? 'error' : 'success',
      latencyMs: opts.localMsg.latencyMs || 0,
      error: opts.localMsg.error || ''
    };
  }
  if (!e) return;
  if (opts.localMsg) {
    if (!e.reqPayload && opts.localMsg.debugRequest) e.reqPayload = opts.localMsg.debugRequest;
    if (!e.respPayload && opts.localMsg.debugResponse) e.respPayload = opts.localMsg.debugResponse;
    if (!e.provider && opts.localMsg.provider) e.provider = opts.localMsg.provider;
    if (!e.model && opts.localMsg.model) e.model = opts.localMsg.model;
    if (!e.keyName && opts.localMsg.keyName) e.keyName = opts.localMsg.keyName;
    if (!e.error && opts.localMsg.error) e.error = opts.localMsg.error;
  }
  // Preserve streaming buffers from the inflight copy (SSE chunks
  // accumulate there and are NOT in the ring entry).
  var inflight = (id && typeof inflightEntries !== 'undefined') ? inflightEntries[id] : null;
  if (inflight) {
    if (inflight.__streamingReasoning) e.__streamingReasoning = inflight.__streamingReasoning;
    if (inflight.__streamingAssistant) e.__streamingAssistant = inflight.__streamingAssistant;
    if (inflight.__streamingUsage) e.__streamingUsage = inflight.__streamingUsage;
  }
  showUsageEntryInfoWithData(e, opts);
}

async function showUsageEntryInfoById(id) {
  if (!id) return;
  return openRequestInfoModal(id, {});
}

function monitorSectionOptions(sectionId, rawData, withViewControls) {
  return {
    monitor: true,
    collapsible: true,
    defaultCollapsed: true,
    sectionView: withViewControls !== false,
    sectionCopy: withViewControls !== false,
    sectionId: sectionId,
    rawData: rawData
  };
}

function monitorRenderDataSection(title, value, sectionId) {
  if (!infoHasValue(value)) return '';
  if (typeof value === 'object' && value !== null && !(value.truncated === true && typeof value.raw === 'string')) {
    return renderInfoSection(title, value, null, monitorSectionOptions(sectionId, value, true));
  }
  var formatted = formatBody(value);
  return renderInfoSection(title, { Body: formatted }, { Body: value }, monitorSectionOptions(sectionId, value, true));
}

function monitorRenderStatusSection(status, sectionId) {
  if (!infoHasValue(status)) return '';
  return '<div class="info-section info-section-monitor info-section-status" id="' + escapeHtml(sectionId) + '">' +
    '<div class="info-section-title">' +
      '<span class="info-section-title-text">' + escapeHtml(t('infoStatus')) + '</span>' +
      '<span class="info-status-value">' + escapeHtml(String(status)) + '</span>' +
    '</div>' +
  '</div>';
}

function monitorRenderTextSection(title, sectionId, textId, initialText, copyEnabled, initiallyHidden) {
  var copy = copyEnabled ? '<span class="info-section-actions"><button type="button" class="info-copy-btn" onclick="copyStreamingTextById(this,\'' + escapeForJsString(textId) + '\')">' + escapeHtml(t('infoCopy')) + '</button></span>' : '';
  return '<div class="info-section info-section-monitor info-section-collapsed" id="' + escapeHtml(sectionId) + '"' + (initiallyHidden ? ' style="display:none"' : '') + '>' +
    '<div class="info-section-title">' +
      '<button type="button" class="info-section-toggle" onclick="toggleInfoSection(this)" aria-expanded="false" aria-controls="' + escapeHtml(sectionId) + '-content">' +
        '<span class="info-section-chevron" aria-hidden="true">&#9656;</span>' +
        '<span class="info-section-title-text">' + escapeHtml(title) + '</span>' +
      '</button>' + copy +
    '</div>' +
    '<div class="info-section-content" id="' + escapeHtml(sectionId) + '-content" hidden>' +
      '<div class="info-field">' +
        '<span class="info-field-key"><span class="info-field-key-name">' + escapeHtml(t('infoContent')) + '</span></span>' +
        '<div class="info-field-value"><pre class="info-json" id="' + escapeHtml(textId) + '" style="white-space:pre-wrap;min-height:20px">' + escapeHtml(initialText == null ? '' : initialText) + '</pre></div>' +
      '</div>' +
    '</div>' +
  '</div>';
}

function buildEntrySummaryData(e) {
  var summaryData = {};
  if (infoHasValue(e.id)) summaryData['ID'] = e.id;
  if (infoHasValue(e.timestamp)) summaryData['Timestamp'] = e.timestamp;
  if (infoHasValue(e.provider)) summaryData['Provider'] = e.provider;
  if (infoHasValue(e.model)) summaryData['Model'] = e.model;
  if (infoHasValue(e.originalModel)) summaryData['Original Model'] = e.originalModel;
  if (infoHasValue(e.source)) summaryData['Source'] = e.source;
  if (infoHasValue(e.sessionKey)) summaryData['Session'] = e.sessionKey;
  if (infoHasValue(e.keyId)) summaryData['Key ID'] = e.keyId;
  if (infoHasValue(e.keyName)) summaryData['Key'] = e.keyName;
  if (infoHasValue(e.status)) summaryData['Status'] = e.status;
  if (infoHasValue(e.latencyMs)) summaryData['Latency'] = formatLatency(e.latencyMs);
  if (infoHasValue(e.ttftMs) && e.ttftMs > 0) summaryData['TTFT'] = e.ttftMs + 'ms';
  if (infoHasValue(e.inputTokens)) summaryData['Input Tokens'] = e.inputTokens;
  if (infoHasValue(e.outputTokens)) summaryData['Output Tokens'] = e.outputTokens;
  if (infoHasValue(e.reasoningTokens) && e.reasoningTokens !== 0) {
    summaryData['Reasoning Tokens'] = e.reasoningTokens === -1 ? 'enc' : e.reasoningTokens;
  }
  if (infoHasValue(e.contentTokens) && e.contentTokens > 0) {
    summaryData['Content Tokens'] = e.contentTokens;
  }
  if (infoHasValue(e.error) && e.error !== '') summaryData['Error'] = e.error;
  if (infoHasValue(e.decision) && e.decision !== '') summaryData['Decision'] = e.decision;
  if (infoHasValue(e.provenance) && e.provenance !== '') summaryData['Provenance'] = e.provenance;
  if (infoHasValue(e.upstreamUrl) && e.upstreamUrl !== '') summaryData['Upstream URL'] = e.upstreamUrl;
  if (infoHasValue(e.respStatus) && e.respStatus > 0) summaryData['Response Status'] = e.respStatus;
  return summaryData;
}

function buildEntryModalTitle(e) {
  var prov = e.provider || '';
  var mod = e.model || e.originalModel || '';
  var left = prov && mod ? (prov + ' / ' + mod) : (prov || mod || (e.id || t('infoRequestInfo')));
  return left + ' \u2014 ' + (e.status || 'unknown') + ' (' + formatLatency(e.latencyMs || 0) + ')';
}

function renderTraceAttemptsHtml(attemptLines) {
  if (!attemptLines || attemptLines.length <= 1) return '';
  var list = {};
  for (var i = 0; i < attemptLines.length; i++) {
    var a = attemptLines[i];
    var label = t('infoAttempt', [a.n != null ? a.n : (i + 1)]);
    list[label] = {
      status: a.status || (a.error || !a.respStatus || a.respStatus >= 400 ? 'error' : 'success'),
      respStatus: a.respStatus || 0,
      key: a.keyName || a.key || '',
      latencyMs: a.latencyMs || 0,
      ttftMs: a.ttftMs || 0,
      decision: a.decision || '',
      error: a.error || ''
    };
  }
  return renderInfoSection(t('infoAttempts') + ' (' + attemptLines.length + ')', list, null, monitorSectionOptions('monitor-attempts', attemptLines, true));
}

async function loadTraceDetails(e) {
  if (!e || !e.id || currentInfoModalRequestId !== e.id) return;
  var loadingEl = document.getElementById('trace-loading-section');
  if (!loadingEl) return;
  try {
    var data = await apiGet('/traces/req/' + encodeURIComponent(e.id));
    if (currentInfoModalRequestId !== e.id) return;
    var traceHtml = '';
    if (data && !data.error && data.lines && data.lines.length > 0) {
      var reqLine = data.lines.find(function(l) { return l.type === 'request'; });
      var attemptLines = data.lines.filter(function(l) { return l.type === 'attempt'; });
      var lastAttempt = attemptLines.length > 0 ? attemptLines[attemptLines.length - 1] : null;
      if (lastAttempt && (!e.provider || !e.status)) {
        if (!e.provider && lastAttempt.provider) e.provider = lastAttempt.provider;
        if (!e.model && lastAttempt.model) e.model = lastAttempt.model;
        if (!e.status) e.status = lastAttempt.status || (lastAttempt.error || !lastAttempt.respStatus || lastAttempt.respStatus >= 400 ? 'error' : 'success');
        if (!e.latencyMs && lastAttempt.latencyMs) e.latencyMs = lastAttempt.latencyMs;
        if (!e.ttftMs && lastAttempt.ttftMs) e.ttftMs = lastAttempt.ttftMs;
        if (!e.respStatus && lastAttempt.respStatus) e.respStatus = lastAttempt.respStatus;
        if (!e.error && lastAttempt.error) e.error = lastAttempt.error;
        if (!e.decision && lastAttempt.decision) e.decision = lastAttempt.decision;
        if (!e.upstreamUrl && lastAttempt.upstreamURL) e.upstreamUrl = lastAttempt.upstreamURL;
        var titleEl = document.getElementById('info-modal-title');
        if (titleEl) titleEl.textContent = buildEntryModalTitle(e);
        var infoSec = document.getElementById('monitor-request-info');
        if (infoSec) {
          var sd = buildEntrySummaryData(e);
          infoSec.outerHTML = renderInfoSection(t('infoRequestInfo'), sd, null, monitorSectionOptions('monitor-request-info', sd, true));
        }
      }
      if (attemptLines.length > 1) traceHtml += renderTraceAttemptsHtml(attemptLines);
      if (reqLine && infoHasValue(reqLine.reqBody)) traceHtml += monitorRenderDataSection(t('infoRequestBody'), reqLine.reqBody, 'monitor-request');
      if (reqLine && infoHasValue(reqLine.reqHeaders)) traceHtml += monitorRenderDataSection(t('infoRequestHeaders'), reqLine.reqHeaders, 'monitor-request-headers');
      if (lastAttempt) {
        if (infoHasValue(lastAttempt.respHeaders)) traceHtml += monitorRenderDataSection(t('infoResponseHeaders'), lastAttempt.respHeaders, 'monitor-response-headers');
        if (infoHasValue(lastAttempt.respStatus)) traceHtml += monitorRenderStatusSection(lastAttempt.respStatus, 'monitor-status');
        if (infoHasValue(lastAttempt.respBody)) traceHtml += monitorRenderDataSection(t('infoResponseBody'), lastAttempt.respBody, 'monitor-response-body');
      }
    }
    if (!traceHtml) traceHtml = monitorRenderTextSection(t('infoTraceDetail'), 'trace-loading-section', 'trace-loading-text', t('infoTraceNA'), false, false);
    loadingEl.outerHTML = traceHtml;
  } catch (ex) {
    if (currentInfoModalRequestId !== e.id) return;
    loadingEl.outerHTML = monitorRenderTextSection(t('infoTraceDetail'), 'trace-loading-section', 'trace-loading-text', t('infoTraceNA'), false, false);
  }
}

function showUsageEntryInfoWithData(e, opts) {
  opts = opts || {};
  var overlay = document.getElementById('info-modal-overlay');
  var titleEl = document.getElementById('info-modal-title');
  var bodyEl = document.getElementById('info-modal-body');
  if (!overlay || !titleEl || !bodyEl) return;
  titleEl.textContent = buildEntryModalTitle(e);
  bodyEl.classList.add('info-modal-monitor');
  __infoModalSections = [];
  __rawFieldMap = {};
  currentInfoModalRequestId = e.id || null;
  currentInfoModalReasoningEl = null;
  currentInfoModalAssistantEl = null;
  currentInfoModalUsageEl = null;
  currentInfoModalStreamingDone = false;
  var html = '';
  var summaryData = buildEntrySummaryData(e);
  if (Object.keys(summaryData).length > 0) html += renderInfoSection(t('infoRequestInfo'), summaryData, null, monitorSectionOptions('monitor-request-info', summaryData, true));
  if (infoHasValue(e.reqPayload)) html += monitorRenderDataSection(t('infoRequestBody'), e.reqPayload, 'monitor-request');
  if (infoHasValue(e.reqHeaders)) html += monitorRenderDataSection(t('infoRequestHeaders'), e.reqHeaders, 'monitor-request-headers');
  if (e.status === 'processing' && usageDebugMode) {
    html += monitorRenderTextSection(t('infoReasoning'), 'streaming-reasoning-section', 'streaming-reasoning-text', t('infoThinking'), true, false);
    html += monitorRenderTextSection(t('infoAssistantMsg'), 'streaming-assistant-section', 'streaming-assistant-text', '', true, false);
    html += monitorRenderTextSection(t('infoUsage'), 'streaming-usage-section', 'streaming-usage-text', t('infoWaiting'), true, true);
  } else {
    if (infoHasValue(e.respHeaders)) html += monitorRenderDataSection(t('infoResponseHeaders'), e.respHeaders, 'monitor-response-headers');
    if (infoHasValue(e.respStatus)) html += monitorRenderStatusSection(e.respStatus, 'monitor-status');
    if (infoHasValue(e.respPayload)) html += monitorRenderDataSection(t('infoResponseBody'), e.respPayload, 'monitor-response-body');
    if (infoHasValue(e.__streamingReasoning)) html += monitorRenderTextSection(t('infoReasoning'), 'streaming-reasoning-section', 'streaming-reasoning-text', e.__streamingReasoning, false, false);
    if (infoHasValue(e.__streamingAssistant)) html += monitorRenderTextSection(t('infoAssistantMsg'), 'streaming-assistant-section', 'streaming-assistant-text', e.__streamingAssistant, false, false);
  }
  var noPayload = !infoHasValue(e.reqPayload) && !infoHasValue(e.respPayload) && !infoHasValue(e.reqHeaders) && !infoHasValue(e.respHeaders);
  var allowTraceFallback = !!(e.id && e.status !== 'processing' && noPayload && (traceEnabled || opts.preferTrace || (window.__settings && window.__settings.trace && window.__settings.trace.enabled)));
  if (allowTraceFallback) html += monitorRenderTextSection(t('infoTraceDetail'), 'trace-loading-section', 'trace-loading-text', t('infoLoadingTrace'), false, false);
  bodyEl.innerHTML = html || '<div class="info-section info-section-monitor"><div class="info-section-title"><span class="info-section-title-text">' + escapeHtml(t('noData')) + '</span></div></div>';
  if (allowTraceFallback) loadTraceDetails(e);
  if (e.status === 'processing' && usageDebugMode) {
    currentInfoModalReasoningEl = document.getElementById('streaming-reasoning-text');
    currentInfoModalAssistantEl = document.getElementById('streaming-assistant-text');
    currentInfoModalUsageEl = document.getElementById('streaming-usage-text');
    if (currentInfoModalReasoningEl) currentInfoModalReasoningEl.setAttribute('data-placeholder', '1');
    if (currentInfoModalUsageEl) currentInfoModalUsageEl.setAttribute('data-placeholder', '1');
    var inflight = inflightEntries[e.id];
    if (inflight) {
      if (currentInfoModalReasoningEl && infoHasValue(inflight.__streamingReasoning)) {
        currentInfoModalReasoningEl.removeAttribute('data-placeholder');
        currentInfoModalReasoningEl.textContent = inflight.__streamingReasoning;
      }
      if (currentInfoModalAssistantEl && infoHasValue(inflight.__streamingAssistant)) currentInfoModalAssistantEl.textContent = inflight.__streamingAssistant;
      if (currentInfoModalUsageEl && infoHasValue(inflight.__streamingUsage)) {
        currentInfoModalUsageEl.removeAttribute('data-placeholder');
        currentInfoModalUsageEl.textContent = inflight.__streamingUsage;
        var usageSection = document.getElementById('streaming-usage-section');
        if (usageSection) usageSection.style.display = '';
      }
    }
  }
  overlay.classList.add('show');
  bodyEl.setAttribute('tabindex', '-1');
  bodyEl.focus();
  document.addEventListener('keydown', usageInfoModalEscapeHandler);
}


function copyStreamingTextById(btn, textId) {
  var pre = document.getElementById(textId);
  if (!pre) return;
  navigator.clipboard.writeText(pre.textContent || '').then(function() { infoCopyFeedback(btn); });
}

function copyStreamingText(btn) {
  var field = btn.closest('.info-field');
  if (!field) return;
  var pre = field.querySelector('.info-json');
  if (!pre) return;
  navigator.clipboard.writeText(pre.textContent || '').then(function() { infoCopyFeedback(btn); });
}

function usageInfoModalEscapeHandler(e) {
  if (e.key === 'Escape') { closeUsageEntryInfo(); }
}

function closeUsageEntryInfo() {
  var overlay = document.getElementById('info-modal-overlay');
  var bodyEl = document.getElementById('info-modal-body');
  overlay.classList.remove('show');
  if (bodyEl) bodyEl.classList.remove('info-modal-monitor');
  document.removeEventListener('keydown', usageInfoModalEscapeHandler);
  currentInfoModalRequestId = null;
  currentInfoModalReasoningEl = null;
  currentInfoModalAssistantEl = null;
  currentInfoModalUsageEl = null;
  currentInfoModalStreamingDone = false;
}

function updateStreamingModalResponse(entry) {
  var bodyEl = document.getElementById('info-modal-body');
  if (!bodyEl || !bodyEl.classList.contains('info-modal-monitor')) return;
  var titleEl = document.getElementById('info-modal-title');
  if (titleEl && entry) {
    titleEl.textContent = buildEntryModalTitle(entry);
  }
  var summaryEl = document.getElementById('monitor-request-info');
  if (summaryEl && entry) {
    var sd = buildEntrySummaryData(entry);
    if (Object.keys(sd).length > 0) {
      summaryEl.outerHTML = renderInfoSection(t('infoRequestInfo'), sd, null, monitorSectionOptions('monitor-request-info', sd, true));
    }
  }
  // Remove transient live-streaming placeholders once final response arrives.
  ['streaming-reasoning-section', 'streaming-assistant-section', 'streaming-usage-section', 'streaming-response-body-section'].forEach(function(sid) {
    var el = document.getElementById(sid);
    if (el) el.remove();
  });
  var responseBody = document.getElementById('monitor-response-body');
  var responseHeaders = document.getElementById('monitor-response-headers');
  var status = document.getElementById('monitor-status');
  if (responseBody) responseBody.remove();
  if (responseHeaders) responseHeaders.remove();
  if (status) status.remove();
  if (infoHasValue(entry.respHeaders)) {
    var headersHtml = monitorRenderDataSection(t('infoResponseHeaders'), entry.respHeaders, 'monitor-response-headers');
    var headersTemp = document.createElement('div');
    headersTemp.innerHTML = headersHtml;
    bodyEl.appendChild(headersTemp.firstElementChild);
  }
  if (infoHasValue(entry.respStatus)) {
    var statusHtml = monitorRenderStatusSection(entry.respStatus, 'monitor-status');
    var statusTemp = document.createElement('div');
    statusTemp.innerHTML = statusHtml;
    bodyEl.appendChild(statusTemp.firstElementChild);
  }
  if (infoHasValue(entry.respPayload)) {
    var bodyHtml = monitorRenderDataSection(t('infoResponseBody'), entry.respPayload, 'monitor-response-body');
    var bodyTemp = document.createElement('div');
    bodyTemp.innerHTML = bodyHtml;
    bodyEl.appendChild(bodyTemp.firstElementChild);
  }
}
