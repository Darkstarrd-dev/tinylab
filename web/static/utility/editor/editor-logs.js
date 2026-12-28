// editor-logs.js — Log Reader 三栏追踪浏览器（入口位于 Settings → Request Tracing 弹窗）。
//   左栏 = 日期列表，中栏 = 请求索引，右栏 = 请求详情与尝试时间线。
// 使用 apiGet() 拉取后端数据，使用 t() 国际化文案。

'use strict';

// ===================== state =====================

var elLogs = null;              // 容器引用，供挂起/清理使用
var logsDatesAbort = null;      // /traces/dates 独立 AbortController
var logsIndexAbort = null;      // /traces/index 独立 AbortController
var logsReqAbort = null;        // /traces/req/{id} 独立 AbortController
var logsSearchTimer = null;     // 搜索防抖定时器（挂起/清理时清除）
var logsLoadingIndex = false;   // 索引分页并发锁，防重复递增 offset
var logsKeydownHandler = null;  // 键盘上下键切请求监听（挂起/清理时解绑）

var logsDate = null;            // 当前选中日期 (YYYY-MM-DD)
var logsOffset = 0;             // 当前已成功加载的分页偏移
var logsLimit = 200;            // 单页条数
var logsTotal = 0;              // 当前筛选条件下总条数
var logsAllLines = [];          // 当前已加载的索引行（最新在前）
var logsFilterStatus = '';      // 状态筛选 ('', 'success', 'error')
var logsFilterQ = '';           // 搜索关键词
var logsSelectedReq = null;     // 当前选中请求详情数据

// ===================== helpers =====================

function logsEscapeHtml(s) {
  return window.escapeHtml(s);
}

function logsFormatTs(ts) {
  if (!ts) return '';
  var d = new Date(ts);
  if (isNaN(d.getTime())) return String(ts);
  var h = String(d.getHours()).padStart(2, '0');
  var m = String(d.getMinutes()).padStart(2, '0');
  var s = String(d.getSeconds()).padStart(2, '0');
  return h + ':' + m + ':' + s;
}

function logsTruncate(s, n) {
  if (!s) return '';
  s = String(s);
  return s.length > n ? s.substring(0, n) + '…' : s;
}

function logsFormatBytes(n) {
  if (!n) return '0 B';
  n = Number(n);
  if (isNaN(n) || n <= 0) return '0 B';
  if (n < 1024) return n + ' B';
  if (n < 1048576) return (n / 1024).toFixed(1) + ' KB';
  return (n / 1048576).toFixed(1) + ' MB';
}

function logsFormatBody(body) {
  if (typeof window !== 'undefined' && typeof window.formatBodyWithEnvelope === 'function') {
    return window.formatBodyWithEnvelope(body);
  }
  if (body == null) return '';
  if (typeof body === 'object') {
    if (body.truncated === true && typeof body.raw === 'string') {
      var total = Number(body.totalBytes) || 0;
      var shown = typeof body.keptBytes === 'number'
        ? body.keptBytes
        : (total > 0 && typeof body.truncatedBytes === 'number' && body.truncatedBytes <= total
            ? (total - body.truncatedBytes)
            : body.raw.length);
      if (!total) total = shown;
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
  // SSE 流：按行拆分并美化每条 data: JSON 载荷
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

function logsFormatHeaders(headers) {
  var lines = [];
  var keys = Object.keys(headers);
  for (var i = 0; i < keys.length; i++) {
    var k = keys[i];
    var vals = headers[k];
    lines.push(k + ': ' + (Array.isArray(vals) ? vals.join(', ') : vals));
  }
  return lines.join('\n');
}

function logsCopyText(text, btn) {
  if (!text) return;
  var done = function() {
    if (!btn) return;
    var orig = btn.textContent;
    btn.textContent = t('logCopied') || 'Copied';
    setTimeout(function() { btn.textContent = orig; }, 1400);
  };
  if (typeof navigator !== 'undefined' && navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
    navigator.clipboard.writeText(text).then(done).catch(function() {});
  }
}

// ===================== abort =====================

function logsAbortDates() {
  if (logsDatesAbort) {
    logsDatesAbort.abort();
    logsDatesAbort = null;
  }
}

function logsAbortIndex() {
  if (logsIndexAbort) {
    logsIndexAbort.abort();
    logsIndexAbort = null;
  }
  logsLoadingIndex = false;
}

function logsAbortReq() {
  if (logsReqAbort) {
    logsReqAbort.abort();
    logsReqAbort = null;
  }
}

function logsAbortAll() {
  logsAbortDates();
  logsAbortIndex();
  logsAbortReq();
}

function logsClearTimersAndListeners() {
  if (logsSearchTimer) {
    clearTimeout(logsSearchTimer);
    logsSearchTimer = null;
  }
  if (logsKeydownHandler) {
    document.removeEventListener('keydown', logsKeydownHandler);
    logsKeydownHandler = null;
  }
}

// ===================== cleanup =====================

window.suspendEditorLogs = function() {
  logsClearTimersAndListeners();
  logsAbortAll();
  if (elLogs) elLogs.innerHTML = '';
  elLogs = null;
};

window.cleanupEditorLogs = function() {
  logsClearTimersAndListeners();
  logsAbortAll();
  if (elLogs) elLogs.innerHTML = '';
  elLogs = null;
  logsDate = null;
  logsOffset = 0;
  logsTotal = 0;
  logsAllLines = [];
  logsFilterStatus = '';
  logsFilterQ = '';
  logsSelectedReq = null;
};

// ===================== render: log reader =====================

window.renderLogReader = function(container) {
  logsClearTimersAndListeners();
  logsAbortAll();
  elLogs = container;
  container.innerHTML = '';
  container.style.height = '100%';
  container.style.overflow = 'hidden';

  var layout = document.createElement('div');
  layout.className = 'log-reader-layout';
  layout.id = 'log-reader-layout';
  container.appendChild(layout);

  // Left pane: date list
  var leftPane = document.createElement('div');
  leftPane.className = 'log-reader-left';
  layout.appendChild(leftPane);

  var leftHeader = document.createElement('div');
  leftHeader.className = 'log-reader-pane-header';
  var leftTitle = document.createElement('span');
  leftTitle.textContent = t('logDates');
  var datesRefreshBtn = document.createElement('button');
  datesRefreshBtn.type = 'button';
  datesRefreshBtn.className = 'log-pane-refresh-btn';
  datesRefreshBtn.id = 'log-refresh-dates';
  datesRefreshBtn.textContent = t('logRefresh') || 'Refresh';
  leftHeader.appendChild(leftTitle);
  leftHeader.appendChild(datesRefreshBtn);
  leftPane.appendChild(leftHeader);

  var leftList = document.createElement('div');
  leftList.className = 'log-reader-list';
  leftList.id = 'log-dates-list';
  leftPane.appendChild(leftList);

  // Middle pane: request list
  var midPane = document.createElement('div');
  midPane.className = 'log-reader-middle';
  layout.appendChild(midPane);

  var midHeader = document.createElement('div');
  midHeader.className = 'log-reader-pane-header';
  var midTitle = document.createElement('span');
  midTitle.textContent = t('logRequests');
  var reqsRefreshBtn = document.createElement('button');
  reqsRefreshBtn.type = 'button';
  reqsRefreshBtn.className = 'log-pane-refresh-btn';
  reqsRefreshBtn.id = 'log-refresh-requests';
  reqsRefreshBtn.textContent = t('logRefresh') || 'Refresh';
  midHeader.appendChild(midTitle);
  midHeader.appendChild(reqsRefreshBtn);
  midPane.appendChild(midHeader);

  // Filter bar
  var filterBar = document.createElement('div');
  filterBar.className = 'log-reader-filter';

  var statusOpts = [
    { value: '', label: t('logAll') },
    { value: 'success', label: t('logSuccess') },
    { value: 'error', label: t('logError') }
  ];
  var statusSelect = null;
  if (typeof window.renderCustomSelectHtml === 'function') {
    var selectHolder = document.createElement('div');
    selectHolder.innerHTML = window.renderCustomSelectHtml(
      'log-filter-status-wrap',
      'log-filter-status',
      statusOpts,
      logsFilterStatus,
      '',
      'width:92px;flex-shrink:0'
    );
    var wrapEl = selectHolder.firstElementChild;
    if (wrapEl) {
      wrapEl.classList.add('custom-select-compact');
      filterBar.appendChild(wrapEl);
      statusSelect = wrapEl.querySelector('#log-filter-status');
    }
  }
  if (!statusSelect) {
    // 兜底分支（仅极简测试环境未加载 app.js 时生效）
    statusSelect = document.createElement('select');
    statusSelect.className = 'log-filter-select';
    statusSelect.id = 'log-filter-status';
    for (var si = 0; si < statusOpts.length; si++) {
      var sOpt = document.createElement('option');
      sOpt.value = statusOpts[si].value;
      sOpt.textContent = statusOpts[si].label;
      statusSelect.appendChild(sOpt);
    }
    filterBar.appendChild(statusSelect);
  }

  var searchInput = document.createElement('input');
  searchInput.type = 'text';
  searchInput.className = 'log-filter-search';
  searchInput.id = 'log-filter-q';
  searchInput.placeholder = t('logSearchPlaceholder');
  searchInput.setAttribute('aria-label', t('logSearchLabel'));
  filterBar.appendChild(searchInput);

  midPane.appendChild(filterBar);

  // Request list container
  var midList = document.createElement('div');
  midList.className = 'log-reader-list';
  midList.id = 'log-requests-list';
  midPane.appendChild(midList);

  // Load more button
  var loadMoreBtn = document.createElement('button');
  loadMoreBtn.type = 'button';
  loadMoreBtn.className = 'log-load-more';
  loadMoreBtn.id = 'log-load-more';
  loadMoreBtn.textContent = t('logLoadMore');
  loadMoreBtn.style.display = 'none';
  midPane.appendChild(loadMoreBtn);

  // Right pane: detail
  var rightPane = document.createElement('div');
  rightPane.className = 'log-reader-right';
  layout.appendChild(rightPane);

  var rightHeader = document.createElement('div');
  rightHeader.className = 'log-reader-pane-header';
  rightHeader.textContent = t('logDetail');
  rightPane.appendChild(rightHeader);

  var rightContent = document.createElement('div');
  rightContent.className = 'log-reader-detail';
  rightContent.id = 'log-detail';
  rightPane.appendChild(rightContent);

  logsLoadDates(leftList, function(dates) {
    logsRestoreView(leftList, midList, loadMoreBtn, statusSelect, searchInput, dates);
  });

  // ===================== refresh buttons =====================
  datesRefreshBtn.addEventListener('click', function() {
    logsLoadDates(leftList, function(dates) {
      logsRestoreView(leftList, midList, loadMoreBtn, statusSelect, searchInput, dates, true);
    });
  });

  reqsRefreshBtn.addEventListener('click', function() {
    if (!logsDate) {
      logsLoadDates(leftList, function(dates) {
        logsRestoreView(leftList, midList, loadMoreBtn, statusSelect, searchInput, dates, true);
      });
      return;
    }
    logsOffset = 0;
    logsAllLines = [];
    logsLoadIndex(midList, loadMoreBtn, 0);
  });

  // ===================== filter events =====================
  statusSelect.addEventListener('change', function() {
    logsFilterStatus = this.value;
    logsOffset = 0;
    logsAllLines = [];
    logsLoadIndex(midList, loadMoreBtn, 0);
  });

  searchInput.addEventListener('input', function() {
    clearTimeout(logsSearchTimer);
    logsSearchTimer = setTimeout(function() {
      logsSearchTimer = null;
      logsFilterQ = searchInput.value.trim();
      logsOffset = 0;
      logsAllLines = [];
      logsLoadIndex(midList, loadMoreBtn, 0);
    }, 300);
  });

  // ===================== load more =====================
  loadMoreBtn.addEventListener('click', function() {
    if (logsLoadingIndex || logsAllLines.length >= logsTotal) return;
    logsLoadIndex(midList, loadMoreBtn, logsOffset + logsLimit);
  });

  // ===================== scroll near bottom for load more =====================
  midList.addEventListener('scroll', function() {
    if (logsLoadingIndex || logsAllLines.length >= logsTotal) return;
    if (midList.scrollTop + midList.clientHeight >= midList.scrollHeight - 200) {
      logsLoadIndex(midList, loadMoreBtn, logsOffset + logsLimit);
    }
  });

  // ===================== keyboard ↑/↓ navigation =====================
  logsKeydownHandler = function(e) {
    if (e.key !== 'ArrowUp' && e.key !== 'ArrowDown') return;
    if (!elLogs || !logsAllLines.length) return;
    var active = document.activeElement;
    if (active) {
      var tag = active.tagName;
      if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || active.isContentEditable) return;
    }
    var curId = logsSelectedReq && logsSelectedReq.reqID;
    var curIdx = -1;
    if (curId) {
      for (var i = 0; i < logsAllLines.length; i++) {
        if (logsAllLines[i].reqID === curId) { curIdx = i; break; }
      }
    }
    var nextIdx = curIdx === -1
      ? (e.key === 'ArrowDown' ? 0 : logsAllLines.length - 1)
      : curIdx + (e.key === 'ArrowDown' ? 1 : -1);
    if (nextIdx < 0 || nextIdx >= logsAllLines.length) return;
    e.preventDefault();
    var targetReq = logsAllLines[nextIdx];
    logsSelectRequest(targetReq.reqID, midList);
    var rows = midList.querySelectorAll('.log-index-row');
    if (rows[nextIdx] && typeof rows[nextIdx].scrollIntoView === 'function') {
      rows[nextIdx].scrollIntoView({ block: 'nearest' });
    }
  };
  document.addEventListener('keydown', logsKeydownHandler);
};

// ===================== load dates =====================
function logsLoadDates(listEl, onLoaded) {
  logsAbortDates();
  var controller = new AbortController();
  logsDatesAbort = controller;
  listEl.innerHTML = '<div class="log-loading">' + t('logLoading') + '</div>';

  apiGet('/traces/dates', controller.signal).then(function(data) {
    if (logsDatesAbort !== controller) return;
    logsDatesAbort = null;
    if (!data || data.error) {
      listEl.innerHTML = emptyState(t('logDatesError'));
      return;
    }
    var dates = data.dates || [];
    if (dates.length === 0) {
      // 清空 Trace 或目录为空时，彻底清除残留状态与中/右栏 DOM
      logsDate = null;
      logsAllLines = [];
      logsTotal = 0;
      logsOffset = 0;
      logsSelectedReq = null;
      listEl.innerHTML = emptyState(t('logNoDates'));
      var midList = document.getElementById('log-requests-list');
      var loadMoreBtn = document.getElementById('log-load-more');
      var detail = document.getElementById('log-detail');
      if (midList) midList.innerHTML = '';
      if (loadMoreBtn) loadMoreBtn.style.display = 'none';
      if (detail) detail.innerHTML = '';
      return;
    }
    listEl.innerHTML = '';
    for (var i = 0; i < dates.length; i++) {
      (function(d) {
        var item = document.createElement('div');
        item.className = 'log-date-item';
        item.dataset.date = d.date;
        var sizeText = logsFormatBytes(d.sizeBytes);
        item.title = d.date + ' (' + d.count + ', ' + sizeText + ')';

        var dateSpan = document.createElement('span');
        dateSpan.className = 'log-date-label';
        dateSpan.textContent = d.date;

        var metaSpan = document.createElement('span');
        metaSpan.className = 'log-date-meta';
        if (d.sizeBytes) {
          var sizeSpan = document.createElement('span');
          sizeSpan.className = 'log-date-size muted';
          sizeSpan.textContent = sizeText;
          metaSpan.appendChild(sizeSpan);
        }
        var countSpan = document.createElement('span');
        countSpan.className = 'log-date-count muted';
        countSpan.textContent = '\u00B7 ' + d.count;
        metaSpan.appendChild(countSpan);

        item.appendChild(dateSpan);
        item.appendChild(metaSpan);
        item.addEventListener('click', function() {
          logsSelectDate(d.date, listEl);
        });
        listEl.appendChild(item);
      })(dates[i]);
    }
    if (typeof onLoaded === 'function') onLoaded(dates);
  }).catch(function(err) {
    if (logsDatesAbort === controller) logsDatesAbort = null;
    if (err && err.name === 'AbortError') return;
    listEl.innerHTML = emptyState(t('logDatesError'));
  });
}

function logsRestoreView(leftList, midList, loadMoreBtn, statusSelect, searchInput, dates, forceRefresh) {
  if (statusSelect) {
    statusSelect.value = logsFilterStatus;
    if (typeof window.syncCustomSelect === 'function') window.syncCustomSelect(statusSelect);
  }
  if (searchInput) searchInput.value = logsFilterQ;

  var dateList = Array.isArray(dates) ? dates : [];
  var dateExists = false;
  if (logsDate) {
    for (var i = 0; i < dateList.length; i++) {
      if (dateList[i].date === logsDate) { dateExists = true; break; }
    }
  }

  // 首次进入或旧选中日期已被清理时，自动选中最新日期
  if (!logsDate || !dateExists) {
    if (dateList.length === 0) return;
    logsDate = dateList[0].date;
    logsOffset = 0;
    logsAllLines = [];
    logsTotal = 0;
    logsSelectedReq = null;
    var detailEl = document.getElementById('log-detail');
    if (detailEl) detailEl.innerHTML = '';
    var items = leftList.querySelectorAll('.log-date-item');
    for (var di0 = 0; di0 < items.length; di0++) {
      items[di0].classList.toggle('log-date-selected', items[di0].dataset.date === logsDate);
    }
    logsLoadIndex(midList, loadMoreBtn, 0);
    return;
  }

  var dateItems = leftList.querySelectorAll('.log-date-item');
  for (var di = 0; di < dateItems.length; di++) {
    dateItems[di].classList.toggle('log-date-selected', dateItems[di].dataset.date === logsDate);
  }

  var selectedID = logsSelectedReq && logsSelectedReq.reqID;
  // 先用缓存立即回显避免白屏，同时切回视图或显式刷新时静默重新拉取最新索引（保留选中高亮）
  if (midList && logsAllLines.length > 0 && !forceRefresh) {
    midList.innerHTML = '';
    for (var li = 0; li < logsAllLines.length; li++) {
      logsRenderIndexRow(midList, logsAllLines[li], selectedID);
    }
    if (loadMoreBtn) loadMoreBtn.style.display = (logsAllLines.length < logsTotal) ? '' : 'none';
    if (selectedID) {
      var selectedIndex = null;
      for (var si = 0; si < logsAllLines.length; si++) {
        if (logsAllLines[si].reqID === selectedID) { selectedIndex = logsAllLines[si]; break; }
      }
      var detail = document.getElementById('log-detail');
      if (detail) logsRenderDetail(detail, logsSelectedReq, selectedIndex);
    }
  }
  logsLoadIndex(midList, loadMoreBtn, 0, { silent: !forceRefresh && logsAllLines.length > 0 });
}

// ===================== select date =====================

function logsSelectDate(date, listEl) {
  // 切换日期前取消尚未触发的搜索防抖定时器，防止 300ms 后旧查询打断新日期加载
  if (logsSearchTimer) {
    clearTimeout(logsSearchTimer);
    logsSearchTimer = null;
  }
  logsDate = date;
  logsOffset = 0;
  logsAllLines = [];
  logsTotal = 0;
  logsSelectedReq = null;
  logsFilterStatus = '';
  logsFilterQ = '';
  logsAbortReq();

  // Highlight selected date
  var items = listEl.querySelectorAll('.log-date-item');
  for (var i = 0; i < items.length; i++) {
    items[i].classList.toggle('log-date-selected', items[i].dataset.date === date);
  }

  // Reset filter controls
  var statusSelect = document.getElementById('log-filter-status');
  var searchInput = document.getElementById('log-filter-q');
  if (statusSelect) {
    statusSelect.value = '';
    if (typeof window.syncCustomSelect === 'function') window.syncCustomSelect(statusSelect);
  }
  if (searchInput) searchInput.value = '';

  // Load index
  var midList = document.getElementById('log-requests-list');
  var loadMoreBtn = document.getElementById('log-load-more');
  if (midList) midList.innerHTML = '';
  if (loadMoreBtn) loadMoreBtn.style.display = 'none';
  logsLoadIndex(midList, loadMoreBtn, 0);

  // Clear detail
  var detail = document.getElementById('log-detail');
  if (detail) detail.innerHTML = '';
}

// ===================== load index =====================

function logsLoadIndex(listEl, loadMoreBtn, targetOffset, opts) {
  if (!logsDate) return;
  var reqOffset = typeof targetOffset === 'number' ? targetOffset : logsOffset;
  var silent = !!(opts && opts.silent);
  logsAbortIndex();
  var controller = new AbortController();
  logsIndexAbort = controller;
  logsLoadingIndex = true;

  var params = new URLSearchParams();
  params.set('date', logsDate);
  params.set('limit', String(logsLimit));
  params.set('offset', String(reqOffset));
  if (logsFilterStatus) params.set('status', logsFilterStatus);
  if (logsFilterQ) params.set('q', logsFilterQ);

  if (reqOffset === 0) {
    if (!silent) {
      if (listEl) listEl.innerHTML = '<div class="log-loading">' + t('logLoading') + '</div>';
      if (loadMoreBtn) loadMoreBtn.style.display = 'none';
    }
  } else if (loadMoreBtn) {
    loadMoreBtn.disabled = true;
    loadMoreBtn.textContent = t('logLoading');
    loadMoreBtn.style.display = '';
  }

  apiGet('/traces/index?' + params.toString(), controller.signal).then(function(data) {
    if (logsIndexAbort !== controller) return;
    logsIndexAbort = null;
    logsLoadingIndex = false;
    if (loadMoreBtn) {
      loadMoreBtn.disabled = false;
      loadMoreBtn.textContent = t('logLoadMore');
    }
    if (!data || data.error) {
      if (reqOffset === 0 && listEl) listEl.innerHTML = emptyState(t('logIndexError'));
      return;
    }
    var lines = data.lines || [];
    logsTotal = data.total || 0;
    // 只有成功收到响应后才推进 logsOffset，失败/中止不污染偏移量
    logsOffset = reqOffset;

    var selectedID = logsSelectedReq && logsSelectedReq.reqID;
    if (reqOffset === 0) {
      logsAllLines = lines;
      var selectedStillPresent = false;
      if (selectedID) {
        for (var si = 0; si < logsAllLines.length; si++) {
          if (logsAllLines[si].reqID === selectedID) { selectedStillPresent = true; break; }
        }
        if (!selectedStillPresent) {
          // 刷新后原选中请求已不存在（如被清空或驱逐），同步清除过期详情
          logsSelectedReq = null;
          selectedID = null;
          var staleDetail = document.getElementById('log-detail');
          if (staleDetail) staleDetail.innerHTML = '';
        }
      }
      if (listEl) {
        listEl.innerHTML = '';
        if (logsAllLines.length === 0) {
          listEl.innerHTML = emptyState(t('logNoRequests'));
        } else {
          for (var i = 0; i < logsAllLines.length; i++) {
            logsRenderIndexRow(listEl, logsAllLines[i], selectedID);
          }
        }
      }
    } else {
      // 分页增量追加：禁止清空 listEl.innerHTML，保持滚动位置稳定
      logsAllLines = logsAllLines.concat(lines);
      if (listEl) {
        for (var j = 0; j < lines.length; j++) {
          logsRenderIndexRow(listEl, lines[j], selectedID);
        }
      }
    }

    if (loadMoreBtn) {
      loadMoreBtn.style.display = (logsAllLines.length < logsTotal) ? '' : 'none';
    }
  }).catch(function(err) {
    if (logsIndexAbort === controller) {
      logsIndexAbort = null;
      logsLoadingIndex = false;
      if (loadMoreBtn) {
        loadMoreBtn.disabled = false;
        loadMoreBtn.textContent = t('logLoadMore');
      }
    }
    if (err && err.name === 'AbortError') return;
    if (reqOffset === 0 && listEl) listEl.innerHTML = emptyState(t('logIndexError'));
  });
}

// ===================== render index row =====================

function logsRenderIndexRow(container, line, selectedID) {
  var row = document.createElement('div');
  row.className = 'log-index-row' + (selectedID && line.reqID === selectedID ? ' log-row-selected' : '');
  row.dataset.reqId = line.reqID;

  // Timestamp
  var tsSpan = document.createElement('span');
  tsSpan.className = 'log-ts';
  tsSpan.textContent = logsFormatTs(line.ts);
  row.appendChild(tsSpan);

  // Status badge
  var isSuccess = line.status === 'success';
  var badge = document.createElement('span');
  badge.className = 'badge ' + (isSuccess ? 'badge-active' : 'badge-locked');
  badge.textContent = isSuccess ? t('logSuccess') : t('logError');
  row.appendChild(badge);

  // HTTP status code
  if (line.httpStatus) {
    var httpSpan = document.createElement('span');
    httpSpan.className = 'log-http-status' + (line.httpStatus >= 400 ? ' log-http-err' : '');
    httpSpan.textContent = String(line.httpStatus);
    row.appendChild(httpSpan);
  }

  // Model
  var modelSpan = document.createElement('span');
  modelSpan.className = 'log-model';
  modelSpan.textContent = line.model || '\u2014';
  row.appendChild(modelSpan);

  // Provider
  var provSpan = document.createElement('span');
  provSpan.className = 'log-provider muted';
  provSpan.textContent = line.provider || '';
  row.appendChild(provSpan);

  // Latency
  var latSpan = document.createElement('span');
  latSpan.className = 'log-latency';
  latSpan.textContent = (line.latencyMs != null ? line.latencyMs + 'ms' : '');
  row.appendChild(latSpan);

  // Attempts
  if (line.attempts && line.attempts > 1) {
    var attSpan = document.createElement('span');
    attSpan.className = 'log-attempts';
    attSpan.textContent = '\u00D7' + line.attempts;
    row.appendChild(attSpan);
  }

  // Provenance (small/muted)
  if (line.provenance) {
    var prov2 = document.createElement('span');
    prov2.className = 'log-provenance muted';
    prov2.textContent = line.provenance;
    row.appendChild(prov2);
  }

  // Error snippet (if error status)
  if (line.status === 'error' && line.error) {
    var errSpan = document.createElement('span');
    errSpan.className = 'log-error-snippet muted';
    errSpan.textContent = logsTruncate(line.error, 80);
    errSpan.title = line.error;
    row.appendChild(errSpan);
  }

  row.addEventListener('click', function() {
    logsSelectRequest(line.reqID, container);
  });

  container.appendChild(row);
}

// ===================== select request =====================

function logsSelectRequest(reqID, listEl) {
  logsSelectedReq = null;
  var detail = document.getElementById('log-detail');
  if (detail) detail.innerHTML = '<div class="log-loading">' + t('logLoading') + '</div>';
  // Highlight selected row
  if (listEl) {
    var rows = listEl.querySelectorAll('.log-index-row');
    for (var i = 0; i < rows.length; i++) {
      rows[i].classList.toggle('log-row-selected', rows[i].dataset.reqId === reqID);
    }
  }
  // logsAllLines is newest-first; the first match for reqID is the latest attempt.
  var indexLine = null;
  for (var j = 0; j < logsAllLines.length; j++) {
    if (logsAllLines[j].reqID === reqID) { indexLine = logsAllLines[j]; break; }
  }
  // 使用独立的 logsReqAbort，不打断正在进行的 dates 或 index 分页请求
  logsAbortReq();
  var controller = new AbortController();
  logsReqAbort = controller;
  apiGet('/traces/req/' + encodeURIComponent(reqID), controller.signal).then(function(data) {
    if (logsReqAbort !== controller) return;
    logsReqAbort = null;
    if (!data || data.error) {
      if (detail) detail.innerHTML = emptyState(t('logReqNotFound'));
      return;
    }
    logsSelectedReq = data;
    logsRenderDetail(detail, data, indexLine);
  }).catch(function(err) {
    if (logsReqAbort === controller) logsReqAbort = null;
    if (err && err.name === 'AbortError') return;
    if (detail) detail.innerHTML = emptyState(t('logReqNotFound'));
  });
}

// ===================== render detail =====================

function logsRenderDetail(container, data, indexLine) {
  container.innerHTML = '';

  if (data.truncated === true) {
    var truncBanner = document.createElement('div');
    truncBanner.className = 'log-trunc-warning';
    truncBanner.textContent = t('logTruncatedWarning') || 'Detail output was truncated due to size or line limits.';
    container.appendChild(truncBanner);
  }

  // Header summary comes from the index line (session/status/latency/attempts
  // live only in the index file, not in the per-request detail file).
  var ix = indexLine || {};

  var header = document.createElement('div');
  header.className = 'log-detail-header';

  var reqIDTitle = document.createElement('h3');
  reqIDTitle.textContent = data.reqID || ix.reqID || '';
  header.appendChild(reqIDTitle);

  var infoGrid = document.createElement('div');
  infoGrid.className = 'log-detail-grid';

  var reasoningVal = '\u2014';
  if (ix.reasoningTokens === -1) {
    reasoningVal = 'enc';
  } else if (ix.reasoningTokens != null && ix.reasoningTokens !== 0) {
    reasoningVal = String(ix.reasoningTokens);
  }

  var fields = [
    { label: t('logSession'), value: ix.session || '\u2014' },
    { label: t('logProvenance'), value: ix.provenance || '\u2014' },
    { label: t('logSource'), value: ix.source || '\u2014' },
    { label: t('logModel'), value: ix.model || '\u2014' },
    { label: t('logOriginalModel'), value: ix.originalModel || '\u2014' },
    { label: t('logProvider'), value: ix.provider || '\u2014' },
    { label: t('logUpstreamURL'), value: ix.upstreamURLBase || '\u2014' },
    { label: t('logFinalKey'), value: ix.finalKey || '\u2014' },
    { label: t('logFinalKeyName'), value: ix.finalKeyName || '\u2014' },
    { label: t('logStatus'), value: ix.status || '\u2014' },
    { label: t('logHTTPStatus'), value: (ix.httpStatus != null ? ix.httpStatus : '\u2014') },
    { label: t('logLatency'), value: (ix.latencyMs != null ? ix.latencyMs + 'ms' : '\u2014') },
    { label: t('logTTFT'), value: (ix.ttftMs != null ? ix.ttftMs + 'ms' : '\u2014') },
    { label: t('logAttempts'), value: (ix.attempts != null ? ix.attempts : '\u2014') },
    { label: t('logInputTokens'), value: (ix.inputTokens != null ? ix.inputTokens : '\u2014') },
    { label: t('logOutputTokens'), value: (ix.outputTokens != null ? ix.outputTokens : '\u2014') },
    { label: t('logReasoningTokens') || 'Reasoning tokens', value: reasoningVal },
    { label: t('logContentTokens') || 'Content tokens', value: (ix.contentTokens != null && ix.contentTokens !== 0 ? ix.contentTokens : '\u2014') },
    { label: t('logDecision'), value: ix.decision || '\u2014' }
  ];

  for (var i = 0; i < fields.length; i++) {
    var item = document.createElement('div');
    item.className = 'log-detail-field';
    var label = document.createElement('span');
    label.className = 'log-detail-label muted';
    label.textContent = fields[i].label + ':';
    var value = document.createElement('span');
    value.className = 'log-detail-value';
    value.textContent = fields[i].value;
    item.appendChild(label);
    item.appendChild(value);
    infoGrid.appendChild(item);
  }

  header.appendChild(infoGrid);
  container.appendChild(header);

  // Request line: reqHeaders + reqBody live in the per-request detail file's
  // "request" line, not at the top level of the API response.
  var lines = data.lines || [];
  var reqLine = null;
  for (var ri = 0; ri < lines.length; ri++) {
    if (lines[ri].type === 'request') { reqLine = lines[ri]; break; }
  }

  var reqSection = document.createElement('div');
  reqSection.className = 'log-detail-section';

  var reqDetails = document.createElement('details');
  reqDetails.className = 'attempt-details';
  reqDetails.open = true;

  var reqSummary = document.createElement('summary');
  reqSummary.className = 'log-summary-row';
  var reqSummaryLabel = document.createElement('span');
  reqSummaryLabel.textContent = t('logRequest');
  reqSummary.appendChild(reqSummaryLabel);

  var reqCopyParts = [];
  var reqHdrText = '';
  var reqBodyText = '';
  if (reqLine) {
    if (reqLine.reqHeaders && Object.keys(reqLine.reqHeaders).length > 0) {
      reqHdrText = logsFormatHeaders(reqLine.reqHeaders);
      reqCopyParts.push(reqHdrText);
    }
    if (reqLine.reqBody != null) {
      reqBodyText = logsFormatBody(reqLine.reqBody);
      reqCopyParts.push(reqBodyText);
    }
  }
  if (reqCopyParts.length > 0) {
    var reqCopyBtn = document.createElement('button');
    reqCopyBtn.type = 'button';
    reqCopyBtn.className = 'log-copy-btn';
    reqCopyBtn.textContent = t('logCopy') || 'Copy';
    reqCopyBtn.addEventListener('click', function(ev) {
      ev.preventDefault();
      ev.stopPropagation();
      logsCopyText(reqCopyParts.join('\n\n'), reqCopyBtn);
    });
    reqSummary.appendChild(reqCopyBtn);
  }
  reqDetails.appendChild(reqSummary);

  if (reqLine) {
    if (reqHdrText) {
      var headersPre = document.createElement('pre');
      headersPre.className = 'code';
      headersPre.textContent = reqHdrText;
      reqDetails.appendChild(headersPre);
    }
    if (reqLine.reqBody != null) {
      var bodyPre = document.createElement('pre');
      bodyPre.className = 'code';
      bodyPre.textContent = reqBodyText;
      reqDetails.appendChild(bodyPre);
    }
  } else {
    var emptyReq = document.createElement('div');
    emptyReq.className = 'muted';
    emptyReq.style.fontSize = 'var(--font-badge)';
    emptyReq.textContent = t('logReqNotFound') || '(no request data)';
    reqDetails.appendChild(emptyReq);
  }

  reqSection.appendChild(reqDetails);
  container.appendChild(reqSection);

  // Attempts timeline
  for (var ai = 0; ai < lines.length; ai++) {
    var attempt = lines[ai];
    if (attempt.type !== 'attempt') continue;
    logsRenderAttemptCard(container, attempt);
  }
}

// ===================== render attempt card =====================

function logsRenderAttemptCard(container, attempt) {
  var isErr = attempt.status === 'error' || !!attempt.error || !attempt.respStatus || attempt.respStatus >= 400;
  var card = document.createElement('div');
  card.className = 'attempt-card ' + (isErr ? 'attempt-error' : 'attempt-success');

  // Badge + status
  var cardHeader = document.createElement('div');
  cardHeader.className = 'attempt-card-header';

  var badge = document.createElement('span');
  badge.className = 'badge';
  badge.textContent = t('logAttempt') + ' ' + (attempt.n != null ? attempt.n : '?');
  cardHeader.appendChild(badge);

  var statusBadge = document.createElement('span');
  statusBadge.className = 'badge ' + (isErr ? 'badge-locked' : 'badge-active');
  var statusLabel = '';
  if (attempt.respStatus) {
    statusLabel = String(attempt.respStatus) + (attempt.error ? ' \u2014 ' + t('logError') : '');
  } else if (attempt.error) {
    statusLabel = t('logError');
  } else {
    statusLabel = attempt.status || t('logError');
  }
  statusBadge.textContent = statusLabel;
  cardHeader.appendChild(statusBadge);

  // Decision (prominent)
  if (attempt.decision) {
    var decisionSpan = document.createElement('span');
    decisionSpan.className = 'attempt-decision';
    decisionSpan.textContent = t('logDecision') + ': ' + attempt.decision;
    cardHeader.appendChild(decisionSpan);
  }

  card.appendChild(cardHeader);

  // Key / keyName / upstreamURL / latency / ttft — 纯 DOM 节点构造
  var keyInfo = document.createElement('div');
  keyInfo.className = 'attempt-meta';
  var addMetaSegment = function(lbl, val, isFirst) {
    if (!isFirst) {
      var sep = document.createElement('span');
      sep.className = 'muted';
      sep.textContent = ' | ';
      keyInfo.appendChild(sep);
    }
    var lSpan = document.createElement('span');
    lSpan.className = 'muted';
    lSpan.textContent = lbl + ': ';
    keyInfo.appendChild(lSpan);
    keyInfo.appendChild(document.createTextNode(String(val)));
  };
  addMetaSegment(t('logFinalKey'), attempt.key || '\u2014', true);
  if (attempt.keyName) addMetaSegment(t('logFinalKeyName'), attempt.keyName, false);
  if (attempt.upstreamURL) addMetaSegment(t('logUpstreamURL'), attempt.upstreamURL, false);
  if (attempt.latencyMs != null) addMetaSegment(t('logLatency'), attempt.latencyMs + 'ms', false);
  if (attempt.ttftMs != null) addMetaSegment(t('logTTFT'), attempt.ttftMs + 'ms', false);
  card.appendChild(keyInfo);

  // Error (if any)
  if (attempt.error) {
    var errDiv = document.createElement('div');
    errDiv.className = 'attempt-error-msg';
    errDiv.textContent = attempt.error;
    card.appendChild(errDiv);
  }

  // collapsible respHeaders + respBody
  var details = document.createElement('details');
  details.className = 'attempt-details';

  var summary = document.createElement('summary');
  summary.className = 'log-summary-row';
  var summaryText = document.createElement('span');
  summaryText.textContent = t('logResponseDetails');
  summary.appendChild(summaryText);

  var respCopyParts = [];
  var respHdrText = '';
  var respBodyText = '';
  if (attempt.respHeaders && Object.keys(attempt.respHeaders).length > 0) {
    respHdrText = logsFormatHeaders(attempt.respHeaders);
    respCopyParts.push(respHdrText);
  }
  if (attempt.respBody != null) {
    respBodyText = logsFormatBody(attempt.respBody);
    respCopyParts.push(respBodyText);
  }
  if (respCopyParts.length > 0) {
    var respCopyBtn = document.createElement('button');
    respCopyBtn.type = 'button';
    respCopyBtn.className = 'log-copy-btn';
    respCopyBtn.textContent = t('logCopy') || 'Copy';
    respCopyBtn.addEventListener('click', function(ev) {
      ev.preventDefault();
      ev.stopPropagation();
      logsCopyText(respCopyParts.join('\n\n'), respCopyBtn);
    });
    summary.appendChild(respCopyBtn);
  }
  details.appendChild(summary);

  // respHeaders
  if (respHdrText) {
    var respHeadersPre = document.createElement('pre');
    respHeadersPre.className = 'code';
    respHeadersPre.textContent = respHdrText;
    details.appendChild(respHeadersPre);
  }

  // respBody
  if (attempt.respBody != null) {
    var respBodyPre = document.createElement('pre');
    respBodyPre.className = 'code';
    respBodyPre.textContent = respBodyText;
    details.appendChild(respBodyPre);
  }

  card.appendChild(details);
  container.appendChild(card);
}
