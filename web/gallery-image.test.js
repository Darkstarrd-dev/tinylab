// web/gallery-image.test.js
// Zero-dependency Node contract test for Gallery Image Viewer stability,
// race guard, bounded LRU, thumbnail scheduler, wrap-around, backend node delete,
// metadata Range/abort, exclude non-reflow, AI review pack isolation & split clear.
//
// Run:  node web/gallery-image.test.js

'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

const ROOT = path.resolve(__dirname, '..');
function readRepoFile(rel) {
  return fs.readFileSync(path.join(ROOT, rel), 'utf8');
}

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
    className: '',
    style: {},
    dataset: {},
    classList: makeClassList(''),
    textContent: '',
    value: '',
    isConnected: true,
    children: [],
    parentNode: null,
    _innerHTML: '',
    setAttribute(k, v) { attrs[k] = String(v); if (k === 'id') el.id = String(v); },
    getAttribute(k) { return Object.prototype.hasOwnProperty.call(attrs, k) ? attrs[k] : null; },
    removeAttribute(k) { delete attrs[k]; if (k === 'src') el._src = ''; },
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
      (listeners[e.type] || []).slice().forEach((fn) => fn.call(el, e));
    },
    appendChild(child) {
      child.parentNode = el;
      el.children.push(child);
      return child;
    },
    contains(target) {
      if (target === el) return true;
      return el.children.some((c) => c === target || (c.contains && c.contains(target)));
    },
    remove() {
      el.isConnected = false;
    },
    querySelector(sel) {
      if (sel.startsWith('#')) {
        const want = sel.slice(1);
        for (const c of el.children) {
          if (c.id === want) return c;
          const found = c.querySelector && c.querySelector(sel);
          if (found) return found;
        }
      }
      return null;
    },
    querySelectorAll() { return []; },
    scrollIntoView() {},
    focus() {},
  };
  Object.defineProperty(el, 'innerHTML', {
    configurable: true,
    get() { return el._innerHTML; },
    set(v) { el._innerHTML = String(v); },
  });
  return el;
}

function makeImgElement(id) {
  const el = makeElement('img', id);
  el._src = '';
  el.naturalWidth = 1280;
  el.naturalHeight = 720;
  el.complete = false;
  Object.defineProperty(el, 'src', {
    configurable: true,
    get() { return el._src; },
    set(v) {
      el._src = String(v || '');
      el.setAttribute('src', el._src);
    },
  });
  return el;
}

function buildSandbox(opts) {
  opts = opts || {};
  const elements = Object.create(null);
  const docListeners = Object.create(null);

  const imgEl = makeImgElement('gallery-main-img');
  const pathEl = makeElement('div', 'gallery-path');
  const infoEl = makeElement('span', 'gallery-info');
  const emptyEl = makeElement('div', 'gallery-empty');
  const statusEl = makeElement('div', 'gallery-img-status');
  statusEl.style.display = 'none';
  const delOverlay = makeElement('div', 'gallery-delete-overlay');
  const exInd = makeElement('div', 'gallery-exclude-indicator');
  const thumbsWrap = makeElement('div', 'gallery-thumbnails');
  const treePanel = makeElement('div', 'gallery-tree-panel');
  const vidTreePanel = makeElement('div', 'gallery-video-tree-panel');
  const layoutEl = makeElement('div', 'gallery-layout');

  const imgPane = makeElement('div', 'gallery-pane-image');
  const imgMsg = makeElement('span', 'gallery-toolbar-msg');
  imgPane.appendChild(imgMsg);
  imgPane.appendChild(statusEl);

  const vidPane = makeElement('div', 'gallery-pane-video');
  const vidMsg = makeElement('span', 'gallery-toolbar-msg');
  vidPane.appendChild(vidMsg);

  [
    imgEl, pathEl, infoEl, emptyEl, delOverlay, exInd,
    thumbsWrap, treePanel, vidTreePanel, layoutEl, imgPane, vidPane,
  ].forEach((e) => { elements[e.id] = e; });

  const revoked = [];
  let blobSeq = 0;
  const fetches = [];

  const sandbox = {
    window: {},
    console,
    setTimeout,
    clearTimeout,
    setInterval,
    clearInterval,
    AbortController,
    Promise,
    Map,
    Set,
    Array,
    Object,
    Math,
    Number,
    String,
    Boolean,
    JSON,
    Date,
    DataView,
    Uint8Array,
    ArrayBuffer,
    Error,
    encodeURIComponent,
    decodeURIComponent,
    parseInt,
    isNaN,
    crypto: require('crypto').webcrypto,
    URL: {
      createObjectURL: () => 'blob:mock-' + (++blobSeq),
      revokeObjectURL: (u) => { revoked.push(u); },
    },
    FsApi: {
      BlobTracker: {
        create: () => 'blob:mock-' + (++blobSeq),
        revoke: (u) => { revoked.push(u); },
      },
    },
    IntersectionObserver: function MockIO(cb) {
      this._cb = cb;
      this.observe = () => {};
      this.disconnect = () => {};
    },
    document: {
      activeElement: null,
      readyState: 'loading',
      body: { classList: makeClassList('') },
      documentElement: {},
      getElementById: (id) => {
        if (opts.getElementById) {
          const custom = opts.getElementById(id);
          if (custom !== undefined) return custom;
        }
        return elements[id] || null;
      },
      createElement: (tag) => (tag === 'img' ? makeImgElement('') : makeElement(tag, '')),
      querySelector: (sel) => (opts.querySelector ? opts.querySelector(sel) : null),
      querySelectorAll: (sel) => (opts.querySelectorAll ? opts.querySelectorAll(sel) : []),
      addEventListener: (type, fn, capture) => {
        const k = type + ':' + (capture ? 'c' : 'b');
        if (!docListeners[k]) docListeners[k] = [];
        docListeners[k].push(fn);
      },
      removeEventListener: (type, fn, capture) => {
        const k = type + ':' + (capture ? 'c' : 'b');
        if (!docListeners[k]) return;
        docListeners[k] = docListeners[k].filter((f) => f !== fn);
      },
    },
    fetch: (url, fetchOpts) => {
      fetches.push({ url: String(url), opts: fetchOpts || {} });
      if (opts.fetch) return opts.fetch(url, fetchOpts);
      return Promise.resolve({
        ok: true,
        status: 200,
        headers: { get: () => '' },
        json: async () => ({ ok: true }),
        blob: async () => ({ size: 1234, arrayBuffer: async () => new ArrayBuffer(8) }),
        arrayBuffer: async () => new ArrayBuffer(8),
      });
    },
    T: (k) => k,
    t: (k) => k,
    pgEscapeHtml: (s) => String(s),
    pgShowModal: () => {},
    pgCloseModal: () => {},
    autoBalanceFullscreenSplitRatio: () => {},
    renderMetaSidebar: () => {},
    updateVideoDirStructure: () => {},
    renderActiveVideo: () => {},
    updateLayoutMode: () => {},
    updateFocusUIOnly: () => {},
    flashFocusOverlay: () => {},
    Shortcuts: {
      matchEvent: () => false,
      matchBinding: () => false,
      formatAction: () => '',
      effective: () => ({}),
      formatBinding: () => 'Alt+P',
    },
  };
  sandbox.window = sandbox;
  sandbox.window.window = sandbox;

  const ctx = vm.createContext(sandbox);
  const scripts = opts.scripts || [
    'gallery-state.js',
    'gallery-io.js',
    'gallery-tree.js',
    'gallery-fullscreen.js',
  ];
  for (const sc of scripts) {
    const src = readRepoFile('web/playground/static-pg/gallery/' + sc);
    vm.runInContext(src, ctx, { filename: sc });
  }
  sandbox.galleryState = vm.runInContext('galleryState', ctx);
  return {
    sandbox, ctx, elements, imgEl, pathEl, infoEl, emptyEl, statusEl,
    thumbsWrap, treePanel, layoutEl, imgPane, vidPane, imgMsg, vidMsg,
    revoked, fetches, docListeners,
  };
}

function buildPNGWithPromptText(promptJson) {
  const sig = Buffer.from([0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A]);
  function chunk(type, data) {
    const b = Buffer.alloc(12 + data.length);
    b.writeUInt32BE(data.length, 0);
    b.write(type, 4, 4, 'ascii');
    data.copy(b, 8);
    return b;
  }
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(64, 0);
  ihdr.writeUInt32BE(64, 4);
  const textPayload = Buffer.concat([Buffer.from('prompt', 'latin1'), Buffer.from([0]), Buffer.from(promptJson, 'latin1')]);
  return Buffer.concat([sig, chunk('IHDR', ihdr), chunk('tEXt', textPayload), chunk('IDAT', Buffer.from([1, 2, 3])), chunk('IEND', Buffer.alloc(0))]);
}

async function main() {
  console.log('Running web/gallery-image.test.js ...');

  // 1. GI-01: 切图竞态保护 + 消除二次 getItemBlob 下载
  await check('1. GI-01: stale slow image cannot overwrite newer switch & single getItemBlob per switch', async () => {
    const env = buildSandbox();
    const { sandbox, imgEl, infoEl } = env;

    let blobCalls = 0;
    const item0 = {
      name: 'slow.jpg', path: 'dir/slow.jpg', kind: 'zip', sessionId: 's1', zipPath: 'slow.jpg', size: 0,
      getBlob: () => {
        blobCalls++;
        return sleep(80).then(() => ({ size: 4096 }));
      },
    };
    const item1 = {
      name: 'fast.jpg', path: 'dir/fast.jpg', kind: 'zip', sessionId: 's1', zipPath: 'fast.jpg', size: 0,
      getBlob: () => {
        blobCalls++;
        return sleep(10).then(() => ({ size: 2048 }));
      },
    };
    sandbox.galleryState.items = [item0, item1];
    sandbox.updateDirStructure();

    // 连续触发慢图 0 -> 快图 1
    sandbox.setActive(0);
    sandbox.setActive(1);

    await sleep(30);
    assert.strictEqual(sandbox.galleryState.index, 1);
    assert.ok(item1.mainURL, 'item1 should have resolved mainURL');
    assert.strictEqual(imgEl.src, item1.mainURL, 'imgEl.src must point to newer item1');
    imgEl.naturalWidth = 800;
    imgEl.naturalHeight = 600;
    imgEl.onload && imgEl.onload();
    assert.ok(infoEl.textContent.includes('800x600'), 'info should use naturalWidth/naturalHeight');
    assert.ok(infoEl.textContent.includes('2.0 KB'), 'info should show size from first blob');

    // 等慢图 0 的 Promise 返回：绝对不能覆盖 imgEl.src 或 infoEl
    await sleep(90);
    assert.strictEqual(imgEl.src, item1.mainURL, 'slow item0 must NOT overwrite imgEl.src');
    assert.ok(infoEl.textContent.includes('800x600'), 'slow item0 must NOT overwrite infoEl');
    // 校验每张图只调用了一次 getItemBlob（彻底消除 updateInfo 二次下载）
    assert.strictEqual(blobCalls, 2, 'each item should call getItemBlob at most once (no double download)');
  });

  // 2. GI-02: 离页切回 clearObjectURLs 重置 thumbReady=false + 有界 Blob LRU 自动 revoke
  await check('2. GI-02: clearObjectURLs resets thumbReady & bounded LRU evicts oldest inactive blob', async () => {
    const env = buildSandbox();
    const { sandbox, revoked } = env;

    const items = [];
    for (let i = 0; i < 30; i++) {
      items.push({ name: `p${i}.jpg`, path: `d/p${i}.jpg`, kind: 'plain', size: 100 });
    }
    sandbox.galleryState.items = items;
    sandbox.galleryState.index = 29; // 当前活跃项为最后一张

    // 塞入 30 张主图 blob URL，超过 MAIN_BLOB_LRU_MAX(24) 后应自动淘汰最旧的 6 张
    for (let i = 0; i < 30; i++) {
      sandbox.setMainURL(items[i], sandbox.FsApi.BlobTracker.create());
    }
    assert.strictEqual(items[0].mainURL, null, 'oldest mainURL should be evicted');
    assert.ok(items[29].mainURL, 'active item mainURL must be retained');
    assert.strictEqual(revoked.length, 6, '6 oldest main blob URLs should be revoked');

    // 验证 clearObjectURLs 必须重置 thumbReady = false
    items[29].thumbURL = sandbox.FsApi.BlobTracker.create();
    items[29].thumbReady = true;
    items[29]._thumbLoading = true;
    sandbox.clearObjectURLs();
    assert.strictEqual(items[29].thumbURL, null);
    assert.strictEqual(items[29].thumbReady, false, 'clearObjectURLs MUST reset thumbReady = false');
    assert.strictEqual(items[29]._thumbLoading, false);
  });

  // 3. GI-03: 缩略图调度器并发上限 <= 2 且 cancelAllThumbs 立即中止在途请求并清空队列
  await check('3. GI-03: thumbnail scheduler caps concurrency <= 2 & cancelAllThumbs aborts in-flight', async () => {
    let inFlight = 0;
    let peak = 0;
    const signals = [];
    const resolvers = [];

    const env = buildSandbox({
      fetch(url, fetchOpts) {
        if (String(url).indexOf('/api/gallery/thumb') === 0) {
          inFlight++;
          if (inFlight > peak) peak = inFlight;
          const sig = fetchOpts && fetchOpts.signal;
          signals.push(sig);
          return new Promise((resolve, reject) => {
            if (sig) {
              sig.addEventListener('abort', () => {
                inFlight--;
                const e = new Error('aborted'); e.name = 'AbortError'; reject(e);
              });
            }
            resolvers.push(() => {
              inFlight--;
              resolve({ ok: true, status: 200, blob: async () => ({ size: 512 }) });
            });
          });
        }
        return Promise.resolve({ ok: true, status: 200, json: async () => ({}) });
      },
    });
    const { sandbox } = env;

    const items = [];
    for (let i = 0; i < 20; i++) {
      items.push({
        name: `t${i}.png`, path: `dir/t${i}.png`, kind: 'backend', grantId: 'g1', rel: `t${i}.png`,
        thumbImgEl: makeImgElement(''), thumbDivEl: makeElement('div', ''),
      });
    }
    const promises = items.map((it) => sandbox.ensureThumb(it));
    await sleep(10);
    assert.strictEqual(peak, 2, 'peak thumbnail concurrency must be capped at 2');
    assert.strictEqual(inFlight, 2, 'only 2 thumbnails should be active at once');

    // 切目录调用 cancelAllThumbs()：在途 signal.aborted === true 且队列清空
    sandbox.cancelAllThumbs();
    await Promise.all(promises);
    assert.ok(signals.length === 2 && signals.every((s) => s && s.aborted), 'in-flight thumbnail fetches must be aborted');
    assert.strictEqual(items.every((it) => !it._thumbLoading), true, 'all _thumbLoading flags must be reset');
  });

  // 4. GI-04: 首尾边界回绕
  await check('4. GI-04: goPrev at 0 wraps to n-1 and goNext at n-1 wraps to 0', async () => {
    const env = buildSandbox();
    const { sandbox } = env;
    sandbox.galleryState.items = [
      { name: 'a.jpg', path: 'a.jpg', kind: 'backend', grantId: 'g1', rel: 'a.jpg' },
      { name: 'b.jpg', path: 'b.jpg', kind: 'backend', grantId: 'g1', rel: 'b.jpg' },
      { name: 'c.jpg', path: 'c.jpg', kind: 'backend', grantId: 'g1', rel: 'c.jpg' },
    ];
    sandbox.updateDirStructure();
    sandbox.setActive(0);
    assert.strictEqual(sandbox.galleryState.index, 0);
    sandbox.goPrev();
    assert.strictEqual(sandbox.galleryState.index, 2, 'goPrev from 0 must wrap to last item');
    sandbox.goNext();
    assert.strictEqual(sandbox.galleryState.index, 0, 'goNext from last must wrap to 0');
  });

  // 5. GI-05: Backend 节点级删除全面走 grantId + rel（零遗留 path/rootDirPath/zipAbsPath）
  await check('5. GI-05: backend node delete uses grantId+rel for disk-root, disk-subdir & zip-subdir', async () => {
    const calls = [];
    const env = buildSandbox({
      fetch(url, fetchOpts) {
        calls.push({ url: String(url), method: (fetchOpts && fetchOpts.method) || 'GET', body: fetchOpts && fetchOpts.body });
        return Promise.resolve({
          ok: true, status: 200,
          arrayBuffer: async () => new ArrayBuffer(16),
          json: async () => ({ ok: true }),
        });
      },
    });
    const { sandbox } = env;

    const b1 = { name: '1.jpg', path: 'sub/1.jpg', kind: 'backend', grantId: 'g-dir', rel: 'sub/1.jpg' };
    const b2 = { name: '2.jpg', path: 'sub/2.jpg', kind: 'backend', grantId: 'g-dir', rel: 'sub/2.jpg' };
    const bRoot = { name: 'r.jpg', path: 'r.jpg', kind: 'backend', grantId: 'g-dir', rel: 'r.jpg' };
    sandbox.galleryState.items = [bRoot, b1, b2];

    assert.strictEqual(sandbox.itemsInNode('Root', bRoot, 'disk-root', null, null).length, 3, 'itemsInNode disk-root must match backend grantId items');
    assert.strictEqual(sandbox.itemsInNode('sub', b1, 'disk-subdir', null, null).length, 2, 'itemsInNode disk-subdir must match backend sub items');
    assert.strictEqual(sandbox.canNodeDiskDelete('disk-root', bRoot, null), true);
    assert.strictEqual(sandbox.canNodeDiskDelete('disk-subdir', b1, null), true);

    await sandbox.deleteNodeFromDisk('disk-subdir', b1, 'sub', null, null, [b1, b2]);
    const fsDel = calls.find((c) => c.url === '/api/gallery/fs' && c.method === 'DELETE');
    assert.ok(fsDel, 'disk-subdir delete must call DELETE /api/gallery/fs');
    const fsPayload = JSON.parse(fsDel.body);
    assert.strictEqual(fsPayload.grantId, 'g-dir');
    assert.strictEqual(fsPayload.rel, 'sub');
    assert.strictEqual(fsPayload.recursive, true);
    assert.strictEqual(fsPayload.path, undefined, 'must NEVER send legacy raw path');

    // 验证 legacy zip-subdir 写回走 grantId + rel 而非 zipAbsPath
    calls.length = 0;
    const z1 = { name: 'a.png', path: 'p.zip/ch1/a.png', kind: 'zip', sessionId: 'sid1', zipPath: 'ch1/a.png', grantId: 'g-dir', zipRel: 'packs/p.zip' };
    sandbox.galleryState.items = [z1];
    await sandbox.deleteNodeFromDisk('zip-subdir', z1, 'p.zip/ch1', 'sid1', null, [z1]);
    const wb = calls.find((c) => c.url === '/api/gallery/zip-writeback');
    assert.ok(wb, 'zip-subdir delete must call /api/gallery/zip-writeback');
    const wbPayload = JSON.parse(wb.body);
    assert.strictEqual(wbPayload.sessionId, 'sid1');
    assert.strictEqual(wbPayload.grantId, 'g-dir');
    assert.strictEqual(wbPayload.rel, 'packs/p.zip');
    assert.strictEqual(wbPayload.path, undefined, 'must NEVER send legacy zipAbsPath');
  });

  // 6. GI-09 & GI-13: 元数据侧栏（非 PNG 零请求 + backend PNG Range 探测 + 离页不吞 Escape）
  await check('6. GI-09/GI-13: meta skips non-PNG, probes backend PNG via Range & yields Escape off-page', async () => {
    const pngBuf = buildPNGWithPromptText(JSON.stringify({ prompt: 'a calm lake', model: 'flux' }));
    const metaReqs = [];
    let layoutPresent = true;

    const env = buildSandbox({
      scripts: ['gallery-state.js', 'gallery-meta.js'],
      getElementById: (id) => (id === 'gallery-layout' ? (layoutPresent ? makeElement('div', 'gallery-layout') : null) : undefined),
      fetch(url, fetchOpts) {
        metaReqs.push({ url: String(url), range: fetchOpts && fetchOpts.headers && fetchOpts.headers.Range });
        return Promise.resolve({
          ok: true, status: 206,
          arrayBuffer: async () => pngBuf.buffer.slice(pngBuf.byteOffset, pngBuf.byteOffset + pngBuf.byteLength),
        });
      },
    });
    const { sandbox, docListeners } = env;

    // 非 PNG 图片（.jpg）零网络请求直接返回 null
    const jpgMeta = await sandbox.readItemMetadata({ name: 'a.jpg', path: 'a.jpg', kind: 'backend', grantId: 'g1', rel: 'a.jpg' }, 'image');
    assert.strictEqual(jpgMeta, null);
    assert.strictEqual(metaReqs.length, 0, 'non-PNG image must not trigger any fetch');

    // backend PNG 走 256 KiB Range 请求并成功解析 Comfy/TinyLab prompt
    const pngMeta = await sandbox.readItemMetadata({ name: 'b.png', path: 'b.png', kind: 'backend', grantId: 'g1', rel: 'b.png' }, 'image');
    assert.strictEqual(metaReqs.length, 1);
    assert.strictEqual(metaReqs[0].range, 'bytes=0-262143', 'backend PNG must probe via 256 KiB Range');
    assert.strictEqual(pngMeta && pngMeta.prompt, 'a calm lake');

    // 离开 Gallery（gallery-layout 不在文档中）按 Escape 不被吞掉
    sandbox.galleryState.metaOverlayEnabled = true;
    layoutPresent = false;
    let prevented = false;
    const escListeners = docListeners['keydown:c'] || [];
    escListeners.forEach((fn) => fn({
      key: 'Escape',
      preventDefault: () => { prevented = true; },
      stopImmediatePropagation: () => {},
    }));
    assert.strictEqual(prevented, false, 'onMetaOverlayKeyDown must NOT swallow Escape when off gallery page');
    assert.strictEqual(sandbox.galleryState.metaOverlayEnabled, true);
  });

  // 7. GI-11: Exclude 关闭且无新命中时切目录零重排
  await check('7. GI-11: disabled exclude with zero matches skips redundant applyExcludeProjection', async () => {
    const env = buildSandbox({
      scripts: ['gallery-state.js', 'gallery-exclude.js'],
      fetch() {
        return Promise.resolve({
          ok: true, status: 200,
          json: async () => ({ matched: [], matchedHashes: {} }),
        });
      },
    });
    const { sandbox } = env;

    let projCalls = 0;
    const origApply = sandbox.applyExcludeProjection;
    sandbox.applyExcludeProjection = function () {
      projCalls++;
      return origApply.apply(this, arguments);
    };
    sandbox.getDirPath = (p) => (p.includes('/') ? p.split('/').slice(0, -1).join('/') : 'Root');

    sandbox.galleryState.exclude.loaded = true;
    sandbox.galleryState.exclude.config = { enabled: false, scope: 'tail', count: 5 };
    sandbox.galleryState.exclude.count = 3;
    const items = [
      { name: '1.jpg', path: 'dirA/1.jpg', kind: 'backend', grantId: 'g1', rel: 'dirA/1.jpg' },
      { name: '2.jpg', path: 'dirA/2.jpg', kind: 'backend', grantId: 'g1', rel: 'dirA/2.jpg' },
    ];
    sandbox.galleryState.rawItems = items;
    sandbox.galleryState.items = items.slice();

    await sandbox.checkExcludeForDir('dirA');
    assert.strictEqual(projCalls, 0, 'disabled exclude with no matches must NOT trigger applyExcludeProjection');
  });

  // 8. GI-12: AI Review 多 ZIP 包归属校验 + 非 ZIP 空队列防崩 + 并发数写回
  await check('8. GI-12: AI review isolates multi-zip entry indices, guards empty queue & saves concurrency', async () => {
    const env = buildSandbox({
      scripts: ['gallery-state.js', 'gallery-io.js', 'gallery-tree.js', 'gallery-review.js'],
    });
    const { sandbox } = env;

    // 两个 ZIP 包均含 index 0..2
    const pack1 = [0, 1, 2].map((i) => ({ name: `p1_${i}.jpg`, path: `pack1.zip/${i}.jpg`, kind: 'zip', sourceId: 'src-1', index: i }));
    const pack2 = [0, 1, 2].map((i) => ({ name: `p2_${i}.jpg`, path: `pack2.zip/${i}.jpg`, kind: 'zip', sourceId: 'src-2', index: i }));
    sandbox.galleryState.items = pack1.concat(pack2);
    sandbox.updateDirStructure();

    const rs = sandbox.galleryState.reviewState;
    rs.active = true;
    rs.nodeResults['pack2.zip'] = [{ index: 2, path: '2.jpg', isMatch: true }];
    sandbox.applyReviewFilterIncremental({ dir: 'pack2.zip', sourceId: 'src-2' });

    assert.strictEqual(pack2[2].markedForDeletion, true, 'pack2 index 2 must be marked');
    assert.strictEqual(!!pack1[2].markedForDeletion, false, 'pack1 index 2 MUST NOT be cross-marked!');

    // 非 ZIP 节点点击 startReview 不抛异常且不把 rs.active 锁死为 true
    rs.active = false;
    rs.status = null;
    rs.reviewModelId = 'p/m';
    rs.systemPrompt = 'check';
    rs.selectedNodes = ['plainDir'];
    sandbox.galleryState.items = [{ name: 'a.jpg', path: 'plainDir/a.jpg', kind: 'backend', grantId: 'g1', rel: 'plainDir/a.jpg' }];
    sandbox.updateDirStructure();
    assert.doesNotThrow(() => sandbox.startReview());
    assert.strictEqual(rs.active, false, 'empty review queue must return early without locking rs.active');

    // 并发输入框 onchange 写回 rs.concurrency（并夹紧 1..50）
    const concInput = makeElement('input', 'gallery-review-concurrency');
    env.elements['gallery-review-concurrency'] = concInput;
    sandbox.bindReviewEvents();
    concInput.value = '8';
    concInput.onchange();
    assert.strictEqual(rs.concurrency, 8, 'concurrency input must update reviewState.concurrency');
    concInput.value = '99';
    concInput.onchange();
    assert.strictEqual(rs.concurrency, 50, 'concurrency above 50 must clamp to 50');
  });

  // 9. GI-14 & GI-16: 图片侧 Clear 单发 scope='image' & showMsg 分屏独立定时器
  await check('9. GI-14/GI-16: image clear fires single scoped POST & split showMsg uses per-pane timers', async () => {
    const env = buildSandbox();
    const { sandbox, fetches, imgMsg, vidMsg } = env;

    sandbox.galleryState.items = [{ name: 'a.jpg', path: 'a.jpg', kind: 'plain' }];
    sandbox.clearActiveSideTree(false);
    const clearCalls = fetches.filter((f) => f.url === '/api/gallery/clear');
    assert.strictEqual(clearCalls.length, 1, 'clearActiveSideTree(false) must send exactly one /api/gallery/clear');
    assert.deepStrictEqual(JSON.parse(clearCalls[0].opts.body), { scope: 'image' });

    // 分屏左右窗格同时 showMsg，各自拥有独立 _msgTimer 互不清除
    sandbox.galleryState.viewMode = 'split';
    sandbox.showMsg('Left Msg', 'gallery-pane-image');
    sandbox.showMsg('Right Msg', 'gallery-pane-video');
    assert.strictEqual(imgMsg.textContent, 'Left Msg');
    assert.strictEqual(vidMsg.textContent, 'Right Msg');
    assert.ok(imgMsg._msgTimer && vidMsg._msgTimer && imgMsg._msgTimer !== vidMsg._msgTimer,
      'each pane must hold its own independent message timer');
    clearTimeout(imgMsg._msgTimer);
    clearTimeout(vidMsg._msgTimer);
  });

  // 10. i18n 完整性校验（gallery* 相关 en/cn 双向对齐）
  await check('10. i18n integrity: gallery en/cn keys remain strictly aligned', async () => {
    const i18nSrc = readRepoFile('web/static/i18n.js');
    const i18nSandbox = {
      window: {},
      localStorage: { getItem: () => null, setItem: () => {} },
      document: { documentElement: {} },
      console,
    };
    vm.runInNewContext(i18nSrc + '\n;window.__L = typeof L !== "undefined" ? L : window.L;', i18nSandbox, { filename: 'web/static/i18n.js' });
    const dict = i18nSandbox.window.__L;
    assert.ok(dict && dict.en && dict.cn);
    const enKeys = Object.keys(dict.en).filter((k) => k.startsWith('gallery') || k.startsWith('gm') || k.startsWith('gf')).sort();
    const cnKeys = Object.keys(dict.cn).filter((k) => k.startsWith('gallery') || k.startsWith('gm') || k.startsWith('gf')).sort();
    assert.deepStrictEqual(enKeys, cnKeys, 'gallery/gm/gf en & cn keys must match');
    for (const k of enKeys) {
      assert.ok(typeof dict.en[k] === 'string' && dict.en[k].length > 0, 'en.' + k + ' non-empty');
      assert.ok(typeof dict.cn[k] === 'string' && dict.cn[k].length > 0, 'cn.' + k + ' non-empty');
    }
  });

  // 11. 审核整改回归：P1-1(_cacheBust)、P1-2(HEAD 403/404 诊断)、P1-3(图片侧 webp/gif 零请求)、P2-2(onLoaded 单次)、P2-3(_rawNodePredicate rootHandle 守卫)
  await check('11. Audit fixes: cacheBust overwrite, direct HEAD 403/404, image webp/gif meta skip, single onLoaded & rawNodePredicate guard', async () => {
    // 11a. P1-1: 同名原地覆盖递增 _cacheBust，直连主图 URL 与缩略图 URL 均附加变化后的 _v=
    const envBatch = buildSandbox({
      scripts: ['gallery-state.js', 'gallery-io.js', 'gallery-tree.js', 'gallery-edit-batch.js'],
    });
    const bItem = { name: 'a.png', rel: 'dir/a.png', path: 'dir/a.png', kind: 'backend', grantId: 'g1', mainURL: '/api/gallery/file?grantId=g1&rel=dir%2Fa.png', thumbReady: true };
    envBatch.sandbox.galleryState.items = [bItem];
    envBatch.sandbox.galleryState.index = 0;
    vm.runInContext('_batchJobs = [{ item: galleryState.items[0], overwritten: true, outputName: "a.png", error: null }]; _refreshTreeBatchOutputs();', envBatch.ctx);
    assert.ok(bItem._cacheBust > 0, 'same-name overwrite must set _cacheBust');
    const urlAfter1 = envBatch.sandbox.getImageDirectURL(bItem);
    const thumbAfter1 = envBatch.sandbox._buildThumbBackendURL(bItem);
    assert.ok(urlAfter1.includes('&_v=' + bItem._cacheBust), 'direct image URL must include _v cacheBust');
    assert.ok(thumbAfter1.includes('&_v=' + bItem._cacheBust), 'backend thumb URL must include _v cacheBust');

    // 11b. P1-2 & P2-2: 直连图片 onerror 走 HEAD 精准诊断 403/404；complete=true 时 onLoaded 绝不双触发
    let headStatus = 403;
    let balanceCalls = 0;
    const envTree = buildSandbox({
      fetch(url, fetchOpts) {
        if (fetchOpts && fetchOpts.method === 'HEAD') {
          return Promise.resolve({ ok: false, status: headStatus });
        }
        return Promise.resolve({ ok: true, status: 200, json: async () => ({}) });
      },
    });
    envTree.sandbox.autoBalanceFullscreenSplitRatio = () => { balanceCalls++; };
    const d0 = { name: 'x.jpg', path: 'x.jpg', kind: 'backend', grantId: 'g1', rel: 'x.jpg' };
    const d1 = { name: 'y.jpg', path: 'y.jpg', kind: 'backend', grantId: 'g1', rel: 'y.jpg' };
    envTree.sandbox.galleryState.items = [d0, d1];
    envTree.sandbox.updateDirStructure();

    // P2-2: 模拟浏览器缓存同步 complete=true，然后事件循环再派发 onload -> 只执行一次
    envTree.imgEl.complete = true;
    envTree.sandbox.setActive(0);
    await sleep(10);
    assert.strictEqual(balanceCalls, 1, 'complete=true should run onLoaded once');
    envTree.imgEl.onload && envTree.imgEl.onload();
    assert.strictEqual(balanceCalls, 1, 'duplicate onload must be ignored by loadedOnce guard');

    // P1-2: 触发 onerror -> HEAD 403 精确提示 403 授权过期
    envTree.imgEl.complete = false;
    envTree.sandbox.setActive(1);
    await sleep(10);
    envTree.imgEl.onerror && envTree.imgEl.onerror();
    await sleep(10);
    assert.ok(envTree.statusEl.textContent.includes('403'), 'HEAD 403 must update status badge with 403 diagnostic, got: ' + envTree.statusEl.textContent);

    headStatus = 404;
    envTree.sandbox.setActive(0);
    await sleep(10);
    envTree.imgEl.onerror && envTree.imgEl.onerror();
    await sleep(10);
    assert.ok(envTree.statusEl.textContent.includes('404'), 'HEAD 404 must update status badge with 404 diagnostic, got: ' + envTree.statusEl.textContent);

    // 11c. P1-3: 图片侧非 backend 的 .webp/.gif 绝不触发 getItemBlob 或网络下载
    let metaBlobCalls = 0;
    const envMeta = buildSandbox({ scripts: ['gallery-state.js', 'gallery-meta.js'] });
    envMeta.sandbox.getItemBlob = () => { metaBlobCalls++; return Promise.resolve({ size: 999 }); };
    const webpMeta = await envMeta.sandbox.readItemMetadata({ name: 'pic.webp', path: 'pack.zip/pic.webp', kind: 'zip', sessionId: 's1' }, 'image');
    const gifMeta = await envMeta.sandbox.readItemMetadata({ name: 'ani.gif', path: 'pack.zip/ani.gif', kind: 'zip', sessionId: 's1' }, 'image');
    assert.strictEqual(webpMeta, null);
    assert.strictEqual(gifMeta, null);
    assert.strictEqual(metaBlobCalls, 0, 'image-side zip .webp/.gif must short-circuit with zero blob downloads');

    // 11d. P2-3: _rawNodePredicate 删除 backend 节点（rootHandle=null）绝不误删 rootDirHandle=null 的 fs 项
    const envFs = buildSandbox();
    const backendItem = { name: 'b.jpg', path: 'sub/b.jpg', kind: 'backend', grantId: 'g1' };
    const looseFsItem = { name: 'f.jpg', path: 'sub/f.jpg', kind: 'fs', rootDirHandle: null };
    const predRoot = envFs.sandbox._rawNodePredicate('Root', backendItem, 'disk-root', null, null);
    const predSub = envFs.sandbox._rawNodePredicate('sub', backendItem, 'disk-subdir', null, null);
    assert.strictEqual(predRoot(backendItem), true);
    assert.strictEqual(predRoot(looseFsItem), false, 'disk-root backend delete must NOT match fs item with null rootDirHandle');
    assert.strictEqual(predSub(backendItem), true);
    assert.strictEqual(predSub(looseFsItem), false, 'disk-subdir backend delete must NOT match fs item with null rootDirHandle');
  });

  if (failures > 0) {
    console.error('\n' + failures + ' test(s) failed.');
    process.exit(1);
  }
  console.log('\nAll gallery-image tests passed.');
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
