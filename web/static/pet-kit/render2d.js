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

  return {
    drawPetFrame: drawPetFrame,
    drawGroundShadow: drawGroundShadow
  };
});
