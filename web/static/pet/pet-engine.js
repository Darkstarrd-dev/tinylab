// ===================== TinyLab Desktop Pet Core Engine =====================
// Vanilla JS 3-tier rendering pipeline & pointer interaction engine, ported
// from Orca's desktop pet architecture with zero framework dependencies:
//   - L1: Native image / animated GIF / APNG / WebP / SVG + CSS pet-bob.
//   - L2: .codex-pet manifest spritesheet (192x208, 8x9 standard compatible)
//         -> dynamic CSS @keyframes (`steps(N)` uniform or `step-end` uneven).
//   - L3: Manifestless spritesheet -> offscreen Canvas magenta chroma keying
//         (`keyMagenta`) + transparent gutter frame detection -> ImageBitmap + rAF.
//   - Pointer interaction: pointer capture, 4px drag threshold, ±4px horizontal
//         hysteresis (`running-left` / `running-right`), hover `jumping`,
//         live visibility tracking (visibilitychange/focus/pageshow);
//         ignores prefers-reduced-motion by default.
'use strict';

(function(root) {
  var PET_SIZE_MIN = 60;
  var PET_SIZE_MAX = 360;
  var PET_SIZE_DEFAULT = 180;
  var DEFAULT_BUILTIN_ID = 'builtin-neko-ojousama';
  var DEFAULT_BUILTIN_FILE = 'spritesheet.webp';
  var DEFAULT_BUILTIN_URL = '/api/pet/assets/' + DEFAULT_BUILTIN_ID + '/' + DEFAULT_BUILTIN_FILE;
  var PET_DRAG_THRESHOLD_PX = 4;
  var MAX_FRAME_DURATION_MS = 60000;
  var ALPHA_EMPTY = 16;
  var MIN_FRAME_DIM = 8;
  var BLOB_CACHE_MAX = 16;

  var CODEX_PET_FRAME = { width: 192, height: 208 };
  var CODEX_PET_DEFAULT_ANIMATION = 'idle';
  var CODEX_PET_DEFAULT_FPS = 8;
  var CODEX_PET_DEFAULT_COLUMNS = 8;

  function appStateDurations(frames, frameMs, finalMs) {
    var out = [];
    for (var i = 0; i < frames; i++) {
      out.push(i === frames - 1 ? finalMs : frameMs);
    }
    return out;
  }

  var CODEX_PET_ANIMATIONS = {
    idle:            { row: 0, frames: 6, frameDurationsMs: [1680, 660, 660, 840, 840, 1920] },
    'running-right': { row: 1, frames: 8, frameDurationsMs: appStateDurations(8, 120, 220) },
    'running-left':  { row: 2, frames: 8, frameDurationsMs: appStateDurations(8, 120, 220) },
    waving:          { row: 3, frames: 4, frameDurationsMs: appStateDurations(4, 140, 280) },
    jumping:         { row: 4, frames: 5, frameDurationsMs: appStateDurations(5, 140, 280) },
    failed:          { row: 5, frames: 8, frameDurationsMs: appStateDurations(8, 140, 240) },
    waiting:         { row: 6, frames: 6, frameDurationsMs: appStateDurations(6, 150, 260) },
    running:         { row: 7, frames: 6, frameDurationsMs: appStateDurations(6, 120, 220) },
    review:          { row: 8, frames: 6, frameDurationsMs: appStateDurations(6, 150, 280) }
  };

  function isLegacyCodexSprite(sprite) {
    if (!sprite || !sprite.animations) return false;
    if (
      sprite.fps !== CODEX_PET_DEFAULT_FPS ||
      sprite.frameWidth !== CODEX_PET_FRAME.width ||
      sprite.frameHeight !== CODEX_PET_FRAME.height ||
      sprite.columns !== CODEX_PET_DEFAULT_COLUMNS ||
      sprite.defaultAnimation !== CODEX_PET_DEFAULT_ANIMATION
    ) {
      return false;
    }
    var names = Object.keys(sprite.animations);
    var presetNames = Object.keys(CODEX_PET_ANIMATIONS);
    if (names.length !== presetNames.length) return false;
    for (var i = 0; i < names.length; i++) {
      var name = names[i];
      var anim = sprite.animations[name];
      var preset = CODEX_PET_ANIMATIONS[name];
      if (!preset || !anim) return false;
      if (anim.row !== preset.row || anim.frames !== preset.frames) return false;
      if (anim.frameDurationsMs !== undefined && anim.frameDurationsMs !== null) return false;
    }
    return true;
  }

  function applyCodexSpriteTimingDefaults(sprite) {
    if (!sprite || !isLegacyCodexSprite(sprite)) return sprite;
    var cloned = {};
    for (var k in sprite) {
      if (Object.prototype.hasOwnProperty.call(sprite, k)) cloned[k] = sprite[k];
    }
    cloned.animations = Object.assign({}, CODEX_PET_ANIMATIONS);
    return cloned;
  }

  // Pure priority reducer mirroring internal/pet/types.go::ReduceBaseAnimation:
  // waiting > running > activeAction > failed > review > waving > idle
  function reducePetBaseAnimation(input) {
    if (!input) return 'idle';
    if (input.pendingApprovals > 0) return 'waiting';
    if (input.activeRuns > 0) return 'running';
    var now = typeof input.now === 'number' ? input.now : Date.now();
    if (input.activeAction && (!input.actionUntil || input.actionUntil > now)) {
      return input.activeAction;
    }
    var holdMs = typeof input.errorHoldMs === 'number' ? input.errorHoldMs : 15000;
    if (input.lastErrorAt > 0 && input.lastErrorAt > (input.lastErrorAckAt || 0)) {
      if (holdMs <= 0 || (now - input.lastErrorAt) <= holdMs) {
        return 'failed';
      }
    }
    if (input.lastCompletedAt > 0 && input.lastCompletedAt > (input.lastReviewedAt || 0)) {
      return 'review';
    }
    if ((input.wavingUntil || 0) > now) {
      return 'waving';
    }
    return 'idle';
  }

  // Horizontal drag hysteresis (±4px) so slow diagonal drags accumulate cleanly.
  function nextPetDragAnimation(current, deltaX) {
    if (deltaX >= 4) return { animation: 'running-right', accepted: true };
    if (deltaX <= -4) return { animation: 'running-left', accepted: true };
    return { animation: current, accepted: false };
  }

  // Dynamically enumerates all available animations defined on a pet model or sprite
  // without hardcoding any animation names. Default animation is placed first.
  function listPetAnimations(modelOrSprite) {
    var sp = (modelOrSprite && modelOrSprite.sprite) ? modelOrSprite.sprite : modelOrSprite;
    if (!sp || !sp.animations || typeof sp.animations !== 'object') return [];
    var keys = Object.keys(sp.animations);
    if (keys.length === 0) return [];
    var defaultName = (sp.defaultAnimation && sp.animations[sp.defaultAnimation]) ? sp.defaultAnimation : keys[0];
    var ordered = [];
    if (defaultName && sp.animations[defaultName]) ordered.push(defaultName);
    for (var i = 0; i < keys.length; i++) {
      if (keys[i] !== defaultName) ordered.push(keys[i]);
    }
    var out = [];
    for (var j = 0; j < ordered.length; j++) {
      var name = ordered[j];
      var anim = sp.animations[name];
      if (!anim) continue;
      var sheetKey = anim.sheet || sp.defaultSheet || '';
      var sheetMeta = (sp.sheets && sheetKey && sp.sheets[sheetKey]) ? sp.sheets[sheetKey] : null;
      var effFps = (anim.fps > 0 ? anim.fps : 0) || (sheetMeta && sheetMeta.fps > 0 ? sheetMeta.fps : 0) || (sp.fps > 0 ? sp.fps : CODEX_PET_DEFAULT_FPS);
      out.push({
        name: name,
        label: (anim.label && String(anim.label).trim()) || name,
        sheet: sheetKey,
        row: anim.row || 0,
        col: anim.col || 0,
        frames: Math.max(1, anim.frames || 1),
        fps: effFps,
        frameDurationsMs: Array.isArray(anim.frameDurationsMs) ? anim.frameDurationsMs.slice() : null,
        loop: anim.loop !== false,
        next: anim.next || '',
        tags: Array.isArray(anim.tags) ? anim.tags.slice() : [],
        isDefault: name === defaultName
      });
    }
    return out;
  }

  // Resolves a dynamic scenario or action name against sprite.triggers and sprite.animations.
  function resolveScenarioAnimation(sprite, scenario, fallbackCandidates) {
    var anims = sprite && sprite.animations;
    if (!anims || typeof anims !== 'object') {
      if (scenario) return scenario;
      if (Array.isArray(fallbackCandidates) && fallbackCandidates.length > 0) return fallbackCandidates[0];
      return 'idle';
    }
    var triggers = sprite.triggers;
    if (triggers && scenario && Array.isArray(triggers[scenario])) {
      for (var i = 0; i < triggers[scenario].length; i++) {
        var cand = triggers[scenario][i];
        if (cand && anims[cand]) return cand;
      }
    }
    if (scenario && anims[scenario]) return scenario;
    if (Array.isArray(fallbackCandidates)) {
      for (var j = 0; j < fallbackCandidates.length; j++) {
        var fb = fallbackCandidates[j];
        if (!fb) continue;
        if (triggers && Array.isArray(triggers[fb])) {
          for (var k = 0; k < triggers[fb].length; k++) {
            if (triggers[fb][k] && anims[triggers[fb][k]]) return triggers[fb][k];
          }
        }
        if (anims[fb]) return fb;
      }
    }
    if (sprite.defaultAnimation && anims[sprite.defaultAnimation]) return sprite.defaultAnimation;
    var firstKey = Object.keys(anims)[0];
    return firstKey || scenario || 'idle';
  }

  function resolvePetAnimationName(base, state, sprite) {
    state = state || {};
    if (state.overrideAnimation) {
      return (sprite && sprite.animations)
        ? resolveScenarioAnimation(sprite, state.overrideAnimation, [base || 'idle'])
        : state.overrideAnimation;
    }
    if (state.dragging) {
      if (state.dragAnimation) {
        if (sprite && sprite.triggers) {
          var dragScenario = state.dragAnimation === 'running-right' ? 'drag.right' : (state.dragAnimation === 'running-left' ? 'drag.left' : state.dragAnimation);
          return resolveScenarioAnimation(sprite, dragScenario, [state.dragAnimation, base || 'idle']);
        }
        return state.dragAnimation;
      }
      return base || 'idle';
    }
    if (state.hovering) {
      if (sprite && sprite.triggers) {
        return resolveScenarioAnimation(sprite, 'hover', ['jumping', base || 'idle']);
      }
      return 'jumping';
    }
    if (sprite && sprite.triggers && base) {
      return resolveScenarioAnimation(sprite, base, ['assistant.' + base, base]);
    }
    return base || 'idle';
  }

  function resolveAnimationSpec(resolved, animName) {
    var sp = resolved && resolved.sprite;
    if (!sp) return null;
    var anims = sp.animations || {};
    var resolvedName = animName;
    var anim = anims[resolvedName];
    if (!anim && sp.triggers && resolvedName) {
      resolvedName = resolveScenarioAnimation(sp, resolvedName, []);
      anim = anims[resolvedName];
    }
    if (!anim && sp.defaultAnimation && anims[sp.defaultAnimation]) {
      resolvedName = sp.defaultAnimation;
      anim = anims[resolvedName];
    }
    if (!anim) {
      var keys = Object.keys(anims);
      if (keys.length > 0) {
        resolvedName = keys[0];
        anim = anims[resolvedName];
      }
    }
    var sheetKey = (anim && anim.sheet) || sp.defaultSheet || '';
    var sheet = (sp.sheets && sheetKey && sp.sheets[sheetKey]) ? sp.sheets[sheetKey] : null;
    var sheetUrl = (resolved.sheetUrls && sheetKey && resolved.sheetUrls[sheetKey]) || resolved.url;
    var frameWidth = (sheet && sheet.frameWidth) || sp.frameWidth || 1;
    var frameHeight = (sheet && sheet.frameHeight) || sp.frameHeight || 1;
    var sheetWidth = (sheet && sheet.sheetWidth) || sp.sheetWidth || frameWidth;
    var sheetHeight = (sheet && sheet.sheetHeight) || sp.sheetHeight || frameHeight;
    var columns = (sheet && sheet.columns) || sp.columns || 1;
    var fps = (anim && anim.fps > 0 ? anim.fps : 0) || (sheet && sheet.fps > 0 ? sheet.fps : 0) || (sp.fps > 0 ? sp.fps : CODEX_PET_DEFAULT_FPS);
    return {
      name: resolvedName || animName || 'idle',
      anim: anim,
      sheetKey: sheetKey,
      sheetUrl: sheetUrl,
      frameWidth: frameWidth,
      frameHeight: frameHeight,
      sheetWidth: sheetWidth,
      sheetHeight: sheetHeight,
      columns: columns,
      row: anim ? (anim.row || 0) : 0,
      col: anim ? (anim.col || 0) : 0,
      frames: Math.max(1, (anim && anim.frames) || columns || 1),
      fps: fps,
      frameDurationsMs: anim ? anim.frameDurationsMs : undefined,
      loop: anim ? (anim.loop !== false) : true,
      next: (anim && anim.next) || ''
    };
  }

  // ===================== Tier 2: Dynamic Sprite CSS =====================

  function validFrameDurations(frameDurationsMs, frames) {
    if (!Array.isArray(frameDurationsMs) || frameDurationsMs.length !== frames) {
      return null;
    }
    for (var i = 0; i < frameDurationsMs.length; i++) {
      var ms = frameDurationsMs[i];
      if (!Number.isFinite(ms) || ms <= 0 || ms > MAX_FRAME_DURATION_MS) {
        return null;
      }
    }
    return frameDurationsMs;
  }

  function stepEndStops(durations, totalMs, frameWidth, scale, rowOffsetY, colOffset) {
    var stops = [];
    var elapsedMs = 0;
    var previousPct = -1;
    var baseCol = colOffset > 0 ? colOffset : 0;
    for (var i = 0; i < durations.length; i++) {
      var pct = +((elapsedMs / totalMs) * 100).toFixed(4);
      if (pct <= previousPct || pct >= 100) {
        return null;
      }
      previousPct = pct;
      var x = -((baseCol + i) * frameWidth * scale);
      stops.push(pct + '% { background-position: ' + x + 'px ' + rowOffsetY + 'px; }');
      elapsedMs += durations[i];
    }
    return stops;
  }

  function buildSpriteAnimationCss(opts) {
    var name = 'pet-' + String(opts.keyframesId || 'anim').replace(/[^a-zA-Z0-9_-]/g, '');
    var frames = Math.max(1, opts.frames || 1);
    var fps = opts.fps > 0 ? opts.fps : 8;
    var frameWidth = opts.frameWidth || 1;
    var scale = opts.scale > 0 ? opts.scale : 1;
    var rowOffsetY = opts.rowOffsetY || 0;
    var col = opts.col > 0 ? opts.col : 0;
    var loop = opts.loop !== false;
    var iterCss = loop ? 'infinite' : '1 forwards';

    var durations = validFrameDurations(opts.frameDurationsMs, frames);
    if (durations) {
      var totalMs = 0;
      for (var i = 0; i < durations.length; i++) totalMs += durations[i];
      var stops = stepEndStops(durations, totalMs, frameWidth, scale, rowOffsetY, col);
      if (stops) {
        return {
          keyframesCss: '@keyframes ' + name + ' { ' + stops.join(' ') + ' }',
          animationCss: name + ' ' + (totalMs / 1000) + 's step-end ' + iterCss
        };
      }
    }
    var duration = Math.max(0.1, frames / Math.max(0.1, fps));
    var startX = -(col * frameWidth * scale);
    if (!loop && frames > 1) {
      var lastX = -((col + frames - 1) * frameWidth * scale);
      return {
        keyframesCss: '@keyframes ' + name + ' { from { background-position: ' + startX + 'px ' + rowOffsetY + 'px; } to { background-position: ' + lastX + 'px ' + rowOffsetY + 'px; } }',
        animationCss: name + ' ' + duration + 's steps(' + (frames - 1) + ') 1 forwards'
      };
    }
    var endX = -((col + frames) * frameWidth * scale);
    return {
      keyframesCss: '@keyframes ' + name + ' { from { background-position: ' + startX + 'px ' + rowOffsetY + 'px; } to { background-position: ' + endX + 'px ' + rowOffsetY + 'px; } }',
      animationCss: name + ' ' + duration + 's steps(' + frames + ') ' + iterCss
    };
  }

  // ===================== Tier 3: Magenta Keying & Frame Detection =====================

  function magentaScore(r, g, b) {
    var minRB = r < b ? r : b;
    if (g >= minRB) return 0;
    var dom = (minRB - g) / 255;
    if (dom <= 0.4) return 0;
    var s = dom * 1.4;
    return s > 1 ? 1 : (s < 0 ? 0 : s);
  }

  function keyMagenta(px) {
    for (var i = 0; i < px.length; i += 4) {
      var score = magentaScore(px[i], px[i + 1], px[i + 2]);
      if (score <= 0) continue;
      if (score >= 0.5) {
        px[i] = 0;
        px[i + 1] = 0;
        px[i + 2] = 0;
        px[i + 3] = 0;
      } else {
        var keep = 1 - score * 2;
        px[i + 3] = Math.round(px[i + 3] * (keep > 0 ? keep : 0));
      }
    }
  }

  function isPixelEmpty(data, idx) {
    return data[idx + 3] < ALPHA_EMPTY;
  }

  function detectFramesFromImageData(imageData) {
    if (!imageData || !imageData.data || !imageData.width || !imageData.height) {
      return null;
    }
    var data = imageData.data;
    var width = imageData.width;
    var height = imageData.height;

    var rowEmpty = new Uint8Array(height);
    for (var y = 0; y < height; y++) {
      var empty = 1;
      var rowStart = y * width * 4;
      for (var x = 0; x < width; x++) {
        if (!isPixelEmpty(data, rowStart + x * 4)) {
          empty = 0;
          break;
        }
      }
      rowEmpty[y] = empty;
    }

    var bands = [];
    var start = -1;
    for (var ry = 0; ry < height; ry++) {
      if (!rowEmpty[ry] && start < 0) {
        start = ry;
      } else if (rowEmpty[ry] && start >= 0) {
        bands.push({ y0: start, y1: ry - 1 });
        start = -1;
      }
    }
    if (start >= 0) {
      bands.push({ y0: start, y1: height - 1 });
    }
    if (bands.length === 0) return null;

    var best = [];
    for (var b = 0; b < bands.length; b++) {
      var band = bands[b];
      var colEmpty = new Uint8Array(width);
      for (var cx = 0; cx < width; cx++) {
        var cEmpty = 1;
        for (var cy = band.y0; cy <= band.y1; cy++) {
          if (!isPixelEmpty(data, (cy * width + cx) * 4)) {
            cEmpty = 0;
            break;
          }
        }
        colEmpty[cx] = cEmpty;
      }
      var frames = [];
      var fStart = -1;
      for (var fx = 0; fx < width; fx++) {
        if (!colEmpty[fx] && fStart < 0) {
          fStart = fx;
        } else if (colEmpty[fx] && fStart >= 0) {
          var fw = fx - fStart;
          var fh = band.y1 - band.y0 + 1;
          if (fw >= MIN_FRAME_DIM && fh >= MIN_FRAME_DIM) {
            frames.push({ x: fStart, y: band.y0, w: fw, h: fh });
          }
          fStart = -1;
        }
      }
      if (fStart >= 0) {
        var fw2 = width - fStart;
        var fh2 = band.y1 - band.y0 + 1;
        if (fw2 >= MIN_FRAME_DIM && fh2 >= MIN_FRAME_DIM) {
          frames.push({ x: fStart, y: band.y0, w: fw2, h: fh2 });
        }
      }
      if (frames.length > best.length) {
        best = frames;
      }
    }
    if (best.length === 0) return null;
    return { frames: best };
  }

  // ===================== Bundle Processing & LRU Cache =====================

  var bundleCache = new Map(); // cacheKey -> { url, detected: { frames, bitmaps, fps } | null }
  var bundleInflight = new Map();

  function closeDetectedEntry(det) {
    if (!det || !det.bitmaps) return;
    for (var i = 0; i < det.bitmaps.length; i++) {
      if (det.bitmaps[i] && typeof det.bitmaps[i].close === 'function') {
        try { det.bitmaps[i].close(); } catch (_) {}
      }
    }
  }

  function evictBundleCache(keepKey) {
    while (bundleCache.size > BLOB_CACHE_MAX) {
      var oldest = null;
      bundleCache.forEach(function(_, k) {
        if (oldest === null && k !== keepKey) oldest = k;
      });
      if (oldest === null) return;
      var entry = bundleCache.get(oldest);
      bundleCache.delete(oldest);
      if (entry) {
        if (entry.url && entry.url.indexOf('blob:') === 0) {
          try { URL.revokeObjectURL(entry.url); } catch (_) {}
        }
        closeDetectedEntry(entry.detected);
      }
    }
  }

  function revokePetAssetCache(petId) {
    var keys = [];
    bundleCache.forEach(function(_, k) {
      if (k.indexOf(petId + ':') === 0) keys.push(k);
    });
    for (var i = 0; i < keys.length; i++) {
      var entry = bundleCache.get(keys[i]);
      bundleCache.delete(keys[i]);
      if (entry) {
        if (entry.url && entry.url.indexOf('blob:') === 0) {
          try { URL.revokeObjectURL(entry.url); } catch (_) {}
        }
        closeDetectedEntry(entry.detected);
      }
    }
  }

  function loadImageEl(url) {
    return new Promise(function(resolve, reject) {
      var img = new Image();
      img.onload = function() { resolve(img); };
      img.onerror = function() { reject(new Error('image load failed')); };
      img.src = url;
    });
  }

  async function processBundleSheet(srcUrl, spriteFps, skipDetection) {
    var canvas = null;
    var detected = null;
    try {
      var img = await loadImageEl(srcUrl);
      canvas = document.createElement('canvas');
      canvas.width = img.naturalWidth;
      canvas.height = img.naturalHeight;
      var ctx = canvas.getContext('2d', { willReadFrequently: true });
      if (!ctx) return null;
      ctx.drawImage(img, 0, 0);
      var imgData = ctx.getImageData(0, 0, canvas.width, canvas.height);
      keyMagenta(imgData.data);
      ctx.putImageData(imgData, 0, 0);

      if (!skipDetection) {
        var det = detectFramesFromImageData(imgData);
        if (det && det.frames.length >= 1) {
          var bitmaps = [];
          var ok = true;
          if (typeof createImageBitmap === 'function') {
            var settled = await Promise.allSettled(
              det.frames.map(function(f) { return createImageBitmap(canvas, f.x, f.y, f.w, f.h); })
            );
            for (var i = 0; i < settled.length; i++) {
              if (settled[i].status === 'rejected') ok = false;
            }
            if (!ok) {
              for (var j = 0; j < settled.length; j++) {
                if (settled[j].status === 'fulfilled' && settled[j].value && settled[j].value.close) {
                  settled[j].value.close();
                }
              }
            } else {
              for (var k = 0; k < settled.length; k++) bitmaps.push(settled[k].value);
            }
          } else {
            for (var c = 0; c < det.frames.length; c++) {
              var fr = det.frames[c];
              var fc = document.createElement('canvas');
              fc.width = fr.w;
              fc.height = fr.h;
              fc.getContext('2d').drawImage(canvas, fr.x, fr.y, fr.w, fr.h, 0, 0, fr.w, fr.h);
              bitmaps.push(fc);
            }
          }
          if (ok && bitmaps.length === det.frames.length) {
            detected = { frames: det.frames, bitmaps: bitmaps, fps: spriteFps > 0 ? spriteFps : 8 };
          }
        }
      }

      var blob = await new Promise(function(resolve) {
        canvas.toBlob(function(b) { resolve(b); }, 'image/png');
      });
      if (!blob) {
        closeDetectedEntry(detected);
        return null;
      }
      return { url: URL.createObjectURL(blob), detected: detected };
    } catch (_) {
      closeDetectedEntry(detected);
      return null;
    } finally {
      if (canvas) {
        canvas.width = 0;
        canvas.height = 0;
      }
    }
  }

  function buildPetAssetUrl(petOrCustom, _token, fileName) {
    var targetFile = fileName || petOrCustom.fileName;
    return '/api/pet/assets/' + encodeURIComponent(petOrCustom.id) + '/' + encodeURIComponent(targetFile);
  }

  function buildSheetUrls(petOrCustom, sprite) {
    if (!sprite || !sprite.sheets || typeof sprite.sheets !== 'object') return null;
    var sheetUrls = {};
    var sheetKeys = Object.keys(sprite.sheets);
    for (var sIdx = 0; sIdx < sheetKeys.length; sIdx++) {
      var sk = sheetKeys[sIdx];
      var sh = sprite.sheets[sk];
      if (sh && sh.fileName) {
        sheetUrls[sk] = buildPetAssetUrl(petOrCustom, null, sh.fileName);
      }
    }
    return sheetUrls;
  }

  // 计算精灵表默认动作首帧的 CSS background 裁剪样式，供画廊缩略图与对话窗头像直接复用。
  function getSpriteThumbStyle(model, targetSize) {
    if (!model || !model.sprite) return null;
    var sp = model.sprite;
    var size = Math.max(12, targetSize || 64);
    var animName = (sp.defaultAnimation && sp.animations && sp.animations[sp.defaultAnimation])
      ? sp.defaultAnimation
      : (sp.animations && sp.animations.idle ? 'idle' : '');
    if (!animName && sp.animations) {
      var keys = Object.keys(sp.animations);
      if (keys.length > 0) animName = keys[0];
    }
    var anim = (animName && sp.animations && sp.animations[animName]) || null;
    var sheetKey = (anim && anim.sheet) || sp.defaultSheet || '';
    var sh = (sp.sheets && sheetKey && sp.sheets[sheetKey]) ? sp.sheets[sheetKey] : null;
    var fw = (sh && sh.frameWidth) || sp.frameWidth || 0;
    var fh = (sh && sh.frameHeight) || sp.frameHeight || 0;
    var sw = (sh && sh.sheetWidth) || sp.sheetWidth || fw;
    var shH = (sh && sh.sheetHeight) || sp.sheetHeight || fh;
    if (fw <= 0 || fh <= 0 || sw <= 0 || shH <= 0) return null;
    var url = (sheetKey && model.sheetUrls && model.sheetUrls[sheetKey]) || model.url || '';
    if (!url) return null;
    var row = (anim && anim.row) || 0;
    var col = (anim && anim.col) || 0;
    var scale = Math.min(size / fw, size / fh);
    return {
      url: url,
      width: Math.max(1, Math.round(fw * scale)),
      height: Math.max(1, Math.round(fh * scale)),
      bgWidth: Math.max(1, Math.round(sw * scale)),
      bgHeight: Math.max(1, Math.round(shH * scale)),
      bgX: -Math.round(col * fw * scale),
      bgY: -Math.round(row * fh * scale)
    };
  }

  function resolvePetModel(snapshot) {
    var cfg = (snapshot && snapshot.config) || {};
    var petId = cfg.petId || DEFAULT_BUILTIN_ID;
    var customs = cfg.customPets || [];
    for (var i = 0; i < customs.length; i++) {
      if (customs[i].id === petId) {
        var cp = customs[i];
        var sprite = cp.sprite ? applyCodexSpriteTimingDefaults(cp.sprite) : null;
        return {
          id: cp.id,
          label: cp.label || 'Custom Pet',
          url: buildPetAssetUrl(cp),
          sheetUrls: buildSheetUrls(cp, sprite),
          mimeType: cp.mimeType || 'image/png',
          kind: cp.kind || 'image',
          sprite: sprite,
          spriteFps: cp.spriteFps || 8
        };
      }
    }
    var builtins = (snapshot && Array.isArray(snapshot.builtinPets) && snapshot.builtinPets.length > 0)
      ? snapshot.builtinPets
      : [{
          id: DEFAULT_BUILTIN_ID,
          label: 'Neko Ojousama',
          url: DEFAULT_BUILTIN_URL,
          mimeType: 'image/webp',
          kind: 'bundle',
          fileName: DEFAULT_BUILTIN_FILE
        }];
    var matched = builtins[0];
    for (var j = 0; j < builtins.length; j++) {
      if (builtins[j] && builtins[j].id === petId) {
        matched = builtins[j];
        break;
      }
    }
    var bSprite = matched.sprite ? applyCodexSpriteTimingDefaults(matched.sprite) : null;
    var bSheetUrls = bSprite ? buildSheetUrls(matched, bSprite) : null;
    var bUrl = matched.url || (matched.fileName ? buildPetAssetUrl(matched, null, matched.fileName) : DEFAULT_BUILTIN_URL);
    return {
      id: matched.id,
      label: matched.label || 'Neko Ojousama',
      url: bUrl,
      sheetUrls: bSheetUrls,
      mimeType: matched.mimeType || 'image/webp',
      kind: matched.kind || (bSprite ? 'bundle' : 'builtin'),
      isBuiltin: true,
      sprite: bSprite,
      spriteFps: matched.spriteFps || 8
    };
  }

  async function resolveCachedSheet(petId, srcUrl, spriteFps, skipDetection) {
    var cacheKey = petId + ':' + srcUrl + ':' + (skipDetection ? 'm' : 'd');
    if (bundleCache.has(cacheKey)) {
      var hit = bundleCache.get(cacheKey);
      bundleCache.delete(cacheKey);
      bundleCache.set(cacheKey, hit);
      return { url: hit.url, detected: hit.detected };
    }
    if (bundleInflight.has(cacheKey)) {
      return bundleInflight.get(cacheKey);
    }
    var p = (async function() {
      var processed = await processBundleSheet(srcUrl, spriteFps, skipDetection);
      if (!processed) {
        return { url: srcUrl, detected: null };
      }
      bundleCache.set(cacheKey, processed);
      evictBundleCache(cacheKey);
      return { url: processed.url, detected: processed.detected };
    })();
    bundleInflight.set(cacheKey, p);
    try {
      return await p;
    } finally {
      if (bundleInflight.get(cacheKey) === p) bundleInflight.delete(cacheKey);
    }
  }

  async function resolveRenderablePet(model) {
    if (!model || model.kind !== 'bundle' || model.mimeType === 'image/svg+xml') {
      return { url: model.url, sheetUrls: model.sheetUrls || null, sprite: model.sprite || null, detected: null };
    }
    // 内嵌默认 WebP 多图集已严格清零 RGB 残影且无品红底，直接透传避免 4 张大图重编码为 PNG 造成主线程卡顿与内存暴涨。
    if (model.isBuiltin && model.mimeType === 'image/webp' && model.sprite) {
      return { url: model.url, sheetUrls: model.sheetUrls || null, sprite: model.sprite, detected: null };
    }
    if (model.sprite && model.sheetUrls && typeof model.sheetUrls === 'object') {
      var keys = Object.keys(model.sheetUrls);
      var resolvedMap = {};
      var urlToPromise = new Map();
      var resolveUrlOnce = function(u) {
        if (!urlToPromise.has(u)) {
          urlToPromise.set(u, resolveCachedSheet(model.id, u, model.spriteFps, true));
        }
        return urlToPromise.get(u);
      };
      var primaryRes = await resolveUrlOnce(model.url);
      await Promise.all(keys.map(async function(k) {
        var r = await resolveUrlOnce(model.sheetUrls[k]);
        resolvedMap[k] = r.url;
      }));
      return { url: primaryRes.url, sheetUrls: resolvedMap, sprite: model.sprite, detected: null };
    }
    var single = await resolveCachedSheet(model.id, model.url, model.spriteFps, !!model.sprite);
    return { url: single.url, sheetUrls: null, sprite: model.sprite || null, detected: single.detected };
  }

  // ===================== Pointer Interaction Controller =====================

  function clientPoint(e) { return { x: e.clientX, y: e.clientY }; }

  var PET_CLICK_DEBOUNCE_MS = 230;
  var PET_CHAT_CORNERS = ['top-left', 'top-right', 'bottom-left', 'bottom-right'];

  // pickPetChatCornerPosition 从弹窗四角之一随机选角，将宠物轻搭在角边缘并严格 clamp 到视口/工作区 boundsRect。
  function pickPetChatCornerPosition(dialogRect, petSize, boundsRect, rng) {
    var dr = dialogRect || { left: 0, top: 0, width: 640, height: 480 };
    var left = typeof dr.left === 'number' ? dr.left : (typeof dr.x === 'number' ? dr.x : 0);
    var top = typeof dr.top === 'number' ? dr.top : (typeof dr.y === 'number' ? dr.y : 0);
    var dw = typeof dr.width === 'number' ? dr.width : 0;
    var dh = typeof dr.height === 'number' ? dr.height : 0;

    var pw = typeof petSize === 'number' ? petSize : ((petSize && petSize.width) || PET_SIZE_DEFAULT);
    var ph = typeof petSize === 'number' ? petSize : ((petSize && petSize.height) || PET_SIZE_DEFAULT);
    pw = Math.max(1, pw);
    ph = Math.max(1, ph);

    var br = boundsRect || { left: 0, top: 0, width: 1280, height: 720 };
    var bLeft = typeof br.left === 'number' ? br.left : (typeof br.x === 'number' ? br.x : 0);
    var bTop = typeof br.top === 'number' ? br.top : (typeof br.y === 'number' ? br.y : 0);
    var bWidth = typeof br.width === 'number' ? br.width : 0;
    var bHeight = typeof br.height === 'number' ? br.height : 0;

    var fn = typeof rng === 'function' ? rng : Math.random;
    var r = Number(fn());
    if (!Number.isFinite(r) || r < 0) r = 0;
    if (r >= 1) r = 0.999999;
    var idx = Math.min(PET_CHAT_CORNERS.length - 1, Math.floor(r * PET_CHAT_CORNERS.length));
    var corner = PET_CHAT_CORNERS[idx];

    var insetX = Math.round(pw * 0.25);
    var insetY = Math.round(ph * 0.25);
    var x = 0;
    var y = 0;
    if (corner === 'top-left') {
      x = left - pw + insetX;
      y = top - ph + insetY;
    } else if (corner === 'top-right') {
      x = left + dw - insetX;
      y = top - ph + insetY;
    } else if (corner === 'bottom-left') {
      x = left - pw + insetX;
      y = top + dh - insetY;
    } else {
      x = left + dw - insetX;
      y = top + dh - insetY;
    }

    var maxX = bLeft + Math.max(0, bWidth - pw);
    var maxY = bTop + Math.max(0, bHeight - ph);
    x = Math.min(Math.max(bLeft, Math.round(x)), maxX);
    y = Math.min(Math.max(bTop, Math.round(y)), maxY);

    return { x: x, y: y, corner: corner };
  }

  function createPetPointerController(el, opts) {
    opts = opts || {};
    var getPos = opts.getPosition || function() { return { x: 0, y: 0 }; };
    var moveTo = opts.moveTo || function() {};
    var pointOf = opts.pointOf || clientPoint;
    var onStateChange = opts.onStateChange || function() {};
    var onDragEnd = opts.onDragEnd || function() {};
    var onClick = opts.onClick || function() {};
    var onDoubleClick = typeof opts.onDoubleClick === 'function' ? opts.onDoubleClick : null;
    var dblClickMs = typeof opts.doubleClickMs === 'number' && opts.doubleClickMs >= 0
      ? opts.doubleClickMs
      : PET_CLICK_DEBOUNCE_MS;

    var state = {
      dragging: false,
      dragAnimation: null,
      hovering: false,
      dragGeneration: 0
    };
    var dragOffset = { x: 0, y: 0 };
    var dragStart = { x: 0, y: 0 };
    var dragMoved = false;
    var dragBaselineX = 0;
    var dragDirection = null;
    var activePointer = null;
    var clickTimer = null;

    function clearClickTimer() {
      if (clickTimer !== null) {
        clearTimeout(clickTimer);
        clickTimer = null;
      }
    }

    function emit() {
      onStateChange({
        dragging: state.dragging,
        dragAnimation: state.dragAnimation,
        hovering: state.hovering,
        dragGeneration: state.dragGeneration
      });
    }

    function onPointerDown(e) {
      if (e.button === 2) {
        clearClickTimer();
        return;
      }
      if (e.button !== 0 || activePointer !== null) return;
      activePointer = e.pointerId;
      var pt = pointOf(e);
      var pos = getPos();
      dragOffset = { x: pt.x - pos.x, y: pt.y - pos.y };
      dragStart = pt;
      dragMoved = false;
      dragBaselineX = pt.x;
      dragDirection = null;
      try { el.setPointerCapture(e.pointerId); } catch (_) {}
      state.dragging = true;
      state.dragAnimation = null;
      state.dragGeneration += 1;
      emit();
      e.preventDefault();
    }

    function onPointerMove(e) {
      if (e.pointerId !== activePointer) return;
      var pt = pointOf(e);
      var next = nextPetDragAnimation(dragDirection, pt.x - dragBaselineX);
      if (next.accepted) {
        dragBaselineX = pt.x;
        if (next.animation !== dragDirection) {
          dragDirection = next.animation;
          state.dragAnimation = next.animation;
          emit();
        }
      }
      if (!dragMoved) {
        var dist = Math.hypot(pt.x - dragStart.x, pt.y - dragStart.y);
        if (dist < PET_DRAG_THRESHOLD_PX) return;
        dragMoved = true;
      }
      moveTo({ x: pt.x - dragOffset.x, y: pt.y - dragOffset.y });
    }

    function endDrag(e) {
      if (e && e.type === 'pointercancel') {
        clearClickTimer();
      }
      if (e.pointerId !== activePointer) return;
      var didMove = dragMoved;
      activePointer = null;
      dragDirection = null;
      try {
        if (el.hasPointerCapture && el.hasPointerCapture(e.pointerId)) {
          el.releasePointerCapture(e.pointerId);
        }
      } catch (_) {}
      state.dragging = false;
      state.dragAnimation = null;
      emit();
      if (didMove) {
        clearClickTimer();
        onDragEnd();
      } else if (e.type === 'pointerup') {
        if (!onDoubleClick) {
          onClick(e);
        } else if (clickTimer !== null) {
          clearClickTimer();
          onDoubleClick(e);
        } else {
          var ev = e;
          clickTimer = setTimeout(function() {
            clickTimer = null;
            onClick(ev);
          }, dblClickMs);
        }
      }
    }

    function onPointerEnter() {
      if (!state.hovering) {
        state.hovering = true;
        emit();
      }
    }

    function onPointerLeave() {
      if (state.hovering) {
        state.hovering = false;
        emit();
      }
    }

    function onContextMenu() {
      clearClickTimer();
    }

    function onWindowBlur() {
      clearClickTimer();
    }

    el.addEventListener('pointerdown', onPointerDown);
    el.addEventListener('pointermove', onPointerMove);
    el.addEventListener('pointerup', endDrag);
    el.addEventListener('contextmenu', onContextMenu);
    if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
      window.addEventListener('blur', onWindowBlur);
    }
    el.addEventListener('pointercancel', endDrag);
    el.addEventListener('lostpointercapture', endDrag);
    el.addEventListener('pointerenter', onPointerEnter);
    el.addEventListener('pointerleave', onPointerLeave);

    return {
      getState: function() { return Object.assign({}, state); },
      destroy: function() {
        clearClickTimer();
        el.removeEventListener('pointerdown', onPointerDown);
        el.removeEventListener('contextmenu', onContextMenu);
        if (typeof window !== 'undefined' && typeof window.removeEventListener === 'function') {
          window.removeEventListener('blur', onWindowBlur);
        }
        el.removeEventListener('pointermove', onPointerMove);
        el.removeEventListener('pointerup', endDrag);
        el.removeEventListener('pointercancel', endDrag);
        el.removeEventListener('lostpointercapture', endDrag);
        el.removeEventListener('pointerenter', onPointerEnter);
        el.removeEventListener('pointerleave', onPointerLeave);
      }
    };
  }

  // ===================== DOM 3-Tier Renderer =====================

  var bobStyleInjected = false;
  function ensureBobKeyframes() {
    if (bobStyleInjected || typeof document === 'undefined') return;
    bobStyleInjected = true;
    var st = document.createElement('style');
    st.id = 'tinylab-pet-bob-style';
    st.textContent = '@keyframes pet-bob { 0%,100% { transform: translateY(0); } 50% { transform: translateY(-4px); } }';
    document.head.appendChild(st);
  }

  function sanitizeAnimKey(animName) {
    var raw = String(animName || 'default');
    var clean = raw.replace(/[^a-zA-Z0-9_-]/g, '_');
    if (clean === raw) return clean;
    // 含特殊字符时附加确定性 FNV-1a 短哈希，避免清洗后发生 keyId 碰撞
    var h = 2166136261;
    for (var i = 0; i < raw.length; i++) {
      h ^= raw.charCodeAt(i);
      h = Math.imul ? Math.imul(h, 16777619) : ((h * 16777619) >>> 0);
    }
    return (clean || 'anim') + '_' + ((h >>> 0).toString(36));
  }

  function createPetRenderer(hostEl, opts) {
    opts = opts || {};
    ensureBobKeyframes();
    var respectReducedMotion = !!opts.respectReducedMotion;
    var uid = 'tlp' + Math.random().toString(36).slice(2, 8);

    // 默认忽略 prefers-reduced-motion（与 style.css 一致），仅显式开启时才受其限制
    var mq = (respectReducedMotion && typeof window !== 'undefined' && window.matchMedia)
      ? window.matchMedia('(prefers-reduced-motion: reduce)')
      : null;
    var reducedMotion = mq ? !!mq.matches : false;

    function isDocVisible() {
      return typeof document === 'undefined' || document.visibilityState !== 'hidden';
    }

    function nowMs() {
      return (typeof performance !== 'undefined' && typeof performance.now === 'function')
        ? performance.now()
        : Date.now();
    }

    var cur = {
      resolved: null,
      size: PET_SIZE_DEFAULT,
      baseAnimation: 'idle',
      overrideAnimation: null,
      paused: false,
      dragging: false,
      dragAnimation: null,
      hovering: false,
      dragGeneration: 0,
      replayGeneration: 0
    };

    var styleEl = document.createElement('style');
    var spriteDiv = null;
    var imgEl = null;
    var canvasEl = null;
    var rafId = 0;
    var frameIndex = 0;
    var lastFrameAt = 0;
    var activeTier = '';
    var lastCanvasKey = '';
    var lastL3State = null;
    var lastSpriteKey = '';

    hostEl.style.display = 'flex';
    hostEl.style.width = 'fit-content';
    hostEl.style.height = 'fit-content';
    hostEl.style.userSelect = 'none';
    hostEl.style.touchAction = 'none';
    hostEl.style.minWidth = '24px';
    hostEl.style.minHeight = '24px';

    function stopRaf() {
      if (rafId) {
        cancelAnimationFrame(rafId);
        rafId = 0;
      }
    }

    function clearContent() {
      stopRaf();
      if (canvasEl) {
        canvasEl.width = 0;
        canvasEl.height = 0;
      }
      spriteDiv = null;
      imgEl = null;
      canvasEl = null;
      activeTier = '';
      lastCanvasKey = '';
      lastL3State = null;
      lastSpriteKey = '';
      hostEl.textContent = '';
    }

    function render() {
      var res = cur.resolved;
      if (!res || !res.url) {
        clearContent();
        return;
      }
      var size = Math.min(PET_SIZE_MAX, Math.max(PET_SIZE_MIN, cur.size || PET_SIZE_DEFAULT));
      if (mq) reducedMotion = !!mq.matches;
      var motionAllowed = isDocVisible() && (!respectReducedMotion || !reducedMotion) && !cur.paused;
      var spriteAnimate = motionAllowed && (!cur.dragging || cur.dragAnimation !== null);
      var bobAnimate = motionAllowed && !cur.dragging;
      var animName = resolvePetAnimationName(cur.baseAnimation, {
        overrideAnimation: cur.overrideAnimation,
        dragging: cur.dragging,
        dragAnimation: cur.dragAnimation,
        hovering: cur.hovering
      }, res.sprite);

      hostEl.style.cursor = cur.dragging ? 'grabbing' : 'grab';

      var hasOwnAnim = false;
      if (res.sprite && res.sprite.animations) {
        var animKeys = Object.keys(res.sprite.animations);
        for (var i = 0; i < animKeys.length; i++) {
          var a = res.sprite.animations[animKeys[i]];
          if (a && a.frames > 1) { hasOwnAnim = true; break; }
        }
      }
      hostEl.style.animation = hasOwnAnim
        ? 'none'
        : ('pet-bob 1.2s ease-in-out infinite ' + (bobAnimate ? 'running' : 'paused'));

      // Tier 2: Manifest spritesheet (single or multi-sheet) -> CSS @keyframes
      if (res.sprite) {
        var spec = resolveAnimationSpec(res, animName);
        var row = spec ? spec.row : 0;
        var col = spec ? spec.col : 0;
        var frames = spec ? spec.frames : 1;
        var fw = spec ? spec.frameWidth : (res.sprite.frameWidth || 1);
        var fh = spec ? spec.frameHeight : (res.sprite.frameHeight || 1);
        var sw = spec ? spec.sheetWidth : (res.sprite.sheetWidth || fw);
        var sh = spec ? spec.sheetHeight : (res.sprite.sheetHeight || fh);
        var sheetUrl = (spec && spec.sheetUrl) || res.url;
        var scale = Math.min(size / fw, size / fh);
        var renderedW = fw * scale;
        var renderedH = fh * scale;
        var bgW = sw * scale;
        var bgH = sh * scale;
        var startX = -(col * fw * scale);
        var startY = -(row * fh * scale);
        var loop = spec ? spec.loop : true;
        var nextAnim = (spec && !loop && spec.next) ? spec.next : '';
        var keyId = uid + '-' + sanitizeAnimKey(animName) + '-' + row + '-' + col + '-' + frames + '-' + cur.dragGeneration + '-' + cur.replayGeneration;
        var css = buildSpriteAnimationCss({
          keyframesId: keyId,
          frames: frames,
          fps: spec ? spec.fps : (res.sprite.fps || 8),
          frameWidth: fw,
          scale: scale,
          rowOffsetY: startY,
          col: col,
          loop: loop,
          frameDurationsMs: spec ? spec.frameDurationsMs : undefined
        });

        var sKey = sheetUrl + '|' + keyId + '|' + size;
        if (activeTier !== 'L2') {
          clearContent();
          activeTier = 'L2';
          hostEl.appendChild(styleEl);
          spriteDiv = document.createElement('div');
          spriteDiv.style.backgroundRepeat = 'no-repeat';
          spriteDiv.style.imageRendering = 'pixelated';
          if (typeof spriteDiv.addEventListener === 'function') {
            spriteDiv.addEventListener('animationend', function() {
              if (spriteDiv && spriteDiv._nextAnim && cur.resolved && cur.resolved.sprite) {
                var followUp = spriteDiv._nextAnim;
                spriteDiv._nextAnim = '';
                if (cur.overrideAnimation) {
                  cur.overrideAnimation = followUp;
                } else {
                  cur.baseAnimation = followUp;
                }
                render();
              }
            });
          }
          hostEl.appendChild(spriteDiv);
        }
        spriteDiv._nextAnim = (opts.followNext !== false) ? nextAnim : '';
        if (lastSpriteKey !== sKey) {
          lastSpriteKey = sKey;
          styleEl.textContent = css.keyframesCss;
          spriteDiv.style.width = renderedW + 'px';
          spriteDiv.style.height = renderedH + 'px';
          spriteDiv.style.backgroundImage = 'url(' + JSON.stringify(sheetUrl) + ')';
          spriteDiv.style.backgroundSize = bgW + 'px ' + bgH + 'px';
          spriteDiv.style.backgroundPosition = startX + 'px ' + startY + 'px';
          spriteDiv.style.animation = css.animationCss;
        }
        spriteDiv.style.animationPlayState = spriteAnimate ? 'running' : 'paused';
        return;
      }

      // Tier 3: Manifestless spritesheet -> detected frames on Canvas + rAF
      if (res.detected && res.detected.frames && res.detected.frames.length > 0) {
        var det = res.detected;
        var fwMax = 0, fhMax = 0;
        for (var fi = 0; fi < det.frames.length; fi++) {
          var f = det.frames[fi];
          var sc = Math.min(size / f.w, size / f.h);
          if (f.w * sc > fwMax) fwMax = f.w * sc;
          if (f.h * sc > fhMax) fhMax = f.h * sc;
        }
        var footW = Math.max(1, Math.round(fwMax));
        var footH = Math.max(1, Math.round(fhMax));
        var cKey = res.url + '|' + footW + 'x' + footH;

        if (activeTier !== 'L3') {
          clearContent();
          activeTier = 'L3';
          canvasEl = document.createElement('canvas');
          canvasEl.style.imageRendering = 'pixelated';
          canvasEl.style.display = 'block';
          hostEl.appendChild(canvasEl);
        }
        if (lastCanvasKey !== cKey) {
          lastCanvasKey = cKey;
          canvasEl.width = footW;
          canvasEl.height = footH;
          canvasEl.style.width = footW + 'px';
          canvasEl.style.height = footH + 'px';
          frameIndex = 0;
          lastFrameAt = 0;
        }
        var ctx = canvasEl.getContext('2d');
        var fps3 = det.fps > 0 ? det.fps : 8;
        var shouldAnimate = spriteAnimate && det.frames.length > 1;
        var l3Changed = !lastL3State ||
          lastL3State.url !== res.url ||
          lastL3State.frames !== det.frames ||
          lastL3State.bitmaps !== det.bitmaps ||
          lastL3State.frameCount !== det.frames.length ||
          lastL3State.footW !== footW ||
          lastL3State.footH !== footH ||
          lastL3State.size !== size ||
          lastL3State.fps !== fps3;

        // 参数未变且 rAF 已运行时不中断循环，避免重复 render 重置 lastFrameAt
        if (!l3Changed && shouldAnimate && rafId) {
          lastL3State.spriteAnimate = spriteAnimate;
          return;
        }
        if (!l3Changed && !shouldAnimate) {
          stopRaf();
          lastL3State.spriteAnimate = spriteAnimate;
          return;
        }

        function drawDetected() {
          if (!ctx || !canvasEl) return;
          var idx = frameIndex % det.frames.length;
          var fr = det.frames[idx];
          var bmp = det.bitmaps[idx];
          if (!fr || !bmp) return;
          ctx.imageSmoothingEnabled = false;
          ctx.clearRect(0, 0, footW, footH);
          var sc2 = Math.min(size / fr.w, size / fr.h);
          var dw = fr.w * sc2;
          var dh = fr.h * sc2;
          ctx.drawImage(bmp, (footW - dw) / 2, (footH - dh) / 2, dw, dh);
        }
        stopRaf();
        drawDetected();
        lastL3State = {
          url: res.url,
          frames: det.frames,
          bitmaps: det.bitmaps,
          frameCount: det.frames.length,
          footW: footW,
          footH: footH,
          size: size,
          fps: fps3,
          spriteAnimate: spriteAnimate
        };
        if (shouldAnimate) {
          lastFrameAt = nowMs();
          var tick = function(now) {
            if (now - lastFrameAt >= 1000 / fps3) {
              lastFrameAt = now;
              frameIndex = (frameIndex + 1) % det.frames.length;
              drawDetected();
            }
            rafId = requestAnimationFrame(tick);
          };
          rafId = requestAnimationFrame(tick);
        }
        return;
      }

      // Tier 1: Native image / animated GIF / APNG / WebP / SVG
      if (activeTier !== 'L1') {
        clearContent();
        activeTier = 'L1';
        imgEl = document.createElement('img');
        imgEl.alt = '';
        imgEl.draggable = false;
        imgEl.style.display = 'block';
        imgEl.style.objectFit = 'contain';
        hostEl.appendChild(imgEl);
      }
      if (imgEl.getAttribute('src') !== res.url) {
        imgEl.src = res.url;
      }
      imgEl.style.maxWidth = size + 'px';
      imgEl.style.maxHeight = size + 'px';
    }

    function onVisibilityOrFocus() {
      if (mq) reducedMotion = !!mq.matches;
      render();
    }
    function onMotionChange(e) {
      reducedMotion = !!(e && e.matches);
      render();
    }

    if (typeof document !== 'undefined' && typeof document.addEventListener === 'function') {
      document.addEventListener('visibilitychange', onVisibilityOrFocus);
    }
    if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
      window.addEventListener('focus', onVisibilityOrFocus);
      window.addEventListener('pageshow', onVisibilityOrFocus);
    }
    if (mq && typeof mq.addEventListener === 'function') {
      mq.addEventListener('change', onMotionChange);
    }

    return {
      update: function(next) {
        if (next.resolved !== undefined) cur.resolved = next.resolved;
        if (next.size !== undefined) cur.size = next.size;
        if (next.baseAnimation !== undefined) cur.baseAnimation = next.baseAnimation;
        if (next.overrideAnimation !== undefined) cur.overrideAnimation = next.overrideAnimation;
        if (next.paused !== undefined) cur.paused = !!next.paused;
        if (next.dragging !== undefined) cur.dragging = next.dragging;
        if (next.dragAnimation !== undefined) cur.dragAnimation = next.dragAnimation;
        if (next.hovering !== undefined) cur.hovering = next.hovering;
        if (next.dragGeneration !== undefined) cur.dragGeneration = next.dragGeneration;
        render();
      },
      replay: function() {
        cur.replayGeneration += 1;
        render();
      },
      destroy: function() {
        clearContent();
        if (typeof document !== 'undefined' && typeof document.removeEventListener === 'function') {
          document.removeEventListener('visibilitychange', onVisibilityOrFocus);
        }
        if (typeof window !== 'undefined' && typeof window.removeEventListener === 'function') {
          window.removeEventListener('focus', onVisibilityOrFocus);
          window.removeEventListener('pageshow', onVisibilityOrFocus);
        }
        if (mq && typeof mq.removeEventListener === 'function') {
          mq.removeEventListener('change', onMotionChange);
        }
      }
    };
  }

  root.TinyLabPet = {
    DEFAULT_BUILTIN_ID: DEFAULT_BUILTIN_ID,
    PET_SIZE_MIN: PET_SIZE_MIN,
    PET_SIZE_MAX: PET_SIZE_MAX,
    PET_SIZE_DEFAULT: PET_SIZE_DEFAULT,
    PET_DRAG_THRESHOLD_PX: PET_DRAG_THRESHOLD_PX,
    PET_CLICK_DEBOUNCE_MS: PET_CLICK_DEBOUNCE_MS,
    PET_CHAT_CORNERS: PET_CHAT_CORNERS,
    pickPetChatCornerPosition: pickPetChatCornerPosition,
    CODEX_PET_ANIMATIONS: CODEX_PET_ANIMATIONS,
    applyCodexSpriteTimingDefaults: applyCodexSpriteTimingDefaults,
    reducePetBaseAnimation: reducePetBaseAnimation,
    nextPetDragAnimation: nextPetDragAnimation,
    listPetAnimations: listPetAnimations,
    resolveScenarioAnimation: resolveScenarioAnimation,
    resolvePetAnimationName: resolvePetAnimationName,
    resolveAnimationSpec: resolveAnimationSpec,
    buildSpriteAnimationCss: buildSpriteAnimationCss,
    magentaScore: magentaScore,
    keyMagenta: keyMagenta,
    detectFramesFromImageData: detectFramesFromImageData,
    buildPetAssetUrl: buildPetAssetUrl,
    getSpriteThumbStyle: getSpriteThumbStyle,
    resolvePetModel: resolvePetModel,
    resolveRenderablePet: resolveRenderablePet,
    revokePetAssetCache: revokePetAssetCache,
    clientPoint: clientPoint,
    createPetPointerController: createPetPointerController,
    createPetRenderer: createPetRenderer
  };
})(typeof window !== 'undefined' ? window : globalThis);
