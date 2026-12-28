// ===== Entry: page lifecycle (called by the SPA router) =====

async function renderUsage(c) {
  try {
  var cachedEntries = lastUsageEntries.slice();
  var quotaCardHtml = '<div class="card"><div class="card-title" style="display:flex;justify-content:space-between;align-items:center"><span>' + t('quotaMonitor') + '</span><button type="button" class="btn btn-sm btn-ghost" onclick="resetQuotaTimers()">' + t('resetQuota') + '</button></div><div class="quota-section quota-section-scroll"><table class="usage-table quota-table"><thead><tr><th>' + t('thProvider') + '</th><th>' + t('thModel') + '</th><th>' + t('thQuota') + '</th><th>' + t('thInput') + '</th><th>' + t('thOutput') + '</th><th>' + t('thLatency') + '</th><th>' + t('thAvgSpeed') + '</th></tr></thead><tbody id="quota-tbody"></tbody></table></div></div>';
  c.innerHTML = '\
    <div class="usage-header usage-fullscreen">\
      <div class="usage-body-grid">\
        <div class="usage-left-col">\
          <div class="quota-monitor-card">' + quotaCardHtml + '\
          </div>\
          <div class="recent-requests-section">' + renderRecentRequestsInline(cachedEntries) + '</div>\
        </div>\
        <div class="usage-right-col" id="usage-console-col"></div>\
      </div>\
    </div>';
  c.classList.remove('usage-page');
  var mainEl = document.querySelector('.main');
  if (mainEl) mainEl.classList.add('main-no-scroll');
  var results = await Promise.allSettled([
    apiGet('/monitor/summary'),
    apiGet('/monitor?limit=500'),
    apiGet('/monitor/quotas'),
    apiGet('/settings'),
    apiGet('/providers')
  ]);
  if (currentPage !== 'monitor') return;
  var summary = results[0].status === 'fulfilled' ? results[0].value : {};
  var usage = results[1].status === 'fulfilled' ? results[1].value : {};
  var quotas = results[2].status === 'fulfilled' ? results[2].value : {};
  var settings = results[3].status === 'fulfilled' ? results[3].value : {};
  if (results[4].status === 'fulfilled' && results[4].value && results[4].value.providers) {
    providersCache = results[4].value.providers;
    buildModelIdToAlias();
  }
  var rejected = results.slice(0, 4).some(function(r) { return r.status === 'rejected'; });
  if (rejected) toast(t('loadFailed') || 'Load failed', 'error');
  usageDebugMode = !!(settings && settings.debugMode);
  traceEnabled = !!(settings && settings.trace && settings.trace.enabled);
  mergeUsageEntries(usage.entries || []);
  var quotaBars = quotas.quotas || [];
  quotaBarItems = {};
  var tbody = document.getElementById('quota-tbody');
  if (tbody) {
    updateQuotaTable(quotaBars);
    refreshAllKeyDetails();
  }
  updateUsageSummary(summary);
  updateRecentRequestsInline(lastUsageEntries);
  scheduleMonitorTableAutoFit();
  var consoleCol = document.getElementById('usage-console-col');
  if (consoleCol && typeof buildConsoleInto === 'function') {
    buildConsoleInto(consoleCol);
  }
  startUsageRefresh();
  ensureProcessingTimer();
  } catch(e) {
    c.innerHTML = emptyState(t('loadFailed') || 'Load failed');
    console.warn('renderUsage failed:', e);
  }
}

function updateProcessingLatencyCells() {
  var rows = document.querySelectorAll('tr[data-status="processing"]');
  for (var i = 0; i < rows.length; i++) {
    var row = rows[i];
    var ts = row.getAttribute('data-ts');
    if (!ts) continue;
    var base = new Date(ts).getTime();
    if (isNaN(base)) continue;
    // TTFT cell: frozen once data-ttft is set; otherwise tick wall-clock.
    if (!row.getAttribute('data-ttft')) {
      var ttftElapsed = Date.now() - base;
      if (isNaN(ttftElapsed) || ttftElapsed < 0) ttftElapsed = 0;
      var ttftCell = row.querySelector('.ttft-cell');
      if (ttftCell) {
        ttftCell.textContent = ttftElapsed > MAX_PROCESSING_MS ? '>10m' : formatTTFT(ttftElapsed);
      }
    }
    // GT + speed cells: only after gen start (first token). Local
    // textContent patch per row — no full re-render.
    var genStart = row.getAttribute('data-gen-start');
    if (!genStart) continue;
    var gtMs = Date.now() - Number(genStart);
    if (isNaN(gtMs) || gtMs < 0) gtMs = 0;
    var gtCell = row.querySelector('.gt-cell');
    if (gtCell) {
      gtCell.textContent = gtMs > MAX_PROCESSING_MS ? '>10m' : formatGenTime(gtMs);
    }
    var outVal = Number(row.getAttribute('data-out') || '0');
    var resVal = Number(row.getAttribute('data-res') || '0');
    var ctVal = Number(row.getAttribute('data-ct') || '0');
    var resValN = (typeof resNum === 'function') ? resNum(resVal) : (resVal < 0 ? 0 : resVal);
    var spdBase = Math.max(resValN + ctVal, outVal);
    var spdCell = row.querySelector('.speed-cell');
    if (spdCell) spdCell.textContent = formatGenSpeed(spdBase, gtMs);
  }
}

function ensureProcessingTimer() {
  if (processingTimer) return;
  processingTimer = setInterval(function() {
    if (currentPage === 'monitor' && hasProcessingEntries()) {
      updateProcessingLatencyCells();
    } else {
      clearInterval(processingTimer);
      processingTimer = null;
    }
  }, 200);
}

function stopProcessingTimer() {
  if (processingTimer) {
    clearInterval(processingTimer);
    processingTimer = null;
  }
}

var usageReconnectTimer = null;
var usageReconnectDelay = 1000;

var usageSSEUnsub = null;

function connectUsageSSE() {
  if (usageReconnectTimer) {
    clearTimeout(usageReconnectTimer);
    usageReconnectTimer = null;
  }
  if (usageSSEUnsub) {
    try { usageSSEUnsub(); } catch(e) {}
    usageSSEUnsub = null;
  }
  if (usageEventSource) {
    usageEventSource.close();
    usageEventSource = null;
  }
  lastSseVersion = 0;

  // P0: 优先复用 headerStats 的共享 /api/monitor/events 连接，避免单页重复建连占满 HTTP/1.1 6 连接池
  if (typeof window !== 'undefined' && typeof window.__monitorSSESubscribe === 'function') {
    var virtualES = { _trWrapped: true, readyState: 1 };
    applyUsageSSEHandlers(virtualES);
    var listener = {
      onmessage: function(ev) {
        if (currentPage !== 'monitor') return;
        if (typeof virtualES.onmessage === 'function') virtualES.onmessage(ev);
      },
      onopen: function() {
        var status = document.getElementById('console-status');
        if (status) status.textContent = t('connected');
      },
      onerror: function() {
        var status = document.getElementById('console-status');
        if (status) status.textContent = t('disconnected');
        if (currentPage === 'monitor' && typeof refreshQuotaData === 'function') {
          refreshQuotaData();
        }
      }
    };
    usageSSEUnsub = window.__monitorSSESubscribe(listener);
    return;
  }

  if (typeof EventSource === 'undefined') return;
  var es = new EventSource('/api/monitor/events');
  usageEventSource = es;
  es._trWrapped = true;
  applyUsageSSEHandlers(es);
  es.onopen = function() {
    var status = document.getElementById('console-status');
    if (status) status.textContent = t('connected');
    usageReconnectDelay = 1000;
    if (usageReconnectTimer) {
      clearTimeout(usageReconnectTimer);
      usageReconnectTimer = null;
    }
  };
  es.onerror = function() {
    try { es.close(); } catch(e) {}
    if (usageEventSource === es) usageEventSource = null;
    var status = document.getElementById('console-status');
    if (status) status.textContent = t('disconnected');
    if (currentPage === 'monitor' && !usageReconnectTimer) scheduleUsageReconnect();
    // Compensation pull: with the SSE link down, streaming token updates stop
    // reaching the Recent DOM. Trigger one immediate refreshQuotaData instead
    // of waiting for the next 5s poll, so a short stream still shows output
    // before it terminates (review Bug2/C).
    if (currentPage === 'monitor') {
      if (typeof refreshQuotaData === 'function') refreshQuotaData();
    }
  };
}

function scheduleUsageReconnect() {
  if (usageReconnectTimer) return;
  // Exponential backoff with jitter: 1s -> 2s -> 4s -> ... capped at 30s.
  var jitter = 0.8 + Math.random() * 0.4;
  var delay = Math.round(usageReconnectDelay * jitter);
  usageReconnectTimer = setTimeout(function() {
    usageReconnectTimer = null;
    if (currentPage === 'monitor') connectUsageSSE();
    usageReconnectDelay = Math.min(usageReconnectDelay * 2, 30000);
  }, delay);
}

function startUsageRefresh() {
  if (usageReconnectTimer) {
    clearTimeout(usageReconnectTimer);
    usageReconnectTimer = null;
  }
  usageReconnectDelay = 1000;
  connectUsageSSE();

  usageVisibilityHandler = function() {
    if (document.visibilityState === 'visible' && currentPage === 'monitor') {
      if (!usageSSEUnsub && (!usageEventSource || usageEventSource.readyState === EventSource.CLOSED)) {
        connectUsageSSE();
      }
      if (typeof scheduleQuotaRefresh === 'function') scheduleQuotaRefresh();
      else refreshQuotaData();
    }
  };
  document.addEventListener('visibilitychange', usageVisibilityHandler);

  // Adaptive polling: while any request is processing, poll every 1s so a
  // short stream's tokens are reflected even if the SSE link is down; idle
  // drops back to 5s. Recursive setTimeout (not setInterval) so the interval
  // can change between ticks.
  function usagePeriodicTick() {
    if (currentPage !== 'monitor') return;
    var interval = (typeof hasProcessingEntries === 'function' && hasProcessingEntries()) ? 1000 : 5000;
    if (document.visibilityState === 'visible') {
      if (typeof scheduleQuotaRefresh === 'function') scheduleQuotaRefresh();
      else refreshQuotaData();
    }
    usagePeriodicTimer = setTimeout(usagePeriodicTick, interval);
  }
  usagePeriodicTick();
}

function stopUsageRefresh() {
  if (usageVisibilityHandler) {
    document.removeEventListener('visibilitychange', usageVisibilityHandler);
    usageVisibilityHandler = null;
  }
  if (usageReconnectTimer) {
    clearTimeout(usageReconnectTimer);
    usageReconnectTimer = null;
  }
  if (usageSSEUnsub) {
    try { usageSSEUnsub(); } catch(e) {}
    usageSSEUnsub = null;
  }
  if (usageEventSource) {
    usageEventSource.close();
    usageEventSource = null;
  }
  if (usagePeriodicTimer) {
    clearTimeout(usagePeriodicTimer);
    usagePeriodicTimer = null;
  }
  if (lockCountdownInterval) {
    clearInterval(lockCountdownInterval);
    lockCountdownInterval = null;
  }
  lockCountdownTimerStarted = false;
  stopProcessingTimer();
}

if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
  window.addEventListener('beforeunload', stopUsageRefresh);
  window.addEventListener('pagehide', stopUsageRefresh);
}

async function clearUsage() {
  await apiDelete('/monitor');
  toast(t('usageCleared'), 'info');
  renderUsage(document.getElementById('page-content'));
}

async function resetQuotaTimers() {
	var ok = await confirmModal(t('confirmResetQuota'));
	if (!ok) return;
	try {
		var resp = await apiPost('/monitor/reset-quota', {});
		if (resp && resp.ok) {
			toast(t('quotaReset'), 'success');
			refreshQuotaMonitor();
		} else {
			toast(t('failed', [resp.error || '']), 'error');
		}
	} catch(e) {
		toast(t('failed', [e.message]), 'error');
	}
}

function refreshQuotaMonitor() {
	var c = document.getElementById('page-content');
	if (c) renderUsage(c);
}