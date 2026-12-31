// ===================== Desktop Pet Multi-Window Floating Chat =====================
// 独立高优先级窗内多 Pet 悬浮对话管理器（PetChatManager + PetChatWindow），
// 完全不依赖任何 Playground 脚本或状态，在含/不含 -tags playground 的全部构建变体中均可运行。
(function (root, factory) {
  var api = factory(root);
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  }
  if (root) {
    root.PetChat = api;
    root.openPetChatModal = api.openPetChatModal;
    root.closePetChatModal = api.closePetChatModal;
    root.togglePetChatModal = api.togglePetChatModal;
    root.isPetChatModalOpen = api.isPetChatModalOpen;
    root.getPetChatDialogRect = api.getPetChatDialogRect;
    root.__petChatOnConfigUpdate = api.onPetConfigUpdate;
  }
})(typeof window !== 'undefined' ? window : (typeof globalThis !== 'undefined' ? globalThis : this), function (root) {
  'use strict';

  var DEFAULT_PET_ID = 'default';
  var ALLOWED_IMAGE_MIMES = ['image/png', 'image/jpeg', 'image/webp', 'image/gif'];
  var MAX_PENDING_IMAGES = 4;
  var MAX_EDGE_PX = 2048;
  var COMPRESS_TRIGGER_BYTES = 2 * 1024 * 1024;
  var MAX_GIF_BYTES = 4 * 1024 * 1024;
  var MAX_DECODED_IMAGE_BYTES = 5 * 1024 * 1024;
  var MEDIA_UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

  var OVERLAY_OPACITY_KEY = 'tinylab_pet_chat_overlay_opacity';
  var WIN_GEOM_KEY = 'tinylab_pet_chat_win_geom_v1';
  var ADV_CONFIRMED_KEY = 'tinylab_pet_chat_adv_confirmed';
  var YOLO_CONFIRMED_KEY = 'tinylab_pet_chat_yolo_confirmed';
  var SIMPLE_MODE_KEY = 'tinylab_pet_chat_simple_mode';

  var OVERLAY_MAX_ALPHA = 0.56;
  var OVERLAY_MAX_BLUR_PX = 6;

  // 严格 z-index 区间：[9200, 9350]，永远低于停靠宠（9400）与全部安全遮罩。
  var WIN_Z_BASE = 9200;
  var WIN_Z_MAX = 9350;
  var WIN_DEFAULT_W = 520;
  var WIN_DEFAULT_H = 640;
  var WIN_MIN_W = 360;
  var WIN_MIN_H = 420;
  var WIN_STAGGER_PX = 36;

  var SVG_ANALYZE = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="11" cy="11" r="7"/><path d="M21 21l-4.35-4.35"/><path d="M11 8v6"/><path d="M8 11h6"/></svg>';
  var SVG_SAVE = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M19 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11l5 5v11a2 2 0 0 1-2 2z"/><polyline points="17 21 17 13 7 13 7 21"/><polyline points="7 3 7 8 15 8"/></svg>';

  // ===================== 共享纯工具函数 =====================

  function normalizePetId(id) {
    var s = String(id == null ? '' : id).trim();
    return s || DEFAULT_PET_ID;
  }

  function readStorage(key) {
    try {
      var ls = (root && root.localStorage) || (typeof localStorage !== 'undefined' ? localStorage : null);
      if (!ls || typeof ls.getItem !== 'function') return null;
      return ls.getItem(key);
    } catch (_) {
      return null;
    }
  }

  function writeStorage(key, val) {
    try {
      var ls = (root && root.localStorage) || (typeof localStorage !== 'undefined' ? localStorage : null);
      if (!ls || typeof ls.setItem !== 'function') return false;
      ls.setItem(key, String(val));
      return true;
    } catch (_) {
      return false;
    }
  }

  function readSessionStorage(key) {
    try {
      var ss = (root && root.sessionStorage) || (typeof sessionStorage !== 'undefined' ? sessionStorage : null);
      if (!ss || typeof ss.getItem !== 'function') return null;
      return ss.getItem(key);
    } catch (_) {
      return null;
    }
  }

  function writeSessionStorage(key, val) {
    try {
      var ss = (root && root.sessionStorage) || (typeof sessionStorage !== 'undefined' ? sessionStorage : null);
      if (!ss || typeof ss.setItem !== 'function') return false;
      ss.setItem(key, String(val));
      return true;
    } catch (_) {
      return false;
    }
  }

  function clampOverlayOpacity(raw) {
    if (raw === null || raw === undefined || raw === '') return 100;
    var n = Number(raw);
    if (!isFinite(n) || isNaN(n)) return 100;
    return Math.max(0, Math.min(100, Math.round(n)));
  }

  function loadOverlayOpacity() {
    return clampOverlayOpacity(readStorage(OVERLAY_OPACITY_KEY));
  }

  function loadSimpleMode() {
    return readStorage(SIMPLE_MODE_KEY) === '1';
  }

  function loadAllWindowGeoms() {
    var raw = readStorage(WIN_GEOM_KEY);
    if (!raw) return {};
    try {
      var parsed = JSON.parse(raw);
      return (parsed && typeof parsed === 'object') ? parsed : {};
    } catch (_) {
      return {};
    }
  }

  function saveWindowGeom(petId, geom) {
    var all = loadAllWindowGeoms();
    all[petId] = {
      x: Math.round(geom.x),
      y: Math.round(geom.y),
      width: Math.round(geom.width),
      height: Math.round(geom.height),
    };
    try {
      writeStorage(WIN_GEOM_KEY, JSON.stringify(all));
    } catch (_) {}
  }

  function viewportSize() {
    var vw = (root && typeof root.innerWidth === 'number' && root.innerWidth > 0) ? root.innerWidth : 1280;
    var vh = (root && typeof root.innerHeight === 'number' && root.innerHeight > 0) ? root.innerHeight : 800;
    return { vw: vw, vh: vh };
  }

  function clampWindowGeom(geom) {
    var vp = viewportSize();
    var maxW = Math.max(WIN_MIN_W, vp.vw - 16);
    var maxH = Math.max(WIN_MIN_H, vp.vh - 16);
    var w = Math.min(Math.max(WIN_MIN_W, Number(geom.width) || WIN_DEFAULT_W), maxW);
    var h = Math.min(Math.max(WIN_MIN_H, Number(geom.height) || WIN_DEFAULT_H), maxH);
    var maxX = Math.max(8, vp.vw - Math.min(w, 220));
    var maxY = Math.max(8, vp.vh - 48);
    var x = Math.min(Math.max(8, typeof geom.x === 'number' ? geom.x : Math.round((vp.vw - w) / 2)), maxX);
    var y = Math.min(Math.max(8, typeof geom.y === 'number' ? geom.y : Math.round((vp.vh - h) / 2)), maxY);
    return { x: x, y: y, width: w, height: h };
  }

  function tr(key, fallback, args) {
    var val = '';
    if (root && typeof root.t === 'function') {
      val = args ? root.t(key, args) : root.t(key);
    }
    if (!val || val === key) val = fallback || key;
    if (Array.isArray(args)) {
      args.forEach(function (a, i) {
        val = val.replace('{' + i + '}', String(a == null ? '' : a));
      });
    }
    return val;
  }

  function esc(str) {
    return String(str == null ? '' : str)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function escAttr(str) { return esc(str); }

  function isAllowedImageMime(mime) {
    return ALLOWED_IMAGE_MIMES.indexOf(String(mime || '').toLowerCase().trim()) >= 0;
  }

  function formatBytes(bytes) {
    var n = Number(bytes) || 0;
    if (n < 1024) return n + ' B';
    if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB';
    return (n / (1024 * 1024)).toFixed(2) + ' MB';
  }

  function shortMimeLabel(mime) {
    var m = String(mime || '').toLowerCase();
    if (m === 'image/png') return 'PNG';
    if (m === 'image/jpeg') return 'JPG';
    if (m === 'image/webp') return 'WEBP';
    if (m === 'image/gif') return 'GIF';
    return 'IMG';
  }

  function estimateDataURLBytes(dataUrl) {
    var s = String(dataUrl || '');
    var idx = s.indexOf(';base64,');
    if (idx < 0) return 0;
    var payload = s.slice(idx + 8).replace(/[\r\n\t ]+/g, '');
    var pad = 0;
    if (payload.endsWith('==')) pad = 2;
    else if (payload.endsWith('=')) pad = 1;
    return Math.max(0, Math.floor((payload.length * 3) / 4) - pad);
  }

  function parseDataURLMime(dataUrl) {
    var m = /^data:([^;,]+);base64,/i.exec(String(dataUrl || ''));
    return m ? m[1].toLowerCase().trim() : '';
  }

  function safeAttachmentSrc(att) {
    if (!att || typeof att !== 'object') return '';
    if (att.dataUrl && /^data:image\/(png|jpeg|webp|gif);base64,/i.test(String(att.dataUrl))) {
      return String(att.dataUrl);
    }
    if (att.mediaId && MEDIA_UUID_RE.test(String(att.mediaId))) {
      return '/api/assistant/media/' + String(att.mediaId);
    }
    return '';
  }

  // 严格防 XSS 基础 Markdown 渲染兜底；优先委托共享渲染层 TinyLabMarkdown。
  function fallbackSafeMarkdown(text) {
    var raw = String(text == null ? '' : text).replace(/\r\n?/g, '\n');
    if (!raw) return '';
    var sentinel = '\u0000PETMD_' + Math.random().toString(36).slice(2) + '_';
    while (raw.indexOf(sentinel) >= 0) {
      sentinel += 'X';
    }
    var blocks = [];
    var escaped = raw.replace(/```([\w-]*)\n([\s\S]*?)```/g, function (_, lang, code) {
      var idx = blocks.length;
      blocks.push('<pre><code' + (lang ? ' class="lang-' + escAttr(lang) + '"' : '') + '>' + esc(code) + '</code></pre>');
      return sentinel + idx + '\u0000';
    });
    var inlines = [];
    escaped = escaped.replace(/`([^`\n]+)`/g, function (_, code) {
      var idx = inlines.length;
      inlines.push('<code>' + esc(code) + '</code>');
      return sentinel + 'I' + idx + '\u0000';
    });
    escaped = esc(escaped);
    escaped = escaped.replace(/\*\*([^*\n]+)\*\*/g, '<strong>$1</strong>');
    escaped = escaped.replace(/\n/g, '<br>');
    escaped = escaped.replace(new RegExp(sentinel + 'I(\\d+)\\u0000', 'g'), function (_, i) {
      return inlines[Number(i)] || '';
    });
    escaped = escaped.replace(new RegExp(sentinel + '(\\d+)\\u0000', 'g'), function (_, i) {
      return blocks[Number(i)] || '';
    });
    return escaped;
  }

  function renderSafeMarkdown(text) {
    if (root && root.TinyLabMarkdown && typeof root.TinyLabMarkdown.render === 'function') {
      return root.TinyLabMarkdown.render(text);
    }
    return fallbackSafeMarkdown(text);
  }

  function decorateRichContent(container) {
    if (!container) return;
    if (root && root.TinyLabMarkdown && typeof root.TinyLabMarkdown.highlightAndDecorate === 'function') {
      root.TinyLabMarkdown.highlightAndDecorate(container, {
        copyLabel: tr('petChatCopyCode', 'Copy'),
      });
    }
  }

  function defaultGet(path) {
    if (root && typeof root.apiGet === 'function') return root.apiGet(path);
    return fetch('/api' + path, { credentials: 'same-origin' }).then(function (r) { return r.json(); });
  }

  function defaultPost(path, body) {
    if (root && typeof root.apiPost === 'function') return root.apiPost(path, body);
    return fetch('/api' + path, {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body || {}),
    }).then(function (r) {
      return r.json().catch(function () { return null; }).then(function (data) {
        if (!r.ok) {
          var errMsg = (data && (typeof data.error === 'string' ? data.error : (data.error && data.error.message))) || ('HTTP ' + r.status);
          var err = new Error(errMsg);
          err.status = r.status;
          throw err;
        }
        return data;
      });
    });
  }

  function defaultPatch(path, body) {
    if (root && typeof root.apiPatch === 'function') return root.apiPatch(path, body);
    return fetch('/api' + path, {
      method: 'PATCH',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body || {}),
    }).then(function (r) { return r.json(); });
  }

  function defaultDelete(path) {
    if (root && typeof root.apiDelete === 'function') return root.apiDelete(path);
    return fetch('/api' + path, { method: 'DELETE', credentials: 'same-origin' }).then(function (r) { return r.json(); });
  }

  function notifyToast(msg, level) {
    if (root && typeof root.toast === 'function') root.toast(msg, level || 'info');
  }

  function fallbackCopyText(text, onDone) {
    if (typeof document === 'undefined') return;
    try {
      var ta = document.createElement('textarea');
      ta.value = text;
      ta.style.position = 'fixed';
      ta.style.left = '-9999px';
      document.body.appendChild(ta);
      ta.select();
      document.execCommand('copy');
      document.body.removeChild(ta);
      if (onDone) onDone();
    } catch (_) {}
  }

  function copyTextToClipboard(text, btn) {
    var done = function () {
      if (!btn) return;
      var orig = btn.getAttribute('data-orig-label') || btn.textContent || tr('petChatCopyCode', 'Copy');
      if (!btn.getAttribute('data-orig-label')) btn.setAttribute('data-orig-label', orig);
      btn.textContent = tr('petChatCopied', 'Copied');
      btn.classList.add('is-copied');
      setTimeout(function () {
        btn.textContent = orig;
        btn.classList.remove('is-copied');
      }, 1800);
    };
    if (typeof navigator !== 'undefined' && navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
      navigator.clipboard.writeText(text).then(done).catch(function () {
        fallbackCopyText(text, done);
      });
      return;
    }
    fallbackCopyText(text, done);
  }

  function readFileAsDataURL(file) {
    return new Promise(function (resolve, reject) {
      if (typeof FileReader === 'undefined') {
        reject(new Error('FileReader unavailable'));
        return;
      }
      var fr = new FileReader();
      fr.onload = function () { resolve(String(fr.result || '')); };
      fr.onerror = function () { reject(new Error('read failed')); };
      fr.readAsDataURL(file);
    });
  }

  function detectCanvasAlpha(ctx, w, h) {
    try {
      var data = ctx.getImageData(0, 0, w, h).data;
      var step = Math.max(4, Math.floor(data.length / (4 * 4096)) * 4);
      for (var i = 3; i < data.length; i += step) {
        if (data[i] < 250) return true;
      }
    } catch (_) {}
    return false;
  }

  function compressImageIfNeeded(file, rawDataUrl) {
    var mime = String((file && file.type) || parseDataURLMime(rawDataUrl) || '').toLowerCase();
    var size = (file && typeof file.size === 'number') ? file.size : estimateDataURLBytes(rawDataUrl);
    if (mime === 'image/gif') {
      if (size > MAX_GIF_BYTES) {
        return Promise.reject(new Error(tr('petChatGifTooLarge', 'GIF exceeds the 4 MB limit.')));
      }
      return Promise.resolve({ dataUrl: rawDataUrl, mimeType: mime, sizeBytes: size });
    }
    if (typeof Image === 'undefined' || typeof document === 'undefined') {
      return Promise.resolve({ dataUrl: rawDataUrl, mimeType: mime, sizeBytes: size });
    }
    return new Promise(function (resolve) {
      var img = new Image();
      img.onload = function () {
        var nw = img.naturalWidth || img.width || 0;
        var nh = img.naturalHeight || img.height || 0;
        var needResize = nw > MAX_EDGE_PX || nh > MAX_EDGE_PX;
        var needCompress = size > COMPRESS_TRIGGER_BYTES || needResize;
        if (!needCompress || !nw || !nh) {
          resolve({ dataUrl: rawDataUrl, mimeType: mime, sizeBytes: size });
          return;
        }
        var scale = needResize ? Math.min(MAX_EDGE_PX / nw, MAX_EDGE_PX / nh) : 1;
        var tw = Math.max(1, Math.round(nw * scale));
        var th = Math.max(1, Math.round(nh * scale));
        try {
          var canvas = document.createElement('canvas');
          canvas.width = tw;
          canvas.height = th;
          var ctx = canvas.getContext('2d');
          if (!ctx) {
            resolve({ dataUrl: rawDataUrl, mimeType: mime, sizeBytes: size });
            return;
          }
          ctx.drawImage(img, 0, 0, tw, th);
          var hasAlpha = (mime === 'image/png' || mime === 'image/webp') && detectCanvasAlpha(ctx, tw, th);
          var targetMime = hasAlpha ? 'image/webp' : 'image/jpeg';
          var outUrl = canvas.toDataURL(targetMime, 0.88);
          var outMime = parseDataURLMime(outUrl) || targetMime;
          if (!isAllowedImageMime(outMime)) {
            resolve({ dataUrl: rawDataUrl, mimeType: mime, sizeBytes: size });
            return;
          }
          var outBytes = estimateDataURLBytes(outUrl);
          if (outBytes > 0 && (needResize || outBytes < size)) {
            resolve({ dataUrl: outUrl, mimeType: outMime, sizeBytes: outBytes });
          } else {
            resolve({ dataUrl: rawDataUrl, mimeType: mime, sizeBytes: size });
          }
        } catch (_) {
          resolve({ dataUrl: rawDataUrl, mimeType: mime, sizeBytes: size });
        }
      };
      img.onerror = function () {
        resolve({ dataUrl: rawDataUrl, mimeType: mime, sizeBytes: size });
      };
      img.src = rawDataUrl;
    });
  }

  function drainSSEFrames(buf, flushAll) {
    var carry = '';
    var work = buf || '';
    if (!flushAll && work.length > 0 && work.charAt(work.length - 1) === '\r') {
      carry = '\r';
      work = work.slice(0, -1);
    }
    work = work.replace(/\r\n/g, '\n').replace(/\r/g, '\n');
    var parts = work.split('\n\n');
    var rest = flushAll ? '' : (parts.pop() + carry);
    if (flushAll) {
      parts = parts.filter(function (f) { return !!(f && f.trim()); });
    }
    return { frames: parts, rest: rest };
  }

  function isLikelyVisionError(errMsg) {
    var s = String(errMsg || '').toLowerCase();
    return /\b(400|415|422)\b/.test(s) ||
      s.indexOf('image') >= 0 ||
      s.indexOf('vision') >= 0 ||
      s.indexOf('multimodal') >= 0 ||
      s.indexOf('unsupported content') >= 0;
  }

  function formatSessionTime(ts) {
    if (!ts) return '';
    try {
      var d = new Date(ts);
      if (isNaN(d.getTime())) return '';
      var hh = String(d.getHours()).padStart(2, '0');
      var mm = String(d.getMinutes()).padStart(2, '0');
      return (d.getMonth() + 1) + '/' + d.getDate() + ' ' + hh + ':' + mm;
    } catch (_) {
      return '';
    }
  }

  var DEFAULT_BUILTIN_PET_ID = 'builtin-neko-ojousama';
  var DEFAULT_BUILTIN_AVATAR_URL = '/api/pet/assets/builtin-neko-ojousama/spritesheet.webp';
  var TRANSPARENT_PIXEL_URI = 'data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7';

  function buildPetSheetUrls(pet) {
    var sp = pet && pet.sprite;
    if (!sp || !sp.sheets || typeof sp.sheets !== 'object') return null;
    var out = {};
    Object.keys(sp.sheets).forEach(function (sk) {
      var sh = sp.sheets[sk];
      if (sh && sh.fileName) {
        out[sk] = '/api/pet/assets/' + encodeURIComponent(pet.id) + '/' + encodeURIComponent(sh.fileName);
      }
    });
    return out;
  }

  function findPetEntryById(petId, cfg) {
    var pid = String(petId || '').trim() || DEFAULT_BUILTIN_PET_ID;
    if (cfg && Array.isArray(cfg.customPets)) {
      for (var i = 0; i < cfg.customPets.length; i++) {
        var cp = cfg.customPets[i];
        if (cp && cp.id === pid) return cp;
      }
    }
    var snap = (root && root.__petStateSnapshot) || null;
    var builtins = (snap && Array.isArray(snap.builtinPets)) ? snap.builtinPets : [];
    for (var j = 0; j < builtins.length; j++) {
      if (builtins[j] && builtins[j].id === pid) return builtins[j];
    }
    return builtins[0] || null;
  }

  function resolvePetAvatarUrl(petId, cfg) {
    var entry = findPetEntryById(petId, cfg);
    if (!entry) return DEFAULT_BUILTIN_AVATAR_URL;
    if (entry.url) return entry.url;
    if (entry.id && entry.fileName) {
      return '/api/pet/assets/' + encodeURIComponent(entry.id) + '/' + encodeURIComponent(entry.fileName);
    }
    return DEFAULT_BUILTIN_AVATAR_URL;
  }

  function resolvePetAvatarThumb(petId, cfg) {
    var entry = findPetEntryById(petId, cfg);
    var Pet = root && root.TinyLabPet;
    if (!entry || !entry.sprite || !Pet || typeof Pet.getSpriteThumbStyle !== 'function') return null;
    var url = resolvePetAvatarUrl(entry.id, cfg);
    return Pet.getSpriteThumbStyle({
      url: url,
      sprite: entry.sprite,
      sheetUrls: buildPetSheetUrls(entry)
    }, 22);
  }

  function applyAvatarElement(avatarEl, avatarUrl, avatarThumb) {
    if (!avatarEl) return;
    if (avatarThumb && avatarThumb.url) {
      avatarEl.setAttribute('src', TRANSPARENT_PIXEL_URI);
      if (avatarEl.style) {
        avatarEl.style.backgroundImage = 'url(' + JSON.stringify(avatarThumb.url) + ')';
        avatarEl.style.backgroundSize = avatarThumb.bgWidth + 'px ' + avatarThumb.bgHeight + 'px';
        avatarEl.style.backgroundPosition = avatarThumb.bgX + 'px ' + avatarThumb.bgY + 'px';
        avatarEl.style.backgroundRepeat = 'no-repeat';
        avatarEl.style.imageRendering = 'pixelated';
      }
      return;
    }
    avatarEl.setAttribute('src', avatarUrl || DEFAULT_BUILTIN_AVATAR_URL);
    if (avatarEl.style) {
      avatarEl.style.backgroundImage = '';
      avatarEl.style.backgroundSize = '';
      avatarEl.style.backgroundPosition = '';
    }
  }

  function resolveInstanceMeta(petInstanceId, cfgOverride) {
    var id = normalizePetId(petInstanceId);
    var cfg = cfgOverride || (root && root.__petStateSnapshot && root.__petStateSnapshot.config) || null;
    if (cfg && Array.isArray(cfg.instances) && cfg.instances.length) {
      for (var i = 0; i < cfg.instances.length; i++) {
        var inst = cfg.instances[i];
        if (!inst || inst.id !== id) continue;
        var petId = String(inst.petId || DEFAULT_BUILTIN_PET_ID).trim();
        var petEntry = findPetEntryById(petId, cfg);
        var harnessEnabled = (typeof inst.harnessEnabled === 'boolean') ? inst.harnessEnabled : !!inst.isPrimary;
        var model = String(inst.model || (inst.isPrimary ? cfg.model : '') || '').trim();
        return {
          id: id,
          name: String(inst.name || '').trim() || (inst.isPrimary ? ((petEntry && petEntry.label) || 'Neko Ojousama') : id),
          petId: petId,
          avatarUrl: resolvePetAvatarUrl(petId, cfg),
          avatarThumb: resolvePetAvatarThumb(petId, cfg),
          model: model,
          webSearchEnabled: !!inst.webSearchEnabled,
          harnessEnabled: harnessEnabled,
          found: true,
        };
      }
      // instances 已存在但未命中该 ID → fail-closed
      return {
        id: id,
        name: id,
        petId: DEFAULT_BUILTIN_PET_ID,
        avatarUrl: resolvePetAvatarUrl(DEFAULT_BUILTIN_PET_ID, cfg),
        avatarThumb: resolvePetAvatarThumb(DEFAULT_BUILTIN_PET_ID, cfg),
        model: '',
        webSearchEnabled: false,
        harnessEnabled: false,
        found: false,
      };
    }
    if (id === DEFAULT_PET_ID) {
      var legacyPetId = (cfg && cfg.petId) ? String(cfg.petId).trim() : DEFAULT_BUILTIN_PET_ID;
      var legacyEntry = findPetEntryById(legacyPetId, cfg);
      return {
        id: DEFAULT_PET_ID,
        name: (legacyEntry && legacyEntry.label) || 'Neko Ojousama',
        petId: legacyPetId,
        avatarUrl: resolvePetAvatarUrl(legacyPetId, cfg),
        avatarThumb: resolvePetAvatarThumb(legacyPetId, cfg),
        model: cfg && typeof cfg.model === 'string' ? cfg.model.trim() : '',
        webSearchEnabled: false,
        harnessEnabled: true,
        found: true,
      };
    }
    return {
      id: id,
      name: id,
      petId: DEFAULT_BUILTIN_PET_ID,
      avatarUrl: resolvePetAvatarUrl(DEFAULT_BUILTIN_PET_ID, cfg),
      avatarThumb: resolvePetAvatarThumb(DEFAULT_BUILTIN_PET_ID, cfg),
      model: '',
      webSearchEnabled: false,
      harnessEnabled: false,
      found: false,
    };
  }

  // ===================== 密钥/凭据前端检测与 7 组正则脱敏 =====================

  var SECRET_MASK = '******';
  var SECRET_URL_CRED_RE = /([a-zA-Z][a-zA-Z0-9+.-]*:\/\/[^/\s:@"'<>]+):([^/\s@"'<>]+)@/g;
  var SECRET_KV_RE = /("?(?:api[_-]?key|password|passphrase|secret|token|cookie|set-cookie|credential|x-ui-approval-token|uiconfirmnonce)"?\s*[:=]\s*")([^"]*)(")/gi;
  var SECRET_UNQUOTED_KV_RE = /\b((?:api[_-]?key|password|passphrase|secret|access[_-]?token|auth[_-]?token|credential)\s*[:=]\s*)([^\s"',;}\]]{8,})/gi;
  var SECRET_AUTH_HEADER_RE = /\b((?:proxy-)?authorization\s*[:=]\s*(?:bearer|basic|token)\s+)([^\s"',;}\]]{4,})/gi;
  var SECRET_BEARER_RE = /\b(bearer)\s+([^\s"',;}\]]{8,})/gi;
  var SECRET_BASIC_TOKEN_RE = /\b(basic|token)\s+([^\s"',;}\]]{16,})/gi;
  var SECRET_API_KEY_RE = /\b(sk-|AIza|gsk_|xai-|pplx-|hf_|ghp_|github_pat_|AKIA)([A-Za-z0-9_-]{8,})\b/g;

  function isValidPrefixedAPIKey(prefix, body) {
    if (prefix === 'sk-') return body.length >= 8;
    if (prefix === 'AIza') return body.length >= 20;
    if (prefix === 'AKIA') return /^[0-9A-Z]{16}$/.test(body);
    if (prefix === 'ghp_' || prefix === 'github_pat_') return body.length >= 20;
    return body.length >= 16;
  }

  function isAlreadyMaskedOrRef(val) {
    if (!val || val === SECRET_MASK || val.indexOf('tl_secret_ref_') === 0) return true;
    return val.length >= 2 && /^[*•]+$/.test(val);
  }

  function looksLikeBearerToken(val) {
    if (!val || val.length < 8) return false;
    var hasUpperAfterFirst = false;
    var hasLower = false;
    for (var i = 0; i < val.length; i++) {
      var c = val.charCodeAt(i);
      if (c >= 48 && c <= 57) return true;
      if (c === 46 || c === 45 || c === 95 || c === 43 || c === 47 || c === 61) return true;
      if (c >= 65 && c <= 90) {
        if (i > 0) hasUpperAfterFirst = true;
      } else if (c >= 97 && c <= 122) {
        hasLower = true;
      }
    }
    return hasUpperAfterFirst && hasLower;
  }

  function looksLikeHighEntropyToken(val) {
    if (!val || val.length < 16) return false;
    var hasLetter = false;
    var hasDigitOrSym = false;
    for (var i = 0; i < val.length; i++) {
      var c = val.charCodeAt(i);
      if ((c >= 65 && c <= 90) || (c >= 97 && c <= 122)) {
        hasLetter = true;
      } else if ((c >= 48 && c <= 57) || c === 46 || c === 95 || c === 43 || c === 47 || c === 61) {
        hasDigitOrSym = true;
      }
      if (hasLetter && hasDigitOrSym) return true;
    }
    return false;
  }

  function redactTextForDisplay(s) {
    var out = String(s == null ? '' : s);
    if (!out) return '';
    out = out.replace(SECRET_URL_CRED_RE, function (m, prefix, pass) {
      if (isAlreadyMaskedOrRef(pass)) return m;
      return prefix + ':' + SECRET_MASK + '@';
    });
    out = out.replace(SECRET_KV_RE, function (m, prefix, val, suffix) {
      if (isAlreadyMaskedOrRef(val)) return m;
      return prefix + SECRET_MASK + suffix;
    });
    out = out.replace(SECRET_UNQUOTED_KV_RE, function (m, prefix, val) {
      if (isAlreadyMaskedOrRef(val) || !looksLikeBearerToken(val)) return m;
      return prefix + SECRET_MASK;
    });
    out = out.replace(SECRET_AUTH_HEADER_RE, function (m, prefix, val) {
      if (isAlreadyMaskedOrRef(val)) return m;
      return prefix + SECRET_MASK;
    });
    out = out.replace(SECRET_BEARER_RE, function (m, scheme, val) {
      if (isAlreadyMaskedOrRef(val) || !looksLikeBearerToken(val)) return m;
      return scheme + ' ' + SECRET_MASK;
    });
    out = out.replace(SECRET_BASIC_TOKEN_RE, function (m, scheme, val) {
      if (isAlreadyMaskedOrRef(val) || !looksLikeHighEntropyToken(val)) return m;
      return scheme + ' ' + SECRET_MASK;
    });
    out = out.replace(SECRET_API_KEY_RE, function (m, prefix, body) {
      if (!isValidPrefixedAPIKey(prefix, body)) return m;
      return prefix + SECRET_MASK;
    });
    return out;
  }

  function hasSensitiveSecrets(text) {
    var raw = String(text == null ? '' : text);
    if (!raw) return false;
    return redactTextForDisplay(raw) !== raw;
  }

  // ===================== 变更工具自动刷新作用域 =====================

  var MUTATING_UI_TOOL_SCOPES = {
    provider_create: ['providers', 'endpoint', 'quickslots', 'models'],
    provider_update: ['providers', 'endpoint', 'quickslots', 'models'],
    provider_delete: ['providers', 'endpoint', 'quickslots', 'models'],
    provider_reorder: ['providers', 'endpoint'],
    provider_bind_local_engine: ['providers', 'endpoint', 'models'],
    key_add: ['providers', 'endpoint'],
    key_update: ['providers', 'endpoint'],
    key_delete: ['providers', 'endpoint'],
    key_activate: ['providers', 'endpoint'],
    model_upsert: ['providers', 'endpoint', 'quickslots', 'models'],
    model_delete: ['providers', 'endpoint', 'quickslots', 'models'],
    combo_create: ['combos', 'endpoint', 'quickslots', 'models'],
    combo_update: ['combos', 'endpoint', 'quickslots', 'models'],
    combo_delete: ['combos', 'endpoint', 'quickslots', 'models'],
    combo_reorder: ['combos', 'endpoint'],
    combo_cleanup: ['combos', 'endpoint', 'quickslots', 'models'],
    quickslot_create: ['endpoint', 'quickslots', 'models'],
    quickslot_update: ['endpoint', 'quickslots', 'models'],
    quickslot_delete: ['endpoint', 'quickslots', 'models'],
    quickslot_reorder: ['endpoint', 'quickslots'],
    quickslot_select: ['endpoint', 'quickslots'],
    quickslot_cleanup: ['endpoint', 'quickslots', 'models'],
    quickslot_preset_apply: ['endpoint', 'quickslots', 'models'],
    quickslot_preset_save: ['endpoint', 'quickslots'],
    quickslot_preset_delete: ['endpoint', 'quickslots'],
    settings_update: ['endpoint', 'providers', 'quickslots', 'models'],
    auth_password_configure: ['endpoint'],
    system_reload: ['endpoint', 'providers', 'combos', 'quickslots', 'models'],
    engine_upsert: ['endpoint', 'providers', 'models'],
    engine_delete: ['endpoint', 'providers', 'models'],
    engine_set_enabled: ['endpoint', 'providers', 'models'],
    engine_start: ['endpoint', 'providers', 'models'],
    engine_stop: ['endpoint', 'providers', 'models'],
    engine_stop_all: ['endpoint', 'providers', 'models'],
    freehub_claim: ['providers', 'endpoint', 'monitor'],
    freehub_claim_all: ['providers', 'endpoint', 'monitor'],
    monitor_clear_usage: ['monitor'],
    monitor_reset_quota: ['monitor'],
    trace_clear: ['monitor'],
    console_logs_clear: ['monitor'],
  };

  var MUTATING_UI_DOMAIN_SCOPES = {
    providers: ['providers', 'endpoint', 'quickslots', 'models'],
    combos: ['combos', 'endpoint', 'quickslots', 'models'],
    quickslots: ['endpoint', 'quickslots', 'models'],
    settings: ['endpoint', 'providers', 'quickslots', 'models'],
    local_engine: ['endpoint', 'providers', 'models'],
    freehub: ['providers', 'endpoint', 'monitor'],
    monitor: ['monitor'],
  };

  function isFreeHubViewActive() {
    if (root && root.__jethubActive) return true;
    if (typeof document !== 'undefined' && typeof document.getElementById === 'function' && document.getElementById('free-hub-root')) {
      return true;
    }
    return false;
  }

  function getActiveMainPage() {
    if (isFreeHubViewActive()) return 'free-hub';
    if (typeof document !== 'undefined') {
      var container = typeof document.getElementById === 'function' ? document.getElementById('page-content') : null;
      var scope = (container && typeof container.querySelector === 'function') ? container : document;
      if (scope && typeof scope.querySelector === 'function') {
        if (scope.querySelector('.provider-detail')) return 'provider-detail';
        if (scope.querySelector('.settings-layout')) return 'endpoint';
        if (scope.querySelector('.usage-header')) return 'monitor';
      }
      if (typeof document.getElementById === 'function') {
        if (document.getElementById('provider-list')) return 'providers';
        if (document.getElementById('combo-list')) return 'combos';
        if (document.getElementById('quota-tbody')) return 'monitor';
      }
      if (typeof document.querySelector === 'function') {
        var nav = document.querySelector('.nav-item.active');
        if (nav) {
          var pg = (nav.dataset && nav.dataset.page) || (typeof nav.getAttribute === 'function' ? nav.getAttribute('data-page') : '');
          if (pg) return pg;
        }
      }
    }
    if (root && typeof root.currentPage === 'string' && root.currentPage) {
      return root.currentPage;
    }
    return '';
  }

  function resolveUIRefreshScopes(toolName, domain, risk) {
    var name = String(toolName || '').trim();
    if (name && Object.prototype.hasOwnProperty.call(MUTATING_UI_TOOL_SCOPES, name)) {
      return MUTATING_UI_TOOL_SCOPES[name];
    }
    var rk = String(risk || '').toLowerCase();
    if (rk === 'write' || rk === 'destructive') {
      var dom = String(domain || '').trim();
      if (dom && Object.prototype.hasOwnProperty.call(MUTATING_UI_DOMAIN_SCOPES, dom)) {
        return MUTATING_UI_DOMAIN_SCOPES[dom];
      }
    }
    return null;
  }

  // ===================== 消息与步骤渲染纯函数 =====================

  function hydrateMessages(rawMsgs) {
    var out = [];
    var stepMap = {};
    (Array.isArray(rawMsgs) ? rawMsgs : []).forEach(function (m) {
      if (!m || !m.role) return;
      if (m.role === 'user') {
        var uMsg = { role: 'user', content: m.content || '' };
        if (Array.isArray(m.attachments) && m.attachments.length) {
          uMsg.attachments = m.attachments.slice();
        }
        out.push(uMsg);
        return;
      }
      if (m.role === 'assistant') {
        var entry = {
          role: 'assistant',
          content: m.content || '',
          thinking: m.reasoning || '',
          steps: [],
          status: 'complete',
          durationMs: null,
        };
        var tcs = Array.isArray(m.toolCalls) ? m.toolCalls : (Array.isArray(m.tool_calls) ? m.tool_calls : []);
        tcs.forEach(function (tc) {
          var fn = tc && tc.function ? tc.function : {};
          var args = {};
          if (fn.arguments) {
            try { args = JSON.parse(fn.arguments); } catch (_) { args = { raw: fn.arguments }; }
          }
          var step = {
            callId: tc.id || '',
            name: fn.name || '',
            domain: '',
            risk: 'read',
            arguments: args,
            status: 'ok',
            result: null,
            durationMs: null,
          };
          entry.steps.push(step);
          if (step.callId) stepMap[step.callId] = step;
        });
        out.push(entry);
        return;
      }
      if (m.role === 'tool') {
        var parsed = null;
        if (m.content) {
          try { parsed = JSON.parse(m.content); } catch (_) { parsed = m.content; }
        }
        var tcId = m.toolCallId || m.tool_call_id || '';
        var target = tcId ? stepMap[tcId] : null;
        if (target) {
          target.result = parsed;
          if (parsed && typeof parsed === 'object' && parsed.ok === false) {
            target.status = parsed.rejected ? 'rejected' : 'error';
          }
          if (parsed && parsed.metadata && typeof parsed.metadata.durationMs === 'number') {
            target.durationMs = parsed.metadata.durationMs;
          }
        }
      }
    });
    return out;
  }

  function renderApprovalCard(step) {
    if (!step || !step.approval) return '';
    var ap = step.approval;
    if (ap.state === 'pending') {
      var risk = String(ap.risk || step.risk || 'write').toLowerCase();
      var isDestructive = risk === 'destructive';
      var riskBadge = '<span class="pet-chat-approval-risk pet-chat-approval-risk-' + escAttr(risk) + '">' + esc(risk.toUpperCase()) + '</span>';
      var toolName = ap.toolName || step.name || '';
      var args = (ap.arguments && typeof ap.arguments === 'object') ? ap.arguments : (step.arguments || {});
      var detailHtml = '';
      if (toolName === 'local_shell') {
        var cmd = String(args.command || '');
        var cwd = String(args.cwd || ap.workspace || '.');
        detailHtml =
          '<pre class="pet-chat-approval-cmd"><code>' + esc(cmd) + '</code></pre>' +
          '<div class="pet-chat-approval-meta"><span>cwd: <code>' + esc(cwd) + '</code></span></div>';
      } else if (toolName === 'local_edit') {
        var editPath = String(args.path || '');
        var editsCount = Array.isArray(args.edits) ? args.edits.length : 0;
        detailHtml =
          '<div class="pet-chat-approval-meta">' +
            '<span>path: <code>' + esc(editPath) + '</code></span>' +
            (editsCount ? '<span>' + esc(editsCount + ' ' + tr('petChatAdvEditsUnit', 'edit(s)')) + '</span>' : '') +
          '</div>';
      } else if (toolName === 'local_write') {
        var writePath = String(args.path || '');
        var contentLen = typeof args.content === 'string' ? args.content.length : 0;
        detailHtml =
          '<div class="pet-chat-approval-meta">' +
            '<span>path: <code>' + esc(writePath) + '</code></span>' +
            '<span>' + esc(formatBytes(contentLen)) + '</span>' +
          '</div>';
      }
      var nonceAttr = ap.uiConfirmNonce ? ' data-confirm-nonce="' + escAttr(ap.uiConfirmNonce) + '"' : '';
      var reasonHtml = ap.reason ? '<div class="pet-chat-approval-meta pet-chat-approval-reason-note">' + esc(ap.reason) + '</div>' : '';
      var approveBtnCls = isDestructive ? 'btn btn-sm btn-danger' : 'btn btn-sm btn-primary';
      return '<div class="pet-chat-approval' + (isDestructive ? ' pet-chat-approval-destructive' : '') + '" data-approval-box="' + escAttr(ap.approvalId) + '">' +
        '<div class="pet-chat-approval-head">' +
          '<strong>' + esc(tr('petChatApprovalRequired', 'Approval required:')) + '</strong>' +
          riskBadge +
          '<span>' + esc(ap.summary || step.name) + '</span>' +
        '</div>' +
        reasonHtml +
        detailHtml +
        '<div class="pet-chat-approval-controls">' +
          '<input type="text" class="pet-chat-approval-reason" placeholder="' + escAttr(tr('petChatRejectReason', 'Optional reason…')) + '"' + (ap.submitting ? ' disabled' : '') + '>' +
          '<button type="button" class="' + approveBtnCls + '" data-pet-approval-action="approve" data-run-id="' + escAttr(ap.runId) + '" data-approval-id="' + escAttr(ap.approvalId) + '"' + nonceAttr + (ap.submitting ? ' disabled' : '') + '>' + esc(tr('petChatApprove', 'Approve')) + '</button>' +
          '<button type="button" class="btn btn-sm" data-pet-approval-action="reject" data-run-id="' + escAttr(ap.runId) + '" data-approval-id="' + escAttr(ap.approvalId) + '"' + nonceAttr + (ap.submitting ? ' disabled' : '') + '>' + esc(tr('petChatReject', 'Reject')) + '</button>' +
        '</div>' +
      '</div>';
    }
    var label = ap.state === 'approved'
      ? tr('petChatApproved', 'Approved')
      : (ap.state === 'timed_out' ? tr('petChatTimedOut', 'Timed out') : tr('petChatRejected', 'Rejected'));
    if (ap.decisionReason) label += ' — ' + ap.decisionReason;
    return '<div class="pet-chat-approval pet-chat-approval-' + escAttr(ap.state) + '">' + esc(label) + '</div>';
  }

  function renderStep(step) {
    var icon = '⏳';
    if (step.status === 'ok') icon = '✓';
    else if (step.status === 'error') icon = '✕';
    else if (step.status === 'awaiting_approval') icon = '⚠';
    else if (step.status === 'rejected') icon = '⊘';

    var argsJson = '{}';
    try { argsJson = JSON.stringify(step.arguments || {}, null, 2); } catch (_) {}
    var resJson = '';
    if (step.result != null) {
      try { resJson = JSON.stringify(step.result, null, 2); } catch (_) { resJson = String(step.result); }
      if (resJson.length > 5000) resJson = resJson.slice(0, 5000) + '\n... (truncated)';
    }

    var uiHintHtml = '';
    if ((step.name === 'ui_navigate' || step.name === 'ui_modal') && step.status === 'ok') {
      uiHintHtml = '<div class="pet-chat-json-label">' +
        esc(tr('petChatUISwitchedInline', 'Background UI updated.')) +
        ' <button type="button" class="btn btn-sm" data-pet-view-ui="1">' + esc(tr('petChatViewPage', 'View Page')) + '</button>' +
      '</div>';
    }

    var openAttr = (step.status === 'awaiting_approval' || step.status === 'error') ? ' open' : '';
    return '<details class="pet-chat-step pet-chat-step-' + escAttr(step.status || 'running') + '"' + openAttr + '>' +
      '<summary class="pet-chat-step-head">' +
        '<span>' + icon + '</span>' +
        '<code class="pet-chat-step-name">' + esc(step.name) + '</code>' +
        (step.domain ? '<span class="pet-chat-badge">' + esc(step.domain) + '</span>' : '') +
        '<span class="pet-chat-badge pet-chat-risk-' + escAttr(step.risk || 'read') + '">' + esc(step.risk || 'read') + '</span>' +
        (step.durationMs != null ? '<span class="pet-chat-step-dur">' + esc(step.durationMs + 'ms') + '</span>' : '') +
      '</summary>' +
      '<div class="pet-chat-step-body">' +
        uiHintHtml +
        '<div><div class="pet-chat-json-label">' + esc(tr('petChatArgs', 'Arguments')) + '</div>' +
          '<pre class="pet-chat-json"><code>' + esc(argsJson) + '</code></pre></div>' +
        (resJson ? '<div><div class="pet-chat-json-label">' + esc(tr('petChatResult', 'Result')) + '</div>' +
          '<pre class="pet-chat-json"><code>' + esc(resJson) + '</code></pre></div>' : '') +
      '</div>' +
    '</details>';
  }

  function renderUserAttachments(msg) {
    var list = (Array.isArray(msg.attachments) && msg.attachments.length) ? msg.attachments : [];
    if (!list.length) return '';
    var items = list.map(function (att) {
      var src = safeAttachmentSrc(att);
      if (!src) return '';
      var alt = att.name || shortMimeLabel(att.mimeType);
      return '<button type="button" class="pet-chat-msg-thumb-btn" data-pet-lightbox-src="' + escAttr(src) + '" data-pet-lightbox-alt="' + escAttr(alt) + '">' +
        '<img class="pet-chat-msg-thumb-img" src="' + escAttr(src) + '" alt="' + escAttr(alt) + '" loading="lazy">' +
      '</button>';
    }).filter(Boolean);
    if (!items.length) return '';
    return '<div class="pet-chat-msg-thumbs">' + items.join('') + '</div>';
  }

  function buildThinkingHTML(m) {
    if (!m.thinking) return '';
    var tOpen = m.status === 'streaming' && !m.content && (!m.steps || !m.steps.length);
    return '<details class="pet-chat-thinking"' + (tOpen ? ' open' : '') + '>' +
      '<summary>' + esc(tr('petChatThinking', 'Thinking')) + '</summary>' +
      '<div class="pet-chat-thinking-body pet-chat-md">' + renderSafeMarkdown(redactTextForDisplay(m.thinking)) + '</div>' +
    '</details>';
  }

  function buildStepsHTML(m) {
    if (!m.steps || !m.steps.length) return '';
    return '<div class="pet-chat-steps">' + m.steps.map(renderStep).join('') + '</div>';
  }

  function buildApprovalsHTML(m) {
    if (!m.steps || !m.steps.length) return '';
    var cards = m.steps.map(renderApprovalCard).filter(Boolean);
    return cards.length ? cards.join('') : '';
  }

  function hasPendingApproval(m) {
    if (!m || !Array.isArray(m.steps)) return false;
    for (var i = 0; i < m.steps.length; i++) {
      var ap = m.steps[i] && m.steps[i].approval;
      if (ap && ap.state === 'pending') return true;
    }
    return false;
  }

  function hasRunningStep(m) {
    if (!m || !Array.isArray(m.steps)) return false;
    for (var i = 0; i < m.steps.length; i++) {
      if (m.steps[i] && m.steps[i].status === 'running') return true;
    }
    return false;
  }

  function buildBodyHTML(m) {
    if (m.status === 'loading' && !m.content && !m.error && !m.thinking && (!m.steps || !m.steps.length)) {
      return '<div class="pet-chat-bubble">' + esc(tr('petChatRunning', 'Assistant is thinking…')) + '</div>';
    }
    if (m.status === 'streaming' && !m.content && !m.error && !hasPendingApproval(m) && hasRunningStep(m)) {
      return '<div class="pet-chat-bubble pet-chat-simple-working">' + esc(tr('petChatRunning', 'Assistant is thinking…')) + '</div>';
    }
    if (m.content || m.error) {
      var body = m.content ? renderSafeMarkdown(redactTextForDisplay(m.content)) : '';
      if (m.error) body += (body ? '<br>' : '') + '<span>[' + esc(tr('error', 'Error')) + '] ' + esc(redactTextForDisplay(m.error)) + '</span>';
      return '<div class="pet-chat-bubble pet-chat-md' + (m.status === 'error' ? ' is-error' : '') + '">' + body + '</div>';
    }
    return '';
  }

  function buildMetaHTML(m) {
    var meta = [];
    if (m.model) meta.push(m.model);
    if (m.steps && m.steps.length) meta.push(m.steps.length + ' ' + tr('petChatStepsUnit', 'tools'));
    if (m.durationMs != null) meta.push(m.durationMs + 'ms');
    if (!meta.length) return '';
    return '<div class="pet-chat-msg-meta">' + esc(meta.join(' · ')) + '</div>';
  }

  function buildMessageInnerHTML(m) {
    if (m.role === 'user') {
      var inner = renderUserAttachments(m);
      if (m.content) {
        inner += '<div class="pet-chat-bubble pet-chat-md">' + renderSafeMarkdown(m.content) + '</div>';
      }
      return inner;
    }
    return '<div class="pet-chat-thinking-slot">' + buildThinkingHTML(m) + '</div>' +
      '<div class="pet-chat-steps-slot">' + buildStepsHTML(m) + '</div>' +
      '<div class="pet-chat-approvals-slot">' + buildApprovalsHTML(m) + '</div>' +
      '<div class="pet-chat-body-slot">' + buildBodyHTML(m) + '</div>' +
      '<div class="pet-chat-meta-slot">' + buildMetaHTML(m) + '</div>';
  }

  function isScrolledNearBottom(box) {
    if (!box) return true;
    var gap = (box.scrollHeight || 0) - (box.scrollTop || 0) - (box.clientHeight || 0);
    return gap <= 80;
  }

  // ===================== 独立悬浮对话窗实例 PetChatWindow =====================

  function PetChatWindow(petInstanceId, manager) {
    this.petInstanceId = normalizePetId(petInstanceId);
    this.manager = manager;
    this.rootEl = null;
    this.refs = {};
    this._activeInteractionCleanup = null;
    this._restoreGeomBeforeExpand = null;

    var meta = resolveInstanceMeta(this.petInstanceId);
    var win = this;
    this.state = {
      petInstanceId: this.petInstanceId,
      instanceName: meta.name,
      petId: meta.petId,
      avatarUrl: meta.avatarUrl,
      avatarThumb: meta.avatarThumb || null,
      webSearchEnabled: meta.webSearchEnabled,
      harnessEnabled: meta.harnessEnabled,
      open: false,
      minimized: false,
      expanded: false,
      sidebarOpen: true,
      sessionId: '',
      sessionTitle: '',
      sessions: [],
      configuredModel: meta.model,
      capabilities: null,
      activeDomains: [],
      advancedMode: false,
      yoloMode: false,
      simpleMode: loadSimpleMode(),
      plaintextSecretsConfirmed: false,
      overlayOpacity: loadOverlayOpacity(),
      messages: [],
      pendingImages: [],
      running: false,
      activeRunId: '',
      abortCtrl: null,
      runSeq: 0,
      loadSeq: 0,
      renderTimer: null,
      pendingStreamMsgIdx: -1,
      pendingStreamSlots: {},
      uiChangedHint: '',
      attachedContext: null,
      previewSeq: 0,
      savingLogIds: {},
      analyzingLogIds: {},
      geom: null,
    };

    // 共享目录与全局浮层引用通过属性代理到 Manager，保证旧访问器与多窗完全一致
    Object.defineProperties(this.state, {
      models: {
        enumerable: true,
        get: function () { return win.manager.models; },
        set: function (v) { win.manager.models = Array.isArray(v) ? v : []; },
      },
      quickslots: {
        enumerable: true,
        get: function () { return win.manager.quickslots; },
        set: function (v) { win.manager.quickslots = Array.isArray(v) ? v : []; },
      },
      advConfirmOverlay: {
        enumerable: true,
        get: function () { return win.manager.advConfirmOverlay; },
        set: function (v) { win.manager.advConfirmOverlay = v; },
      },
      yoloConfirmOverlay: {
        enumerable: true,
        get: function () { return win.manager.yoloConfirmOverlay; },
        set: function (v) { win.manager.yoloConfirmOverlay = v; },
      },
      secretConfirmOverlay: {
        enumerable: true,
        get: function () { return win.manager.secretConfirmOverlay; },
        set: function (v) { win.manager.secretConfirmOverlay = v; },
      },
      capsOverlay: {
        enumerable: true,
        get: function () { return win.manager.capsOverlay; },
        set: function (v) { win.manager.capsOverlay = v; },
      },
      logOverlay: {
        enumerable: true,
        get: function () { return win.manager.logOverlay; },
        set: function (v) { win.manager.logOverlay = v; },
      },
      lightbox: {
        enumerable: true,
        get: function () { return win.manager.lightbox; },
        set: function (v) { win.manager.lightbox = v; },
      },
      uiRefreshTimer: {
        enumerable: true,
        get: function () { return win.manager.uiRefreshTimer; },
        set: function (v) { win.manager.uiRefreshTimer = v; },
      },
      uiRefreshInFlight: {
        enumerable: true,
        get: function () { return win.manager.uiRefreshInFlight; },
        set: function (v) { win.manager.uiRefreshInFlight = v; },
      },
      pendingUIRefreshScopes: {
        enumerable: true,
        get: function () { return win.manager.pendingUIRefreshScopes; },
        set: function (v) { win.manager.pendingUIRefreshScopes = v || {}; },
      },
      listeners: {
        enumerable: true,
        get: function () { return win.manager.listeners; },
      },
    });
  }

  PetChatWindow.prototype.ref = function (role) {
    if (this.refs && this.refs[role]) return this.refs[role];
    if (this.rootEl && typeof this.rootEl.querySelector === 'function') {
      var found = this.rootEl.querySelector('[data-role="' + role + '"]');
      if (found) this.refs[role] = found;
      return found;
    }
    return null;
  };

  PetChatWindow.prototype.syncInstanceMeta = function (cfgOverride) {
    var meta = resolveInstanceMeta(this.petInstanceId, cfgOverride);
    if (meta.model !== this.state.configuredModel) {
      this.state.plaintextSecretsConfirmed = false;
    }
    this.state.instanceName = meta.name;
    this.state.petId = meta.petId;
    this.state.avatarUrl = meta.avatarUrl;
    this.state.avatarThumb = meta.avatarThumb || null;
    this.state.configuredModel = meta.model;
    this.state.webSearchEnabled = meta.webSearchEnabled;
    this.state.harnessEnabled = meta.harnessEnabled;
    if (!this.state.harnessEnabled) {
      this.state.advancedMode = false;
      this.state.yoloMode = false;
    }
    this.updateHeaderUI();
    this.updateNoModelBar();
    this.updateVisionHintBar();
  };

  PetChatWindow.prototype.resolveCurrentModel = function () {
    var preferred = this.state.configuredModel || '';
    if (!preferred) {
      var meta = resolveInstanceMeta(this.petInstanceId);
      preferred = meta.model || '';
    }
    if (root && typeof root.petResolveModel === 'function') {
      return root.petResolveModel(preferred, this.manager.models, this.manager.quickslots);
    }
    return { model: preferred, source: preferred ? 'configured' : 'none', invalidConfigured: false };
  };

  PetChatWindow.prototype.isModelMissingVision = function (modelId) {
    var models = this.manager.models;
    if (!modelId || !Array.isArray(models) || !models.length) return false;
    var found = null;
    for (var i = 0; i < models.length; i++) {
      var m = models[i];
      if (!m) continue;
      var id = m.id || m.name || m.model || '';
      if (id === modelId) {
        found = m;
        break;
      }
    }
    if (!found || !Array.isArray(found.capabilities) || found.capabilities.length === 0) return false;
    for (var j = 0; j < found.capabilities.length; j++) {
      if (String(found.capabilities[j] || '').toLowerCase() === 'vision') return false;
    }
    return true;
  };

  PetChatWindow.prototype.ensureDOM = function () {
    if (typeof document === 'undefined') return null;
    if (this.rootEl) return this.rootEl;
    var host = this.manager.ensureWindowsRoot();
    if (!host) return null;

    var el = document.createElement('div');
    el.className = 'pet-chat-window';
    el.setAttribute('data-pet-instance-id', this.petInstanceId);
    el.setAttribute('role', 'dialog');
    el.setAttribute('aria-modal', 'false');
    el.setAttribute('aria-label', this.state.instanceName + ' · ' + tr('petChatTitle', 'Desktop Pet Assistant'));

    // 严格遵守：窗口实例内部绝不使用硬编码 id="pet-chat-*"，全部使用 data-role + this.refs。
    el.innerHTML =
      '<div class="pet-chat-dialog" data-role="dialog">' +
        '<div class="pet-chat-header" data-role="header">' +
          '<div class="pet-chat-header-left">' +
            '<button type="button" class="pet-chat-icon-btn" data-role="sidebar-toggle" title="' + escAttr(tr('petChatToggleHistory', 'Toggle History')) + '">☰</button>' +
            '<img class="pet-chat-pet-avatar" data-role="pet-avatar" src="' + escAttr(this.state.avatarUrl) + '" alt="">' +
            '<span class="pet-chat-pet-name" data-role="pet-name">' + esc(this.state.instanceName) + '</span>' +
            '<span class="pet-chat-perm-badge is-web" data-role="web-badge" hidden>Web</span>' +
            '<span class="pet-chat-perm-badge is-harness" data-role="harness-badge">Harness</span>' +
            '<span class="pet-chat-title" data-role="title">' + esc(tr('petChatNewChat', 'New Chat')) + '</span>' +
            '<button type="button" class="pet-chat-icon-btn" data-role="new-btn" title="' + escAttr(tr('petChatNewChat', 'New Chat')) + '">+</button>' +
          '</div>' +
          '<div class="pet-chat-header-right">' +
            '<button type="button" class="pet-chat-model-pill" data-role="model-pill">' + esc(tr('petChatAutoModel', 'Auto')) + '</button>' +
            '<button type="button" class="pet-chat-cap-pill" data-role="cap-pill">' + esc(tr('petChatLoadingCaps', 'Loading…')) + '</button>' +
            '<button type="button" class="pet-chat-adv-pill is-disabled" data-role="adv-pill" disabled aria-pressed="false" title="' + escAttr(tr('petChatAdvDisabledTip', 'Advanced Mode is disabled in Settings → Desktop Pet')) + '">' + esc(tr('petChatAdvPill', 'Advanced')) + '</button>' +
            '<button type="button" class="pet-chat-yolo-pill" data-role="yolo-pill" aria-pressed="false" title="' + escAttr(tr('petChatYoloReadyTip', 'Enable YOLO Mode (auto-approve all operations requiring confirmation)')) + '">' + esc(tr('petChatYoloPill', 'YOLO')) + '</button>' +
            '<button type="button" class="pet-chat-icon-btn pet-chat-simple-btn" data-role="simple-btn" aria-pressed="false" aria-label="' + escAttr(tr('petChatSimpleOffTip', 'Simple Mode (Off): click to show only collapsible thinking and replies, hiding tool calls')) + '" title="' + escAttr(tr('petChatSimpleOffTip', 'Simple Mode (Off): click to show only collapsible thinking and replies, hiding tool calls')) + '">' +
              '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="4" width="18" height="16" rx="3"/><line x1="7" y1="9" x2="17" y2="9"/><line x1="7" y1="14" x2="13" y2="14"/></svg>' +
            '</button>' +
            '<div class="pet-chat-opacity-ctrl" data-role="opacity-ctrl" title="' + escAttr(tr('petChatOverlayOpacityTip', 'Adjust background opacity & blur')) + '">' +
              '<svg class="pet-chat-opacity-icon" width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M12 3a9 9 0 0 1 0 18z" fill="currentColor"/></svg>' +
              '<input type="range" class="pet-chat-opacity-slider" data-role="opacity-slider" min="0" max="100" step="1" value="100" aria-label="' + escAttr(tr('petChatOverlayOpacityLabel', 'Window opacity')) + '">' +
              '<span class="pet-chat-opacity-val" data-role="opacity-val">100%</span>' +
            '</div>' +
            '<button type="button" class="pet-chat-icon-btn" data-role="expand-btn" title="' + escAttr(tr('petChatExpand', 'Expand / Restore')) + '" aria-label="Expand">□</button>' +
            '<button type="button" class="pet-chat-icon-btn" data-role="minimize-btn" title="' + escAttr(tr('petChatMinimize', 'Minimize / Restore')) + '" aria-label="Minimize">−</button>' +
            '<button type="button" class="pet-chat-icon-btn" data-role="close-btn" aria-label="Close">×</button>' +
          '</div>' +
        '</div>' +
        '<div class="pet-chat-ui-banner" data-role="ui-banner" hidden>' +
          '<span data-role="ui-banner-text"></span>' +
          '<button type="button" class="btn btn-sm" data-role="ui-view-btn">' + esc(tr('petChatViewPage', 'View Page')) + '</button>' +
        '</div>' +
        '<div class="pet-chat-attached-banner" data-role="attached-ctx-banner" hidden>' +
          '<div class="pet-chat-attached-banner-info" data-role="attached-ctx-text"></div>' +
          '<div class="pet-chat-attached-banner-actions">' +
            '<button type="button" class="btn btn-sm" data-role="attached-preview-btn">' + esc(tr('petChatLogPreviewBtn', 'Preview Log')) + '</button>' +
          '</div>' +
        '</div>' +
        '<div class="pet-chat-body">' +
          '<aside class="pet-chat-sidebar" data-role="sidebar">' +
            '<div class="pet-chat-sidebar-head">' + esc(tr('petChatHistory', 'History')) + '</div>' +
            '<div class="pet-chat-session-list" data-role="session-list"></div>' +
          '</aside>' +
          '<section class="pet-chat-main">' +
            '<div class="pet-chat-messages" data-role="messages"></div>' +
          '</section>' +
        '</div>' +
        '<div class="pet-chat-nomodel-bar" data-role="nomodel-bar" hidden>' +
          '<span>' + esc(tr('petChatNoModelHint', 'No available text model configured.')) + '</span>' +
          '<div class="pet-chat-nomodel-actions">' +
            '<button type="button" class="btn btn-sm" data-role="nomodel-pick">' + esc(tr('petDefaultModelSelect', 'Choose Model')) + '</button>' +
            '<button type="button" class="btn btn-sm" data-role="nomodel-prov">' + esc(tr('providers', 'Providers')) + '</button>' +
          '</div>' +
        '</div>' +
        '<div class="pet-chat-adv-banner" data-role="adv-banner" hidden>' +
          '<span class="pet-chat-adv-banner-dot" aria-hidden="true"></span>' +
          '<span class="pet-chat-adv-banner-text" data-role="adv-banner-text"></span>' +
          '<button type="button" class="pet-chat-icon-btn pet-chat-adv-banner-close" data-role="adv-banner-close" aria-label="Disable Advanced Mode">×</button>' +
        '</div>' +
        '<div class="pet-chat-yolo-banner" data-role="yolo-banner" hidden>' +
          '<span class="pet-chat-yolo-banner-dot" aria-hidden="true">⚡</span>' +
          '<span class="pet-chat-yolo-banner-text" data-role="yolo-banner-text"></span>' +
          '<button type="button" class="pet-chat-icon-btn pet-chat-yolo-banner-close" data-role="yolo-banner-close" aria-label="Disable YOLO Mode">×</button>' +
        '</div>' +
        '<div class="pet-chat-footer" data-role="footer">' +
          '<div class="pet-chat-vision-hint" data-role="vision-hint" hidden>' +
            esc(tr('petChatVisionHint', 'The selected model may not declare vision capability. You can still send or switch to a multimodal model.')) +
          '</div>' +
          '<div class="pet-chat-input-thumbs" data-role="input-thumbs" hidden></div>' +
          '<div class="pet-chat-drop-hint">' + esc(tr('petChatDropImageHint', 'Drop images here to attach (PNG/JPG/WEBP/GIF, max 4)')) + '</div>' +
          '<div class="pet-chat-input-row">' +
            '<input type="file" data-role="image-input" accept="image/png,image/jpeg,image/webp,image/gif" multiple hidden>' +
            '<button type="button" class="pet-chat-icon-btn pet-chat-attach-btn" data-role="attach-btn" title="' + escAttr(tr('petChatAttachImage', 'Attach image (or Ctrl+V paste)')) + '" aria-label="' + escAttr(tr('petChatAttachImage', 'Attach image')) + '">' +
              '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="3" width="18" height="18" rx="3"/><circle cx="8.5" cy="8.5" r="1.5"/><path d="M21 15l-5-5L5 21"/></svg>' +
            '</button>' +
            '<textarea class="pet-chat-input" data-role="input" rows="1" placeholder="' + escAttr(tr('petChatPlaceholder', 'Ask TinyLab Assistant to inspect, navigate, or operate...')) + '"></textarea>' +
            '<button type="button" class="btn btn-primary pet-chat-send-btn" data-role="send-btn">' + esc(tr('petChatSend', 'Send')) + '</button>' +
          '</div>' +
          '<div class="pet-chat-footer-hint">' +
            '<span data-role="status-text">' + esc(tr('petChatDoubleClickHint', 'Double-click pet to toggle chat · Enter to send · Shift+Enter for newline · Ctrl+V to paste image')) + '</span>' +
            '<span data-role="session-hint"></span>' +
          '</div>' +
        '</div>' +
        '<div class="pet-chat-resize-handle" data-role="resize-handle" aria-hidden="true"></div>' +
      '</div>';

    this.rootEl = el;
    this.refs = {};
    if (typeof el.querySelectorAll === 'function') {
      var nodes = el.querySelectorAll('[data-role]');
      for (var i = 0; i < nodes.length; i++) {
        var rName = nodes[i].getAttribute('data-role');
        if (rName) this.refs[rName] = nodes[i];
      }
    }

    if (!this.state.geom) {
      var savedAll = loadAllWindowGeoms();
      if (savedAll[this.petInstanceId]) {
        this.state.geom = clampWindowGeom(savedAll[this.petInstanceId]);
      } else {
        var vp = viewportSize();
        var openCount = this.manager.windows.size;
        var baseX = Math.max(16, Math.round((vp.vw - WIN_DEFAULT_W) / 2) + openCount * WIN_STAGGER_PX);
        var baseY = Math.max(24, Math.round((vp.vh - WIN_DEFAULT_H) / 2) + openCount * WIN_STAGGER_PX);
        this.state.geom = clampWindowGeom({ x: baseX, y: baseY, width: WIN_DEFAULT_W, height: WIN_DEFAULT_H });
      }
    }
    this.applyGeom();
    this.bindEvents();
    this.applyOverlayOpacity(this.state.overlayOpacity, false);
    this.applySimpleMode(this.state.simpleMode, false);
    host.appendChild(el);
    return el;
  };

  PetChatWindow.prototype.applyGeom = function () {
    if (!this.rootEl || !this.state.geom) return;
    var g = clampWindowGeom(this.state.geom);
    this.state.geom = g;
    if (this.rootEl.style) {
      this.rootEl.style.left = g.x + 'px';
      this.rootEl.style.top = g.y + 'px';
      this.rootEl.style.width = g.width + 'px';
      this.rootEl.style.height = g.height + 'px';
    }
  };

  PetChatWindow.prototype._clearInteraction = function () {
    if (this._activeInteractionCleanup) {
      this._activeInteractionCleanup();
      this._activeInteractionCleanup = null;
    }
  };

  PetChatWindow.prototype._startDrag = function (e) {
    if (!e || (typeof e.button === 'number' && e.button !== 0)) return;
    var tgt = e.target;
    if (tgt && tgt.closest && tgt.closest('button, input, textarea, select, [data-role="opacity-ctrl"]')) return;
    if (!this.rootEl || !this.state.geom || typeof document === 'undefined') return;
    this._clearInteraction();
    if (typeof e.preventDefault === 'function') e.preventDefault();

    var win = this;
    var startX = e.clientX;
    var startY = e.clientY;
    var baseX = this.state.geom.x;
    var baseY = this.state.geom.y;
    if (this.rootEl.classList) this.rootEl.classList.add('is-dragging');

    var onMove = function (mv) {
      win.state.geom = clampWindowGeom({
        x: baseX + (mv.clientX - startX),
        y: baseY + (mv.clientY - startY),
        width: win.state.geom.width,
        height: win.state.geom.height,
      });
      win.applyGeom();
    };
    var onUp = function () {
      win._clearInteraction();
      saveWindowGeom(win.petInstanceId, win.state.geom);
    };
    document.addEventListener('mousemove', onMove);
    document.addEventListener('mouseup', onUp);
    this._activeInteractionCleanup = function () {
      document.removeEventListener('mousemove', onMove);
      document.removeEventListener('mouseup', onUp);
      if (win.rootEl && win.rootEl.classList) win.rootEl.classList.remove('is-dragging');
    };
  };

  PetChatWindow.prototype._startResize = function (e) {
    if (!e || (typeof e.button === 'number' && e.button !== 0)) return;
    if (!this.rootEl || !this.state.geom || typeof document === 'undefined') return;
    this._clearInteraction();
    if (typeof e.preventDefault === 'function') e.preventDefault();
    if (typeof e.stopPropagation === 'function') e.stopPropagation();

    var win = this;
    var startX = e.clientX;
    var startY = e.clientY;
    var baseW = this.state.geom.width;
    var baseH = this.state.geom.height;
    if (this.rootEl.classList) this.rootEl.classList.add('is-resizing');

    var onMove = function (mv) {
      win.state.geom = clampWindowGeom({
        x: win.state.geom.x,
        y: win.state.geom.y,
        width: baseW + (mv.clientX - startX),
        height: baseH + (mv.clientY - startY),
      });
      win.applyGeom();
    };
    var onUp = function () {
      win._clearInteraction();
      win.state.expanded = false;
      saveWindowGeom(win.petInstanceId, win.state.geom);
    };
    document.addEventListener('mousemove', onMove);
    document.addEventListener('mouseup', onUp);
    this._activeInteractionCleanup = function () {
      document.removeEventListener('mousemove', onMove);
      document.removeEventListener('mouseup', onUp);
      if (win.rootEl && win.rootEl.classList) win.rootEl.classList.remove('is-resizing');
    };
  };

  PetChatWindow.prototype.toggleMinimize = function (forceVal) {
    var next = typeof forceVal === 'boolean' ? forceVal : !this.state.minimized;
    this.state.minimized = next;
    if (this.rootEl && this.rootEl.classList) {
      this.rootEl.classList.toggle('is-minimized', next);
    }
    return next;
  };

  PetChatWindow.prototype.toggleExpand = function () {
    if (this.state.minimized) this.toggleMinimize(false);
    var vp = viewportSize();
    if (!this.state.expanded) {
      this._restoreGeomBeforeExpand = this.state.geom ? Object.assign({}, this.state.geom) : null;
      this.state.expanded = true;
      var w = Math.min(960, Math.max(WIN_MIN_W, vp.vw - 32));
      var h = Math.min(720, Math.max(WIN_MIN_H, vp.vh - 32));
      this.state.geom = clampWindowGeom({
        x: Math.round((vp.vw - w) / 2),
        y: Math.round((vp.vh - h) / 2),
        width: w,
        height: h,
      });
    } else {
      this.state.expanded = false;
      this.state.geom = clampWindowGeom(this._restoreGeomBeforeExpand || {
        x: Math.round((vp.vw - WIN_DEFAULT_W) / 2),
        y: Math.round((vp.vh - WIN_DEFAULT_H) / 2),
        width: WIN_DEFAULT_W,
        height: WIN_DEFAULT_H,
      });
    }
    this.applyGeom();
    saveWindowGeom(this.petInstanceId, this.state.geom);
  };

  PetChatWindow.prototype.bindEvents = function () {
    var win = this;
    var el = this.rootEl;
    if (!el) return;

    var onFocus = function () { win.manager.focusPet(win.petInstanceId); };
    el.addEventListener('mousedown', onFocus, true);
    el.addEventListener('pointerdown', onFocus, true);

    var header = this.ref('header');
    if (header) header.addEventListener('mousedown', function (e) { win._startDrag(e); });

    var resizeHandle = this.ref('resize-handle');
    if (resizeHandle) resizeHandle.addEventListener('mousedown', function (e) { win._startResize(e); });

    var closeBtn = this.ref('close-btn');
    if (closeBtn) closeBtn.addEventListener('click', function () { win.manager.closeForPet(win.petInstanceId); });

    var minBtn = this.ref('minimize-btn');
    if (minBtn) minBtn.addEventListener('click', function () { win.toggleMinimize(); });

    var expandBtn = this.ref('expand-btn');
    if (expandBtn) expandBtn.addEventListener('click', function () { win.toggleExpand(); });

    var sbToggle = this.ref('sidebar-toggle');
    if (sbToggle) {
      sbToggle.addEventListener('click', function () {
        win.state.sidebarOpen = !win.state.sidebarOpen;
        var sb = win.ref('sidebar');
        if (sb && sb.classList) sb.classList.toggle('collapsed', !win.state.sidebarOpen);
      });
    }

    var newBtn = this.ref('new-btn');
    if (newBtn) newBtn.addEventListener('click', function () { win.startNewSession(); });

    var modelPill = this.ref('model-pill');
    if (modelPill) modelPill.addEventListener('click', function () { win.openModelSelector(); });

    var capPill = this.ref('cap-pill');
    if (capPill) capPill.addEventListener('click', function () { win.openCapabilitiesOverlay(); });

    var advPill = this.ref('adv-pill');
    if (advPill) advPill.addEventListener('click', function () { win.toggleAdvancedMode(); });

    var advBannerClose = this.ref('adv-banner-close');
    if (advBannerClose) {
      advBannerClose.addEventListener('click', function () {
        if (win.state.advancedMode) {
          win.state.advancedMode = false;
          win.updateAdvancedModeUI();
        }
      });
    }

    var yoloPill = this.ref('yolo-pill');
    if (yoloPill) yoloPill.addEventListener('click', function () { win.toggleYoloMode(); });

    var yoloBannerClose = this.ref('yolo-banner-close');
    if (yoloBannerClose) {
      yoloBannerClose.addEventListener('click', function () {
        if (win.state.yoloMode) {
          win.state.yoloMode = false;
          win.updateYoloModeUI();
        }
      });
    }

    var simpleBtn = this.ref('simple-btn');
    if (simpleBtn) simpleBtn.addEventListener('click', function () { win.toggleSimpleMode(); });

    var opacityCtrl = this.ref('opacity-ctrl');
    if (opacityCtrl) {
      var stopProp = function (e) { if (e && typeof e.stopPropagation === 'function') e.stopPropagation(); };
      opacityCtrl.addEventListener('click', stopProp);
      opacityCtrl.addEventListener('mousedown', stopProp);
      opacityCtrl.addEventListener('pointerdown', stopProp);
    }
    var opacitySlider = this.ref('opacity-slider');
    if (opacitySlider) {
      var onOpacityChange = function (e) {
        if (e && typeof e.stopPropagation === 'function') e.stopPropagation();
        win.applyOverlayOpacity(opacitySlider.value, true);
      };
      opacitySlider.addEventListener('input', onOpacityChange);
      opacitySlider.addEventListener('change', onOpacityChange);
    }

    var uiViewBtn = this.ref('ui-view-btn');
    if (uiViewBtn) {
      uiViewBtn.addEventListener('click', function () {
        win.state.uiChangedHint = '';
        win.updateUIBanner();
        win.manager.closeForPet(win.petInstanceId);
      });
    }

    var previewBtn = this.ref('attached-preview-btn');
    if (previewBtn) {
      previewBtn.addEventListener('click', function () {
        if (win.state.attachedContext && win.state.attachedContext.sourceSessionId) {
          win.openLogPreviewOverlay(win.state.attachedContext.sourceSessionId);
        }
      });
    }

    var nmPick = this.ref('nomodel-pick');
    if (nmPick) nmPick.addEventListener('click', function () { win.openModelSelector(); });

    var nmProv = this.ref('nomodel-prov');
    if (nmProv) {
      nmProv.addEventListener('click', function () {
        win.manager.closeForPet(win.petInstanceId);
        if (root && typeof root.navigateTo === 'function') root.navigateTo('providers');
      });
    }

    var input = this.ref('input');
    if (input) {
      input.addEventListener('input', function () { win.autoResizeInput(); });
      input.addEventListener('paste', function (e) { win.handlePasteEvent(e); });
      input.addEventListener('keydown', function (e) {
        if (e.key === 'Enter' && !e.shiftKey) {
          e.preventDefault();
          if (!win.state.running) win.sendMessage(input.value);
        }
      });
    }

    var imgInput = this.ref('image-input');
    var attachBtn = this.ref('attach-btn');
    if (attachBtn) {
      attachBtn.addEventListener('click', function () {
        if (win.state.running) return;
        if (imgInput) imgInput.click();
      });
    }
    if (imgInput) {
      imgInput.addEventListener('change', function () {
        if (imgInput.files && imgInput.files.length) {
          win.addPendingImageFiles(imgInput.files);
        }
        imgInput.value = '';
      });
    }

    var footer = this.ref('footer');
    if (footer) {
      footer.addEventListener('dragover', function (e) {
        if (!e.dataTransfer) return;
        e.preventDefault();
        footer.classList.add('is-dragover');
      });
      footer.addEventListener('dragleave', function (e) {
        if (e.currentTarget && e.relatedTarget && e.currentTarget.contains(e.relatedTarget)) return;
        footer.classList.remove('is-dragover');
      });
      footer.addEventListener('drop', function (e) {
        e.preventDefault();
        footer.classList.remove('is-dragover');
        if (e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files.length) {
          win.addPendingImageFiles(e.dataTransfer.files);
        }
      });
    }

    var thumbs = this.ref('input-thumbs');
    if (thumbs) {
      thumbs.addEventListener('click', function (e) {
        var delBtn = e.target && e.target.closest ? e.target.closest('[data-pet-remove-img]') : null;
        if (delBtn) {
          e.stopPropagation();
          win.removePendingImage(Number(delBtn.getAttribute('data-pet-remove-img')));
          return;
        }
        var thumb = e.target && e.target.closest ? e.target.closest('[data-pet-lightbox-src]') : null;
        if (thumb) {
          win.manager.openLightbox(thumb.getAttribute('data-pet-lightbox-src'), thumb.getAttribute('data-pet-lightbox-alt'));
        }
      });
    }

    var sendBtn = this.ref('send-btn');
    if (sendBtn) {
      sendBtn.addEventListener('click', function () {
        if (win.state.running) win.stopRun();
        else win.sendMessage(input ? input.value : '');
      });
    }

    var sessList = this.ref('session-list');
    if (sessList) {
      sessList.addEventListener('click', function (e) {
        var analyzeBtn = e.target && e.target.closest ? e.target.closest('[data-pet-analyze-sess]') : null;
        if (analyzeBtn) {
          e.stopPropagation();
          win.analyzeSession(analyzeBtn.getAttribute('data-pet-analyze-sess'));
          return;
        }
        var saveBtn = e.target && e.target.closest ? e.target.closest('[data-pet-save-sess]') : null;
        if (saveBtn) {
          e.stopPropagation();
          win.saveSessionLog(saveBtn.getAttribute('data-pet-save-sess'));
          return;
        }
        var delBtn = e.target && e.target.closest ? e.target.closest('[data-pet-del-sess]') : null;
        if (delBtn) {
          e.stopPropagation();
          win.deleteSession(delBtn.getAttribute('data-pet-del-sess'));
          return;
        }
        var item = e.target && e.target.closest ? e.target.closest('[data-pet-sess-id]') : null;
        if (item) {
          win.loadSession(item.getAttribute('data-pet-sess-id'));
        }
      });
    }

    var messagesBox = this.ref('messages');
    if (messagesBox) {
      messagesBox.addEventListener('click', function (e) {
        var copyBtn = e.target && e.target.closest ? e.target.closest('[data-tl-copy-code]') : null;
        if (copyBtn) {
          var wrap = copyBtn.closest ? copyBtn.closest('.tl-code-block') : null;
          var codeEl = wrap ? wrap.querySelector('pre code, pre') : null;
          if (codeEl) copyTextToClipboard(codeEl.textContent || '', copyBtn);
          return;
        }
        var thumb = e.target && e.target.closest ? e.target.closest('[data-pet-lightbox-src]') : null;
        if (thumb) {
          win.manager.openLightbox(thumb.getAttribute('data-pet-lightbox-src'), thumb.getAttribute('data-pet-lightbox-alt'));
          return;
        }
        var mdImg = e.target && e.target.closest ? e.target.closest('.tl-md-img') : null;
        if (mdImg) {
          win.manager.openLightbox(mdImg.getAttribute('src'), mdImg.getAttribute('alt') || '');
          return;
        }
        var sampleBtn = e.target && e.target.closest ? e.target.closest('[data-pet-sample]') : null;
        if (sampleBtn) {
          var prompt = sampleBtn.getAttribute('data-pet-sample') || '';
          if (prompt) win.sendMessage(prompt);
          return;
        }
        var viewBtn = e.target && e.target.closest ? e.target.closest('[data-pet-view-ui]') : null;
        if (viewBtn) {
          win.manager.closeForPet(win.petInstanceId);
          return;
        }
        var actBtn = e.target && e.target.closest ? e.target.closest('[data-pet-approval-action]') : null;
        if (actBtn) {
          var act = actBtn.getAttribute('data-pet-approval-action');
          var runId = actBtn.getAttribute('data-run-id') || '';
          var approvalId = actBtn.getAttribute('data-approval-id') || '';
          var nonce = actBtn.getAttribute('data-confirm-nonce') || '';
          var box = actBtn.closest('[data-approval-box]');
          var reasonEl = box ? box.querySelector('.pet-chat-approval-reason') : null;
          win.submitApproval(runId, approvalId, act === 'approve', reasonEl ? reasonEl.value : '', nonce);
        }
      });
    }
  };

  PetChatWindow.prototype.applyOverlayOpacity = function (rawVal, persist) {
    var pct = clampOverlayOpacity(rawVal);
    this.state.overlayOpacity = pct;
    if (persist) writeStorage(OVERLAY_OPACITY_KEY, String(pct));
    var ratio = pct / 100;
    var alpha = Number((OVERLAY_MAX_ALPHA * ratio).toFixed(4));
    var blurPx = Number((OVERLAY_MAX_BLUR_PX * ratio).toFixed(2));
    var winRatio = Number((0.28 + 0.68 * ratio).toFixed(3));
    if (this.rootEl) {
      if (this.rootEl.style && typeof this.rootEl.style.setProperty === 'function') {
        this.rootEl.style.setProperty('--pet-chat-overlay-alpha', String(alpha));
        this.rootEl.style.setProperty('--pet-chat-overlay-blur', blurPx + 'px');
        this.rootEl.style.setProperty('--pet-chat-win-ratio', String(winRatio));
        this.rootEl.style.setProperty('--pet-chat-win-alpha', String(winRatio));
      }
      if (this.rootEl.classList && typeof this.rootEl.classList.toggle === 'function') {
        this.rootEl.classList.toggle('is-overlay-clear', pct === 0);
      }
    }
    var slider = this.ref('opacity-slider');
    if (slider) {
      slider.value = String(pct);
      if (typeof slider.setAttribute === 'function') {
        slider.setAttribute('aria-valuenow', String(pct));
        slider.setAttribute('aria-valuetext', pct + '%');
      }
    }
    var valEl = this.ref('opacity-val');
    if (valEl) valEl.textContent = pct + '%';
    return { pct: pct, alpha: alpha, blurPx: blurPx };
  };

  PetChatWindow.prototype.applySimpleMode = function (enabled, persist) {
    var on = !!enabled;
    this.state.simpleMode = on;
    if (persist) writeStorage(SIMPLE_MODE_KEY, on ? '1' : '0');
    var dlg = this.ref('dialog');
    if (dlg && dlg.classList && typeof dlg.classList.toggle === 'function') {
      dlg.classList.toggle('is-simple-mode', on);
    }
    var btn = this.ref('simple-btn');
    if (btn) {
      if (btn.classList && typeof btn.classList.toggle === 'function') {
        btn.classList.toggle('is-active', on);
      }
      if (typeof btn.setAttribute === 'function') {
        btn.setAttribute('aria-pressed', on ? 'true' : 'false');
      }
      var tip = on
        ? tr('petChatSimpleOnTip', 'Simple Mode (On): showing only collapsible thinking and replies — click to show full details')
        : tr('petChatSimpleOffTip', 'Simple Mode (Off): click to show only collapsible thinking and replies, hiding tool calls');
      btn.title = tip;
      if (typeof btn.setAttribute === 'function') btn.setAttribute('aria-label', tip);
    }
    return on;
  };

  PetChatWindow.prototype.toggleSimpleMode = function () {
    return this.applySimpleMode(!this.state.simpleMode, true);
  };

  PetChatWindow.prototype.autoResizeInput = function () {
    var input = this.ref('input');
    if (!input || !input.style) return;
    input.style.height = 'auto';
    input.style.height = Math.min(150, Math.max(42, input.scrollHeight)) + 'px';
  };

  PetChatWindow.prototype.updateHeaderUI = function () {
    if (!this.rootEl) return;
    var avatar = this.ref('pet-avatar');
    if (avatar) applyAvatarElement(avatar, this.state.avatarUrl, this.state.avatarThumb);
    var petName = this.ref('pet-name');
    if (petName) petName.textContent = this.state.instanceName || this.petInstanceId;

    var webBadge = this.ref('web-badge');
    if (webBadge) webBadge.hidden = !this.state.webSearchEnabled;
    var harnessBadge = this.ref('harness-badge');
    if (harnessBadge) {
      harnessBadge.textContent = this.state.harnessEnabled ? 'Harness' : tr('petChatChatOnlyBadge', 'Chat Only');
      if (harnessBadge.classList) {
        harnessBadge.classList.toggle('is-harness', !!this.state.harnessEnabled);
        harnessBadge.classList.toggle('is-off', !this.state.harnessEnabled);
      }
    }

    var titleEl = this.ref('title');
    if (titleEl) titleEl.textContent = this.state.sessionTitle || tr('petChatNewChat', 'New Chat');

    var pill = this.ref('model-pill');
    if (pill) {
      var res = this.resolveCurrentModel();
      if (res.model) pill.textContent = (res.invalidConfigured ? '⚠ ' : '') + res.model;
      else pill.textContent = tr('petChatNoModelShort', 'No Model');
      if (pill.classList) pill.classList.toggle('is-warn', !res.model || !!res.invalidConfigured);
      pill.title = res.invalidConfigured
        ? tr('petModelInvalidWarning', 'Configured model unavailable')
        : tr('petDefaultModel', 'Default Chat Model');
    }

    var capPill = this.ref('cap-pill');
    if (capPill) {
      if (!this.state.capabilities) {
        capPill.textContent = tr('petChatLoadingCaps', 'Loading…');
      } else {
        var txt = (this.state.capabilities.totalTools || 0) + ' ' + tr('petChatToolsUnit', 'tools');
        if (this.state.activeDomains.length) txt += ' (+' + this.state.activeDomains.length + ')';
        capPill.textContent = txt;
      }
    }

    var sendBtn = this.ref('send-btn');
    if (sendBtn) {
      sendBtn.textContent = this.state.running ? tr('petChatStop', 'Stop') : tr('petChatSend', 'Send');
      if (sendBtn.classList) {
        sendBtn.classList.toggle('btn-danger', this.state.running);
        sendBtn.classList.toggle('btn-primary', !this.state.running);
      }
    }

    var attachBtn = this.ref('attach-btn');
    if (attachBtn) attachBtn.disabled = !!this.state.running;

    var sessHint = this.ref('session-hint');
    if (sessHint) sessHint.textContent = this.state.sessionId ? ('#' + this.state.sessionId.slice(-6)) : '';
    this.updateAdvancedModeUI();
    this.updateYoloModeUI();
    this.applySimpleMode(this.state.simpleMode, false);
    this.renderPendingThumbs();
    this.updateVisionHintBar();
  };

  PetChatWindow.prototype.isAdvancedAvailable = function () {
    return !!(this.state.harnessEnabled && this.state.capabilities && this.state.capabilities.advancedModeAvailable);
  };

  PetChatWindow.prototype.isAnalysisSession = function () {
    return !!(this.state.attachedContext && this.state.attachedContext.sourceSessionId);
  };

  PetChatWindow.prototype.isHarnessReadOnly = function () {
    return !!(this.state.capabilities && this.state.capabilities.harnessReadOnly);
  };

  PetChatWindow.prototype.isYoloBlocked = function () {
    return !this.state.harnessEnabled || this.isAnalysisSession() || this.isHarnessReadOnly();
  };

  PetChatWindow.prototype.updateAdvancedModeUI = function () {
    var avail = this.isAdvancedAvailable();
    var inAnalysis = this.isAnalysisSession();
    var harnessOk = !!this.state.harnessEnabled;
    if (!avail || inAnalysis || !harnessOk) {
      this.state.advancedMode = false;
    }
    var pill = this.ref('adv-pill');
    if (pill) {
      var canToggle = harnessOk && avail && !inAnalysis;
      pill.disabled = !canToggle;
      if (pill.classList) {
        pill.classList.toggle('is-disabled', !canToggle);
        pill.classList.toggle('is-active', !!this.state.advancedMode && canToggle);
      }
      if (typeof pill.setAttribute === 'function') {
        pill.setAttribute('aria-pressed', (this.state.advancedMode && canToggle) ? 'true' : 'false');
      }
      pill.textContent = tr('petChatAdvPill', 'Advanced');
      if (!harnessOk) {
        pill.title = tr('petChatHarnessDisabledTip', 'Harness tools are disabled for this pet instance');
      } else if (!avail) {
        pill.title = tr('petChatAdvDisabledTip', 'Advanced Mode is disabled in Settings → Desktop Pet');
      } else if (inAnalysis) {
        pill.title = tr('petChatAdvBlockedAnalysis', 'Advanced Mode is disabled in session diagnostic chats');
      } else if (this.state.advancedMode) {
        pill.title = tr('petChatAdvActiveTip', 'Advanced Mode active (click to disable)');
      } else {
        pill.title = tr('petChatAdvReadyTip', 'Enable Advanced Mode (local workspace files & shell)');
      }
    }
    var banner = this.ref('adv-banner');
    var bannerTxt = this.ref('adv-banner-text');
    if (banner && bannerTxt) {
      if (this.state.advancedMode && harnessOk && avail && !inAnalysis) {
        var caps = this.state.capabilities || {};
        var ws = caps.advancedWorkspaceLabel || 'workspace';
        var sh = caps.advancedModeShell || 'powershell';
        var pol = caps.harnessReadOnly ? 'read-only' : (caps.defaultPolicy || 'tiered');
        bannerTxt.textContent = tr(
          'petChatAdvBannerText',
          'Advanced Mode active · Workspace: {0} · Shell: {1} · Policy: {2}',
          [ws, sh, pol]
        );
        banner.hidden = false;
      } else {
        banner.hidden = true;
        bannerTxt.textContent = '';
      }
    }
  };

  PetChatWindow.prototype.toggleAdvancedMode = function () {
    if (!this.state.harnessEnabled) {
      notifyToast(tr('petChatHarnessDisabledTip', 'Harness tools are disabled for this pet instance'), 'warning');
      return false;
    }
    if (!this.isAdvancedAvailable()) {
      notifyToast(tr('petChatAdvDisabledTip', 'Advanced Mode is disabled in Settings → Desktop Pet'), 'warning');
      return false;
    }
    if (this.isAnalysisSession()) {
      notifyToast(tr('petChatAdvBlockedAnalysis', 'Advanced Mode is disabled in session diagnostic chats'), 'warning');
      return false;
    }
    if (this.state.advancedMode) {
      this.state.advancedMode = false;
      this.updateAdvancedModeUI();
      return false;
    }
    if (readSessionStorage(ADV_CONFIRMED_KEY) === '1') {
      this.state.advancedMode = true;
      this.updateAdvancedModeUI();
      return true;
    }
    this.manager.openAdvConfirmOverlay(this);
    return false;
  };

  PetChatWindow.prototype.updateYoloModeUI = function () {
    var harnessOk = !!this.state.harnessEnabled;
    var inAnalysis = this.isAnalysisSession();
    var readOnly = this.isHarnessReadOnly();
    var canToggle = harnessOk && !inAnalysis && !readOnly;
    if (!canToggle) {
      this.state.yoloMode = false;
    }
    var pill = this.ref('yolo-pill');
    if (pill) {
      pill.disabled = !canToggle;
      if (pill.classList) {
        pill.classList.toggle('is-disabled', !canToggle);
        pill.classList.toggle('is-active', !!this.state.yoloMode && canToggle);
      }
      if (typeof pill.setAttribute === 'function') {
        pill.setAttribute('aria-pressed', (this.state.yoloMode && canToggle) ? 'true' : 'false');
      }
      pill.textContent = tr('petChatYoloPill', 'YOLO');
      if (!harnessOk) {
        pill.title = tr('petChatHarnessDisabledTip', 'Harness tools are disabled for this pet instance');
      } else if (inAnalysis) {
        pill.title = tr('petChatYoloBlockedAnalysis', 'YOLO Mode is disabled in session diagnostic chats');
      } else if (readOnly) {
        pill.title = tr('petChatYoloBlockedReadOnly', 'YOLO Mode is disabled while Harness Read-Only mode is active');
      } else if (this.state.yoloMode) {
        pill.title = tr('petChatYoloActiveTip', 'YOLO Mode active — all approvals execute automatically (click to disable)');
      } else {
        pill.title = tr('petChatYoloReadyTip', 'Enable YOLO Mode (auto-approve all operations requiring confirmation)');
      }
    }
    var banner = this.ref('yolo-banner');
    var bannerTxt = this.ref('yolo-banner-text');
    if (banner && bannerTxt) {
      if (this.state.yoloMode && canToggle) {
        bannerTxt.textContent = tr('petChatYoloBannerText', 'YOLO Mode active · All operations requiring approval will execute automatically');
        banner.hidden = false;
      } else {
        banner.hidden = true;
        bannerTxt.textContent = '';
      }
    }
  };

  PetChatWindow.prototype.autoApprovePendingApprovals = function () {
    if (!this.state.yoloMode || this.isYoloBlocked()) return 0;
    var count = 0;
    var reason = tr('petChatYoloAutoApprovedReason', 'Auto-approved by YOLO mode');
    for (var i = 0; i < this.state.messages.length; i++) {
      var steps = this.state.messages[i] && this.state.messages[i].steps;
      if (!Array.isArray(steps)) continue;
      for (var j = 0; j < steps.length; j++) {
        var ap = steps[j] && steps[j].approval;
        if (ap && ap.state === 'pending' && !ap.submitting && ap.approvalId && ap.runId) {
          count++;
          this.submitApproval(ap.runId, ap.approvalId, true, reason, ap.uiConfirmNonce);
        }
      }
    }
    return count;
  };

  PetChatWindow.prototype.toggleYoloMode = function () {
    if (!this.state.harnessEnabled) {
      notifyToast(tr('petChatHarnessDisabledTip', 'Harness tools are disabled for this pet instance'), 'warning');
      return false;
    }
    if (this.isAnalysisSession()) {
      notifyToast(tr('petChatYoloBlockedAnalysis', 'YOLO Mode is disabled in session diagnostic chats'), 'warning');
      return false;
    }
    if (this.isHarnessReadOnly()) {
      notifyToast(tr('petChatYoloBlockedReadOnly', 'YOLO Mode is disabled while Harness Read-Only mode is active'), 'warning');
      return false;
    }
    if (this.state.yoloMode) {
      this.state.yoloMode = false;
      this.updateYoloModeUI();
      return false;
    }
    if (readSessionStorage(YOLO_CONFIRMED_KEY) === '1') {
      this.state.yoloMode = true;
      this.updateYoloModeUI();
      this.autoApprovePendingApprovals();
      return true;
    }
    this.manager.openYoloConfirmOverlay(this);
    return false;
  };

  PetChatWindow.prototype.updateUIBanner = function () {
    var bar = this.ref('ui-banner');
    var txt = this.ref('ui-banner-text');
    if (!bar || !txt) return;
    if (!this.state.uiChangedHint) {
      bar.hidden = true;
      return;
    }
    txt.textContent = this.state.uiChangedHint;
    bar.hidden = false;
  };

  PetChatWindow.prototype.updateAttachedContextBanner = function () {
    var bar = this.ref('attached-ctx-banner');
    var txt = this.ref('attached-ctx-text');
    var btn = this.ref('attached-preview-btn');
    if (!bar || !txt) return;
    var ac = this.state.attachedContext;
    if (!ac || !ac.sourceSessionId) {
      bar.hidden = true;
      txt.textContent = '';
      return;
    }
    var shortId = String(ac.sourceSessionId).replace(/[^0-9a-zA-Z]/g, '').slice(-6) || ac.sourceSessionId;
    var label = tr(
      'petChatLogAttachedBanner',
      'Attached session log #{0} (Model: {1} · {2} runs / {3} steps / {4} tools)',
      [shortId, ac.sourceModel || '-', String(ac.totalRuns || 0), String(ac.totalSteps || 0), String(ac.totalToolCalls || 0)]
    );
    if (ac.partial) label += ' (' + tr('petChatLogPartialBadge', 'Persisted messages only') + ')';
    if (ac.contentEvicted) label += ' (' + tr('petChatLogEvictedBadge', 'Snapshot expired') + ')';
    txt.textContent = label;
    if (btn) btn.textContent = tr('petChatLogPreviewBtn', 'Preview Log');
    bar.hidden = false;
  };

  PetChatWindow.prototype.updateInputPlaceholder = function () {
    var input = this.ref('input');
    if (!input) return;
    if (this.state.attachedContext && this.state.attachedContext.sourceSessionId) {
      input.placeholder = tr('petChatAnalyzePlaceholder', 'Ask anything about the attached session log...');
    } else {
      input.placeholder = tr('petChatPlaceholder', 'Ask TinyLab Assistant to inspect, navigate, or operate...');
    }
  };

  PetChatWindow.prototype.updateNoModelBar = function () {
    var bar = this.ref('nomodel-bar');
    if (!bar) return;
    bar.hidden = !!this.resolveCurrentModel().model;
  };

  PetChatWindow.prototype.updateVisionHintBar = function () {
    var bar = this.ref('vision-hint');
    if (!bar) return;
    var res = this.resolveCurrentModel();
    bar.hidden = !(this.state.pendingImages.length > 0 && !!res.model && this.isModelMissingVision(res.model));
  };

  // ===================== 每窗独立图片附件队列 =====================

  PetChatWindow.prototype.addPendingImageData = function (item) {
    if (!item || !item.dataUrl) return { ok: false, reason: 'empty' };
    var mime = String(item.mimeType || parseDataURLMime(item.dataUrl) || '').toLowerCase();
    if (!isAllowedImageMime(mime)) {
      notifyToast(tr('petChatImageUnsupported', 'Only PNG, JPEG, WebP, and GIF images are supported (SVG is rejected).'), 'warning');
      return { ok: false, reason: 'mime' };
    }
    if (this.state.running) {
      notifyToast(tr('petChatImageLocked', 'Wait for the current response before editing images.'), 'info');
      return { ok: false, reason: 'locked' };
    }
    if (this.state.pendingImages.length >= MAX_PENDING_IMAGES) {
      if (!item.silentLimit) {
        notifyToast(tr('petChatImageLimit', 'Up to {0} images per message.', [String(MAX_PENDING_IMAGES)]), 'warning');
      }
      return { ok: false, reason: 'limit' };
    }
    var sizeBytes = Number(item.sizeBytes) || estimateDataURLBytes(item.dataUrl);
    if (sizeBytes <= 0 || sizeBytes > MAX_DECODED_IMAGE_BYTES) {
      notifyToast(tr('petChatImageTooLarge', 'Image exceeds the 5 MB limit.'), 'warning');
      return { ok: false, reason: 'size' };
    }
    this.state.pendingImages.push({
      id: 'img-' + Date.now() + '-' + Math.random().toString(36).slice(2, 8),
      dataUrl: String(item.dataUrl),
      mimeType: mime,
      sizeBytes: sizeBytes,
      name: String(item.name || (shortMimeLabel(mime).toLowerCase() + '-image')).slice(0, 120),
    });
    this.renderPendingThumbs();
    this.updateVisionHintBar();
    return { ok: true };
  };

  PetChatWindow.prototype.removePendingImage = function (idOrIndex) {
    if (this.state.running) return false;
    var prev = this.state.pendingImages.length;
    if (typeof idOrIndex === 'number') {
      if (idOrIndex >= 0 && idOrIndex < this.state.pendingImages.length) {
        this.state.pendingImages.splice(idOrIndex, 1);
      }
    } else {
      this.state.pendingImages = this.state.pendingImages.filter(function (img) { return img.id !== idOrIndex; });
    }
    if (this.state.pendingImages.length !== prev) {
      this.renderPendingThumbs();
      this.updateVisionHintBar();
      return true;
    }
    return false;
  };

  PetChatWindow.prototype.clearPendingImages = function () {
    this.state.pendingImages = [];
    this.renderPendingThumbs();
    this.updateVisionHintBar();
  };

  PetChatWindow.prototype.addPendingImageFiles = function (fileList) {
    var win = this;
    var files = Array.prototype.slice.call(fileList || []);
    if (!files.length) return Promise.resolve([]);
    if (this.state.running) {
      notifyToast(tr('petChatImageLocked', 'Wait for the current response before editing images.'), 'info');
      return Promise.resolve([]);
    }
    var limitSkipped = 0;
    var unsupportedSkipped = 0;
    var chain = Promise.resolve([]);
    files.forEach(function (file) {
      chain = chain.then(function (results) {
        if (!file) return results;
        var mime = String(file.type || '').toLowerCase();
        if (!isAllowedImageMime(mime)) {
          unsupportedSkipped++;
          results.push({ ok: false, reason: 'mime' });
          return results;
        }
        if (win.state.pendingImages.length >= MAX_PENDING_IMAGES) {
          limitSkipped++;
          results.push({ ok: false, reason: 'limit' });
          return results;
        }
        if (mime === 'image/gif' && typeof file.size === 'number' && file.size > MAX_GIF_BYTES) {
          notifyToast(tr('petChatGifTooLarge', 'GIF exceeds the 4 MB limit.'), 'warning');
          results.push({ ok: false, reason: 'size' });
          return results;
        }
        return readFileAsDataURL(file).then(function (rawUrl) {
          return compressImageIfNeeded(file, rawUrl);
        }).then(function (processed) {
          var res = win.addPendingImageData({
            dataUrl: processed.dataUrl,
            mimeType: processed.mimeType,
            sizeBytes: processed.sizeBytes,
            name: file.name || '',
            silentLimit: true,
          });
          if (!res.ok && res.reason === 'limit') limitSkipped++;
          results.push(res);
          return results;
        }).catch(function (err) {
          notifyToast((err && err.message) || tr('petChatImageTooLarge', 'Image could not be processed.'), 'warning');
          results.push({ ok: false, reason: 'error' });
          return results;
        });
      });
    });
    return chain.then(function (results) {
      if (unsupportedSkipped > 0) {
        notifyToast(tr('petChatImageUnsupported', 'Only PNG, JPEG, WebP, and GIF images are supported (SVG is rejected).'), 'warning');
      }
      if (limitSkipped > 0) {
        notifyToast(tr('petChatImageLimit', 'Up to {0} images per message.', [String(MAX_PENDING_IMAGES)]), 'warning');
      }
      return results;
    });
  };

  PetChatWindow.prototype.handlePasteEvent = function (e) {
    if (!e || !e.clipboardData || !e.clipboardData.items) return false;
    var items = e.clipboardData.items;
    var imgFiles = [];
    for (var i = 0; i < items.length; i++) {
      var it = items[i];
      if (!it || it.kind !== 'file') continue;
      var t = String(it.type || '').toLowerCase();
      var f = typeof it.getAsFile === 'function' ? it.getAsFile() : null;
      if (!t && f && f.type) t = String(f.type).toLowerCase();
      if (t.indexOf('image/') === 0) {
        imgFiles.push(f || { type: t, name: 'pasted' });
      }
    }
    if (!imgFiles.length) return false;
    if (typeof e.preventDefault === 'function') e.preventDefault();
    this.addPendingImageFiles(imgFiles);
    return true;
  };

  PetChatWindow.prototype.renderPendingThumbs = function () {
    var box = this.ref('input-thumbs');
    if (!box) return;
    if (!this.state.pendingImages.length) {
      box.hidden = true;
      box.innerHTML = '';
      return;
    }
    var running = this.state.running;
    box.hidden = false;
    box.innerHTML = this.state.pendingImages.map(function (img, idx) {
      var meta = shortMimeLabel(img.mimeType) + ' · ' + formatBytes(img.sizeBytes);
      var title = (img.name ? img.name + ' · ' : '') + meta;
      return '<div class="pet-chat-input-thumb" title="' + escAttr(title) + '">' +
        '<img class="pet-chat-thumb-img" src="' + escAttr(img.dataUrl) + '" alt="' + escAttr(img.name || meta) + '" data-pet-lightbox-src="' + escAttr(img.dataUrl) + '" data-pet-lightbox-alt="' + escAttr(title) + '">' +
        '<span class="pet-chat-thumb-meta">' + esc(shortMimeLabel(img.mimeType)) + '</span>' +
        '<button type="button" class="pet-chat-thumb-del" data-pet-remove-img="' + idx + '"' + (running ? ' disabled' : '') + ' aria-label="' + escAttr(tr('delete', 'Delete')) + '">×</button>' +
      '</div>';
    }).join('');
  };

  // ===================== 每窗独立渲染与 50ms 五槽位流式更新 =====================

  PetChatWindow.prototype.renderSessionList = function () {
    var el = this.ref('session-list');
    if (!el) return;
    if (!this.state.sessions.length) {
      el.innerHTML = '<div class="pet-chat-session-empty">' + esc(tr('petChatNoHistory', 'No saved conversations')) + '</div>';
      return;
    }
    var activeSessId = this.state.sessionId;
    var savingIds = this.state.savingLogIds;
    var analyzingIds = this.state.analyzingLogIds;
    el.innerHTML = this.state.sessions.map(function (s) {
      var title = s.firstMessage || s.title || s.model || s.id;
      var active = s.id === activeSessId ? ' active' : '';
      var sub = (s.messageCount || 0) + ' ' + tr('petChatMsgUnit', 'msgs');
      var tStr = formatSessionTime(s.updatedAt);
      if (tStr) sub += ' · ' + tStr;
      var badges = '';
      if (s.hasFullLog) badges += '<span class="pet-chat-session-badge pet-chat-badge-trace">' + esc(tr('petChatTraceBadge', 'TRACE')) + '</span>';
      if (s.attachedSourceId) badges += '<span class="pet-chat-session-badge pet-chat-badge-diag">' + esc(tr('petChatDiagBadge', 'DIAG')) + '</span>';
      var saving = !!savingIds[s.id];
      var analyzing = !!analyzingIds[s.id];
      return '<div class="pet-chat-session-item' + active + '" data-pet-sess-id="' + escAttr(s.id) + '">' +
        '<div class="pet-chat-session-meta">' +
          '<div class="pet-chat-session-title">' + esc(title) + '</div>' +
          '<div class="pet-chat-session-sub"><span>' + esc(sub) + '</span>' + badges + '</div>' +
        '</div>' +
        '<div class="pet-chat-session-actions">' +
          '<button type="button" class="pet-chat-session-act" data-pet-analyze-sess="' + escAttr(s.id) + '" title="' + escAttr(tr('petChatAnalyzeLog', 'Analyze this session in a new chat')) + '"' + (analyzing ? ' disabled' : '') + '>' + SVG_ANALYZE + '</button>' +
          '<button type="button" class="pet-chat-session-act" data-pet-save-sess="' + escAttr(s.id) + '" title="' + escAttr(tr('petChatSaveLog', 'Save full session log (.md)')) + '"' + (saving ? ' disabled' : '') + '>' + SVG_SAVE + '</button>' +
          '<button type="button" class="pet-chat-session-del" data-pet-del-sess="' + escAttr(s.id) + '" title="' + escAttr(tr('delete', 'Delete')) + '">×</button>' +
        '</div>' +
      '</div>';
    }).join('');
  };

  PetChatWindow.prototype.renderMessages = function (forceScrollBottom) {
    var box = this.ref('messages');
    if (!box) return;
    var stickBottom = forceScrollBottom || isScrolledNearBottom(box);

    if (!this.state.messages.length) {
      if (this.state.attachedContext && this.state.attachedContext.sourceSessionId) {
        var shortId = String(this.state.attachedContext.sourceSessionId).replace(/[^0-9a-zA-Z]/g, '').slice(-6) || this.state.attachedContext.sourceSessionId;
        box.innerHTML =
          '<div class="pet-chat-empty">' +
            '<div class="pet-chat-empty-title">' + esc(tr('petChatAnalyzeWelcomeTitle', 'Session Diagnostic Mode')) + '</div>' +
            '<div class="pet-chat-empty-sub">' + esc(tr('petChatAnalyzeWelcomeSub', 'The full execution log from session #{0} is attached in context. Type your analysis question below — nothing is sent automatically.', [shortId])) + '</div>' +
          '</div>';
        return;
      }
      var totalTools = this.state.capabilities ? (this.state.capabilities.totalTools || 0) : '…';
      var domCount = this.state.capabilities && this.state.capabilities.domains ? this.state.capabilities.domains.length : '…';
      var samples = this.state.harnessEnabled ? [
        tr('petChatSample1', 'Check overall model availability and health status'),
        tr('petChatSample2', 'Switch to the Monitor page'),
        tr('petChatSample3', 'Open Local Engine settings'),
        tr('petChatSample4', 'Inspect Free Hub balances across enabled providers'),
      ] : [];
      var welcomeSub = this.state.harnessEnabled
        ? tr('petChatWelcomeSub', 'Connected to {0} tools across {1} domains. Read actions run automatically; write and delete actions require approval.', [String(totalTools), String(domCount)])
        : (this.state.webSearchEnabled
            ? tr('petChatWelcomeWebSub', 'Web Search companion ready ({0} tools). TinyLab management APIs are isolated.', [String(totalTools)])
            : tr('petChatWelcomeChatSub', 'Persona chat companion ready. TinyLab management tools are disabled for this pet.'));
      box.innerHTML =
        '<div class="pet-chat-empty">' +
          '<div class="pet-chat-empty-title">' + esc(this.state.instanceName || tr('petChatWelcomeTitle', 'TinyLab Desktop Pet Assistant')) + '</div>' +
          '<div class="pet-chat-empty-sub">' + esc(welcomeSub) + '</div>' +
          (samples.length ? '<div class="pet-chat-samples">' +
            samples.map(function (s) {
              return '<button type="button" class="pet-chat-sample-chip" data-pet-sample="' + escAttr(s) + '">' + esc(s) + '</button>';
            }).join('') +
          '</div>' : '') +
        '</div>';
      return;
    }

    box.innerHTML = this.state.messages.map(function (m, idx) {
      var isUser = m.role === 'user';
      return '<div class="pet-chat-msg ' + (isUser ? 'user' : 'assistant') + '" data-pet-msg-idx="' + idx + '">' +
        buildMessageInnerHTML(m) +
      '</div>';
    }).join('');
    decorateRichContent(box);
    if (stickBottom) box.scrollTop = box.scrollHeight;
  };

  PetChatWindow.prototype.cancelScheduledRender = function () {
    if (this.state.renderTimer) {
      clearTimeout(this.state.renderTimer);
      this.state.renderTimer = null;
    }
    this.state.pendingStreamMsgIdx = -1;
    this.state.pendingStreamSlots = {};
  };

  PetChatWindow.prototype.updateAssistantSlots = function (msgIdx, slots) {
    var box = this.ref('messages');
    if (!box) return false;
    var node = typeof box.querySelector === 'function'
      ? box.querySelector('[data-pet-msg-idx="' + msgIdx + '"]')
      : null;
    var m = this.state.messages[msgIdx];
    if (!node || !m || m.role !== 'assistant' || typeof node.querySelector !== 'function') {
      return false;
    }
    var stickBottom = isScrolledNearBottom(box);
    var updated = false;
    if (slots.thinking) {
      var tSlot = node.querySelector('.pet-chat-thinking-slot');
      if (tSlot) { tSlot.innerHTML = buildThinkingHTML(m); decorateRichContent(tSlot); updated = true; }
    }
    if (slots.steps) {
      var sSlot = node.querySelector('.pet-chat-steps-slot');
      if (sSlot) { sSlot.innerHTML = buildStepsHTML(m); updated = true; }
    }
    if (slots.approvals) {
      var aSlot = node.querySelector('.pet-chat-approvals-slot');
      if (aSlot) { aSlot.innerHTML = buildApprovalsHTML(m); updated = true; }
    }
    if (slots.body) {
      var bSlot = node.querySelector('.pet-chat-body-slot');
      if (bSlot) { bSlot.innerHTML = buildBodyHTML(m); decorateRichContent(bSlot); updated = true; }
    }
    if (slots.meta) {
      var mSlot = node.querySelector('.pet-chat-meta-slot');
      if (mSlot) { mSlot.innerHTML = buildMetaHTML(m); updated = true; }
    }
    if (updated && stickBottom) box.scrollTop = box.scrollHeight;
    return updated;
  };

  PetChatWindow.prototype.updateMessageNode = function (msgIdx, slots) {
    this.cancelScheduledRender();
    if (slots && this.updateAssistantSlots(msgIdx, slots)) return;
    var box = this.ref('messages');
    if (!box) return;
    var node = typeof box.querySelector === 'function'
      ? box.querySelector('[data-pet-msg-idx="' + msgIdx + '"]')
      : null;
    if (!node || !this.state.messages[msgIdx]) {
      this.renderMessages(false);
      return;
    }
    var stickBottom = isScrolledNearBottom(box);
    node.innerHTML = buildMessageInnerHTML(this.state.messages[msgIdx]);
    decorateRichContent(node);
    if (stickBottom) box.scrollTop = box.scrollHeight;
  };

  PetChatWindow.prototype.scheduleRender = function (msgIdx, slotName) {
    if (typeof msgIdx === 'number') this.state.pendingStreamMsgIdx = msgIdx;
    if (slotName) this.state.pendingStreamSlots[slotName] = true;
    if (this.state.renderTimer) return;
    var win = this;
    this.state.renderTimer = setTimeout(function () {
      win.state.renderTimer = null;
      var idx = win.state.pendingStreamMsgIdx;
      var slots = win.state.pendingStreamSlots;
      win.state.pendingStreamMsgIdx = -1;
      win.state.pendingStreamSlots = {};
      if (idx >= 0) {
        if (!win.updateAssistantSlots(idx, slots)) {
          win.updateMessageNode(idx);
        }
      } else {
        win.renderMessages(false);
      }
    }, 50);
  };

  PetChatWindow.prototype.flushRenderNow = function (forceScrollBottom) {
    this.cancelScheduledRender();
    this.renderMessages(!!forceScrollBottom);
  };

  PetChatWindow.prototype.restoreDraft = function (text, images) {
    var input = this.ref('input');
    if (input && !input.value && text) {
      input.value = text;
      this.autoResizeInput();
    }
    if (Array.isArray(images) && images.length && !this.state.pendingImages.length) {
      this.state.pendingImages = images.slice();
      this.renderPendingThumbs();
      this.updateVisionHintBar();
    }
  };

  PetChatWindow.prototype.findStep = function (msg, callId) {
    if (!msg || !Array.isArray(msg.steps)) return null;
    for (var i = msg.steps.length - 1; i >= 0; i--) {
      if (msg.steps[i].callId === callId) return msg.steps[i];
    }
    return msg.steps.length ? msg.steps[msg.steps.length - 1] : null;
  };

  PetChatWindow.prototype.handleSSEEvent = function (ev, msgIdx, expectedRunSeq) {
    if (typeof expectedRunSeq === 'number' && expectedRunSeq !== this.state.runSeq) return;
    var msg = this.state.messages[msgIdx];
    if (!ev || !msg) return;
    if (ev.sessionId) this.state.sessionId = ev.sessionId;
    if (ev.runId) this.state.activeRunId = ev.runId;
    var d = ev.data || {};

    switch (ev.type) {
      case 'run_start':
        msg.status = 'streaming';
        if (Array.isArray(d.activeDomains)) this.state.activeDomains = d.activeDomains.slice();
        this.updateHeaderUI();
        this.updateMessageNode(msgIdx, { body: true });
        break;
      case 'user_message':
        if (msgIdx > 0) {
          var prevMsg = this.state.messages[msgIdx - 1];
          if (prevMsg && prevMsg.role === 'user') {
            var changed = false;
            if (typeof d.message === 'string' && d.message && prevMsg.content !== d.message) {
              prevMsg.content = d.message;
              changed = true;
            }
            if (Array.isArray(d.attachments) && d.attachments.length) {
              prevMsg.attachments = d.attachments.map(function (att, i) {
                var local = prevMsg.attachments && prevMsg.attachments[i];
                return {
                  id: local && local.id ? local.id : '',
                  mediaId: att.mediaId,
                  mimeType: att.mimeType,
                  sizeBytes: att.sizeBytes,
                  name: att.name,
                  dataUrl: local && local.dataUrl ? local.dataUrl : '',
                };
              });
              changed = true;
            }
            if (changed) this.updateMessageNode(msgIdx - 1);
          }
        }
        break;
      case 'thinking_delta':
        msg.status = 'streaming';
        if (d.delta) msg.thinking += d.delta;
        this.scheduleRender(msgIdx, 'thinking');
        break;
      case 'text_delta':
        msg.status = 'streaming';
        if (d.delta) msg.content += d.delta;
        this.scheduleRender(msgIdx, 'body');
        break;
      case 'tool_call_start':
        msg.status = 'streaming';
        msg.steps.push({
          callId: d.callId || ('tc-' + msg.steps.length),
          name: d.name || '',
          domain: d.domain || '',
          risk: d.risk || 'read',
          arguments: d.arguments || {},
          status: 'running',
          approval: null,
          result: null,
          durationMs: null,
        });
        this.updateMessageNode(msgIdx, { steps: true, body: true, meta: true });
        break;
      case 'approval_required': {
        var st = this.findStep(msg, d.callId);
        if (st) {
          st.status = 'awaiting_approval';
          st.approval = {
            approvalId: d.approvalId || '',
            runId: ev.runId || this.state.activeRunId,
            toolName: d.toolName || d.name || st.name || '',
            arguments: d.arguments || st.arguments || {},
            workspace: d.workspace || '',
            uiConfirmNonce: d.uiConfirmNonce || '',
            summary: d.summary || d.name || '',
            reason: d.reason || '',
            risk: d.risk || st.risk || 'write',
            state: 'pending',
            submitting: false,
          };
        }
        if (this.state.yoloMode && !this.isYoloBlocked() && st && st.approval && st.approval.approvalId && st.approval.runId) {
          this.updateMessageNode(msgIdx, { steps: true, body: true });
          this.submitApproval(
            st.approval.runId,
            st.approval.approvalId,
            true,
            tr('petChatYoloAutoApprovedReason', 'Auto-approved by YOLO mode'),
            st.approval.uiConfirmNonce
          );
        } else {
          this.updateMessageNode(msgIdx, { steps: true, approvals: true, body: true });
        }
        break;
      }
      case 'approval_resolved': {
        var st2 = this.findStep(msg, d.callId);
        if (st2 && st2.approval) {
          st2.approval.submitting = false;
          st2.approval.state = d.approved ? 'approved' : (d.timedOut ? 'timed_out' : 'rejected');
          st2.approval.decisionReason = d.reason || '';
          st2.status = d.approved ? 'running' : 'rejected';
        }
        this.updateMessageNode(msgIdx, { steps: true, approvals: true, body: true });
        break;
      }
      case 'tool_call_result': {
        var st3 = this.findStep(msg, d.callId);
        if (st3) {
          st3.result = d.result || null;
          st3.durationMs = typeof d.durationMs === 'number' ? d.durationMs : null;
          if (d.rejected) st3.status = 'rejected';
          else st3.status = d.ok ? 'ok' : 'error';
          if (d.ok && (st3.name === 'ui_navigate' || st3.name === 'ui_modal')) {
            this.state.uiChangedHint = tr('petChatUISwitchedBanner', 'Underlying page or modal changed. Double-click the pet or click View Page.');
            this.updateUIBanner();
          }
          if (d.ok) {
            this.manager.refreshBackgroundUIForTool(st3.name, st3.domain, st3.risk);
          }
        }
        this.updateMessageNode(msgIdx, { steps: true, body: true, meta: true });
        break;
      }
      case 'domains_updated':
        if (Array.isArray(d.activeDomains)) {
          this.state.activeDomains = d.activeDomains.slice();
          this.updateHeaderUI();
        }
        break;
      case 'error':
        msg.error = d.message || 'Error';
        msg.status = 'error';
        this.updateMessageNode(msgIdx, { body: true });
        break;
      case 'run_done':
        if (typeof d.durationMs === 'number') msg.durationMs = d.durationMs;
        if (Array.isArray(d.activeDomains)) this.state.activeDomains = d.activeDomains.slice();
        msg.status = d.status === 'error' ? 'error' : 'complete';
        if (d.error && !msg.error && d.status !== 'completed') msg.error = d.error;
        if (msg.status === 'error' && !msg.content && msgIdx > 0) {
          var userMsg = this.state.messages[msgIdx - 1];
          if (userMsg && userMsg.role === 'user' && Array.isArray(userMsg.attachments) && userMsg.attachments.length && isLikelyVisionError(msg.error)) {
            notifyToast(tr('petChatVisionUnsupportedError', 'Current model may not support image input. Your draft has been kept.'), 'warning');
            this.restoreDraft(userMsg.content || '', userMsg.attachments.filter(function (a) { return !!a.dataUrl; }));
          }
        }
        this.state.running = false;
        this.state.activeRunId = '';
        this.state.abortCtrl = null;
        this.updateMessageNode(msgIdx, { thinking: true, body: true, meta: true });
        this.updateHeaderUI();
        this.refreshSessions(false);
        break;
    }
  };

  PetChatWindow.prototype.consumeSSEFrame = function (frame, msgIdx, expectedRunSeq) {
    if (typeof expectedRunSeq === 'number' && expectedRunSeq !== this.state.runSeq) return;
    if (!frame || !frame.trim()) return;
    var lines = frame.split(/\r?\n/);
    var dataLines = [];
    for (var i = 0; i < lines.length; i++) {
      var line = lines[i].trim();
      if (!line || line.charAt(0) === ':') continue;
      if (line.indexOf('data:') === 0) dataLines.push(line.slice(5).trim());
    }
    if (!dataLines.length) return;
    try {
      this.handleSSEEvent(JSON.parse(dataLines.join('\n')), msgIdx, expectedRunSeq);
    } catch (_) {}
  };

  PetChatWindow.prototype.sendMessage = function (text, opts) {
    var win = this;
    if (this.state.running) return;
    opts = (opts && typeof opts === 'object') ? opts : {};
    text = String(text || '').trim();
    var sentImages = Array.isArray(opts.sentImages) ? opts.sentImages.slice() : this.state.pendingImages.slice();
    if (!text && !sentImages.length) return;
    var resolved = this.resolveCurrentModel();
    if (!resolved.model) {
      this.updateNoModelBar();
      notifyToast(tr('petChatNoModelHint', 'No available text model configured.'), 'warning');
      return;
    }

    var containsSecret = hasSensitiveSecrets(text);
    var allowPlaintextSecrets = false;
    if (containsSecret) {
      if (opts.secretChoiceMade) {
        allowPlaintextSecrets = !!opts.allowPlaintextSecrets;
      } else if (this.state.plaintextSecretsConfirmed) {
        allowPlaintextSecrets = true;
      } else {
        var snappedImages = sentImages.slice();
        this.manager.openSecretConfirmOverlay(this, resolved.model, function (choice) {
          if (choice === 'allow') {
            win.state.plaintextSecretsConfirmed = true;
            win.sendMessage(text, { secretChoiceMade: true, allowPlaintextSecrets: true, sentImages: snappedImages });
          } else if (choice === 'redacted') {
            win.sendMessage(text, { secretChoiceMade: true, allowPlaintextSecrets: false, sentImages: snappedImages });
          }
        });
        return;
      }
    }

    var displayText = containsSecret ? redactTextForDisplay(text) : text;
    var wireText = (containsSecret && !allowPlaintextSecrets) ? displayText : text;
    var input = this.ref('input');
    if (input) {
      input.value = '';
      this.autoResizeInput();
    }
    if (!this.state.sessionTitle) this.state.sessionTitle = displayText ? displayText.slice(0, 32) : '[Image]';

    var myRunSeq = ++this.state.runSeq;
    this.state.loadSeq++;
    var now = Date.now();
    this.state.messages.push({
      role: 'user',
      content: displayText,
      attachments: sentImages.map(function (img) {
        return { id: img.id, dataUrl: img.dataUrl, mimeType: img.mimeType, sizeBytes: img.sizeBytes, name: img.name };
      }),
      createdAt: now,
    });
    var msgIdx = this.state.messages.length;
    this.state.messages.push({
      role: 'assistant',
      content: '',
      thinking: '',
      steps: [],
      status: 'loading',
      startedAt: now,
      model: resolved.model,
      durationMs: null,
      error: '',
    });

    var payload = {
      sessionId: this.state.sessionId || '',
      petInstanceId: this.petInstanceId,
      model: resolved.model,
      message: wireText,
    };
    if (allowPlaintextSecrets) payload.allowPlaintextSecrets = true;
    if (this.state.harnessEnabled && this.state.advancedMode && this.isAdvancedAvailable() && !this.isAnalysisSession()) {
      payload.advancedMode = true;
    }
    if (sentImages.length) {
      payload.images = sentImages.map(function (img) {
        return { dataUrl: img.dataUrl, name: img.name };
      });
    }

    this.state.running = true;
    this.state.activeRunId = '';
    var myAbortCtrl = typeof AbortController === 'function' ? new AbortController() : null;
    this.state.abortCtrl = myAbortCtrl;
    this.updateHeaderUI();
    this.flushRenderNow(true);

    fetch('/api/assistant/runs', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', Accept: 'text/event-stream' },
      body: JSON.stringify(payload),
      signal: myAbortCtrl ? myAbortCtrl.signal : undefined,
    }).then(function (resp) {
      if (myRunSeq !== win.state.runSeq) return;
      if (!resp.ok || !resp.body) {
        return resp.text().then(function (raw) {
          var errText = raw || ('HTTP ' + resp.status);
          try {
            var parsed = JSON.parse(raw);
            if (parsed && parsed.error) {
              errText = typeof parsed.error === 'string' ? parsed.error : (parsed.error.message || errText);
            }
          } catch (_) {}
          var e = new Error(errText);
          e.status = resp.status;
          throw e;
        });
      }
      win.clearPendingImages();
      var reader = resp.body.getReader();
      var decoder = new TextDecoder();
      var buf = '';
      function pump() {
        return reader.read().then(function (chunk) {
          if (myRunSeq !== win.state.runSeq) return;
          if (chunk.done) {
            buf += decoder.decode();
            var tail = drainSSEFrames(buf, true);
            for (var k = 0; k < tail.frames.length; k++) win.consumeSSEFrame(tail.frames[k], msgIdx, myRunSeq);
            if (myRunSeq !== win.state.runSeq) return;
            win.state.running = false;
            win.state.activeRunId = '';
            win.state.abortCtrl = null;
            var m = win.state.messages[msgIdx];
            if (m && (m.status === 'loading' || m.status === 'streaming')) {
              m.status = m.error ? 'error' : 'complete';
            }
            win.flushRenderNow(false);
            win.updateHeaderUI();
            win.refreshSessions(false);
            return;
          }
          buf += decoder.decode(chunk.value, { stream: true });
          var drained = drainSSEFrames(buf, false);
          buf = drained.rest;
          for (var i = 0; i < drained.frames.length; i++) win.consumeSSEFrame(drained.frames[i], msgIdx, myRunSeq);
          return pump();
        });
      }
      return pump();
    }).catch(function (err) {
      if (myRunSeq !== win.state.runSeq) return;
      var m = win.state.messages[msgIdx];
      if (err && err.name === 'AbortError') {
        if (m) m.status = 'complete';
      } else {
        var msg = (err && err.message) ? err.message : String(err);
        if (sentImages.length && ((err && (err.status === 400 || err.status === 415 || err.status === 422)) || isLikelyVisionError(msg))) {
          msg = tr('petChatVisionUnsupportedError', 'Current model may not support image input. Your draft has been kept.') + ' (' + msg + ')';
        }
        if (m) {
          m.status = 'error';
          m.error = msg;
        }
        win.restoreDraft(wireText, sentImages);
      }
      win.state.running = false;
      win.state.activeRunId = '';
      win.state.abortCtrl = null;
      win.flushRenderNow(false);
      win.updateHeaderUI();
    });
  };

  PetChatWindow.prototype.stopRun = function () {
    this.cancelScheduledRender();
    this.state.runSeq++;
    var rid = this.state.activeRunId;
    if (rid) {
      defaultPost('/assistant/runs/' + encodeURIComponent(rid) + '/cancel', {}).catch(function () {});
    }
    if (this.state.abortCtrl) {
      try { this.state.abortCtrl.abort(); } catch (_) {}
      this.state.abortCtrl = null;
    }
    if (this.state.messages.length) {
      var lastIdx = this.state.messages.length - 1;
      var last = this.state.messages[lastIdx];
      if (last && last.role === 'assistant' && (last.status === 'loading' || last.status === 'streaming')) {
        last.status = 'complete';
        this.updateMessageNode(lastIdx, { thinking: true, body: true, meta: true });
      }
    }
    this.state.running = false;
    this.state.activeRunId = '';
    this.updateHeaderUI();
  };

  PetChatWindow.prototype.submitApproval = function (runId, approvalId, approved, reason, nonce) {
    var win = this;
    var hitMsgIdx = -1;
    var matchedApprovals = [];
    var foundAny = false;
    var resolvedNonce = String(nonce || '').trim();
    for (var i = this.state.messages.length - 1; i >= 0; i--) {
      var steps = this.state.messages[i].steps || [];
      for (var j = 0; j < steps.length; j++) {
        var ap = steps[j] && steps[j].approval;
        if (ap && ap.approvalId === approvalId) {
          foundAny = true;
          if (ap.state !== 'pending' || ap.submitting) continue;
          ap.submitting = true;
          matchedApprovals.push(ap);
          if (!resolvedNonce && ap.uiConfirmNonce) resolvedNonce = String(ap.uiConfirmNonce).trim();
          hitMsgIdx = i;
        }
      }
    }
    if (foundAny && !matchedApprovals.length) return Promise.resolve(null);
    if (hitMsgIdx >= 0) this.updateMessageNode(hitMsgIdx, { approvals: true });
    else this.flushRenderNow(false);

    var unlockPending = function () {
      var changed = false;
      for (var k = 0; k < matchedApprovals.length; k++) {
        if (matchedApprovals[k].state === 'pending' && matchedApprovals[k].submitting) {
          matchedApprovals[k].submitting = false;
          changed = true;
        }
      }
      if (changed) {
        if (hitMsgIdx >= 0) win.updateMessageNode(hitMsgIdx, { approvals: true });
        else win.flushRenderNow(false);
      }
    };
    var body = {
      approved: !!approved,
      reason: String(reason || '').trim(),
    };
    if (resolvedNonce) body.nonce = resolvedNonce;
    return defaultPost('/assistant/runs/' + encodeURIComponent(runId) + '/approvals/' + encodeURIComponent(approvalId), body).then(function (res) {
      if (res && res.error) {
        unlockPending();
        var errMsg = typeof res.error === 'string' ? res.error : (res.error.message || 'Approval failed');
        notifyToast(errMsg, 'error');
      }
      return res;
    }).catch(function (err) {
      unlockPending();
      notifyToast((err && err.message) || String(err), 'error');
      return null;
    });
  };

  PetChatWindow.prototype.refreshSessions = function (autoLoadLatest) {
    var win = this;
    var path = '/assistant/sessions?petInstanceId=' + encodeURIComponent(this.petInstanceId);
    return defaultGet(path).then(function (data) {
      var list = (data && Array.isArray(data.sessions)) ? data.sessions : [];
      win.state.sessions = list;
      win.renderSessionList();
      if (autoLoadLatest && !win.state.sessionId && !win.state.messages.length && list.length > 0) {
        return win.loadSession(list[0].id);
      }
      return list;
    }).catch(function () { return []; });
  };

  PetChatWindow.prototype.loadSession = function (id) {
    if (!id) return Promise.resolve(null);
    var win = this;
    this.manager.closeConfirmOverlaysFor(this);
    this.state.yoloMode = false;
    this.state.plaintextSecretsConfirmed = false;
    this.cancelScheduledRender();
    this.stopRun();
    var myLoadSeq = ++this.state.loadSeq;
    return defaultGet('/assistant/sessions/' + encodeURIComponent(id)).then(function (detail) {
      if (myLoadSeq !== win.state.loadSeq) return null;
      if (!detail || detail.error) return null;
      win.state.sessionId = detail.id || id;
      win.state.activeDomains = Array.isArray(detail.activeDomains) ? detail.activeDomains.slice() : [];
      win.state.messages = hydrateMessages(detail.messages);
      win.state.attachedContext = detail.attachedContext || null;
      var firstUser = win.state.messages.find(function (m) { return m.role === 'user' && (m.content || (m.attachments && m.attachments.length)); });
      win.state.sessionTitle = detail.title || (firstUser ? (firstUser.content ? firstUser.content.slice(0, 32) : '[Image]') : (detail.model || id));
      win.state.uiChangedHint = '';
      win.renderSessionList();
      win.renderMessages(true);
      win.updateHeaderUI();
      win.updateUIBanner();
      win.updateAttachedContextBanner();
      win.updateInputPlaceholder();
      return detail;
    }).catch(function () { return null; });
  };

  PetChatWindow.prototype.startNewSession = function () {
    this.manager.closeConfirmOverlaysFor(this);
    this.state.yoloMode = false;
    this.state.plaintextSecretsConfirmed = false;
    this.cancelScheduledRender();
    this.stopRun();
    this.state.loadSeq++;
    this.state.sessionId = '';
    this.state.sessionTitle = '';
    this.state.activeDomains = [];
    this.state.messages = [];
    this.state.attachedContext = null;
    this.clearPendingImages();
    this.state.uiChangedHint = '';
    this.renderSessionList();
    this.renderMessages(true);
    this.updateHeaderUI();
    this.updateUIBanner();
    this.updateAttachedContextBanner();
    this.updateInputPlaceholder();
    var input = this.ref('input');
    if (input && typeof input.focus === 'function') input.focus();
  };

  PetChatWindow.prototype.deleteSession = function (id) {
    if (!id) return Promise.resolve(false);
    var win = this;
    return defaultDelete('/assistant/sessions/' + encodeURIComponent(id)).then(function () {
      win.state.sessions = win.state.sessions.filter(function (s) { return s.id !== id; });
      if (win.state.sessionId === id) win.startNewSession();
      else win.renderSessionList();
      return true;
    }).catch(function () { return false; });
  };

  PetChatWindow.prototype.saveSessionLog = function (id) {
    if (!id || this.state.savingLogIds[id]) return Promise.resolve(null);
    var win = this;
    this.state.savingLogIds[id] = true;
    this.renderSessionList();
    return defaultPost('/assistant/sessions/' + encodeURIComponent(id) + '/log/save', {}).then(function (res) {
      if (!res || res.error) {
        notifyToast((res && res.error) || 'Failed to save session log', 'error');
        return null;
      }
      var msg = res.partial
        ? tr('petChatLogSavedPartial', 'Session log saved to {0} (reconstructed from persisted messages)', [res.relativePath || res.fileName || ''])
        : tr('petChatLogSaved', 'Session log saved to {0}', [res.relativePath || res.fileName || '']);
      notifyToast(msg, 'success');
      return res;
    }).catch(function (err) {
      notifyToast((err && err.message) || String(err), 'error');
      return null;
    }).then(function (val) {
      delete win.state.savingLogIds[id];
      win.renderSessionList();
      return val;
    });
  };

  PetChatWindow.prototype.analyzeSession = function (id) {
    if (!id || this.state.analyzingLogIds[id]) return Promise.resolve(null);
    var win = this;
    this.state.analyzingLogIds[id] = true;
    this.renderSessionList();
    var myLoadSeq = this.state.loadSeq;
    var cur = this.resolveCurrentModel().model || '';
    return defaultPost('/assistant/sessions/' + encodeURIComponent(id) + '/analyze', {
      model: cur,
      petInstanceId: this.petInstanceId,
    }).then(function (detail) {
      if (!detail || detail.error || !detail.id) {
        notifyToast((detail && detail.error) || 'Failed to create analysis session', 'error');
        return null;
      }
      if (myLoadSeq !== win.state.loadSeq) {
        win.refreshSessions(false);
        return null;
      }
      win.manager.closeConfirmOverlaysFor(win);
      win.state.yoloMode = false;
      win.state.plaintextSecretsConfirmed = false;
      win.cancelScheduledRender();
      win.stopRun();
      win.state.loadSeq++;
      win.state.sessionId = detail.id;
      win.state.sessionTitle = detail.title || detail.firstMessage || detail.id;
      win.state.messages = [];
      win.state.activeDomains = [];
      win.state.attachedContext = detail.attachedContext || null;
      win.clearPendingImages();
      win.state.uiChangedHint = '';
      win.updateHeaderUI();
      win.updateUIBanner();
      win.updateAttachedContextBanner();
      win.updateInputPlaceholder();
      win.renderMessages(true);
      win.refreshSessions(false);
      var input = win.ref('input');
      if (input && typeof input.focus === 'function') input.focus();
      return detail;
    }).catch(function (err) {
      notifyToast((err && err.message) || String(err), 'error');
      return null;
    }).then(function (val) {
      delete win.state.analyzingLogIds[id];
      win.renderSessionList();
      return val;
    });
  };

  PetChatWindow.prototype.openLogPreviewOverlay = function (sourceSessionId) {
    return this.manager.openLogPreviewOverlay(this, sourceSessionId);
  };

  PetChatWindow.prototype.openCapabilitiesOverlay = function () {
    return this.manager.openCapabilitiesOverlay(this);
  };

  PetChatWindow.prototype.refreshModelsAndCapabilities = function () {
    var win = this;
    var capPath = '/assistant/capabilities?petInstanceId=' + encodeURIComponent(this.petInstanceId);
    return Promise.all([
      defaultGet('/models').catch(function () { return { models: [] }; }),
      defaultGet('/quickslots').catch(function () { return { quickslots: [] }; }),
      defaultGet(capPath).catch(function () { return null; }),
    ]).then(function (res) {
      win.manager.models = (res[0] && Array.isArray(res[0].models)) ? res[0].models : [];
      win.manager.quickslots = (res[1] && Array.isArray(res[1].quickslots)) ? res[1].quickslots : [];
      if (res[2] && !res[2].error) win.state.capabilities = res[2];
      win.updateHeaderUI();
      win.updateNoModelBar();
      win.updateVisionHintBar();
      if (!win.state.messages.length) win.renderMessages(true);
    });
  };

  PetChatWindow.prototype.openModelSelector = function () {
    var win = this;
    if (!root || typeof root.openPetModelPicker !== 'function') {
      notifyToast('model picker unavailable', 'error');
      return;
    }
    var current = this.state.configuredModel || '';
    var needsReload = !this.manager.models || this.manager.models.length === 0;
    var pickerHandle = null;
    var reloadIntoPicker = function () {
      var applyLoaded = function () {
        if (pickerHandle && typeof pickerHandle.update === 'function') {
          pickerHandle.update({
            models: win.manager.models,
            quickslots: win.manager.quickslots,
            loading: false,
          });
        }
      };
      win.refreshModelsAndCapabilities().then(applyLoaded, applyLoaded);
    };
    pickerHandle = root.openPetModelPicker({
      currentModel: current,
      models: this.manager.models,
      quickslots: this.manager.quickslots,
      loading: needsReload,
      onRetry: reloadIntoPicker,
      onSelect: function (selectedModel) {
        var nextModel = selectedModel || '';
        // 严格单窗语义：仅更新当前 Pet 实例的模型，绝不覆盖其他 Pet 实例
        defaultPatch('/pet/instances/' + encodeURIComponent(win.petInstanceId), { model: nextModel }).then(function (res) {
          if (nextModel !== win.state.configuredModel) {
            win.state.plaintextSecretsConfirmed = false;
          }
          win.state.configuredModel = nextModel;
          var snap = (res && res.state) ? res.state : res;
          if (snap && !snap.error && snap.config && typeof root.__petApplySnapshot === 'function') {
            root.__petApplySnapshot(snap);
          }
          win.updateHeaderUI();
          win.updateNoModelBar();
          win.updateVisionHintBar();
          notifyToast(tr('petModelSaved', 'Pet model updated'), 'success');
        }).catch(function (err) {
          notifyToast((err && err.message) || String(err), 'error');
        });
      },
    });
    if (needsReload) reloadIntoPicker();
  };

  PetChatWindow.prototype.getDialogRect = function () {
    var dlg = this.ref('dialog') || this.rootEl;
    if (!dlg || typeof dlg.getBoundingClientRect !== 'function') return null;
    var r = dlg.getBoundingClientRect();
    return {
      left: Math.round(r.left),
      top: Math.round(r.top),
      width: Math.round(r.width),
      height: Math.round(r.height),
    };
  };

  PetChatWindow.prototype.destroy = function () {
    this.state.open = false;
    this.cancelScheduledRender();
    this._clearInteraction();
    if (this.state.running) {
      this.stopRun();
    }
    this.state.pendingImages = [];
    this.state.previewSeq++;
    this.manager.closeOverlaysOwnedBy(this);
    if (this.rootEl && this.rootEl.parentNode) {
      this.rootEl.parentNode.removeChild(this.rootEl);
    }
    this.rootEl = null;
    this.refs = {};
  };

  // ===================== 全局协调层 PetChatManager =====================

  var manager = {
    windowsRoot: null,
    windows: new Map(), // petInstanceId -> PetChatWindow
    focusOrder: [],     // bottom -> top
    defaultWindow: null,
    models: [],
    quickslots: [],
    uiRefreshTimer: null,
    uiRefreshInFlight: false,
    pendingUIRefreshScopes: {},
    advConfirmOverlay: null,
    yoloConfirmOverlay: null,
    secretConfirmOverlay: null,
    capsOverlay: null,
    capsSeq: 0,
    logOverlay: null,
    lightbox: null,
    lightboxState: { scale: 1, tx: 0, ty: 0, dragging: false, startX: 0, startY: 0, baseTx: 0, baseTy: 0 },
    listeners: { open: [], close: [], focus: [] },

    ensureWindowsRoot: function () {
      if (typeof document === 'undefined') return null;
      if (this.windowsRoot && this.windowsRoot.parentNode) return this.windowsRoot;
      var existing = document.getElementById('pet-chat-windows-root');
      if (existing) {
        this.windowsRoot = existing;
        return existing;
      }
      var el = document.createElement('div');
      el.id = 'pet-chat-windows-root';
      el.className = 'pet-chat-windows-root';
      document.body.appendChild(el);
      this.windowsRoot = el;
      return el;
    },

    getOrCreateDefaultWindow: function () {
      if (!this.defaultWindow) {
        this.defaultWindow = new PetChatWindow(DEFAULT_PET_ID, this);
      }
      return this.defaultWindow;
    },

    getActiveWindow: function () {
      if (this.focusOrder.length > 0) {
        var topId = this.focusOrder[this.focusOrder.length - 1];
        if (this.windows.has(topId)) return this.windows.get(topId);
      }
      return this.getOrCreateDefaultWindow();
    },

    getWindow: function (petInstanceId) {
      var id = normalizePetId(petInstanceId);
      return this.windows.get(id) || null;
    },

    getOpenPetIds: function () {
      return this.focusOrder.filter(function (id) { return manager.windows.has(id); });
    },

    normalizeWindowZIndexes: function () {
      var clean = [];
      for (var i = 0; i < this.focusOrder.length; i++) {
        var id = this.focusOrder[i];
        if (this.windows.has(id) && clean.indexOf(id) < 0) clean.push(id);
      }
      this.focusOrder = clean;
      for (var j = 0; j < clean.length; j++) {
        var win = this.windows.get(clean[j]);
        var z = Math.min(WIN_Z_MAX, WIN_Z_BASE + j);
        if (win.rootEl) {
          if (win.rootEl.style) win.rootEl.style.zIndex = String(z);
          if (win.rootEl.classList) win.rootEl.classList.toggle('is-focused', j === clean.length - 1);
        }
      }
    },

    focusPet: function (petInstanceId) {
      var id = normalizePetId(petInstanceId);
      if (!this.windows.has(id)) return false;
      this.focusOrder = this.focusOrder.filter(function (x) { return x !== id; });
      this.focusOrder.push(id);
      this.normalizeWindowZIndexes();
      this.emitLifecycle('focus', { petInstanceId: id, openCount: this.windows.size });
      return true;
    },

    openForPet: function (petInstanceId) {
      var id = normalizePetId(petInstanceId);
      var existing = this.windows.get(id);
      if (existing) {
        if (existing.state.minimized) existing.toggleMinimize(false);
        this.focusPet(id);
        return true;
      }
      var win = (id === DEFAULT_PET_ID && this.defaultWindow) ? this.defaultWindow : new PetChatWindow(id, this);
      var el = win.ensureDOM();
      if (!el) return false;
      win.syncInstanceMeta();
      win.state.open = true;
      win.state.minimized = false;
      if (el.classList) el.classList.remove('is-minimized');
      this.windows.set(id, win);
      this.focusOrder.push(id);
      this.normalizeWindowZIndexes();

      win.updateHeaderUI();
      win.updateUIBanner();
      win.updateAttachedContextBanner();
      win.updateInputPlaceholder();
      win.renderMessages(true);
      win.refreshModelsAndCapabilities();
      win.refreshSessions(true);

      var input = win.ref('input');
      if (input) setTimeout(function () { try { input.focus(); } catch (_) {} }, 30);

      this.emitLifecycle('open', { petInstanceId: id, openCount: this.windows.size, overlay: el });
      return true;
    },

    closeForPet: function (petInstanceId) {
      var id = petInstanceId != null && String(petInstanceId).trim()
        ? normalizePetId(petInstanceId)
        : (this.focusOrder.length ? this.focusOrder[this.focusOrder.length - 1] : DEFAULT_PET_ID);
      var win = this.windows.get(id);
      if (!win) return false;
      this.windows.delete(id);
      this.focusOrder = this.focusOrder.filter(function (x) { return x !== id; });
      win.destroy();
      this.normalizeWindowZIndexes();
      // 仅在最后一个窗口关闭时触发全关闭事件通知 pet-overlay.js 解除停靠
      if (this.windows.size === 0) {
        this.emitLifecycle('close', { petInstanceId: id, openCount: 0 });
      }
      return true;
    },

    toggleForPet: function (petInstanceId) {
      var id = petInstanceId != null && String(petInstanceId).trim()
        ? normalizePetId(petInstanceId)
        : (this.focusOrder.length ? this.focusOrder[this.focusOrder.length - 1] : DEFAULT_PET_ID);
      if (this.windows.has(id)) {
        this.closeForPet(id);
        return false;
      }
      this.openForPet(id);
      return true;
    },

    emitLifecycle: function (name, payload) {
      (this.listeners[name] || []).forEach(function (fn) {
        try { fn(payload); } catch (_) {}
      });
    },

    onPetConfigUpdate: function (cfg) {
      if (!cfg || typeof cfg !== 'object') return;
      if (this.defaultWindow && !this.windows.has(DEFAULT_PET_ID)) {
        this.defaultWindow.syncInstanceMeta(cfg);
      }
      this.windows.forEach(function (win) {
        win.syncInstanceMeta(cfg);
      });
    },

    // ---- 共享模态弹层（归属 Manager，单一实例） ----

    closeAdvConfirmOverlay: function () {
      if (this.advConfirmOverlay && this.advConfirmOverlay.el && this.advConfirmOverlay.el.parentNode) {
        this.advConfirmOverlay.el.parentNode.removeChild(this.advConfirmOverlay.el);
      }
      this.advConfirmOverlay = null;
    },

    openAdvConfirmOverlay: function (ownerWin) {
      var win = ownerWin || this.getActiveWindow();
      if (typeof document === 'undefined' || !win) return false;
      this.closeAdvConfirmOverlay();
      var caps = win.state.capabilities || {};
      var ws = caps.advancedWorkspaceLabel || 'workspace';
      var sh = caps.advancedModeShell || 'powershell';
      var ov = document.createElement('div');
      ov.id = 'pet-chat-adv-confirm-overlay';
      ov.className = 'pet-chat-adv-confirm-overlay';
      ov.setAttribute('role', 'dialog');
      ov.setAttribute('aria-modal', 'true');
      ov.setAttribute('aria-label', tr('petChatAdvConfirmTitle', 'Enable Advanced Mode?'));
      ov.innerHTML =
        '<div class="pet-chat-adv-confirm-card">' +
          '<div class="pet-chat-adv-confirm-head">' +
            '<strong>' + esc(tr('petChatAdvConfirmTitle', 'Enable Advanced Mode?')) + '</strong>' +
            '<button type="button" class="pet-chat-icon-btn" id="pet-chat-adv-confirm-close" aria-label="Close">×</button>' +
          '</div>' +
          '<div class="pet-chat-adv-confirm-body">' +
            '<p>' + esc(tr('petChatAdvConfirmDesc', 'Advanced Mode grants the assistant access to local workspace files (read/edit/write) and shell commands inside the configured sandbox.')) + '</p>' +
            '<div class="pet-chat-adv-confirm-meta">' +
              '<span><strong>' + esc(tr('petChatAdvWorkspaceLabel', 'Workspace')) + ':</strong> ' + esc(ws) + '</span>' +
              '<span><strong>' + esc(tr('petChatAdvShellLabel', 'Shell')) + ':</strong> ' + esc(sh) + '</span>' +
            '</div>' +
            '<p class="pet-chat-adv-confirm-warn">' + esc(tr('petChatAdvConfirmWarn', 'Write, edit, and non-read-only shell commands still require your explicit approval in tiered policy, and destructive commands always ask for confirmation.')) + '</p>' +
          '</div>' +
          '<div class="pet-chat-adv-confirm-foot">' +
            '<button type="button" class="btn btn-sm" id="pet-chat-adv-confirm-cancel">' + esc(tr('cancel', 'Cancel')) + '</button>' +
            '<button type="button" class="btn btn-sm btn-primary" id="pet-chat-adv-confirm-ok">' + esc(tr('petChatAdvConfirmOk', 'Enable Advanced Mode')) + '</button>' +
          '</div>' +
        '</div>';
      var self = this;
      ov.addEventListener('click', function (e) {
        if (e.target === ov) self.closeAdvConfirmOverlay();
      });
      document.body.appendChild(ov);
      var closeBtn = ov.querySelector('#pet-chat-adv-confirm-close');
      var cancelBtn = ov.querySelector('#pet-chat-adv-confirm-cancel');
      var okBtn = ov.querySelector('#pet-chat-adv-confirm-ok');
      if (closeBtn) closeBtn.addEventListener('click', function () { self.closeAdvConfirmOverlay(); });
      if (cancelBtn) cancelBtn.addEventListener('click', function () { self.closeAdvConfirmOverlay(); });
      if (okBtn) {
        okBtn.addEventListener('click', function () {
          writeSessionStorage(ADV_CONFIRMED_KEY, '1');
          win.state.advancedMode = true;
          self.closeAdvConfirmOverlay();
          win.updateAdvancedModeUI();
        });
      }
      this.advConfirmOverlay = { el: ov, ownerWin: win, close: function () { self.closeAdvConfirmOverlay(); } };
      return true;
    },

    closeYoloConfirmOverlay: function () {
      if (this.yoloConfirmOverlay && this.yoloConfirmOverlay.el && this.yoloConfirmOverlay.el.parentNode) {
        this.yoloConfirmOverlay.el.parentNode.removeChild(this.yoloConfirmOverlay.el);
      }
      this.yoloConfirmOverlay = null;
    },

    openYoloConfirmOverlay: function (ownerWin) {
      var win = ownerWin || this.getActiveWindow();
      if (typeof document === 'undefined' || !win || win.isYoloBlocked()) return false;
      this.closeYoloConfirmOverlay();
      var ov = document.createElement('div');
      ov.id = 'pet-chat-yolo-confirm-overlay';
      ov.className = 'pet-chat-yolo-confirm-overlay';
      ov.setAttribute('role', 'dialog');
      ov.setAttribute('aria-modal', 'true');
      ov.setAttribute('aria-label', tr('petChatYoloConfirmTitle', 'Enable YOLO Mode?'));
      ov.innerHTML =
        '<div class="pet-chat-yolo-confirm-card">' +
          '<div class="pet-chat-yolo-confirm-head">' +
            '<strong>' + esc(tr('petChatYoloConfirmTitle', 'Enable YOLO Mode?')) + '</strong>' +
            '<button type="button" class="pet-chat-icon-btn" id="pet-chat-yolo-confirm-close" aria-label="Close">×</button>' +
          '</div>' +
          '<div class="pet-chat-yolo-confirm-body">' +
            '<p>' + esc(tr('petChatYoloConfirmDesc', 'When YOLO Mode is enabled, every operation that normally requires your approval (including creating, modifying, or deleting providers, combos, settings, and local file or shell actions) will be automatically approved and executed without prompting.')) + '</p>' +
            '<p class="pet-chat-yolo-confirm-warn">' + esc(tr('petChatYoloConfirmWarn', 'Risk warning: Automated changes may modify or delete configurations and local files immediately. Enable only if you accept this risk. You can turn it off at any time.')) + '</p>' +
          '</div>' +
          '<div class="pet-chat-yolo-confirm-actions">' +
            '<button type="button" class="btn btn-sm" id="pet-chat-yolo-confirm-cancel">' + esc(tr('cancel', 'Cancel')) + '</button>' +
            '<button type="button" class="btn btn-sm btn-danger" id="pet-chat-yolo-confirm-ok">' + esc(tr('petChatYoloConfirmOk', 'Accept Risk & Enable YOLO')) + '</button>' +
          '</div>' +
        '</div>';
      var self = this;
      var pressTarget = null;
      var rec = function (e) { pressTarget = e ? e.target : null; };
      ov.addEventListener('pointerdown', rec, true);
      ov.addEventListener('mousedown', rec, true);
      ov.addEventListener('click', function (e) {
        var pressed = pressTarget;
        pressTarget = null;
        if (e && e.target === ov && (pressed === null || pressed === ov)) self.closeYoloConfirmOverlay();
      });
      document.body.appendChild(ov);
      var closeBtn = ov.querySelector('#pet-chat-yolo-confirm-close');
      var cancelBtn = ov.querySelector('#pet-chat-yolo-confirm-cancel');
      var okBtn = ov.querySelector('#pet-chat-yolo-confirm-ok');
      if (closeBtn) closeBtn.addEventListener('click', function () { self.closeYoloConfirmOverlay(); });
      if (cancelBtn) cancelBtn.addEventListener('click', function () { self.closeYoloConfirmOverlay(); });
      if (okBtn) {
        okBtn.addEventListener('click', function () {
          if (win.isYoloBlocked()) {
            self.closeYoloConfirmOverlay();
            win.updateYoloModeUI();
            return;
          }
          writeSessionStorage(YOLO_CONFIRMED_KEY, '1');
          win.state.yoloMode = true;
          self.closeYoloConfirmOverlay();
          win.updateYoloModeUI();
          win.autoApprovePendingApprovals();
        });
      }
      this.yoloConfirmOverlay = { el: ov, ownerWin: win, close: function () { self.closeYoloConfirmOverlay(); } };
      return true;
    },

    closeSecretConfirmOverlay: function () {
      if (this.secretConfirmOverlay && this.secretConfirmOverlay.el && this.secretConfirmOverlay.el.parentNode) {
        this.secretConfirmOverlay.el.parentNode.removeChild(this.secretConfirmOverlay.el);
      }
      this.secretConfirmOverlay = null;
    },

    openSecretConfirmOverlay: function (ownerWin, modelName, onDecision) {
      if (typeof document === 'undefined') return false;
      this.closeSecretConfirmOverlay();
      var self = this;
      var decided = false;
      var finish = function (choice) {
        if (decided) return;
        decided = true;
        self.closeSecretConfirmOverlay();
        if (typeof onDecision === 'function') onDecision(choice);
      };
      var ov = document.createElement('div');
      ov.id = 'pet-chat-secret-confirm-overlay';
      ov.className = 'pet-chat-secret-confirm-overlay';
      ov.setAttribute('role', 'dialog');
      ov.setAttribute('aria-modal', 'true');
      ov.setAttribute('aria-label', tr('petChatSecretConfirmTitle', 'Secret / API Key Detected in Message'));
      ov.innerHTML =
        '<div class="pet-chat-secret-confirm-card">' +
          '<div class="pet-chat-secret-confirm-head">' +
            '<strong>' + esc(tr('petChatSecretConfirmTitle', 'Secret / API Key Detected in Message')) + '</strong>' +
            '<button type="button" class="pet-chat-icon-btn" id="pet-chat-secret-confirm-close" aria-label="Close">×</button>' +
          '</div>' +
          '<div class="pet-chat-secret-confirm-body">' +
            '<p>' + esc(tr('petChatSecretConfirmDesc', 'Your message will still appear redacted (e.g. sk-******) in chat bubbles, saved history, and session logs. Allowing the assistant to read the plaintext secret enables connectivity checks and configuration writes.')) + '</p>' +
            '<div class="pet-chat-secret-confirm-meta">' +
              '<span><strong>' + esc(tr('petChatSecretModelLabel', 'Current Model')) + ':</strong> ' + esc(modelName || '-') + '</span>' +
            '</div>' +
            '<p class="pet-chat-secret-confirm-warn">' + esc(tr('petChatSecretConfirmWarn', 'Risk warning: If executed via a cloud/remote model service, sending plaintext credentials may expose your secret. Proceed only if you understand and accept this risk.')) + '</p>' +
          '</div>' +
          '<div class="pet-chat-secret-confirm-actions">' +
            '<button type="button" class="btn btn-sm" id="pet-chat-secret-confirm-cancel">' + esc(tr('cancel', 'Cancel')) + '</button>' +
            '<button type="button" class="btn btn-sm" id="pet-chat-secret-confirm-redacted">' + esc(tr('petChatSecretSendRedacted', 'Send Redacted Only')) + '</button>' +
            '<button type="button" class="btn btn-sm btn-primary" id="pet-chat-secret-confirm-ok">' + esc(tr('petChatSecretConfirmOk', 'Accept Risk & Allow Secret')) + '</button>' +
          '</div>' +
        '</div>';
      ov.addEventListener('click', function (e) {
        if (e.target === ov) finish('cancel');
      });
      document.body.appendChild(ov);
      var closeBtn = ov.querySelector('#pet-chat-secret-confirm-close');
      var cancelBtn = ov.querySelector('#pet-chat-secret-confirm-cancel');
      var redactedBtn = ov.querySelector('#pet-chat-secret-confirm-redacted');
      var okBtn = ov.querySelector('#pet-chat-secret-confirm-ok');
      if (closeBtn) closeBtn.addEventListener('click', function () { finish('cancel'); });
      if (cancelBtn) cancelBtn.addEventListener('click', function () { finish('cancel'); });
      if (redactedBtn) redactedBtn.addEventListener('click', function () { finish('redacted'); });
      if (okBtn) okBtn.addEventListener('click', function () { finish('allow'); });
      this.secretConfirmOverlay = { el: ov, ownerWin: ownerWin || null, close: function () { finish('cancel'); } };
      return true;
    },

    applyLightboxTransform: function () {
      if (!this.lightbox) return;
      var img = this.lightbox.querySelector('.pet-chat-lightbox-img');
      if (!img) return;
      var s = this.lightboxState;
      img.style.transform = 'translate(' + s.tx + 'px, ' + s.ty + 'px) scale(' + s.scale + ')';
      var zoomLabel = this.lightbox.querySelector('.pet-chat-lightbox-zoom');
      if (zoomLabel) zoomLabel.textContent = Math.round(s.scale * 100) + '%';
    },

    resetLightboxTransform: function () {
      this.lightboxState.scale = 1;
      this.lightboxState.tx = 0;
      this.lightboxState.ty = 0;
      this.lightboxState.dragging = false;
      this.applyLightboxTransform();
    },

    closeLightbox: function () {
      if (this.lightbox) {
        var cleanup = this.lightbox.__cleanup;
        if (this.lightbox.parentNode) this.lightbox.parentNode.removeChild(this.lightbox);
        this.lightbox = null;
        if (typeof cleanup === 'function') cleanup();
      }
      this.resetLightboxTransform();
    },

    openLightbox: function (src, alt) {
      if (typeof document === 'undefined' || !src) return false;
      var self = this;
      this.closeLightbox();
      this.resetLightboxTransform();

      var ov = document.createElement('div');
      ov.className = 'pet-chat-lightbox';
      ov.id = 'pet-chat-lightbox';
      ov.setAttribute('role', 'dialog');
      ov.setAttribute('aria-modal', 'true');
      ov.setAttribute('aria-label', tr('petChatLightboxTitle', 'Image Preview'));
      ov.innerHTML =
        '<div class="pet-chat-lightbox-toolbar">' +
          '<span class="pet-chat-lightbox-alt">' + esc(alt || '') + '</span>' +
          '<span class="pet-chat-lightbox-zoom">100%</span>' +
          '<button type="button" class="pet-chat-icon-btn" id="pet-chat-lightbox-reset" title="' + escAttr(tr('petChatLightboxReset', 'Reset Zoom')) + '">1:1</button>' +
          '<button type="button" class="pet-chat-icon-btn" id="pet-chat-lightbox-close" aria-label="Close">×</button>' +
        '</div>' +
        '<div class="pet-chat-lightbox-stage">' +
          '<img class="pet-chat-lightbox-img" src="' + escAttr(src) + '" alt="' + escAttr(alt || '') + '" draggable="false">' +
        '</div>';

      var img = ov.querySelector('.pet-chat-lightbox-img');
      var stage = ov.querySelector('.pet-chat-lightbox-stage');
      ov.addEventListener('click', function (e) {
        if (e.target === ov || e.target === stage) self.closeLightbox();
      });
      ov.querySelector('#pet-chat-lightbox-close').addEventListener('click', function () { self.closeLightbox(); });
      ov.querySelector('#pet-chat-lightbox-reset').addEventListener('click', function () { self.resetLightboxTransform(); });
      img.addEventListener('dblclick', function () { self.resetLightboxTransform(); });
      stage.addEventListener('wheel', function (e) {
        if (typeof e.preventDefault === 'function') e.preventDefault();
        var factor = e.deltaY < 0 ? 1.15 : 0.87;
        var next = Math.min(6, Math.max(0.5, self.lightboxState.scale * factor));
        self.lightboxState.scale = next;
        if (next === 1) {
          self.lightboxState.tx = 0;
          self.lightboxState.ty = 0;
        }
        self.applyLightboxTransform();
      }, { passive: false });
      img.addEventListener('mousedown', function (e) {
        if (e.button !== 0) return;
        e.preventDefault();
        self.lightboxState.dragging = true;
        self.lightboxState.startX = e.clientX;
        self.lightboxState.startY = e.clientY;
        self.lightboxState.baseTx = self.lightboxState.tx;
        self.lightboxState.baseTy = self.lightboxState.ty;
        img.classList.add('is-dragging');
      });
      var onMove = function (e) {
        if (!self.lightbox || !self.lightboxState.dragging) return;
        self.lightboxState.tx = self.lightboxState.baseTx + (e.clientX - self.lightboxState.startX);
        self.lightboxState.ty = self.lightboxState.baseTy + (e.clientY - self.lightboxState.startY);
        self.applyLightboxTransform();
      };
      var onUp = function () {
        if (!self.lightboxState.dragging) return;
        self.lightboxState.dragging = false;
        if (img && img.classList) img.classList.remove('is-dragging');
      };
      document.addEventListener('mousemove', onMove);
      document.addEventListener('mouseup', onUp);
      ov.__cleanup = function () {
        document.removeEventListener('mousemove', onMove);
        document.removeEventListener('mouseup', onUp);
      };
      document.body.appendChild(ov);
      this.lightbox = ov;
      return true;
    },

    closeLogPreviewOverlay: function () {
      var active = this.getActiveWindow();
      if (active) active.state.previewSeq++;
      if (this.logOverlay && this.logOverlay.ownerWin && this.logOverlay.ownerWin !== active) {
        this.logOverlay.ownerWin.state.previewSeq++;
      }
      if (this.logOverlay && this.logOverlay.parentNode) {
        this.logOverlay.parentNode.removeChild(this.logOverlay);
      }
      this.logOverlay = null;
    },

    openLogPreviewOverlay: function (ownerWin, sourceSessionId) {
      var win = ownerWin || this.getActiveWindow();
      if (typeof document === 'undefined' || !win || !sourceSessionId) return Promise.resolve(null);
      var self = this;
      this.closeLogPreviewOverlay();
      var myPreviewSeq = win.state.previewSeq;
      return defaultGet('/assistant/sessions/' + encodeURIComponent(sourceSessionId) + '/log?format=markdown').then(function (res) {
        if (myPreviewSeq !== win.state.previewSeq || !win.state.open) return null;
        if (!res || res.error) {
          notifyToast((res && res.error) || 'Session log unavailable', 'warning');
          return null;
        }
        if (self.logOverlay && self.logOverlay.parentNode) {
          self.logOverlay.parentNode.removeChild(self.logOverlay);
          self.logOverlay = null;
        }
        var md = typeof res.markdown === 'string' ? res.markdown : JSON.stringify(res.sessionLog || {}, null, 2);
        var ov = document.createElement('div');
        ov.className = 'pet-chat-log-overlay';
        ov.id = 'pet-chat-log-overlay';
        ov.ownerWin = win;

        var card = document.createElement('div');
        card.className = 'pet-chat-log-card';
        var head = document.createElement('div');
        head.className = 'pet-chat-log-head';
        var titleSpan = document.createElement('span');
        titleSpan.textContent = tr('petChatLogPreviewTitle', 'Session Execution Log Preview');
        var actions = document.createElement('div');
        actions.className = 'pet-chat-log-actions';
        var copyBtn = document.createElement('button');
        copyBtn.type = 'button';
        copyBtn.className = 'btn btn-sm';
        copyBtn.textContent = tr('petChatCopyCode', 'Copy');
        copyBtn.addEventListener('click', function () { copyTextToClipboard(md, copyBtn); });
        var closeBtn = document.createElement('button');
        closeBtn.type = 'button';
        closeBtn.className = 'pet-chat-icon-btn';
        closeBtn.id = 'pet-chat-log-close';
        closeBtn.textContent = '×';
        closeBtn.addEventListener('click', function () { self.closeLogPreviewOverlay(); });
        actions.appendChild(copyBtn);
        actions.appendChild(closeBtn);
        head.appendChild(titleSpan);
        head.appendChild(actions);

        var pre = document.createElement('pre');
        pre.className = 'pet-chat-log-pre';
        // 严禁将原始日志放入 innerHTML，始终使用 textContent 根除 XSS
        pre.textContent = md;

        card.appendChild(head);
        card.appendChild(pre);
        ov.appendChild(card);
        ov.addEventListener('click', function (e) {
          if (e.target === ov) self.closeLogPreviewOverlay();
        });
        document.body.appendChild(ov);
        self.logOverlay = ov;
        return ov;
      }).catch(function (err) {
        notifyToast((err && err.message) || String(err), 'error');
        return null;
      });
    },

    closeCapabilitiesOverlay: function () {
      this.capsSeq++;
      if (this.capsOverlay && this.capsOverlay.parentNode) {
        this.capsOverlay.parentNode.removeChild(this.capsOverlay);
      }
      this.capsOverlay = null;
    },

    openCapabilitiesOverlay: function (ownerWin) {
      var win = ownerWin || this.getActiveWindow();
      if (typeof document === 'undefined' || !win) return Promise.resolve(null);
      var self = this;
      this.closeCapabilitiesOverlay();
      var myCapsSeq = this.capsSeq;
      return defaultGet('/assistant/capabilities?petInstanceId=' + encodeURIComponent(win.petInstanceId)).then(function (caps) {
        if (myCapsSeq !== self.capsSeq || !win.state.open) return null;
        if (!caps || caps.error) {
          notifyToast(tr('petChatCapsUnavailable', 'Assistant capability catalog unavailable'), 'warning');
          return null;
        }
        win.state.capabilities = caps;
        win.updateHeaderUI();

        var activeSet = {};
        win.state.activeDomains.forEach(function (d) { activeSet[d] = true; });
        var byDom = {};
        (caps.tools || []).forEach(function (t) {
          if (!byDom[t.domain]) byDom[t.domain] = [];
          byDom[t.domain].push(t);
        });
        var sections = (caps.domains || []).map(function (dom) {
          var rows = (byDom[dom.name] || []).map(function (t) {
            return '<div class="pet-chat-caps-row">' +
              '<div class="pet-chat-caps-row-head">' +
                '<code>' + esc(t.name) + '</code>' +
                '<span class="pet-chat-badge pet-chat-risk-' + escAttr(t.risk) + '">' + esc(t.risk) + '</span>' +
                (t.restMethod && t.restPath ? '<span class="pet-chat-caps-rest">' + esc(t.restMethod + ' ' + t.restPath) + '</span>' : '') +
              '</div>' +
              '<div class="pet-chat-caps-desc">' + esc(t.description || '') + '</div>' +
            '</div>';
          }).join('');
          return '<details class="pet-chat-caps-domain"' + (activeSet[dom.name] ? ' open' : '') + '>' +
            '<summary><strong>' + esc(dom.name) + '</strong> (' + dom.toolCount + ')</summary>' +
            rows +
          '</details>';
        }).join('');

        var ov = document.createElement('div');
        ov.id = 'pet-chat-caps-overlay';
        ov.className = 'pet-chat-caps-overlay';
        ov.ownerWin = win;
        ov.innerHTML =
          '<div class="pet-chat-caps-card">' +
            '<div class="pet-chat-caps-head">' +
              '<span>' + esc(win.state.instanceName + ' · ' + tr('petChatCapTitle', 'Assistant Capabilities')) + ' (' + (caps.totalTools || 0) + ')</span>' +
              '<button type="button" class="pet-chat-icon-btn" id="pet-chat-caps-close">×</button>' +
            '</div>' +
            '<div class="pet-chat-caps-meta">' +
              '<span>Strategy: <strong>' + esc(caps.defaultStrategy || 'hybrid') + '</strong></span>' +
              '<span>Policy: <strong>' + esc(caps.defaultPolicy || 'tiered') + '</strong></span>' +
              '<span>Resources: <strong>' + (caps.totalResources || 0) + '</strong></span>' +
              (caps.harnessReadOnly ? '<span class="pet-chat-badge pet-chat-risk-destructive">harness.readOnly</span>' : '') +
            '</div>' +
            '<div class="pet-chat-caps-scroll">' + sections + '</div>' +
          '</div>';
        ov.addEventListener('click', function (e) {
          if (e.target === ov) self.closeCapabilitiesOverlay();
        });
        document.body.appendChild(ov);
        ov.querySelector('#pet-chat-caps-close').addEventListener('click', function () { self.closeCapabilitiesOverlay(); });
        self.capsOverlay = ov;
        return ov;
      });
    },

    closeConfirmOverlaysFor: function (win) {
      if (this.advConfirmOverlay && (!win || this.advConfirmOverlay.ownerWin === win)) this.closeAdvConfirmOverlay();
      if (this.yoloConfirmOverlay && (!win || this.yoloConfirmOverlay.ownerWin === win)) this.closeYoloConfirmOverlay();
      if (this.secretConfirmOverlay && (!win || this.secretConfirmOverlay.ownerWin === win)) this.closeSecretConfirmOverlay();
    },

    closeOverlaysOwnedBy: function (win) {
      this.closeConfirmOverlaysFor(win);
      if (this.logOverlay && this.logOverlay.ownerWin === win) this.closeLogPreviewOverlay();
      if (this.capsOverlay && this.capsOverlay.ownerWin === win) this.closeCapabilitiesOverlay();
    },

    // ---- 全局合流防抖的底层主界面刷新器 ----

    flushBackgroundUIRefresh: function () {
      var self = this;
      if (this.uiRefreshTimer) {
        clearTimeout(this.uiRefreshTimer);
        this.uiRefreshTimer = null;
      }
      if (this.uiRefreshInFlight) return false;
      var scopes = this.pendingUIRefreshScopes || {};
      this.pendingUIRefreshScopes = {};
      if (!Object.keys(scopes).length) return false;

      var refreshed = false;
      if (scopes.quickslots && root && typeof root.renderHeaderQuickSlots === 'function') {
        try { root.renderHeaderQuickSlots(); refreshed = true; } catch (_) {}
      }
      if (scopes.models) {
        this.windows.forEach(function (w) { w.refreshModelsAndCapabilities(); });
        if (!this.windows.size && this.defaultWindow) {
          this.defaultWindow.refreshModelsAndCapabilities();
        }
      }
      var renderPromise = null;
      var wasProviderDetail = false;
      var deletedProvider = !!scopes.providerDeleted;
      var container = (typeof document !== 'undefined' && typeof document.getElementById === 'function') ? document.getElementById('page-content') : null;
      if (container) {
        var activePage = getActiveMainPage();
        if (activePage === 'free-hub') {
          // 保护原位挂载的 Free Hub DOM 与 __jethubActive 状态
        } else if (activePage === 'provider-detail' && scopes.providers && root && typeof root.renderProviders === 'function') {
          wasProviderDetail = true;
          try { renderPromise = root.renderProviders(container); refreshed = true; } catch (_) {}
        } else if (activePage === 'endpoint' && scopes.endpoint && root && typeof root.renderEndpoint === 'function') {
          try { renderPromise = root.renderEndpoint(container); refreshed = true; } catch (_) {}
        } else if (activePage === 'providers' && scopes.providers && root && typeof root.renderProviders === 'function') {
          try { renderPromise = root.renderProviders(container); refreshed = true; } catch (_) {}
        } else if (activePage === 'combos' && scopes.combos && root && typeof root.renderCombos === 'function') {
          try { renderPromise = root.renderCombos(container); refreshed = true; } catch (_) {}
        } else if (activePage === 'monitor' && scopes.monitor && root && typeof root.renderUsage === 'function') {
          try {
            if (typeof root.stopUsageRefresh === 'function') root.stopUsageRefresh();
            if (typeof root.closeConsoleStream === 'function') root.closeConsoleStream();
            renderPromise = root.renderUsage(container);
            refreshed = true;
          } catch (_) {}
        }
      }
      var finishRefresh = function () {
        self.uiRefreshInFlight = false;
        if (wasProviderDetail && deletedProvider && container && root && typeof root.backToProviderList === 'function') {
          var stillDetail = typeof container.querySelector === 'function' ? !!container.querySelector('.provider-detail') : false;
          if (!stillDetail) {
            try { root.backToProviderList(); } catch (_) {}
          }
        }
        if (Object.keys(self.pendingUIRefreshScopes || {}).length) {
          self.flushBackgroundUIRefresh();
        }
      };
      if (renderPromise && typeof renderPromise.then === 'function') {
        this.uiRefreshInFlight = true;
        renderPromise.then(finishRefresh, finishRefresh);
      } else {
        finishRefresh();
      }
      return refreshed;
    },

    refreshBackgroundUIForTool: function (toolName, domain, risk) {
      var list = resolveUIRefreshScopes(toolName, domain, risk);
      if (!list || !list.length) return false;
      for (var i = 0; i < list.length; i++) {
        this.pendingUIRefreshScopes[list[i]] = true;
      }
      if (String(toolName || '').trim() === 'provider_delete') {
        this.pendingUIRefreshScopes.providerDeleted = true;
      }
      if (this.uiRefreshInFlight) return true;
      if (this.uiRefreshTimer) clearTimeout(this.uiRefreshTimer);
      var self = this;
      this.uiRefreshTimer = setTimeout(function () {
        self.uiRefreshTimer = null;
        self.flushBackgroundUIRefresh();
      }, 120);
      return true;
    },

    // ---- 全局唯一捕获期 Escape 路由器 ----

    handleGlobalEscape: function (e) {
      var hasOpenWin = manager.windows.size > 0;
      var hasAnyOverlay = !!(manager.secretConfirmOverlay || manager.yoloConfirmOverlay || manager.advConfirmOverlay || manager.lightbox || manager.logOverlay || manager.capsOverlay);
      if (!e || e.key !== 'Escape' || (!hasOpenWin && !hasAnyOverlay)) return false;
      if (typeof document !== 'undefined' && document.querySelector) {
        if (document.querySelector('.pet-model-picker-overlay')) return false;
        if (document.querySelector('.pet-context-menu')) return false;
      }
      var stop = function () {
        if (typeof e.preventDefault === 'function') e.preventDefault();
        if (typeof e.stopImmediatePropagation === 'function') e.stopImmediatePropagation();
      };
      if (manager.secretConfirmOverlay && typeof manager.secretConfirmOverlay.close === 'function') {
        stop(); manager.secretConfirmOverlay.close(); return true;
      }
      if (manager.yoloConfirmOverlay && typeof manager.yoloConfirmOverlay.close === 'function') {
        stop(); manager.yoloConfirmOverlay.close(); return true;
      }
      if (manager.advConfirmOverlay && typeof manager.advConfirmOverlay.close === 'function') {
        stop(); manager.advConfirmOverlay.close(); return true;
      }
      if (manager.lightbox) {
        stop(); manager.closeLightbox(); return true;
      }
      if (manager.logOverlay) {
        stop(); manager.closeLogPreviewOverlay(); return true;
      }
      if (manager.capsOverlay) {
        stop(); manager.closeCapabilitiesOverlay(); return true;
      }
      if (manager.focusOrder.length > 0) {
        stop();
        var topId = manager.focusOrder[manager.focusOrder.length - 1];
        manager.closeForPet(topId);
        return true;
      }
      return false;
    },
  };

  if (typeof document !== 'undefined' && typeof document.addEventListener === 'function') {
    document.addEventListener('keydown', manager.handleGlobalEscape, true);
  }

  // ===================== 向后兼容门面 =====================

  function activeWin() { return manager.getActiveWindow(); }

  return {
    // 多悬浮窗核心 API
    openForPet: function (id) { return manager.openForPet(id); },
    closeForPet: function (id) { return manager.closeForPet(id); },
    toggleForPet: function (id) { return manager.toggleForPet(id); },
    focusPet: function (id) { return manager.focusPet(id); },
    getOpenPetIds: function () { return manager.getOpenPetIds(); },
    getWindow: function (id) { return manager.getWindow(id); },
    getActiveWindow: function () { return activeWin(); },
    getWindowRect: function (id) {
      var w = id != null ? manager.getWindow(id) : activeWin();
      return w ? w.getDialogRect() : null;
    },

    // 向后兼容旧门面
    openPetChatModal: function (id) { return manager.openForPet(id); },
    closePetChatModal: function (id) { return manager.closeForPet(id); },
    togglePetChatModal: function (id) { return manager.toggleForPet(id); },
    isPetChatModalOpen: function (id) {
      if (id != null && String(id).trim() !== '') return manager.windows.has(normalizePetId(id));
      return manager.windows.size > 0;
    },
    getPetChatDialogRect: function (id) {
      var w = id != null ? manager.getWindow(id) : activeWin();
      return w ? w.getDialogRect() : null;
    },
    onPetConfigUpdate: function (cfg) { return manager.onPetConfigUpdate(cfg); },
    on: function (eventName, fn) {
      if (manager.listeners[eventName] && typeof fn === 'function') {
        manager.listeners[eventName].push(fn);
      }
    },

    // 既有工具与状态方法（委托给当前焦点窗 / 惰性主窗）
    hydrateMessages: hydrateMessages,
    renderSafeMarkdown: renderSafeMarkdown,
    decorateRichContent: decorateRichContent,
    consumeSSEFrame: function (frame, msgIdx, expectedRunSeq) { return activeWin().consumeSSEFrame(frame, msgIdx, expectedRunSeq); },
    sendMessage: function (text, opts) { return activeWin().sendMessage(text, opts); },
    stopRun: function () { return activeWin().stopRun(); },
    refreshSessions: function (auto) { return activeWin().refreshSessions(auto); },
    loadSession: function (id) { return activeWin().loadSession(id); },
    startNewSession: function () { return activeWin().startNewSession(); },
    deleteSession: function (id) { return activeWin().deleteSession(id); },
    saveSessionLog: function (id) { return activeWin().saveSessionLog(id); },
    analyzeSession: function (id) { return activeWin().analyzeSession(id); },
    openLogPreviewOverlay: function (id) { return manager.openLogPreviewOverlay(activeWin(), id); },
    closeLogPreviewOverlay: function () { return manager.closeLogPreviewOverlay(); },
    updateInputPlaceholder: function () { return activeWin().updateInputPlaceholder(); },
    applyOverlayOpacity: function (v, p) { return activeWin().applyOverlayOpacity(v, p); },
    loadOverlayOpacity: loadOverlayOpacity,
    toggleAdvancedMode: function () { return activeWin().toggleAdvancedMode(); },
    openAdvConfirmOverlay: function () { return manager.openAdvConfirmOverlay(activeWin()); },
    closeAdvConfirmOverlay: function () { return manager.closeAdvConfirmOverlay(); },
    updateAdvancedModeUI: function () { return activeWin().updateAdvancedModeUI(); },
    toggleYoloMode: function () { return activeWin().toggleYoloMode(); },
    openYoloConfirmOverlay: function () { return manager.openYoloConfirmOverlay(activeWin()); },
    closeYoloConfirmOverlay: function () { return manager.closeYoloConfirmOverlay(); },
    updateYoloModeUI: function () { return activeWin().updateYoloModeUI(); },
    autoApprovePendingApprovals: function () { return activeWin().autoApprovePendingApprovals(); },
    toggleSimpleMode: function () { return activeWin().toggleSimpleMode(); },
    applySimpleMode: function (on, p) { return activeWin().applySimpleMode(on, p); },
    loadSimpleMode: loadSimpleMode,
    refreshBackgroundUIForTool: function (name, dom, risk) { return manager.refreshBackgroundUIForTool(name, dom, risk); },
    flushBackgroundUIRefresh: function () { return manager.flushBackgroundUIRefresh(); },
    getActiveMainPage: getActiveMainPage,
    redactTextForDisplay: redactTextForDisplay,
    hasSensitiveSecrets: hasSensitiveSecrets,
    openSecretConfirmOverlay: function (model, cb) { return manager.openSecretConfirmOverlay(activeWin(), model, cb); },
    closeSecretConfirmOverlay: function () { return manager.closeSecretConfirmOverlay(); },
    renderApprovalCard: renderApprovalCard,
    submitApproval: function (r, a, ok, reason, nonce) { return activeWin().submitApproval(r, a, ok, reason, nonce); },
    isAllowedImageMime: isAllowedImageMime,
    addPendingImageData: function (item) { return activeWin().addPendingImageData(item); },
    addPendingImageFiles: function (files) { return activeWin().addPendingImageFiles(files); },
    removePendingImage: function (idOrIdx) { return activeWin().removePendingImage(idOrIdx); },
    clearPendingImages: function () { return activeWin().clearPendingImages(); },
    handlePasteEvent: function (e) { return activeWin().handlePasteEvent(e); },
    isModelMissingVision: function (m) { return activeWin().isModelMissingVision(m); },
    openLightbox: function (s, a) { return manager.openLightbox(s, a); },
    closeLightbox: function () { return manager.closeLightbox(); },
    handleGlobalEscape: manager.handleGlobalEscape,
    updateAssistantSlots: function (idx, slots) { return activeWin().updateAssistantSlots(idx, slots); },
    cancelScheduledRender: function () { return activeWin().cancelScheduledRender(); },
    getState: function (id) {
      if (id != null && String(id).trim() !== '') {
        var w = manager.getWindow(id);
        return w ? w.state : null;
      }
      return activeWin().state;
    },
    _manager: manager,
  };
});
