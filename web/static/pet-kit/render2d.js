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

  function drawWorldBox(ctx, box, toScreenFn, stroke, fill) {
    if (!box) return;
    var tl = toScreenFn(box.left, box.top);
    var br = toScreenFn(box.right, box.bottom);
    var x = Math.min(tl.x, br.x);
    var y = Math.min(tl.y, br.y);
    var w = Math.abs(br.x - tl.x);
    var h = Math.abs(br.y - tl.y);
    ctx.fillStyle = fill;
    ctx.fillRect(x, y, w, h);
    ctx.strokeStyle = stroke;
    ctx.lineWidth = 1.5;
    ctx.strokeRect(x, y, w, h);
  }

  function drawDebugBoxes(ctx, matchState, toScreenFn) {
    if (!ctx || !matchState) return;
    ctx.save();
    [matchState.p1, matchState.p2].forEach(function (f) {
      if (!f || !f.boxes) return;
      drawWorldBox(ctx, f.boxes.pushbox, toScreenFn, 'rgba(250, 204, 21, 0.9)', 'rgba(250, 204, 21, 0.10)');
      drawWorldBox(ctx, f.boxes.hurtbox, toScreenFn, 'rgba(74, 222, 128, 0.95)', 'rgba(74, 222, 128, 0.14)');
      drawWorldBox(ctx, f.boxes.hitbox, toScreenFn, 'rgba(248, 113, 113, 0.98)', 'rgba(248, 113, 113, 0.25)');

      // 角色头顶实时帧态徽标
      var head = toScreenFn(f.x, f.y + (f.boxes.hurtbox ? (f.boxes.hurtbox.top - f.y) + 22 : 168));
      var badge = f.state;
      if (f.movePhase) {
        badge = f.movePhase.toUpperCase() + ' ' + f.moveFrame + '/' + f.moveTotal;
      } else if (f.invulnFrames > 0) {
        badge = 'INVULN ' + f.invulnFrames + 'f';
      }
      ctx.font = 'bold 10px monospace';
      ctx.textAlign = 'center';
      ctx.fillStyle = 'rgba(0,0,0,0.72)';
      ctx.fillRect(head.x - 46, head.y - 8, 92, 16);
      ctx.fillStyle = f.movePhase === 'active' ? '#f87171' : (f.movePhase === 'startup' ? '#facc15' : '#e2e8f0');
      ctx.fillText(badge, head.x, head.y + 3);
    });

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
      drawInputHistoryPanel(ctx, viewW - padX - panelW, topY + 62, panelW, p2.inputHistory || [], true);
    }

    // 判定框调试层
    if (opts.showBoxes && typeof opts.toScreen === 'function') {
      drawDebugBoxes(ctx, matchState, opts.toScreen);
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

  return {
    drawPetFrame: drawPetFrame,
    drawGroundShadow: drawGroundShadow,
    createStageCamera: createStageCamera,
    createFxSystem: createFxSystem,
    drawFighterHUD: drawFighterHUD,
    drawDebugBoxes: drawDebugBoxes
  };
});
