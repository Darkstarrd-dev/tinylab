'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function loadPetEngine() {
  const src = fs.readFileSync(path.join(__dirname, 'static/pet/pet-engine.js'), 'utf8');
  const sb = {
    console, Math, Number, Array, Object, String, Boolean, Date, Map,
    Uint8Array, Uint8ClampedArray, encodeURIComponent, JSON, Promise,
    setTimeout, clearTimeout,
  };
  sb.window = sb;
  sb.globalThis = sb;
  vm.createContext(sb);
  vm.runInContext(src, sb, { filename: 'pet-engine.js' });
  return sb.TinyLabPet;
}

function loadPetChat() {
  const src = fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.js'), 'utf8');
  const sb = {
    console, Math, Number, Array, Object, String, Boolean, Date, Map, JSON, Promise,
    setTimeout, clearTimeout, encodeURIComponent,
  };
  sb.window = sb;
  sb.globalThis = sb;
  vm.createContext(sb);
  vm.runInContext(src, sb, { filename: 'pet-chat.js' });
  return sb.PetChat;
}

test('pickPetChatCornerPosition picks all 4 corners and clamps cleanly inside bounds', () => {
  const Pet = loadPetEngine();
  const dlg = { left: 200, top: 100, width: 800, height: 600 };
  const bounds = { left: 0, top: 64, width: 1280, height: 720 };

  const tl = Pet.pickPetChatCornerPosition(dlg, 140, bounds, () => 0.05);
  const tr = Pet.pickPetChatCornerPosition(dlg, 140, bounds, () => 0.30);
  const bl = Pet.pickPetChatCornerPosition(dlg, 140, bounds, () => 0.60);
  const br = Pet.pickPetChatCornerPosition(dlg, 140, bounds, () => 0.95);

  assert.equal(tl.corner, 'top-left');
  assert.equal(tr.corner, 'top-right');
  assert.equal(bl.corner, 'bottom-left');
  assert.equal(br.corner, 'bottom-right');

  for (const pt of [tl, tr, bl, br]) {
    assert.ok(pt.x >= bounds.left && pt.x + 140 <= bounds.left + bounds.width, `x out of bounds: ${JSON.stringify(pt)}`);
    assert.ok(pt.y >= bounds.top && pt.y + 140 <= bounds.top + bounds.height, `y out of bounds: ${JSON.stringify(pt)}`);
  }

  // 极端小视口不越界
  const clamped = Pet.pickPetChatCornerPosition({ left: 0, top: 0, width: 1280, height: 720 }, 180, bounds, () => 0.99);
  assert.ok(clamped.x >= 0 && clamped.x + 180 <= 1280);
  assert.ok(clamped.y >= 64 && clamped.y + 180 <= 784);
});

test('pet-chat z-index ladder strictly stays below security overlays', () => {
  const chatCSS = fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.css'), 'utf8');
  const mainCSS = fs.readFileSync(path.join(__dirname, 'static/style.css'), 'utf8');
  const settingsCSS = fs.readFileSync(path.join(__dirname, 'static/style-settings.css'), 'utf8');

  const getZ = (css, re, label) => {
    const m = css.match(re);
    assert.ok(m, `missing z-index for ${label}`);
    return Number(m[1]);
  };

  const zChat = getZ(chatCSS, /\.pet-chat-modal-overlay\s*\{[^}]*z-index\s*:\s*(\d+)/, '.pet-chat-modal-overlay');
  const zDocked = getZ(mainCSS, /\.pet-overlay-root\.pet-chat-docked\s*\{[^}]*z-index\s*:\s*(\d+)/, '.pet-overlay-root.pet-chat-docked');
  const zPicker = getZ(settingsCSS, /\.pet-model-picker-overlay\s*\{[^}]*z-index\s*:\s*(\d+)/, '.pet-model-picker-overlay');
  const zLogin = getZ(settingsCSS, /\.login-overlay\s*\{[^}]*z-index\s*:\s*(\d+)/, '.login-overlay');

  assert.ok(zChat > 50, 'chat modal must sit above #modal-overlay (50)');
  assert.ok(zDocked > zChat, 'docked pet must sit above chat modal so double-click can close it');
  assert.ok(zPicker > zDocked, 'model picker must sit above docked pet & chat modal');
  assert.ok(zPicker < zLogin, 'all pet overlays must stay strictly below #login-overlay (9999)');
});

test('pet-chat hydrates flat LLMMessage history into tool step cards and escapes XSS', () => {
  const chat = loadPetChat();
  const hydrated = chat.hydrateMessages([
    { role: 'user', content: '打开监控页面 <script>alert(1)</script>' },
    {
      role: 'assistant',
      content: '好的 **已切换**',
      reasoning: '先调用 ui_navigate',
      toolCalls: [
        { id: 'c1', type: 'function', function: { name: 'ui_navigate', arguments: '{"page":"monitor"}' } },
      ],
    },
    {
      role: 'tool',
      toolCallId: 'c1',
      name: 'ui_navigate',
      content: JSON.stringify({ ok: true, data: { page: 'monitor' }, metadata: { durationMs: 42 } }),
    },
  ]);

  assert.equal(hydrated.length, 2);
  assert.equal(hydrated[1].steps.length, 1);
  assert.equal(hydrated[1].steps[0].name, 'ui_navigate');
  assert.equal(hydrated[1].steps[0].status, 'ok');
  assert.equal(hydrated[1].steps[0].durationMs, 42);

  const safeHtml = chat.renderSafeMarkdown('<img src=x onerror=alert(1)> **bold** `code`');
  assert.ok(!safeHtml.includes('<img'), 'raw HTML must be escaped');
  assert.ok(safeHtml.includes('<strong>bold</strong>'));
  assert.ok(safeHtml.includes('<code>code</code>'));
});

test('pet-chat SSE reducer tracks thinking, tool steps, inline approval, and ui_navigate hint', () => {
  const chat = loadPetChat();
  const st = chat.getState();
  st.messages = [{ role: 'assistant', content: '', thinking: '', steps: [], status: 'loading' }];

  const emit = (ev) => chat.consumeSSEFrame('event: ' + ev.type + '\ndata: ' + JSON.stringify(ev), 0);
  emit({ type: 'run_start', runId: 'r1', sessionId: 's1', data: { activeDomains: ['ui'] } });
  emit({ type: 'thinking_delta', data: { delta: '思考中' } });
  emit({ type: 'tool_call_start', data: { callId: 'c1', name: 'ui_navigate', domain: 'ui', risk: 'write', arguments: { page: 'monitor' } } });
  emit({ type: 'approval_required', runId: 'r1', data: { callId: 'c1', approvalId: 'a1', summary: '切换页面', risk: 'write' } });
  assert.equal(st.messages[0].steps[0].status, 'awaiting_approval');
  emit({ type: 'approval_resolved', data: { callId: 'c1', approvalId: 'a1', approved: true } });
  emit({ type: 'tool_call_result', data: { callId: 'c1', ok: true, durationMs: 18, result: { ok: true } } });
  assert.equal(st.messages[0].steps[0].status, 'ok');
  assert.ok(st.uiChangedHint.length > 0, 'ui_navigate success must set UI changed hint');
  emit({ type: 'text_delta', data: { delta: '完成' } });
  emit({ type: 'run_done', data: { status: 'completed', durationMs: 100 } });
  assert.equal(st.messages[0].content, '完成');
  assert.equal(st.messages[0].status, 'complete');
  assert.equal(st.running, false);
});

test('pet-chat is loaded in both index.html and index-nopg.html with zero Playground dependency', () => {
  const idx = fs.readFileSync(path.join(__dirname, 'static/index.html'), 'utf8');
  const nopg = fs.readFileSync(path.join(__dirname, 'static/index-nopg.html'), 'utf8');
  const chatSrc = fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.js'), 'utf8');

  for (const [name, html] of [['index.html', idx], ['index-nopg.html', nopg]]) {
    assert.ok(html.includes('/pet/pet-chat.css'), `${name} must load pet-chat.css`);
    assert.ok(html.includes('/pet/pet-chat.js'), `${name} must load pet-chat.js`);
    assert.ok(!html.includes('pg-assistant.js'), `${name} must not load pg-assistant.js`);
  }
  assert.ok(!/\bpgState\b|\bpgRender|\bpgIsAssistantMode\b/.test(chatSrc), 'pet-chat.js must not reference Playground globals');
});

test('toast z-index sits above docked pet context menu and strictly below security layers', () => {
  const mainCSS = fs.readFileSync(path.join(__dirname, 'static/style.css'), 'utf8');
  const m = mainCSS.match(/--z-toast\s*:\s*(\d+)/);
  assert.ok(m, '--z-toast must be declared');
  const zToast = Number(m[1]);
  assert.ok(zToast > 9600, `z-toast ${zToast} must sit above .pet-context-menu.pet-chat-docked-menu (9600)`);
  assert.ok(zToast < 9999, `z-toast ${zToast} must stay strictly below #login-overlay (9999)`);
});

test('renderSafeMarkdown handles CRLF, protects inline code from bold parsing, and resists sentinel collisions', () => {
  const chat = loadPetChat();
  const out = chat.renderSafeMarkdown('line1\r\n`**not-bold**` and **bold**\r\n@@PET_CODE_0@@');
  assert.ok(out.includes('<code>**not-bold**</code>'), `inline code altered: ${out}`);
  assert.ok(out.includes('<strong>bold</strong>'));
  assert.ok(out.includes('@@PET_CODE_0@@'));
  assert.ok(out.includes('<br>'));
});

test('pet-chat runSeq and loadSeq isolate stale abort/fetch callbacks', async () => {
  const fetchQueue = [];
  const src = fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.js'), 'utf8');
  const sb = {
    console, Math, Number, Array, Object, String, Boolean, Date, Map, JSON, Promise,
    setTimeout, clearTimeout, encodeURIComponent,
    AbortController: class { constructor() { this.signal = {}; } abort() {} },
    fetch: (url) => new Promise((resolve, reject) => { fetchQueue.push({ url, resolve, reject }); }),
    apiGet: (url) => new Promise((resolve, reject) => { fetchQueue.push({ url, resolve, reject }); }),
  };
  sb.window = sb;
  sb.globalThis = sb;
  vm.createContext(sb);
  vm.runInContext(src, sb, { filename: 'pet-chat.js' });
  const chat = sb.PetChat;
  const st = chat.getState();
  st.configuredModel = 'alpha/gpt-4o';

  // 1. 旧 run 被 stop 后再启动新 run，旧 run 晚到的 AbortError 不得破坏新 run 状态
  chat.sendMessage('first');
  const run1 = fetchQueue.shift();
  chat.stopRun();
  chat.sendMessage('second');
  const run2 = fetchQueue.shift();
  assert.equal(st.running, true);
  run1.reject(Object.assign(new Error('aborted'), { name: 'AbortError' }));
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(st.running, true, 'stale run1 AbortError must not clear active run2');
  assert.ok(run2);

  // 2. 连续切换会话 A -> B，A 晚返回不得覆盖 B
  chat.stopRun();
  const pA = chat.loadSession('sess-A');
  const reqA = fetchQueue.shift();
  const pB = chat.loadSession('sess-B');
  const reqB = fetchQueue.shift();
  reqB.resolve({ id: 'sess-B', messages: [{ role: 'user', content: 'from B' }] });
  await pB;
  assert.equal(st.sessionId, 'sess-B');
  reqA.resolve({ id: 'sess-A', messages: [{ role: 'user', content: 'from A' }] });
  await pA;
  assert.equal(st.sessionId, 'sess-B', 'stale session A load must not overwrite session B');
});
