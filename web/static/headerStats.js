// headerStats.js —— 顶部 header 的 stat-grid 实时统计模块
var headerStatsEventSource = null;
var headerStatsRefreshScheduled = false;
var headerStatsReconnectTimer = null;
var headerStatsBackoffState = { delay: 1000 };

function applyHeaderStatLabels() {
  var labels = ['totalRequests', 'success', 'errors', 'avgLatency', 'totalInput', 'totalOutput'];
  var labelEls = document.querySelectorAll('#header-stat-grid .stat-label');
  for (var i = 0; i < labelEls.length && i < labels.length; i++) {
    labelEls[i].textContent = t(labels[i]);
  }
}

function initHeaderStats() {
  applyHeaderStatLabels();
  refreshHeaderStats();
  startHeaderStatsSSE();
}

async function refreshHeaderStats() {
  try {
    var summary = await apiGet('/monitor/summary');
    if (!summary || summary.error) return;
    var cards = document.querySelectorAll('#header-stat-grid .stat-value');
    if (cards.length >= 6) {
      cards[0].textContent = summary.total;
      cards[1].textContent = summary.success;
      cards[2].textContent = summary.error;
      cards[3].textContent = (typeof formatLatency === 'function') ? formatLatency(summary.avgLatencyMs) : (summary.avgLatencyMs / 1000).toFixed(1) + 's';
      cards[4].textContent = formatMillionTokens(summary.totalInputTokens);
      cards[5].textContent = formatMillionTokens(summary.totalOutputTokens);
    }
  } catch(e) {}
}

function scheduleHeaderStatsReconnect() {
  if (headerStatsReconnectTimer) return;
  window.sseBackoff.schedule(function() {
    headerStatsReconnectTimer = null;
    startHeaderStatsSSE();
  }, headerStatsBackoffState);
  headerStatsReconnectTimer = headerStatsBackoffState.timer;
}

var _monitorSSEListeners = [];

function _emitMonitorSSE(kind, payload) {
  for (var i = 0; i < _monitorSSEListeners.length; i++) {
    var l = _monitorSSEListeners[i];
    if (!l) continue;
    try {
      if (kind === 'message' && typeof l.onmessage === 'function') l.onmessage(payload);
      else if (kind === 'open' && typeof l.onopen === 'function') l.onopen();
      else if (kind === 'error' && typeof l.onerror === 'function') l.onerror();
    } catch (e) {}
  }
}

window.__monitorSSESubscribe = function(listener) {
  if (!listener) return function() {};
  if (_monitorSSEListeners.indexOf(listener) < 0) {
    _monitorSSEListeners.push(listener);
  }
  if (!headerStatsHubUnsub && !headerStatsEventSource && !headerStatsReconnectTimer) {
    startHeaderStatsSSE();
  } else if (
    (headerStatsHubUnsub && typeof window !== 'undefined' && window.TinyLabSSEHub && typeof window.TinyLabSSEHub.isConnected === 'function' && window.TinyLabSSEHub.isConnected()) ||
    (headerStatsEventSource && headerStatsEventSource.readyState === 1)
  ) {
    if (typeof listener.onopen === 'function') {
      try { listener.onopen(); } catch (e) {}
    }
  }
  return function() {
    var idx = _monitorSSEListeners.indexOf(listener);
    if (idx >= 0) _monitorSSEListeners.splice(idx, 1);
  };
};

var headerStatsHubUnsub = null;

function startHeaderStatsSSE() {
  clearTimeout(headerStatsReconnectTimer);
  headerStatsReconnectTimer = null;
  if (headerStatsHubUnsub) {
    try { headerStatsHubUnsub(); } catch(e) {}
    headerStatsHubUnsub = null;
  }
  if (headerStatsEventSource) {
    try { headerStatsEventSource.close(); } catch(e) {}
    headerStatsEventSource = null;
  }

  // P1: 优先接入统一多路复用 SSE Hub，与 pet/console/approvals 共用 1 条长连接
  if (typeof window !== 'undefined' && window.TinyLabSSEHub && typeof window.TinyLabSSEHub.subscribe === 'function') {
    headerStatsHubUnsub = window.TinyLabSSEHub.subscribe('monitor', {
      onOpen: function() {
        _emitMonitorSSE('open');
      },
      onError: function() {
        _emitMonitorSSE('error');
      },
      onEvent: function(evName, dataStr) {
        if (evName !== 'event') return;
        _emitMonitorSSE('message', { data: dataStr });
        try {
          var data = JSON.parse(dataStr);
          if (data.type === 'usage-updated' || data.type === 'key-inflight') {
            scheduleHeaderStatsRefresh();
          }
        } catch(e) {}
      }
    });
    return;
  }

  if (typeof EventSource === 'undefined') return;
  var es = new EventSource('/api/monitor/events');
  headerStatsEventSource = es;
  es.onopen = function() {
    window.sseBackoff.reset(headerStatsBackoffState);
    clearTimeout(headerStatsReconnectTimer);
    headerStatsReconnectTimer = null;
    _emitMonitorSSE('open');
  };
  es.onerror = function() {
    try { es.close(); } catch(e) {}
    if (headerStatsEventSource === es) headerStatsEventSource = null;
    _emitMonitorSSE('error');
    if (!headerStatsReconnectTimer) scheduleHeaderStatsReconnect();
  };
  es.onmessage = function(ev) {
    _emitMonitorSSE('message', ev);
    try {
      var data = JSON.parse(ev.data);
      if (data.type === 'usage-updated' || data.type === 'key-inflight') {
        scheduleHeaderStatsRefresh();
      }
    } catch(e) {}
  };
}

window.addEventListener('beforeunload', stopHeaderStatsSSE);
window.addEventListener('pagehide', stopHeaderStatsSSE);

function stopHeaderStatsSSE() {
  if (headerStatsReconnectTimer) {
    clearTimeout(headerStatsReconnectTimer);
    headerStatsReconnectTimer = null;
  }
  if (headerStatsHubUnsub) {
    try { headerStatsHubUnsub(); } catch(e) {}
    headerStatsHubUnsub = null;
  }
  if (headerStatsEventSource) {
    try { headerStatsEventSource.close(); } catch(e) {}
    headerStatsEventSource = null;
  }
}

function scheduleHeaderStatsRefresh() {
  if (headerStatsRefreshScheduled) return;
  headerStatsRefreshScheduled = true;
  setTimeout(function() {
    headerStatsRefreshScheduled = false;
    refreshHeaderStats();
  }, 300);
}