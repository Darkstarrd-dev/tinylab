// gallery-state.js — Gallery state, constants, and helper functions.

'use strict';

// ---------- helpers ----------------------------------------------
var SUPPORTED_IMG_EXTS = ['webp', 'png', 'jpg', 'jpeg', 'bmp', 'tiff', 'tif', 'avif', 'gif'];
// GIF and WebP live in BOTH whitelists: they are images, but the video pane
// plays them as <img> (browser-native animation, no Go transcoding).
// Classification is video-first (isVideoExt wins) so a file never lands in
// both the image and the video list.
var SUPPORTED_VIDEO_EXTS = ['mp4', 'webm', 'ogv', 'gif', 'webp'];
// ANIMATED_IMG_EXTS — extensions rendered as <img> inside the video pane.
// GIF is always treated as animation (single-frame GIF has no side effect);
// WebP is not parsed for VP8X — a static WebP simply shows a single frame
// and an animated WebP auto-plays, so one unified <img> path is correct.
var ANIMATED_IMG_EXTS = ['gif', 'webp'];
var AUTOPLAY_INTERVALS = [1000, 2000, 3000, 5000, 10000, 15000, 30000, 60000, 120000]; // ms
var AUTOPLAY_LABELS = ['1s', '2s', '3s', '5s', '10s', '15s', '30s', '60s', '120s'];
var THUMB_SIZE = 300;
var MAIN_BLOB_LRU_MAX = 24;
var THUMB_BLOB_LRU_MAX = 240;
var META_CACHE_MAX = 200;

function isVideoExt(name) {
  if (!name) return false;
  var dot = name.lastIndexOf('.');
  if (dot < 0) return false;
  var ext = name.slice(dot + 1).toLowerCase();
  return SUPPORTED_VIDEO_EXTS.indexOf(ext) >= 0;
}

// isAnimatedImg reports whether the item is a browser-animated image (GIF or
// WebP) shown via the video pane's <img id="gallery-main-anim"> element.
function isAnimatedImg(item) {
  var ext = extOf(item && (item.name || item.path));
  return ANIMATED_IMG_EXTS.indexOf(ext) >= 0;
}

function isSupportedExt(name) {
  if (!name) return false;
  var dot = name.lastIndexOf('.');
  if (dot < 0) return false;
  var ext = name.slice(dot + 1).toLowerCase();
  return SUPPORTED_IMG_EXTS.indexOf(ext) >= 0 || SUPPORTED_VIDEO_EXTS.indexOf(ext) >= 0;
}

function isZipName(name) {
  if (!name) return false;
  var lower = name.toLowerCase();
  return lower.endsWith('.zip');
}

// isArchiveName reports whether the name is a browsable archive (.zip/.7z/.rar).
// The /api/archive migration registers any of these as an archive source; 7z
// and RAR require the configured external tools, so the backend may report a
// diagnostic error when they are missing.
function isArchiveName(name) {
  if (!name) return false;
  var lower = name.toLowerCase();
  return lower.endsWith('.zip') || lower.endsWith('.7z') || lower.endsWith('.rar');
}

function extOf(name) {
  if (!name) return '';
  var dot = name.lastIndexOf('.');
  if (dot < 0) return '';
  return name.slice(dot + 1).toLowerCase();
}

function isTiff(name) {
  var ext = extOf(name);
  return ext === 'tiff' || ext === 'tif';
}

function prettySize(n) {
  if (!n && n !== 0) return '';
  n = Number(n) || 0;
  if (n < 1024) return n + ' B';
  var units = ['KB', 'MB', 'GB', 'TB'];
  var i = -1;
  do {
    n /= 1024;
    i++;
  } while (n >= 1024 && i < units.length - 1);
  return n.toFixed(n < 10 ? 1 : 0) + ' ' + units[i];
}

function formatTime(secs) {
  if (isNaN(secs) || secs < 0) return '00:00';
  var m = Math.floor(secs / 60);
  var s = Math.floor(secs % 60);
  return (m < 10 ? '0' + m : m) + ':' + (s < 10 ? '0' + s : s);
}

function escapeHtml(s) {
  // Guard against self-recursion: a top-level `function escapeHtml` shares the
  // same global binding as window.escapeHtml, so assigning this wrapper to
  // window would call itself forever. Fall back to the inline implementation.
  if (window.escapeHtml === escapeHtml) {
    return String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;');
  }
  return window.escapeHtml(s);
}

function naturalComparePath(pathA, pathB) {
  var segsA = (pathA || '').split('/');
  var segsB = (pathB || '').split('/');
  var minLen = Math.min(segsA.length, segsB.length);

  for (var i = 0; i < minLen; i++) {
    var a = segsA[i];
    var b = segsB[i];
    if (a !== b) {
      return a.localeCompare(b, undefined, { numeric: true, sensitivity: 'base' });
    }
  }
  return segsA.length - segsB.length;
}

function sortItems(items) {
  items.sort(function(a, b) {
    return naturalComparePath(a.path, b.path);
  });
  var arranged = applyImageTreeSort(items);
  for (var si = 0; si < arranged.length; si++) items[si] = arranged[si];
}

// flushPlayTime folds the in-flight watch interval into playSeconds.
// Only meaningful while fullscreen autoplay is running (autoplayTimer set);
// stopping autoplay flushes the final partial interval.
function flushPlayTime() {
  if (galleryState.playStartedAt && galleryState.playActivePath) {
    var fp = galleryState.playActivePath;
    galleryState.playSeconds[fp] = (galleryState.playSeconds[fp] || 0) +
      (Date.now() - galleryState.playStartedAt) / 1000;
  }
  galleryState.playStartedAt = null;
}

// beginPlayTime starts counting watch time for one item path.
function beginPlayTime(path) {
  galleryState.playStartedAt = Date.now();
  galleryState.playActivePath = path;
}

// resetPlayTime wipes all watch counters (Clear list / page cleanup).
function resetPlayTime() {
  galleryState.playSeconds = {};
  galleryState.playStartedAt = null;
  galleryState.playActivePath = null;
}

// resetTreeSelection wipes the image-tree multi-selection (Ctrl+click /
// Shift+click nodes for batch delete).
function resetTreeSelection() {
  galleryState.treeSel.nodes = [];
  galleryState.treeSel.anchor = null;
}

// dirAggregates folds items into per-directory aggregates keyed by every
// directory-level path prefix of item.path (so parent dirs accumulate their
// whole subtree). size = total bytes, playMs = total autoplay watch time
// (including the in-flight interval). '' holds the grand totals for Root.
function dirAggregates(items) {
  var aggs = {};
  var activeMs = 0;
  var activePath = null;
  if (galleryState.playStartedAt && galleryState.playActivePath && galleryState.autoplayTimer) {
    activeMs = Date.now() - galleryState.playStartedAt;
    activePath = galleryState.playActivePath;
  }
  for (var i = 0; i < items.length; i++) {
    var it = items[i];
    var p = it.path || '';
    var fSize = it.size || 0;
    var fPlay = (galleryState.playSeconds[p] || 0) * 1000;
    if (activePath && p === activePath) fPlay += activeMs;
    var segs = p.split('/');
    var acc = '';
    for (var s = 0; s < segs.length - 1; s++) {
      acc = acc ? (acc + '/' + segs[s]) : segs[s];
      var a = aggs[acc];
      if (!a) a = aggs[acc] = { size: 0, playMs: 0 };
      a.size += fSize;
      a.playMs += fPlay;
    }
    var ra = aggs[''];
    if (!ra) ra = aggs[''] = { size: 0, playMs: 0 };
    ra.size += fSize;
    ra.playMs += fPlay;
  }
  return aggs;
}

// applyImageTreeSort rearranges name-sorted items to match the image tree
// sort option: sibling directories ordered by the selected aggregate, direct
// files kept in name order under their directory (DFS output).
// key 'name' keeps the natural path order (fully reversed for dir -1).
function applyImageTreeSort(items) {
  var cfg = galleryState.imageTreeSort || { key: 'name', dir: 1 };
  if (!cfg.key || cfg.key === 'name') {
    return cfg.dir === -1 ? items.slice().reverse() : items.slice();
  }
  var aggs = dirAggregates(items);
  var mul = (cfg.dir === -1) ? -1 : 1;
  function aggVal(dirPath) {
    var a = aggs[dirPath];
    if (!a) return 0;
    if (cfg.key === 'size') return a.size;
    if (cfg.key === 'playTime') return a.playMs;
    return 0;
  }
  var root = { files: [], dirs: {} };
  for (var i = 0; i < items.length; i++) {
    var segs = (items[i].path || '').split('/');
    var node = root;
    for (var s = 0; s < segs.length - 1; s++) {
      var nm = segs[s];
      if (!node.dirs[nm]) node.dirs[nm] = { files: [], dirs: {} };
      node = node.dirs[nm];
    }
    node.files.push(items[i]);
  }
  var out = [];
  function emit(node, prefix) {
    for (var f = 0; f < node.files.length; f++) out.push(node.files[f]);
    var names = [];
    for (var nm in node.dirs) names.push(nm);
    names.sort(function(a, b) {
      var va = aggVal(prefix ? prefix + '/' + a : a);
      var vb = aggVal(prefix ? prefix + '/' + b : b);
      var d = (va - vb) * mul;
      if (d !== 0) return d;
      return a.localeCompare(b, undefined, { numeric: true, sensitivity: 'base' });
    });
    for (var n = 0; n < names.length; n++) {
      var child = names[n];
      emit(node.dirs[child], prefix ? prefix + '/' + child : child);
    }
  }
  emit(root, '');
  return out;
}

function showMsg(text, targetPaneId) {
  var isVidActive = (galleryState.viewMode === 'split') ? (galleryState.focus === 'video') : (galleryState.mediaType === 'video');
  var el;
  if (targetPaneId) {
    var pane = document.getElementById(targetPaneId);
    if (pane) el = pane.querySelector('#gallery-toolbar-msg');
  }
  if (!el && typeof _paneEl === 'function') {
    el = _paneEl(isVidActive, '#gallery-toolbar-msg');
  }
  if (!el && isVidActive) {
    var vidPane = document.getElementById('gallery-pane-video');
    if (vidPane) el = vidPane.querySelector('#gallery-toolbar-msg');
  }
  if (!el) {
    var imgPane = document.getElementById('gallery-pane-image');
    if (imgPane) el = imgPane.querySelector('#gallery-toolbar-msg');
  }
  if (!el) el = document.getElementById('gallery-toolbar-msg');
  if (!el) return;

  el.textContent = text || '';
  el.style.display = text ? '' : 'none';
  // 定时器挂在目标元素自身，分屏模式下左右窗格提示互不覆盖取消。
  if (el._msgTimer) {
    clearTimeout(el._msgTimer);
    el._msgTimer = null;
  }
  if (text) {
    el._msgTimer = setTimeout(function() {
      el._msgTimer = null;
      el.textContent = '';
      el.style.display = 'none';
    }, 3000);
  }
}

// ---------- state ------------------------------------------------
var galleryState = {
  rawItems: [],
  items: [],
  index: -1,
  videoItems: [],
  videoIndex: -1,
  videoPlayingState: false,
  videoVolume: 80,
  videoMuted: false,
  videoPrevVolume: 80,
  viewMode: 'single',
  mediaType: 'image',
  focus: 'image',
  videoURL: null,
  videoCurDirPath: '',
  videoDirMap: {},
  videoDirPathList: [],
  currentVideoFolderIndices: [],
  currentVideoSubIndex: -1,
  autoplayTimer: null,
  autoplayOn: false,
  autoplayInterval: 3000, // ms, default 3rd gear
  mainURL: null,
  fullscreenEl: null,
  keyHandler: null,
  fsChangeHandler: null,
  contextMenuHandler: null,
  pasteHandler: null,
  pageKeyHandler: null,
  zipSessionId: null,
  // zip item fields (constructed in gallery-io.js):
  //   zipFileHandle: FileSystemFileHandle|null — null means the zip cannot
  //   be written back to disk (pasted blob or legacy drop). UI should
  //   degrade delete/overwrite actions accordingly.
  pendingZipQueue: [],
  loadingZip: false,
  _markAdvanceTimer: null, // 300ms delete-mark transition lock
  // Metadata sidebar (gallery-meta.js)
  metaOverlayEnabled: false,  // toggle button ON/OFF
  metaCache: {},              // per-item metadata cache (key: _metaCacheKey(item))
  _metaCacheOrder: [],        // bounded LRU key order for metaCache

  objectURLs: [],
  _mainBlobLRU: [],           // bounded LRU of items holding mainURL blob: URLs
  _thumbBlobLRU: [],          // bounded LRU of items holding thumbURL blob: URLs
  _imgLoadSeq: 0,             // monotonic counter guarding async image render
  _activeThumbEl: null,       // cached active thumbnail element for O(1) toggle
  _activeImgTreeNode: null,   // cached active image tree node for O(1) toggle
  thumbObserver: null,
  container: null,
  treeOpen: false,
  curDirPath: '',
  dirMap: {},
  dirPathList: [],
  currentFolderIndices: [],
  currentSubIndex: -1,
  // Image tree sort option (memory only): key 'name'|'created'|'size'|'playTime',
  // dir 1 = asc / -1 = desc. Drives sortItems() and the tree panel dropdown.
  imageTreeSort: { key: 'name', dir: 1 },
  // Per-file fullscreen-autoplay watch time in seconds (float, key: item.path).
  // In-memory only: cleared by Clear list, cleanupGallery, or app restart.
  playSeconds: {},
  playStartedAt: null,   // Date.now() baseline of the in-flight interval
  playActivePath: null,  // item.path currently being watched
  // Image tree multi-selection (memory only): nodes = selected dir keys,
  // anchor = Ctrl+click origin for Shift+click ranges. Used for batch delete.
  treeSel: { nodes: [], anchor: null },
  // Hash-based image exclusion state (persisted config + excludehash.txt summary).
  exclude: {
    loaded: false,
    config: { enabled: true, scope: 'tail', count: 10 },
    count: 0,
    sizes: {},
    hasUnsized: false,
    version: 0,
    checkedPacks: {},
    inFlightAction: false
  },
  // AI Review 状态
  reviewState: {
    active: false,           // 是否正在审核或已审核完成
    status: null,            // 'running' | 'completed' | 'cancelled' | 'error' | null
    total: 0,                // 总图片数
    processed: 0,            // 已处理数
    failed: 0,               // 审核失败数
    results: [],             // 审核结果 [{index, path, isMatch, reason}]（只含 isMatch=true）
    sessionId: null,         // 当前审核的 sessionId
    // 模型选择（两个独立模型）
    promptModelId: '',       // 提示词生成模型 id (prefix/model)
    reviewModelId: '',        // 视觉审核模型 id (prefix/model)
    // 提示词
    judgeTarget: '',         // 用户填写的审核目标描述（用于生成提示词）
    systemPrompt: '',         // 当前系统提示词（生成后/预设加载后/手动编辑后）
    userPrompt: '',           // 用户消息提示词（可选，空时后端用默认）
    matchField: 'match',     // LLM 返回的 bool 字段名，固定 'match'
    // 预设
    availablePresets: [],    // 从后端加载的预设列表
    selectedPresetId: '',    // 当前选中的预设 id
    // 配置
    strategy: 'all',         // 'all' | 'head-tail'
    headSize: 5,             // 首部审核张数
    tailSize: 5,             // 尾部审核张数
    concurrency: 3,          // 并发数
    // 运行时
    pollTimer: null,         // 轮询定时器
    reviewMode: false,       // 审核完成后的浏览模式（仅显示 matched）
    reviewOpen: false,       // 左侧面板是否展开审核配置
    originalIndices: [],     // 审核前的完整索引列表（用于恢复）
    // 生成中标志
    generatingPrompt: false,  // 正在调用 gen-prompt
    // 节点选择与多节点审核状态
    selectMode: false,        // 是否处于节点选择模式（点击 AI Review 后）
    selectedNodes: [],        // 选中的节点 dir key 列表
    lastSelectedNode: null,   // 最后一次单击选中的节点 key（用于 Shift 范围选择）
    reviewQueue: [],          // 待审核节点队列 [{dir, sessionId, entryIndices, itemIndices}]
    reviewQueueIndex: -1,     // 当前审核到第几个节点
    currentReviewNode: null,  // 当前正在审核的节点 dir key
    nodeResults: {},          // dir -> [{index, path, isMatch, reason}] 每节点审核结果
    nodeStatus: {},           // dir -> 'pending'|'running'|'completed'|'error'
    reviewedNodes: [],        // 已审核/审核中且有匹配结果的节点 dir 列表（有序）
    focusedReviewNode: '',    // 当前 focus 的审核节点 dir
    allReviewMatchIndices: [] // 跨所有已审核节点的匹配 item indices（有序）
  }
};

var GALLERY_ICONS = {
  tree: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><line x1="9" y1="6" x2="20" y2="6"/><line x1="9" y1="12" x2="20" y2="12"/><line x1="9" y1="18" x2="20" y2="18"/><circle cx="4.5" cy="6" r="1.5" fill="currentColor"/><circle cx="4.5" cy="12" r="1.5" fill="currentColor"/><circle cx="4.5" cy="18" r="1.5" fill="currentColor"/></svg>',
  prevFolder: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polygon points="11 19 2 12 11 5 11 19"/><polygon points="22 19 13 12 22 5 22 19"/></svg>',
  prev: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="15 18 9 12 15 6"/></svg>',
  play: '<svg width="15" height="15" viewBox="0 0 24 24" fill="currentColor" stroke="none"><polygon points="5 3 19 12 5 21 5 3"/></svg>',
  pause: '<svg width="15" height="15" viewBox="0 0 24 24" fill="currentColor" stroke="none"><rect x="6" y="4" width="4" height="16"/><rect x="14" y="4" width="4" height="16"/></svg>',
  stop: '<svg width="14" height="14" viewBox="0 0 24 24" fill="currentColor" stroke="none"><rect x="4" y="4" width="16" height="16" rx="2"/></svg>',
  next: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="9 18 15 12 9 6"/></svg>',
  nextFolder: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polygon points="13 19 22 12 13 5 13 19"/><polygon points="2 19 11 12 2 5 2 19"/></svg>',
  volumeMute: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polygon points="11 5 6 9 2 9 2 15 6 15 11 19 11 5"/><line x1="23" y1="9" x2="17" y2="15"/><line x1="17" y1="9" x2="23" y2="15"/></svg>',
  volumeLow: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polygon points="11 5 6 9 2 9 2 15 6 15 11 19 11 5"/><path d="M15.54 8.46a5 5 0 0 1 0 7.07"/></svg>',
  volumeMedium: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polygon points="11 5 6 9 2 9 2 15 6 15 11 19 11 5"/><path d="M15.54 8.46a5 5 0 0 1 0 7.07"/><path d="M19.07 4.93a10 10 0 0 1 0 14.14"/></svg>',
  volumeHigh: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polygon points="11 5 6 9 2 9 2 15 6 15 11 19 11 5"/><path d="M15.54 8.46a5 5 0 0 1 0 7.07"/><path d="M19.07 4.93a10 10 0 0 1 0 14.14"/><path d="M22.5 1.5a15 15 0 0 1 0 21"/></svg>',
  volume: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polygon points="11 5 6 9 2 9 2 15 6 15 11 19 11 5"/><path d="M15.54 8.46a5 5 0 0 1 0 7.07"/><path d="M19.07 4.93a10 10 0 0 1 0 14.14"/><path d="M22.5 1.5a15 15 0 0 1 0 21"/></svg>',
  single: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="3" width="18" height="18" rx="2"/></svg>',
  dual: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="3" width="8" height="18" rx="1"/><rect x="13" y="3" width="8" height="18" rx="1"/></svg>',
  picture: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="3" width="18" height="18" rx="2"/><circle cx="8.5" cy="8.5" r="1.5"/><polyline points="21 15 16 10 5 21"/></svg>',
  video: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polygon points="23 7 16 12 23 17 23 7"/><rect x="1" y="5" width="15" height="14" rx="2" ry="2"/></svg>',
  fullscreen: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M8 3H5a2 2 0 0 0-2 2v3m18 0V5a2 2 0 0 0-2-2h-3m0 18h3a2 2 0 0 0 2-2v-3M3 16v3a2 2 0 0 0 2 2h3"/></svg>',
  edit: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M17 3a2.828 2.828 0 1 1 4 4L7.5 20.5 2 22l1.5-5.5L17 3z"/></svg>',
  batchConvert: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="17 1 21 5 17 9"/><path d="M3 11V9a4 4 0 0 1 4-4h14"/><polyline points="7 23 3 19 7 15"/><path d="M21 13v2a4 4 0 0 1-4 4H3"/></svg>',
  aiReview: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="9 11 12 14 22 4"/><path d="M21 12v7a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11"/></svg>',
  sort: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m21 16-4 4-4-4"/><path d="M17 20V4"/><path d="m3 8 4-4 4 4"/><path d="M7 4v16"/></svg>',
  excludeHash: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M9.88 9.88a3 3 0 1 0 4.24 4.24"/><path d="M10.73 5.08A10.43 10.43 0 0 1 12 5c7 0 10 7 10 7a13.16 13.16 0 0 1-1.67 2.68"/><path d="M6.61 6.61A13.526 13.526 0 0 0 2 12s3 7 10 7a9.74 9.74 0 0 0 5.39-1.61"/><line x1="2" y1="2" x2="22" y2="22"/></svg>',
  metaInfo: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="10"/><line x1="12" y1="16" x2="12" y2="12"/><line x1="12" y1="8" x2="12.01" y2="8"/></svg>'
};

function trackURL(url) {
  if (url) galleryState.objectURLs.push(url);
  return url;
}

function _revokeBlobURL(url) {
  if (!url || String(url).indexOf('blob:') !== 0) return;
  if (typeof FsApi !== 'undefined' && FsApi.BlobTracker && typeof FsApi.BlobTracker.revoke === 'function') {
    FsApi.BlobTracker.revoke(url);
  } else if (typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
    URL.revokeObjectURL(url);
  }
}

function touchMainBlobLRU(item) {
  if (!item || !item.mainURL || String(item.mainURL).indexOf('blob:') !== 0) return;
  var lru = galleryState._mainBlobLRU || (galleryState._mainBlobLRU = []);
  var pos = lru.indexOf(item);
  if (pos >= 0) lru.splice(pos, 1);
  lru.push(item);

  var activeItem = (galleryState.items && galleryState.index >= 0) ? galleryState.items[galleryState.index] : null;
  var guard = lru.length;
  while (lru.length > MAIN_BLOB_LRU_MAX && guard-- > 0) {
    var evictIdx = -1;
    for (var i = 0; i < lru.length; i++) {
      if (lru[i] !== activeItem && lru[i] !== item) {
        evictIdx = i;
        break;
      }
    }
    if (evictIdx < 0) break;
    var evicted = lru.splice(evictIdx, 1)[0];
    if (evicted && evicted.mainURL && String(evicted.mainURL).indexOf('blob:') === 0) {
      _revokeBlobURL(evicted.mainURL);
      evicted.mainURL = null;
    }
  }
}

function touchThumbBlobLRU(item) {
  if (!item || !item.thumbURL || String(item.thumbURL).indexOf('blob:') !== 0) return;
  var lru = galleryState._thumbBlobLRU || (galleryState._thumbBlobLRU = []);
  var pos = lru.indexOf(item);
  if (pos >= 0) lru.splice(pos, 1);
  lru.push(item);

  if (lru.length <= THUMB_BLOB_LRU_MAX) return;
  var folderSet = null;
  if (galleryState.currentFolderIndices && galleryState.currentFolderIndices.length && galleryState.items) {
    folderSet = new Set();
    for (var fi = 0; fi < galleryState.currentFolderIndices.length; fi++) {
      var fit = galleryState.items[galleryState.currentFolderIndices[fi]];
      if (fit) folderSet.add(fit);
    }
  }
  var activeItem = (galleryState.items && galleryState.index >= 0) ? galleryState.items[galleryState.index] : null;
  var guard = lru.length;
  while (lru.length > THUMB_BLOB_LRU_MAX && guard-- > 0) {
    var evictIdx = -1;
    // 优先淘汰不在当前目录中的旧缩略图
    if (folderSet) {
      for (var i = 0; i < lru.length; i++) {
        if (lru[i] !== item && lru[i] !== activeItem && !folderSet.has(lru[i])) {
          evictIdx = i;
          break;
        }
      }
    }
    // 若全在当前目录中，则淘汰最早项（保护当前活跃项与刚写入项）
    if (evictIdx < 0) {
      for (var j = 0; j < lru.length; j++) {
        if (lru[j] !== item && lru[j] !== activeItem) {
          evictIdx = j;
          break;
        }
      }
    }
    if (evictIdx < 0) break;
    var evicted = lru.splice(evictIdx, 1)[0];
    if (evicted) {
      if (evicted.thumbURL && String(evicted.thumbURL).indexOf('blob:') === 0) {
        _revokeBlobURL(evicted.thumbURL);
      }
      evicted.thumbURL = null;
      evicted.thumbReady = false;
      evicted._thumbLoading = false;
      if (evicted.thumbImgEl && typeof evicted.thumbImgEl.removeAttribute === 'function') {
        evicted.thumbImgEl.removeAttribute('src');
      }
    }
  }
}

function clearObjectURLs() {
  if (galleryState.objectURLs && galleryState.objectURLs.length) {
    for (var i = 0; i < galleryState.objectURLs.length; i++) {
      var url = galleryState.objectURLs[i];
      if (url) _revokeBlobURL(url);
    }
    galleryState.objectURLs.length = 0;
  }
  // Revoke and null out all item-level blob URLs to prevent stale references,
  // and reset thumbReady/_thumbLoading so returning to the Gallery reloads thumbs.
  var allItems = (galleryState.rawItems || []).concat(galleryState.items || [], galleryState.videoItems || []);
  for (var i = 0; i < allItems.length; i++) {
    var item = allItems[i];
    if (item) {
      if (item.mainURL && String(item.mainURL).indexOf('blob:') === 0) {
        _revokeBlobURL(item.mainURL);
        item.mainURL = null;
      } else if (item.mainURL && item.kind !== 'backend' && !item.assetId) {
        item.mainURL = null;
      }
      if (item.thumbURL && String(item.thumbURL).indexOf('blob:') === 0) {
        _revokeBlobURL(item.thumbURL);
      }
      item.thumbURL = null;
      item.thumbReady = false;
      item._thumbLoading = false;
    }
  }
  if (galleryState._mainBlobLRU) galleryState._mainBlobLRU.length = 0;
  if (galleryState._thumbBlobLRU) galleryState._thumbBlobLRU.length = 0;
  galleryState.mainURL = null;
}

function setMainURL(item, url) {
  if (item.mainURL && String(item.mainURL).indexOf('blob:') === 0 && item.mainURL !== url) {
    _revokeBlobURL(item.mainURL);
  }
  item.mainURL = url;
  if (url && String(url).indexOf('blob:') === 0) {
    touchMainBlobLRU(item);
  }
}

function setThumbURL(item, url) {
  if (item.thumbURL && String(item.thumbURL).indexOf('blob:') === 0 && item.thumbURL !== url) {
    _revokeBlobURL(item.thumbURL);
  }
  item.thumbURL = url;
  if (url && String(url).indexOf('blob:') === 0) {
    touchThumbBlobLRU(item);
  }
}

function getVolumeIcon(volPct, isMuted) {
  if (isMuted || volPct == null || volPct <= 0) {
    return GALLERY_ICONS.volumeMute;
  }
  if (volPct <= 33) {
    return GALLERY_ICONS.volumeLow;
  }
  if (volPct <= 66) {
    return GALLERY_ICONS.volumeMedium;
  }
  return GALLERY_ICONS.volumeHigh;
}