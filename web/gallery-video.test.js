// web/gallery-video.test.js
// Zero-dependency Node contract test for Gallery Video Player stability,
// controls, tree partial update, layout state restore, and metadata streaming.
//
// Run:  node web/gallery-video.test.js

'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

let failures = 0;
function check(name, fn) {
  return Promise.resolve().then(fn).then(() => {
    console.log('  ok  ' + name);
  }).catch((err) => {
    failures++;
    console.error('  FAIL ' + name + ': ' + (err && err.stack ? err.stack : err));
  });
}

function sleep(ms) {
  return new Promise((r) => setTimeout(r, ms));
}

// 构造精简但逼真的类浏览器 DOM 元素，模拟真实浏览器：
// - <video>.src getter 返回绝对 URL（http://localhost...），getAttribute('src') 返回原始相对路径
// - 支持 classList、addEventListener/removeEventListener/dispatchEvent、dataset/attributes
function makeClassList(initial) {
  const set = new Set((initial || '').split(/\s+/).filter(Boolean));
  return {
    add: (...cls) => cls.forEach((c) => set.add(c)),
    remove: (...cls) => cls.forEach((c) => set.delete(c)),
    contains: (c) => set.has(c),
    toggle: (c, force) => {
      if (force === undefined) {
        if (set.has(c)) { set.delete(c); return false; }
        set.add(c); return true;
      }
      if (force) set.add(c); else set.delete(c);
      return !!force;
    },
    toArray: () => Array.from(set),
  };
}

function makeElement(tag, id) {
  const attrs = Object.create(null);
  const listeners = Object.create(null);
  const el = {
    tagName: String(tag || 'DIV').toUpperCase(),
    id: id || '',
    style: {},
    classList: makeClassList(''),
    textContent: '',
    value: '0',
    min: '0',
    max: '100',
    step: '0.1',
    disabled: false,
    isConnected: true,
    children: [],
    _innerHTML: '',
    _innerHTMLWrites: 0,
    setAttribute(k, v) {
      attrs[k] = String(v);
      if (k === 'id') el.id = String(v);
    },
    getAttribute(k) {
      return Object.prototype.hasOwnProperty.call(attrs, k) ? attrs[k] : null;
    },
    removeAttribute(k) {
      delete attrs[k];
    },
    addEventListener(type, fn) {
      if (!listeners[type]) listeners[type] = [];
      listeners[type].push(fn);
    },
    removeEventListener(type, fn) {
      if (!listeners[type]) return;
      listeners[type] = listeners[type].filter((f) => f !== fn);
    },
    dispatchEvent(evt) {
      const e = typeof evt === 'string' ? { type: evt } : evt;
      const prop = el['on' + e.type];
      if (typeof prop === 'function') prop.call(el, e);
      const list = (listeners[e.type] || []).slice();
      for (const fn of list) fn.call(el, e);
    },
    appendChild(child) {
      el.children.push(child);
      return child;
    },
    remove() {},
    querySelector() { return null; },
    querySelectorAll() { return []; },
    scrollIntoView() { el._scrolledIntoView = (el._scrolledIntoView || 0) + 1; },
  };
  Object.defineProperty(el, 'innerHTML', {
    configurable: true,
    get() { return el._innerHTML; },
    set(val) {
      el._innerHTML = String(val);
      el._innerHTMLWrites++;
    },
  });
  return el;
}

function makeVideoElement(id) {
  const el = makeElement('video', id);
  let currentTimeVal = 0;
  el.duration = 120;
  el.readyState = 0;
  el.paused = true;
  el.volume = 0.8;
  el.muted = false;
  el.preload = 'metadata';
  el.videoWidth = 1920;
  el.videoHeight = 1080;
  el.error = null;
  el._srcAssignCount = 0;
  el._playCalls = 0;
  el._pauseCalls = 0;
  el._loadCalls = 0;
  el._currentTimeWrites = [];

  const origSetAttr = el.setAttribute;
  el.setAttribute = function (k, v) {
    if (k === 'src') {
      el._srcAssignCount++;
      el.readyState = 0;
      // 模拟真实浏览器：更换 src 时隐式触发一次 pause 事件
      if (!el.paused) {
        el.paused = true;
        el.dispatchEvent('pause');
      }
    }
    return origSetAttr.call(el, k, v);
  };

  Object.defineProperty(el, 'src', {
    get() {
      const raw = el.getAttribute('src');
      if (!raw) return '';
      if (raw.indexOf('http://') === 0 || raw.indexOf('https://') === 0 || raw.indexOf('blob:') === 0) return raw;
      // 模拟真实浏览器返回解析后的绝对 URL
      return 'http://127.0.0.1:8080' + raw;
    },
    set(v) {
      el.setAttribute('src', v);
    },
  });

  Object.defineProperty(el, 'currentTime', {
    get() { return currentTimeVal; },
    set(v) {
      currentTimeVal = Number(v);
      el._currentTimeWrites.push(currentTimeVal);
    },
  });

  el.play = function () {
    el._playCalls++;
    el.paused = false;
    el.dispatchEvent('play');
    return Promise.resolve();
  };
  el.pause = function () {
    el._pauseCalls++;
    el.paused = true;
    el.dispatchEvent('pause');
  };
  el.load = function () {
    el._loadCalls++;
  };
  return el;
}

// 构造支持按 [data-vid-idx] 与 .gallery-tree-node.active 局部查询的树面板桩
function makeTreePanel(id) {
  const el = makeElement('div', id);
  el._nodes = [];
  const desc = Object.getOwnPropertyDescriptor(el, 'innerHTML');
  Object.defineProperty(el, 'innerHTML', {
    get() { return desc.get.call(el); },
    set(val) {
      desc.set.call(el, val);
      // 从 HTML 中解析 data-vid-idx 节点以支持真实局部更新断言
      el._nodes = [];
      const re = /class="gallery-tree-node([^"]*)"[^>]*data-vid-idx="(\d+)"/g;
      let m;
      while ((m = re.exec(String(val))) !== null) {
        const n = makeElement('div');
        n.classList = makeClassList('gallery-tree-node' + m[1]);
        n.setAttribute('data-vid-idx', m[2]);
        el._nodes.push(n);
      }
    },
  });
  el.querySelector = function (sel) {
    if (sel === '[data-vid-idx]') return el._nodes[0] || null;
    if (sel === '.gallery-tree-node.active') {
      return el._nodes.find((n) => n.classList.contains('active')) || null;
    }
    const idxMatch = /^\[data-vid-idx="(\d+)"\]$/.exec(sel);
    if (idxMatch) {
      return el._nodes.find((n) => n.getAttribute('data-vid-idx') === idxMatch[1]) || null;
    }
    return null;
  };
  el.querySelectorAll = function (sel) {
    if (sel === '[data-vid-idx]') return el._nodes.slice();
    return [];
  };
  return el;
}

function buildSandbox(opts) {
  opts = opts || {};
  const elements = Object.create(null);
  const vidEl = makeVideoElement('gallery-main-video');
  const animEl = makeElement('img', 'gallery-main-anim');
  const seeker = makeElement('input', 'gallery-video-seeker');
  const timeTxt = makeElement('span', 'gallery-vid-time');
  const playBtn = makeElement('button', 'gallery-vid-play');
  const stopBtn = makeElement('button', 'gallery-vid-stop');
  const volBtn = makeElement('button', 'gallery-vol-btn');
  const volSlider = makeElement('input', 'gallery-vol-slider');
  const volValue = makeElement('span', 'gallery-vol-value');
  const statusEl = makeElement('div', 'gallery-video-status');
  statusEl.style.display = 'none';
  const ctrlEl = makeElement('div', 'gallery-video-ctrl');
  const volWrap = makeElement('div', 'gallery-vol-wrapper');
  const pathEl = makeElement('div', 'gallery-video-path');
  const infoEl = makeElement('span', 'gallery-video-info');
  const vidTree = makeTreePanel('gallery-video-tree-panel');
  const imgTree = makeTreePanel('gallery-tree-panel');

  [
    vidEl, animEl, seeker, timeTxt, playBtn, stopBtn, volBtn, volSlider, volValue,
    statusEl, ctrlEl, volWrap, pathEl, infoEl, vidTree, imgTree,
  ].forEach((e) => { elements[e.id] = e; });

  const bodyCreated = [];
  const body = {
    classList: makeClassList(''),
    appendChild(child) {
      bodyCreated.push(child);
      return child;
    },
  };

  const fetches = [];
  const shownMsgs = [];
  const docListeners = [];
  const winListeners = Object.create(null);

  const sandbox = {
    console,
    setTimeout, clearTimeout, setInterval, clearInterval,
    Date, Promise, Math, JSON,
    encodeURIComponent, decodeURIComponent, parseInt, parseFloat, isNaN,
    String, Number, Boolean, Array, Object, RegExp, Error, TypeError,
    Uint8Array, ArrayBuffer, DataView, AbortController,
    navigator: { userAgent: 'node-test' },
    location: { href: 'http://127.0.0.1:8080/', pathname: '/', search: '', hash: '' },
    addEventListener(type, fn) {
      if (!winListeners[type]) winListeners[type] = [];
      winListeners[type].push(fn);
    },
    removeEventListener(type, fn) {
      if (!winListeners[type]) return;
      winListeners[type] = winListeners[type].filter((f) => f !== fn);
    },
    dispatchEvent(evt) {
      const e = typeof evt === 'string' ? { type: evt } : evt;
      const list = (winListeners[e.type] || []).slice();
      for (const fn of list) fn.call(sandbox, e);
    },
    requestAnimationFrame: (cb) => setTimeout(cb, 0),
    cancelAnimationFrame: (id) => clearTimeout(id),
    T: (k) => k,
    pgT: (k) => k,
    escapeHtml: (s) => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    showMsg: (msg) => shownMsgs.push(msg),
    copyToClipboard: () => {},
    autoBalanceFullscreenSplitRatio: () => {},
    updateFocusUIOnly: () => {},
    flashFocusOverlay: () => {},
    renderThumbnails: () => {},
    renderActive: () => {},
    stopAutoplay: () => {},
    unbindFullscreen: () => {},
    isFullscreen: () => false,
    FsApi: { BlobTracker: { create: () => 'blob:fake', revoke: () => {} } },
    document: {
      body,
      documentElement: {},
      getElementById: (id) => elements[id] || null,
      querySelector: (sel) => {
        if (sel === '.gallery-vol-wrapper') return volWrap;
        return null;
      },
      querySelectorAll: (sel) => {
        if (opts.querySelectorAll) return opts.querySelectorAll(sel);
        return [];
      },
      createElement: (tag) => makeElement(tag),
      addEventListener: (t, fn) => docListeners.push({ t, fn }),
      removeEventListener: () => {},
    },
    fetch: opts.fetch || function (url, fetchOpts) {
      fetches.push({ url: String(url), opts: fetchOpts || null });
      return new Promise((resolve, reject) => {
        const sig = fetchOpts && fetchOpts.signal;
        if (sig && sig.aborted) {
          const err = new Error('aborted');
          err.name = 'AbortError';
          reject(err);
          return;
        }
        const timer = setTimeout(() => {
          resolve({
            ok: true,
            status: 206,
            headers: { get: () => 'bytes 0-1048575/5000000' },
            arrayBuffer: () => Promise.resolve(new ArrayBuffer(16)),
          });
        }, 40);
        if (sig) {
          sig.addEventListener('abort', () => {
            clearTimeout(timer);
            const err = new Error('aborted');
            err.name = 'AbortError';
            reject(err);
          });
        }
      });
    },
    getVideoStreamURL: function (item) {
      if (item && item.grantId && item.kind === 'backend') {
        return '/api/gallery/file?grantId=' + encodeURIComponent(item.grantId) + (item.rel ? '&rel=' + encodeURIComponent(item.rel) : '');
      }
      return null;
    },
    ensureMainSrc: opts.ensureMainSrc || function (item) {
      item.mainURL = item.mainURL || ('blob:async-' + item.name);
      return Promise.resolve();
    },
    renderMetaSidebar: opts.renderMetaSidebar || function () {},
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;

  const base = path.join(__dirname, 'playground', 'static-pg', 'gallery');
  const scripts = opts.scripts || ['gallery-state.js', 'gallery-video.js', 'gallery-tree.js', 'gallery.js'];
  for (const file of scripts) {
    const code = fs.readFileSync(path.join(base, file), 'utf8');
    vm.runInNewContext(code, sandbox, { filename: file });
  }

  return {
    sandbox, elements, vidEl, animEl, seeker, timeTxt, statusEl, vidTree, imgTree,
    bodyCreated, fetches, shownMsgs,
  };
}

// 构造符合 ISO BMFF 规范的 MP4 box 字节辅助工具
function makeBox(fourcc, payloadBytes) {
  const payload = payloadBytes instanceof Uint8Array ? payloadBytes : new Uint8Array(payloadBytes);
  const total = 8 + payload.length;
  const out = new Uint8Array(total);
  const dv = new DataView(out.buffer);
  dv.setUint32(0, total);
  for (let i = 0; i < 4; i++) out[4 + i] = fourcc.charCodeAt(i);
  out.set(payload, 8);
  return out;
}

function concatBytes(arrs) {
  let total = 0;
  for (const a of arrs) total += a.length;
  const out = new Uint8Array(total);
  let off = 0;
  for (const a of arrs) { out.set(a, off); off += a.length; }
  return out;
}

function asciiBytes(s) {
  const out = new Uint8Array(s.length);
  for (let i = 0; i < s.length; i++) out[i] = s.charCodeAt(i);
  return out;
}

function buildNonFaststartMP4WithPrompt(promptText) {
  // ftyp (头部)
  const ftyp = makeBox('ftyp', asciiBytes('isom\x00\x00\x02\x00isommp41'));
  // 模拟大段 mdat 载荷（让 tail 切片不包含 ftyp）
  const mdatPayload = new Uint8Array(256);
  const mdat = makeBox('mdat', mdatPayload);

  // keys fullbox: version/flags(4) + count(4) + entry(size(4) + 'mdta' + 'prompt')
  const keyName = asciiBytes('prompt');
  const keyEntry = new Uint8Array(8 + keyName.length);
  new DataView(keyEntry.buffer).setUint32(0, keyEntry.length);
  keyEntry.set(asciiBytes('mdta'), 4);
  keyEntry.set(keyName, 8);
  const keysHeader = new Uint8Array(8);
  new DataView(keysHeader.buffer).setUint32(4, 1); // count = 1
  const keysBox = makeBox('keys', concatBytes([keysHeader, keyEntry]));

  // ilst: entry(size(4) + index=1(4) + data box(size(4)+'data'+flags(4)+locale(4)+utf8))
  const valBytes = Buffer.from(promptText, 'utf8');
  const dataPayload = concatBytes([new Uint8Array(8), new Uint8Array(valBytes)]);
  const dataBox = makeBox('data', dataPayload);
  const ilstItem = new Uint8Array(8 + dataBox.length);
  const idv = new DataView(ilstItem.buffer);
  idv.setUint32(0, ilstItem.length);
  idv.setUint32(4, 1); // 1-based index -> keys[0] ('prompt')
  ilstItem.set(dataBox, 8);
  const ilstBox = makeBox('ilst', ilstItem);

  // meta fullbox: version/flags(4) + keys + ilst
  const metaBox = makeBox('meta', concatBytes([new Uint8Array(4), keysBox, ilstBox]));
  const udtaBox = makeBox('udta', metaBox);
  const moovBox = makeBox('moov', udtaBox);

  const headSlice = concatBytes([ftyp, mdat.slice(0, 64)]);
  const tailSlice = concatBytes([new Uint8Array(32), moovBox]); // 前置 32 字节非对齐 mdat 尾字节 + 完整 moov
  return { headSlice, tailSlice };
}

(async function main() {
  console.log('Running web/gallery-video.test.js ...');

  // 1. 无常驻隐藏 <video> 池 + 切条中止在途预热
  await check('1. no hidden <video> pool & switch aborts in-flight warm fetch', async () => {
    const env = buildSandbox();
    const { sandbox, vidEl, bodyCreated, fetches } = env;
    sandbox.bindVideoControls();
    sandbox.galleryState.videoItems = Array.from({ length: 20 }, (_, i) => ({
      name: 'v' + i + '.mp4',
      path: 'v' + i + '.mp4',
      kind: 'backend',
      grantId: 'g1',
      rel: 'v' + i + '.mp4',
    }));

    for (let i = 0; i < 20; i++) {
      sandbox.setVideoActive(i);
    }
    const hiddenVideos = bodyCreated.filter((n) => n.tagName === 'VIDEO');
    assert.strictEqual(hiddenVideos.length, 0, 'must never append hidden <video> elements to document.body');

    // 主视频 canplay 触发延迟预热，随后立刻切条应中止在途 Range 请求
    vidEl.dispatchEvent('canplay');
    await sleep(280);
    assert.strictEqual(fetches.length, 1, 'canplay should schedule a single bounded warm fetch');
    assert.strictEqual(fetches[0].opts.headers.Range, 'bytes=0-1048575');
    const warmSignal = fetches[0].opts.signal;
    assert.strictEqual(warmSignal.aborted, false);

    sandbox.setVideoActive(0);
    assert.strictEqual(warmSignal.aborted, true, 'switching video must abort in-flight warm request');
  });

  // 2. 相对/绝对 URL 比较：重复点击当前条目不重载丢缓冲
  await check('2. relative vs absolute src comparison avoids redundant reload', async () => {
    const env = buildSandbox();
    const { sandbox, vidEl } = env;
    sandbox.bindVideoControls();
    sandbox.galleryState.videoItems = [
      { name: 'a.mp4', path: 'a.mp4', kind: 'backend', grantId: 'g1', rel: 'a.mp4' },
    ];
    sandbox.setVideoActive(0);
    assert.strictEqual(vidEl._srcAssignCount, 1);
    assert.strictEqual(vidEl.src, 'http://127.0.0.1:8080/api/gallery/file?grantId=g1&rel=a.mp4');
    vidEl.readyState = 2;
    vidEl.currentTime = 42;
    const writesBefore = vidEl._currentTimeWrites.length;

    // 重复选中同一条目：不应重新赋值 src 也不应重置进度
    sandbox.setVideoActive(0);
    assert.strictEqual(vidEl._srcAssignCount, 1, 'same relative src must not trigger reload');
    assert.strictEqual(vidEl.currentTime, 42);
    assert.strictEqual(vidEl._currentTimeWrites.length, writesBefore);
  });

  // 3. 切到动图（GIF/WebP）必停视频并释放 src
  await check('3. switching from MP4 to GIF pauses & unloads <video> and blocks onended', async () => {
    const env = buildSandbox();
    const { sandbox, vidEl, animEl } = env;
    sandbox.bindVideoControls();
    sandbox.galleryState.videoPlayingState = true;
    sandbox.galleryState.videoItems = [
      { name: 'clip.mp4', path: 'clip.mp4', kind: 'backend', grantId: 'g1', rel: 'clip.mp4' },
      { name: 'loop.gif', path: 'loop.gif', kind: 'backend', grantId: 'g1', rel: 'loop.gif' },
    ];

    sandbox.setVideoActive(0);
    assert.strictEqual(vidEl.getAttribute('src'), '/api/gallery/file?grantId=g1&rel=clip.mp4');

    sandbox.setVideoActive(1);
    assert.ok(vidEl._pauseCalls >= 1, 'video must be paused when switching to GIF');
    assert.strictEqual(vidEl.getAttribute('src'), null, 'video src attribute must be removed');
    assert.ok(vidEl._loadCalls >= 1, 'video.load() must be called to release stream/handle');
    assert.strictEqual(animEl.getAttribute('src'), '/api/gallery/file?grantId=g1&rel=loop.gif');

    // 残留 onended 不应误切条
    vidEl.dispatchEvent('ended');
    assert.strictEqual(sandbox.galleryState.videoIndex, 1);
  });

  // 4. 滑条拖拽锁、100ms 节流与长视频秒级步进/Infinity 防护
  await check('4. seeker drag lock, 100ms throttle, long-video step & Infinity guard', async () => {
    const env = buildSandbox();
    const { sandbox, vidEl, seeker, timeTxt } = env;
    sandbox.bindVideoControls();

    // 长视频 7200s：max = 7200, step = 0.2
    vidEl.duration = 7200;
    vidEl.dispatchEvent('loadedmetadata');
    assert.strictEqual(seeker.max, '7200');
    assert.strictEqual(seeker.step, '0.2');

    vidEl._currentTimeWrites.length = 0;
    seeker.dispatchEvent('pointerdown');

    // 连续 20 次 oninput + 期间夹杂 ontimeupdate
    for (let i = 1; i <= 20; i++) {
      seeker.value = String(i * 100);
      seeker.dispatchEvent('input');
      // 模拟播放回调试图回拉滑块：isSeeking 锁定期间绝不能覆盖 seeker.value
      vidEl.dispatchEvent('timeupdate');
      assert.strictEqual(seeker.value, String(i * 100), 'ontimeupdate must not fight user drag');
    }
    assert.strictEqual(timeTxt.textContent, '33:20 / 120:00');
    assert.strictEqual(vidEl._currentTimeWrites.length, 0, 'throttled oninput must not fire synchronous currentTime storm');

    // 松手结束拖拽：立即精确写入最终目标值并解除锁
    seeker.dispatchEvent('change');
    assert.strictEqual(vidEl.currentTime, 2000);
    assert.strictEqual(vidEl._currentTimeWrites.length, 1);

    // 解除锁后 timeupdate 恢复正常同步
    vidEl.currentTime = 2005;
    vidEl.dispatchEvent('timeupdate');
    assert.strictEqual(seeker.value, '2005');

    // Infinity duration 保护：不抛错也不写入 NaN/Infinity
    vidEl.duration = Infinity;
    const writesBeforeInf = vidEl._currentTimeWrites.length;
    seeker.value = '50';
    seeker.dispatchEvent('input');
    seeker.dispatchEvent('change');
    assert.strictEqual(vidEl._currentTimeWrites.length, writesBeforeInf);
  });

  // 5. 异步路径不覆盖 onloadedmetadata 且受序号竞态保护
  await check('5. async path preserves onloadedmetadata & blocks stale Promise race', async () => {
    let resolveSlow;
    const env = buildSandbox({
      ensureMainSrc(item) {
        if (item.name === 'slow.mp4') {
          return new Promise((r) => {
            resolveSlow = () => { item.mainURL = 'blob:slow-A'; r(); };
          });
        }
        item.mainURL = 'blob:fast-B';
        return Promise.resolve();
      },
    });
    const { sandbox, vidEl, seeker } = env;
    sandbox.bindVideoControls();
    const origMetaHandler = vidEl.onloadedmetadata;
    assert.strictEqual(typeof origMetaHandler, 'function');

    sandbox.galleryState.videoPlayingState = true;
    sandbox.galleryState.videoItems = [
      { name: 'slow.mp4', path: 'slow.mp4', kind: 'fs' },
      { name: 'fast.mp4', path: 'fast.mp4', kind: 'fs' },
    ];

    sandbox.setVideoActive(0); // 启动慢异步 A
    sandbox.setVideoActive(1); // 立刻切到快异步 B
    await sleep(10);
    assert.strictEqual(vidEl.getAttribute('src'), 'blob:fast-B');

    // 慢异步 A 此时才返回：必须被 _videoLoadSeq 拦截，不得覆盖 B
    resolveSlow();
    await sleep(10);
    assert.strictEqual(vidEl.getAttribute('src'), 'blob:fast-B', 'stale async resolve must not overwrite active video');
    assert.strictEqual(vidEl.onloadedmetadata, origMetaHandler, 'bindVideoControls onloadedmetadata must never be overwritten');

    vidEl.duration = 90;
    vidEl.dispatchEvent('loadedmetadata');
    assert.strictEqual(seeker.max, '90', 'original loadedmetadata UI handler must still run');
  });

  // 6. 布局切换恢复播放进度与播放态
  await check('6. layout toggle restores _restoreVideoTime & _restoreVideoPaused', async () => {
    const env = buildSandbox();
    const { sandbox, vidEl } = env;
    sandbox.bindVideoControls();
    sandbox.galleryState.videoItems = [
      { name: 'movie.mp4', path: 'movie.mp4', kind: 'backend', grantId: 'g1', rel: 'movie.mp4' },
    ];
    sandbox.galleryState.videoIndex = 0;
    sandbox.galleryState._restoreVideoTime = 63.5;
    sandbox.galleryState._restoreVideoPaused = true;

    sandbox.renderActiveVideo(0);
    assert.strictEqual(sandbox.galleryState._restoreVideoTime, null, 'restore time should be consumed');
    assert.strictEqual(sandbox.galleryState._restoreVideoPaused, null, 'restore paused should be consumed');

    vidEl.duration = 120;
    vidEl.readyState = 1;
    vidEl.dispatchEvent('loadedmetadata');
    assert.strictEqual(vidEl.currentTime, 63.5, 'must seek to restored timestamp on loadedmetadata');
    assert.strictEqual(vidEl.paused, true, 'must keep paused state when _restoreVideoPaused=true');
  });

  // 7. 目录树局部更新（不重写 innerHTML）+ 分屏模式下不误刷图片树
  await check('7. video tree partial O(1) active update & split-mode isolation from image tree', async () => {
    const env = buildSandbox();
    const { sandbox, vidTree, imgTree } = env;
    sandbox.galleryState.viewMode = 'split';
    sandbox.galleryState.focus = 'image'; // 焦点在图片侧
    sandbox.galleryState.items = [{ name: 'p1.png', path: 'p1.png' }];
    sandbox.galleryState.videoItems = [
      { name: 'v0.mp4', path: 'v0.mp4', kind: 'backend', grantId: 'g1', rel: 'v0.mp4' },
      { name: 'v1.mp4', path: 'v1.mp4', kind: 'backend', grantId: 'g1', rel: 'v1.mp4' },
      { name: 'v2.mp4', path: 'v2.mp4', kind: 'backend', grantId: 'g1', rel: 'v2.mp4' },
    ];
    sandbox.renderVideoTreePanel();
    const vidWritesAfterInit = vidTree._innerHTMLWrites;
    const imgWritesBefore = imgTree._innerHTMLWrites;

    sandbox.setVideoActive(1);
    sandbox.setVideoActive(2);

    assert.strictEqual(vidTree._innerHTMLWrites, vidWritesAfterInit, 'switching video must not rewrite video tree innerHTML');
    assert.strictEqual(imgTree._innerHTMLWrites, imgWritesBefore, 'switching video while focus=image must not touch image tree');
    const actNode = vidTree.querySelector('.gallery-tree-node.active');
    assert.ok(actNode && actNode.getAttribute('data-vid-idx') === '2', 'active class must move to node 2');
    assert.ok(actNode._scrolledIntoView >= 1, 'active video node should scrollIntoView');
  });

  // 8. clearActiveSideTree(true) 与 cleanupGallery() 清理预热、视频元素和控件状态
  await check('8. clearActiveSideTree(true) & cleanupGallery abort warm-up and reset UI', async () => {
    const env = buildSandbox();
    const { sandbox, vidEl, seeker, timeTxt, statusEl, fetches } = env;
    sandbox.bindVideoControls();
    sandbox.galleryState.videoItems = [
      { name: 'v0.mp4', path: 'v0.mp4', kind: 'backend', grantId: 'g1', rel: 'v0.mp4' },
      { name: 'v1.mp4', path: 'v1.mp4', kind: 'backend', grantId: 'g1', rel: 'v1.mp4' },
    ];
    sandbox.setVideoActive(0);
    vidEl.dispatchEvent('canplay');
    await sleep(280);
    const sig1 = fetches[0].opts.signal;
    assert.strictEqual(sig1.aborted, false);

    seeker.value = '55';
    timeTxt.textContent = '00:55 / 02:00';
    statusEl.textContent = 'Buffering...';
    statusEl.style.display = '';

    sandbox.clearActiveSideTree(true);
    assert.strictEqual(sig1.aborted, true, 'clearActiveSideTree(true) must abort in-flight warm fetch');
    assert.strictEqual(vidEl.getAttribute('src'), null);
    assert.strictEqual(seeker.value, '0');
    assert.strictEqual(timeTxt.textContent, '00:00 / 00:00');
    assert.strictEqual(statusEl.style.display, 'none');

    // 重新加载再验证 cleanupGallery()
    sandbox.galleryState.videoItems = [
      { name: 'v2.mp4', path: 'v2.mp4', kind: 'backend', grantId: 'g1', rel: 'v2.mp4' },
      { name: 'v3.mp4', path: 'v3.mp4', kind: 'backend', grantId: 'g1', rel: 'v3.mp4' },
    ];
    sandbox.setVideoActive(0);
    vidEl.dispatchEvent('canplay');
    await sleep(280);
    const sig2 = fetches[1].opts.signal;
    sandbox.window.cleanupGallery();
    assert.strictEqual(sig2.aborted, true, 'cleanupGallery must abort in-flight warm fetch');
    assert.strictEqual(vidEl.getAttribute('src'), null, 'cleanupGallery must unload video src');
  });

  // 9. gallery-meta.js 回归：分屏按侧隔离取消 + abort 不污染 metaCache + 非 faststart MP4 尾部 Range 解析
  await check('9. gallery-meta per-side abort isolation, no abort cache poison & tail moov MP4 parsing', async () => {
    const mp4 = buildNonFaststartMP4WithPrompt('a majestic golden dragon over snowy peaks');
    const totalSize = 5 * 1024 * 1024;
    const reqLog = [];

    const imgMain = makeElement('div', 'gallery-main');
    const imgSidebar = makeElement('div', 'gallery-meta-sidebar');
    imgMain.querySelector = (sel) => {
      if (sel === '#gallery-meta-sidebar') return imgSidebar;
      return null;
    };

    const vidMain = makeElement('div', 'gallery-main');
    const vidSidebar = makeElement('div', 'gallery-meta-sidebar');
    const vidMarker = makeElement('video', 'gallery-main-video');
    vidMain.querySelector = (sel) => {
      if (sel === '#gallery-main-video') return vidMarker;
      if (sel === '#gallery-meta-sidebar') return vidSidebar;
      return null;
    };

    let releaseImageReq;
    const env = buildSandbox({
      scripts: ['gallery-state.js', 'gallery-meta.js'],
      querySelectorAll(sel) {
        if (sel === '#gallery-main') return [imgMain, vidMain];
        return [];
      },
      fetch(url, fetchOpts) {
        const u = String(url);
        const rng = fetchOpts && fetchOpts.headers ? fetchOpts.headers.Range : '';
        const sig = fetchOpts && fetchOpts.signal;
        reqLog.push({ url: u, range: rng, signal: sig });

        if (u.indexOf('photo.png') >= 0) {
          return new Promise((resolve, reject) => {
            if (sig) {
              sig.addEventListener('abort', () => {
                const e = new Error('aborted'); e.name = 'AbortError'; reject(e);
              });
            }
            releaseImageReq = () => resolve({
              ok: true,
              status: 200,
              blob: () => Promise.resolve({
                size: 8,
                slice: () => ({ arrayBuffer: () => Promise.resolve(new ArrayBuffer(8)) }),
              }),
            });
          });
        }

        if (u.indexOf('tail.mp4') >= 0) {
          const isHead = rng.indexOf('bytes=0-') === 0;
          const bytes = isHead ? mp4.headSlice : mp4.tailSlice;
          return Promise.resolve({
            ok: true,
            status: 206,
            headers: { get: (k) => (k.toLowerCase() === 'content-range' ? ('bytes 0-100/' + totalSize) : '') },
            arrayBuffer: () => Promise.resolve(bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength)),
          });
        }

        return Promise.resolve({ ok: false, status: 404 });
      },
    });

    const { sandbox } = env;
    sandbox.galleryState.metaOverlayEnabled = true;
    sandbox.galleryState.items = [{ name: 'photo.png', path: 'photo.png', mainURL: '/api/gallery/file?grantId=g&rel=photo.png' }];
    sandbox.galleryState.index = 0;
    sandbox.galleryState.videoItems = [
      { name: 'tail.mp4', path: 'tail.mp4', kind: 'backend', grantId: 'g', rel: 'tail.mp4', mainURL: '/api/gallery/file?grantId=g&rel=tail.mp4' },
      { name: 'clip.webm', path: 'clip.webm', kind: 'backend', grantId: 'g', rel: 'clip.webm', mainURL: '/api/gallery/file?grantId=g&rel=clip.webm' },
    ];
    sandbox.galleryState.videoIndex = 0;

    // 分屏同时触发图片侧与视频侧元数据解析：图片侧请求绝不能被视频侧 abort
    sandbox.renderMetaSidebar(false);
    sandbox.renderMetaSidebar(true);
    await sleep(20);

    const imgReq = reqLog.find((r) => r.url.indexOf('photo.png') >= 0);
    assert.ok(imgReq, 'image metadata fetch should have started');
    assert.strictEqual(imgReq.signal.aborted, false, 'video side renderMetaSidebar must NOT abort image side request');

    // 验证非 faststart MP4 通过尾部 2 MiB Range 正确提取出 prompt
    const tailKey = '/api/gallery/file?grantId=g&rel=tail.mp4';
    assert.strictEqual(
      sandbox.galleryState.metaCache[tailKey],
      'a majestic golden dragon over snowy peaks',
      'tail 2 MiB Range slice must parse moov/udta/meta prompt without ftyp header'
    );
    assert.ok(vidSidebar.innerHTML.indexOf('golden dragon') >= 0);

    // 验证非 MP4 容器（.webm）不白发 Range 请求
    const reqCountBeforeWebm = reqLog.length;
    sandbox.galleryState.videoIndex = 1;
    sandbox.renderMetaSidebar(true);
    await sleep(10);
    assert.strictEqual(reqLog.length, reqCountBeforeWebm, '.webm must not trigger MP4 head/tail Range fetches');

    // 验证同侧连续切条导致旧请求被 abort 时，绝不把 null 写入 metaCache 污染缓存
    const photoKey = '/api/gallery/file?grantId=g&rel=photo.png';
    sandbox.galleryState.items.push({ name: 'photo2.png', path: 'photo2.png', mainURL: '/api/gallery/file?grantId=g&rel=photo2.png' });
    sandbox.galleryState.index = 1;
    sandbox.renderMetaSidebar(false); // 同侧（image）新请求会 abort photo.png
    await sleep(20);
    assert.strictEqual(imgReq.signal.aborted, true, 'same-side navigation should abort superseded image request');
    assert.strictEqual(
      Object.prototype.hasOwnProperty.call(sandbox.galleryState.metaCache, photoKey),
      false,
      'aborted request must NEVER poison metaCache with null'
    );
    if (releaseImageReq) releaseImageReq();
  });

  // 10. waiting/stalled 状态徽标 + error 后 HEAD 403/404 细化诊断提示
  await check('10. buffering status badge & error HEAD 403/404 diagnostic feedback', async () => {
    let headStatus = 403;
    const headCalls = [];
    const env = buildSandbox({
      fetch(url, fetchOpts) {
        if (fetchOpts && fetchOpts.method === 'HEAD') {
          headCalls.push(String(url));
          return Promise.resolve({ ok: false, status: headStatus });
        }
        return Promise.resolve({ ok: true, status: 206, arrayBuffer: () => Promise.resolve(new ArrayBuffer(8)) });
      },
    });
    const { sandbox, vidEl, statusEl } = env;
    sandbox.bindVideoControls();
    sandbox.galleryState.videoItems = [
      { name: 'a.mp4', path: 'a.mp4', kind: 'backend', grantId: 'g1', rel: 'a.mp4' },
    ];
    sandbox.setVideoActive(0);

    // waiting 180ms 后显示 Buffering...，canplay 立即隐藏
    vidEl.dispatchEvent('waiting');
    await sleep(210);
    assert.strictEqual(statusEl.textContent, 'Buffering...');
    assert.strictEqual(statusEl.style.display, '');
    vidEl.dispatchEvent('canplay');
    assert.strictEqual(statusEl.style.display, 'none');

    // error + HEAD 403 -> Grant expired 细化提示
    headStatus = 403;
    vidEl.error = { code: 4 };
    vidEl.dispatchEvent('error');
    await sleep(20);
    assert.strictEqual(headCalls.length, 1);
    assert.ok(statusEl.textContent.indexOf('Grant expired') >= 0, '403 HEAD should show grant expired message');
    assert.strictEqual(statusEl.classList.contains('is-error'), true);

    // error + HEAD 404 -> File not found 细化提示
    headStatus = 404;
    vidEl.dispatchEvent('error');
    await sleep(20);
    assert.ok(statusEl.textContent.indexOf('not found') >= 0, '404 HEAD should show file not found message');
  });

  // 11. 滑条按下后移出边界且未改值松手：window pointerup 兜底释放 isSeeking
  await check('11. releasing pointer outside seeker releases isSeeking lock via window listener', async () => {
    const env = buildSandbox();
    const { sandbox, vidEl, seeker } = env;
    sandbox.bindVideoControls();
    vidEl.duration = 200;
    vidEl.dispatchEvent('loadedmetadata');

    seeker.value = '10';
    seeker.dispatchEvent('pointerdown');
    // 拖拽期间 timeupdate 被锁住
    vidEl.currentTime = 50;
    vidEl.dispatchEvent('timeupdate');
    assert.strictEqual(seeker.value, '10');

    // 在滑条外部松手（未触发 seeker 的 pointerup/change），通过 window pointerup 兜底释放
    sandbox.window.dispatchEvent('pointerup');
    vidEl.currentTime = 55;
    vidEl.dispatchEvent('timeupdate');
    assert.strictEqual(seeker.value, '55', 'window pointerup must release isSeeking so timeupdate resumes');
  });

  // 12. 加载中手动暂停不反拉播放 + 切到异步视频前立即暂停卸载旧视频
  await check('12. manual pause during load stays paused & async switch unloads previous video first', async () => {
    let resolveB;
    const env = buildSandbox({
      ensureMainSrc(item) {
        if (item.name === 'asyncB.mp4') {
          return new Promise((r) => {
            resolveB = () => { item.mainURL = 'blob:async-B'; r(); };
          });
        }
        return Promise.resolve();
      },
    });
    const { sandbox, vidEl, elements } = env;
    sandbox.bindVideoControls();
    sandbox.galleryState.videoPlayingState = true;
    sandbox.galleryState.videoItems = [
      { name: 'a.mp4', path: 'a.mp4', kind: 'backend', grantId: 'g1', rel: 'a.mp4' },
      { name: 'asyncB.mp4', path: 'asyncB.mp4', kind: 'fs' },
    ];

    // 切到 a.mp4（loading 中），用户手动点 Pause 按钮
    sandbox.setVideoActive(0);
    assert.strictEqual(vidEl.paused, false);
    const playCallsBeforePause = vidEl._playCalls;
    elements['gallery-vid-play'].onclick(); // 手动暂停
    assert.strictEqual(vidEl.paused, true);
    assert.strictEqual(sandbox.galleryState.videoPlayingState, false);

    // 晚到的 loadedmetadata 绝不能重新调用 play()
    vidEl.readyState = 1;
    vidEl.dispatchEvent('loadedmetadata');
    assert.strictEqual(vidEl._playCalls, playCallsBeforePause, 'loadedmetadata must not resume after manual pause');
    assert.strictEqual(vidEl.paused, true);

    // 正在播放 a.mp4 时切到慢异步 asyncB.mp4：等待 ensureMainSrc 期间必须立即卸载 a.mp4
    sandbox.galleryState.videoPlayingState = true;
    vidEl.play();
    const pausesBeforeSwitch = vidEl._pauseCalls;
    sandbox.setVideoActive(1);
    assert.ok(vidEl._pauseCalls > pausesBeforeSwitch, 'previous video must be paused immediately before async ensureMainSrc');
    assert.strictEqual(vidEl.getAttribute('src'), null, 'previous video src must be unloaded while waiting for async item');

    resolveB();
    await sleep(15);
    assert.strictEqual(vidEl.getAttribute('src'), 'blob:async-B');
  });

  // 13. _restoreVideoTime 绑定目标防跨条目串扰 + 关侧栏/离页中止在途元数据请求
  await check('13. restoreVideoTime scoped to target & closing meta sidebar / leaving page aborts fetches', async () => {
    const signals = [];
    const env = buildSandbox({
      scripts: ['gallery-state.js', 'gallery-video.js', 'gallery-meta.js', 'gallery.js'],
      querySelectorAll(sel) {
        if (sel === '#gallery-main') {
          const m = makeElement('div', 'gallery-main');
          const sb = makeElement('div', 'gallery-meta-sidebar');
          m.querySelector = (q) => (q === '#gallery-meta-sidebar' ? sb : null);
          return [m];
        }
        return [];
      },
      fetch(url, fetchOpts) {
        if (fetchOpts && fetchOpts.signal) signals.push(fetchOpts.signal);
        return new Promise((_, reject) => {
          if (fetchOpts && fetchOpts.signal) {
            fetchOpts.signal.addEventListener('abort', () => {
              const e = new Error('aborted'); e.name = 'AbortError'; reject(e);
            });
          }
        });
      },
    });
    const { sandbox, vidEl } = env;
    sandbox.bindVideoControls();

    // _restoreVideoTime 绑定的是 a.mp4（index 0），切到 b.mp4（index 1）时绝不能误恢复 77s
    sandbox.galleryState.videoItems = [
      { name: 'a.mp4', path: 'a.mp4', kind: 'backend', grantId: 'g1', rel: 'a.mp4' },
      { name: 'b.mp4', path: 'b.mp4', kind: 'backend', grantId: 'g1', rel: 'b.mp4' },
    ];
    sandbox.galleryState._restoreVideoTime = 77;
    sandbox.galleryState._restoreVideoPaused = false;
    sandbox.galleryState._restoreVideoSrc = '/api/gallery/file?grantId=g1&rel=a.mp4';
    sandbox.galleryState._restoreVideoIndex = 0;

    sandbox.setVideoActive(1);
    vidEl.duration = 200;
    vidEl.readyState = 1;
    vidEl.dispatchEvent('loadedmetadata');
    assert.strictEqual(vidEl.currentTime, 0, 'stale _restoreVideoTime for video A must not apply to video B');

    // 打开元数据侧栏发起请求，关闭侧栏应立刻 abort
    sandbox.galleryState.items = [{ name: 'p.png', path: 'p.png', mainURL: '/api/gallery/file?grantId=g1&rel=p.png' }];
    sandbox.galleryState.index = 0;
    sandbox.toggleMetaOverlay(); // open
    await sleep(10);
    assert.strictEqual(signals.length, 1);
    assert.strictEqual(signals[0].aborted, false);
    sandbox.toggleMetaOverlay(); // close -> abort
    assert.strictEqual(signals[0].aborted, true, 'closing meta sidebar must abort in-flight metadata request');

    // 重新打开后调用 cleanupGallery() 同样应 abort
    sandbox.toggleMetaOverlay(); // open
    await sleep(10);
    assert.strictEqual(signals.length, 2);
    assert.strictEqual(signals[1].aborted, false);
    sandbox.window.cleanupGallery();
    assert.strictEqual(signals[1].aborted, true, 'cleanupGallery must abort in-flight metadata request');
  });

  if (failures > 0) {
    console.error(`\n${failures} test(s) failed.`);
    process.exit(1);
  }
  console.log('\nAll gallery-video tests passed.');
})();
