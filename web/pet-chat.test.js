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

  const zChat = getZ(chatCSS, /\.pet-chat-window\s*\{[^}]*z-index\s*:\s*(\d+)/, '.pet-chat-window');
  const zDocked = getZ(mainCSS, /\.pet-overlay-root\.pet-chat-docked\s*\{[^}]*z-index\s*:\s*(\d+)/, '.pet-overlay-root.pet-chat-docked');
  const zCaps = getZ(chatCSS, /\.pet-chat-caps-overlay\s*\{[^}]*z-index\s*:\s*(\d+)/, '.pet-chat-caps-overlay');
  const zLog = getZ(chatCSS, /\.pet-chat-log-overlay\s*\{[^}]*z-index\s*:\s*(\d+)/, '.pet-chat-log-overlay');
  const zLightbox = getZ(chatCSS, /\.pet-chat-lightbox\s*\{[^}]*z-index\s*:\s*(\d+)/, '.pet-chat-lightbox');
  const zAdvConfirm = getZ(chatCSS, /\.pet-chat-adv-confirm-overlay\s*\{[^}]*z-index\s*:\s*(\d+)/, '.pet-chat-adv-confirm-overlay');
  const zPicker = getZ(settingsCSS, /\.pet-model-picker-overlay\s*\{[^}]*z-index\s*:\s*(\d+)/, '.pet-model-picker-overlay');
  const zLogin = getZ(settingsCSS, /\.login-overlay\s*\{[^}]*z-index\s*:\s*(\d+)/, '.login-overlay');

  assert.ok(zChat > 1200, 'floating chat window must sit above .pet-context-menu (1200)');
  assert.ok(zDocked > zChat, 'docked pet must sit above chat window so double-click can close it');
  assert.ok(zCaps > zDocked, 'caps overlay must sit above docked pet');
  assert.ok(zLog > zCaps, 'log overlay must sit above caps overlay');
  assert.ok(zLightbox > zLog, 'lightbox must sit above log overlay');
  assert.ok(zAdvConfirm > zLightbox, 'advanced confirm overlay must sit above lightbox');
  assert.ok(zPicker > zAdvConfirm, 'model picker must sit above advanced confirm overlay');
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
    assert.ok(html.includes('/vendor/pg-highlight-theme.css'), `${name} must load pg-highlight-theme.css`);
    assert.ok(html.includes('/vendor/katex.min.css'), `${name} must load katex.min.css`);
    assert.ok(html.includes('/md-render.js'), `${name} must load md-render.js`);
    assert.ok(html.includes('/pet/pet-chat.css'), `${name} must load pet-chat.css`);
    assert.ok(html.includes('/pet/pet-chat.js'), `${name} must load pet-chat.js`);
    assert.ok(html.indexOf('/md-render.js') < html.indexOf('/pet/pet-chat.js'), `${name} must load md-render.js before pet-chat.js`);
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

function loadRichPetChat(opts = {}) {
  const sb = {
    console, Math, Number, Array, Object, String, Boolean, Date, Map, Set, RegExp, URL, JSON, Promise,
    setTimeout, clearTimeout, encodeURIComponent,
  };
  sb.window = sb;
  sb.globalThis = sb;
  sb.self = sb;
  vm.createContext(sb);
  vm.runInContext(fs.readFileSync(path.join(__dirname, 'static/core-util.js'), 'utf8'), sb, { filename: 'core-util.js' });
  vm.runInContext(fs.readFileSync(path.join(__dirname, 'static/vendor/katex.min.js'), 'utf8'), sb, { filename: 'katex.min.js' });
  vm.runInContext(fs.readFileSync(path.join(__dirname, 'static/vendor/marked.min.js'), 'utf8'), sb, { filename: 'marked.min.js' });
  vm.runInContext(fs.readFileSync(path.join(__dirname, 'static/vendor/marked-katex-extension.umd.js'), 'utf8'), sb, { filename: 'marked-katex-extension.umd.js' });
  if (!opts.omitDOMPurify) {
    // 使用轻量但真实语义的 DOMPurify 测试替身（严格模拟禁止标签/属性移除，并保留 KaTeX 输出）
    if (opts.useRealPurify !== false) {
      sb.DOMPurify = {
        hooks: [],
        addHook(name, fn) { this.hooks.push({ name, fn }); },
        removeHook(name, fn) {
          if (fn) {
            const idx = this.hooks.findIndex((h) => h.name === name && h.fn === fn);
            if (idx >= 0) this.hooks.splice(idx, 1);
          } else {
            for (let i = this.hooks.length - 1; i >= 0; i--) {
              if (this.hooks[i].name === name) { this.hooks.splice(i, 1); break; }
            }
          }
        },
        sanitize(html, cfg) {
          const forbidTags = new Set((cfg && cfg.FORBID_TAGS || []).map((t) => t.toLowerCase()));
          let out = String(html || '');
          forbidTags.forEach((tag) => {
            out = out.replace(new RegExp('<' + tag + '\\b[^>]*>[\\s\\S]*?<\\/' + tag + '>', 'gi'), '');
            out = out.replace(new RegExp('<' + tag + '\\b[^>]*\\/?>', 'gi'), '');
          });
          out = out.replace(/\s+on[a-z]+\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>]+)/gi, '');
          out = out.replace(/href\s*=\s*"\s*(?:javascript|data|vbscript):[^"]*"/gi, 'href="#"');
          return out;
        },
      };
    }
  }
  vm.runInContext(fs.readFileSync(path.join(__dirname, 'static/md-render.js'), 'utf8'), sb, { filename: 'md-render.js' });
  vm.runInContext(fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.js'), 'utf8'), sb, { filename: 'pet-chat.js' });
  return sb;
}

test('md-render + pet-chat renders GFM tables, inline/display KaTeX, brackets, and blocks XSS', () => {
  const sb = loadRichPetChat();
  const chat = sb.PetChat;
  const md = sb.TinyLabMarkdown;

  // 1. GFM 表格
  const tableHtml = chat.renderSafeMarkdown('| Col A | Col B |\n| --- | --- |\n| 1 | 2 |');
  assert.ok(tableHtml.includes('<table>') && tableHtml.includes('<th>Col A</th>') && tableHtml.includes('<td>2</td>'), tableHtml);

  // 2. 行内公式 $...$ 与块级 $$...$$ 与 \(...\) 与 \[...\]
  const mathHtml = chat.renderSafeMarkdown('Inline $E=mc^2$ and \\(a+b\\)\n\n\\[\\frac{1}{2}\\]\n\n$$\nx^2 + y^2 = z^2\n$$');
  assert.ok(mathHtml.includes('katex'), `expected KaTeX output: ${mathHtml}`);
  assert.ok(mathHtml.includes('katex-display'), `expected KaTeX display output: ${mathHtml}`);

  // 3. 代码围栏内的 \[...\] 不被改写
  const bracketInCode = md.escapeBrackets('```tex\n\\[x+1\\]\n```\noutside \\[y+2\\]');
  assert.ok(bracketInCode.includes('\\[x+1\\]'), 'math inside fenced code must stay untouched');
  assert.ok(bracketInCode.includes('$$y+2$$'), 'math outside fenced code must be converted');

  // 4. XSS 防护：raw HTML / script / img onerror / javascript: / data: / 协议相对 / 编码穿越 / foreignObject / 外链图片
  assert.equal(md.safeHref('javascript:alert(1)'), '#');
  assert.equal(md.safeHref('java\tscript:alert(1)'), '#');
  assert.equal(md.safeHref('data:text/html,<script>alert(1)</script>'), '#');
  assert.equal(md.safeHref('vbscript:msgbox(1)'), '#');
  assert.equal(md.safeHref('//evil.com/x'), '#');
  assert.equal(md.safeHref('\\\\evil.com\\x'), '#');
  assert.equal(md.safeHref('/\\evil.com'), '#');
  assert.equal(md.safeHref('\\/evil.com'), '#');
  assert.equal(md.safeHref('https://example.com/ok'), 'https://example.com/ok');

  // safeMediaSrc 必须精确匹配小写 UUID v4，拒绝 %2e 编码穿越、非 UUID、query 与 hash
  assert.equal(md.safeMediaSrc('/api/assistant/media/11111111-1111-4111-8111-111111111111'), '/api/assistant/media/11111111-1111-4111-8111-111111111111');
  assert.equal(md.safeMediaSrc('/api/assistant/media/%2e%2e%2fsecret'), '');
  assert.equal(md.safeMediaSrc('/api/assistant/media/not-a-uuid'), '');
  assert.equal(md.safeMediaSrc('/api/assistant/media/11111111-1111-4111-8111-111111111111?x=1'), '');
  assert.equal(md.safeMediaSrc('/api/assistant/media/11111111-1111-4111-8111-111111111111#h'), '');

  // PURIFY_MATH_CONFIG 不得包含高危 mXSS/引用标签
  for (const banned of ['annotation-xml', 'maction', 'use', 'symbol', 'marker', 'defs']) {
    assert.ok(!md.PURIFY_MATH_CONFIG.ADD_TAGS.includes(banned), `ADD_TAGS must exclude ${banned}`);
  }

  // [P1-1] DOMPurify Hook 必须局部挂卸，渲染后全局 hooks 数组归零无污染
  assert.equal(sb.DOMPurify.hooks.length, 0, 'DOMPurify hooks must be removed immediately after render');
  const mailHtml = sb.DOMPurify.sanitize('<a href="mailto:a@b.com">x</a><svg><path style="marker-end:url(#a)"/></svg>');
  assert.ok(mailHtml.includes('mailto:a@b.com') && mailHtml.includes('marker-end:url(#a)'), 'global DOMPurify must remain unpolluted');

  // [P1-4] 美元金额不得被误解析为公式；行内代码与未闭合/波浪线围栏不被篡改
  const priceHtml = chat.renderSafeMarkdown('Price is $100 and $200 today.');
  assert.ok(!priceHtml.includes('katex'), `currency must not become KaTeX: ${priceHtml}`);
  assert.ok(priceHtml.includes('$100') && priceHtml.includes('$200'), priceHtml);

  assert.equal(md.normalizeDisplayMath('Use `$$x$$` in text'), 'Use `$$x$$` in text');
  assert.equal(md.escapeBrackets('```tex\n\\[a+b\\]'), '```tex\n\\[a+b\\]');
  assert.equal(md.escapeBrackets('~~~tex\n\\[a+b\\]\n~~~\noutside \\[c\\]'), '~~~tex\n\\[a+b\\]\n~~~\noutside $$c$$');

  // 分开渲染每类向量，避免 CommonMark 将 <script> 后的行吞入同一 HTML block
  const xssScript = chat.renderSafeMarkdown('<script>alert(1)</script>');
  assert.ok(!xssScript.includes('<script'), `script tag leaked: ${xssScript}`);
  assert.ok(xssScript.includes('&lt;script&gt;'), `script should be escaped: ${xssScript}`);

  const xssImgErr = chat.renderSafeMarkdown('<img src=x onerror=alert(1)>');
  assert.ok(!xssImgErr.includes('<img'), `raw img tag leaked: ${xssImgErr}`);

  const xssSvg = chat.renderSafeMarkdown('<svg onload=alert(1)><foreignObject>boom</foreignObject></svg>');
  assert.ok(!xssSvg.includes('<svg') && !xssSvg.includes('<foreignObject'), `raw svg/foreignObject leaked: ${xssSvg}`);

  const xssJsLink = chat.renderSafeMarkdown('[bad](javascript:alert(1))');
  assert.ok(xssJsLink.includes('href="#"') && !xssJsLink.includes('javascript:'), `javascript: link leaked: ${xssJsLink}`);

  const xssDataLink = chat.renderSafeMarkdown('[bad2](data:text/html,hi)');
  assert.ok(xssDataLink.includes('href="#"') && !xssDataLink.includes('data:text/html'), `data: link leaked: ${xssDataLink}`);

  const extImg = chat.renderSafeMarkdown('![ext](https://evil.example/probe.png)');
  assert.ok(!/<img[^>]+src="https:\/\/evil\.example/i.test(extImg), `external img tag must not render: ${extImg}`);

  const mediaImg = chat.renderSafeMarkdown('![ok](/api/assistant/media/11111111-1111-4111-8111-111111111111)');
  assert.ok(mediaImg.includes('<img src="/api/assistant/media/11111111-1111-4111-8111-111111111111"'), `same-origin media img should render: ${mediaImg}`);

  // 5. 无 DOMPurify 时必须安全降级，严禁返回未清洗 marked HTML
  const sbNoPurify = loadRichPetChat({ omitDOMPurify: true });
  const fallback = sbNoPurify.TinyLabMarkdown.render('<script>alert(1)</script> **safe** `x`');
  assert.ok(!fallback.includes('<script'), `must escape script without DOMPurify: ${fallback}`);
  assert.ok(fallback.includes('&lt;script&gt;'), `must return escaped fallback: ${fallback}`);
  assert.ok(fallback.includes('<strong>safe</strong>'), fallback);
});

test('md-render highlightAndDecorate wraps code blocks with copy button and tables with scroll container idempotently', () => {
  const sb = loadRichPetChat();
  const makeEl = (tag) => {
    const el = {
      tagName: tag.toUpperCase(),
      className: '',
      children: [],
      parentNode: null,
      attrs: {},
      innerHTML: '',
      textContent: '',
      classList: {
        contains: (c) => el.className.split(/\s+/).includes(c),
        add: (c) => { if (!el.classList.contains(c)) el.className = (el.className + ' ' + c).trim(); },
      },
      setAttribute: (k, v) => { el.attrs[k] = String(v); },
      getAttribute: (k) => el.attrs[k] || '',
      appendChild: (child) => {
        if (child.parentNode && child.parentNode.children) {
          const idx = child.parentNode.children.indexOf(child);
          if (idx >= 0) child.parentNode.children.splice(idx, 1);
        }
        child.parentNode = el;
        el.children.push(child);
      },
      insertBefore: (child, ref) => {
        child.parentNode = el;
        const idx = el.children.indexOf(ref);
        if (idx >= 0) el.children.splice(idx, 0, child);
        else el.children.push(child);
      },
      querySelector: (sel) => (sel === 'code' ? el.children.find((c) => c.tagName === 'CODE') || null : null),
    };
    return el;
  };
  const root = makeEl('div');
  const pre = makeEl('pre');
  const code = makeEl('code');
  code.className = 'language-js';
  code.textContent = 'const x = 1;';
  code.innerHTML = 'const x = 1;';
  pre.appendChild(code);
  const table = makeEl('table');
  root.appendChild(pre);
  root.appendChild(table);

  let hlCalls = 0;
  const mockDoc = { createElement: makeEl };
  root.ownerDocument = mockDoc;
  root.querySelectorAll = (sel) => {
    if (sel === 'pre') return [pre];
    if (sel === 'table') return [table];
    return [];
  };
  const mockHljs = { highlightElement: (el) => { hlCalls++; el.innerHTML = '<span>' + el.textContent + '</span>'; } };

  sb.TinyLabMarkdown.highlightAndDecorate(root, { hljs: mockHljs, copyLabel: 'Copy' });
  assert.equal(pre.parentNode.className, 'tl-code-block');
  assert.equal(pre.parentNode.children[1].className, 'tl-code-copy');
  assert.equal(table.parentNode.className, 'tl-table-wrap');
  assert.equal(hlCalls, 1);

  // 二次调用必须幂等且命中 LRU 缓存不重复高亮
  sb.TinyLabMarkdown.highlightAndDecorate(root, { hljs: mockHljs, copyLabel: 'Copy' });
  assert.equal(pre.parentNode.parentNode, root, 'must not double-wrap code block');
  assert.equal(table.parentNode.parentNode, root, 'must not double-wrap table');
  assert.equal(hlCalls, 1, 'identical code must hit FNV-1a LRU cache');
});

test('pet-chat image paste, limits, SVG rejection, image-only send, history attachments, vision hint, and lightbox Esc priority', async () => {
  const fetchQueue = [];
  const toasts = [];
  const src = fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.js'), 'utf8');
  const sb = {
    console, Math, Number, Array, Object, String, Boolean, Date, Map, JSON, Promise,
    setTimeout, clearTimeout, encodeURIComponent,
    AbortController: class { constructor() { this.signal = {}; } abort() {} },
    toast: (msg, level) => toasts.push({ msg, level }),
    fetch: (url, opts) => new Promise((resolve, reject) => { fetchQueue.push({ url, opts, resolve, reject }); }),
  };
  sb.window = sb;
  sb.globalThis = sb;
  vm.createContext(sb);
  vm.runInContext(src, sb, { filename: 'pet-chat.js' });
  const chat = sb.PetChat;
  const st = chat.getState();
  st.configuredModel = 'text/only';
  st.models = [{ id: 'text/only', capabilities: ['chat'] }];

  const pngUrl = 'data:image/png;base64,iVBORw0KGgo=';
  // 1. 纯文本粘贴不拦截
  let prevented = false;
  const txtPaste = chat.handlePasteEvent({
    clipboardData: { items: [{ kind: 'string', type: 'text/plain' }] },
    preventDefault: () => { prevented = true; },
  });
  assert.equal(txtPaste, false);
  assert.equal(prevented, false);

  // 2. 拒绝 SVG
  const svgRes = chat.addPendingImageData({ dataUrl: 'data:image/svg+xml;base64,PHN2Zz48L3N2Zz4=', name: 'evil.svg' });
  assert.equal(svgRes.ok, false);
  assert.equal(svgRes.reason, 'mime');

  // 3. 最多 4 张 + 删除
  for (let i = 0; i < 4; i++) {
    assert.equal(chat.addPendingImageData({ dataUrl: pngUrl, name: `p${i}.png` }).ok, true);
  }
  const fifth = chat.addPendingImageData({ dataUrl: pngUrl, name: 'p4.png' });
  assert.equal(fifth.ok, false);
  assert.equal(fifth.reason, 'limit');
  assert.equal(chat.isModelMissingVision('text/only'), true);
  chat.removePendingImage(0);
  assert.equal(st.pendingImages.length, 3);

  // 4. 纯图片无文字发送，且请求体带 images
  chat.sendMessage('');
  const sent = fetchQueue.shift();
  const body = JSON.parse(sent.opts.body);
  assert.equal(body.message, '');
  assert.equal(body.images.length, 3);
  assert.equal(st.messages[0].attachments.length, 3);

  // 5. 失败保留草稿
  sent.resolve({ ok: false, status: 400, text: async () => '{"error":"vision not supported"}' });
  await new Promise((r) => setTimeout(r, 15));
  assert.equal(st.pendingImages.length, 3, 'failed send must retain pending images draft');

  // 6. 历史多模态消息水合（含附件与 snake_case tool_calls）
  const hydrated = chat.hydrateMessages([
    { role: 'user', content: '', attachments: [{ mediaId: '11111111-1111-4111-8111-111111111111', mimeType: 'image/png', sizeBytes: 120 }] },
    { role: 'assistant', content: 'seen', tool_calls: [{ id: 'c1', function: { name: 'ui_navigate', arguments: '{}' } }] },
    { role: 'tool', tool_call_id: 'c1', content: '{"ok":true}' },
  ]);
  assert.equal(hydrated[0].attachments.length, 1);
  assert.equal(hydrated[1].steps[0].name, 'ui_navigate');

  // 7. Escape 优先关闭灯箱而非关闭对话 Modal，且遇到右键菜单时让渡
  st.open = true;
  let cleaned = false;
  st.lightbox = { parentNode: { removeChild: () => {} }, __cleanup: () => { cleaned = true; } };
  const escEv = { key: 'Escape', preventDefault() {}, stopImmediatePropagation() {} };
  assert.equal(chat.handleGlobalEscape(escEv), true);
  assert.equal(st.lightbox, null, 'Escape must close lightbox first');
  assert.equal(cleaned, true);
  assert.equal(st.open, true, 'chat modal must remain open when Escape closes lightbox');

  // [P2-1] 存在 .pet-context-menu 时 Escape 让渡
  sb.document = { querySelector: (sel) => (sel === '.pet-context-menu' ? {} : null), getElementById: () => null };
  assert.equal(chat.handleGlobalEscape(escEv), false, 'Escape must yield when .pet-context-menu is open');
  assert.equal(st.open, true);

  // [P2-4] 批量粘贴超额图片合并为单条 Toast，且 it.type 为空时回退读 file.type
  toasts.length = 0;
  st.pendingImages = [];
  sb.FileReader = class {
    readAsDataURL() { this.result = pngUrl; setTimeout(() => this.onload && this.onload(), 0); }
  };
  await chat.addPendingImageFiles([
    { type: 'image/png', name: '1.png', size: 10 },
    { type: 'image/png', name: '2.png', size: 10 },
    { type: 'image/png', name: '3.png', size: 10 },
    { type: 'image/png', name: '4.png', size: 10 },
    { type: 'image/png', name: '5.png', size: 10 },
    { type: 'image/png', name: '6.png', size: 10 },
  ]);
  assert.equal(st.pendingImages.length, 4);
  assert.equal(toasts.length, 1, `expected merged single limit toast, got ${JSON.stringify(toasts)}`);

  let fallbackPrevented = false;
  assert.equal(chat.handlePasteEvent({
    clipboardData: { items: [{ kind: 'file', type: '', getAsFile: () => ({ type: 'image/png', name: 'empty-type.png', size: 10 }) }] },
    preventDefault: () => { fallbackPrevented = true; },
  }), true);
  assert.equal(fallbackPrevented, true);

  // [P1-5] 独立槽位增量更新：text_delta 仅更新 body slot，不碰触 steps/approvals slot
  const bodySlot = { innerHTML: '' };
  const stepsSlot = { innerHTML: '<details open>kept</details>' };
  const approvalsSlot = { innerHTML: '<input class="pet-chat-approval-reason" value="typing">' };
  const msgNode = {
    querySelector: (sel) => {
      if (sel === '.pet-chat-body-slot') return bodySlot;
      if (sel === '.pet-chat-steps-slot') return stepsSlot;
      if (sel === '.pet-chat-approvals-slot') return approvalsSlot;
      return null;
    },
  };
  const msgBox = {
    scrollTop: 0, scrollHeight: 100, clientHeight: 100,
    querySelector: (sel) => (sel === '[data-pet-msg-idx="0"]' ? msgNode : null),
  };
  sb.document = {
    getElementById: (id) => (id === 'pet-chat-messages' ? msgBox : null),
    querySelector: () => null,
  };
  chat.getActiveWindow().refs.messages = msgBox;
  st.messages = [{ role: 'assistant', content: 'hello', thinking: '', steps: [], status: 'streaming' }];
  assert.equal(chat.updateAssistantSlots(0, { body: true }), true);
  assert.ok(bodySlot.innerHTML.includes('hello'));
  assert.equal(stepsSlot.innerHTML, '<details open>kept</details>', 'steps slot must stay untouched');
  assert.equal(approvalsSlot.innerHTML, '<input class="pet-chat-approval-reason" value="typing">', 'approvals slot must stay untouched');

  // [P2-2] stopRun 收口 streaming 消息为 complete
  st.running = true
  chat.stopRun();
  assert.equal(st.messages[0].status, 'complete');
  assert.equal(st.running, false);
});

test('pet-chat session log save, analyze, preview XSS safety, Escape priority, and async race guards', async () => {
  const apiCalls = [];
  const toasts = [];
  const elements = {};
  const createdNodes = [];
  const makeNode = (tag, id) => {
    const node = {
      tagName: (tag || 'div').toUpperCase(),
      id: id || '',
      hidden: true,
      innerHTML: '',
      textContent: '',
      placeholder: '',
      style: { display: 'none' },
      className: '',
      children: [],
      parentNode: null,
      classList: { toggle() {}, add() {}, remove() {} },
      focus() { this._focused = true; },
      addEventListener() {},
      appendChild(child) { this.children.push(child); child.parentNode = this; return child; },
      removeChild(child) {
        const idx = this.children.indexOf(child);
        if (idx >= 0) this.children.splice(idx, 1);
        child.parentNode = null;
        return child;
      },
      remove() {
        if (this.parentNode && typeof this.parentNode.removeChild === 'function') {
          this.parentNode.removeChild(this);
        }
        this._removed = true;
      },
    };
    createdNodes.push(node);
    return node;
  };
  elements['pet-chat-attached-ctx-banner'] = makeNode('div', 'pet-chat-attached-ctx-banner');
  elements['pet-chat-attached-ctx-text'] = makeNode('span', 'pet-chat-attached-ctx-text');
  elements['pet-chat-attached-preview-btn'] = makeNode('button', 'pet-chat-attached-preview-btn');
  elements['pet-chat-input'] = makeNode('textarea', 'pet-chat-input');
  elements['pet-chat-messages'] = makeNode('div', 'pet-chat-messages');
  elements['pet-chat-sessions'] = makeNode('div', 'pet-chat-sessions');
  const mockBody = makeNode('body', 'body');

  let resolveSave;
  const previewResolvers = [];
  let resolveSlowAnalyze;
  const src = fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.js'), 'utf8');
  const sb = {
    console, Math, Number, Array, Object, String, Boolean, Date, Map, Set, JSON, Promise,
    setTimeout, clearTimeout, encodeURIComponent,
    document: {
      body: mockBody,
      createElement: (tag) => makeNode(tag, ''),
      getElementById: (id) => elements[id] || null,
      querySelector: () => null,
    },
    toast: (msg, type) => toasts.push({ msg, type }),
    apiGet: (url) => {
      apiCalls.push({ method: 'GET', url });
      if (url === '/assistant/sessions') return Promise.resolve({ sessions: [] });
      if (url.includes('/log?format=markdown')) {
        if (url.includes('race-')) {
          return new Promise((resolve) => { previewResolvers.push({ url, resolve }); });
        }
        return Promise.resolve({ markdown: '---\nsessionId: src-1\n---\n<img src=x onerror=alert(1)>', partial: false });
      }
      return Promise.resolve({});
    },
    apiPost: (url, body) => {
      apiCalls.push({ method: 'POST', url, body });
      if (url.endsWith('/log/save')) {
        return new Promise((resolve) => { resolveSave = resolve; });
      }
      if (url.includes('slow-src') && url.endsWith('/analyze')) {
        return new Promise((resolve) => { resolveSlowAnalyze = resolve; });
      }
      if (url.endsWith('/analyze')) {
        return Promise.resolve({
          id: 'diag-sess-1',
          model: body.model,
          strategy: 'progressive',
          policy: 'tiered',
          title: '[Analyze #src-1] Old Chat',
          messages: [],
          attachedContext: {
            sourceSessionId: 'src-1',
            sourceModel: 'alpha/old',
            sourceTitle: 'Old Chat',
            totalRuns: 2,
            totalSteps: 4,
            totalToolCalls: 3,
            partial: false,
            truncated: false,
          },
        });
      }
      return Promise.resolve({});
    },
    fetch: async (url) => {
      apiCalls.push({ method: 'FETCH', url });
      return { ok: true, json: async () => ({}) };
    },
  };
  sb.window = sb;
  sb.globalThis = sb;
  vm.createContext(sb);
  vm.runInContext(src, sb, { filename: 'pet-chat.js' });
  const chat = sb.PetChat;
  const win = chat.getActiveWindow();
  win.refs['attached-ctx-banner'] = elements['pet-chat-attached-ctx-banner'];
  win.refs['attached-ctx-text'] = elements['pet-chat-attached-ctx-text'];
  win.refs['attached-preview-btn'] = elements['pet-chat-attached-preview-btn'];
  win.refs.input = elements['pet-chat-input'];
  win.refs.messages = elements['pet-chat-messages'];
  win.refs['session-list'] = elements['pet-chat-sessions'];
  const st = chat.getState();
  st.open = true;
  st.configuredModel = 'beta/gpt-5';

  // 1. saveSessionLog debounce (double click fires only 1 POST)
  const pSave1 = chat.saveSessionLog('src-1');
  const pSave2 = chat.saveSessionLog('src-1');
  const saveCalls = apiCalls.filter((c) => c.url.endsWith('/sessions/src-1/log/save'));
  assert.equal(saveCalls.length, 1, 'concurrent saveSessionLog clicks must be debounced');
  resolveSave({ fileName: 'session-2026-src-1.md', relativePath: 'session-logs/session-2026-src-1.md', bytes: 123, partial: false });
  await Promise.all([pSave1, pSave2]);
  assert.ok(toasts.some((t) => t.type === 'success' && t.msg.includes('session-logs/session-2026-src-1.md')));

  // 2. analyzeSession uses current configuredModel, switches session, sets banner & placeholder, zero /runs calls
  await chat.analyzeSession('src-1');
  const analyzeCall = apiCalls.find((c) => c.url.endsWith('/sessions/src-1/analyze'));
  assert.ok(analyzeCall, 'expected POST /analyze call');
  assert.equal(analyzeCall.body.model, 'beta/gpt-5');
  assert.equal(st.sessionId, 'diag-sess-1');
  assert.equal(st.attachedContext.sourceSessionId, 'src-1');
  assert.equal(elements['pet-chat-attached-ctx-banner'].hidden, false);
  assert.ok(
    elements['pet-chat-attached-ctx-text'].textContent.includes('src1') &&
    elements['pet-chat-attached-ctx-text'].textContent.includes('alpha/old'),
    'banner text should include source session short id and model summary'
  );
  assert.ok(elements['pet-chat-input'].placeholder.length > 0);
  assert.equal(apiCalls.filter((c) => c.url.includes('/runs')).length, 0, 'analyzeSession must never auto-send /runs');

  // 3. startNewSession clears attachedContext and restores default placeholder
  const diagPlaceholder = elements['pet-chat-input'].placeholder;
  chat.startNewSession();
  assert.equal(st.attachedContext, null);
  assert.equal(elements['pet-chat-attached-ctx-banner'].hidden, true);
  assert.notEqual(elements['pet-chat-input'].placeholder, diagPlaceholder);

  // 4. openLogPreviewOverlay renders raw markdown via textContent (zero innerHTML XSS) & Escape removes logOverlay first
  await chat.openLogPreviewOverlay('src-1');
  assert.ok(st.logOverlay, 'expected st.logOverlay to be truthy');
  assert.equal(mockBody.children.length, 1, 'expected logOverlay mounted in body');
  const preNode = createdNodes.find((n) => n.tagName === 'PRE');
  assert.ok(preNode, 'expected <pre> element for log preview');
  assert.equal(preNode.innerHTML, '', 'log preview must never assign innerHTML');
  assert.ok(preNode.textContent.includes('<img src=x onerror=alert(1)>'));

  let prevented = false;
  const handled = chat.handleGlobalEscape({ key: 'Escape', preventDefault() { prevented = true; } });
  assert.equal(handled, true);
  assert.equal(prevented, true);
  assert.equal(st.logOverlay, null, 'Escape must close logOverlay first');
  assert.equal(mockBody.children.length, 0, 'Escape must remove logOverlay from body');
  assert.equal(st.open, true, 'chat modal must stay open when Escape closes logOverlay');

  // 5. Async race guard: rapid openLogPreviewOverlay calls must ignore stale earlier response & never mount when closed
  const pPrev1 = chat.openLogPreviewOverlay('race-1');
  const pPrev2 = chat.openLogPreviewOverlay('race-2');
  assert.equal(previewResolvers.length, 2);
  previewResolvers[1].resolve({ markdown: 'second-preview', partial: false });
  await pPrev2;
  assert.equal(mockBody.children.length, 1);
  previewResolvers[0].resolve({ markdown: 'stale-first-preview', partial: false });
  await pPrev1;
  assert.equal(mockBody.children.length, 1, 'stale preview must not mount second orphan overlay');
  chat.closeLogPreviewOverlay();
  assert.equal(mockBody.children.length, 0);

  // If modal closes while preview is in flight, response must not mount overlay
  const pPrev3 = chat.openLogPreviewOverlay('race-3');
  st.open = false;
  previewResolvers[2].resolve({ markdown: 'late-after-close', partial: false });
  await pPrev3;
  assert.equal(st.logOverlay, null);
  assert.equal(mockBody.children.length, 0);
  st.open = true;

  // 6. Async race guard: analyzeSession must not overwrite active view if user switched sessions in flight
  const pSlowAnalyze = chat.analyzeSession('slow-src');
  chat.startNewSession(); // bumps loadSeq
  st.sessionId = 'user-switched-sess';
  resolveSlowAnalyze({
    id: 'late-diag-sess',
    model: 'beta/gpt-5',
    title: 'Late Diag',
    messages: [],
    attachedContext: { sourceSessionId: 'slow-src', sourceTitle: 'Slow' },
  });
  await pSlowAnalyze;
  assert.equal(st.sessionId, 'user-switched-sess', 'stale analyzeSession response must not overwrite switched session');
});

test('pet-chat Advanced Mode toggle, first-use confirm, analysis guard, approval cards, and nonce forwarding', async () => {
  const storage = new Map();
  const toasts = [];
  const postCalls = [];
  const fetchCalls = [];
  const elements = {};
  const makeEl = (tag, id) => {
    const classes = new Set();
    const attrs = new Map();
    const listeners = {};
    return {
      tagName: (tag || 'div').toUpperCase(),
      id: id || '',
      hidden: false,
      disabled: false,
      innerHTML: '',
      textContent: '',
      value: '',
      title: '',
      className: '',
      children: [],
      parentNode: null,
      style: {
        _props: {},
        setProperty(k, v) { this._props[k] = v; },
        getPropertyValue(k) { return this._props[k] || ''; },
      },
      classList: {
        add(c) { classes.add(c); },
        remove(c) { classes.delete(c); },
        contains(c) { return classes.has(c); },
        toggle(c, force) {
          if (force === undefined) {
            if (classes.has(c)) { classes.delete(c); return false; }
            classes.add(c); return true;
          }
          if (force) classes.add(c); else classes.delete(c);
          return !!force;
        },
      },
      setAttribute(k, v) { attrs.set(k, String(v)); },
      getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
      addEventListener(ev, fn) {
        if (!listeners[ev]) listeners[ev] = [];
        listeners[ev].push(fn);
      },
      dispatch(ev, payload) {
        (listeners[ev] || []).forEach((fn) => fn(payload || {}));
      },
      appendChild(child) { this.children.push(child); child.parentNode = this; return child; },
      removeChild(child) {
        const idx = this.children.indexOf(child);
        if (idx >= 0) this.children.splice(idx, 1);
        child.parentNode = null;
        return child;
      },
      querySelector(sel) {
        if (sel === '#pet-chat-adv-confirm-ok') return this._okBtn || (this._okBtn = makeEl('button', 'pet-chat-adv-confirm-ok'));
        if (sel === '#pet-chat-adv-confirm-cancel') return this._cancelBtn || (this._cancelBtn = makeEl('button', 'pet-chat-adv-confirm-cancel'));
        if (sel === '#pet-chat-adv-confirm-close') return this._closeBtn || (this._closeBtn = makeEl('button', 'pet-chat-adv-confirm-close'));
        return null;
      },
    };
  };
  elements['pet-chat-adv-pill'] = makeEl('button', 'pet-chat-adv-pill');
  elements['pet-chat-adv-banner'] = makeEl('div', 'pet-chat-adv-banner');
  elements['pet-chat-adv-banner'].hidden = true;
  elements['pet-chat-adv-banner-text'] = makeEl('span', 'pet-chat-adv-banner-text');
  const mockBody = makeEl('body', 'body');

  const sessStorage = new Map();
  const src = fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.js'), 'utf8');
  const sb = {
    console, Math, Number, Array, Object, String, Boolean, Date, Map, Set, JSON, Promise,
    setTimeout, clearTimeout, encodeURIComponent,
    localStorage: {
      getItem: (k) => (storage.has(k) ? storage.get(k) : null),
      setItem: (k, v) => { storage.set(k, String(v)); },
    },
    sessionStorage: {
      getItem: (k) => (sessStorage.has(k) ? sessStorage.get(k) : null),
      setItem: (k, v) => { sessStorage.set(k, String(v)); },
    },
    document: {
      body: mockBody,
      createElement: (tag) => makeEl(tag, ''),
      getElementById: (id) => elements[id] || null,
      querySelector: () => null,
    },
    toast: (msg, type) => toasts.push({ msg, type }),
    apiPost: (url, body) => {
      postCalls.push({ url, body });
      return Promise.resolve({ ok: true });
    },
    fetch: (url, init) => {
      fetchCalls.push({ url, body: init && init.body ? JSON.parse(init.body) : null });
      return new Promise(() => {});
    },
  };
  sb.window = sb;
  sb.globalThis = sb;
  vm.createContext(sb);
  vm.runInContext(src, sb, { filename: 'pet-chat.js' });
  const chat = sb.PetChat;
  const win = chat.getActiveWindow();
  win.refs['adv-pill'] = elements['pet-chat-adv-pill'];
  win.refs['adv-banner'] = elements['pet-chat-adv-banner'];
  win.refs['adv-banner-text'] = elements['pet-chat-adv-banner-text'];
  const st = chat.getState();
  st.open = true;
  st.configuredModel = 'alpha/gpt-4o';

  // 1. Disabled globally: toggle blocked, pill stays disabled, banner hidden
  st.capabilities = { advancedModeAvailable: false };
  chat.updateAdvancedModeUI();
  assert.equal(elements['pet-chat-adv-pill'].disabled, true);
  assert.equal(chat.toggleAdvancedMode(), false);
  assert.equal(st.advancedMode, false);
  assert.equal(elements['pet-chat-adv-banner'].hidden, true);

  // 2. Enabled globally: first toggle opens confirmation overlay showing advancedModeShell; Escape & startNewSession close it
  st.capabilities = {
    advancedModeAvailable: true,
    advancedWorkspaceLabel: 'project-root',
    advancedModeShell: 'bash',
    defaultPolicy: 'tiered',
  };
  chat.updateAdvancedModeUI();
  assert.equal(elements['pet-chat-adv-pill'].disabled, false);
  assert.equal(chat.toggleAdvancedMode(), false);
  assert.ok(st.advConfirmOverlay, 'first-use must open confirmation overlay');
  assert.ok(st.advConfirmOverlay.el.innerHTML.includes('bash'), 'confirm modal must display advancedModeShell');
  assert.equal(mockBody.children.length, 1);

  const handled = chat.handleGlobalEscape({ key: 'Escape', preventDefault() {}, stopImmediatePropagation() {} });
  assert.equal(handled, true);
  assert.equal(st.advConfirmOverlay, null, 'Escape must close advConfirmOverlay first');
  assert.equal(st.open, true, 'chat modal must remain open when Escape closes advConfirmOverlay');
  assert.equal(st.advancedMode, false);

  // Switching to a new session also closes any open confirm overlay (Minor #4)
  chat.toggleAdvancedMode();
  assert.ok(st.advConfirmOverlay);
  chat.startNewSession();
  assert.equal(st.advConfirmOverlay, null, 'startNewSession must close advConfirmOverlay');

  // 3. Re-open and click confirm -> persists confirmation in sessionStorage, activates Advanced Mode & banner
  chat.toggleAdvancedMode();
  const ov = st.advConfirmOverlay.el;
  ov.querySelector('#pet-chat-adv-confirm-ok').dispatch('click');
  assert.equal(st.advancedMode, true);
  assert.equal(sessStorage.get('tinylab_pet_chat_adv_confirmed'), '1');
  assert.equal(storage.get('tinylab_pet_chat_adv_confirmed'), undefined, 'must use sessionStorage rather than localStorage');
  assert.equal(elements['pet-chat-adv-banner'].hidden, false);
  assert.ok(elements['pet-chat-adv-banner-text'].textContent.includes('project-root'));
  assert.ok(elements['pet-chat-adv-banner-text'].textContent.includes('bash'), 'banner must display advancedModeShell');

  // 4. sendMessage includes advancedMode: true when active
  chat.sendMessage('run check');
  assert.equal(fetchCalls.length, 1);
  assert.equal(fetchCalls[0].body.advancedMode, true);
  chat.stopRun();

  // 5. SessionLog analysis session forces Advanced Mode OFF and disables pill
  st.attachedContext = { sourceSessionId: 'diag-1' };
  chat.updateAdvancedModeUI();
  assert.equal(st.advancedMode, false);
  assert.equal(elements['pet-chat-adv-pill'].disabled, true);
  assert.equal(elements['pet-chat-adv-banner'].hidden, true);
  assert.equal(chat.toggleAdvancedMode(), false);
  st.attachedContext = null;

  // 6. Enhanced approval card renders escaped local_shell command, cwd, risk badge, and nonce
  st.messages = [{ role: 'assistant', content: '', thinking: '', steps: [], status: 'streaming' }];
  chat.consumeSSEFrame('data: ' + JSON.stringify({
    type: 'tool_call_start',
    data: { callId: 'c-sh', name: 'local_shell', domain: 'local', risk: 'destructive', arguments: { command: 'rm -rf <script>x</script>', cwd: 'sub/dir' } },
  }), 0);
  chat.consumeSSEFrame('data: ' + JSON.stringify({
    type: 'approval_required',
    runId: 'run-9',
    data: {
      callId: 'c-sh',
      approvalId: 'ap-9',
      toolName: 'local_shell',
      risk: 'destructive',
      summary: 'Run shell command',
      reason: 'Destructive <delete> operation',
      uiConfirmNonce: 'nonce-xyz-123',
      arguments: { command: 'rm -rf <script>x</script>', cwd: 'sub/dir' },
    },
  }), 0);
  const cardHtml = chat.renderApprovalCard(st.messages[0].steps[0]);
  assert.ok(cardHtml.includes('pet-chat-approval-destructive'), 'destructive class must be present');
  assert.ok(cardHtml.includes('DESTRUCTIVE'), 'risk badge must be present');
  assert.ok(cardHtml.includes('btn-danger'), 'destructive approve button must use btn-danger');
  assert.ok(cardHtml.includes('Destructive &lt;delete&gt; operation'), 'ap.reason must be rendered and HTML-escaped');
  assert.ok(cardHtml.includes('pet-chat-approval-cmd'), 'shell command block must be present');
  assert.ok(cardHtml.includes('&lt;script&gt;x&lt;/script&gt;'), 'shell command must be HTML-escaped');
  assert.ok(cardHtml.includes('sub/dir'), 'cwd must be rendered');
  assert.ok(cardHtml.includes('data-confirm-nonce="nonce-xyz-123"'), 'nonce data attribute must be rendered');

  // 7. submitApproval forwards nonce to backend
  await chat.submitApproval('run-9', 'ap-9', true, 'looks good');
  assert.equal(postCalls.length, 1);
  assert.equal(postCalls[0].url, '/assistant/runs/run-9/approvals/ap-9');
  assert.deepEqual(JSON.parse(JSON.stringify(postCalls[0].body)), { approved: true, reason: 'looks good', nonce: 'nonce-xyz-123' });
});

test('pet-chat background overlay opacity slider updates CSS vars, clears blur at 0%, persists safely, and blocks close propagation', () => {
  const storage = new Map();
  let throwStorage = false;
  const elements = {};
  const makeEl = (tag, id) => {
    const classes = new Set();
    const attrs = new Map();
    const listeners = {};
    return {
      tagName: (tag || 'div').toUpperCase(),
      id: id || '',
      hidden: false,
      disabled: false,
      innerHTML: '',
      textContent: '',
      value: '100',
      style: {
        _props: {},
        setProperty(k, v) { this._props[k] = v; },
        getPropertyValue(k) { return this._props[k] || ''; },
      },
      classList: {
        add(c) { classes.add(c); },
        remove(c) { classes.delete(c); },
        contains(c) { return classes.has(c); },
        toggle(c, force) {
          if (force) classes.add(c); else classes.delete(c);
          return !!force;
        },
      },
      setAttribute(k, v) { attrs.set(k, String(v)); },
      getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
      addEventListener(ev, fn) {
        if (!listeners[ev]) listeners[ev] = [];
        listeners[ev].push(fn);
      },
      dispatch(ev, payload) {
        (listeners[ev] || []).forEach((fn) => fn(payload || {}));
      },
    };
  };

  elements['pet-chat-modal-overlay'] = makeEl('div', 'pet-chat-modal-overlay');
  elements['pet-chat-opacity-slider'] = makeEl('input', 'pet-chat-opacity-slider');
  elements['pet-chat-opacity-val'] = makeEl('span', 'pet-chat-opacity-val');

  const src = fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.js'), 'utf8');
  const sb = {
    console, Math, Number, Array, Object, String, Boolean, Date, Map, Set, JSON, Promise,
    setTimeout, clearTimeout, encodeURIComponent,
    localStorage: {
      getItem: (k) => {
        if (throwStorage) throw new Error('SecurityError');
        return storage.has(k) ? storage.get(k) : null;
      },
      setItem: (k, v) => {
        if (throwStorage) throw new Error('QuotaExceededError');
        storage.set(k, String(v));
      },
    },
    document: {
      getElementById: (id) => elements[id] || null,
      querySelector: () => null,
    },
  };
  sb.window = sb;
  sb.globalThis = sb;
  vm.createContext(sb);
  vm.runInContext(src, sb, { filename: 'pet-chat.js' });
  const chat = sb.PetChat;
  const win = chat.getActiveWindow();
  const overlay = elements['pet-chat-modal-overlay'];
  const slider = elements['pet-chat-opacity-slider'];
  const valEl = elements['pet-chat-opacity-val'];
  win.rootEl = overlay;
  win.refs['opacity-slider'] = slider;
  win.refs['opacity-val'] = valEl;

  // 1. Default value is 100 -> alpha 0.56, blur 6px, no .is-overlay-clear
  assert.equal(chat.loadOverlayOpacity(), 100);
  const def = chat.applyOverlayOpacity(100, false);
  assert.equal(def.pct, 100);
  assert.equal(overlay.style._props['--pet-chat-overlay-alpha'], '0.56');
  assert.equal(overlay.style._props['--pet-chat-overlay-blur'], '6px');
  assert.equal(overlay.classList.contains('is-overlay-clear'), false);
  assert.equal(valEl.textContent, '100%');
  assert.equal(slider.getAttribute('aria-valuetext'), '100%');

  // 2. Mid value 50 -> alpha 0.28, blur 3px, persisted to localStorage
  chat.applyOverlayOpacity(50, true);
  assert.equal(overlay.style._props['--pet-chat-overlay-alpha'], '0.28');
  assert.equal(overlay.style._props['--pet-chat-overlay-blur'], '3px');
  assert.equal(overlay.classList.contains('is-overlay-clear'), false);
  assert.equal(storage.get('tinylab_pet_chat_overlay_opacity'), '50');
  assert.equal(chat.loadOverlayOpacity(), 50);
  assert.equal(valEl.textContent, '50%');

  // 3. Zero value 0 -> alpha 0, blur 0px, .is-overlay-clear added (removes backdrop-filter)
  chat.applyOverlayOpacity(0, true);
  assert.equal(overlay.style._props['--pet-chat-overlay-alpha'], '0');
  assert.equal(overlay.style._props['--pet-chat-overlay-blur'], '0px');
  assert.equal(overlay.classList.contains('is-overlay-clear'), true);
  assert.equal(storage.get('tinylab_pet_chat_overlay_opacity'), '0');
  assert.equal(valEl.textContent, '0%');

  // 4. Invalid / out-of-range values clamp or fall back safely to 100
  storage.set('tinylab_pet_chat_overlay_opacity', 'not-a-number');
  assert.equal(chat.loadOverlayOpacity(), 100);
  storage.set('tinylab_pet_chat_overlay_opacity', '-40');
  assert.equal(chat.loadOverlayOpacity(), 0);
  storage.set('tinylab_pet_chat_overlay_opacity', '999');
  assert.equal(chat.loadOverlayOpacity(), 100);

  // 5. Privacy mode / throwing localStorage does not crash and falls back to 100
  throwStorage = true;
  assert.equal(chat.loadOverlayOpacity(), 100);
  assert.doesNotThrow(() => chat.applyOverlayOpacity(30, true));
  assert.equal(overlay.style._props['--pet-chat-overlay-alpha'], '0.168');
  assert.equal(overlay.style._props['--pet-chat-overlay-blur'], '1.8px');
  throwStorage = false;

  // 6. CSS uses --pet-chat-overlay-alpha, --pet-chat-overlay-blur, and .is-overlay-clear { backdrop-filter: none }
  const chatCSS = fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.css'), 'utf8');
  assert.ok(chatCSS.includes('--pet-chat-overlay-alpha') || chatCSS.includes('--pet-chat-win-ratio'), 'CSS must parameterize window/overlay alpha');
  assert.ok(chatCSS.includes('--pet-chat-overlay-blur'), 'CSS must parameterize overlay blur');
  assert.ok(/\.pet-chat-window\.is-overlay-clear\s+\.pet-chat-dialog\s*\{[^}]*backdrop-filter\s*:\s*none/.test(chatCSS), 'CSS must clear backdrop-filter at 0%');

  // 7. Source binds click/mousedown/pointerdown stopPropagation on slider container, focus/drag guards, and aligned CSS classes
  assert.ok(src.includes("opacityCtrl.addEventListener('pointerdown', stopProp)"), 'slider container must stop pointerdown propagation');
  assert.ok(src.includes("opacityCtrl.addEventListener('mousedown', stopProp)"), 'slider container must stop mousedown propagation');
  assert.ok(src.includes("opacityCtrl.addEventListener('click', stopProp)"), 'slider container must stop click propagation');
  assert.ok(src.includes("ov.addEventListener('pointerdown', rec, true)"), 'confirm overlay pointerdown must listen in capture phase');
  assert.ok(src.includes("ov.addEventListener('mousedown', rec, true)"), 'confirm overlay mousedown must listen in capture phase');
  assert.ok(src.includes('pet-chat-opacity-icon'), 'opacity icon class must match CSS .pet-chat-opacity-icon');
  assert.ok(src.includes('class="pet-chat-adv-banner-text"'), 'adv banner text must carry .pet-chat-adv-banner-text');
  assert.ok(src.includes('pet-chat-adv-banner-close'), 'adv banner must provide quick-disable close button');
});

test('pet-chat secret input prompts once for risk confirmation, keeps UI redacted, and forwards allowPlaintextSecrets when confirmed', () => {
  const elements = {};
  const makeEl = (tag, id) => {
    const listeners = {};
    const children = [];
    const attrs = new Map();
    const classes = new Set();
    const node = {
      tagName: (tag || 'div').toUpperCase(),
      id: id || '',
      hidden: false,
      disabled: false,
      innerHTML: '',
      textContent: '',
      value: '',
      focus() {},
      style: { setProperty() {} },
      parentNode: null,
      children,
      classList: {
        add(c) { classes.add(c); },
        remove(c) { classes.delete(c); },
        contains(c) { return classes.has(c); },
        toggle(c, force) { if (force) classes.add(c); else classes.delete(c); return !!force; },
      },
      setAttribute(k, v) { attrs.set(k, String(v)); },
      getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
      addEventListener(ev, fn) {
        if (!listeners[ev]) listeners[ev] = [];
        listeners[ev].push(fn);
      },
      dispatch(ev, payload) {
        (listeners[ev] || []).forEach((fn) => fn(payload || {}));
      },
      appendChild(child) {
        child.parentNode = node;
        children.push(child);
        return child;
      },
      removeChild(child) {
        const idx = children.indexOf(child);
        if (idx >= 0) children.splice(idx, 1);
        child.parentNode = null;
        return child;
      },
      querySelector(sel) {
        if (!sel || !sel.startsWith('#')) return null;
        const targetId = sel.slice(1);
        if (!node._subEls) node._subEls = {};
        if (!node._subEls[targetId]) node._subEls[targetId] = makeEl('button', targetId);
        return node._subEls[targetId];
      },
    };
    return node;
  };

  const mockBody = makeEl('body', 'body');
  elements['pet-chat-input'] = makeEl('textarea', 'pet-chat-input');
  elements['pet-chat-messages'] = makeEl('div', 'pet-chat-messages');

  const fetchCalls = [];
  const src = fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.js'), 'utf8');
  const sb = {
    console, Math, Number, Array, Object, String, Boolean, Date, Map, Set, JSON, Promise,
    setTimeout, clearTimeout, encodeURIComponent,
    petResolveModel: (preferred) => ({ model: preferred || 'cloud/deepseek-v3', source: 'configured', invalidConfigured: false }),
    fetch: (url, opts) => {
      fetchCalls.push({ url, body: opts && opts.body ? JSON.parse(opts.body) : null });
      return new Promise(() => {});
    },
    document: {
      body: mockBody,
      createElement: (tag) => makeEl(tag),
      getElementById: (id) => elements[id] || null,
      querySelector: () => null,
      addEventListener: () => {},
    },
  };
  sb.window = sb;
  sb.globalThis = sb;
  vm.createContext(sb);
  vm.runInContext(src, sb, { filename: 'pet-chat.js' });

  const chat = sb.PetChat;
  const st = chat.getState();
  st.open = true;
  st.configuredModel = 'cloud/deepseek-v3';

  // 1. z-index ladder check for secret confirm overlay (9470 < 9475 < 9500)
  const chatCSS = fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.css'), 'utf8');
  const settingsCSS = fs.readFileSync(path.join(__dirname, 'static/style-settings.css'), 'utf8');
  const zAdv = Number(chatCSS.match(/\.pet-chat-adv-confirm-overlay\s*\{[^}]*z-index\s*:\s*(\d+)/)[1]);
  const zSecret = Number(chatCSS.match(/\.pet-chat-secret-confirm-overlay\s*\{[^}]*z-index\s*:\s*(\d+)/)[1]);
  const zPicker = Number(settingsCSS.match(/\.pet-model-picker-overlay\s*\{[^}]*z-index\s*:\s*(\d+)/)[1]);
  assert.ok(zSecret > zAdv && zSecret < zPicker, `secret overlay z-index (${zSecret}) must sit between advConfirm (${zAdv}) and modelPicker (${zPicker})`);

  // 2. Redaction & detection helpers
  const rawPrompt = 'https://qingniaocoding.space/v1 sk-qingniao1234567890 添加并配置provider 缩写qn';
  assert.equal(chat.hasSensitiveSecrets(rawPrompt), true);
  assert.equal(chat.redactTextForDisplay(rawPrompt), 'https://qingniaocoding.space/v1 sk-****** 添加并配置provider 缩写qn');
  assert.equal(chat.hasSensitiveSecrets('https://qingniaocoding.space/v1 sk-****** 已脱敏'), false);
  assert.equal(chat.hasSensitiveSecrets('普通对话内容'), false);

  // 3. Sending a prompt with sk- opens confirmation modal without sending yet; Escape cancels and preserves draft
  elements['pet-chat-input'].value = rawPrompt;
  chat.sendMessage(rawPrompt);
  assert.equal(fetchCalls.length, 0, 'must wait for user confirmation before sending');
  assert.ok(st.secretConfirmOverlay, 'secret confirmation overlay must open');
  assert.ok(st.secretConfirmOverlay.el.innerHTML.includes('cloud/deepseek-v3'), 'modal must display current model');
  assert.equal(elements['pet-chat-input'].value, rawPrompt, 'draft must stay intact while awaiting confirmation');

  const escHandled = chat.handleGlobalEscape({ key: 'Escape', preventDefault() {}, stopImmediatePropagation() {} });
  assert.equal(escHandled, true);
  assert.equal(st.secretConfirmOverlay, null, 'Escape must close secret confirmation overlay');
  assert.equal(st.open, true, 'chat modal must remain open');
  assert.equal(fetchCalls.length, 0);

  // 4. Choosing "Send Redacted Only" sends redacted message without allowPlaintextSecrets and shows redacted text in UI
  chat.sendMessage(rawPrompt);
  st.secretConfirmOverlay.el.querySelector('#pet-chat-secret-confirm-redacted').dispatch('click');
  assert.equal(fetchCalls.length, 1);
  assert.equal(fetchCalls[0].body.allowPlaintextSecrets, undefined);
  assert.equal(fetchCalls[0].body.message, 'https://qingniaocoding.space/v1 sk-****** 添加并配置provider 缩写qn', 'redacted-only choice must not send plaintext key over HTTP');
  assert.equal(st.messages[0].content, 'https://qingniaocoding.space/v1 sk-****** 添加并配置provider 缩写qn');
  assert.ok(!st.sessionTitle.includes('sk-qingniao'), 'session title must not expose plaintext key');
  assert.equal(st.plaintextSecretsConfirmed, false);
  chat.stopRun();

  // 5. Choosing "Accept Risk & Allow Secret" sends allowPlaintextSecrets: true, keeps UI redacted, and remembers for current session
  chat.sendMessage(rawPrompt);
  st.secretConfirmOverlay.el.querySelector('#pet-chat-secret-confirm-ok').dispatch('click');
  assert.equal(fetchCalls.length, 2);
  assert.equal(fetchCalls[1].body.allowPlaintextSecrets, true);
  assert.equal(fetchCalls[1].body.message, rawPrompt);
  assert.equal(st.messages[st.messages.length - 2].content, 'https://qingniaocoding.space/v1 sk-****** 添加并配置provider 缩写qn');
  assert.equal(st.plaintextSecretsConfirmed, true);
  chat.stopRun();

  // 6. Second secret message in same session does not prompt again, still shows redacted UI, and sends allowPlaintextSecrets: true
  const rawPrompt2 = '再加一个备用 key sk-backupkey9876543210';
  chat.sendMessage(rawPrompt2);
  assert.equal(st.secretConfirmOverlay, null, 'already confirmed in this session; should not prompt again');
  assert.equal(fetchCalls.length, 3);
  assert.equal(fetchCalls[2].body.allowPlaintextSecrets, true);
  assert.equal(st.messages[st.messages.length - 2].content, '再加一个备用 key sk-******');
  chat.stopRun();

  // 7. Switching model via config update resets plaintextSecretsConfirmed and forces re-confirmation
  chat.onPetConfigUpdate({ model: 'cloud/other-model' });
  assert.equal(st.plaintextSecretsConfirmed, false, 'model switch must reset plaintext secret confirmation');
  chat.sendMessage('用 AIzaSyD1234567890abcdefghij1234567890 配个 Gemini');
  assert.ok(st.secretConfirmOverlay, 'non-sk Gemini key after model switch must prompt for confirmation');
  assert.equal(fetchCalls.length, 3);
  chat.handleGlobalEscape({ key: 'Escape', preventDefault() {}, stopImmediatePropagation() {} });

  // 8. Starting a new session resets plaintextSecretsConfirmed so a fresh session prompts again
  chat.startNewSession();
  assert.equal(st.plaintextSecretsConfirmed, false);
  chat.sendMessage(rawPrompt);
  assert.ok(st.secretConfirmOverlay, 'new session must prompt again before allowing plaintext secrets');
  assert.equal(fetchCalls.length, 3);
});

test('YOLO mode prompts risk once per session, auto-approves pending and incoming approvals, and toggles off cleanly', () => {
  const src = fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.js'), 'utf8');
  const chatCSS = fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.css'), 'utf8');

  // Verify z-index ordering: advConfirm (9470) < yoloConfirm (9472) < secretConfirm (9475)
  const zAdv = Number(chatCSS.match(/\.pet-chat-adv-confirm-overlay\s*\{[^}]*z-index\s*:\s*(\d+)/)[1]);
  const zYolo = Number(chatCSS.match(/\.pet-chat-yolo-confirm-overlay\s*\{[^}]*z-index\s*:\s*(\d+)/)[1]);
  const zSecret = Number(chatCSS.match(/\.pet-chat-secret-confirm-overlay\s*\{[^}]*z-index\s*:\s*(\d+)/)[1]);
  assert.ok(zAdv < zYolo && zYolo < zSecret, `expected ${zAdv} < ${zYolo} < ${zSecret}`);

  const makeEl = (id) => {
    const listeners = {};
    const attrs = {};
    const classes = new Set();
    const el = {
      id: id || '',
      className: '',
      hidden: false,
      disabled: false,
      textContent: '',
      title: '',
      innerHTML: '',
      style: { setProperty() {} },
      parentNode: null,
      children: [],
      classList: {
        add(c) { classes.add(c); },
        remove(c) { classes.delete(c); },
        toggle(c, f) { const on = f === undefined ? !classes.has(c) : !!f; if (on) classes.add(c); else classes.delete(c); return on; },
        contains(c) { return classes.has(c); },
      },
      setAttribute(k, v) { attrs[k] = String(v); },
      getAttribute(k) { return attrs[k] || null; },
      addEventListener(ev, fn) { (listeners[ev] = listeners[ev] || []).push(fn); },
      dispatch(ev, arg) { (listeners[ev] || []).forEach((fn) => fn(arg || { target: el, preventDefault() {}, stopPropagation() {} })); },
      appendChild(child) { child.parentNode = el; el.children.push(child); return child; },
      removeChild(child) { el.children = el.children.filter((c) => c !== child); child.parentNode = null; },
      querySelector(sel) {
        if (sel.startsWith('#')) {
          const cid = sel.slice(1);
          if (!el._sub) el._sub = {};
          if (!el._sub[cid]) el._sub[cid] = makeEl(cid);
          return el._sub[cid];
        }
        return null;
      },
    };
    return el;
  };

  const els = {
    'pet-chat-yolo-pill': makeEl('pet-chat-yolo-pill'),
    'pet-chat-yolo-banner': makeEl('pet-chat-yolo-banner'),
    'pet-chat-yolo-banner-text': makeEl('pet-chat-yolo-banner-text'),
    'pet-chat-messages': makeEl('pet-chat-messages'),
  };
  const body = makeEl('body');
  const ssStore = new Map();
  const postCalls = [];
  const sb = {
    console, Math, Number, Array, Object, String, Boolean, Date, Map, JSON, Promise,
    setTimeout, clearTimeout, encodeURIComponent,
    document: {
      body,
      getElementById: (id) => els[id] || null,
      createElement: () => makeEl(''),
      addEventListener() {},
      querySelector: () => null,
    },
    sessionStorage: {
      getItem: (k) => (ssStore.has(k) ? ssStore.get(k) : null),
      setItem: (k, v) => ssStore.set(k, String(v)),
    },
    apiPost: (url, reqBody) => {
      postCalls.push({ url, body: reqBody });
      return Promise.resolve({ ok: true });
    },
  };
  sb.window = sb;
  sb.globalThis = sb;
  vm.createContext(sb);
  vm.runInContext(src, sb, { filename: 'pet-chat.js' });
  const chat = sb.PetChat;
  const win = chat.getActiveWindow();
  win.refs['yolo-pill'] = els['pet-chat-yolo-pill'];
  win.refs['yolo-banner'] = els['pet-chat-yolo-banner'];
  win.refs['yolo-banner-text'] = els['pet-chat-yolo-banner-text'];
  win.refs.messages = els['pet-chat-messages'];
  const st = chat.getState();
  st.open = true;

  // Seed an existing pending approval before enabling YOLO
  st.messages = [{
    role: 'assistant',
    content: '',
    thinking: '',
    status: 'streaming',
    steps: [{
      callId: 'c-prev',
      name: 'provider_create',
      status: 'awaiting_approval',
      approval: {
        approvalId: 'apr-prev',
        runId: 'run-prev',
        uiConfirmNonce: 'nonce-prev',
        state: 'pending',
        submitting: false,
      },
    }],
  }];

  // 1. First toggle opens risk confirmation overlay and does NOT enable yet
  assert.equal(chat.toggleYoloMode(), false);
  assert.equal(st.yoloMode, false);
  assert.ok(st.yoloConfirmOverlay, 'first YOLO toggle must open risk warning overlay');
  assert.equal(postCalls.length, 0);

  // 2. Confirming enables YOLO, persists session confirmation, and auto-approves existing pending approval
  const okBtn = st.yoloConfirmOverlay.el.querySelector('#pet-chat-yolo-confirm-ok');
  okBtn.dispatch('click');
  assert.equal(st.yoloMode, true);
  assert.equal(st.yoloConfirmOverlay, null);
  assert.equal(ssStore.get('tinylab_pet_chat_yolo_confirmed'), '1');
  assert.equal(els['pet-chat-yolo-pill'].classList.contains('is-active'), true);
  assert.equal(els['pet-chat-yolo-banner'].hidden, false);
  assert.equal(postCalls.length, 1, 'enabling YOLO must auto-approve existing pending approval');
  assert.equal(postCalls[0].url, '/assistant/runs/run-prev/approvals/apr-prev');
  assert.equal(postCalls[0].body.approved, true);
  assert.equal(postCalls[0].body.nonce, 'nonce-prev');

  // 3. Incoming approval_required SSE event while YOLO is ON auto-submits approval immediately
  const emit = (ev) => chat.consumeSSEFrame('event: ' + ev.type + '\ndata: ' + JSON.stringify(ev), 0);
  emit({ type: 'tool_call_start', runId: 'run-2', data: { callId: 'c-2', name: 'provider_delete', domain: 'providers', risk: 'destructive', arguments: { id: 'p1' } } });
  emit({ type: 'approval_required', runId: 'run-2', data: { callId: 'c-2', approvalId: 'apr-2', summary: 'Delete provider', risk: 'destructive', uiConfirmNonce: 'nonce-2' } });
  assert.equal(postCalls.length, 2, 'YOLO mode must auto-approve incoming approval_required events');
  assert.equal(postCalls[1].url, '/assistant/runs/run-2/approvals/apr-2');
  assert.equal(postCalls[1].body.approved, true);
  assert.equal(postCalls[1].body.nonce, 'nonce-2');

  // 4. Turning OFF and ON again in the same session does NOT prompt risk confirmation again
  assert.equal(chat.toggleYoloMode(), false);
  assert.equal(st.yoloMode, false);
  assert.equal(els['pet-chat-yolo-banner'].hidden, true);
  assert.equal(chat.toggleYoloMode(), true);
  assert.equal(st.yoloMode, true);
  assert.equal(st.yoloConfirmOverlay, null, 'second enable in same session must not re-prompt risk overlay');
});

test('Simple mode is icon-only with hint, toggles dialog class and localStorage without losing tool data', () => {
  const src = fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.js'), 'utf8');
  const chatCSS = fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.css'), 'utf8');

  // CSS hides steps, meta, ui-banner, and resolved approvals in simple mode while keeping thinking and body visible
  assert.ok(chatCSS.includes('.pet-chat-dialog.is-simple-mode .pet-chat-steps-slot'), 'CSS must hide tool steps in simple mode');
  assert.ok(chatCSS.includes('.pet-chat-dialog.is-simple-mode .pet-chat-meta-slot'), 'CSS must hide meta slot in simple mode');
  assert.ok(!chatCSS.includes('.pet-chat-dialog.is-simple-mode .pet-chat-thinking-slot'), 'CSS must NOT hide collapsible thinking in simple mode');
  assert.ok(!chatCSS.includes('.pet-chat-dialog.is-simple-mode .pet-chat-body-slot'), 'CSS must NOT hide reply body in simple mode');

  // Header markup has icon-only simple mode button (SVG only, no visible text) with title hint
  const btnMatch = src.match(/data-role="simple-btn"[\s\S]*?<\/button>/);
  assert.ok(btnMatch, 'simple-btn markup must exist');
  assert.ok(btnMatch[0].includes('<svg'), 'simple mode toggle must render an SVG icon');
  assert.ok(btnMatch[0].includes('title='), 'simple mode toggle must expose details via title hint');

  const classes = { dlg: new Set(), btn: new Set() };
  const attrs = {};
  const dlgEl = {
    classList: {
      toggle(c, f) { const on = f === undefined ? !classes.dlg.has(c) : !!f; if (on) classes.dlg.add(c); else classes.dlg.delete(c); return on; },
      contains(c) { return classes.dlg.has(c); },
    },
  };
  const btnEl = {
    title: '',
    classList: {
      toggle(c, f) { const on = f === undefined ? !classes.btn.has(c) : !!f; if (on) classes.btn.add(c); else classes.btn.delete(c); return on; },
      contains(c) { return classes.btn.has(c); },
    },
    setAttribute(k, v) { attrs[k] = String(v); },
  };
  const lsStore = new Map();
  const sb = {
    console, Math, Number, Array, Object, String, Boolean, Date, Map, JSON, Promise,
    setTimeout, clearTimeout, encodeURIComponent,
    document: {
      getElementById: (id) => (id === 'pet-chat-dialog' ? dlgEl : (id === 'pet-chat-simple-btn' ? btnEl : null)),
      addEventListener() {},
    },
    localStorage: {
      getItem: (k) => (lsStore.has(k) ? lsStore.get(k) : null),
      setItem: (k, v) => lsStore.set(k, String(v)),
    },
  };
  sb.window = sb;
  sb.globalThis = sb;
  vm.createContext(sb);
  vm.runInContext(src, sb, { filename: 'pet-chat.js' });
  const chat = sb.PetChat;
  const win = chat.getActiveWindow();
  win.refs.dialog = dlgEl;
  win.refs['simple-btn'] = btnEl;
  const st = chat.getState();
  st.messages = [{ role: 'assistant', thinking: 'step 1', content: 'done', steps: [{ callId: 'c1', name: 'provider_create', status: 'ok' }] }];

  assert.equal(chat.loadSimpleMode(), false);
  assert.equal(chat.toggleSimpleMode(), true);
  assert.equal(st.simpleMode, true);
  assert.equal(dlgEl.classList.contains('is-simple-mode'), true);
  assert.equal(btnEl.classList.contains('is-active'), true);
  assert.equal(attrs['aria-pressed'], 'true');
  assert.ok(btnEl.title.length > 0, 'simple mode ON must set descriptive hint');
  assert.equal(lsStore.get('tinylab_pet_chat_simple_mode'), '1');
  assert.equal(st.messages[0].steps.length, 1, 'simple mode must preserve underlying tool steps in state');

  assert.equal(chat.toggleSimpleMode(), false);
  assert.equal(st.simpleMode, false);
  assert.equal(dlgEl.classList.contains('is-simple-mode'), false);
  assert.equal(btnEl.classList.contains('is-active'), false);
  assert.equal(attrs['aria-pressed'], 'false');
  assert.equal(lsStore.get('tinylab_pet_chat_simple_mode'), '0');
});

test('pet-chat auto-refreshes active main UI page from real DOM, handles provider-detail/Free Hub/monitor, and coalesces concurrent renders', async () => {
  const src = fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.js'), 'utf8');
  const calls = [];
  let activeDom = {
    navPage: 'providers',
    providerDetail: false,
    settingsLayout: false,
    usageHeader: false,
    providerList: true,
    comboList: false,
    quotaTbody: false,
    freeHubRoot: false,
  };
  let nextRenderProvidersPromise = null;
  const pageContainer = {
    id: 'page-content',
    querySelector: (sel) => {
      if (sel === '.provider-detail') return activeDom.providerDetail ? { className: 'provider-detail' } : null;
      if (sel === '.settings-layout') return activeDom.settingsLayout ? { className: 'settings-layout' } : null;
      if (sel === '.usage-header') return activeDom.usageHeader ? { className: 'usage-header' } : null;
      return null;
    },
  };
  const sb = {
    console, Math, Number, Array, Object, String, Boolean, Date, Map, JSON, Promise,
    setTimeout: (fn) => { fn(); return 1; },
    clearTimeout: () => {},
    encodeURIComponent,
    __jethubActive: false,
    renderProviders: (c) => {
      calls.push(['renderProviders', c]);
      if (nextRenderProvidersPromise) {
        const p = nextRenderProvidersPromise;
        nextRenderProvidersPromise = null;
        return p;
      }
      return undefined;
    },
    renderEndpoint: (c) => calls.push(['renderEndpoint', c]),
    renderCombos: (c) => calls.push(['renderCombos', c]),
    renderUsage: (c) => calls.push(['renderUsage', c]),
    stopUsageRefresh: () => calls.push(['stopUsageRefresh']),
    closeConsoleStream: () => calls.push(['closeConsoleStream']),
    backToProviderList: () => calls.push(['backToProviderList']),
    renderHeaderQuickSlots: () => calls.push(['renderHeaderQuickSlots']),
    apiGet: () => Promise.resolve({ models: [], quickslots: [] }),
    document: {
      getElementById: (id) => {
        if (id === 'page-content') return pageContainer;
        if (id === 'provider-list') return activeDom.providerList ? { id } : null;
        if (id === 'combo-list') return activeDom.comboList ? { id } : null;
        if (id === 'quota-tbody') return activeDom.quotaTbody ? { id } : null;
        if (id === 'free-hub-root') return activeDom.freeHubRoot ? { id } : null;
        return null;
      },
      addEventListener() {},
      querySelector: (sel) => {
        if (sel === '.nav-item.active') return { dataset: { page: activeDom.navPage }, getAttribute: () => activeDom.navPage };
        return null;
      },
    },
  };
  sb.window = sb;
  sb.globalThis = sb;
  vm.createContext(sb);
  vm.runInContext(src, sb, { filename: 'pet-chat.js' });
  const chat = sb.PetChat;
  const st = chat.getState();
  st.messages = [{ role: 'assistant', content: '', thinking: '', steps: [], status: 'streaming' }];

  const emit = (ev) => chat.consumeSSEFrame('event: ' + ev.type + '\ndata: ' + JSON.stringify(ev), 0);

  // 1. Read-only provider_list must NOT trigger page refresh
  emit({ type: 'tool_call_start', data: { callId: 'c0', name: 'provider_list', domain: 'providers', risk: 'read' } });
  emit({ type: 'tool_call_result', data: { callId: 'c0', ok: true, result: { ok: true } } });
  assert.equal(calls.length, 0, 'read-only tool must not refresh main UI');

  // 2. Failed provider_create must NOT trigger page refresh
  emit({ type: 'tool_call_start', data: { callId: 'c1', name: 'provider_create', domain: 'providers', risk: 'write' } });
  emit({ type: 'tool_call_result', data: { callId: 'c1', ok: false, result: { ok: false } } });
  assert.equal(calls.length, 0, 'failed mutating tool must not refresh main UI');

  // 3. Successful provider_create on #provider-list triggers renderProviders + renderHeaderQuickSlots
  emit({ type: 'tool_call_start', data: { callId: 'c2', name: 'provider_create', domain: 'providers', risk: 'write' } });
  emit({ type: 'tool_call_result', data: { callId: 'c2', ok: true, result: { ok: true } } });
  assert.ok(calls.some((c) => c[0] === 'renderProviders' && c[1] === pageContainer), 'must refresh providers page');
  assert.ok(calls.some((c) => c[0] === 'renderHeaderQuickSlots'), 'must refresh header quickslots');

  // 4. Settings (.settings-layout) refreshes on provider_create and auth_password_configure
  calls.length = 0;
  activeDom = { navPage: 'endpoint', providerDetail: false, settingsLayout: true, usageHeader: false, providerList: false, comboList: false, quotaTbody: false, freeHubRoot: false };
  emit({ type: 'tool_call_start', data: { callId: 'c3', name: 'auth_password_configure', domain: 'settings', risk: 'write' } });
  emit({ type: 'tool_call_result', data: { callId: 'c3', ok: true, result: { ok: true } } });
  assert.ok(calls.some((c) => c[0] === 'renderEndpoint' && c[1] === pageContainer), 'auth_password_configure must refresh endpoint/settings page');

  // 5. From Settings (.nav-item.active = endpoint) into Provider detail (.provider-detail): must call renderProviders, NOT renderEndpoint
  calls.length = 0;
  activeDom = { navPage: 'endpoint', providerDetail: true, settingsLayout: false, usageHeader: false, providerList: false, comboList: false, quotaTbody: false, freeHubRoot: false };
  assert.equal(chat.getActiveMainPage(), 'provider-detail');
  emit({ type: 'tool_call_start', data: { callId: 'c4', name: 'key_add', domain: 'providers', risk: 'write' } });
  emit({ type: 'tool_call_result', data: { callId: 'c4', ok: true, result: { ok: true } } });
  assert.ok(calls.some((c) => c[0] === 'renderProviders'), 'provider-detail must refresh via renderProviders');
  assert.ok(!calls.some((c) => c[0] === 'renderEndpoint'), 'provider-detail must NOT be kicked back to renderEndpoint');

  // 6. Deleting current Provider while on .provider-detail calls backToProviderList() if detail disappears after render
  calls.length = 0;
  let resolveDeleteRender;
  nextRenderProvidersPromise = new Promise((r) => { resolveDeleteRender = r; });
  emit({ type: 'tool_call_start', data: { callId: 'c5', name: 'provider_delete', domain: 'providers', risk: 'destructive' } });
  emit({ type: 'tool_call_result', data: { callId: 'c5', ok: true, result: { ok: true } } });
  activeDom.providerDetail = false;
  resolveDeleteRender();
  await Promise.resolve();
  await Promise.resolve();
  assert.ok(calls.some((c) => c[0] === 'backToProviderList'), 'deleting active detail provider must call backToProviderList()');

  // 7. Free Hub mounted inside Settings must NOT be overwritten by renderEndpoint
  calls.length = 0;
  sb.__jethubActive = true;
  activeDom = { navPage: 'endpoint', providerDetail: false, settingsLayout: true, usageHeader: false, providerList: false, comboList: false, quotaTbody: false, freeHubRoot: true };
  assert.equal(chat.getActiveMainPage(), 'free-hub');
  emit({ type: 'tool_call_start', data: { callId: 'c6', name: 'freehub_claim', domain: 'freehub', risk: 'write' } });
  emit({ type: 'tool_call_result', data: { callId: 'c6', ok: true, result: { ok: true } } });
  assert.ok(!calls.some((c) => c[0] === 'renderEndpoint'), 'Free Hub view must not be overwritten by renderEndpoint');
  sb.__jethubActive = false;

  // 8. Monitor page cleans up timers/streams before calling renderUsage
  calls.length = 0;
  activeDom = { navPage: 'monitor', providerDetail: false, settingsLayout: false, usageHeader: true, providerList: false, comboList: false, quotaTbody: true, freeHubRoot: false };
  emit({ type: 'tool_call_start', data: { callId: 'c7', name: 'monitor_clear_usage', domain: 'monitor', risk: 'destructive' } });
  emit({ type: 'tool_call_result', data: { callId: 'c7', ok: true, result: { ok: true } } });
  const callNames = calls.map((c) => c[0]);
  assert.ok(callNames.includes('stopUsageRefresh') && callNames.includes('closeConsoleStream') && callNames.includes('renderUsage'));
  assert.ok(callNames.indexOf('stopUsageRefresh') < callNames.indexOf('renderUsage'), 'stopUsageRefresh must run before renderUsage');
  assert.ok(callNames.indexOf('closeConsoleStream') < callNames.indexOf('renderUsage'), 'closeConsoleStream must run before renderUsage');

  // 9. Single-flight coalescing merges concurrent tool completions while renderProviders Promise is in-flight
  calls.length = 0;
  activeDom = { navPage: 'providers', providerDetail: false, settingsLayout: false, usageHeader: false, providerList: true, comboList: false, quotaTbody: false, freeHubRoot: false };
  let resolveFirst;
  nextRenderProvidersPromise = new Promise((r) => { resolveFirst = r; });
  emit({ type: 'tool_call_start', data: { callId: 'c8', name: 'provider_create', domain: 'providers', risk: 'write' } });
  emit({ type: 'tool_call_result', data: { callId: 'c8', ok: true, result: { ok: true } } });
  assert.equal(calls.filter((c) => c[0] === 'renderProviders').length, 1);
  // Two more mutations finish while first render is still in-flight
  emit({ type: 'tool_call_start', data: { callId: 'c9', name: 'key_add', domain: 'providers', risk: 'write' } });
  emit({ type: 'tool_call_result', data: { callId: 'c9', ok: true, result: { ok: true } } });
  emit({ type: 'tool_call_start', data: { callId: 'c10', name: 'model_upsert', domain: 'providers', risk: 'write' } });
  emit({ type: 'tool_call_result', data: { callId: 'c10', ok: true, result: { ok: true } } });
  assert.equal(calls.filter((c) => c[0] === 'renderProviders').length, 1, 'must not overlap concurrent renderProviders calls');
  resolveFirst();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(calls.filter((c) => c[0] === 'renderProviders').length, 2, 'coalesced pending scopes must flush exactly once after in-flight finishes');

  // 10. Successful combo_create on #combo-list triggers renderCombos
  calls.length = 0;
  activeDom = { navPage: 'combos', providerDetail: false, settingsLayout: false, usageHeader: false, providerList: false, comboList: true, quotaTbody: false, freeHubRoot: false };
  emit({ type: 'tool_call_start', data: { callId: 'c11', name: 'combo_create', domain: 'combos', risk: 'write' } });
  emit({ type: 'tool_call_result', data: { callId: 'c11', ok: true, result: { ok: true } } });
  assert.ok(calls.some((c) => c[0] === 'renderCombos' && c[1] === pageContainer), 'must refresh combos page');
});

test('submitApproval unlocks buttons on rejection/error, deduplicates in-flight calls, and fetch fallback rejects non-2xx', async () => {
  const src = fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.js'), 'utf8');
  const toasts = [];
  let postMode = 'reject';
  let postCount = 0;
  let resolveSlow;
  const sb = {
    console, Math, Number, Array, Object, String, Boolean, Date, Map, JSON, Promise,
    setTimeout, clearTimeout, encodeURIComponent,
    toast: (msg, kind) => toasts.push({ msg, kind }),
    apiPost: () => {
      postCount++;
      if (postMode === 'reject') return Promise.reject(new Error('HTTP 403 forbidden'));
      if (postMode === 'apiError') return Promise.resolve({ error: 'invalid nonce' });
      if (postMode === 'slow') return new Promise((r) => { resolveSlow = r; });
      return Promise.resolve({ ok: true });
    },
  };
  sb.window = sb;
  sb.globalThis = sb;
  vm.createContext(sb);
  vm.runInContext(src, sb, { filename: 'pet-chat.js' });
  const chat = sb.PetChat;
  const st = chat.getState();

  const seedPending = () => {
    st.messages = [{
      role: 'assistant',
      content: '',
      thinking: '',
      status: 'streaming',
      steps: [{
        callId: 'c1',
        name: 'provider_delete',
        status: 'awaiting_approval',
        approval: {
          approvalId: 'apr-1',
          runId: 'run-1',
          uiConfirmNonce: 'n1',
          state: 'pending',
          submitting: false,
        },
      }],
    }];
  };

  // 1. Rejection resets ap.submitting = false so user can manually retry
  seedPending();
  await chat.submitApproval('run-1', 'apr-1', true, '', 'n1');
  assert.equal(st.messages[0].steps[0].approval.submitting, false, 'rejected submitApproval must unlock submitting');
  assert.equal(toasts.length, 1);

  // 2. Resolved { error } resets ap.submitting = false
  postMode = 'apiError';
  await chat.submitApproval('run-1', 'apr-1', true, '', 'n1');
  assert.equal(st.messages[0].steps[0].approval.submitting, false, 'error response must unlock submitting');
  assert.equal(toasts.length, 2);

  // 3. Idempotent guard prevents duplicate POST while submitting is true
  postMode = 'slow';
  postCount = 0;
  const p1 = chat.submitApproval('run-1', 'apr-1', true, '', 'n1');
  assert.equal(st.messages[0].steps[0].approval.submitting, true);
  await chat.submitApproval('run-1', 'apr-1', true, '', 'n1');
  assert.equal(postCount, 1, 'duplicate submitApproval while in-flight must be ignored');
  resolveSlow({ ok: true });
  await p1;

  // 4. Fetch fallback (no root.apiPost) rejects on non-2xx and unlocks submitting
  const toasts2 = [];
  const sb2 = {
    console, Math, Number, Array, Object, String, Boolean, Date, Map, JSON, Promise,
    setTimeout, clearTimeout, encodeURIComponent,
    toast: (msg, kind) => toasts2.push({ msg, kind }),
    fetch: () => Promise.resolve({
      ok: false,
      status: 403,
      json: () => Promise.resolve({ error: 'session expired' }),
    }),
  };
  sb2.window = sb2;
  sb2.globalThis = sb2;
  vm.createContext(sb2);
  vm.runInContext(src, sb2, { filename: 'pet-chat.js' });
  const chat2 = sb2.PetChat;
  const st2 = chat2.getState();
  st2.messages = [{
    role: 'assistant',
    content: '',
    thinking: '',
    status: 'streaming',
    steps: [{
      callId: 'c1',
      name: 'provider_delete',
      status: 'awaiting_approval',
      approval: { approvalId: 'apr-f', runId: 'run-f', uiConfirmNonce: 'nf', state: 'pending', submitting: false },
    }],
  }];
  await chat2.submitApproval('run-f', 'apr-f', true, '', 'nf');
  assert.equal(st2.messages[0].steps[0].approval.submitting, false, 'non-2xx fetch fallback must reject and unlock submitting');
  assert.ok(toasts2.some((t) => t.msg.includes('session expired')), 'non-2xx error message must surface in toast');
});

test('YOLO mode is blocked in analysis/read-only sessions, resets on session switch, and obeys Esc & backdrop cancel rules', async () => {
  const src = fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.js'), 'utf8');
  const makeEl = (id) => {
    const listeners = {};
    const attrs = {};
    const classes = new Set();
    const el = {
      id: id || '',
      className: '',
      hidden: false,
      disabled: false,
      textContent: '',
      title: '',
      innerHTML: '',
      style: { setProperty() {} },
      parentNode: null,
      children: [],
      classList: {
        add(c) { classes.add(c); },
        remove(c) { classes.delete(c); },
        toggle(c, f) { const on = f === undefined ? !classes.has(c) : !!f; if (on) classes.add(c); else classes.delete(c); return on; },
        contains(c) { return classes.has(c); },
      },
      setAttribute(k, v) { attrs[k] = String(v); },
      getAttribute(k) { return attrs[k] || null; },
      addEventListener(ev, fn) { (listeners[ev] = listeners[ev] || []).push(fn); },
      dispatch(ev, arg) { (listeners[ev] || []).forEach((fn) => fn(arg || { target: el, preventDefault() {}, stopPropagation() {} })); },
      appendChild(child) { child.parentNode = el; el.children.push(child); return child; },
      removeChild(child) { el.children = el.children.filter((c) => c !== child); child.parentNode = null; },
      querySelector(sel) {
        if (sel.startsWith('#')) {
          const cid = sel.slice(1);
          if (!el._sub) el._sub = {};
          if (!el._sub[cid]) el._sub[cid] = makeEl(cid);
          return el._sub[cid];
        }
        return null;
      },
    };
    return el;
  };

  const els = {
    'pet-chat-yolo-pill': makeEl('pet-chat-yolo-pill'),
    'pet-chat-yolo-banner': makeEl('pet-chat-yolo-banner'),
    'pet-chat-yolo-banner-text': makeEl('pet-chat-yolo-banner-text'),
    'pet-chat-messages': makeEl('pet-chat-messages'),
  };
  const body = makeEl('body');
  const ssStore = new Map();
  const postCalls = [];
  const sb = {
    console, Math, Number, Array, Object, String, Boolean, Date, Map, JSON, Promise,
    setTimeout, clearTimeout, encodeURIComponent,
    document: {
      body,
      getElementById: (id) => els[id] || null,
      createElement: () => makeEl(''),
      addEventListener() {},
      querySelector: () => null,
    },
    sessionStorage: {
      getItem: (k) => (ssStore.has(k) ? ssStore.get(k) : null),
      setItem: (k, v) => ssStore.set(k, String(v)),
    },
    apiGet: (url) => Promise.resolve({ id: 'sess-next', messages: [] }),
    apiPost: (url, reqBody) => {
      postCalls.push({ url, body: reqBody });
      return Promise.resolve({ ok: true });
    },
  };
  sb.window = sb;
  sb.globalThis = sb;
  vm.createContext(sb);
  vm.runInContext(src, sb, { filename: 'pet-chat.js' });
  const chat = sb.PetChat;
  const win = chat.getActiveWindow();
  win.refs['yolo-pill'] = els['pet-chat-yolo-pill'];
  win.refs['yolo-banner'] = els['pet-chat-yolo-banner'];
  win.refs['yolo-banner-text'] = els['pet-chat-yolo-banner-text'];
  win.refs.messages = els['pet-chat-messages'];
  const st = chat.getState();
  st.open = true;

  // 1. Canceling YOLO confirm overlay via backdrop does NOT enable YOLO or write sessionStorage
  chat.toggleYoloMode();
  assert.ok(st.yoloConfirmOverlay);
  const ov = st.yoloConfirmOverlay.el;
  ov.dispatch('pointerdown', { target: ov });
  ov.dispatch('click', { target: ov });
  assert.equal(st.yoloConfirmOverlay, null);
  assert.equal(st.yoloMode, false);
  assert.equal(ssStore.has('tinylab_pet_chat_yolo_confirmed'), false);

  // 2. Esc priority: secretConfirm > yoloConfirm > advConfirm > dialog
  chat.openAdvConfirmOverlay();
  chat.openYoloConfirmOverlay(() => {});
  chat.openSecretConfirmOverlay('test/model', () => {});
  assert.ok(st.secretConfirmOverlay && st.yoloConfirmOverlay && st.advConfirmOverlay);
  const escEv = () => ({ key: 'Escape', preventDefault() {}, stopPropagation() {} });
  chat.handleGlobalEscape(escEv());
  assert.equal(st.secretConfirmOverlay, null);
  assert.ok(st.yoloConfirmOverlay && st.advConfirmOverlay && st.open);
  chat.handleGlobalEscape(escEv());
  assert.equal(st.yoloConfirmOverlay, null);
  assert.ok(st.advConfirmOverlay && st.open);
  chat.handleGlobalEscape(escEv());
  assert.equal(st.advConfirmOverlay, null);
  assert.equal(st.open, true);

  // 3. Analysis session (attachedContext) disables YOLO and blocks auto-approval
  st.attachedContext = { sourceSessionId: 'log-1' };
  chat.updateYoloModeUI();
  assert.equal(els['pet-chat-yolo-pill'].disabled, true);
  assert.equal(els['pet-chat-yolo-pill'].classList.contains('is-disabled'), true);
  assert.equal(chat.toggleYoloMode(), false);
  assert.equal(st.yoloConfirmOverlay, null, 'analysis session must not open YOLO confirm overlay');
  st.yoloMode = true; // even if forced in state
  st.messages = [{ role: 'assistant', content: '', thinking: '', steps: [], status: 'streaming' }];
  const emit = (ev) => chat.consumeSSEFrame('event: ' + ev.type + '\ndata: ' + JSON.stringify(ev), 0);
  emit({ type: 'tool_call_start', runId: 'r-an', data: { callId: 'c-an', name: 'provider_delete', risk: 'destructive' } });
  emit({ type: 'approval_required', runId: 'r-an', data: { callId: 'c-an', approvalId: 'apr-an', summary: 'Delete', risk: 'destructive', uiConfirmNonce: 'n-an' } });
  assert.equal(postCalls.length, 0, 'analysis session must never auto-approve');

  // 4. Read-only harness disables YOLO
  st.attachedContext = null;
  st.capabilities = { harnessReadOnly: true };
  chat.updateYoloModeUI();
  assert.equal(els['pet-chat-yolo-pill'].disabled, true);
  assert.equal(chat.toggleYoloMode(), false);

  // 5. Normal session: enabling YOLO then switching/starting session resets yoloMode = false
  st.capabilities = { harnessReadOnly: false };
  ssStore.set('tinylab_pet_chat_yolo_confirmed', '1');
  assert.equal(chat.toggleYoloMode(), true);
  assert.equal(st.yoloMode, true);
  chat.startNewSession();
  assert.equal(st.yoloMode, false, 'startNewSession must reset yoloMode');
  assert.equal(chat.toggleYoloMode(), true);
  await chat.loadSession('sess-next');
  assert.equal(st.yoloMode, false, 'loadSession must reset yoloMode');
});

test('Simple mode working indicator shows alongside thinking/running tools and yields to pending approval cards', () => {
  const src = fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.js'), 'utf8');
  const slots = {
    '.pet-chat-thinking-slot': { innerHTML: '' },
    '.pet-chat-steps-slot': { innerHTML: '' },
    '.pet-chat-approvals-slot': { innerHTML: '' },
    '.pet-chat-body-slot': { innerHTML: '' },
    '.pet-chat-meta-slot': { innerHTML: '' },
  };
  const msgEl = {
    querySelector: (sel) => slots[sel] || null,
  };
  const msgList = {
    scrollTop: 0,
    scrollHeight: 100,
    clientHeight: 100,
    querySelector: (sel) => (sel === '[data-pet-msg-idx="0"]' ? msgEl : null),
  };
  const sb = {
    console, Math, Number, Array, Object, String, Boolean, Date, Map, JSON, Promise,
    setTimeout, clearTimeout, encodeURIComponent,
    document: {
      getElementById: (id) => (id === 'pet-chat-messages' ? msgList : null),
      addEventListener() {},
      querySelector: () => null,
    },
  };
  sb.window = sb;
  sb.globalThis = sb;
  vm.createContext(sb);
  vm.runInContext(src, sb, { filename: 'pet-chat.js' });
  const chat = sb.PetChat;
  const win = chat.getActiveWindow();
  win.refs.messages = msgList;
  const st = chat.getState();
  st.messages = [{ role: 'assistant', content: '', thinking: '', steps: [], status: 'streaming' }];

  const emit = (ev) => chat.consumeSSEFrame('event: ' + ev.type + '\ndata: ' + JSON.stringify(ev), 0);

  // 1. Thinking + running tool step shows .pet-chat-simple-working even when thinking is non-empty
  emit({ type: 'thinking_delta', data: { delta: 'Planning...' } });
  emit({ type: 'tool_call_start', runId: 'r1', data: { callId: 'c1', name: 'provider_create', risk: 'write' } });
  chat.updateAssistantSlots(0, { body: true, approvals: true });
  assert.ok(slots['.pet-chat-body-slot'].innerHTML.includes('pet-chat-simple-working'), 'must show working indicator while tool runs alongside thinking');

  // 2. When approval_required arrives (YOLO OFF), pending approval card renders and working indicator hides
  emit({ type: 'approval_required', runId: 'r1', data: { callId: 'c1', approvalId: 'a1', summary: 'Create provider', risk: 'write', uiConfirmNonce: 'n1' } });
  assert.ok(!slots['.pet-chat-body-slot'].innerHTML.includes('pet-chat-simple-working'), 'must hide working indicator while approval is pending');
  assert.ok(slots['.pet-chat-approvals-slot'].innerHTML.includes('class="pet-chat-approval'), 'pending approval card must remain visible');

  // 3. After approval_resolved (approved), tool resumes and working indicator returns
  emit({ type: 'approval_resolved', runId: 'r1', data: { callId: 'c1', approvalId: 'a1', approved: true } });
  assert.ok(slots['.pet-chat-body-slot'].innerHTML.includes('pet-chat-simple-working'), 'working indicator must resume after approval is resolved');

  // 4. Once reply text arrives, body shows text instead of working indicator
  emit({ type: 'text_delta', data: { delta: 'Provider created.' } });
  chat.updateAssistantSlots(0, { body: true });
  assert.ok(!slots['.pet-chat-body-slot'].innerHTML.includes('pet-chat-simple-working'));
  assert.ok(slots['.pet-chat-body-slot'].innerHTML.includes('Provider created.'));
});

function createMultiWindowHarness(cfg) {
  const src = fs.readFileSync(path.join(__dirname, 'static/pet/pet-chat.js'), 'utf8');
  const keydownListeners = [];
  const docMouseListeners = { mousemove: [], mouseup: [] };
  const byId = {};
  const makeNode = (tag) => {
    const classes = new Set();
    const attrs = {};
    const listeners = {};
    const node = {
      tagName: (tag || 'div').toUpperCase(),
      id: '',
      className: '',
      innerHTML: '',
      textContent: '',
      value: '',
      hidden: false,
      disabled: false,
      title: '',
      scrollTop: 0,
      scrollHeight: 100,
      clientHeight: 100,
      parentNode: null,
      children: [],
      style: {
        _props: {},
        setProperty(k, v) { this._props[k] = String(v); },
        getPropertyValue(k) { return this._props[k] || ''; },
      },
      classList: {
        add(c) { classes.add(c); },
        remove(c) { classes.delete(c); },
        contains(c) { return classes.has(c); },
        toggle(c, f) { const on = f === undefined ? !classes.has(c) : !!f; if (on) classes.add(c); else classes.delete(c); return on; },
      },
      setAttribute(k, v) {
        attrs[k] = String(v);
        if (k === 'id') {
          node.id = String(v);
          byId[node.id] = node;
        }
      },
      getAttribute(k) { return Object.prototype.hasOwnProperty.call(attrs, k) ? attrs[k] : null; },
      addEventListener(ev, fn) { (listeners[ev] = listeners[ev] || []).push(fn); },
      dispatch(ev, arg) { (listeners[ev] || []).forEach((fn) => fn(arg || { target: node, preventDefault() {}, stopPropagation() {}, stopImmediatePropagation() {} })); },
      appendChild(child) {
        child.parentNode = node;
        node.children.push(child);
        if (child.id) byId[child.id] = child;
        return child;
      },
      removeChild(child) {
        node.children = node.children.filter((c) => c !== child);
        child.parentNode = null;
        if (child.id) delete byId[child.id];
        return child;
      },
      querySelector(sel) {
        const m = sel.match(/^\[data-role="([^"]+)"\]$/);
        if (m) return node._roles && node._roles[m[1]] ? node._roles[m[1]] : null;
        const m2 = sel.match(/^\[data-pet-msg-idx="(\d+)"\]$/);
        if (m2) return node._msgs && node._msgs[m2[1]] ? node._msgs[m2[1]] : null;
        return null;
      },
      querySelectorAll(sel) {
        if (sel === '[data-role]') {
          if (!node._roles) node._roles = {};
          const out = [];
          const re = /data-role="([^"]+)"/g;
          let hit;
          while ((hit = re.exec(node.innerHTML))) {
            const role = hit[1];
            if (!node._roles[role]) {
              const child = makeNode('div');
              child.setAttribute('data-role', role);
              node._roles[role] = child;
            }
            out.push(node._roles[role]);
          }
          return out;
        }
        return [];
      },
      getBoundingClientRect() { return { left: 10, top: 20, width: 520, height: 640 }; },
    };
    return node;
  };
  const body = makeNode('body');
  const getCalls = [];
  const patchCalls = [];
  const fetchCalls = [];
  let pickerOpts = null;
  const sb = {
    console, Math, Number, Array, Object, String, Boolean, Date, Map, Set, JSON, Promise,
    setTimeout, clearTimeout, encodeURIComponent,
    innerWidth: 1440,
    innerHeight: 900,
    __petStateSnapshot: { config: cfg },
    document: {
      body,
      createElement: (tag) => makeNode(tag),
      getElementById: (id) => byId[id] || null,
      querySelector: () => null,
      addEventListener(ev, fn, cap) {
        if (ev === 'keydown') keydownListeners.push({ fn, cap });
        if (ev === 'mousemove' || ev === 'mouseup') docMouseListeners[ev].push(fn);
      },
      removeEventListener(ev, fn) {
        if (ev === 'mousemove' || ev === 'mouseup') {
          docMouseListeners[ev] = docMouseListeners[ev].filter((f) => f !== fn);
        }
      },
    },
    apiGet: (url) => {
      getCalls.push(url);
      if (url.startsWith('/assistant/sessions?')) return Promise.resolve({ sessions: [] });
      if (url.startsWith('/assistant/capabilities?')) {
        const isDefault = url.includes('petInstanceId=default');
        return Promise.resolve({ totalTools: isDefault ? 81 : 2, domains: [], advancedModeAvailable: isDefault });
      }
      if (url === '/models') return Promise.resolve({ models: [{ id: 'm/a' }, { id: 'm/b' }] });
      if (url === '/quickslots') return Promise.resolve({ quickslots: [] });
      return Promise.resolve({});
    },
    apiPatch: (url, bodyData) => {
      patchCalls.push({ url, body: bodyData });
      return Promise.resolve({ ok: true });
    },
    openPetModelPicker: (opts) => { pickerOpts = opts; return { update() {} }; },
    fetch: (url, init) => {
      fetchCalls.push({ url, body: init && init.body ? JSON.parse(init.body) : null });
      return new Promise(() => {});
    },
  };
  sb.window = sb;
  sb.globalThis = sb;
  vm.createContext(sb);
  vm.runInContext(src, sb, { filename: 'pet-chat.js' });
  return {
    sb, src, chat: sb.PetChat, keydownListeners, docMouseListeners,
    getCalls, patchCalls, fetchCalls, getPickerOpts: () => pickerOpts, body,
  };
}

test('multi-window PetChat isolates concurrent streams, drafts, IDs, z-index (<9400), and single Escape listener', async () => {
  const h = createMultiWindowHarness({
    model: 'm/a',
    instances: [
      { id: 'default', petId: 'builtin-neko-ojousama', name: 'MainBot', isPrimary: true, harnessEnabled: true, webSearchEnabled: false, model: 'm/a' },
      { id: 'cat-2', petId: 'builtin-neko-ojousama', name: 'Mochi', isPrimary: false, harnessEnabled: false, webSearchEnabled: true, model: 'm/b' },
    ],
  });
  const { chat, keydownListeners, fetchCalls, getCalls } = h;

  // 1. 全局捕获期 Escape 监听器仅注册一次
  assert.equal(keydownListeners.length, 1, 'Escape keydown listener must be registered exactly once');
  assert.equal(keydownListeners[0].cap, true, 'Escape listener must be capture phase');

  // 2. 生命周期回调：仅最后一个窗口关闭时 emit close
  let openCount = 0;
  let closeCount = 0;
  chat.on('open', () => { openCount++; });
  chat.on('close', () => { closeCount++; });

  chat.openForPet('default');
  chat.openForPet('cat-2');
  assert.deepEqual(Array.from(chat.getOpenPetIds()), ['default', 'cat-2']);
  assert.equal(openCount, 2);
  assert.ok(getCalls.includes('/assistant/sessions?petInstanceId=default'));
  assert.ok(getCalls.includes('/assistant/sessions?petInstanceId=cat-2'));
  assert.ok(getCalls.includes('/assistant/capabilities?petInstanceId=cat-2'));

  const w1 = chat.getWindow('default');
  const w2 = chat.getWindow('cat-2');

  // 3. 实例模板中零硬编码 id="pet-chat-*"
  assert.equal(/id="pet-chat-/.test(w1.rootEl.innerHTML), false, 'window template must not contain duplicate id="pet-chat-*"');
  assert.equal(/id="pet-chat-/.test(w2.rootEl.innerHTML), false, 'window template must not contain duplicate id="pet-chat-*"');

  // 4. 多次置顶切换，z-index 始终归一化且严格处于 (1200, 9400)
  for (let i = 0; i < 40; i++) {
    chat.focusPet(i % 2 === 0 ? 'default' : 'cat-2');
  }
  const z1 = Number(w1.rootEl.style.zIndex);
  const z2 = Number(w2.rootEl.style.zIndex);
  assert.ok(z1 > 1200 && z1 < 9400, `w1 z-index out of bounds: ${z1}`);
  assert.ok(z2 > 1200 && z2 < 9400, `w2 z-index out of bounds: ${z2}`);
  assert.ok(z2 > z1, 'cat-2 should be focused above default');

  // 5. 两个窗口并发流式输出互不串消息、草稿与会话
  w1.refs.input.value = 'draft-1';
  w2.refs.input.value = 'draft-2';
  w1.sendMessage('hello main');
  w2.sendMessage('hello mochi');
  assert.equal(fetchCalls[0].body.petInstanceId, 'default');
  assert.equal(fetchCalls[1].body.petInstanceId, 'cat-2');
  w1.consumeSSEFrame('data: ' + JSON.stringify({ type: 'text_delta', data: { delta: 'from-main' } }), 1);
  w2.consumeSSEFrame('data: ' + JSON.stringify({ type: 'text_delta', data: { delta: 'from-mochi' } }), 1);
  assert.equal(w1.state.messages[1].content, 'from-main');
  assert.equal(w2.state.messages[1].content, 'from-mochi');
  assert.notEqual(w1.state.renderTimer, w2.state.renderTimer, 'each window must own its own render timer');

  // 6. Escape 逐层关闭：先关子浮层 -> 再关当前焦点窗 cat-2 -> default 保持打开且不 emit close
  chat.openAdvConfirmOverlay();
  assert.ok(chat.getState('default') && chat.getWindow('cat-2'));
  assert.equal(chat.handleGlobalEscape({ key: 'Escape', preventDefault() {}, stopImmediatePropagation() {} }), true);
  assert.deepEqual(Array.from(chat.getOpenPetIds()), ['default', 'cat-2'], 'Escape must close sub-overlay first');

  assert.equal(chat.handleGlobalEscape({ key: 'Escape', preventDefault() {}, stopImmediatePropagation() {} }), true);
  assert.deepEqual(Array.from(chat.getOpenPetIds()), ['default'], 'Escape must close only focused top window');
  assert.equal(closeCount, 0, 'close lifecycle must NOT fire while default window stays open');
  assert.equal(w2.state.running, false, 'closed window must stop active run');

  assert.equal(chat.handleGlobalEscape({ key: 'Escape', preventDefault() {}, stopImmediatePropagation() {} }), true);
  assert.deepEqual(Array.from(chat.getOpenPetIds()), []);
  assert.equal(closeCount, 1, 'close lifecycle must fire when last window closes');
});

test('multi-window PetChat disables Advanced/YOLO for non-harness pets and patches instance model independently', async () => {
  const h = createMultiWindowHarness({
    model: 'm/a',
    instances: [
      { id: 'default', petId: 'builtin-neko-ojousama', name: 'MainBot', isPrimary: true, harnessEnabled: true, webSearchEnabled: false, model: 'm/a' },
      { id: 'cat-2', petId: 'builtin-neko-ojousama', name: 'Mochi', isPrimary: false, harnessEnabled: false, webSearchEnabled: true, model: 'm/b' },
    ],
  });
  const { chat, patchCalls, getPickerOpts } = h;
  chat.openForPet('cat-2');
  const w2 = chat.getWindow('cat-2');
  await new Promise((r) => setTimeout(r, 10));

  // 1. 权限徽标与禁用态
  assert.equal(w2.refs['web-badge'].hidden, false, 'web badge must be visible when webSearchEnabled=true');
  assert.equal(w2.refs['adv-pill'].disabled, true, 'Advanced must be disabled when harnessEnabled=false');
  assert.equal(w2.refs['yolo-pill'].disabled, true, 'YOLO must be disabled when harnessEnabled=false');
  assert.equal(w2.toggleAdvancedMode(), false);
  assert.equal(w2.toggleYoloMode(), false);

  // 2. 单窗切换模型只 PATCH /pet/instances/cat-2，绝不覆盖 /pet/config
  w2.openModelSelector();
  getPickerOpts().onSelect('m/new-for-cat2');
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(patchCalls.length, 1);
  assert.equal(patchCalls[0].url, '/pet/instances/cat-2');
  assert.deepEqual(JSON.parse(JSON.stringify(patchCalls[0].body)), { model: 'm/new-for-cat2' });
  assert.equal(w2.state.configuredModel, 'm/new-for-cat2');

  // 3. 关窗后迟到的 capabilities 响应不得挂载浮层（P2-1）
  let resolveSlowCap;
  h.sb.apiGet = (url) => {
    if (url.startsWith('/assistant/capabilities?')) {
      return new Promise((resolve) => { resolveSlowCap = resolve; });
    }
    return Promise.resolve({});
  };
  const capPromise = w2.openCapabilitiesOverlay();
  chat.closeForPet('cat-2');
  resolveSlowCap({ totalTools: 2, domains: [], tools: [] });
  await capPromise;
  assert.equal(chat._manager.capsOverlay, null, 'late capabilities response after window close must not mount overlay');
});
