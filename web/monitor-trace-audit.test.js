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
      truncatedBytes: 64,
      totalBytes: 2048,
    });
    assert.ok(formatted.includes('64/2048'), 'missing truncation header');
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
      truncatedBytes: 32,
      totalBytes: 1000,
    });
    assert.ok(fmt.includes('32 / 1000'), 'logsFormatBody must include truncation notice');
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

  console.log(`\nmonitor-trace-audit.test.js: all ${passed} checks passed`);
}

run().catch((err) => {
  console.error(err);
  process.exit(1);
});
