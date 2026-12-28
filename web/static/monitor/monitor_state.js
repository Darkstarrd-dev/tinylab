// ===== State variables and constants =====

var lastUsageEntries = [];

var modelColorMap = {};
var expandedModels = new Set();
var lockCountdownTimerStarted = false;
var lockCountdownInterval = null;
var quotaBarItems = {};
var keyDetailCache = {};          // key "provider/model" -> { data, ts }
var KEY_DETAIL_TTL = 3000;         // reuse _lastPerKeyRefresh throttle window
// Free Hub 渠道级余额合计（QuotaMonitor 的 Provider 列追加读数）：
// `{ "<jethub短id>": { groups:[{unit,total}], okCount, failedCount } }`，
// 由 `/api/jethub/balances` 填充（后端已带 120s TTL 缓存）。
var providerBalances = {};
var providerBalancesAt = 0;        // 上次成功/尝试拉取的时刻（60s 节流用）
var PROVIDER_BALANCE_TTL = 60000;  // 与 ref 徽标 BADGE_POLL_MS 同值
var _providerBalancesInFlight = null;
var usageDebugMode = false;
var traceEnabled = false;
var usageVisibilityHandler = null;
var usagePeriodicTimer = null;
var _lastPerKeyRefresh = 0;
var lastSseVersion = 0; // last monotonic SSE event version (review Bug1/U1 gap detection)
var inflightEntries = {};
var processingTimer = null;
var usageFilters = { success: true, failure: true, processing: true };
var recentPageSize = 30;
var recentPage = 1;
var recentFilteredCount = 0;
var recentSearchQuery = '';
var recentGroupBySession = false;
var expandedSessions = {}; // sessionKey -> true when expanded; survives re-renders so periodic refresh won't re-collapse
var _monitorTableFitFrame = null;
var currentInfoModalRequestId = null;
var currentInfoModalReasoningEl = null;
var currentInfoModalAssistantEl = null;
var currentInfoModalUsageEl = null;

function formatBody(body) {
  if (typeof formatBodyWithEnvelope === 'function') {
    return formatBodyWithEnvelope(body);
  }
  if (body == null) return '';
  if (typeof body === 'object') {
    if (body.truncated === true && typeof body.raw === 'string') {
      var shown = body.truncatedBytes || body.raw.length;
      var total = body.totalBytes || shown;
      var inner = body.raw;
      if (inner.indexOf('data:') === 0 || inner.indexOf('\ndata:') >= 0) {
        inner = inner.split(/\r?\n/).map(function(line) {
          if (line.indexOf('data: ') === 0) {
            var payload = line.slice(6);
            if (payload === '[DONE]') return 'data: [DONE]';
            try { return 'data: ' + JSON.stringify(JSON.parse(payload), null, 2); }
            catch (e) { return line; }
          }
          return line;
        }).join('\n');
      }
      return '[Truncated: showing ' + shown + ' / ' + total + ' bytes]\n\n' + inner;
    }
    try { return JSON.stringify(body, null, 2); } catch (e) { return String(body); }
  }
  var s = String(body);
  if (s.indexOf('data:') === 0 || s.indexOf('\ndata:') >= 0) {
    return s.split(/\r?\n/).map(function(line) {
      if (line.indexOf('data: ') === 0) {
        var payload = line.slice(6);
        if (payload === '[DONE]') return 'data: [DONE]';
        try { return 'data: ' + JSON.stringify(JSON.parse(payload), null, 2); }
        catch (e) { return line; }
      }
      return line;
    }).join('\n');
  }
  return s;
}
var currentInfoModalStreamingDone = false;
var modelIdToAlias = {};

// buildModelIdToAlias builds a reverse lookup map from (provider/model -> alias
// and fallback model -> alias) across all providers in providersCache.
function buildModelIdToAlias() {
  modelIdToAlias = {};
  for (var i = 0; i < (providersCache || []).length; i++) {
    var p = providersCache[i];
    var pName = p.name || p.Name || '';
    var pId = p.id || p.ID || '';
    for (var j = 0; j < (p.models || []).length; j++) {
      var m = p.models[j];
      if (m.alias) {
        if (pName) modelIdToAlias[pName + '/' + m.id] = m.alias;
        if (pId) modelIdToAlias[pId + '/' + m.id] = m.alias;
        if (!modelIdToAlias[m.id]) modelIdToAlias[m.id] = m.alias;
      }
    }
  }
}

// displayModelName returns the best display name for a model: prefer
// provider-scoped alias, then global alias, falling back to originalModel,
// then the raw model ID.
function displayModelName(model, originalModel, provider) {
  var alias = (provider && modelIdToAlias[provider + '/' + model]) || modelIdToAlias[model];
  if (alias) return alias;
  if (originalModel && originalModel !== model) return originalModel;
  return model;
}

function sortEntriesByTimeDesc(entries) {
  entries.sort(function(a, b) {
    var ta = new Date(a.timestamp).getTime();
    var tb = new Date(b.timestamp).getTime();
    return tb - ta;
  });
  return entries;
}

function formatLatency(ms) {
  return (ms / 1000).toFixed(1) + 's';
}

// formatTTFT renders seconds.tenths with zero-padded seconds ("04.2", 4
// chars). Fixed-width so the Recent TTFT column never reflows while ticking.
function formatTTFT(ms) {
  if (ms == null || isNaN(ms) || ms < 0) return '—';
  var totalSeconds = ms / 1000;
  var sec = Math.floor(totalSeconds);
  var tenth = Math.floor((totalSeconds - sec) * 10);
  return (sec < 10 ? '0' : '') + sec + '.' + tenth;
}

// formatGenTime renders MM:SS.d (minutes:seconds.tenths, e.g. "05:55.0", 7
// chars). Fixed-width so the Recent GT column never reflows while ticking;
// minutes are the largest unit (no hours branch — streams past 10m render
// ">10m" via the tick cap).
function formatGenTime(ms) {
  if (ms == null || isNaN(ms) || ms < 0) return '—';
  var totalSeconds = ms / 1000;
  var minutes = Math.floor(totalSeconds / 60);
  var sec = Math.floor(totalSeconds % 60);
  var tenth = Math.floor((totalSeconds - Math.floor(totalSeconds)) * 10);
  return (minutes < 10 ? '0' : '') + minutes + ':' +
    (sec < 10 ? '0' : '') + sec + '.' + tenth;
}

// formatGenSpeed renders tokens/sec with 1 decimal, matching the quota
// table formatAvgSpeed convention. GT below 0.2s or zero output returns
// '—' to avoid divide-by-zero jitter on the first tick.
function formatGenSpeed(outTokens, genMs) {
  if (!outTokens || outTokens <= 0 || !genMs || genMs < 200) return '—';
  return (outTokens / (genMs / 1000)).toFixed(1) + ' tok/s';
}

// entryMetrics derives the TTFT / GT / IN / RES / CT / SPD columns of a usage
// row from an entry. Single source of truth for those six numbers: the Monitor
// Recent Requests table and the Playground response bubbles both render it, so
// a request reads identically in either surface.
//
// TTFT ticks wall-clock until the first token is observed (ttftMs), then
// freezes. GT anchors on the server-side first-content stamp (firstContentMs)
// when present, else ts + ttftMs; a finished entry freezes at
// latencyMs - ttftMs. RES/CT prefer the per-split counters and fall back to the
// aggregate outputTokens for entries recorded before the split existed.
//
// nowMs is injectable for tests. Returns display strings plus the raw anchors
// the Monitor needs for its per-second tick (genStartMs/genSrc/ttftFrozen).
function entryMetrics(e, nowMs) {
  var now = nowMs || Date.now();
  var processing = e.status === 'processing';
  var ttftDisplay, ttftFrozen;
  var hasTTFT = (e.ttftMs != null && e.ttftMs > 0) || !!e.__ttftFrozen;
  if (processing) {
    if (hasTTFT) {
      ttftDisplay = formatTTFT(e.ttftMs || 0);
      ttftFrozen = true;
    } else {
      var ttftElapsed = now - new Date(e.timestamp).getTime();
      if (isNaN(ttftElapsed) || ttftElapsed < 0) ttftElapsed = 0;
      ttftDisplay = formatTTFT(ttftElapsed);
      ttftFrozen = false;
    }
  } else {
    ttftFrozen = true;
    ttftDisplay = hasTTFT ? formatTTFT(e.ttftMs || 0) : '—';
  }
  var genStartMs = null;
  var genSrc = '';
  if (e.firstContentMs && e.firstContentMs > 0) {
    genStartMs = e.firstContentMs;
    genSrc = 'fcm';
  } else if (hasTTFT && e.timestamp) {
    genStartMs = new Date(e.timestamp).getTime() + (e.ttftMs || 0);
    if (isNaN(genStartMs)) genStartMs = null;
    if (genStartMs != null) genSrc = 'ttft';
  }
  var gtMs = null, gtDisplay, spdDisplay;
  var inT = (e.inputTokens || 0);
  var resT = resIsEnc(e.reasoningTokens) ? -1 : (e.reasoningTokens || 0);
  var ctT = (e.contentTokens || 0);
  var outT = (e.outputTokens || 0);
  var resN = resNum(resT);
  if (outT > 0 && resN + ctT === 0) ctT = outT;
  var splitSum = resN + ctT;
  // Completed entries prefer the authoritative upstream outputTokens when
  // present; processing entries use the max of live split estimate and outT.
  var spdBase = (!processing && outT > 0) ? outT : Math.max(splitSum, outT);
  if (processing) {
    if (genStartMs != null) {
      gtMs = now - genStartMs;
      if (isNaN(gtMs) || gtMs < 0) gtMs = 0;
      gtDisplay = formatGenTime(gtMs);
      spdDisplay = formatGenSpeed(spdBase, gtMs);
    } else {
      gtDisplay = '—';
      spdDisplay = '—';
    }
  } else {
    if (genStartMs != null) {
      gtMs = (e.latencyMs || 0) - (e.ttftMs || 0);
      if (isNaN(gtMs) || gtMs < 0) gtMs = 0;
    } else {
      gtMs = e.latencyMs || 0;
    }
    gtDisplay = formatGenTime(gtMs);
    spdDisplay = formatGenSpeed(spdBase, gtMs);
  }
  return {
    ttft: ttftDisplay, gt: gtDisplay, spd: spdDisplay,
    in: inT, res: resT, ct: ctT,
    genStartMs: genStartMs, genSrc: genSrc, ttftFrozen: ttftFrozen,
  };
}

// mergeProcessingEntryFields lifts the live SSE-driven fields (ttft, tokens,
// first-content stamp) of a processing entry onto a snapshot that may lag them:
// REST list snapshots carry older counters than the request-ttft /
// request-tokens events that arrived in between, and regressing a processing
// entry makes GT/OUT/SPD jump backwards. Sentinel-aware for RES: "enc" (-1)
// beats 0/no-info and loses to any counted plaintext. Mutates and returns
// `incoming`; shared by the Monitor list merge and the Playground entry cache.
function mergeProcessingEntryFields(existing, incoming) {
  if (!existing || !incoming) return incoming;
  if ((existing.ttftMs || 0) > (incoming.ttftMs || 0)) incoming.ttftMs = existing.ttftMs;
  if (existing.__ttftFrozen) incoming.__ttftFrozen = true;
  if ((existing.inputTokens || 0) > (incoming.inputTokens || 0)) incoming.inputTokens = existing.inputTokens;
  if ((existing.outputTokens || 0) > (incoming.outputTokens || 0)) incoming.outputTokens = existing.outputTokens;
  var exRes = existing.reasoningTokens, inRes = incoming.reasoningTokens;
  if (inRes === -1) {
    if (exRes > 0) incoming.reasoningTokens = exRes;
  } else if (exRes === -1) {
    if (!(inRes > 0)) incoming.reasoningTokens = -1;
  } else if ((exRes || 0) > (inRes || 0)) {
    incoming.reasoningTokens = exRes;
  }
  if ((existing.contentTokens || 0) > (incoming.contentTokens || 0)) incoming.contentTokens = existing.contentTokens;
  if (existing.firstContentMs && !incoming.firstContentMs) incoming.firstContentMs = existing.firstContentMs;
  return incoming;
}

// resIsEnc reports the encrypted-reasoning sentinel: reasoningTokens == -1
// means opaque reasoning was observed but nothing is countable.
function resIsEnc(res) {
  return res === -1;
}

// resNum normalizes the sentinel to 0 for all total/speed math.
function resNum(res) {
  return resIsEnc(res) ? 0 : (res || 0);
}

// resDisplay renders the RES cell: "enc" for the sentinel, else the number.
function resDisplay(res) {
  return resIsEnc(res) ? 'enc' : String(res || 0);
}

// shortKeyName strips the default "Key-" prefix for the compact Key column
// (Key-1 -> 1). Custom names (Key Main, K1) pass through unchanged; the
// full name stays available via the cell data-tooltip.
function shortKeyName(name) {
  if (!name) return '';
  var m = String(name).match(/^[Kk]ey-(\d+)$/);
  return m ? m[1] : String(name);
}

// findProviderPrefix resolves a usage entry's provider name (or providerId)
// to its configured prefix via providersCache. Falls back to the full name
// when the cache is not ready or the provider was renamed/removed, so the
// Prov column never renders empty.
function findProviderPrefix(entry) {
  var full = entry && (entry.provider || '');
  var pid = entry && (entry.providerId || '');
  if (typeof providersCache !== 'undefined' && providersCache) {
    for (var i = 0; i < providersCache.length; i++) {
      var p = providersCache[i];
      if ((pid && (p.id === pid || p.ID === pid)) ||
          (full && (p.name === full || p.Name === full))) {
        if (p.prefix || p.Prefix) return p.prefix || p.Prefix;
        break;
      }
    }
  }
  return full;
}

function hasProcessingEntries() {
  return lastUsageEntries.some(function(e) { return e.status === 'processing'; });
}

var MAX_PROCESSING_MS = 10 * 60 * 1000; // 10 分钟，超时停止计时
var MAX_PRESERVED_TERMINAL = 200; // 保留被 ring 驱逐的终态条目上限，避免无界增长
function statusToFilter(status) {
  if (status === 'success') return 'success';
  if (status === 'processing') return 'processing';
  return 'failure';
}


function shouldShowUsageEntry(e) {
  if (!usageFilters[statusToFilter(e.status)]) return false;
  var query = recentSearchQuery.trim().toLowerCase();
  if (!query) return true;
  var provider = String(e.provider || '').toLowerCase();
  var provPrefix = String(findProviderPrefix(e) || '').toLowerCase();
  var model = String(e.model || '').toLowerCase();
  var originalModel = String(e.originalModel || '').toLowerCase();
  var displayModel = String(displayModelName(e.model, e.originalModel, e.provider) || '').toLowerCase();
  var keyName = String(e.keyName || '').toLowerCase();
  var id = String(e.id || '').toLowerCase();
  var sessionKey = String(e.sessionKey || '').toLowerCase();
  var err = String(e.error || '').toLowerCase();
  var decision = String(e.decision || '').toLowerCase();
  return provider.indexOf(query) >= 0 || provPrefix.indexOf(query) >= 0 ||
    model.indexOf(query) >= 0 || originalModel.indexOf(query) >= 0 ||
    displayModel.indexOf(query) >= 0 || keyName.indexOf(query) >= 0 ||
    id.indexOf(query) >= 0 || sessionKey.indexOf(query) >= 0 ||
    err.indexOf(query) >= 0 || decision.indexOf(query) >= 0;
}

function scheduleMonitorTableAutoFit() {
  if (_monitorTableFitFrame !== null) return;
  var schedule = window.requestAnimationFrame || function(fn) { return window.setTimeout(fn, 0); };
  _monitorTableFitFrame = schedule(function() {
    _monitorTableFitFrame = null;
    autoFitMonitorTables();
  });
}

function autoFitMonitorTables() {
  var tables = document.querySelectorAll('.usage-header table.usage-table');
  for (var i = 0; i < tables.length; i++) fitMonitorTable(tables[i]);
}

function fitMonitorTable(table) {
  if (!table || !table.isConnected || !table.rows.length) return;
  // Recent Requests ships an explicit <colgroup> with ch-locked widths;
  // autofit must not touch it (percentage redistribution squeezes the
  // fixed numeric columns and lets TIME/MODEL sprawl).
  if (table.getAttribute('data-nofit') === '1') return;
  var measure = table.cloneNode(true);
  measure.removeAttribute('id');
  measure.querySelectorAll('[id]').forEach(function(el) { el.removeAttribute('id'); });
  var oldMeasureColgroup = measure.querySelector(':scope > colgroup');
  if (oldMeasureColgroup) oldMeasureColgroup.remove();
  measure.style.cssText = 'position:absolute;left:-100000px;top:0;visibility:hidden;display:table;table-layout:auto;width:max-content;min-width:0;max-width:none;';
  var measureCells = measure.querySelectorAll('th,td');
  for (var i = 0; i < measureCells.length; i++) {
    measureCells[i].style.width = 'auto';
    measureCells[i].style.minWidth = '0';
    measureCells[i].style.maxWidth = 'none';
    measureCells[i].style.overflow = 'visible';
    measureCells[i].style.textOverflow = 'clip';
  }
  document.body.appendChild(measure);
  var header = measure.tHead && measure.tHead.rows.length ? measure.tHead.rows[0] : null;
  var colCount = header ? header.cells.length : 0;
  if (!colCount) {
    document.body.removeChild(measure);
    return;
  }
  var widths = [];
  for (var c = 0; c < colCount; c++) widths[c] = 0;
  // Fixed-width numeric columns (Recent TTFT/GT/IN/RES/CT/Spd, marked
  // data-fixed on the header) keep their CSS ch widths: skip measuring so
  // ticking values never trigger a whole-table reflow.
  var fixed = [];
  for (var fc = 0; fc < colCount; fc++) fixed[fc] = header && header.cells[fc] && header.cells[fc].getAttribute('data-fixed') === '1';
  var rows = measure.querySelectorAll('tr');
  for (var r = 0; r < rows.length; r++) {
    if (rows[r].style.display === 'none' || rows[r].hidden) continue;
    var column = 0;
    var cells = rows[r].cells;
    for (var j = 0; j < cells.length && column < colCount; j++) {
      var cell = cells[j];
      var span = cell.colSpan || 1;
      if (span === 1 && !fixed[column]) widths[column] = Math.max(widths[column], Math.ceil(cell.getBoundingClientRect().width));
      column += span;
    }
  }
  document.body.removeChild(measure);
  var total = widths.reduce(function(sum, width) { return sum + width; }, 0);
  if (!total) return;
  var colgroup = table.querySelector(':scope > colgroup');
  if (!colgroup) {
    colgroup = document.createElement('colgroup');
    table.insertBefore(colgroup, table.firstChild);
  }
  while (colgroup.children.length < colCount) colgroup.appendChild(document.createElement('col'));
  while (colgroup.children.length > colCount) colgroup.lastElementChild.remove();
  table.classList.add('monitor-auto-fit-table');
  var containerWidth = table.parentElement ? table.parentElement.clientWidth : 0;
  if (containerWidth > 0 && containerWidth >= total) {
    table.style.width = '100%';
    table.style.minWidth = '100%';
    for (var k = 0; k < colCount; k++) {
      if (fixed[k]) { colgroup.children[k].style.width = ''; continue; }
      var pct = (widths[k] / total * 100).toFixed(2) + '%';
      colgroup.children[k].style.width = pct;
    }
  } else {
    table.style.width = total + 'px';
    table.style.minWidth = total + 'px';
    for (var k = 0; k < colCount; k++) {
      if (fixed[k]) { colgroup.children[k].style.width = ''; continue; }
      colgroup.children[k].style.width = widths[k] + 'px';
    }
  }
  table.style.tableLayout = 'fixed';
}

window.addEventListener('resize', scheduleMonitorTableAutoFit);
if (typeof MutationObserver !== 'undefined') {
  new MutationObserver(function() { scheduleMonitorTableAutoFit(); }).observe(document.documentElement, { attributes: true, attributeFilter: ['data-font-size'] });
}

var TREND_PALETTE = ['#4fc3f7', '#10a37f', '#d97706', '#4285f4', '#a855f7', '#ff6a00', '#ec4899', '#14b8a6', '#f59e0b', '#84cc16', '#7c3aed', '#06b6d4', '#f97316', '#ef4444'];

function getModelColor(provider, model) {
  var key = provider + '/' + model;
  if (modelColorMap[key]) return modelColorMap[key];
  var hash = 0;
  for (var i = 0; i < key.length; i++) {
    hash = ((hash << 5) - hash + key.charCodeAt(i)) | 0;
  }
  var color = TREND_PALETTE[Math.abs(hash) % TREND_PALETTE.length];
  modelColorMap[key] = color;
  return color;
}

function sanitizeId(s) {
  return String(s || '').replace(/[^a-zA-Z0-9_-]/g, '-');
}

function formatCompactTokens(n) {
  var v = Number(n || 0);
  if (v >= 1000000) return (v / 1000000).toFixed(2) + 'M';
  if (v >= 1000) return (v / 1000).toFixed(1) + 'K';
  return String(v);
}

// --- Quota refresh with debounce ---
var _quotaRefreshTimer = null;

var QUOTA_CHEVRON = '<svg class="quota-bar-chevron" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="6 9 12 15 18 9"/></svg>';

// isMultiKeyProvider returns true when the provider has more than one key
// configured. providersCache is populated by renderUsage; when not yet ready
// we default to true so the chevron is not hidden on first paint.
function isMultiKeyProvider(providerName) {
  if (!providersCache) return true;
  for (var i = 0; i < providersCache.length; i++) {
    if (providersCache[i].name === providerName || providersCache[i].Name === providerName) {
      var keys = providersCache[i].keys || providersCache[i].Keys || [];
      if (keys.length) return keys.length > 1;
      // The provider list DTO is secret-minimized (F-04): keys are not
      // embedded, only keyCount/hasKey are carried (see providers API).
      return (providersCache[i].keyCount || 0) > 1;
    }
  }
  return true;
}

function formatAvgSpeed(k) {
  if (k.inFlight && k.inFlight > 0 && k.liveSpeed != null && k.liveSpeed > 0) {
    return '<span class="model-key-metric metric-live">' + k.liveSpeed.toFixed(1) + ' tok/s</span>';
  }
  if (k.avgSpeed != null && k.avgSpeed > 0) {
    return '<span class="model-key-metric">' + k.avgSpeed.toFixed(1) + ' tok/s</span>';
  }
  return '—';
}

function formatAvgLatency(k) {
  if (k.avgTtftMs != null && k.avgTtftMs > 0) return formatLatency(k.avgTtftMs);
  return '—';
}

// findActiveKey resolves the key the rotation strategy would pick next,
// mirroring currentKeyId/inUseKeyID. Returns null when none.
function findActiveKey(data, bar) {
  if (!data || !data.keys) return null;
  for (var i = 0; i < data.keys.length; i++) {
    var k = data.keys[i];
    if (k.isActive && k.status === 'active' && !k.modelLock) {
      if ((data.inUseKeyID && k.keyId === data.inUseKeyID) ||
          (!data.inUseKeyID && data.inUseKeyName && k.keyName === data.inUseKeyName)) {
        return k;
      }
    }
  }
  // fall back to matching bar.currentKeyId / currentKeyName
  if (bar) {
    for (var j = 0; j < data.keys.length; j++) {
      var kk = data.keys[j];
      if ((bar.currentKeyId && kk.keyId === bar.currentKeyId) ||
          (!bar.currentKeyId && bar.currentKeyName && kk.keyName === bar.currentKeyName)) {
        return kk;
      }
    }
  }
  return null;
}

function formatRemaining(ms) {
  if (ms <= 0) return '0s';
  var totalSec = Math.floor(ms / 1000);
  var m = Math.floor(totalSec / 60);
  var s = totalSec % 60;
  if (m > 0) return m + 'm ' + s + 's';
  return s + 's';
}

function formatMinutes(ms) {
  if (ms < 0) ms = 0;
  if (ms < 60000) {
    var sec = Math.floor(ms / 1000);
    if (sec > 59) sec = 59;
    if (sec < 0) sec = 0;
    var s = String(sec);
    while (s.length < 2) s = '0' + s;
    return s;
  }
  var totalMin = Math.floor(ms / 60000);
  if (totalMin > 99) totalMin = 99;
  if (totalMin < 0) totalMin = 0;
  var m = String(totalMin);
  while (m.length < 2) m = '0' + m;
  return m;
}