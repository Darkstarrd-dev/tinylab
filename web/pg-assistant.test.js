// web/pg-assistant.test.js — VM unit tests for Playground Normal-mode Assistant UI.
'use strict';

const fs = require('fs');
const path = require('path');
const vm = require('vm');
const assert = require('assert');

function read(rel) {
  return fs.readFileSync(path.join(__dirname, '..', rel), 'utf8');
}

function makeSandbox() {
  const elements = {};
  function makeEl(id) {
    return {
      id,
      innerHTML: '',
      textContent: '',
      value: '',
      style: {},
      classList: {
        _set: new Set(),
        toggle(c, v) { if (v) this._set.add(c); else this._set.delete(c); },
        contains(c) { return this._set.has(c); },
      },
      addEventListener() {},
      querySelector() { return null; },
      querySelectorAll() { return []; },
    };
  }
  elements['pg-side'] = makeEl('pg-side');
  elements['pg-panes'] = makeEl('pg-panes');
  elements['pg-messages-0'] = makeEl('pg-messages-0');
  elements['pg-ast-cap-pill'] = makeEl('pg-ast-cap-pill');
  elements['pg-main-inner'] = makeEl('pg-main-inner');
  elements['pg-inputbar'] = makeEl('pg-inputbar');

  const sandbox = {
    console,
    setTimeout,
    clearTimeout,
    Date,
    JSON,
    Math,
    Array,
    Object,
    String,
    Number,
    Boolean,
    Promise,
    encodeURIComponent,
    AbortController: class { abort() {} },
    document: {
      getElementById: (id) => elements[id] || null,
      querySelector: () => makeEl('layout'),
    },
    pgState: {
      mode: 'normal',
      splitCount: 2,
      activeWin: 1,
      modeSplitCounts: { normal: 2, search: 2, image: 1, autochat: 2 },
      windows: [
        { config: { model: 'openai/gpt-4o', stream: true, imageUrls: [] }, parameterEnabled: {}, messages: [], sseEvents: [], streaming: false },
        { config: { model: 'openai/gpt-4o-mini', stream: true, imageUrls: [] }, parameterEnabled: {}, messages: [], sseEvents: [], streaming: false },
      ],
      models: [{ id: 'openai/gpt-4o', kind: 'text' }],
      autoChat: { enabled: false, director: {} },
      assistant: {
        enabled: false, savedSplitCount: 1, sessionId: '', activeRunId: '',
        abortCtrl: null, running: false, capabilities: null, activeDomains: [], messages: [], renderTimer: null,
      },
    },
    makeWin: () => ({ config: { model: '', stream: true, imageUrls: [] }, parameterEnabled: {}, messages: [], sseEvents: [], streaming: false }),
    pgWin: () => sandbox.pgState.windows[sandbox.pgState.activeWin],
    pgWinAt: (i) => sandbox.pgState.windows[i],
    pgEscapeHtml: (s) => String(s == null ? '' : s).replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;').replace(/"/g,'&quot;').replace(/'/g,'&#39;'),
    pgEscapeAttr: (s) => String(s == null ? '' : s).replace(/&/g,'&amp;').replace(/"/g,'&quot;').replace(/'/g,'&#39;').replace(/</g,'&lt;').replace(/>/g,'&gt;'),
    pgT: (k, args) => {
      let s = k;
      if (Array.isArray(args)) args.forEach((a, i) => { s += ':' + a; });
      return s;
    },
    pgRenderMarkdown: (s) => '<p>' + sandbox.pgEscapeHtml(s) + '</p>',
    pgHighlight: () => {},
    pgPostProcessCode: () => {},
    pgScrollBottom: () => {},
    pgFormatDuration: (ms) => ms + 'ms',
    pgToast: () => {},
    pgIsGenerating: () => !!(sandbox.pgState.assistant && sandbox.pgState.assistant.running),
    pgAnyWindowHasModel: () => true,
    pgRenderCustomSelect: () => '<select></select>',
    pgGetTextProtocol: () => 'openai-compat',
    pgPresetButton: () => '',
    pgSchedulePreview: () => {},
    pgRenderDebugContent: () => {},
    pgRenderReqLeft: () => {},
    pgStopReqLeftPolling: () => {},
    pgRenderMessages: () => {},
    pgSave: () => {},
    pgRenderDebug: () => {},
    pgGetImageSubmitCount: () => 1,
    pgGetImageConcurrency: () => 1,
    PG_ICON_RESET: 'R',
    PG_ICON_DELETE: 'D',
    PG_ICON_DEBUG: 'B',
    PG_ICON_COPY: 'C',
    apiGet: () => Promise.resolve({
      totalTools: 44,
      totalResources: 10,
      defaultStrategy: 'hybrid',
      defaultPolicy: 'tiered',
      domains: [{ name: 'availability', toolCount: 1 }],
      tools: [{ name: 'availability_overview', domain: 'availability', risk: 'read', coreDirect: true }],
    }),
    apiPost: () => Promise.resolve({ ok: true }),
    apiDelete: () => Promise.resolve({ ok: true }),
    elements,
  };
  sandbox.window = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(read('web/playground/static-pg/playground/pg-assistant.js'), sandbox);
  vm.runInContext(read('web/playground/static-pg/playground/pg-ui.js'), sandbox);
  return sandbox;
}

// 1. Toggle ON forces single window, hides split row & keeps only Select Model below Window Setup.
{
  const sb = makeSandbox();
  sb.pgRenderSidebar();
  assert(sb.elements['pg-side'].innerHTML.includes('pg-assistant-toggle'), 'Normal sidebar must render Assistant toggle');
  assert(sb.elements['pg-side'].innerHTML.includes('pgParams'), 'Normal sidebar without Assistant shows Parameters');

  sb.pgAssistantToggle(true);
  assert.strictEqual(sb.pgIsAssistantMode(), true);
  assert.strictEqual(sb.pgState.splitCount, 1, 'Assistant ON must force splitCount = 1');
  assert.strictEqual(sb.pgState.activeWin, 0, 'Assistant ON must force activeWin = 0');
  const sideHtml = sb.elements['pg-side'].innerHTML;
  assert(sideHtml.includes('pgSelectModel'), 'Assistant ON must keep Select Model panel');
  assert(!sideHtml.includes('pg-winbar-row'), 'Assistant ON must hide 1-4 window split row');
  assert(!sideHtml.includes('pgParams'), 'Assistant ON must hide Parameters panel');
  assert(!sideHtml.includes('pgSystemPrompt'), 'Assistant ON must hide System Prompt panel');
  assert(!sideHtml.includes('pgCustomEndpoint'), 'Assistant ON must hide Custom Endpoint panel');
  assert(!sideHtml.includes('pgCustomBody'), 'Assistant ON must hide Custom Body panel');
  assert(!sideHtml.includes('pgDebug'), 'Assistant ON must hide Debug panel');

  // Split count switch is locked while Assistant is ON.
  sb.pgSetSplitCount(3);
  assert.strictEqual(sb.pgState.splitCount, 1, 'pgSetSplitCount must be locked while Assistant is ON');

  // Toggle OFF restores prior split count & full sidebar.
  sb.pgAssistantToggle(false);
  assert.strictEqual(sb.pgIsAssistantMode(), false);
  assert.strictEqual(sb.pgState.splitCount, 2, 'Assistant OFF must restore saved splitCount');
  assert(sb.elements['pg-side'].innerHTML.includes('pgParams'), 'Assistant OFF restores Parameters panel');
  console.log('PASS 1: Normal Assistant toggle, single-window lock & sidebar trimming');
}

// 2. SSE event handling: tool_call_start -> approval_required -> approval_resolved -> tool_call_result -> run_done + XSS escaping.
{
  const sb = makeSandbox();
  sb.pgAssistantToggle(true);
  sb.pgState.assistant.messages.push({
    role: 'assistant', content: '', thinking: '', steps: [], status: 'loading', startedAt: Date.now(),
  });
  const emit = (ev) => sb.pgAssistantConsumeSSEFrame('event: ' + ev.type + '\ndata: ' + JSON.stringify(ev), 0);

  emit({ type: 'run_start', runId: 'run-1', sessionId: 'sess-1', data: { activeDomains: ['combos'] } });
  emit({ type: 'thinking_delta', runId: 'run-1', sessionId: 'sess-1', data: { delta: 'checking' } });
  emit({
    type: 'tool_call_start', runId: 'run-1', sessionId: 'sess-1',
    data: { callId: 'c1', name: 'combo_delete', domain: 'combos', risk: 'destructive', arguments: { id: '"><img src=x onerror=alert(1)>' } },
  });
  emit({
    type: 'approval_required', runId: 'run-1', sessionId: 'sess-1',
    data: { approvalId: 'apr-1', callId: 'c1', name: 'combo_delete', risk: 'destructive', summary: 'Delete <script>bad()</script>' },
  });

  const htmlPending = sb.elements['pg-messages-0'].innerHTML;
  assert(htmlPending.includes('data-ast-action="approve"'), 'Pending approval must render Approve button');
  assert(htmlPending.includes('data-ast-action="reject"'), 'Pending approval must render Reject button');
  assert(!htmlPending.includes('<script>bad()</script>'), 'Approval summary must be HTML-escaped');
  assert(!htmlPending.includes('<img src=x onerror=alert(1)>'), 'Tool arguments must be HTML-escaped');

  emit({ type: 'approval_resolved', runId: 'run-1', sessionId: 'sess-1', data: { callId: 'c1', approved: false, reason: 'nope' } });
  emit({ type: 'tool_call_result', runId: 'run-1', sessionId: 'sess-1', data: { callId: 'c1', ok: false, rejected: true, result: { ok: false, rejected: true } } });
  emit({ type: 'text_delta', runId: 'run-1', sessionId: 'sess-1', data: { delta: 'Canceled.' } });
  emit({ type: 'run_done', runId: 'run-1', sessionId: 'sess-1', data: { status: 'completed', durationMs: 42 } });

  const msg = sb.pgState.assistant.messages[0];
  assert.strictEqual(msg.status, 'complete');
  assert.strictEqual(msg.content, 'Canceled.');
  assert.strictEqual(msg.steps[0].status, 'rejected');
  console.log('PASS 2: SSE tool timeline, approval card state machine & XSS escaping');
}

console.log('ALL pg-assistant tests passed.');
