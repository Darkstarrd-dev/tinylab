// gallery-fullscreen.js — Gallery image navigation, autoplay, fullscreen, and keyboard handlers.

'use strict';

// ---------- controls --------------------------------------------
function goPrev() {
  if (!galleryState.items.length) return;
  setActive(galleryState.index - 1);
}

function goNext() {
  if (!galleryState.items.length) return;
  setActive(galleryState.index + 1);
}

// Local non-configurable bindings shared between Gallery keydown handlers and ShortcutHints.
// 全屏视频模式下 ArrowUp/ArrowDown 仍保留音量微调习惯，同时提供 PageUp/PageDown、
// Shift+ArrowUp/Shift+ArrowDown 与 [ / ] 作为统一的切条快捷键。
var GALLERY_LOCAL_SHORTCUTS = {
  editMedia:   { key: 'e' },
  deleteMark:  { key: 'Delete' },
  deleteItem:  { ctrlOrCmd: true, key: 'Delete' },
  deleteZip:   { shift: true, key: 'Delete' },
  vidPlay:     { key: ' ' },
  vidPrevItem: { key: 'ArrowUp' },
  vidNextItem: { key: 'ArrowDown' },
  vidSeekBack: { key: 'ArrowLeft' },
  vidSeekFwd:  { key: 'ArrowRight' }
};

function _galMatchLocal(binding, e) {
  if (typeof Shortcuts !== 'undefined' && typeof Shortcuts.matchBinding === 'function') {
    return Shortcuts.matchBinding(binding, e);
  }
  return false;
}

function stopAutoplay() {
  var wasRunning = !!galleryState.autoplayTimer;
  if (galleryState.autoplayTimer) {
    clearInterval(galleryState.autoplayTimer);
    galleryState.autoplayTimer = null;
  }
  // Fold the final partial watch interval before declaring autoplay stopped.
  flushPlayTime();
  galleryState.autoplayOn = false;
  var btn = document.getElementById('gallery-autoplay-btn');
  if (btn) {
    var kAuto = (typeof Shortcuts !== 'undefined' && typeof Shortcuts.formatAction === 'function')
      ? (Shortcuts.formatAction('gallery.toggle-autoplay') || 'A') : 'A';
    btn.innerHTML = GALLERY_ICONS.play;
    btn.setAttribute('data-tooltip', 'Autoplay (' + kAuto + ' / ▶)');
    btn.setAttribute('aria-label', 'Autoplay');
  }
  // 仅在停播时按需刷新一次 playTime 排序，避免 Autoplay 每秒重建 DOM 导致滚动复位
  if (wasRunning && galleryState.items && galleryState.items.length &&
      galleryState.imageTreeSort && galleryState.imageTreeSort.key === 'playTime') {
    var curItem = galleryState.items[galleryState.index] || null;
    if (galleryState.rawItems && galleryState.rawItems.length) sortItems(galleryState.rawItems);
    sortItems(galleryState.items);
    if (curItem) {
      for (var ri = 0; ri < galleryState.items.length; ri++) {
        if (galleryState.items[ri] === curItem) { galleryState.index = ri; break; }
      }
    }
    if (typeof updateDirStructure === 'function') updateDirStructure();
    if (typeof updateCurrentFolderItems === 'function') updateCurrentFolderItems(galleryState.index);
    if (typeof renderThumbnails === 'function') renderThumbnails();
  }
}

function startAutoplay() {
  stopAutoplay();
  if (!galleryState.items.length) return;
  galleryState.autoplayOn = true;
  galleryState.autoplayTimer = setInterval(goNext, galleryState.autoplayInterval);
  var btn = document.getElementById('gallery-autoplay-btn');
  if (btn) {
    var kAuto = (typeof Shortcuts !== 'undefined' && typeof Shortcuts.formatAction === 'function')
      ? (Shortcuts.formatAction('gallery.toggle-autoplay') || 'A') : 'A';
    btn.innerHTML = GALLERY_ICONS.stop;
    btn.setAttribute('data-tooltip', 'Stop (' + kAuto + ' / ■)');
    btn.setAttribute('aria-label', 'Stop');
  }
}

function toggleAutoplay() {
  if (galleryState.autoplayOn) stopAutoplay();
  else startAutoplay();
}

function setAutoplayInterval(idx) {
  if (idx < 0) idx = 0;
  if (idx >= AUTOPLAY_INTERVALS.length) idx = AUTOPLAY_INTERVALS.length - 1;
  galleryState.autoplayInterval = AUTOPLAY_INTERVALS[idx];
  var dropdown = document.getElementById('gallery-interval-dropdown');
  if (dropdown) {
    var items = dropdown.querySelectorAll('.gallery-interval-item');
    for (var i = 0; i < items.length; i++) {
      items[i].classList.toggle('active', i === idx);
    }
  }
  if (galleryState.autoplayOn) startAutoplay();
}

function toggleFullscreen() {
  if (isFullscreen()) exitFullscreen();
  else enterFullscreen();
}

function enterFullscreen() {
  var layout = document.getElementById('gallery-layout');

  // NOTE: We intentionally do NOT use the HTML5 Fullscreen API
  // (requestFullscreen) because the browser engine natively intercepts ESC
  // to exit fullscreen BEFORE any JavaScript handler fires. This makes it
  // impossible to block ESC when a modal is open. Instead we rely on:
  //   1. CSS class 'gallery-fullscreen-active' for visual fullscreen styling
  //   2. toggleNativeFullscreen (WebView2 host) for native window fullscreen
  if (layout) layout.classList.add('gallery-layout-fullscreen');
  document.body.classList.add('gallery-fullscreen-active');
  galleryState.fullscreenEl = document.documentElement;
  bindFullscreen();

  if (typeof window.toggleNativeFullscreen === 'function') {
    try { window.toggleNativeFullscreen(true); } catch (e) {}
  }
  setTimeout(autoBalanceFullscreenSplitRatio, 50);
}

function onExitFullscreenPlaybackHook() {
  if (galleryState.autoplayOn) {
    stopAutoplay();
  }
  var vidEl = document.getElementById('gallery-main-video');
  if (vidEl && !vidEl.paused) {
    try { vidEl.pause(); } catch (e) {}
  }
  var curItem = galleryState.videoItems && galleryState.videoItems[galleryState.videoIndex];
  if (curItem && isAnimatedImg(curItem) && galleryState.videoPlayingState) {
    stopAnim();
  }
}

function exitFullscreen() {
  onExitFullscreenPlaybackHook();
  document.body.classList.remove('gallery-fullscreen-active');
  unbindFullscreen();
  var layout = document.getElementById('gallery-layout');
  if (layout) layout.classList.remove('gallery-layout-fullscreen');

  if (typeof window.toggleNativeFullscreen === 'function') {
    try { window.toggleNativeFullscreen(false); } catch (e) {}
  }
  setTimeout(autoBalanceFullscreenSplitRatio, 50);
}

function isFullscreen() {
  return document.body.classList.contains('gallery-fullscreen-active');
}

function onContextMenu(e) {
  if (isFullscreen()) {
    // When a modal is open, let the app.js contextmenu handler dismiss it
    // instead of exiting fullscreen.
    if (typeof topOpenModal === 'function' && topOpenModal()) return;
    e.preventDefault();
    e.stopPropagation();
    exitFullscreen();
  }
}

function bindFullscreen() {
  if (!galleryState.fsChangeHandler) {
    galleryState.fsChangeHandler = function() {
      if (!document.fullscreenElement) {
        onExitFullscreenPlaybackHook();
        document.body.classList.remove('gallery-fullscreen-active');
        var layout = document.getElementById('gallery-layout');
        if (layout) layout.classList.remove('gallery-layout-fullscreen');
        unbindFullscreen();
      }
      autoBalanceFullscreenSplitRatio();
    };
    document.addEventListener('fullscreenchange', galleryState.fsChangeHandler);
  }
  if (!galleryState.keyHandler) {
    galleryState.keyHandler = onFullscreenKey;
    document.addEventListener('keydown', galleryState.keyHandler, true);
  }
  if (!galleryState.contextMenuHandler) {
    galleryState.contextMenuHandler = onContextMenu;
    document.addEventListener('contextmenu', galleryState.contextMenuHandler, true);
  }
}

function unbindFullscreen() {
  if (galleryState.keyHandler) {
    document.removeEventListener('keydown', galleryState.keyHandler, true);
    galleryState.keyHandler = null;
  }
  if (galleryState.fsChangeHandler) {
    document.removeEventListener('fullscreenchange', galleryState.fsChangeHandler);
    galleryState.fsChangeHandler = null;
  }
  if (galleryState.contextMenuHandler) {
    document.removeEventListener('contextmenu', galleryState.contextMenuHandler, true);
    galleryState.contextMenuHandler = null;
  }
}

function onFullscreenKey(e) {
  if (!isFullscreen()) {
    unbindFullscreen();
    return;
  }

  // When any modal is open, yield all key handling to the global modal
  // handler in app.js (focus trap: Tab/Arrow/Enter/Esc stay in the modal).
  if (typeof topOpenModal === 'function' && topOpenModal()) return;
  // Fallback: direct DOM check for pg-modal-overlay visibility
  var _pgOv = document.getElementById('pg-modal-overlay');
  if (_pgOv && _pgOv.classList.contains('show')) return;

  // ESC closes the open metadata sidebar before anything else
  if (e.key === 'Escape' && galleryState.metaOverlayEnabled) {
    e.preventDefault(); e.stopPropagation(); toggleMetaOverlay(); return;
  }

  // Allow global page navigation shortcuts (F1-F6 by default) to pass through seamlessly to app.js
  if (
    Shortcuts.matchEvent('global.goto-monitor', e) ||
    Shortcuts.matchEvent('global.goto-endpoint', e) ||
    Shortcuts.matchEvent('global.goto-console', e) ||
    Shortcuts.matchEvent('global.goto-playground', e) ||
    Shortcuts.matchEvent('global.goto-download', e) ||
    Shortcuts.matchEvent('global.goto-gallery', e)
  ) {
    return;
  }

  var tag = document.activeElement ? document.activeElement.tagName : '';
  var isInput = tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || (document.activeElement && document.activeElement.isContentEditable);
  if (isInput) {
    // 焦点位于输入框时，除 Escape 退出外放行所有按键，防止打字误触发删除/翻页/切屏
    if (e.key !== 'Escape') return;
  }
  var k = e.key;
  if (Shortcuts.matchEvent('gallery.switch-focus', e) && galleryState.viewMode === 'split') {
    e.preventDefault(); e.stopPropagation(); switchFocus(); return;
  }
  if (Shortcuts.matchEvent('gallery.toggle-split', e)) {
    e.preventDefault(); e.stopPropagation(); toggleSplitMode(); return;
  }
  if (Shortcuts.matchEvent('gallery.toggle-media', e)) {
    e.preventDefault(); e.stopPropagation(); toggleMediaType(); return;
  }
  if (_galMatchLocal(GALLERY_LOCAL_SHORTCUTS.editMedia, e)) {
    e.preventDefault(); e.stopPropagation();
    if (typeof window.triggerMediaEditor === 'function') { window.triggerMediaEditor(); }
    return;
  }

  // Delete key family: deletion interactions (mark / prompt item / prompt zip)
  if (_galMatchLocal(GALLERY_LOCAL_SHORTCUTS.deleteZip, e)) {
    e.preventDefault(); e.stopPropagation();
    if (galleryState.treeSel && galleryState.treeSel.nodes.length && typeof window.showTreeSelDeletePrompt === 'function') {
      window.showTreeSelDeletePrompt();
    } else if (typeof window.deleteZipPrompt === 'function') window.deleteZipPrompt();
    return;
  }
  if (_galMatchLocal(GALLERY_LOCAL_SHORTCUTS.deleteItem, e)) {
    e.preventDefault(); e.stopPropagation();
    if (typeof window.deleteItemPrompt === 'function') window.deleteItemPrompt();
    return;
  }
  if (_galMatchLocal(GALLERY_LOCAL_SHORTCUTS.deleteMark, e)) {
    e.preventDefault(); e.stopPropagation();
    if (galleryState.reviewState.active) {
      toggleReviewItemMark();
    } else {
      deleteItemMark();
    }
    return;
  }

  var isVidActive = (galleryState.viewMode === 'split') ? (galleryState.focus === 'video') : (galleryState.mediaType === 'video');

  if (Shortcuts.matchEvent('gallery.toggle-exclude', e)) {
    e.preventDefault(); e.stopPropagation();
    if (!e.repeat && typeof toggleGalleryExclude === 'function') toggleGalleryExclude();
    return;
  }
  if (!isVidActive) {
    if (Shortcuts.matchEvent('gallery.unexclude-hash', e)) {
      e.preventDefault(); e.stopPropagation();
      if (!e.repeat && typeof unexcludeCurrentImage === 'function') unexcludeCurrentImage();
      return;
    }
    if (Shortcuts.matchEvent('gallery.exclude-hash', e)) {
      e.preventDefault(); e.stopPropagation();
      if (!e.repeat && typeof excludeCurrentImage === 'function') excludeCurrentImage();
      return;
    }
  }

  // 全屏下同步对齐 AI Review 方向键与空格键重定向
  var isReviewNavFs = galleryState.reviewState.active &&
    (galleryState.reviewState.status === 'running' || galleryState.reviewState.status === 'completed');
  if (isReviewNavFs && !isVidActive) {
    if (k === 'ArrowLeft') {
      e.preventDefault(); e.stopPropagation();
      if (typeof window.goReviewPrev === 'function') window.goReviewPrev();
      return;
    }
    if (k === 'ArrowRight') {
      e.preventDefault(); e.stopPropagation();
      if (typeof window.goReviewNext === 'function') window.goReviewNext();
      return;
    }
    if (k === 'ArrowUp') {
      e.preventDefault(); e.stopPropagation();
      if (typeof window.goReviewPrevNode === 'function') window.goReviewPrevNode();
      return;
    }
    if (k === 'ArrowDown') {
      e.preventDefault(); e.stopPropagation();
      if (typeof window.goReviewNextNode === 'function') window.goReviewNextNode();
      return;
    }
    if (k === ' ' || k === 'Spacebar') {
      e.preventDefault(); e.stopPropagation();
      toggleReviewItemMark();
      return;
    }
  }

  if (isVidActive) {
    var vidEl = document.getElementById('gallery-main-video');
    var curItem = galleryState.videoItems[galleryState.videoIndex];
    var isAnimMode = !!(curItem && isAnimatedImg(curItem));
    // 统一视频/动图全屏切条快捷键：PageUp/PageDown、Shift+ArrowUp/Down、[ / ]
    if (k === 'PageUp' || k === '[' || (e.shiftKey && k === 'ArrowUp')) {
      e.preventDefault(); e.stopPropagation(); setVideoActive(galleryState.videoIndex - 1); return;
    }
    if (k === 'PageDown' || k === ']' || (e.shiftKey && k === 'ArrowDown')) {
      e.preventDefault(); e.stopPropagation(); setVideoActive(galleryState.videoIndex + 1); return;
    }
    if (isAnimMode) {
      // Animation mode (GIF/WebP): <img> offers no pause/seek/volume API, so
      // volume (1-9, ↑↓) and seek (←/→) shortcuts are no-ops here. ↑/↓ keep
      // switching items; Space replays; Stop (button) clears src.
      if (k >= '1' && k <= '9') {
        e.preventDefault(); e.stopPropagation(); return;
      }
      if (k === 'ArrowUp') {
        e.preventDefault(); e.stopPropagation(); setVideoActive(galleryState.videoIndex - 1); return;
      }
      if (k === 'ArrowDown') {
        e.preventDefault(); e.stopPropagation(); setVideoActive(galleryState.videoIndex + 1); return;
      }
      if (k === 'ArrowLeft' || k === 'ArrowRight') {
        e.preventDefault(); e.stopPropagation(); return;
      }
      if (k === ' ' || k === 'Spacebar') {
        e.preventDefault(); e.stopPropagation(); replayAnim(); return;
      }
    } else {
      // 1-9 media volume control — intentionally NOT customizable to avoid
      // conflicting with the global quickslot-cycle 1-9 mappings.
      if (k >= '1' && k <= '9') {
        e.preventDefault(); e.stopPropagation();
        var num = parseInt(k, 10);
        var volPct = num * 11;
        if (volPct > 100) volPct = 100;
        galleryState.videoVolume = volPct;
        galleryState.videoMuted = (volPct === 0);
        if (volPct > 0) galleryState.videoPrevVolume = volPct;
        if (vidEl) {
          vidEl.volume = volPct / 100;
          vidEl.muted = (volPct === 0);
        }
        if (typeof updateVolumeUI === 'function') updateVolumeUI(volPct, galleryState.videoMuted);
        showMsg('Volume: ' + volPct + '%');
        return;
      }
      // Per-video scrubbing / volume controls below are intentionally NOT
      // customizable: they share key space with gallery navigation and
      // would conflict if rebound independently.
      if (_galMatchLocal(GALLERY_LOCAL_SHORTCUTS.vidSeekBack, e)) {
        e.preventDefault(); e.stopPropagation();
        if (vidEl) vidEl.currentTime = Math.max(0, vidEl.currentTime - 5);
        return;
      }
      if (_galMatchLocal(GALLERY_LOCAL_SHORTCUTS.vidSeekFwd, e)) {
        e.preventDefault(); e.stopPropagation();
        if (vidEl && Number.isFinite(vidEl.duration) && vidEl.duration > 0) {
          vidEl.currentTime = Math.min(vidEl.duration, vidEl.currentTime + 5);
        }
        return;
      }
      if (_galMatchLocal(GALLERY_LOCAL_SHORTCUTS.vidPrevItem, e)) {
        e.preventDefault(); e.stopPropagation();
        if (vidEl) {
          var newVol = Math.min(100, (galleryState.videoVolume || 0) + 10);
          galleryState.videoVolume = newVol;
          galleryState.videoMuted = false;
          galleryState.videoPrevVolume = newVol;
          vidEl.volume = newVol / 100;
          vidEl.muted = false;
          if (typeof updateVolumeUI === 'function') updateVolumeUI(newVol, false);
          showMsg('Volume: ' + newVol + '%');
        }
        return;
      }
      if (_galMatchLocal(GALLERY_LOCAL_SHORTCUTS.vidNextItem, e)) {
        e.preventDefault(); e.stopPropagation();
        if (vidEl) {
          var newVol = Math.max(0, (galleryState.videoVolume || 0) - 10);
          galleryState.videoVolume = newVol;
          galleryState.videoMuted = (newVol === 0);
          if (newVol > 0) galleryState.videoPrevVolume = newVol;
          vidEl.volume = newVol / 100;
          vidEl.muted = (newVol === 0);
          if (typeof updateVolumeUI === 'function') updateVolumeUI(newVol, galleryState.videoMuted);
          showMsg('Volume: ' + newVol + '%');
        }
        return;
      }
      if (_galMatchLocal(GALLERY_LOCAL_SHORTCUTS.vidPlay, e)) {
        e.preventDefault(); e.stopPropagation();
        if (vidEl) {
          galleryState._videoSwitching = false;
          if (vidEl.paused) safePlayVideo(vidEl);
          else { try { vidEl.pause(); } catch (e2) {} }
        }
        return;
      }
    }
  }

  if (Shortcuts.matchEvent('gallery.prev', e) || k === 'PageUp') {
    e.preventDefault(); e.stopPropagation(); goPrev();
  } else if (Shortcuts.matchEvent('gallery.next', e) || k === 'PageDown' || k === ' ' || k === 'Spacebar') {
    e.preventDefault(); e.stopPropagation(); goNext();
  } else if (Shortcuts.matchEvent('gallery.prev-folder', e)) {
    e.preventDefault(); e.stopPropagation(); goPrevFolder();
  } else if (Shortcuts.matchEvent('gallery.next-folder', e)) {
    e.preventDefault(); e.stopPropagation(); goNextFolder();
  } else if (Shortcuts.matchEvent('gallery.exit-fullscreen', e) || k === 'Enter') {
    e.preventDefault(); e.stopPropagation(); exitFullscreen();
  } else if (Shortcuts.matchEvent('gallery.toggle-autoplay', e)) {
    e.preventDefault(); e.stopPropagation(); toggleAutoplay();
  } else if (Shortcuts.matchEvent('gallery.toggle-fullscreen', e)) {
    e.preventDefault(); e.stopPropagation(); toggleFullscreen();
  } else if (Shortcuts.matchEvent('gallery.toggle-tree', e)) {
    e.preventDefault(); e.stopPropagation(); toggleTreePanel();
  } else if (galleryState.treeOpen && Shortcuts.matchEvent('gallery.clear-tree', e)) {
    e.preventDefault(); e.stopPropagation(); clearActiveSideTree(); return;
  } else if (k >= '1' && k <= '9') {
    e.preventDefault(); e.stopPropagation();
    setAutoplayInterval(parseInt(k, 10) - 1);
  }
}

function onGalleryKeyDown(e) {
  var layout = document.getElementById('gallery-layout');
  if (!layout && typeof currentPage !== 'undefined' && currentPage !== 'gallery') return;
  if (isFullscreen()) return; // handled by onFullscreenKey

  // When any modal is open, yield all key handling to the global modal
  // handler in app.js (focus trap: Tab/Arrow/Enter/Esc stay in the modal).
  if (typeof topOpenModal === 'function' && topOpenModal()) return;

  // ESC closes the open metadata sidebar before anything else
  if (e.key === 'Escape' && galleryState.metaOverlayEnabled) {
    e.preventDefault(); e.stopPropagation(); toggleMetaOverlay(); return;
  }

  var tag = document.activeElement ? document.activeElement.tagName : '';
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || (document.activeElement && document.activeElement.isContentEditable)) {
    return;
  }

  var k = e.key;
  if (Shortcuts.matchEvent('gallery.switch-focus', e) && galleryState.viewMode === 'split') {
    e.preventDefault();
    e.stopPropagation();
    switchFocus();
    return;
  }
  if (Shortcuts.matchEvent('gallery.toggle-split', e)) {
    e.preventDefault(); e.stopPropagation(); toggleSplitMode(); return;
  }
  if (Shortcuts.matchEvent('gallery.toggle-media', e)) {
    e.preventDefault(); e.stopPropagation(); toggleMediaType(); return;
  }
  if (_galMatchLocal(GALLERY_LOCAL_SHORTCUTS.editMedia, e)) {
    e.preventDefault(); e.stopPropagation();
    if (typeof window.triggerMediaEditor === 'function') { window.triggerMediaEditor(); }
    return;
  }

  // Delete key family: deletion interactions (mark / prompt item / prompt zip)
  if (_galMatchLocal(GALLERY_LOCAL_SHORTCUTS.deleteZip, e)) {
    e.preventDefault(); e.stopPropagation();
    if (galleryState.treeSel && galleryState.treeSel.nodes.length && typeof window.showTreeSelDeletePrompt === 'function') {
      window.showTreeSelDeletePrompt();
    } else if (typeof window.deleteZipPrompt === 'function') window.deleteZipPrompt();
    return;
  }
  if (_galMatchLocal(GALLERY_LOCAL_SHORTCUTS.deleteItem, e)) {
    e.preventDefault(); e.stopPropagation();
    if (typeof window.deleteItemPrompt === 'function') window.deleteItemPrompt();
    return;
  }
  if (_galMatchLocal(GALLERY_LOCAL_SHORTCUTS.deleteMark, e)) {
    e.preventDefault(); e.stopPropagation();
    if (galleryState.reviewState.active) {
      toggleReviewItemMark();
    } else {
      deleteItemMark();
    }
    return;
  }

  var isVidActive = (galleryState.viewMode === 'split') ? (galleryState.focus === 'video') : (galleryState.mediaType === 'video');

  if (Shortcuts.matchEvent('gallery.toggle-exclude', e)) {
    e.preventDefault(); e.stopPropagation();
    if (!e.repeat && typeof toggleGalleryExclude === 'function') toggleGalleryExclude();
    return;
  }
  if (!isVidActive) {
    if (Shortcuts.matchEvent('gallery.unexclude-hash', e)) {
      e.preventDefault(); e.stopPropagation();
      if (!e.repeat && typeof unexcludeCurrentImage === 'function') unexcludeCurrentImage();
      return;
    }
    if (Shortcuts.matchEvent('gallery.exclude-hash', e)) {
      e.preventDefault(); e.stopPropagation();
      if (!e.repeat && typeof excludeCurrentImage === 'function') excludeCurrentImage();
      return;
    }
  }

  // AI Review 模式下的方向键/空格键重定向
  var isReviewNav = galleryState.reviewState.active &&
    (galleryState.reviewState.status === 'running' || galleryState.reviewState.status === 'completed');

  if (isReviewNav && !isVidActive) {
    if (k === 'ArrowLeft') {
      e.preventDefault(); e.stopPropagation();
      if (typeof window.goReviewPrev === 'function') window.goReviewPrev();
      return;
    }
    if (k === 'ArrowRight') {
      e.preventDefault(); e.stopPropagation();
      if (typeof window.goReviewNext === 'function') window.goReviewNext();
      return;
    }
    if (k === 'ArrowUp') {
      e.preventDefault(); e.stopPropagation();
      if (typeof window.goReviewPrevNode === 'function') window.goReviewPrevNode();
      return;
    }
    if (k === 'ArrowDown') {
      e.preventDefault(); e.stopPropagation();
      if (typeof window.goReviewNextNode === 'function') window.goReviewNextNode();
      return;
    }
    if (k === ' ' || k === 'Spacebar') {
      e.preventDefault(); e.stopPropagation();
      toggleReviewItemMark();
      return;
    }
  }

  if (isVidActive) {
    var vidEl = document.getElementById('gallery-main-video');
    var curItem = galleryState.videoItems[galleryState.videoIndex];
    var isAnimMode = !!(curItem && isAnimatedImg(curItem));
    // 非全屏视频/动图焦点下同步支持 PageUp/PageDown、Shift+ArrowUp/Down、[ / ] 切条，保持与全屏对称
    if (k === 'PageUp' || k === '[' || (e.shiftKey && k === 'ArrowUp')) {
      e.preventDefault(); e.stopPropagation(); setVideoActive(galleryState.videoIndex - 1); return;
    }
    if (k === 'PageDown' || k === ']' || (e.shiftKey && k === 'ArrowDown')) {
      e.preventDefault(); e.stopPropagation(); setVideoActive(galleryState.videoIndex + 1); return;
    }
    if (isAnimMode) {
      // Animation mode (GIF/WebP): <img> offers no pause/seek/volume API, so
      // volume (1-9) and seek (←/→) are no-ops. ↑/↓ keep switching items;
      // Space replays; Stop (button) clears src.
      if (k >= '1' && k <= '9') {
        e.preventDefault(); e.stopPropagation(); return;
      }
      if (k === 'ArrowUp') {
        e.preventDefault(); e.stopPropagation(); setVideoActive(galleryState.videoIndex - 1); return;
      }
      if (k === 'ArrowDown') {
        e.preventDefault(); e.stopPropagation(); setVideoActive(galleryState.videoIndex + 1); return;
      }
      if (k === 'ArrowLeft' || k === 'ArrowRight') {
        e.preventDefault(); e.stopPropagation(); return;
      }
      if (k === ' ' || k === 'Spacebar') {
        e.preventDefault(); e.stopPropagation(); replayAnim(); return;
      }
    } else {
      // 1-9 media volume — intentionally NOT customizable (shared with quickslot).
      if (k >= '1' && k <= '9') {
        e.preventDefault();
        e.stopPropagation();
        var num = parseInt(k, 10);
        var volPct = num * 11;
        if (volPct > 100) volPct = 100;
        galleryState.videoVolume = volPct;
        galleryState.videoMuted = (volPct === 0);
        if (volPct > 0) galleryState.videoPrevVolume = volPct;
        if (vidEl) {
          vidEl.volume = volPct / 100;
          vidEl.muted = (volPct === 0);
        }
        if (typeof updateVolumeUI === 'function') updateVolumeUI(volPct, galleryState.videoMuted);
        showMsg('Volume: ' + volPct + '%');
        return;
      }
      // Per-video scrubbing controls below are NOT customizable (shared with
      // gallery navigation keys).
      if (_galMatchLocal(GALLERY_LOCAL_SHORTCUTS.vidPrevItem, e)) {
        e.preventDefault(); e.stopPropagation(); setVideoActive(galleryState.videoIndex - 1); return;
      }
      if (_galMatchLocal(GALLERY_LOCAL_SHORTCUTS.vidNextItem, e)) {
        e.preventDefault(); e.stopPropagation(); setVideoActive(galleryState.videoIndex + 1); return;
      }
      if (_galMatchLocal(GALLERY_LOCAL_SHORTCUTS.vidSeekBack, e)) {
        e.preventDefault(); e.stopPropagation();
        if (vidEl) vidEl.currentTime = Math.max(0, vidEl.currentTime - 10);
        return;
      }
      if (_galMatchLocal(GALLERY_LOCAL_SHORTCUTS.vidSeekFwd, e)) {
        e.preventDefault(); e.stopPropagation();
        if (vidEl && Number.isFinite(vidEl.duration) && vidEl.duration > 0) {
          vidEl.currentTime = Math.min(vidEl.duration, vidEl.currentTime + 10);
        }
        return;
      }
      if (_galMatchLocal(GALLERY_LOCAL_SHORTCUTS.vidPlay, e)) {
        e.preventDefault(); e.stopPropagation();
        if (vidEl) {
          galleryState._videoSwitching = false;
          if (vidEl.paused) safePlayVideo(vidEl);
          else { try { vidEl.pause(); } catch (e2) {} }
        }
        return;
      }
    }
  }

  if (Shortcuts.matchEvent('gallery.prev', e) || k === 'PageUp') {
    e.preventDefault(); e.stopPropagation(); goPrev();
  } else if (Shortcuts.matchEvent('gallery.next', e) || k === 'PageDown' || k === ' ' || k === 'Spacebar') {
    e.preventDefault(); e.stopPropagation(); goNext();
  } else if (Shortcuts.matchEvent('gallery.prev-folder', e)) {
    e.preventDefault(); e.stopPropagation(); goPrevFolder();
  } else if (Shortcuts.matchEvent('gallery.next-folder', e)) {
    e.preventDefault(); e.stopPropagation(); goNextFolder();
  } else if (Shortcuts.matchEvent('gallery.toggle-autoplay', e)) {
    e.preventDefault(); e.stopPropagation(); toggleAutoplay();
  } else if (Shortcuts.matchEvent('gallery.toggle-fullscreen', e)) {
    e.preventDefault(); e.stopPropagation(); toggleFullscreen();
  } else if (Shortcuts.matchEvent('gallery.toggle-tree', e)) {
    e.preventDefault(); e.stopPropagation(); toggleTreePanel();
  } else if (galleryState.treeOpen && Shortcuts.matchEvent('gallery.clear-tree', e)) {
    e.preventDefault(); e.stopPropagation(); clearActiveSideTree(); return;
  } else if (k >= '1' && k <= '9') {
    e.preventDefault(); e.stopPropagation();
    setAutoplayInterval(parseInt(k, 10) - 1);
  }
}

// ---------- archive-source deletion helpers (P3 migration) ----------

// _packId returns the stable pack identifier of a zip item: the archive
// sourceId for /api/archive-registered packs, else the legacy in-memory zip
// sessionId. Both are server-issued tokens — never browser-supplied paths.
function _packId(it) {
  return it ? (it.sourceId || it.sessionId || '') : '';
}

// _zipReplaceDeleteEntries deletes entry paths from an archive source via
// POST /api/archive/zip-replace (sourceId + deletes, no replacements) and
// returns the rewritten archive bytes fetched through the controlled
// /api/archive/assets/{assetId} endpoint. Only archive-registered zip groups
// use this; legacy in-memory sessions keep the per-entry DELETE + writeback.
async function _zipReplaceDeleteEntries(sourceId, entryPaths) {
  var res = await fetch('/api/archive/zip-replace', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ sourceId: sourceId, deletes: entryPaths })
  });
  var data = await res.json();
  if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
  if (!data.assetId) throw new Error('zip-replace returned no assetId');
  var ab = await fetch('/api/archive/assets/' + encodeURIComponent(data.assetId));
  if (!ab.ok) throw new Error('asset http ' + ab.status);
  return ab.arrayBuffer();
}

// _writePackBytesToHandle persists rewritten archive bytes to the browser-held
// FileSystemFileHandle (FSAA zips) — the only disk target archive-source packs
// have, since the server copy lives in the archive temp store.
async function _writePackBytesToHandle(handle, bytes) {
  if (!handle) return;
  var writable = await handle.createWritable();
  await writable.write(bytes);
  await writable.close();
}
// ---------- deletion: batch prompt & disk delete (Ctrl+Del) ----------
window.deleteItemPrompt = function() {
  // Ctrl+Del 对视频无效
  var isVidActive = (galleryState.viewMode === 'split') ? (galleryState.focus === 'video') : (galleryState.mediaType === 'video');
  if (isVidActive) return;
  // 枚举所有标注图片
  var marked = galleryState.items.filter(function(it) { return it.markedForDeletion; });
  if (marked.length === 0) return;  // 无标注，不响应
  // 判断是否有“从磁盘移除”能力：任一标注图片可删磁盘则显示该选项
  var anyDiskCapable = marked.some(function(it) {
    return (it.kind === 'zip' && (it.zipFileHandle || it.grantId)) ||
           (it.kind === 'backend' && !!it.grantId) ||
           (it.kind === 'fs' && !!it.handle);
  });
  var html = '<div style="text-align:center;padding:8px">' +
    '<div style="font-size:15px;margin-bottom:8px">' + T('gfDelAnnotatedTitle', [String(marked.length)]) + '</div>' +
    '<div style="font-size:12px;color:#888;margin-bottom:14px">' + T('gfDelFromFiles', [String(marked.length)]) + '</div>' +
    '<button class="pg-btn" id="del-from-list" style="margin:4px">' + T('gfDelRemoveList') + '</button>';
  if (anyDiskCapable) {
    html += '<button class="pg-btn" id="del-from-disk" style="margin:4px">' + T('gfDelRemoveDisk') + '</button>';
  }
  html += '<button class="pg-btn" id="del-cancel" style="margin:4px">' + T('gfDelCancel') + '</button></div>';
  pgShowModal(html);
  setTimeout(function() { var cb = document.getElementById('del-cancel'); if (cb) cb.focus(); }, 30);
  document.getElementById('del-from-list').onclick = function() {
    pgCloseModal();
    removeItemsByFilter(function(it) { return it.markedForDeletion; });
  };
  document.getElementById('del-cancel').onclick = function() { pgCloseModal(); };
  if (anyDiskCapable) {
    document.getElementById('del-from-disk').onclick = function() {
      pgCloseModal();
      deleteMarkedFromDisk(marked);
    };
  }
};
// deleteMarkedFromDisk removes all marked items from disk. Supports three
// item kinds: backend (absolute path → Go os.Remove), zip (archive-source
// groups via /api/archive/zip-replace, legacy sessions via DELETE API +
// writeback), and fs (FSAA handle.remove()).
async function deleteMarkedFromDisk(marked) {
  // 分组：archive-source zip 按 sourceId 分组；legacy zip 按 sessionId 分组；
  // backend/fs 单独处理；plain 无磁盘能力跳过
  var zipSrcGroups = {};   // sourceId -> { items: [], handle }
  var zipSessGroups = {};  // sessionId -> { items: [], handle, grantId }
  var backendItems = [];
  var fsItems = [];
  var plainCount = 0;
  for (var i = 0; i < marked.length; i++) {
    var it = marked[i];
    if (it.kind === 'zip' && (it.zipFileHandle || it.grantId)) {
      if (it.sourceId) {
        if (!zipSrcGroups[it.sourceId]) zipSrcGroups[it.sourceId] = { items: [], handle: it.zipFileHandle || null };
        zipSrcGroups[it.sourceId].items.push(it);
      } else if (it.sessionId) {
        if (!zipSessGroups[it.sessionId]) zipSessGroups[it.sessionId] = { items: [], handle: it.zipFileHandle, grantId: it.grantId || null, zipRel: it.zipRel || '' };
        zipSessGroups[it.sessionId].items.push(it);
      } else {
        plainCount++;
      }
    } else if (it.kind === 'backend' && it.grantId) {
      backendItems.push(it);
    } else if (it.kind === 'fs' && it.handle) {
      fsItems.push(it);
    } else {
      plainCount++;  // 无磁盘能力
    }
  }
  var errors = [];
  // Archive-source groups: ONE atomic zip-replace per source dropping every
  // marked entry, then persist the rewritten bytes to the FSAA handle.
  for (var srcId in zipSrcGroups) {
    if (!zipSrcGroups.hasOwnProperty(srcId)) continue;
    var sg = zipSrcGroups[srcId];
    var delPaths = [];
    for (var m = 0; m < sg.items.length; m++) {
      if (sg.items[m].zipPath) delPaths.push(sg.items[m].zipPath);
    }
    try {
      var newBytes = await _zipReplaceDeleteEntries(srcId, delPaths);
      await _writePackBytesToHandle(sg.handle, newBytes);
    } catch (e) {
      errors.push('zip-replace ' + srcId + ': ' + e.message);
    }
  }
  // Legacy in-memory session groups: 逐个 DELETE，最后一次性写回
  for (var sid in zipSessGroups) {
    if (!zipSessGroups.hasOwnProperty(sid)) continue;
    var grp = zipSessGroups[sid];
    var lastBytes = null;
    var allOk = true;
    for (var j = 0; j < grp.items.length; j++) {
      var zItem = grp.items[j];
      var zPath = zItem.zipPath || '';
      var identifier = zPath.split('/').map(encodeURIComponent).join('/');
      var url = '/api/gallery/zip/' + encodeURIComponent(sid) + '/' + identifier;
      try {
        var res = await fetch(url, { method: 'DELETE' });
        if (!res.ok) { errors.push('zip ' + sid + ' entry ' + zPath + ': HTTP ' + res.status); allOk = false; break; }
        lastBytes = await res.arrayBuffer();
      } catch (e) {
        errors.push('zip ' + sid + ': ' + e.message); allOk = false; break;
      }
    }
    if (allOk && lastBytes) {
      try {
        if (grp.grantId) {
          // Backend writeback: Go writes session bytes to the granted zip
          await fetch('/api/gallery/zip-writeback', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ sessionId: sid, grantId: grp.grantId, rel: grp.zipRel || '' })
          });
        } else if (grp.handle) {
          var writable = await grp.handle.createWritable();
          await writable.write(lastBytes);
          await writable.close();
        }
      } catch (e) {
        errors.push('writeback zip ' + sid + ': ' + e.message);
      }
    }
  }
  // 处理 backend items：调用后端 DELETE API
  for (var bi = 0; bi < backendItems.length; bi++) {
    try {
      var dRes = await fetch('/api/gallery/fs', {
        method: 'DELETE',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ grantId: backendItems[bi].grantId, rel: backendItems[bi].rel || '' })
      });
      if (!dRes.ok) errors.push('backend ' + (backendItems[bi].path||'') + ': HTTP ' + dRes.status);
    } catch (e) {
      errors.push('backend ' + (backendItems[bi].path||'') + ': ' + e.message);
    }
  }
  // 处理 fs items：逐个 handle.remove()
  for (var k = 0; k < fsItems.length; k++) {
    try {
      await fsItems[k].handle.remove();
    } catch (e) {
      errors.push('fs ' + (fsItems[k].path||'') + ': ' + e.message);
    }
  }
  // 所有标注图片从列表移除
  removeItemsByFilter(function(it) { return it.markedForDeletion; });
  // 提示
  if (errors.length) {
    showMsg(T('gfDelPartialFail') + errors[0]);
    console.warn('deleteMarkedFromDisk errors:', errors);
  } else if (plainCount > 0) {
    showMsg(T('gfDelDiskPartial', [String(plainCount)]));
  } else {
    showMsg(T('gfDelRemovedDisk'));
  }
}
// toggleReviewItemMark toggles the deletion mark for the current item and
// advances to the next item after a brief delay (used in review mode with
// IsMatch results, where Delete toggles rather than merely marks).
function toggleReviewItemMark() {
  if (!galleryState.items.length) return;
  if (galleryState._markAdvanceTimer) return; // block during transition
  var idx = galleryState.index;
  var item = galleryState.items[idx];
  if (!item) return;
  item.markedForDeletion = !item.markedForDeletion;
  updateDeleteOverlay(item);
  if (item.thumbDivEl) {
    item.thumbDivEl.classList.toggle('thumb-marked-for-deletion', item.markedForDeletion);
  }
}
// isParentNode reports whether the current directory node has subdirectories
// (a parent node whose deletion would remove child items as well).
function isParentNode(curDir) {
  var dirList = galleryState.dirPathList || [];
  if (curDir === 'Root') {
    return dirList.some(function(p) { return p !== 'Root' && p.indexOf('/') < 0 && !isArchiveName(p); });
  }
  return dirList.some(function(p) { return p !== curDir && p.startsWith(curDir + '/'); });
}

// itemsInNode returns all items in galleryState.items that belong to the
// given node (zip root, zip subdirectory, disk root, or disk subdirectory).
// packId matches either an archive sourceId or a legacy zip sessionId.
function itemsInNode(curDir, item, nodeType, packId, rootHandle) {
  var items = galleryState.items;
  if (nodeType === 'zip-root') {
    return items.filter(function(it) { return it.kind === 'zip' && _packId(it) === packId; });
  }
  if (nodeType === 'zip-subdir') {
    return items.filter(function(it) { return it.kind === 'zip' && _packId(it) === packId && it.path.startsWith(curDir + '/'); });
  }
  if (nodeType === 'disk-root') {
    return items.filter(function(it) {
      return (it.kind === 'fs' && rootHandle && it.rootDirHandle === rootHandle) ||
        (item && item.kind === 'backend' && item.grantId && it.kind === 'backend' && it.grantId === item.grantId);
    });
  }
  if (nodeType === 'disk-subdir') {
    return items.filter(function(it) {
      var inDir = (getDirPath(it.path) === curDir || (it.path || '').startsWith(curDir + '/'));
      if (!inDir) return false;
      return (it.kind === 'fs' && rootHandle && it.rootDirHandle === rootHandle) ||
        (item && item.kind === 'backend' && item.grantId && it.kind === 'backend' && it.grantId === item.grantId);
    });
  }
  return [];
}

// canNodeDiskDelete checks whether the given node type can be deleted from
// disk (has a zipFileHandle/grantId or rootDirHandle/backend grantId).
function canNodeDiskDelete(nodeType, item, rootHandle) {
  if (!item) return false;
  if (nodeType === 'zip-root' || nodeType === 'zip-subdir') {
    return !!(item.zipFileHandle || item.grantId);
  }
  if (nodeType === 'disk-root' || nodeType === 'disk-subdir') {
    if (rootHandle && typeof rootHandle.remove === 'function') return true;
    if (item.kind === 'backend' && !!item.grantId) return true;
  }
  return false;
}

// ---------- Shift+Del: node-level deletion (parent node or current video) ---

// deleteCurrentVideo shows a modal to delete the current video from the list
// and/or disk. Works for both kind:plain (in videoItems) and kind:fs (in items).
function deleteCurrentVideo() {
  var vi = galleryState.videoIndex;
  var vItem = (vi >= 0 && vi < galleryState.videoItems.length) ? galleryState.videoItems[vi] : null;
  var inItems = false;
  var itemIdx = -1;
  var item = null;

  if (!vItem && galleryState.items.length > 0) {
    // Check if the current item in galleryState.items is a video (kind:fs/backend)
    var curIdx = galleryState.index;
    if (curIdx >= 0 && curIdx < galleryState.items.length) {
      var curItem = galleryState.items[curIdx];
      if (curItem && (curItem.kind === 'fs' || curItem.kind === 'backend' || curItem.kind === 'plain')) {
        var nm = curItem.name || curItem.path || '';
        if (isVideoExt(nm)) {
          inItems = true;
          itemIdx = curIdx;
          item = curItem;
        }
      }
    }
  }

  var targetVItem = vItem || item;
  if (!targetVItem) return;

  // Check disk-delete capability: FSAA handle or backend grantId
  var canDiskDelete = false;
  var targetItem = (inItems && item) ? item : vItem;
  if (targetItem) {
    canDiskDelete = (targetItem.kind === 'backend' && !!targetItem.grantId) ||
                    (targetItem.kind === 'fs' && !!targetItem.handle && typeof targetItem.handle.remove === 'function');
  }

  var label = targetVItem.name || targetVItem.path || 'Video';
  var html = '<div style="text-align:center;padding:8px">' +
    '<div style="font-size:15px;margin-bottom:8px">' + T('gfDelVideoTitle') + '</div>' +
    '<div style="font-size:12px;color:#888;margin-bottom:14px;word-break:break-all">' + escapeHtml(label) + '</div>' +
    '<button class="pg-btn" id="zip-del-list" style="margin:4px">' + T('gfDelRemoveList') + '</button>';
  if (canDiskDelete) {
    html += '<button class="pg-btn" id="zip-del-disk" style="margin:4px">' + T('gfDelRemoveDisk') + '</button>';
  }
  html += '<button class="pg-btn" id="zip-del-cancel" style="margin:4px">' + T('gfDelCancel') + '</button></div>';
  pgShowModal(html);
  setTimeout(function() { var cb = document.getElementById('zip-del-cancel'); if (cb) cb.focus(); }, 30);

  document.getElementById('zip-del-list').onclick = function() {
    pgCloseModal();
    if (inItems && itemIdx >= 0) {
      removeItem(itemIdx);
    } else if (vItem) {
      removeVideoItem(vi);
    }
    showMsg(T('gfDelRemovedList'));
  };
  document.getElementById('zip-del-cancel').onclick = function() { pgCloseModal(); };
  if (canDiskDelete) {
    document.getElementById('zip-del-disk').onclick = function() {
      pgCloseModal();
      (async function() {
        try {
          var delItem = (inItems && item) ? item : vItem;
          if (delItem.kind === 'backend' && delItem.grantId) {
            var dRes = await fetch('/api/gallery/fs', {
              method: 'DELETE',
              headers: { 'Content-Type': 'application/json' },
              body: JSON.stringify({ grantId: delItem.grantId, rel: delItem.rel || '' })
            });
            if (!dRes.ok) throw new Error('HTTP ' + dRes.status);
          } else if (delItem.handle) {
            await delItem.handle.remove();
          }
          if (inItems && itemIdx >= 0) removeItem(itemIdx);
          else if (vItem) removeVideoItem(vi);
          showMsg(T('gfDelRemovedDisk'));
        } catch (e) {
          console.warn('deleteCurrentVideo disk failed:', e);
          showMsg(T('gfDelFailed') + (e && e.message ? e.message : e));
          if (inItems && itemIdx >= 0) removeItem(itemIdx);
          else if (vItem) removeVideoItem(vi);
        }
      })();
    };
  }
}

function _rawNodePredicate(curDir, item, nodeType, packId, rootHandle) {
  if (nodeType === 'zip-root') {
    return function(it) { return it && it.kind === 'zip' && _packId(it) === packId; };
  }
  if (nodeType === 'zip-subdir') {
    return function(it) { return it && it.kind === 'zip' && _packId(it) === packId && (it.path || '').startsWith(curDir + '/'); };
  }
  if (nodeType === 'disk-root') {
    return function(it) {
      return it && ((it.kind === 'fs' && rootHandle && it.rootDirHandle === rootHandle) ||
        (item && item.kind === 'backend' && item.grantId && it.kind === 'backend' && it.grantId === item.grantId));
    };
  }
  if (nodeType === 'disk-subdir') {
    return function(it) {
      if (!it) return false;
      var inDir = (getDirPath(it.path) === curDir || (it.path || '').startsWith(curDir + '/'));
      if (!inDir) return false;
      return (it.kind === 'fs' && rootHandle && it.rootDirHandle === rootHandle) ||
        (item && item.kind === 'backend' && item.grantId && it.kind === 'backend' && it.grantId === item.grantId);
    };
  }
  return null;
}

// Shift+Del: node-level delete — delete the parent directory node of the
// current image, or the current video itself.
window.deleteZipPrompt = function() {
  var isVidActive = (galleryState.viewMode === 'split') ? (galleryState.focus === 'video') : (galleryState.mediaType === 'video');
  if (isVidActive) {
    deleteCurrentVideo();
    return;
  }
  if (!galleryState.items.length) return;
  var idx = galleryState.index;
  var item = galleryState.items[idx];
  if (!item) return;
  var curDir = galleryState.curDirPath || getDirPath(item.path);

  // Determine node type. packId is the zip item's archive sourceId OR legacy
  // sessionId — a server-issued token, never a browser-supplied path.
  var nodeType, packId = null, zipSubPrefix = null, rootHandle = null;
  if (isArchiveName(curDir)) {
    nodeType = 'zip-root';
    packId = _packId(item);
  } else if (curDir === 'Root') {
    nodeType = 'disk-root';
    rootHandle = item.rootDirHandle || null;
  } else if (item.kind === 'zip') {
    nodeType = 'zip-subdir';
    packId = _packId(item);
    zipSubPrefix = curDir;
  } else {
    nodeType = 'disk-subdir';
    rootHandle = item.rootDirHandle || null;
  }

  // Check if this node has subdirectories (parent node)
  var isParent = isParentNode(curDir);

  // Enumerate items in this node
  var nodeItems = itemsInNode(curDir, item, nodeType, packId, rootHandle);
  var fileCount = nodeItems.length;

  // Show modal
  var warn = isParent ? '<div style="font-size:13px;color:#c0392b;margin-bottom:8px">' + T('gfDelSubdirWarn') + '</div>' : '';
  var label = nodeType === 'zip-root' ? T('gfLabelZip') : (nodeType === 'disk-root' ? T('gfLabelFolder') : T('gfLabelNode'));
  var html = '<div style="text-align:center;padding:8px">' +
    warn +
    '<div style="font-size:15px;margin-bottom:8px">' + T('gfDelNodeTitle', [label, String(fileCount)]) + '</div>' +
    '<div style="font-size:12px;color:#888;margin-bottom:14px;word-break:break-all">' + pgEscapeHtml(curDir) + '</div>' +
    '<button class="pg-btn" id="zip-del-list" style="margin:4px">' + T('gfDelRemoveList') + '</button>';
  var canDisk = canNodeDiskDelete(nodeType, item, rootHandle);
  if (canDisk) html += '<button class="pg-btn" id="zip-del-disk" style="margin:4px">' + T('gfDelRemoveDisk') + '</button>';
  html += '<button class="pg-btn" id="zip-del-cancel" style="margin:4px">' + T('gfDelCancel') + '</button></div>';
  pgShowModal(html);
  setTimeout(function() { var cb = document.getElementById('zip-del-cancel'); if (cb) cb.focus(); }, 30);
  document.getElementById('zip-del-list').onclick = function() {
    pgCloseModal();
    var pred = _rawNodePredicate(curDir, item, nodeType, packId, rootHandle);
    if (pred && typeof syncRawItemsRemoveByPredicate === 'function') syncRawItemsRemoveByPredicate(pred);
    // Remove this node's items from the list
    removeItemsByFilter(function(it) { return nodeItems.indexOf(it) >= 0; });
  };
  document.getElementById('zip-del-cancel').onclick = function() { pgCloseModal(); };
  if (canDisk) {
    document.getElementById('zip-del-disk').onclick = function() {
      pgCloseModal();
      deleteNodeFromDisk(nodeType, item, curDir, packId, rootHandle, nodeItems);
    };
  }
};


// showTreeSelDeletePrompt batch-removes the image-tree nodes multi-selected
// via Ctrl+click / Shift+click (galleryState.treeSel). "Remove from list"
// drops every item under the selected subtrees via removeItemsByFilter;
// "Delete from disk" additionally runs the per-node deleteNodeFromDisk flow
// for each selected top-level node (skipped for the Root node, whose items
// may span unrelated grants). Shared Shift+Del entry with deleteZipPrompt.
window.showTreeSelDeletePrompt = function() {
  var sel = galleryState.treeSel;
  if (!sel.nodes.length || !galleryState.items.length) return;

  // Drop nodes contained in another selected node's subtree (parent covers
  // the child; '' covers everything).
  var nodes = [];
  for (var i = 0; i < sel.nodes.length; i++) {
    var n = sel.nodes[i];
    var contained = false;
    for (var j = 0; j < sel.nodes.length; j++) {
      if (j === i) continue;
      var m = sel.nodes[j];
      if (m === '' || n.indexOf(m + '/') === 0) { contained = true; break; }
    }
    if (!contained) nodes.push(n);
  }

  var perNode = [];
  var total = 0;
  for (var k = 0; k < nodes.length; k++) {
    var items = itemsUnderTreeNode(nodes[k]);
    if (!items.length) continue;
    perNode.push({ dir: nodes[k], items: items });
    total += items.length;
  }
  if (!perNode.length) { clearTreeSelection(); return; }

  var anyDisk = perNode.some(function(pn) {
    if (pn.dir === '') return false; // Root spans unrelated grants: list only
    var rep = pn.items[0];
    if (isArchiveName(pn.dir) || rep.kind === 'zip') return !!(rep.zipFileHandle || rep.grantId);
    return !!(rep.rootDirHandle || (rep.kind === 'backend' && rep.grantId));
  });

  var html = '<div style="text-align:center;padding:8px">' +
    '<div style="font-size:15px;margin-bottom:8px">' + T('gfTreeSelDelTitle', [String(total), String(perNode.length)]) + '</div>' +
    '<button class="pg-btn" id="zip-del-list" style="margin:4px">' + T('gfDelRemoveList') + '</button>';
  if (anyDisk) html += '<button class="pg-btn" id="zip-del-disk" style="margin:4px">' + T('gfDelRemoveDisk') + '</button>';
  html += '<button class="pg-btn" id="zip-del-cancel" style="margin:4px">' + T('gfDelCancel') + '</button></div>';
  pgShowModal(html);
  setTimeout(function() { var cb = document.getElementById('zip-del-cancel'); if (cb) cb.focus(); }, 30);

  var all = [];
  for (var p = 0; p < perNode.length; p++) {
    for (var q = 0; q < perNode[p].items.length; q++) all.push(perNode[p].items[q]);
  }

  document.getElementById('zip-del-list').onclick = function() {
    pgCloseModal();
    if (typeof syncRawItemsRemoveByPredicate === 'function') {
      syncRawItemsRemoveByPredicate(function(it) {
        if (!it) return false;
        var d = getDirPath(it.path);
        for (var ni = 0; ni < perNode.length; ni++) {
          var nd = perNode[ni].dir;
          if (nd === '' || d === nd || d.indexOf(nd + '/') === 0) return true;
        }
        return false;
      });
    }
    removeItemsByFilter(function(it) { return all.indexOf(it) >= 0; });
    clearTreeSelection();
  };
  document.getElementById('zip-del-cancel').onclick = function() { pgCloseModal(); };
  if (anyDisk) {
    document.getElementById('zip-del-disk').onclick = function() {
      pgCloseModal();
      (async function() {
        for (var d = 0; d < perNode.length; d++) {
          var pn = perNode[d];
          if (pn.dir === '') continue; // list-only (handled below)
          // Re-resolve: an ancestor's disk delete may already have removed
          // this node's items from the list.
          pn.items = itemsUnderTreeNode(pn.dir).filter(function(it) { return galleryState.items.indexOf(it) >= 0; });
          if (!pn.items.length) continue;
          var rep = pn.items[0];
          var nodeType, packId = null, rootHandle = null;
          if (isArchiveName(pn.dir)) {
            nodeType = 'zip-root';
            packId = _packId(rep);
          } else if (rep.kind === 'zip') {
            nodeType = 'zip-subdir';
            packId = _packId(rep);
          } else {
            nodeType = 'disk-subdir';
            rootHandle = rep.rootDirHandle || null;
            if (!(rep.kind === 'backend' && rep.grantId) && !rootHandle) continue; // not disk-capable
          }
          await deleteNodeFromDisk(nodeType, rep, pn.dir, packId, rootHandle, pn.items);
        }
        // Root-node items (if selected) and any stragglers: list-only removal.
        var rest = [];
        for (var r = 0; r < all.length; r++) {
          if (galleryState.items.indexOf(all[r]) >= 0) rest.push(all[r]);
        }
        if (rest.length) {
          removeItemsByFilter(function(it) { return rest.indexOf(it) >= 0; });
        }
        clearTreeSelection();
      })();
    };
  }
};

// deleteNodeFromDisk removes the given node from disk based on its type.
// For zip-root: removes the entire zip file via zipFileHandle.remove().
// For zip-subdir: archive-source packs drop the subdirectory entries with one
//   atomic /api/archive/zip-replace (sourceId + deletes) then persist the
//   rewritten bytes to the FSAA handle; legacy sessions delete each entry via
//   the DELETE API and write back the final zip bytes once via createWritable.
// For disk-root: removes the top-level directory recursively.
// For disk-subdir: resolves the subdirectory handle from rootDirHandle and
//   removes it recursively.
async function deleteNodeFromDisk(nodeType, item, curDir, packId, rootHandle, nodeItems) {
  var errors = [];
  try {
    if (nodeType === 'zip-root') {
      // Delete the entire zip file from disk
      if (item.grantId) {
        var zr = await fetch('/api/gallery/fs', {
          method: 'DELETE',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ grantId: item.grantId, rel: item.zipRel || '' })
        });
        if (!zr.ok) throw new Error('HTTP ' + zr.status);
      } else if (item.zipFileHandle) {
        await item.zipFileHandle.remove();
      } else {
        showMsg(T('gfDelNodeNoDisk')); return;
      }
    } else if (nodeType === 'zip-subdir') {
      var subItems = nodeItems.filter(function(it) { return it.kind === 'zip'; });
      var subPaths = [];
      for (var q = 0; q < subItems.length; q++) {
        if (subItems[q].zipPath) subPaths.push(subItems[q].zipPath);
      }
      if (item.sourceId) {
        // Archive-source pack: one atomic zip-replace dropping the whole
        // subdirectory, then persist the rewritten bytes to the FSAA handle.
        if (!subPaths.length) { showMsg(T('gfDelNodeNoDisk')); return; }
        try {
          var newBytes = await _zipReplaceDeleteEntries(item.sourceId, subPaths);
          await _writePackBytesToHandle(item.zipFileHandle, newBytes);
        } catch (e) { errors.push('zip-replace: ' + e.message); }
      } else {
        // Legacy session pack: delete each entry via the DELETE API, then
        // write back the final zip bytes once.
        var lastBytes = null;
        var ok = true;
        for (var i = 0; i < subItems.length; i++) {
          var zPath = subItems[i].zipPath || '';
          var identifier = zPath.split('/').map(encodeURIComponent).join('/');
          var url = '/api/gallery/zip/' + encodeURIComponent(packId) + '/' + identifier;
          try {
            var res = await fetch(url, { method: 'DELETE' });
            if (!res.ok) { errors.push('entry ' + zPath + ': HTTP ' + res.status); ok = false; break; }
            lastBytes = await res.arrayBuffer();
          } catch (e) { errors.push('entry ' + zPath + ': ' + e.message); ok = false; break; }
        }
        if (ok && lastBytes) {
          try {
            if (item.grantId) {
              var wbRes = await fetch('/api/gallery/zip-writeback', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ sessionId: packId, grantId: item.grantId, rel: item.zipRel || '' })
              });
              if (!wbRes.ok) throw new Error('HTTP ' + wbRes.status);
            } else if (item.zipFileHandle) {
              var writable = await item.zipFileHandle.createWritable();
              await writable.write(lastBytes);
              await writable.close();
            }
          } catch (e) { errors.push('writeback: ' + e.message); }
        }
      }
    } else if (nodeType === 'disk-root') {
      // Delete the entire top-level directory recursively
      if (item.kind === 'backend' && item.grantId) {
        var dr = await fetch('/api/gallery/fs', {
          method: 'DELETE',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ grantId: item.grantId, rel: '', recursive: true })
        });
        if (!dr.ok) throw new Error('HTTP ' + dr.status);
      } else if (rootHandle) {
        await rootHandle.remove({ recursive: true });
      } else {
        showMsg(T('gfDelNodeNoDisk')); return;
      }
    } else if (nodeType === 'disk-subdir') {
      // Delete the subdirectory
      if (item.kind === 'backend' && item.grantId) {
        var sr = await fetch('/api/gallery/fs', {
          method: 'DELETE',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ grantId: item.grantId, rel: curDir, recursive: true })
        });
        if (!sr.ok) throw new Error('HTTP ' + sr.status);
      } else if (rootHandle) {
        var parts = curDir.split('/');
        var dirHandle = rootHandle;
        for (var j = 0; j < parts.length; j++) {
          dirHandle = await dirHandle.getDirectoryHandle(parts[j]);
        }
        await dirHandle.remove({ recursive: true });
      } else {
        showMsg(T('gfDelNodeNoDisk')); return;
      }
    } else {
      showMsg(T('gfDelNodeNoDisk'));
      return;
    }
  } catch (e) {
    errors.push(e.message || String(e));
  }
  // Remove this node's items from the list (regardless of disk success)
  if (nodeType !== 'zip-subdir') {
    var pred = _rawNodePredicate(curDir, item, nodeType, packId, rootHandle);
    if (pred && typeof syncRawItemsRemoveByPredicate === 'function') syncRawItemsRemoveByPredicate(pred);
  }
  removeItemsByFilter(function(it) { return nodeItems.indexOf(it) >= 0; });
  if (errors.length) {
    showMsg(T('gfDelPartialListOnly'));
    console.warn('deleteNodeFromDisk errors:', errors);
  } else {
    showMsg(T('gfDelRemovedDisk'));
  }
}

if (typeof ShortcutHints !== 'undefined' && typeof ShortcutHints.register === 'function') {
  (function registerGalleryHints() {
    var inGallery = function(ctx) {
      return !ctx.modal && !ctx.dropdown && !!(ctx.gallery && ctx.gallery.active);
    };
    var paneSel = function(ctx, id) {
      if (typeof document === 'undefined') return null;
      var paneId = (ctx.gallery && ctx.gallery.isVidActive) ? 'gallery-pane-video' : 'gallery-pane-image';
      var pane = document.getElementById(paneId);
      return (pane && pane.querySelector('#' + id)) || document.getElementById(id);
    };
    ShortcutHints.register([
      {
        id: 'gallery.trim-cancel',
        binding: { key: 'Escape' },
        group: 'page',
        priority: 85,
        labelKey: 'shActGalTrimCancel',
        when: function(ctx) { return inGallery(ctx) && ctx.gallery.trimMode; },
        target: '#ge-tm-cancel'
      },
      {
        id: 'gallery.close-meta',
        binding: { key: 'Escape' },
        group: 'page',
        priority: 85,
        labelKey: 'shActGalCloseMeta',
        when: function(ctx) { return inGallery(ctx) && ctx.gallery.metaOverlayEnabled; },
        target: function(ctx) { return paneSel(ctx, 'gallery-meta-btn'); }
      },
      {
        id: 'gallery.exit-fullscreen',
        actionId: 'gallery.exit-fullscreen',
        extraKeys: ['Enter'],
        group: 'page',
        priority: 65,
        labelKey: 'shActGalExitFs',
        when: function(ctx) { return inGallery(ctx) && ctx.fullscreen; }
      },
      {
        id: 'gallery.toggle-split',
        actionId: 'gallery.toggle-split',
        group: 'page',
        priority: 55,
        labelKey: 'shActGalSplit',
        when: inGallery,
        target: function(ctx) { return paneSel(ctx, 'gallery-split-btn'); }
      },
      {
        id: 'gallery.toggle-media',
        actionId: 'gallery.toggle-media',
        group: 'page',
        priority: 55,
        labelKey: 'shActGalMedia',
        when: function(ctx) { return inGallery(ctx) && ctx.gallery.viewMode !== 'split'; },
        target: '#gallery-mode-btn'
      },
      {
        id: 'gallery.switch-focus',
        actionId: 'gallery.switch-focus',
        group: 'page',
        priority: 55,
        labelKey: 'shActGalFocus',
        when: function(ctx) { return inGallery(ctx) && ctx.gallery.viewMode === 'split'; }
      },
      {
        id: 'gallery.edit-media',
        binding: GALLERY_LOCAL_SHORTCUTS.editMedia,
        group: 'page',
        priority: 55,
        labelKey: 'shActGalEdit',
        when: inGallery,
        target: function(ctx) { return paneSel(ctx, 'gallery-edit-btn'); }
      },
      {
        id: 'gallery.toggle-fullscreen',
        actionId: 'gallery.toggle-fullscreen',
        group: 'page',
        priority: 55,
        labelKey: 'shActFullscreen',
        when: inGallery,
        target: function(ctx) { return paneSel(ctx, 'gallery-fs-btn'); }
      },
      {
        id: 'gallery.toggle-tree',
        actionId: 'gallery.toggle-tree',
        group: 'page',
        priority: 55,
        labelKey: 'shActGalTree',
        when: inGallery,
        target: function(ctx) {
          return paneSel(ctx, (ctx.gallery && ctx.gallery.isVidActive) ? 'gallery-vid-tree-btn' : 'gallery-tree-btn');
        }
      },
      {
        id: 'gallery.clear-tree',
        actionId: 'gallery.clear-tree',
        group: 'page',
        priority: 55,
        labelKey: 'shActGalClearTree',
        when: function(ctx) { return inGallery(ctx) && ctx.gallery.treeOpen; },
        target: function(ctx) {
          return paneSel(ctx, (ctx.gallery && ctx.gallery.isVidActive) ? 'gallery-vid-clear-btn' : 'gallery-clear-btn');
        }
      },
      {
        id: 'gallery.toggle-exclude',
        actionId: 'gallery.toggle-exclude',
        group: 'page',
        priority: 55,
        labelKey: 'shActGalToggleExclude',
        when: inGallery,
        target: '#gallery-exclude-btn'
      },
      {
        id: 'gallery.exclude-hash',
        actionId: 'gallery.exclude-hash',
        group: 'page',
        priority: 55,
        labelKey: 'shActGalExclude',
        when: function(ctx) { return inGallery(ctx) && !ctx.gallery.isVidActive; }
      },
      {
        id: 'gallery.unexclude-hash',
        actionId: 'gallery.unexclude-hash',
        group: 'page',
        priority: 55,
        labelKey: 'shActGalUnexclude',
        when: function(ctx) { return inGallery(ctx) && !ctx.gallery.isVidActive; }
      },
      {
        id: 'gallery.delete-mark',
        binding: GALLERY_LOCAL_SHORTCUTS.deleteMark,
        group: 'page',
        priority: 55,
        labelKey: 'shActGalDelMark',
        when: inGallery
      },
      {
        id: 'gallery.delete-item',
        binding: GALLERY_LOCAL_SHORTCUTS.deleteItem,
        group: 'page',
        priority: 55,
        labelKey: 'shActGalDelItem',
        when: inGallery
      },
      {
        id: 'gallery.delete-zip',
        binding: GALLERY_LOCAL_SHORTCUTS.deleteZip,
        group: 'page',
        priority: 55,
        labelKey: 'shActGalDelZip',
        when: inGallery
      },
      // AI Review navigation (shadows image arrows & space when active)
      {
        id: 'gallery.review-prev',
        binding: { key: 'ArrowLeft' },
        group: 'page',
        priority: 70,
        labelKey: 'shActGalReviewPrev',
        when: function(ctx) { return inGallery(ctx) && !ctx.gallery.isVidActive && !ctx.fullscreen && ctx.gallery.reviewNav; },
        target: '#gallery-prev-btn'
      },
      {
        id: 'gallery.review-next',
        binding: { key: 'ArrowRight' },
        group: 'page',
        priority: 70,
        labelKey: 'shActGalReviewNext',
        when: function(ctx) { return inGallery(ctx) && !ctx.gallery.isVidActive && !ctx.fullscreen && ctx.gallery.reviewNav; },
        target: '#gallery-next-btn'
      },
      {
        id: 'gallery.review-prev-node',
        binding: { key: 'ArrowUp' },
        group: 'page',
        priority: 70,
        labelKey: 'shActGalReviewPrevNode',
        when: function(ctx) { return inGallery(ctx) && !ctx.gallery.isVidActive && !ctx.fullscreen && ctx.gallery.reviewNav; },
        target: '#gallery-prev-folder-btn'
      },
      {
        id: 'gallery.review-next-node',
        binding: { key: 'ArrowDown' },
        group: 'page',
        priority: 70,
        labelKey: 'shActGalReviewNextNode',
        when: function(ctx) { return inGallery(ctx) && !ctx.gallery.isVidActive && !ctx.fullscreen && ctx.gallery.reviewNav; },
        target: '#gallery-next-folder-btn'
      },
      {
        id: 'gallery.review-mark',
        binding: { key: ' ' },
        group: 'page',
        priority: 70,
        labelKey: 'shActGalReviewMark',
        when: function(ctx) { return inGallery(ctx) && !ctx.gallery.isVidActive && !ctx.fullscreen && ctx.gallery.reviewNav; }
      },
      // Image mode navigation & autoplay
      {
        id: 'gallery.prev',
        actionId: 'gallery.prev',
        extraKeys: ['PageUp'],
        group: 'page',
        priority: 55,
        labelKey: 'shActGalPrev',
        when: function(ctx) { return inGallery(ctx) && !ctx.gallery.isVidActive && (ctx.fullscreen || !ctx.gallery.reviewNav); },
        target: '#gallery-prev-btn'
      },
      {
        id: 'gallery.next',
        actionId: 'gallery.next',
        extraKeys: ['PageDown', 'Space'],
        group: 'page',
        priority: 55,
        labelKey: 'shActGalNext',
        when: function(ctx) { return inGallery(ctx) && !ctx.gallery.isVidActive && (ctx.fullscreen || !ctx.gallery.reviewNav); },
        target: '#gallery-next-btn'
      },
      {
        id: 'gallery.prev-folder',
        actionId: 'gallery.prev-folder',
        group: 'page',
        priority: 55,
        labelKey: 'shActGalPrevFolder',
        when: function(ctx) { return inGallery(ctx) && !ctx.gallery.isVidActive && (ctx.fullscreen || !ctx.gallery.reviewNav); },
        target: '#gallery-prev-folder-btn'
      },
      {
        id: 'gallery.next-folder',
        actionId: 'gallery.next-folder',
        group: 'page',
        priority: 55,
        labelKey: 'shActGalNextFolder',
        when: function(ctx) { return inGallery(ctx) && !ctx.gallery.isVidActive && (ctx.fullscreen || !ctx.gallery.reviewNav); },
        target: '#gallery-next-folder-btn'
      },
      {
        id: 'gallery.toggle-autoplay',
        actionId: 'gallery.toggle-autoplay',
        group: 'page',
        priority: 55,
        labelKey: 'shActGalAutoplay',
        when: function(ctx) { return inGallery(ctx) && !ctx.gallery.isVidActive; },
        target: '#gallery-autoplay-btn'
      },
      {
        id: 'gallery.autoplay-interval',
        keyText: '1–9',
        group: 'page',
        priority: 50,
        shadowKey: 'gallery-digits-1-9',
        labelKey: 'shActGalAutoplayInt',
        when: function(ctx) { return inGallery(ctx) && !ctx.gallery.isVidActive; }
      },
      // Video / animated-image mode controls
      {
        id: 'gallery.vid-play',
        binding: GALLERY_LOCAL_SHORTCUTS.vidPlay,
        group: 'page',
        priority: 60,
        labelKey: 'shActGalVidPlay',
        when: function(ctx) { return inGallery(ctx) && ctx.gallery.isVidActive && !ctx.gallery.isAnimMode; },
        target: '#gallery-vid-play'
      },
      {
        id: 'gallery.anim-replay',
        binding: GALLERY_LOCAL_SHORTCUTS.vidPlay,
        group: 'page',
        priority: 60,
        labelKey: 'shActGalAnimReplay',
        when: function(ctx) { return inGallery(ctx) && ctx.gallery.isVidActive && ctx.gallery.isAnimMode; }
      },
      {
        id: 'gallery.vid-prev',
        binding: GALLERY_LOCAL_SHORTCUTS.vidPrevItem,
        group: 'page',
        priority: 60,
        labelKey: 'shActGalVidPrev',
        when: function(ctx) { return inGallery(ctx) && ctx.gallery.isVidActive && (!ctx.fullscreen || ctx.gallery.isAnimMode); },
        target: '#gallery-vid-prev-btn'
      },
      {
        id: 'gallery.vid-next',
        binding: GALLERY_LOCAL_SHORTCUTS.vidNextItem,
        group: 'page',
        priority: 60,
        labelKey: 'shActGalVidNext',
        when: function(ctx) { return inGallery(ctx) && ctx.gallery.isVidActive && (!ctx.fullscreen || ctx.gallery.isAnimMode); },
        target: '#gallery-vid-next-btn'
      },
      {
        id: 'gallery.vid-seek-back',
        binding: GALLERY_LOCAL_SHORTCUTS.vidSeekBack,
        group: 'page',
        priority: 60,
        labelKey: 'shActGalVidSeekBack',
        when: function(ctx) { return inGallery(ctx) && ctx.gallery.isVidActive && !ctx.gallery.isAnimMode; }
      },
      {
        id: 'gallery.vid-seek-fwd',
        binding: GALLERY_LOCAL_SHORTCUTS.vidSeekFwd,
        group: 'page',
        priority: 60,
        labelKey: 'shActGalVidSeekFwd',
        when: function(ctx) { return inGallery(ctx) && ctx.gallery.isVidActive && !ctx.gallery.isAnimMode; }
      },
      {
        id: 'gallery.vid-volume',
        formatKey: function(ctx) { return ctx.fullscreen ? '1–9 / ↑ / ↓' : '1–9'; },
        group: 'page',
        priority: 60,
        shadowKey: 'gallery-digits-1-9',
        labelKey: 'shActGalVidVol',
        when: function(ctx) { return inGallery(ctx) && ctx.gallery.isVidActive && !ctx.gallery.isAnimMode; },
        target: '#gallery-vol-btn'
      }
    ]);
  })();
}