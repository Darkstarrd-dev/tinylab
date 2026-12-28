// monitor-trace-audit.test.js — Regression tests for:
//  1. Request Tracing Redact Sensitive toggle (settings_trace.js + i18n.js)
//  2. Truncation envelope SSE formatting (info_common.js + monitor_state.js + editor-logs.js)
//  3. Monitor/Playground Request Info 404 fallback & multi-attempt trace rendering
//  4. Log Reader newest-attempt index lookup (editor-logs.js)
//  5. Playground decoupled entry sync (pg-ui-reqleft.js)

'use strict';

const fs = require('fs');
const path = require('path');
const vm = require('vm');
const assert = require('assert');

const ROOT = path.resolve(__dirname, '..');
function read(rel) {
  return fs.readFileSync(path.join(ROOT, rel), 'utf8');
}

function makeFakeElement(id) {
  const attrs = {};
  const classes = new Set();
  return {
    id: id || '',
    value: '',
    checked: false,
    innerHTML: '',
    textContent: '',
    outerHTML: '',
    style: {},
    dataset: {},
    children: [],
    classList: {
      add: (...c) => c.forEach(x => classes.add(x)),
      remove: (...c) => c.forEach(x => classes.delete(x)),
      contains: (c) => classes.has(c),
      toggle: (c, f) => {
        if (f === undefined) { if (classes.has(c)) classes.delete(c); else classes.add(c); }
        else if (f) classes.add(c); else classes.delete(c);
      },
    },
    setAttribute: (k, v) => { attrs[k] = String(v); },
    getAttribute: (k) => attrs[k] || null,
    removeAttribute: (k) => { delete attrs[k]; },
    focus: () => {},
    querySelector: () => null,
    querySelectorAll: () => [],
    addEventListener: () => {},
    appendChild: () => {},
    remove: () => {},
  };
}

let passed = 0;
async function test(name, fn) {
  await fn();
  console.log('  ok ', name);
  passed++;
}

async function run() {
  console.log('monitor-trace-audit frontend regression suite:');

  // 1. i18n keys present in both en and cn
  let currentLang = 'en';
  const i18nCtx = {
    document: { documentElement: { getAttribute: () => currentLang } },
    window: {},
    localStorage: { getItem: () => null, setItem: () => {} },
  };
  i18nCtx.window = i18nCtx;
  vm.createContext(i18nCtx);
  vm.runInContext(read('web/static/i18n.js'), i18nCtx);

  await test('i18n defines traceRedactSensitive* and info* keys in en and cn', () => {
    const keys = [
      'traceRedactSensitive',
      'traceRedactSensitiveDesc',
      'traceRedactSensitiveWarn',
      'infoAttempts',
      'infoAttempt',
      'infoReasoningTokens',
      'infoContentTokens',
      'infoTruncatedNotice',
    ];
    for (const lang of ['en', 'cn']) {
      currentLang = lang;
      for (const k of keys) {
        const val = i18nCtx.t(k);
        assert.ok(val && val !== k, `missing ${lang}.${k} (got ${val})`);
      }
    }
  });

  // 2. settings_trace.js redactSensitive toggle, resetDefaults, and saveTraceModal
  await test('settings_trace.js renders redactSensitive toggle, resets to true, and PATCHes value', async () => {
    const els = {
      'trace-modal-retain': makeFakeElement('trace-modal-retain'),
      'trace-modal-maxdisk': makeFakeElement('trace-modal-maxdisk'),
      'trace-modal-redact': makeFakeElement('trace-modal-redact'),
      'trace-modal-redact-warn': makeFakeElement('trace-modal-redact-warn'),
      'settings-modal-save': makeFakeElement('settings-modal-save'),
    };
    let modalHtml = '';
    let patchedPayload = null;
    const ctx = {
      window: { __settings: { trace: { retainDays: 4, maxDiskMB: 600, redactSensitive: false } } },
      document: { getElementById: (id) => els[id] || null },
      t: (k) => k,
      escapeHtml: (s) => String(s || ''),
      renderStepperHtml: (id, v) => `<input id="${id}" value="${v}">`,
      openSettingsModal: (_title, html) => { modalHtml = html; },
      closeModalOverlay: () => {},
      toast: () => {},
      withLoading: (_btn, fn) => fn(),
      apiPatch: async (_url, body) => { patchedPayload = body; return { ok: true }; },
    };
    vm.createContext(ctx);
    vm.runInContext(read('web/static/settings/settings_trace.js'), ctx);

    ctx.openTraceModal();
    assert.ok(modalHtml.includes('id="trace-modal-redact"'), 'missing redact toggle in modal');
    assert.ok(!modalHtml.includes('id="trace-modal-redact" checked'), 'should render unchecked when redactSensitive=false');
    assert.ok(modalHtml.includes('display:block'), 'warning should show when redactSensitive=false');

    // Reset defaults must restore redactSensitive=true and hide warning
    els['trace-modal-redact'].checked = false;
    ctx.traceResetDefaults();
    assert.strictEqual(els['trace-modal-redact'].checked, true);
    assert.strictEqual(els['trace-modal-redact-warn'].style.display, 'none');

    // Save with unchecked sends redactSensitive: false
    els['trace-modal-retain'].value = '5';
    els['trace-modal-maxdisk'].value = '700';
    els['trace-modal-redact'].checked = false;
    await ctx.saveTraceModal();
    assert.deepStrictEqual(JSON.parse(JSON.stringify(patchedPayload)), {
      trace: { retainDays: 5, maxDiskMB: 700, redactSensitive: false },
    });
    assert.strictEqual(ctx.window.__settings.trace.redactSensitive, false);
  });

  // 3. Truncation envelope SSE formatting + per-provider alias + expanded search
  await test('info_common.js + monitor_state.js unwrap truncated SSE envelope & isolate provider aliases', () => {
    const ctx = {
      addEventListener: () => {},
      document: {
        documentElement: { getAttribute: () => 'en' },
        getElementById: () => null,
      },
      MutationObserver: function() { this.observe = () => {}; },
      t: (k, args) => args ? `${k}:${args.join('/')}` : k,
      escapeHtml: (s) => String(s || ''),
      providersCache: [
        { id: 'p1', name: 'Alpha', prefix: 'al', models: [{ id: 'gpt-4', alias: 'Alpha-GPT4' }] },
        { id: 'p2', name: 'Beta', prefix: 'bt', models: [{ id: 'gpt-4', alias: 'Beta-GPT4' }] },
      ],
    };
    ctx.window = ctx;
    vm.createContext(ctx);
    vm.runInContext(read('web/static/info_common.js'), ctx);
    vm.runInContext(read('web/static/monitor/monitor_state.js'), ctx);

    const formatted = ctx.formatBody({
      raw: 'data: {"choices":[{"delta":{"content":"hi"}}]}\n\ndata: [DONE]',
      truncated: true,
      truncatedBytes: 1984,
      totalBytes: 2048,
    });
    assert.ok(formatted.includes('64/2048'), 'truncation header must show kept (total - truncatedBytes) = 64/2048');
    assert.ok(formatted.includes('"content": "hi"'), 'SSE JSON inside truncated raw not pretty-printed');

    ctx.buildModelIdToAlias();
    assert.strictEqual(ctx.displayModelName('gpt-4', '', 'Alpha'), 'Alpha-GPT4');
    assert.strictEqual(ctx.displayModelName('gpt-4', '', 'Beta'), 'Beta-GPT4');

    ctx.recentSearchQuery = 'al';
    assert.strictEqual(ctx.shouldShowUsageEntry({ status: 'success', provider: 'Alpha', model: 'gpt-4', id: 'req-1' }), true);
    ctx.recentSearchQuery = 'req-99';
    assert.strictEqual(ctx.shouldShowUsageEntry({ status: 'error', provider: 'Alpha', model: 'gpt-4', id: 'req-99', error: 'boom' }), true);
  });

  // 4. monitor_modal.js handles 404 {error} gracefully and triggers trace fallback
  await test('monitor_modal.js openRequestInfoModal ignores {error} 404 and falls back to lightweight + trace', async () => {
    const els = {
      'info-modal-overlay': makeFakeElement('info-modal-overlay'),
      'info-modal-title': makeFakeElement('info-modal-title'),
      'info-modal-body': makeFakeElement('info-modal-body'),
      'trace-loading-section': makeFakeElement('trace-loading-section'),
    };
    let traceFetchedUrl = '';
    const ctx = {
      window: { __settings: { trace: { enabled: true } } },
      document: {
        documentElement: { getAttribute: () => 'en' },
        getElementById: (id) => els[id] || null,
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      MutationObserver: function() { this.observe = () => {}; },
      t: (k, args) => args ? `${k}:${args.join('/')}` : k,
      escapeHtml: (s) => String(s || ''),
      escapeForJsString: (s) => String(s || ''),
      formatLatency: (ms) => `${ms}ms`,
      formatBody: (v) => String(v || ''),
      lastUsageEntries: [{ id: 'evicted-1', provider: 'ProvA', model: 'm1', status: 'success', latencyMs: 120 }],
      inflightEntries: {},
      usageDebugMode: false,
      traceEnabled: true,
      currentInfoModalRequestId: null,
      currentInfoModalReasoningEl: null,
      currentInfoModalAssistantEl: null,
      currentInfoModalUsageEl: null,
      currentInfoModalStreamingDone: false,
      apiGet: async (url) => {
        if (url.startsWith('/monitor/entry/')) return { error: 'not found' };
        if (url.startsWith('/traces/req/')) {
          traceFetchedUrl = url;
          return {
            reqID: 'evicted-1',
            lines: [
              { type: 'request', reqBody: { prompt: 'hello' } },
              { type: 'attempt', n: 1, status: 'error', respStatus: 429, decision: 'backoff' },
              { type: 'attempt', n: 2, status: 'success', respStatus: 200, respBody: { ok: true } },
            ],
          };
        }
        return null;
      },
    };
    ctx.window = ctx;
    vm.createContext(ctx);
    vm.runInContext(read('web/static/info_common.js'), ctx);
    vm.runInContext(read('web/static/monitor/monitor_modal.js'), ctx);

    await ctx.openRequestInfoModal('evicted-1', {});
    await new Promise(r => setImmediate(r));
    assert.ok(els['info-modal-title'].textContent.includes('ProvA'), 'must use lightweight provider instead of {error} object');
    assert.strictEqual(traceFetchedUrl, '/traces/req/evicted-1');
    assert.ok(els['trace-loading-section'].outerHTML.includes('infoAttempts'), 'multi-attempt trace must render attempts section');
  });

  // 5. editor-logs.js picks FIRST (newest) matching index line and unwraps truncated SSE
  await test('editor-logs.js selects newest index line on multi-attempt reqID & formats truncated SSE', async () => {
    let renderedIndex = null;
    const ctx = {
      window: { escapeHtml: (s) => String(s || '') },
      document: { getElementById: () => makeFakeElement('log-detail') },
      AbortController: function() { this.signal = {}; this.abort = () => {}; },
      t: (k) => k,
      emptyState: (s) => s,
      apiGet: async () => ({ reqID: 'r-dup', lines: [] }),
    };
    vm.createContext(ctx);
    vm.runInContext(read('web/static/utility/editor/editor-logs.js'), ctx);

    // Override logsRenderDetail to capture which indexLine was passed.
    ctx.logsRenderDetail = (_container, _data, ix) => { renderedIndex = ix; };
    // logsAllLines is newest-first: index 0 is attempt 2 (success), index 1 is attempt 1 (error).
    ctx.logsAllLines = [
      { reqID: 'r-dup', status: 'success', attempts: 2, latencyMs: 300 },
      { reqID: 'r-dup', status: 'error', attempts: 1, latencyMs: 100 },
    ];
    ctx.logsSelectRequest('r-dup', null);
    await new Promise(r => setImmediate(r));
    assert.ok(renderedIndex, 'logsRenderDetail should have been called');
    assert.strictEqual(renderedIndex.status, 'success', 'must pick newest attempt (index 0), not oldest');
    assert.strictEqual(renderedIndex.attempts, 2);

    const fmt = ctx.logsFormatBody({
      raw: 'data: {"id":"1"}\n\ndata: [DONE]',
      truncated: true,
      truncatedBytes: 968,
      totalBytes: 1000,
    });
    assert.ok(fmt.includes('32 / 1000'), 'logsFormatBody must show kept bytes (total - truncatedBytes) = 32 / 1000');
    assert.ok(fmt.includes('"id": "1"'), 'logsFormatBody must pretty-print SSE inside truncated raw');
  });

  // 6. pg-ui-reqleft.js decoupled sync + delegates to openRequestInfoModal
  await test('pg-ui-reqleft.js keeps sync active when left panel hidden & delegates pgShowReqEntry', async () => {
    let stopCalled = 0;
    let delegatedArgs = null;
    const ctx = {
      document: { getElementById: () => makeFakeElement('pg-req-left') },
      pgState: { mode: 'normal', windows: [] },
      pgEscapeHtml: (s) => String(s || ''),
      pgEscapeAttr: (s) => String(s || ''),
      pgT: (k) => k,
      openRequestInfoModal: async (id, opts) => { delegatedArgs = { id, opts }; },
    };
    vm.createContext(ctx);
    vm.runInContext(read('web/playground/static-pg/playground/pg-ui-reqleft.js'), ctx);

    const origStop = ctx.pgStopReqLeftPolling;
    ctx.pgStopReqLeftPolling = () => { stopCalled++; origStop(); };
    ctx.pgRenderReqLeft(false);
    assert.strictEqual(stopCalled, 0, 'hiding left panel in multi-window/AutoChat must NOT stop entry sync');

    ctx.pgMergeEntry({ id: 'pg-1', provider: 'P1', model: 'm1', status: 'success' });
    await ctx.pgShowReqEntry('pg-1', { content: 'hi' });
    assert.ok(delegatedArgs, 'pgShowReqEntry must delegate to openRequestInfoModal');
    assert.strictEqual(delegatedArgs.id, 'pg-1');
    assert.strictEqual(delegatedArgs.opts.preferTrace, true);
    assert.strictEqual(delegatedArgs.opts.lightweight.provider, 'P1');
  });

  // 7. monitor_state.js & monitor_io.js: 0ms TTFT freeze, terminal SPD, assistant filter, placeholder replace
  await test('monitor_state.js & monitor_io.js handle 0ms TTFT, thinking SPD, assistant filter, and placeholder replace', async () => {
    const stateCtx = {
      Date,
      Math,
      Number,
      String,
      Object,
      Array,
      isNaN,
      addEventListener: () => {},
      formatLatency: (ms) => `${ms}ms`,
    };
    stateCtx.window = stateCtx;
    vm.createContext(stateCtx);
    vm.runInContext(read('web/static/monitor/monitor_state.js'), stateCtx);

    const oldTs = new Date(Date.now() - 5000).toISOString();
    const frozen = stateCtx.entryMetrics({ status: 'processing', ttftMs: 0, __ttftFrozen: true, timestamp: oldTs, reasoningTokens: 40, contentTokens: 0, outputTokens: 0 });
    assert.strictEqual(frozen.ttft, '00.0', '0ms TTFT with __ttftFrozen must stay frozen at 00.0');
    assert.ok(frozen.spd && frozen.spd !== '—', 'thinking-phase reasoningTokens must produce live speed');

    const completed = stateCtx.entryMetrics({ status: 'success', latencyMs: 2000, ttftMs: 0, outputTokens: 100, reasoningTokens: 60, contentTokens: 60 });
    assert.strictEqual(completed.spd, '50.0 tok/s', 'completed SPD must prefer authoritative outputTokens (100) over split sum (120)');

    let inlineRefreshes = 0;
    const reasonEl = makeFakeElement('streaming-reasoning-text');
    reasonEl.textContent = 'Waiting for reasoning...';
    reasonEl.setAttribute('data-placeholder', '1');
    const usageSection = makeFakeElement('streaming-usage-section');
    usageSection.style.display = 'none';
    const usageEl = makeFakeElement('streaming-usage-text');
    usageEl.textContent = 'Waiting...';
    usageEl.setAttribute('data-placeholder', '1');

    const ioCtx = {
      Date,
      Math,
      Number,
      String,
      Object,
      Array,
      isNaN,
      JSON,
      console,
      document: {
        getElementById: (id) => {
          if (id === 'streaming-usage-section') return usageSection;
          return null;
        },
        querySelector: () => null,
      },
      MAX_PROCESSING_MS: 600000,
      MAX_PRESERVED_TERMINAL: 50,
      lastUsageEntries: [{ id: 'r1', provider: 'Local', model: 'qwen', status: 'processing', ttftMs: 0, timestamp: oldTs }],
      inflightEntries: { r1: { id: 'r1', status: 'processing', ttftMs: 0, timestamp: oldTs } },
      currentInfoModalRequestId: 'r1',
      currentInfoModalReasoningEl: reasonEl,
      currentInfoModalAssistantEl: null,
      currentInfoModalUsageEl: usageEl,
      currentInfoModalStreamingDone: false,
      usageDebugMode: true,
      sanitizeId: (s) => String(s || ''),
      formatTTFT: stateCtx.formatTTFT,
      mergeProcessingEntryFields: stateCtx.mergeProcessingEntryFields,
      sortEntriesByTimeDesc: () => {},
      updateRecentRequestsInline: () => { inlineRefreshes++; },
      renderRecentRequests: () => {},
      updateStatCardsIncremental: () => {},
      schedulePendingUpdate: () => {},
      formatLatency: (ms) => `${ms}ms`,
    };
    ioCtx.window = ioCtx;
    vm.createContext(ioCtx);
    vm.runInContext(read('web/static/monitor/monitor_io.js'), ioCtx);

    ioCtx.handleRequestStart({ id: 'assist-1', source: 'assistant', provider: 'P', model: 'm' });
    assert.ok(!ioCtx.lastUsageEntries.some(e => e.id === 'assist-1'), 'assistant source must be ignored in main monitor');

    ioCtx.handleRequestTTFT('r1', { ttftMs: 0 });
    assert.strictEqual(ioCtx.lastUsageEntries[0].__ttftFrozen, true, 'handleRequestTTFT must accept 0ms and freeze TTFT');

    // REST poll merge after completion must preserve __ttftFrozen so 00.0 does not revert to —.
    ioCtx.mergeUsageEntries([{ id: 'r1', provider: 'Local', model: 'qwen', status: 'success', ttftMs: 0, latencyMs: 1200, outputTokens: 20, timestamp: oldTs }]);
    assert.strictEqual(ioCtx.lastUsageEntries[0].__ttftFrozen, true, 'mergeUsageEntries must preserve __ttftFrozen on terminal entries');
    assert.strictEqual(stateCtx.entryMetrics(ioCtx.lastUsageEntries[0]).ttft, '00.0', 'completed 0ms TTFT entry must keep rendering 00.0 after REST merge');

    ioCtx.handleRequestChunk('r1', 'reasoning', 'think1');
    assert.strictEqual(reasonEl.textContent, 'think1', 'first reasoning chunk must replace placeholder instead of concatenating');
    assert.strictEqual(reasonEl.getAttribute('data-placeholder'), null, 'placeholder attribute must be removed after first chunk');

    ioCtx.handleRequestChunk('r1', 'usage', 'input_tokens=10');
    assert.strictEqual(usageSection.style.display, '', 'usage chunk must unhide #streaming-usage-section');
    assert.ok(usageEl.textContent.includes('input_tokens=10'), 'usage chunk must render usage text');
  });

  // 8. Log Reader 入口迁移与样式独立守卫（LR-01）
  await test('Log Reader moved from Utility to Settings Request Tracing modal & CSS independent of playground.css', () => {
    for (const rel of ['web/static/index.html', 'web/static/index-nopg.html']) {
      const html = read(rel);
      assert.ok(!html.includes('data-utility-tool="logReader"'), `${rel} #utility-menu must not contain logReader`);
    }
    const routerSrc = read('web/static/app-router.js');
    assert.ok(!routerSrc.includes("id: 'logReader'"), 'UTILITY_TOOLS must not contain logReader');
    assert.ok(routerSrc.includes("case 'logReader':"), 'navigateTo must keep direct logReader route');
    assert.ok(routerSrc.includes("previousPage === 'logReader'"), 'navigateTo must call suspendEditorLogs when leaving logReader');

    // settings_trace.js: #trace-open-log-reader 出现在 traceResetDefaults() 之前，且点击关闭弹窗并导航
    let modalHtml = '';
    let closed = 0;
    let navTarget = null;
    const ctx = {
      window: { __settings: { trace: { retainDays: 2, maxDiskMB: 500, redactSensitive: true } } },
      document: { getElementById: () => makeFakeElement() },
      t: (k) => k,
      escapeHtml: (s) => String(s || ''),
      renderStepperHtml: (id, v) => `<input id="${id}" value="${v}">`,
      openSettingsModal: (_title, html) => { modalHtml = html; },
      closeModalOverlay: () => { closed++; },
      navigateTo: (p) => { navTarget = p; },
      toast: () => {},
      withLoading: (_btn, fn) => fn(),
    };
    vm.createContext(ctx);
    vm.runInContext(read('web/static/settings/settings_trace.js'), ctx);
    ctx.openTraceModal();
    const posLR = modalHtml.indexOf('id="trace-open-log-reader"');
    const posReset = modalHtml.indexOf('traceResetDefaults()');
    const posClear = modalHtml.indexOf('confirmClearTraces()');
    assert.ok(posLR > -1 && posReset > -1 && posClear > -1, 'Trace modal missing expected footer buttons');
    assert.ok(posLR < posReset && posReset < posClear, 'Button order must be [Log Reader] [Reset to Defaults] [Clear Trace Data]');
    ctx.openLogReaderFromTraceModal();
    assert.strictEqual(closed, 1, 'openLogReaderFromTraceModal must close modal overlay');
    assert.strictEqual(navTarget, 'logReader', 'openLogReaderFromTraceModal must navigateTo(logReader)');

    const editorCss = read('web/static/style-editor.css');
    const pgCss = read('web/playground/static-pg/playground.css');
    assert.ok(editorCss.includes('.log-reader-layout'), 'style-editor.css must own Log Reader CSS');
    assert.ok(!pgCss.includes('.log-reader-layout'), 'playground.css must no longer define Log Reader CSS');
  });

  // 9. Log Reader 状态机：并发滚动锁、增量追加、独立 AbortController、错误卡片、清空状态重置
  await test('editor-logs.js pagination lock, incremental append, independent aborts, error attempt badge & empty reset', async () => {
    const byId = {};
    const makeDomNode = (tag) => {
      const listeners = {};
      const node = makeFakeElement();
      node.tagName = String(tag || 'DIV').toUpperCase();
      node.children = [];
      node.scrollTop = 0;
      node.clientHeight = 400;
      node.scrollHeight = 500;
      Object.defineProperty(node, 'id', {
        get() { return node._id || ''; },
        set(v) { node._id = v; if (v) byId[v] = node; },
      });
      Object.defineProperty(node, 'innerHTML', {
        get() { return node._html || ''; },
        set(v) { node._html = v; if (v === '') node.children = []; },
      });
      node.appendChild = (c) => { node.children.push(c); return c; };
      node.addEventListener = (ev, fn) => { (listeners[ev] = listeners[ev] || []).push(fn); };
      node.dispatch = (ev, eObj) => { (listeners[ev] || []).forEach(fn => fn.call(node, eObj || {})); };
      node.querySelectorAll = (sel) => {
        if (sel === '.log-index-row') return node.children.filter(c => c.className && c.className.includes('log-index-row'));
        if (sel === '.log-date-item') return node.children.filter(c => c.className && c.className.includes('log-date-item'));
        return [];
      };
      return node;
    };

    const requests = [];
    let pendingPage2Resolve = null;
    let indexAbortedCount = 0;
    const ctx = {
      Date, Math, Number, String, Object, Array, isNaN, URLSearchParams, encodeURIComponent,
      setTimeout, clearTimeout,
      window: { escapeHtml: (s) => String(s || '') },
      document: {
        getElementById: (id) => byId[id] || null,
        createElement: (tag) => makeDomNode(tag),
        createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
        addEventListener: () => {},
        removeEventListener: () => {},
        activeElement: null,
      },
      AbortController: function() {
        const self = this;
        this.signal = { aborted: false };
        this.abort = () => {
          self.signal.aborted = true;
          if (self._isIndex) indexAbortedCount++;
        };
      },
      t: (k) => k,
      emptyState: (s) => s,
      apiGet: (url, sig) => {
        requests.push(url);
        if (url === '/traces/dates') {
          return Promise.resolve({ dates: [{ date: '2026-12-28', count: 3, sizeBytes: 2048 }] });
        }
        if (url.includes('offset=0')) {
          return Promise.resolve({
            total: 3,
            lines: [
              { reqID: 'r1', ts: '2026-12-28T10:00:00Z', status: 'success', httpStatus: 200, model: 'm1' },
              { reqID: 'r2', ts: '2026-12-28T09:59:00Z', status: 'error', httpStatus: 0, model: 'm2' },
            ],
          });
        }
        if (url.includes('offset=200')) {
          return new Promise((resolve) => { pendingPage2Resolve = resolve; });
        }
        if (url.startsWith('/traces/req/')) {
          return Promise.resolve({
            reqID: 'r1',
            lines: [
              { type: 'attempt', n: 1, status: 'error', respStatus: 0, error: '' },
            ],
          });
        }
        return Promise.resolve({});
      },
    };
    ctx.window = ctx;
    vm.createContext(ctx);
    vm.runInContext(read('web/static/utility/editor/editor-logs.js'), ctx);

    const root = makeDomNode('div');
    ctx.renderLogReader(root);
    await new Promise(r => setImmediate(r));
    await new Promise(r => setImmediate(r));

    const midList = byId['log-requests-list'];
    assert.strictEqual(midList.children.length, 2, 'initial load must auto-select latest date and render 2 rows');

    // 连续两次滚底触发：由于 logsLoadingIndex 锁，仅发 1 次 offset=200 请求
    midList.scrollTop = 300;
    midList.dispatch('scroll');
    midList.dispatch('scroll');
    const page2Calls = requests.filter(u => u.includes('offset=200'));
    assert.strictEqual(page2Calls.length, 1, 'scroll concurrency lock must prevent duplicate offset=200 fetches');

    // 此时点击详情（独立 logsReqAbort），不得中止正在加载的分页请求
    ctx.logsSelectRequest('r1', midList);
    await new Promise(r => setImmediate(r));
    assert.ok(pendingPage2Resolve, 'detail click must not cancel in-flight index pagination');

    // 完成第 2 页加载：应增量追加，而非清空重建
    const firstRowRef = midList.children[0];
    pendingPage2Resolve({ total: 3, lines: [{ reqID: 'r3', ts: '2026-12-28T09:58:00Z', status: 'success', model: 'm3' }] });
    await new Promise(r => setImmediate(r));
    assert.strictEqual(midList.children.length, 3, 'page 2 must append row 3');
    assert.strictEqual(midList.children[0], firstRowRef, 'pagination must append incrementally without wiping existing DOM rows');

    // respStatus=0 && !error && status==='error' 必须渲染为 error 卡片且徽标非空
    const cardHost = makeDomNode('div');
    ctx.logsRenderAttemptCard(cardHost, { n: 1, status: 'error', respStatus: 0, error: '' });
    const card = cardHost.children[0];
    assert.ok(card.className.includes('attempt-error'), 'respStatus=0 status=error must render attempt-error');
    const statusBadge = card.children[0].children[1];
    assert.ok(statusBadge.className.includes('badge-locked'), 'error attempt badge must use badge-locked');
    assert.ok(statusBadge.textContent && statusBadge.textContent.trim().length > 0, 'error attempt badge text must not be empty');

    // 空日期列表必须重置残留状态
    ctx.apiGet = async () => ({ dates: [] });
    ctx.logsLoadDates(byId['log-dates-list']);
    await new Promise(r => setImmediate(r));
    assert.strictEqual(ctx.logsDate, null, 'empty dates must reset logsDate');
    assert.strictEqual(ctx.logsAllLines.length, 0, 'empty dates must reset logsAllLines');
    assert.strictEqual(ctx.logsSelectedReq, null, 'empty dates must reset logsSelectedReq');
  });

  // 10. 全站原生 <select> 静态守卫（LR-12..LR-16 + P2-2 收紧盲区）：扫描 .js 与 .html，仅放行隐藏载体与紧邻降级分支
  await test('no unguarded native <select> elements remain across web/static and web/playground/static-pg (.js + .html)', () => {
    const allowedCarrierFiles = new Set([
      path.normalize('web/static/app.js'),
      path.normalize('web/static/download.js'),
    ]);
    const roots = [
      path.join(ROOT, 'web/static'),
      path.join(ROOT, 'web/playground/static-pg'),
    ];
    const violations = [];
    const walk = (dir) => {
      for (const ent of fs.readdirSync(dir, { withFileTypes: true })) {
        const full = path.join(dir, ent.name);
        if (ent.isDirectory()) {
          if (ent.name === 'vendor') continue;
          walk(full);
          continue;
        }
        const isJS = ent.name.endsWith('.js') && !ent.name.endsWith('.test.js');
        const isHTML = ent.name.endsWith('.html');
        if (!isJS && !isHTML) continue;
        const rel = path.normalize(path.relative(ROOT, full));
        if (allowedCarrierFiles.has(rel)) continue;
        const src = fs.readFileSync(full, 'utf8');
        const lines = src.split(/\r?\n/);
        lines.forEach((line, idx) => {
          const trimmed = line.trim();
          if (trimmed.startsWith('//') || trimmed.startsWith('*') || trimmed.startsWith('<!--')) return;
          if (/<select\b/.test(line) || /createElement\(\s*['"]select['"]\s*\)/.test(line)) {
            if (isHTML) {
              if (!/style\s*=\s*["'][^"']*display\s*:\s*none/i.test(line)) {
                violations.push(`${rel}:${idx + 1}: ${trimmed}`);
              }
              return;
            }
            // JS：仅放行 (a) 同行隐藏载体，(b) 紧邻前 22 行内存在 renderCustomSelectHtml/pgRenderCustomSelect 且处于降级回退分支，
            // 或 (c) 显式 upgrade to custom-select 升级占位（demo-games.js）
            if (/style\s*=\s*["'][^"']*display\s*:\s*none/i.test(line)) return;
            const prev22 = lines.slice(Math.max(0, idx - 22), idx + 1).join('\n');
            const prev12 = lines.slice(Math.max(0, idx - 12), idx + 1).join('\n');
            const prev3 = lines.slice(Math.max(0, idx - 3), idx + 1).join('\n');
            const hasCustomHelperNearby = /renderCustomSelectHtml|pgRenderCustomSelect/.test(prev22);
            const inFallbackBranch = /(^\s*:\s*['"`]<select|\)\s*:\s*['"`]<select|\belse\b|if\s*\(\s*!|return\s+['"]<select|return\s+(?:window\.)?(?:renderCustomSelectHtml|pgRenderCustomSelect))/m.test(prev12);
            const isUpgradePlaceholder = /upgrade to custom-select/i.test(prev3) && /renderCustomSelectHtml/.test(src);
            if (!(hasCustomHelperNearby && inFallbackBranch) && !isUpgradePlaceholder) {
              violations.push(`${rel}:${idx + 1}: ${trimmed}`);
            }
          }
        });
      }
    };
    roots.forEach(walk);
    assert.deepStrictEqual(violations, [], `Found unguarded native <select>:\n${violations.join('\n')}`);
  });

  // 11. P1-1 & P1-3 回归：自定义下拉含双引号选项点击安全 + 裁剪祖先边界阻止向上展开裁切
  await test('app.js custom-select handles double-quoted options safely & clips upward check to overflow ancestors', () => {
    const appSrc = read('web/static/app.js');
    // 抽取 custom-select 相关函数段在独立沙箱运行，避免拉起全页启动逻辑
    const startIdx = appSrc.indexOf('function renderCustomSelectHtml(');
    const endIdx = appSrc.indexOf('// Global Number Stepper Component');
    assert.ok(startIdx > 0 && endIdx > startIdx, 'failed to locate custom-select block in app.js');
    const slice = appSrc.slice(startIdx, endIdx);

    const elementsById = {};
    const ctx = {
      window: { innerHeight: 760 },
      document: {
        body: { tagName: 'BODY' },
        documentElement: { tagName: 'HTML' },
        getElementById: (id) => elementsById[id] || null,
        querySelectorAll: () => [],
        querySelector: () => null,
        addEventListener: () => {},
      },
      Event: function(type) { this.type = type; },
      escapeHtml: (s) => String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;'),
      escapeAttr: (s) => String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/"/g, '&quot;').replace(/</g, '&lt;').replace(/>/g, '&gt;'),
      escapeForJsString: (s) => String(s == null ? '' : s).replace(/\\/g, '\\\\').replace(/'/g, "\\'").replace(/"/g, '\\"'),
    };
    ctx.window.document = ctx.document;
    vm.createContext(ctx);
    vm.runInContext(slice, ctx);

    // P1-1: 含双引号/单引号/尖括号的选项 HTML 中不再内联用户字符串进 onclick，使用 selectCustomOptionEl(this)
    const trickyVal = 'preset-"quoted"-\'x\'';
    const trickyLabel = 'Preset "Alpha" <v1>';
    const html = ctx.renderCustomSelectHtml('test-wrap', 'test-sel', [
      { value: trickyVal, label: trickyLabel },
    ], '');
    assert.ok(html.includes('onclick="selectCustomOptionEl(this)"'), 'must bind onclick="selectCustomOptionEl(this)"');
    assert.ok(!html.includes('selectCustomOption(\'test-wrap\''), 'must not inline raw option value/label into onclick attribute');

    // 验证 selectCustomOptionEl 从 DOM 属性与文本还原原值（零截断）
    let changeEvents = 0;
    const selectEl = {
      tagName: 'SELECT',
      value: '',
      querySelectorAll: () => [{ value: trickyVal, textContent: trickyLabel, disabled: false, style: {} }],
      dispatchEvent: () => { changeEvents++; },
    };
    const labelEl = { textContent: '' };
    const optEl = makeFakeElement();
    optEl.dataset = { value: trickyVal };
    optEl.setAttribute('data-value', trickyVal);
    optEl.querySelector = (s) => (s === '.custom-select-option-link' ? { textContent: trickyLabel } : null);
    const wrapEl = makeFakeElement('test-wrap');
    wrapEl.querySelector = (s) => (s === 'select' ? selectEl : (s === '.custom-select-label' ? labelEl : null));
    wrapEl.querySelectorAll = () => [optEl];
    optEl.closest = (s) => (s === '.custom-select-wrapper' ? wrapEl : null);
    elementsById['test-wrap'] = wrapEl;

    ctx.selectCustomOptionEl(optEl);
    assert.strictEqual(selectEl.value, trickyVal, 'selectCustomOptionEl must preserve double-quoted value');
    assert.strictEqual(labelEl.textContent, trickyLabel, 'selectCustomOptionEl must preserve double-quoted label');
    assert.strictEqual(changeEvents, 1, 'selectCustomOptionEl must dispatch change event');

    // P1-3: 触发器紧贴 overflow:hidden 祖先顶边（spaceAbove=10, spaceBelow=82），不得挂 custom-select-upward
    const clipParent = {
      parentElement: ctx.document.body,
      _ov: 'hidden',
      getBoundingClientRect: () => ({ top: 600, bottom: 720 }),
    };
    wrapEl.parentElement = clipParent;
    wrapEl.getBoundingClientRect = () => ({ top: 610, bottom: 638 });
    ctx.window.getComputedStyle = (el) => ({ overflow: el._ov || 'visible', overflowY: el._ov || 'visible' });
    ctx.toggleCustomSelect('test-wrap');
    assert.strictEqual(wrapEl.classList.contains('open'), true);
    assert.strictEqual(wrapEl.classList.contains('custom-select-upward'), false, 'must NOT open upward when clipped by overflow:hidden ancestor top');

    // 当触发器靠近裁剪容器底部且上方空间充足（spaceAbove=180, spaceBelow=12），应挂 custom-select-upward
    wrapEl.classList.remove('open');
    clipParent.getBoundingClientRect = () => ({ top: 400, bottom: 620 });
    wrapEl.getBoundingClientRect = () => ({ top: 580, bottom: 608 });
    ctx.toggleCustomSelect('test-wrap');
    assert.strictEqual(wrapEl.classList.contains('custom-select-upward'), true, 'should open upward when ample space exists above inside clip ancestor');
  });

  // 12. P1-2 & P2-1 回归：Clear Trace Data 重置 Log Reader 缓存、切回静默刷新与 3 处异步竞态防线
  await test('P1-2 & P2-1: doClearTraces resets Log Reader, restore refreshes same-day new traces, and async race guards hold', async () => {
    // (a) settings_trace.js::doClearTraces 必须调用 cleanupEditorLogs
    let cleanupCalls = 0;
    const stCtx = {
      window: { cleanupEditorLogs: () => { cleanupCalls++; } },
      apiPost: async () => ({ clearedFiles: 4 }),
      closeModalOverlay: () => {},
      toast: () => {},
      t: (k) => k,
    };
    vm.createContext(stCtx);
    vm.runInContext(read('web/static/settings/settings_trace.js'), stCtx);
    await stCtx.doClearTraces();
    assert.strictEqual(cleanupCalls, 1, 'doClearTraces must call window.cleanupEditorLogs()');

    // (b) editor-logs.js：同日清空后外部写入新请求 -> 切回静默刷新替换旧列表并清除过期详情；
    //     且 logsSelectDate 清除 logsSearchTimer、旧 dates 响应晚到不覆盖新结果、旧 index abort 不解禁按钮
    const byId = {};
    const makeNode = (tag) => {
      const listeners = {};
      const node = makeFakeElement();
      node.tagName = String(tag || 'DIV').toUpperCase();
      node.children = [];
      node.disabled = false;
      Object.defineProperty(node, 'id', {
        get() { return node._id || ''; },
        set(v) { node._id = v; if (v) byId[v] = node; },
      });
      Object.defineProperty(node, 'innerHTML', {
        get() { return node._html || ''; },
        set(v) { node._html = v; if (v === '') node.children = []; },
      });
      node.appendChild = (c) => { node.children.push(c); return c; };
      node.addEventListener = (ev, fn) => { (listeners[ev] = listeners[ev] || []).push(fn); };
      node.dispatch = (ev, eObj) => { (listeners[ev] || []).forEach(fn => fn.call(node, eObj || {})); };
      node.querySelectorAll = (sel) => {
        if (sel === '.log-index-row') return node.children.filter(c => c.className && c.className.includes('log-index-row'));
        if (sel === '.log-date-item') return node.children.filter(c => c.className && c.className.includes('log-date-item'));
        return [];
      };
      return node;
    };

    let clearedTimers = 0;
    let fakeTimerId = 100;
    let indexPhase = 1;
    const logsCtx = {
      Date, Math, Number, String, Object, Array, isNaN, URLSearchParams, encodeURIComponent,
      setTimeout: () => ++fakeTimerId,
      clearTimeout: (id) => { if (id) clearedTimers++; },
      window: { escapeHtml: (s) => String(s || '') },
      document: {
        getElementById: (id) => byId[id] || null,
        createElement: (tag) => makeNode(tag),
        createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
        addEventListener: () => {},
        removeEventListener: () => {},
        activeElement: null,
      },
      AbortController: function() { this.signal = {}; this.abort = () => {}; },
      t: (k) => k,
      emptyState: (s) => s,
      apiGet: (url) => {
        if (url === '/traces/dates') {
          return Promise.resolve({ dates: [{ date: '2026-12-28', count: 1, sizeBytes: 128 }] });
        }
        if (url.startsWith('/traces/index?')) {
          if (indexPhase === 1) {
            return Promise.resolve({ total: 1, lines: [{ reqID: 'req-old', ts: '2026-12-28T09:00:00Z', status: 'success', model: 'm1' }] });
          }
          return Promise.resolve({ total: 1, lines: [{ reqID: 'req-new', ts: '2026-12-28T10:00:00Z', status: 'success', model: 'm2' }] });
        }
        if (url.startsWith('/traces/req/')) {
          return Promise.resolve({ reqID: 'req-old', lines: [] });
        }
        return Promise.resolve({});
      },
    };
    logsCtx.window = logsCtx;
    vm.createContext(logsCtx);
    vm.runInContext(read('web/static/utility/editor/editor-logs.js'), logsCtx);

    // 1. 首次进入加载 req-old 并点选，然后 suspend
    logsCtx.renderLogReader(makeNode('div'));
    await new Promise(r => setImmediate(r));
    await new Promise(r => setImmediate(r));
    logsCtx.logsSelectRequest('req-old', byId['log-requests-list']);
    await new Promise(r => setImmediate(r));
    assert.strictEqual(logsCtx.logsSelectedReq.reqID, 'req-old');
    logsCtx.suspendEditorLogs();

    // 2. 模拟同日磁盘清空后产生新请求 req-new -> 切回 renderLogReader 必须自动刷新并清掉过期 req-old
    indexPhase = 2;
    logsCtx.renderLogReader(makeNode('div'));
    await new Promise(r => setImmediate(r));
    await new Promise(r => setImmediate(r));
    assert.strictEqual(logsCtx.logsAllLines.length, 1);
    assert.strictEqual(logsCtx.logsAllLines[0].reqID, 'req-new', 're-entering Log Reader must refresh index and show same-day new trace');
    assert.strictEqual(logsCtx.logsSelectedReq, null, 'stale selected req-old no longer in refreshed list must be cleared');

    // 3. P2-1(a): 搜索输入挂起定时器后切日期，必须清理 logsSearchTimer
    const beforeClears = clearedTimers;
    byId['log-filter-q'].dispatch('input');
    logsCtx.logsSelectDate('2026-12-28', byId['log-dates-list']);
    assert.ok(clearedTimers > beforeClears, 'logsSelectDate must cancel pending search debounce timer');

    // 4. P2-1(b): 旧分页请求被新请求 abort 后进入 catch，不得把新分页请求的 loadMoreBtn.disabled 提前置 false
    let rejectOldPage = null;
    let callNum = 0;
    logsCtx.apiGet = () => {
      callNum++;
      if (callNum === 1) return new Promise((_res, rej) => { rejectOldPage = rej; });
      return new Promise(() => {}); // 第 2 个请求仍在途
    };
    const btn = byId['log-load-more'];
    logsCtx.logsLoadIndex(byId['log-requests-list'], btn, 200);
    logsCtx.logsLoadIndex(byId['log-requests-list'], btn, 400);
    assert.strictEqual(btn.disabled, true);
    const abortErr = new Error('aborted');
    abortErr.name = 'AbortError';
    rejectOldPage(abortErr);
    await new Promise(r => setImmediate(r));
    assert.strictEqual(btn.disabled, true, 'aborted stale pagination catch must not re-enable loadMoreBtn while newer fetch is in flight');

    // 5. P2-1(c): 连续调用 logsLoadDates 时，晚到的旧 dates 响应必须被丢弃
    let resolveOldDates = null;
    let resolveNewDates = null;
    let dCall = 0;
    logsCtx.apiGet = () => {
      dCall++;
      if (dCall === 1) return new Promise((res) => { resolveOldDates = res; });
      return new Promise((res) => { resolveNewDates = res; });
    };
    const datesList = byId['log-dates-list'];
    logsCtx.logsLoadDates(datesList);
    logsCtx.logsLoadDates(datesList);
    resolveNewDates({ dates: [{ date: '2026-12-29', count: 5, sizeBytes: 512 }] });
    await new Promise(r => setImmediate(r));
    resolveOldDates({ dates: [{ date: '2026-12-01', count: 1, sizeBytes: 64 }] });
    await new Promise(r => setImmediate(r));
    assert.strictEqual(datesList.children.length, 1);
    assert.strictEqual(datesList.children[0].dataset.date, '2026-12-29', 'stale dates response must not overwrite newer dates result');
  });

  // 13. P0-1 回归：自定义下拉全局函数全站仅在 web/static/app.js 定义一次，防止后加载脚本静默覆写
  await test('custom-select globals are uniquely defined in web/static/app.js without shadow overrides', () => {
    const guardedSymbols = [
      'renderCustomSelectHtml',
      'toggleCustomSelect',
      'selectCustomOption',
      'selectCustomOptionEl',
      'closeAllCustomSelects',
      'syncCustomSelect',
      'rebuildCustomSelectOptions',
    ];
    const declRe = new RegExp(
      '(?:^|[;{\\s])(?:function\\s+(' + guardedSymbols.join('|') + ')\\s*\\(|(?:window\\.)?(' + guardedSymbols.join('|') + ')\\s*=\\s*function\\s*\\()',
      'gm'
    );
    const defsBySymbol = Object.fromEntries(guardedSymbols.map(s => [s, []]));
    const roots = [
      path.join(ROOT, 'web/static'),
      path.join(ROOT, 'web/playground/static-pg'),
    ];
    const walk = (dir) => {
      for (const ent of fs.readdirSync(dir, { withFileTypes: true })) {
        const full = path.join(dir, ent.name);
        if (ent.isDirectory()) {
          if (ent.name === 'vendor') continue;
          walk(full);
          continue;
        }
        if (!ent.name.endsWith('.js') || ent.name.endsWith('.test.js')) continue;
        const rel = path.normalize(path.relative(ROOT, full));
        const src = fs.readFileSync(full, 'utf8');
        // 去掉单行注释与块注释内容，避免注释误匹配
        const stripped = src.replace(/\/\*[\s\S]*?\*\//g, '').replace(/(^|[^:])\/\/.*$/gm, '$1');
        let m;
        declRe.lastIndex = 0;
        while ((m = declRe.exec(stripped)) !== null) {
          const sym = m[1] || m[2];
          if (sym) defsBySymbol[sym].push(rel);
        }
      }
    };
    roots.forEach(walk);
    const expectedFile = path.normalize('web/static/app.js');
    for (const sym of guardedSymbols) {
      assert.deepStrictEqual(
        defsBySymbol[sym],
        [expectedFile],
        `Symbol ${sym} must be defined exactly once in ${expectedFile}, found: ${JSON.stringify(defsBySymbol[sym])}`
      );
    }
  });

  console.log(`\nmonitor-trace-audit.test.js: all ${passed} checks passed`);
}

run().catch((err) => {
  console.error(err);
  process.exit(1);
});
