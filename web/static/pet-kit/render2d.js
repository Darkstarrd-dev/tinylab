// ===================== pet-kit / render2d.js =====================
// Zero-dependency Canvas 2D renderer for bottom-center aligned sprite frames
// and height-aware procedural ground shadows.
(function (root, factory) {
  var api = factory();
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  }
  if (root) {
    root.PetKit = root.PetKit || {};
    root.PetKit.Render2D = api;
  }
})(typeof window !== 'undefined' ? window : (typeof globalThis !== 'undefined' ? globalThis : this), function () {
  'use strict';

  function num(v, fallback) {
    return (typeof v === 'number' && isFinite(v)) ? v : fallback;
  }

  /**
   * Draws a single sprite frame anchored at bottom-center (opts.x, opts.y).
   * Supports direct Image/Canvas/ImageBitmap or { image, sx, sy, sw, sh } descriptors,
   * horizontal facing flip (-1), DPR scaling, squash/stretch, opacity, and hit flash.
   */
  function drawPetFrame(ctx, frameSource, opts) {
    if (!ctx || !frameSource) return false;
    opts = opts || {};

    var image = frameSource.image || frameSource;
    if (!image) return false;

    var imgW = num(image.naturalWidth, num(image.width, 0));
    var imgH = num(image.naturalHeight, num(image.height, 0));
    var sx = num(opts.sx, num(frameSource.sx, 0));
    var sy = num(opts.sy, num(frameSource.sy, 0));
    var sw = num(opts.sw, num(frameSource.sw, num(frameSource.frameWidth, imgW)));
    var sh = num(opts.sh, num(frameSource.sh, num(frameSource.frameHeight, imgH)));
    if (sw <= 0 || sh <= 0) return false;

    var dpr = Math.max(1, num(opts.dpr, 1));
    var scale = num(opts.scale, 1);
    var drawW = num(opts.width, sw * scale);
    var drawH = num(opts.height, sh * scale);
    var squashX = num(opts.squashX, 1);
    var squashY = num(opts.squashY, 1);
    var x = num(opts.x, 0);
    var y = num(opts.y, 0);
    var footPad = num(opts.footPadding, 0);
    var facing = opts.facing === -1 ? -1 : 1;
    var alpha = Math.max(0, Math.min(1, num(opts.alpha, 1)));
    var flashAlpha = Math.max(0, Math.min(1, num(opts.flashAlpha, 0)));
    var flashColor = opts.flashColor || '#ffffff';

    ctx.save();
    if (dpr !== 1 && opts.applyDprTransform) {
      ctx.scale(dpr, dpr);
    }
    ctx.globalAlpha *= alpha;
    ctx.translate(x, y);
    ctx.scale(facing * squashX, squashY);

    var dx = -drawW / 2;
    var dy = -drawH + footPad;
    ctx.drawImage(image, sx, sy, sw, sh, dx, dy, drawW, drawH);

    // Procedural hit-flash tint overlay (safe no-op if canvas context is minimal)
    if (flashAlpha > 0 && typeof ctx.fillRect === 'function') {
      var prevComp = ctx.globalCompositeOperation;
      var prevFill = ctx.fillStyle;
      var prevAlpha = ctx.globalAlpha;
      try {
        ctx.globalCompositeOperation = 'source-atop';
        ctx.globalAlpha = prevAlpha * flashAlpha;
        ctx.fillStyle = flashColor;
        ctx.fillRect(dx, dy, drawW, drawH);
      } finally {
        ctx.globalCompositeOperation = prevComp;
        ctx.fillStyle = prevFill;
        ctx.globalAlpha = prevAlpha;
      }
    }

    ctx.restore();
    return true;
  }

  /**
   * Draws a height-aware procedural elliptical ground shadow so sprites stay
   * shadow-free and cleanly composited across stages.
   */
  function drawGroundShadow(ctx, x, z, radius, yHeight, opts) {
    if (!ctx || typeof ctx.ellipse !== 'function') return false;
    opts = opts || {};
    var px = num(x, 0);
    var pz = num(z, 0);
    var baseR = Math.max(4, num(radius, 32));
    var h = Math.max(0, num(yHeight, 0));
    var maxFadeH = Math.max(40, num(opts.maxHeight, 320));
    var ratio = Math.max(0.28, 1 - h / maxFadeH);
    var rx = baseR * ratio;
    var ry = Math.max(2, rx * num(opts.zScale, 0.28));
    var baseAlpha = Math.max(0, Math.min(1, num(opts.alpha, 0.26)));

    ctx.save();
    ctx.globalAlpha *= baseAlpha * ratio;
    ctx.fillStyle = opts.color || '#000000';
    ctx.beginPath();
    ctx.ellipse(px, pz, rx, ry, 0, 0, Math.PI * 2);
    ctx.fill();
    ctx.restore();
    return true;
  }

  var DIR_ARROWS = {
    1: '↙', 2: '↓', 3: '↘',
    4: '←', 5: '●', 6: '→',
    7: '↖', 8: '↑', 9: '↗'
  };
  var BUTTON_COLORS = {
    LP: '#4cc9f0',
    MP: '#4895ef',
    HP: '#f72585',
    LK: '#4ade80',
    MK: '#facc15',
    HK: '#fb923c'
  };

  function clampVal(v, min, max) {
    return v < min ? min : (v > max ? max : v);
  }

  /**
   * Two-fighter dynamic camera tracking center, distance-based zoom,
   * screen shake, and super flash spotlight overlay.
   */
  function createStageCamera(opts) {
    opts = opts || {};
    var stageWidth = Math.max(480, num(opts.stageWidth, 1280));
    var minZoom = num(opts.minZoom, 0.82);
    var maxZoom = num(opts.maxZoom, 1.15);
    var centerX = stageWidth / 2;
    var zoom = 1;
    var shakeFrames = 0;
    var shakePower = 0;
    var shakeSeed = 1;
    var flashFrames = 0;
    var flashMaxFrames = 22;
    var flashX = stageWidth / 2;
    var flashY = 96;
    var flashColor = '#38b6ff';

    function shake(power, frames) {
      shakePower = Math.max(shakePower, num(power, 6));
      shakeFrames = Math.max(shakeFrames, Math.round(num(frames, 8)));
    }

    function triggerSuperFlash(worldX, worldY, color, frames) {
      flashX = num(worldX, centerX);
      flashY = num(worldY, 96);
      flashColor = color || '#38b6ff';
      flashMaxFrames = Math.max(1, Math.round(num(frames, 22)));
      flashFrames = flashMaxFrames;
      shake(10, 14);
    }

    function update(p1, p2) {
      if (p1 && p2) {
        var targetX = (num(p1.x, stageWidth / 2) + num(p2.x, stageWidth / 2)) / 2;
        var span = Math.abs(num(p2.x, 0) - num(p1.x, 0));
        var targetZoom = clampVal(1.24 - span / 1150, minZoom, maxZoom);
        centerX += (targetX - centerX) * 0.14;
        zoom += (targetZoom - zoom) * 0.10;
      }
      if (shakeFrames > 0) {
        shakeFrames -= 1;
        shakeSeed = (shakeSeed * 1664525 + 1013904223) >>> 0;
        if (shakeFrames === 0) shakePower = 0;
      }
      if (flashFrames > 0) {
        flashFrames -= 1;
      }
    }

    function getShakeOffset() {
      if (shakeFrames <= 0 || shakePower <= 0) return { x: 0, y: 0 };
      var s1 = ((shakeSeed & 0xff) / 127.5) - 1;
      var s2 = (((shakeSeed >> 8) & 0xff) / 127.5) - 1;
      var falloff = Math.min(1, shakeFrames / 8);
      return { x: s1 * shakePower * falloff, y: s2 * shakePower * 0.7 * falloff };
    }

    function worldToScreen(wx, wy, viewW, viewH, groundScreenY) {
      var off = getShakeOffset();
      var baseGround = num(groundScreenY, viewH * 0.84);
      var scaleBase = Math.max(0.4, Math.min(1.6, viewW / stageWidth));
      var effZoom = scaleBase * zoom;
      var sx = viewW / 2 + (wx - centerX) * effZoom + off.x;
      var sy = baseGround - wy * effZoom + off.y;
      return { x: sx, y: sy, zoom: effZoom };
    }

    function drawSuperOverlay(ctx, viewW, viewH, groundScreenY) {
      if (!ctx || flashFrames <= 0) return;
      var ratio = flashFrames / flashMaxFrames;
      var pt = worldToScreen(flashX, flashY, viewW, viewH, groundScreenY);
      ctx.save();
      ctx.fillStyle = 'rgba(5, 10, 24, ' + (0.62 * ratio).toFixed(3) + ')';
      ctx.fillRect(0, 0, viewW, viewH);
      if (typeof ctx.createRadialGradient === 'function') {
        var grad = ctx.createRadialGradient(pt.x, pt.y, 12, pt.x, pt.y, Math.max(viewW, viewH) * 0.45);
        grad.addColorStop(0, flashColor);
        grad.addColorStop(1, 'rgba(0,0,0,0)');
        ctx.globalAlpha = 0.55 * ratio;
        ctx.fillStyle = grad;
        ctx.fillRect(0, 0, viewW, viewH);
      }
      ctx.restore();
    }

    return {
      update: update,
      shake: shake,
      triggerSuperFlash: triggerSuperFlash,
      worldToScreen: worldToScreen,
      drawSuperOverlay: drawSuperOverlay,
      getState: function () { return { centerX: centerX, zoom: zoom, shakeFrames: shakeFrames, flashFrames: flashFrames }; }
    };
  }

  /**
   * Procedural Canvas 2D FX particle/slash/shockwave/callout manager driven
   * directly by combat-core events[]. Strictly bounded pool prevents leaks.
   */
  function createFxSystem() {
    var MAX_PARTICLES = 256;
    var MAX_RING_FX = 32;
    var MAX_CALLOUTS = 16;

    var particles = [];
    var rings = [];
    var callouts = [];

    function pushParticle(p) {
      particles.push(p);
      if (particles.length > MAX_PARTICLES) particles.shift();
    }

    function pushRing(r) {
      rings.push(r);
      if (rings.length > MAX_RING_FX) rings.shift();
    }

    function pushCallout(c) {
      callouts.push(c);
      if (callouts.length > MAX_CALLOUTS) callouts.shift();
    }

    function spawnBurst(x, y, color, count, speed) {
      for (var i = 0; i < count; i++) {
        var ang = (Math.PI * 2 * i) / count + ((i % 2) * 0.25);
        var spd = speed * (0.55 + ((i * 37) % 10) / 14);
        pushParticle({
          x: x,
          y: y,
          vx: Math.cos(ang) * spd,
          vy: Math.sin(ang) * spd,
          life: 16 + (i % 10),
          maxLife: 26,
          size: 3 + (i % 4),
          color: color || '#ffd166'
        });
      }
    }

    function consumeEvents(events, camera) {
      if (!Array.isArray(events) || events.length === 0) return;
      for (var i = 0; i < events.length; i++) {
        var ev = events[i];
        if (!ev || !ev.type) continue;
        if (ev.type === 'hit') {
          spawnBurst(ev.x, ev.y, ev.color || '#ffd166', ev.knockdown ? 18 : 11, ev.knockdown ? 290 : 210);
          pushRing({ x: ev.x, y: ev.y, r: 10, maxR: ev.knockdown ? 92 : 56, life: 14, maxLife: 14, color: ev.color || '#ffd166', lineWidth: 4 });
          if (camera) camera.shake(ev.knockdown ? 11 : 5, ev.knockdown ? 12 : 6);
          if (ev.isThrow) {
            pushCallout({ x: ev.x, y: ev.y + 42, text: 'THROW!', color: '#ffe066', life: 42, maxLife: 42 });
          }
        } else if (ev.type === 'block') {
          spawnBurst(ev.x, ev.y, '#70d6ff', 7, 130);
          pushRing({ x: ev.x, y: ev.y, r: 8, maxR: 42, life: 10, maxLife: 10, color: '#70d6ff', lineWidth: 3 });
          if (camera) camera.shake(3, 4);
        } else if (ev.type === 'armor') {
          spawnBurst(ev.x, ev.y, '#ff9f1c', 9, 170);
          pushCallout({ x: ev.x, y: ev.y + 44, text: 'ARMOR!', color: '#ff9f1c', life: 36, maxLife: 36 });
          if (camera) camera.shake(5, 6);
        } else if (ev.type === 'throw_tech') {
          pushRing({ x: ev.x, y: ev.y, r: 14, maxR: 110, life: 18, maxLife: 18, color: '#ffffff', lineWidth: 4 });
          pushCallout({ x: ev.x, y: ev.y + 40, text: 'TECH!', color: '#ffffff', life: 44, maxLife: 44 });
          if (camera) camera.shake(6, 7);
        } else if (ev.type === 'projectile_clash') {
          spawnBurst(ev.x, ev.y, '#ffffff', 16, 260);
          pushRing({ x: ev.x, y: ev.y, r: 12, maxR: 84, life: 16, maxLife: 16, color: ev.colorA || '#58b7ff', lineWidth: 4 });
          if (camera) camera.shake(6, 8);
        } else if (ev.type === 'super_flash') {
          if (camera) camera.triggerSuperFlash(ev.x, ev.y, ev.color || '#38b6ff', 22);
          pushRing({ x: ev.x, y: ev.y, r: 18, maxR: 220, life: 22, maxLife: 22, color: ev.color || '#38b6ff', lineWidth: 6 });
          pushCallout({ x: ev.x, y: ev.y + 72, text: ev.skillName || 'SUPER!', color: ev.color || '#38b6ff', life: 56, maxLife: 56 });
        } else if (ev.type === 'skill_start') {
          if (ev.fxType === 'uppercut-flame') {
            spawnBurst(ev.x + (ev.facing || 1) * 28, ev.y + 70, ev.color || '#ff6a2b', 10, 220);
          } else if (ev.fxType === 'dash-afterimage') {
            pushRing({ x: ev.x, y: ev.y + 62, r: 16, maxR: 58, life: 10, maxLife: 10, color: ev.color || '#39d9a9', lineWidth: 3 });
          } else if (ev.category === 'special') {
            pushCallout({ x: ev.x, y: ev.y + 150, text: ev.skillName || '', color: ev.color || '#90e0ef', life: 36, maxLife: 36 });
          }
        } else if (ev.type === 'ko') {
          spawnBurst(ev.x, ev.y, '#ff4d6d', 28, 360);
          pushRing({ x: ev.x, y: ev.y, r: 16, maxR: 260, life: 30, maxLife: 30, color: '#ff4d6d', lineWidth: 7 });
          if (camera) camera.shake(16, 22);
        }
      }
    }

    function update(dtSec) {
      var dt = Math.max(0.001, Math.min(0.05, num(dtSec, 1 / 60)));
      for (var i = particles.length - 1; i >= 0; i--) {
        var p = particles[i];
        p.x += p.vx * dt;
        p.y += p.vy * dt;
        p.vx *= 0.94;
        p.vy *= 0.94;
        p.life -= 1;
        if (p.life <= 0) particles.splice(i, 1);
      }
      for (var j = rings.length - 1; j >= 0; j--) {
        var r = rings[j];
        r.life -= 1;
        if (r.life <= 0) rings.splice(j, 1);
      }
      for (var k = callouts.length - 1; k >= 0; k--) {
        var c = callouts[k];
        c.y += 28 * dt;
        c.life -= 1;
        if (c.life <= 0) callouts.splice(k, 1);
      }
    }

    function drawProjectiles(ctx, projectiles, toScreenFn) {
      if (!ctx || !Array.isArray(projectiles)) return;
      for (var i = 0; i < projectiles.length; i++) {
        var pr = projectiles[i];
        var pt = toScreenFn(pr.x, pr.y);
        var rad = Math.max(8, pr.radius * pt.zoom);
        var color = pr.color || '#58b7ff';
        ctx.save();
        if (pr.style === 'beam') {
          var tailLen = rad * 4.2;
          var dir = pr.facing === -1 ? 1 : -1;
          ctx.fillStyle = color;
          ctx.globalAlpha = 0.85;
          ctx.fillRect(dir < 0 ? pt.x - tailLen : pt.x, pt.y - rad * 0.62, tailLen, rad * 1.24);
          ctx.fillStyle = '#ffffff';
          ctx.fillRect(dir < 0 ? pt.x - tailLen * 0.92 : pt.x, pt.y - rad * 0.28, tailLen * 0.92, rad * 0.56);
        }
        if (typeof ctx.createRadialGradient === 'function') {
          var g = ctx.createRadialGradient(pt.x, pt.y, rad * 0.15, pt.x, pt.y, rad * 1.35);
          g.addColorStop(0, '#ffffff');
          g.addColorStop(0.45, color);
          g.addColorStop(1, 'rgba(0,0,0,0)');
          ctx.globalAlpha = 0.95;
          ctx.fillStyle = g;
          ctx.beginPath();
          ctx.arc(pt.x, pt.y, rad * 1.35, 0, Math.PI * 2);
          ctx.fill();
        } else {
          ctx.fillStyle = color;
          ctx.beginPath();
          ctx.arc(pt.x, pt.y, rad, 0, Math.PI * 2);
          ctx.fill();
        }
        ctx.restore();
      }
    }

    function drawWorld(ctx, toScreenFn) {
      if (!ctx) return;
      ctx.save();
      for (var j = 0; j < rings.length; j++) {
        var r = rings[j];
        var ratio = 1 - (r.life / r.maxLife);
        var rad = r.r + (r.maxR - r.r) * ratio;
        var rp = toScreenFn(r.x, r.y);
        ctx.globalAlpha = Math.max(0, 1 - ratio);
        ctx.strokeStyle = r.color;
        ctx.lineWidth = r.lineWidth * (1 - ratio * 0.6);
        ctx.beginPath();
        ctx.arc(rp.x, rp.y, rad * rp.zoom, 0, Math.PI * 2);
        ctx.stroke();
      }
      for (var i = 0; i < particles.length; i++) {
        var p = particles[i];
        var alpha = Math.max(0, p.life / p.maxLife);
        var pp = toScreenFn(p.x, p.y);
        ctx.globalAlpha = alpha;
        ctx.fillStyle = p.color;
        ctx.fillRect(pp.x - p.size * 0.5, pp.y - p.size * 0.5, p.size, p.size);
      }
      ctx.textAlign = 'center';
      ctx.textBaseline = 'middle';
      for (var k = 0; k < callouts.length; k++) {
        var c = callouts[k];
        if (!c.text) continue;
        var ca = Math.min(1, (c.life / c.maxLife) * 2.2);
        var cp = toScreenFn(c.x, c.y);
        ctx.globalAlpha = ca;
        ctx.font = 'bold 16px system-ui, sans-serif';
        ctx.lineWidth = 4;
        ctx.strokeStyle = 'rgba(0,0,0,0.75)';
        ctx.strokeText(c.text, cp.x, cp.y);
        ctx.fillStyle = c.color;
        ctx.fillText(c.text, cp.x, cp.y);
      }
      ctx.restore();
    }

    function clear() {
      particles.length = 0;
      rings.length = 0;
      callouts.length = 0;
    }

    return {
      consumeEvents: consumeEvents,
      update: update,
      drawProjectiles: drawProjectiles,
      drawWorld: drawWorld,
      clear: clear
    };
  }

  function drawInputHistoryPanel(ctx, x, y, w, history, alignRight) {
    if (!ctx || !Array.isArray(history) || history.length === 0) return;
    var maxRows = 14;
    var start = Math.max(0, history.length - maxRows);
    var rows = history.slice(start).reverse(); // 最新输入显示在顶部
    var rowH = 20;
    var panelH = rows.length * rowH + 10;

    ctx.save();
    ctx.fillStyle = 'rgba(10, 14, 24, 0.70)';
    ctx.fillRect(x, y, w, panelH);
    ctx.strokeStyle = 'rgba(255, 255, 255, 0.14)';
    ctx.lineWidth = 1;
    ctx.strokeRect(x, y, w, panelH);

    ctx.font = '11px monospace';
    ctx.textBaseline = 'middle';

    for (var i = 0; i < rows.length; i++) {
      var item = rows[i];
      var ry = y + 5 + i * rowH + rowH / 2;
      if (item.matchedSkill) {
        ctx.fillStyle = 'rgba(255, 209, 102, 0.20)';
        ctx.fillRect(x + 2, ry - rowH / 2 + 1, w - 4, rowH - 2);
      }

      var curX = alignRight ? (x + w - 8) : (x + 8);
      ctx.textAlign = alignRight ? 'right' : 'left';

      // 帧数
      var frText = String(item.frames || 1) + 'f';
      ctx.fillStyle = '#94a3b8';
      ctx.fillText(frText, curX, ry);
      curX += alignRight ? -30 : 30;

      // 方向箭头
      var arrow = DIR_ARROWS[item.relDir || item.dir || 5] || '●';
      ctx.fillStyle = '#f8fafc';
      ctx.font = 'bold 13px system-ui, sans-serif';
      ctx.fillText(arrow, curX, ry);
      curX += alignRight ? -20 : 20;

      // 彩色按键徽标
      ctx.font = 'bold 9px system-ui, sans-serif';
      ctx.textAlign = 'center';
      var btns = item.buttons || [];
      for (var b = 0; b < btns.length; b++) {
        var btn = btns[b];
        var bx = alignRight ? (curX - 10) : (curX + 10);
        ctx.fillStyle = BUTTON_COLORS[btn] || '#cbd5e1';
        ctx.beginPath();
        ctx.arc(bx, ry, 8, 0, Math.PI * 2);
        ctx.fill();
        ctx.fillStyle = '#090d16';
        ctx.fillText(btn, bx, ry + 0.5);
        curX += alignRight ? -19 : 19;
      }

      // 触发技能名高亮标注
      if (item.matchedSkill) {
        ctx.font = 'bold 10px system-ui, sans-serif';
        ctx.fillStyle = '#ffd166';
        ctx.textAlign = alignRight ? 'right' : 'left';
        ctx.fillText(item.matchedSkill, alignRight ? (curX - 4) : (curX + 4), ry);
      }
      ctx.font = '11px monospace';
    }
    ctx.restore();
  }

  function drawWorldBox(ctx, box, toScreenFn, stroke, fill, lineWidth) {
    if (!box) return null;
    var tl = toScreenFn(box.left, box.top);
    var br = toScreenFn(box.right, box.bottom);
    var x = Math.min(tl.x, br.x);
    var y = Math.min(tl.y, br.y);
    var w = Math.abs(br.x - tl.x);
    var h = Math.abs(br.y - tl.y);
    ctx.fillStyle = fill;
    ctx.fillRect(x, y, w, h);
    ctx.strokeStyle = stroke;
    ctx.lineWidth = lineWidth || 1.5;
    ctx.strokeRect(x, y, w, h);
    return { x: x, y: y, w: w, h: h };
  }

  function drawResizeHandles(ctx, rect) {
    if (!rect) return;
    var xs = [rect.x, rect.x + rect.w / 2, rect.x + rect.w];
    var ys = [rect.y, rect.y + rect.h / 2, rect.y + rect.h];
    var hs = 6;
    var half = hs / 2;
    ctx.fillStyle = '#0f172a';
    ctx.strokeStyle = '#ffffff';
    ctx.lineWidth = 1.5;
    for (var xi = 0; xi < 3; xi++) {
      for (var yi = 0; yi < 3; yi++) {
        if (xi === 1 && yi === 1) continue;
        ctx.fillRect(xs[xi] - half, ys[yi] - half, hs, hs);
        ctx.strokeRect(xs[xi] - half, ys[yi] - half, hs, hs);
      }
    }
  }

  function normalizeDebugBoxOptions(boxOpts) {
    if (boxOpts === false) return null;
    if (boxOpts === undefined || boxOpts === null || boxOpts === true) {
      return {
        showPushbox: true,
        showHurtbox: true,
        showHitbox: true,
        showProjectiles: true,
        showAnchor: false,
        showFrameBorder: false,
        showFrameBadge: true,
        spriteRects: null,
        selectedBox: null
      };
    }
    return {
      showPushbox: boxOpts.showPushbox !== false,
      showHurtbox: boxOpts.showHurtbox !== false,
      showHitbox: boxOpts.showHitbox !== false,
      showProjectiles: boxOpts.showProjectiles !== false,
      showAnchor: !!boxOpts.showAnchor,
      showFrameBorder: !!boxOpts.showFrameBorder,
      showFrameBadge: boxOpts.showFrameBadge !== false,
      spriteRects: boxOpts.spriteRects && typeof boxOpts.spriteRects === 'object' ? boxOpts.spriteRects : null,
      selectedBox: boxOpts.selectedBox && typeof boxOpts.selectedBox === 'object' ? boxOpts.selectedBox : null
    };
  }

  function drawDebugBoxes(ctx, matchState, toScreenFn, boxOpts) {
    if (!ctx || !matchState) return;
    var opts = normalizeDebugBoxOptions(boxOpts);
    if (!opts) return;
    ctx.save();
    [matchState.p1, matchState.p2].forEach(function (f) {
      if (!f || f.enabled === false || !f.boxes) return;
      var sel = opts.selectedBox && opts.selectedBox.slot === f.slot ? opts.selectedBox.kind : '';

      if (opts.showFrameBorder && opts.spriteRects && opts.spriteRects[f.slot]) {
        var sr = opts.spriteRects[f.slot];
        ctx.save();
        if (typeof ctx.setLineDash === 'function') ctx.setLineDash([5, 4]);
        ctx.strokeStyle = 'rgba(148, 163, 184, 0.85)';
        ctx.lineWidth = 1;
        ctx.strokeRect(num(sr.x, 0), num(sr.y, 0), Math.max(0, num(sr.w, 0)), Math.max(0, num(sr.h, 0)));
        if (typeof ctx.setLineDash === 'function') ctx.setLineDash([]);
        ctx.restore();
      }

      if (opts.showPushbox) {
        var pushRect = drawWorldBox(ctx, f.boxes.pushbox, toScreenFn, 'rgba(250, 204, 21, 0.9)', 'rgba(250, 204, 21, 0.10)', sel === 'pushbox' ? 2.5 : 1.5);
        if (sel === 'pushbox') drawResizeHandles(ctx, pushRect);
      }
      if (opts.showHurtbox) {
        var hurtRect = drawWorldBox(ctx, f.boxes.hurtbox, toScreenFn, 'rgba(74, 222, 128, 0.95)', 'rgba(74, 222, 128, 0.14)', sel === 'hurtbox' ? 2.5 : 1.5);
        if (sel === 'hurtbox') drawResizeHandles(ctx, hurtRect);
      }
      if (opts.showHitbox) {
        var hitRect = drawWorldBox(ctx, f.boxes.hitbox, toScreenFn, 'rgba(248, 113, 113, 0.98)', 'rgba(248, 113, 113, 0.25)', sel === 'hitbox' ? 2.5 : 1.5);
        if (sel === 'hitbox') drawResizeHandles(ctx, hitRect);
      }

      if (opts.showAnchor && typeof ctx.moveTo === 'function' && typeof ctx.lineTo === 'function') {
        var anchor = toScreenFn(f.x, f.y);
        ctx.strokeStyle = '#22d3ee';
        ctx.lineWidth = 1.5;
        ctx.beginPath();
        ctx.moveTo(anchor.x - 16, anchor.y);
        ctx.lineTo(anchor.x + 16, anchor.y);
        ctx.moveTo(anchor.x, anchor.y - 10);
        ctx.lineTo(anchor.x, anchor.y + 10);
        ctx.stroke();
      }

      if (opts.showFrameBadge) {
        // 角色头顶实时帧态徽标
        var head = toScreenFn(f.x, f.y + (f.boxes.hurtbox ? (f.boxes.hurtbox.top - f.y) + 22 : 168));
        var badge = f.state;
        if (f.movePhase) {
          badge = f.movePhase.toUpperCase() + ' ' + f.moveFrame + '/' + f.moveTotal + (f.armorActive ? ' ARMOR' : '');
        } else if (f.invulnFrames > 0 || f.invulnActive) {
          badge = 'INVULN ' + (f.invulnFrames || 0) + 'f';
        } else if (f.armorActive) {
          badge = 'ARMOR';
        }
        ctx.font = 'bold 10px monospace';
        ctx.textAlign = 'center';
        var measuredW = typeof ctx.measureText === 'function' ? ctx.measureText(badge).width : (badge.length * 6.5);
        var pillW = Math.max(92, Math.ceil(measuredW + 14));
        ctx.fillStyle = 'rgba(0,0,0,0.72)';
        ctx.fillRect(head.x - pillW / 2, head.y - 8, pillW, 16);
        ctx.fillStyle = f.armorActive ? '#ff9f1c' : (f.movePhase === 'active' ? '#f87171' : (f.movePhase === 'startup' ? '#facc15' : '#e2e8f0'));
        ctx.fillText(badge, head.x, head.y + 3);
      }
    });

    if (opts.showProjectiles) {
      var projs = matchState.projectiles || [];
      for (var i = 0; i < projs.length; i++) {
        var pr = projs[i];
        var pt = toScreenFn(pr.x, pr.y);
        ctx.strokeStyle = 'rgba(248, 113, 113, 0.95)';
        ctx.fillStyle = 'rgba(248, 113, 113, 0.20)';
        ctx.beginPath();
        ctx.arc(pt.x, pt.y, pr.radius * pt.zoom, 0, Math.PI * 2);
        ctx.fill();
        ctx.stroke();
      }
    }
    ctx.restore();
  }

  /**
   * Renders the full arcade fighting HUD: health bars with lag damage drain,
   * round win pips, timer, combo popups, super meter with ready pulse,
   * optional input history columns, and optional box debug overlay.
   */
  function drawFighterHUD(ctx, viewW, viewH, matchState, opts) {
    if (!ctx || !matchState) return;
    opts = opts || {};
    var p1 = matchState.p1;
    var p2 = matchState.p2;
    if (!p1 || !p2) return;

    ctx.save();
    var padX = Math.max(18, Math.round(viewW * 0.03));
    var topY = 18;
    var timerW = 68;
    var barH = 22;
    var barW = Math.max(120, Math.floor((viewW - padX * 2 - timerW - 24) / 2));

    // 中央计时器与回合数
    var cx = viewW / 2;
    ctx.fillStyle = 'rgba(10, 14, 26, 0.85)';
    ctx.fillRect(cx - timerW / 2, topY - 4, timerW, 42);
    ctx.strokeStyle = 'rgba(255, 255, 255, 0.28)';
    ctx.lineWidth = 1.5;
    ctx.strokeRect(cx - timerW / 2, topY - 4, timerW, 42);
    ctx.fillStyle = matchState.mode === 'training' ? '#38bdf8' : '#f8fafc';
    ctx.font = 'bold 24px monospace';
    ctx.textAlign = 'center';
    ctx.textBaseline = 'middle';
    ctx.fillText(matchState.mode === 'training' ? '∞' : String(Math.max(0, matchState.timerSec || 0)), cx, topY + 14);
    ctx.font = 'bold 9px system-ui, sans-serif';
    ctx.fillStyle = '#94a3b8';
    ctx.fillText('R' + (matchState.round || 1), cx, topY + 32);

    // 顶部 P1 / P2 血条（含滞后红血）
    var drawHpBar = function (f, x, alignRight) {
      var hpRatio = clampVal(f.hp / Math.max(1, f.maxHp), 0, 1);
      var lagRatio = clampVal(f.damageLagHp / Math.max(1, f.maxHp), 0, 1);
      ctx.fillStyle = 'rgba(15, 23, 42, 0.82)';
      ctx.fillRect(x, topY, barW, barH);
      // 滞后红血
      ctx.fillStyle = '#ef4444';
      var lagW = barW * lagRatio;
      ctx.fillRect(alignRight ? x + (barW - lagW) : x, topY + 2, lagW, barH - 4);
      // 当前血量
      var hpW = barW * hpRatio;
      ctx.fillStyle = hpRatio > 0.3 ? (alignRight ? '#38bdf8' : '#22c55e') : '#f59e0b';
      ctx.fillRect(alignRight ? x + (barW - hpW) : x, topY + 2, hpW, barH - 4);
      ctx.strokeStyle = 'rgba(255, 255, 255, 0.45)';
      ctx.lineWidth = 1.5;
      ctx.strokeRect(x, topY, barW, barH);

      // 角色名 + 原型徽标
      ctx.font = 'bold 12px system-ui, sans-serif';
      ctx.fillStyle = '#f8fafc';
      ctx.textAlign = alignRight ? 'right' : 'left';
      ctx.fillText((f.name || f.slot.toUpperCase()) + '  [' + (f.archetype || 'shoto').toUpperCase() + ']', alignRight ? (x + barW) : x, topY + barH + 13);

      // 胜点圆灯
      var need = Math.max(1, matchState.roundsToWin || 2);
      for (var w = 0; w < need; w++) {
        var px = alignRight ? (x + 8 + w * 14) : (x + barW - 8 - w * 14);
        var py = topY + barH + 13;
        ctx.beginPath();
        ctx.arc(px, py, 4.5, 0, Math.PI * 2);
        ctx.fillStyle = w < (f.roundWins || 0) ? '#ffd166' : 'rgba(255,255,255,0.18)';
        ctx.fill();
        ctx.strokeStyle = 'rgba(255,255,255,0.45)';
        ctx.lineWidth = 1;
        ctx.stroke();
      }
    };
    drawHpBar(p1, padX, true);
    drawHpBar(p2, viewW - padX - barW, false);

    // 连击数弹出
    if (p1.comboDisplay >= 2) {
      ctx.font = 'bold 26px system-ui, sans-serif';
      ctx.textAlign = 'left';
      ctx.fillStyle = '#ffd166';
      ctx.strokeStyle = 'rgba(0,0,0,0.8)';
      ctx.lineWidth = 4;
      var c1 = p1.comboDisplay + ' HITS!';
      ctx.strokeText(c1, padX + 8, topY + 82);
      ctx.fillText(c1, padX + 8, topY + 82);
    }
    if (p2.comboDisplay >= 2) {
      ctx.font = 'bold 26px system-ui, sans-serif';
      ctx.textAlign = 'right';
      ctx.fillStyle = '#ffd166';
      ctx.strokeStyle = 'rgba(0,0,0,0.8)';
      ctx.lineWidth = 4;
      var c2 = p2.comboDisplay + ' HITS!';
      ctx.strokeText(c2, viewW - padX - 8, topY + 82);
      ctx.fillText(c2, viewW - padX - 8, topY + 82);
    }

    // 底部气槽（满 100 亮起 SUPER READY 脉动高亮）
    var mW = Math.min(280, Math.floor(viewW * 0.28));
    var mH = 14;
    var mY = viewH - 28;
    var pulse = 0.55 + 0.45 * Math.sin((matchState.frame || 0) * 0.18);
    var drawMeter = function (f, x, alignRight) {
      var ratio = clampVal(f.meter / Math.max(1, f.maxMeter), 0, 1);
      var ready = f.meter >= f.maxMeter;
      ctx.fillStyle = 'rgba(10, 14, 24, 0.85)';
      ctx.fillRect(x, mY, mW, mH);
      var fw = mW * ratio;
      ctx.fillStyle = ready ? ('rgba(255, 209, 102, ' + (0.7 + 0.3 * pulse).toFixed(2) + ')') : '#38bdf8';
      ctx.fillRect(alignRight ? (x + mW - fw) : x, mY + 2, fw, mH - 4);
      ctx.strokeStyle = ready ? '#ffd166' : 'rgba(255,255,255,0.4)';
      ctx.lineWidth = ready ? 2 : 1;
      ctx.strokeRect(x, mY, mW, mH);

      ctx.font = 'bold 10px monospace';
      ctx.textAlign = alignRight ? 'right' : 'left';
      ctx.fillStyle = ready ? '#ffd166' : '#cbd5e1';
      ctx.fillText(ready ? 'SUPER READY (' + Math.floor(f.meter) + ')' : ('METER ' + Math.floor(f.meter) + '/' + Math.floor(f.maxMeter)), alignRight ? (x + mW) : x, mY - 7);
    };
    drawMeter(p1, padX, false);
    drawMeter(p2, viewW - padX - mW, true);

    // 输入序列历史面板（默认开）
    if (opts.showInputHistory !== false) {
      var panelW = Math.min(200, Math.max(142, Math.floor(viewW * 0.18)));
      drawInputHistoryPanel(ctx, padX, topY + 62, panelW, p1.inputHistory || [], false);
      if (p2.enabled !== false) {
        drawInputHistoryPanel(ctx, viewW - padX - panelW, topY + 62, panelW, p2.inputHistory || [], true);
      } else {
        ctx.font = 'bold 10px monospace';
        ctx.textAlign = 'right';
        ctx.fillStyle = 'rgba(148, 163, 184, 0.85)';
        ctx.fillText('DUMMY OFF', viewW - padX, topY + 62);
      }
    }

    // 判定框调试层
    if (opts.showBoxes && typeof opts.toScreen === 'function') {
      drawDebugBoxes(ctx, matchState, opts.toScreen, opts.showBoxes === true ? undefined : opts.showBoxes);
    }

    // KO / 胜利提示横幅
    if (matchState.phase === 'round_end' || matchState.phase === 'match_end') {
      var banner = matchState.phase === 'match_end'
        ? (matchState.winner === 'draw' ? 'DRAW!' : ((matchState.winner === 'p1' ? p1.name : p2.name) + ' WINS!'))
        : 'K.O.!';
      ctx.font = 'bold 48px system-ui, sans-serif';
      ctx.textAlign = 'center';
      ctx.textBaseline = 'middle';
      ctx.lineWidth = 8;
      ctx.strokeStyle = 'rgba(0,0,0,0.82)';
      ctx.strokeText(banner, viewW / 2, viewH * 0.42);
      ctx.fillStyle = '#ffd166';
      ctx.fillText(banner, viewW / 2, viewH * 0.42);
    }

    ctx.restore();
  }

  // ===================== 2.5D 清版横版闯关舞台与 HUD =====================

  /**
   * Procedurally paints a multi-layer parallax arcade street stage and a
   * clear playable depth belt (minZ..maxZ) with zero external image assets.
   */
  function drawBeltStageBackground(ctx, camX, viewW, viewH, groundBand) {
    if (!ctx) return;
    groundBand = groundBand || {};
    var topY = num(groundBand.topY, Math.round(viewH * 0.56));
    var bottomY = num(groundBand.bottomY, Math.round(viewH * 0.90));
    var cx = num(camX, 0);

    ctx.save();
    // 1. 夜空渐变
    var sky = ctx.createLinearGradient(0, 0, 0, topY);
    sky.addColorStop(0, '#070b18');
    sky.addColorStop(0.55, '#152344');
    sky.addColorStop(1, '#2a3763');
    ctx.fillStyle = sky;
    ctx.fillRect(0, 0, viewW, topY);

    // 远景天际线剪影（0.22x 视差）
    var farShift = -(cx * 0.22);
    ctx.fillStyle = '#0d172e';
    var startFar = Math.floor(-farShift / 120) - 2;
    for (var i = startFar; i < startFar + Math.ceil(viewW / 120) + 4; i++) {
      var fx = farShift + i * 120;
      var fh = 76 + (((i * 73) & 127) % 88);
      ctx.fillRect(fx, topY - fh, 102, fh);
    }

    // 中景街铺与灯柱（0.58x 视差）
    var midShift = -(cx * 0.58);
    var startMid = Math.floor(-midShift / 220) - 1;
    for (var m = startMid; m < startMid + Math.ceil(viewW / 220) + 3; m++) {
      var mx = midShift + m * 220;
      var mh = 92 + ((Math.abs(m * 31) % 3) * 24);
      ctx.fillStyle = (m & 1) === 0 ? '#1b2742' : '#212d4a';
      ctx.fillRect(mx, topY - mh, 186, mh);
      // 霓虹店招
      var neonColors = ['#38bdf8', '#f472b6', '#facc15', '#34d399'];
      ctx.fillStyle = neonColors[Math.abs(m) % neonColors.length];
      ctx.globalAlpha = 0.72;
      ctx.fillRect(mx + 22, topY - mh + 18, 86, 12);
      ctx.globalAlpha = 1;
      // 橱窗光
      ctx.fillStyle = 'rgba(250, 204, 21, 0.16)';
      ctx.fillRect(mx + 18, topY - 46, 62, 34);
      ctx.fillRect(mx + 96, topY - 46, 68, 34);
      // 街灯
      ctx.fillStyle = '#475569';
      ctx.fillRect(mx + 196, topY - 128, 6, 128);
      ctx.fillStyle = '#fef08a';
      ctx.beginPath();
      ctx.arc(mx + 199, topY - 130, 7, 0, Math.PI * 2);
      ctx.fill();
    }

    // 2. 人行道路缘与护栏
    ctx.fillStyle = '#334155';
    ctx.fillRect(0, topY - 14, viewW, 14);
    ctx.strokeStyle = 'rgba(56, 189, 248, 0.45)';
    ctx.lineWidth = 2;
    ctx.beginPath();
    ctx.moveTo(0, topY);
    ctx.lineTo(viewW, topY);
    ctx.stroke();

    // 3. 2.5D 可行走纵深地面带
    var road = ctx.createLinearGradient(0, topY, 0, viewH);
    road.addColorStop(0, '#1e293b');
    road.addColorStop(0.76, '#141c2f');
    road.addColorStop(1, '#090d18');
    ctx.fillStyle = road;
    ctx.fillRect(0, topY, viewW, viewH - topY);

    // 纵深辅助横线（凸显 minZ..maxZ 活动带）
    ctx.strokeStyle = 'rgba(148, 163, 184, 0.14)';
    ctx.lineWidth = 1;
    for (var l = 1; l <= 3; l++) {
      var ly = topY + ((bottomY - topY) * l) / 4;
      ctx.beginPath();
      ctx.moveTo(0, ly);
      ctx.lineTo(viewW, ly);
      ctx.stroke();
    }

    // 滚动路面虚线
    ctx.fillStyle = 'rgba(250, 204, 21, 0.32)';
    var dashY = Math.round((topY + bottomY) / 2);
    var dashOffset = -(((cx * 1.0) % 120 + 120) % 120);
    for (var dx = dashOffset - 120; dx < viewW + 120; dx += 120) {
      ctx.fillRect(dx, dashY - 3, 62, 6);
    }

    // 底部纵深界标线
    ctx.strokeStyle = 'rgba(56, 189, 248, 0.35)';
    ctx.lineWidth = 2;
    ctx.beginPath();
    ctx.moveTo(0, bottomY);
    ctx.lineTo(viewW, bottomY);
    ctx.stroke();

    // 若当前处于锁屏区域，左右边界绘制淡淡的能量警戒光柱
    if (groundBand.zoneLocked) {
      ctx.fillStyle = 'rgba(248, 113, 113, 0.22)';
      ctx.fillRect(0, topY, 6, bottomY - topY);
      ctx.fillRect(viewW - 6, topY, 6, bottomY - topY);
    }

    ctx.restore();
  }

  function drawProceduralBrawlerActor(ctx, pt, actor, scale, timeSec) {
    var z = scale;
    var facing = actor.facing === -1 ? -1 : 1;
    var isBoss = actor.role === 'boss';
    var isElite = actor.role === 'elite';
    var color = actor.team === 'player'
      ? '#38bdf8'
      : (isBoss ? '#ef4444' : (isElite ? '#f59e0b' : '#a855f7'));
    var h = (isBoss ? 156 : (isElite ? 128 : 114)) * z;
    var w = (isBoss ? 84 : (isElite ? 62 : 52)) * z;
    var bob = actor.state === 'idle' ? Math.sin(timeSec * 6) * 2.5 * z : 0;
    ctx.save();
    ctx.translate(pt.x, pt.y);
    ctx.scale(facing, 1);
    ctx.globalAlpha = actor.state === 'ko' ? 0.55 : 1;
    ctx.fillStyle = actor.flashFrames > 0 ? '#ffffff' : color;
    ctx.strokeStyle = '#090d18';
    ctx.lineWidth = Math.max(1.5, 2.2 * z);
    ctx.fillRect(-w / 2, -h + bob, w, h);
    ctx.strokeRect(-w / 2, -h + bob, w, h);
    ctx.fillStyle = '#090d18';
    ctx.fillRect(-w * 0.14, -h * 0.82 + bob, w * 0.56, h * 0.16);
    ctx.fillStyle = '#f8fafc';
    ctx.fillRect(w * 0.10, -h * 0.78 + bob, w * 0.18, h * 0.08);
    if (actor.state === 'attack' && actor.movePhase === 'active') {
      ctx.fillStyle = '#ffd166';
      ctx.beginPath();
      ctx.arc(w * 0.72, -h * 0.54 + bob, 14 * z, 0, Math.PI * 2);
      ctx.fill();
    }
    ctx.restore();
  }

  /**
   * Renders a full 2.5D belt-scroller frame: background, depth-sorted shadows,
   * pickups, actors, projectiles, FX, overhead enemy HP bars, player/boss HUD,
   * flashing GO -> sign, optional input history, and zDepth debug layer.
   */
  function drawBrawlerScene(ctx, sessionState, opts) {
    if (!ctx || !sessionState) return;
    opts = opts || {};
    var viewW = Math.max(320, num(opts.viewW, 960));
    var viewH = Math.max(240, num(opts.viewH, 540));
    var worldViewW = Math.max(480, num(sessionState.viewWidth, 1280));
    var scale = viewW / worldViewW;
    var topY = num(opts.groundTopY, Math.round(viewH * 0.56));
    var bottomY = num(opts.groundBottomY, Math.round(viewH * 0.90));
    var minZ = num(sessionState.minZ, 0);
    var maxZ = Math.max(minZ + 1, num(sessionState.maxZ, 180));
    var camX = num(sessionState.camX, 0);
    var timeSec = num(opts.timeSec, (sessionState.frame || 0) / 60);

    function toBeltScreen(wx, wy, wz) {
      var zRatio = clampVal((num(wz, minZ) - minZ) / (maxZ - minZ), 0, 1);
      var gy = topY + zRatio * (bottomY - topY);
      return {
        x: (num(wx, 0) - camX) * scale,
        y: gy - num(wy, 0) * scale,
        groundY: gy,
        zoom: scale
      };
    }

    drawBeltStageBackground(ctx, camX * scale, viewW, viewH, {
      topY: topY,
      bottomY: bottomY,
      minZ: minZ,
      maxZ: maxZ,
      zoneLocked: sessionState.zoneLocked
    });

    // 超闪背景暗化
    if (sessionState.superFlashFrames > 0) {
      ctx.save();
      ctx.fillStyle = 'rgba(5, 10, 24, 0.50)';
      ctx.fillRect(0, 0, viewW, viewH);
      ctx.restore();
    }

    // 1. 收集并按 z ASC 稳定排序实体与道具
    var renderItems = [];
    var pickups = Array.isArray(sessionState.pickups) ? sessionState.pickups : [];
    for (var p = 0; p < pickups.length; p++) {
      renderItems.push({ kind: 'pickup', z: num(pickups[p].z, 0), data: pickups[p] });
    }
    var actors = Array.isArray(sessionState.actors) ? sessionState.actors : [];
    for (var a = 0; a < actors.length; a++) {
      renderItems.push({ kind: 'actor', z: num(actors[a].z, 0), data: actors[a] });
    }
    renderItems.sort(function (u, v) {
      if (u.z !== v.z) return u.z - v.z;
      if (u.kind !== v.kind) return u.kind === 'pickup' ? -1 : 1;
      return String(u.data.id || '') < String(v.data.id || '') ? -1 : 1;
    });

    // 先画脚底阴影与可选 zDepth 纵深调试带
    for (var s = 0; s < renderItems.length; s++) {
      var item = renderItems[s];
      var spt = toBeltScreen(item.data.x, item.data.y, item.data.z);
      if (item.kind === 'pickup') {
        drawGroundShadow(ctx, spt.x, spt.groundY, 18 * scale, item.data.y * scale, { maxHeight: 160 * scale, alpha: 0.25 });
      } else {
        var rBase = (item.data.role === 'boss' ? 54 : 38) * scale;
        drawGroundShadow(ctx, spt.x, spt.groundY, rBase, item.data.y * scale, { maxHeight: 280 * scale, alpha: 0.32 });
        if (opts.showBoxes) {
          var zBand = num(item.data.zDepthDefault, 28);
          var zTop = toBeltScreen(item.data.x, 0, item.data.z - zBand).groundY;
          var zBot = toBeltScreen(item.data.x, 0, item.data.z + zBand).groundY;
          ctx.save();
          ctx.fillStyle = item.data.team === 'player' ? 'rgba(56, 189, 248, 0.16)' : 'rgba(248, 113, 113, 0.14)';
          ctx.strokeStyle = item.data.team === 'player' ? 'rgba(56, 189, 248, 0.6)' : 'rgba(248, 113, 113, 0.5)';
          ctx.lineWidth = 1;
          ctx.fillRect(spt.x - 42 * scale, zTop, 84 * scale, Math.max(4, zBot - zTop));
          ctx.strokeRect(spt.x - 42 * scale, zTop, 84 * scale, Math.max(4, zBot - zTop));
          ctx.restore();
        }
      }
    }

    // 2. 按 z 顺序绘制道具、角色与敌人头顶小血条
    for (var i = 0; i < renderItems.length; i++) {
      var ri = renderItems[i];
      var pt = toBeltScreen(ri.data.x, ri.data.y, ri.data.z);
      if (ri.kind === 'pickup') {
        var pk = ri.data;
        var bob = Math.sin(timeSec * 5 + i) * 4 * scale;
        ctx.save();
        ctx.fillStyle = pk.kind === 'heal' ? '#22c55e' : '#38bdf8';
        ctx.strokeStyle = '#ffffff';
        ctx.lineWidth = 2;
        ctx.beginPath();
        ctx.arc(pt.x, pt.y - 16 * scale + bob, 12 * scale, 0, Math.PI * 2);
        ctx.fill();
        ctx.stroke();
        ctx.fillStyle = '#090d18';
        ctx.font = 'bold ' + Math.max(9, Math.round(12 * scale)) + 'px system-ui, sans-serif';
        ctx.textAlign = 'center';
        ctx.textBaseline = 'middle';
        ctx.fillText(pk.kind === 'heal' ? '+' : 'E', pt.x, pt.y - 15 * scale + bob);
        ctx.restore();
      } else {
        var act = ri.data;
        if (typeof opts.drawActor === 'function') {
          opts.drawActor(ctx, act, pt, scale);
        } else {
          drawProceduralBrawlerActor(ctx, pt, act, scale, timeSec);
        }

        // 判定框调试层
        if (opts.showBoxes && act.boxes) {
          var toLocalScreen = function (wx, wy) { return toBeltScreen(wx, wy, act.z); };
          drawWorldBox(ctx, act.boxes.pushbox, toLocalScreen, 'rgba(250, 204, 21, 0.85)', 'rgba(250, 204, 21, 0.08)');
          drawWorldBox(ctx, act.boxes.hurtbox, toLocalScreen, 'rgba(74, 222, 128, 0.92)', 'rgba(74, 222, 128, 0.12)');
          drawWorldBox(ctx, act.boxes.hitbox, toLocalScreen, 'rgba(248, 113, 113, 0.95)', 'rgba(248, 113, 113, 0.25)');
        }

        // 杂兵与精英头顶紧凑小血条
        if (act.team === 'enemy' && act.role !== 'boss' && act.hp > 0) {
          var bw = (act.role === 'elite' ? 68 : 54) * scale;
          var bh = 6;
          var topHead = pt.y - (act.role === 'elite' ? 142 : 128) * scale;
          var ratio = clampVal(act.hp / Math.max(1, act.maxHp), 0, 1);
          var lagRatio = clampVal(act.damageLagHp / Math.max(1, act.maxHp), 0, 1);
          ctx.fillStyle = 'rgba(10, 14, 24, 0.85)';
          ctx.fillRect(pt.x - bw / 2, topHead, bw, bh);
          ctx.fillStyle = '#ef4444';
          ctx.fillRect(pt.x - bw / 2, topHead + 1, bw * lagRatio, bh - 2);
          ctx.fillStyle = act.role === 'elite' ? '#f59e0b' : '#fb7185';
          ctx.fillRect(pt.x - bw / 2, topHead + 1, bw * ratio, bh - 2);
        }
      }
    }

    // 3. 飞行道具与特效
    var projectiles = Array.isArray(sessionState.projectiles) ? sessionState.projectiles : [];
    for (var prIdx = 0; prIdx < projectiles.length; prIdx++) {
      var pr = projectiles[prIdx];
      var ppt = toBeltScreen(pr.x, pr.y, pr.z);
      var rad = Math.max(7, num(pr.radius, 20) * scale);
      ctx.save();
      ctx.fillStyle = pr.color || '#58b7ff';
      ctx.beginPath();
      ctx.arc(ppt.x, ppt.y, rad, 0, Math.PI * 2);
      ctx.fill();
      ctx.fillStyle = '#ffffff';
      ctx.beginPath();
      ctx.arc(ppt.x, ppt.y, rad * 0.45, 0, Math.PI * 2);
      ctx.fill();
      ctx.restore();
    }

    if (opts.fx && typeof opts.fx.drawWorld === 'function') {
      var baseZ = (minZ + maxZ) / 2;
      opts.fx.drawWorld(ctx, function (wx, wy) { return toBeltScreen(wx, wy, baseZ); });
    }

    // 4. 顶部玩家血/气/分数/连击/区域 HUD
    var player = sessionState.player;
    ctx.save();
    var padX = 16;
    if (player) {
      var pBarW = Math.min(260, Math.floor(viewW * 0.28));
      var pHpRatio = clampVal(player.hp / Math.max(1, player.maxHp), 0, 1);
      var pLagRatio = clampVal(player.damageLagHp / Math.max(1, player.maxHp), 0, 1);
      ctx.fillStyle = 'rgba(10, 14, 24, 0.85)';
      ctx.fillRect(padX, 14, pBarW, 18);
      ctx.fillStyle = '#ef4444';
      ctx.fillRect(padX, 16, pBarW * pLagRatio, 14);
      ctx.fillStyle = pHpRatio > 0.3 ? '#22c55e' : '#f59e0b';
      ctx.fillRect(padX, 16, pBarW * pHpRatio, 14);
      ctx.strokeStyle = 'rgba(255,255,255,0.45)';
      ctx.lineWidth = 1.5;
      ctx.strokeRect(padX, 14, pBarW, 18);

      // 气槽
      var mBarW = Math.round(pBarW * 0.78);
      var mRatio = clampVal(player.meter / Math.max(1, player.maxMeter), 0, 1);
      ctx.fillStyle = 'rgba(10, 14, 24, 0.85)';
      ctx.fillRect(padX, 36, mBarW, 10);
      ctx.fillStyle = player.meter >= 25 ? '#38bdf8' : '#64748b';
      ctx.fillRect(padX, 38, mBarW * mRatio, 6);

      ctx.font = 'bold 11px system-ui, sans-serif';
      ctx.fillStyle = '#f8fafc';
      ctx.textAlign = 'left';
      ctx.textBaseline = 'top';
      ctx.fillText(player.name + '  HP ' + player.hp + '/' + player.maxHp + '  SP ' + Math.floor(player.meter), padX, 50);

      // 可选左侧输入历史
      if (opts.showInputHistory) {
        drawInputHistoryPanel(ctx, padX, 72, Math.min(185, Math.floor(viewW * 0.22)), player.inputHistory || [], false);
      }

      // 连击弹出
      if (player.comboDisplay >= 2) {
        ctx.font = 'bold 26px system-ui, sans-serif';
        ctx.textAlign = 'right';
        ctx.fillStyle = '#ffd166';
        ctx.strokeStyle = 'rgba(0,0,0,0.8)';
        ctx.lineWidth = 4;
        var ct = player.comboDisplay + ' HITS!';
        ctx.strokeText(ct, viewW - padX, 76);
        ctx.fillText(ct, viewW - padX, 76);
      }
    }

    // 顶部右侧分数 / 区域
    ctx.textAlign = 'right';
    ctx.textBaseline = 'top';
    ctx.font = 'bold 15px monospace';
    ctx.fillStyle = '#fde68a';
    ctx.fillText('SCORE ' + String(sessionState.score || 0).padStart(6, '0'), viewW - padX, 14);
    ctx.font = 'bold 11px system-ui, sans-serif';
    ctx.fillStyle = '#cbd5e1';
    var zLabel = sessionState.zonesTotal > 0
      ? ('ZONE ' + Math.min(sessionState.zonesCleared + (sessionState.zoneLocked ? 1 : 0), sessionState.zonesTotal) + '/' + sessionState.zonesTotal)
      : ('KO ' + (sessionState.kills || 0));
    ctx.fillText(zLabel + '  ·  KO ' + (sessionState.kills || 0), viewW - padX, 34);

    // 清区前进 GO -> 提示
    if (sessionState.showGoArrow) {
      var blink = Math.sin((sessionState.frame || 0) * 0.16) > -0.2;
      if (blink) {
        ctx.fillStyle = 'rgba(15, 23, 42, 0.85)';
        ctx.fillRect(viewW - 118, viewH * 0.30 - 18, 96, 36);
        ctx.strokeStyle = '#ffd166';
        ctx.lineWidth = 2;
        ctx.strokeRect(viewW - 118, viewH * 0.30 - 18, 96, 36);
        ctx.fillStyle = '#ffd166';
        ctx.font = 'bold 20px system-ui, sans-serif';
        ctx.textAlign = 'center';
        ctx.textBaseline = 'middle';
        ctx.fillText('GO →', viewW - 70, viewH * 0.30);
      }
    }

    // 底部 Boss 大血条
    var boss = sessionState.boss;
    if (boss && boss.hp > 0) {
      var bbW = Math.min(540, Math.round(viewW * 0.62));
      var bbH = 18;
      var bbX = Math.round((viewW - bbW) / 2);
      var bbY = viewH - 36;
      var bRatio = clampVal(boss.hp / Math.max(1, boss.maxHp), 0, 1);
      var bLag = clampVal(boss.damageLagHp / Math.max(1, boss.maxHp), 0, 1);
      ctx.fillStyle = 'rgba(10, 14, 24, 0.88)';
      ctx.fillRect(bbX, bbY, bbW, bbH);
      ctx.fillStyle = '#facc15';
      ctx.fillRect(bbX + 2, bbY + 2, (bbW - 4) * bLag, bbH - 4);
      ctx.fillStyle = boss.bossPhase >= 2 ? '#dc2626' : '#f97316';
      ctx.fillRect(bbX + 2, bbY + 2, (bbW - 4) * bRatio, bbH - 4);
      ctx.strokeStyle = boss.bossPhase >= 2 ? '#fca5a5' : 'rgba(255,255,255,0.5)';
      ctx.lineWidth = 2;
      ctx.strokeRect(bbX, bbY, bbW, bbH);
      ctx.font = 'bold 12px system-ui, sans-serif';
      ctx.fillStyle = '#f8fafc';
      ctx.textAlign = 'center';
      ctx.textBaseline = 'bottom';
      ctx.fillText('BOSS · ' + boss.name + (boss.bossPhase >= 2 ? ' [狂暴 PHASE 2]' : '') + '  ' + boss.hp + '/' + boss.maxHp, viewW / 2, bbY - 4);
    }

    ctx.restore();
    return { toBeltScreen: toBeltScreen, scale: scale };
  }

  return {
    drawPetFrame: drawPetFrame,
    drawGroundShadow: drawGroundShadow,
    createStageCamera: createStageCamera,
    createFxSystem: createFxSystem,
    drawFighterHUD: drawFighterHUD,
    drawDebugBoxes: drawDebugBoxes,
    drawBeltStageBackground: drawBeltStageBackground,
    drawBrawlerScene: drawBrawlerScene
  };
});
