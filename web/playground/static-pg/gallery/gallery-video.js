// gallery-video.js — Gallery video playback, bounded warm-up, and controls.

'use strict';

function updateVideoDirStructure() {
  galleryState.videoDirMap = {};
  galleryState.videoDirPathList = [];
  for (var i = 0; i < galleryState.videoItems.length; i++) {
    var item = galleryState.videoItems[i];
    var dir = getDirPath(item.path);
    if (!galleryState.videoDirMap[dir]) {
      galleryState.videoDirMap[dir] = [];
      galleryState.videoDirPathList.push(dir);
    }
    galleryState.videoDirMap[dir].push(i);
  }
}

function isValidDuration(d) {
  return typeof d === 'number' && Number.isFinite(d) && d > 0;
}

// safePlayVideo 统一捕获 HTMLMediaElement.play() 的 Promise 拒绝
// （如快速切条或自动播放策略触发的 AbortError / NotAllowedError）。
function safePlayVideo(vidEl) {
  if (!vidEl || typeof vidEl.play !== 'function') return;
  try {
    var p = vidEl.play();
    if (p && typeof p.catch === 'function') {
      p.catch(function() {});
    }
  } catch (e) {}
}

// ---------- 轻量单并发可中止头部预热（严守 HTTP/1.1 6 连接池预算） ----------
// 绝不在 DOM 中挂载隐藏 <video preload="auto"> 元素，避免长连接耗尽连接池与
// Windows 文件句柄锁死。仅在主视频就绪后延迟发起一次最多 1 MiB 的 Range 预热，
// 读完即释放连接，复用后端 Cache-Control: private, max-age=300 缓存。
var _videoWarmAbort = null;
var _videoWarmTimer = null;
var _videoWarmedURLs = [];
var VIDEO_WARM_MAX_URLS = 32;
var VIDEO_WARM_BYTES = 1048576; // 1 MiB
var VIDEO_WARM_DELAY_MS = 250;

function cancelVideoPreload() {
  if (_videoWarmTimer) {
    clearTimeout(_videoWarmTimer);
    _videoWarmTimer = null;
  }
  if (_videoWarmAbort) {
    try { _videoWarmAbort.abort(); } catch (e) {}
    _videoWarmAbort = null;
  }
}

function _isVideoWarmed(url) {
  return _videoWarmedURLs.indexOf(url) >= 0;
}

function _markVideoWarmed(url) {
  if (!url) return;
  var pos = _videoWarmedURLs.indexOf(url);
  if (pos >= 0) _videoWarmedURLs.splice(pos, 1);
  _videoWarmedURLs.push(url);
  while (_videoWarmedURLs.length > VIDEO_WARM_MAX_URLS) {
    _videoWarmedURLs.shift();
  }
}

function _resolveDirectVideoURL(item) {
  if (!item) return null;
  if (item.mainURL && String(item.mainURL).indexOf('/api/gallery/file') === 0) {
    return item.mainURL;
  }
  if (typeof getVideoStreamURL === 'function') {
    var u = getVideoStreamURL(item);
    if (u && String(u).indexOf('/api/gallery/file') === 0) return u;
  }
  return null;
}

function scheduleNextVideoWarm(curIdx) {
  cancelVideoPreload();
  if (typeof fetch !== 'function') return;
  var items = galleryState.videoItems || [];
  var n = items.length;
  if (n <= 1 || curIdx < 0 || curIdx >= n) return;
  var nextIdx = (curIdx + 1) % n;
  var nextItem = items[nextIdx];
  if (!nextItem || isAnimatedImg(nextItem)) return;
  var nextURL = _resolveDirectVideoURL(nextItem);
  if (!nextURL || _isVideoWarmed(nextURL)) return;

  _videoWarmTimer = setTimeout(function() {
    _videoWarmTimer = null;
    if (galleryState.videoIndex !== curIdx) return;
    if (galleryState.videoItems[nextIdx] !== nextItem) return;
    var ctrl = (typeof AbortController === 'function') ? new AbortController() : null;
    _videoWarmAbort = ctrl;
    var opts = { headers: { Range: 'bytes=0-' + (VIDEO_WARM_BYTES - 1) } };
    if (ctrl) opts.signal = ctrl.signal;
    fetch(nextURL, opts).then(function(r) {
      if (!r || (!r.ok && r.status !== 206)) return null;
      return (typeof r.arrayBuffer === 'function') ? r.arrayBuffer() : null;
    }).then(function(buf) {
      if (buf && (!ctrl || !ctrl.signal.aborted)) {
        _markVideoWarmed(nextURL);
      }
    }).catch(function() {
      // 取消或网络波动静默忽略，不影响主播放链路
    }).finally(function() {
      if (_videoWarmAbort === ctrl) _videoWarmAbort = null;
    });
  }, VIDEO_WARM_DELAY_MS);
}

// ---------- 加载/缓冲/错误状态徽标 ----------
var _videoStatusTimer = null;

function showVideoStatus(text, isError, delayMs) {
  if (_videoStatusTimer) {
    clearTimeout(_videoStatusTimer);
    _videoStatusTimer = null;
  }
  var apply = function() {
    var el = document.getElementById('gallery-video-status');
    if (!el) return;
    el.textContent = text || '';
    if (el.classList) el.classList.toggle('is-error', !!isError);
    el.style.display = text ? '' : 'none';
  };
  if (delayMs && delayMs > 0) {
    _videoStatusTimer = setTimeout(function() {
      _videoStatusTimer = null;
      apply();
    }, delayMs);
  } else {
    apply();
  }
}

function hideVideoStatus() {
  if (_videoStatusTimer) {
    clearTimeout(_videoStatusTimer);
    _videoStatusTimer = null;
  }
  var el = document.getElementById('gallery-video-status');
  if (!el) return;
  el.textContent = '';
  if (el.classList) el.classList.remove('is-error');
  el.style.display = 'none';
}

function resetVideoUIControls() {
  hideVideoStatus();
  var seeker = document.getElementById('gallery-video-seeker');
  if (seeker) {
    seeker.min = '0';
    seeker.max = '100';
    seeker.step = '0.1';
    seeker.value = '0';
  }
  var timeTxt = document.getElementById('gallery-vid-time');
  if (timeTxt) {
    timeTxt.textContent = '00:00 / 00:00';
  }
}

// resetVideoElement 立即停止并释放旧视频连接与 Windows 文件句柄。
function resetVideoElement(vidEl) {
  if (!vidEl) return;
  if (typeof vidEl._cleanupSeekTimer === 'function') {
    try { vidEl._cleanupSeekTimer(); } catch (e) {}
  }
  var prevSwitching = !!galleryState._videoSwitching;
  galleryState._videoSwitching = true;
  try {
    if (vidEl._pendingMetaHandler && typeof vidEl.removeEventListener === 'function') {
      vidEl.removeEventListener('loadedmetadata', vidEl._pendingMetaHandler);
      vidEl._pendingMetaHandler = null;
    }
  } catch (e) {}
  try { vidEl.pause(); } catch (e) {}
  try {
    var hasSrc = (typeof vidEl.getAttribute === 'function')
      ? (vidEl.getAttribute('src') !== null)
      : !!vidEl.src;
    if (hasSrc) {
      vidEl.removeAttribute('src');
      if (typeof vidEl.load === 'function') vidEl.load();
    }
  } catch (e) {}
  galleryState._videoSwitching = prevSwitching;
}

function _formatVideoInfoText(index, vidEl) {
  var total = galleryState.videoItems ? galleryState.videoItems.length : 0;
  if (!total || index < 0) return '0 / 0 | Video';
  var base = (index + 1) + ' / ' + total;
  if (vidEl && vidEl.videoWidth > 0 && vidEl.videoHeight > 0) {
    return base + ' | ' + vidEl.videoWidth + 'x' + vidEl.videoHeight;
  }
  return base + ' | Video';
}

function setVideoActive(index) {
  if (!galleryState.videoItems.length) return;
  if (index < 0) index = galleryState.videoItems.length - 1;
  if (index >= galleryState.videoItems.length) index = 0;
  // 主动切条至其他索引时清除残留的布局恢复进度，避免误作用于新视频
  if (galleryState._restoreVideoIndex != null && galleryState._restoreVideoIndex !== index) {
    galleryState._restoreVideoTime = null;
    galleryState._restoreVideoPaused = null;
    galleryState._restoreVideoSrc = null;
    galleryState._restoreVideoIndex = null;
  }
  galleryState.videoIndex = index;
  cancelVideoPreload();
  renderActiveVideo(index);
  // 局部 O(1) 高亮切换，避免重建视频树 DOM、重置滚动条或误刷图片树
  if (typeof updateVideoTreeActive === 'function') {
    updateVideoTreeActive(index);
  } else if (typeof renderVideoTreePanel === 'function') {
    renderVideoTreePanel();
  }
}

function _applyVideoSource(vidEl, targetURL, seq, index) {
  if (!vidEl || !targetURL) return;
  var restoreTime = null;
  var restorePaused = null;
  var hasPendingRestore = (typeof galleryState._restoreVideoTime === 'number' && galleryState._restoreVideoTime > 0) ||
    (typeof galleryState._restoreVideoPaused === 'boolean');
  if (hasPendingRestore) {
    var rSrc = galleryState._restoreVideoSrc;
    var rIdx = galleryState._restoreVideoIndex;
    var restoreMatches = (rSrc ? (rSrc === targetURL) : (rIdx == null || rIdx === index));
    if (restoreMatches) {
      restoreTime = (typeof galleryState._restoreVideoTime === 'number' && galleryState._restoreVideoTime > 0)
        ? galleryState._restoreVideoTime : null;
      restorePaused = (typeof galleryState._restoreVideoPaused === 'boolean')
        ? galleryState._restoreVideoPaused : null;
    }
    galleryState._restoreVideoTime = null;
    galleryState._restoreVideoPaused = null;
    galleryState._restoreVideoSrc = null;
    galleryState._restoreVideoIndex = null;
  }

  if (restorePaused !== null) {
    galleryState.videoPlayingState = !restorePaused;
  }

  // 使用原始 src 属性比较（而非 vidEl.src 绝对 URL），避免重复点击同条目重载丢缓冲
  var curAttr = (typeof vidEl.getAttribute === 'function') ? vidEl.getAttribute('src') : vidEl.src;
  var sameSrc = (curAttr === targetURL);

  var v = (galleryState.videoVolume != null) ? galleryState.videoVolume : 80;
  vidEl.volume = galleryState.videoMuted ? 0 : (v / 100);
  vidEl.muted = !!galleryState.videoMuted;
  updateVolumeUI(v, galleryState.videoMuted);

  if (vidEl._pendingMetaHandler && typeof vidEl.removeEventListener === 'function') {
    vidEl.removeEventListener('loadedmetadata', vidEl._pendingMetaHandler);
    vidEl._pendingMetaHandler = null;
  }

  var applied = false;
  var applyReadyState = function() {
    if (applied) return;
    if (galleryState._videoLoadSeq !== seq || galleryState.videoIndex !== index) return;
    applied = true;
    if (vidEl._pendingMetaHandler && typeof vidEl.removeEventListener === 'function') {
      vidEl.removeEventListener('loadedmetadata', vidEl._pendingMetaHandler);
      vidEl._pendingMetaHandler = null;
    }
    galleryState._videoSwitching = false;
    if (restoreTime !== null) {
      var targetT = isValidDuration(vidEl.duration) ? Math.min(restoreTime, vidEl.duration) : restoreTime;
      try { vidEl.currentTime = targetT; } catch (e) {}
    }
    // 读取实时 galleryState.videoPlayingState，避免加载期间用户手动暂停后被晚到的 loadedmetadata 重新拉起播放
    if (galleryState.videoPlayingState === true) {
      safePlayVideo(vidEl);
    } else {
      try { vidEl.pause(); } catch (e) {}
    }
  };

  if (!sameSrc) {
    resetVideoUIControls();
    showVideoStatus('Loading...', false, 180);
    galleryState._videoSwitching = true;
    vidEl.preload = 'metadata';
    if (typeof vidEl.setAttribute === 'function') {
      vidEl.setAttribute('src', targetURL);
    } else {
      vidEl.src = targetURL;
    }
    if (vidEl.readyState >= 1) {
      applyReadyState();
    } else {
      if (typeof vidEl.addEventListener === 'function') {
        vidEl._pendingMetaHandler = applyReadyState;
        vidEl.addEventListener('loadedmetadata', applyReadyState);
      }
      // 无待恢复进度且意图为播放时立即发起 play()，降低首帧等待
      if (galleryState.videoPlayingState === true && restoreTime === null) {
        safePlayVideo(vidEl);
      }
    }
  } else {
    if (vidEl.readyState >= 1) {
      applyReadyState();
    } else if (typeof vidEl.addEventListener === 'function') {
      vidEl._pendingMetaHandler = applyReadyState;
      vidEl.addEventListener('loadedmetadata', applyReadyState);
    }
  }
}

function renderActiveVideo(index) {
  var seq = (galleryState._videoLoadSeq = (galleryState._videoLoadSeq || 0) + 1);
  cancelVideoPreload();

  var item = galleryState.videoItems[index];
  var vidEl = document.getElementById('gallery-main-video');
  var animEl = document.getElementById('gallery-main-anim');
  var pathEl = document.getElementById('gallery-video-path') || document.getElementById('gallery-path');
  var info = document.getElementById('gallery-video-info') || document.getElementById('gallery-info');

  if (!item) {
    resetVideoElement(vidEl);
    if (animEl) animEl.removeAttribute('src');
    resetVideoUIControls();
    galleryState.videoURL = null;
    if (pathEl) { pathEl.textContent = '-'; pathEl.removeAttribute('data-tooltip'); }
    if (info) info.textContent = '0 / 0 | Video';
    return;
  }

  if (pathEl) {
    var displayPath = item.path || item.name || '';
    pathEl.textContent = displayPath;
    pathEl.setAttribute('data-tooltip', displayPath);
  }

  var isAnim = isAnimatedImg(item);
  applyVideoPaneMode(isAnim);

  // 同步快路径：后端直出流式 URL（grant / asset）直接走原生 Range 播放，避免全量 blob 下载
  try {
    var syncURL = null;
    if (item.mainURL && String(item.mainURL).indexOf('/api/') === 0) {
      syncURL = item.mainURL;
    } else if (typeof getVideoStreamURL === 'function') {
      syncURL = getVideoStreamURL(item);
    }
    if (syncURL) {
      item.mainURL = syncURL;
      galleryState.videoURL = syncURL;
      if (isAnim) {
        if (animEl && animEl.getAttribute('src') !== syncURL) animEl.setAttribute('src', syncURL);
        galleryState.videoPlayingState = true;
      } else if (vidEl) {
        _applyVideoSource(vidEl, syncURL, seq, index);
      }
      if (info) info.textContent = _formatVideoInfoText(index, isAnim ? null : vidEl);
      autoBalanceFullscreenSplitRatio();
      renderMetaSidebar(true);
      return;
    }
  } catch (e) {}

  // 进入异步 ensureMainSrc（如 FSAA 句柄或归档读取）前，若旧 <video> 正在播放其他条目，
  // 必须先暂停并卸载旧流，避免等待期间旧视频继续出声与占用连接/文件句柄。
  if (!isAnim && vidEl) {
    var curVidAttr = (typeof vidEl.getAttribute === 'function') ? vidEl.getAttribute('src') : vidEl.src;
    if (!item.mainURL || curVidAttr !== item.mainURL) {
      resetVideoElement(vidEl);
      resetVideoUIControls();
      showVideoStatus('Loading...', false, 180);
    }
  }

  ensureMainSrc(item).then(function() {
    // 竞态双检：异步加载返回前用户可能已切换至其他视频
    if (galleryState._videoLoadSeq !== seq || galleryState.videoIndex !== index) return;
    if (isAnim) {
      if (animEl && item.mainURL) {
        galleryState.videoURL = item.mainURL;
        if (animEl.getAttribute('src') !== item.mainURL) {
          animEl.setAttribute('src', item.mainURL);
        }
        galleryState.videoPlayingState = true;
      }
    } else if (vidEl && item.mainURL) {
      galleryState.videoURL = item.mainURL;
      _applyVideoSource(vidEl, item.mainURL, seq, index);
    }
    if (info) info.textContent = _formatVideoInfoText(index, isAnim ? null : vidEl);
    autoBalanceFullscreenSplitRatio();
  }).catch(function(e) { console.warn('renderActiveVideo failed:', e); });

  renderMetaSidebar(true);
}

function updateVolumeUI(volPct, isMuted) {
  if (volPct == null) volPct = (galleryState.videoVolume != null ? galleryState.videoVolume : 80);
  if (isMuted == null) isMuted = !!galleryState.videoMuted;

  var volBtn = document.getElementById('gallery-vol-btn');
  if (volBtn) {
    volBtn.innerHTML = getVolumeIcon(volPct, isMuted);
    volBtn.removeAttribute('data-tooltip');
    volBtn.setAttribute('aria-label', (isMuted || volPct === 0) ? 'Unmute' : ('Volume: ' + volPct + '%'));
  }
  var volSlider = document.getElementById('gallery-vol-slider');
  if (volSlider) {
    volSlider.value = isMuted ? 0 : volPct;
  }
  var volValTxt = document.getElementById('gallery-vol-value');
  if (volValTxt) {
    volValTxt.textContent = (isMuted || volPct === 0) ? '0%' : (volPct + '%');
  }
}

// ---------- animation-mode helpers ------------------------------------
// applyVideoPaneMode 在真实视频与动图（GIF/WebP）之间切换界面与媒体源。
// 切到动图时必须先停止并卸载 <video>，防止后台继续拉流、出声以及触发 onended 误切条。
function applyVideoPaneMode(isAnim) {
  var vidEl = document.getElementById('gallery-main-video');
  var animEl = document.getElementById('gallery-main-anim');
  if (isAnim) {
    resetVideoElement(vidEl);
    hideVideoStatus();
  } else if (animEl) {
    animEl.removeAttribute('src');
  }
  if (vidEl) vidEl.style.display = isAnim ? 'none' : '';
  if (animEl) animEl.style.display = isAnim ? 'block' : 'none';
  var ctrl = document.getElementById('gallery-video-ctrl');
  if (ctrl) ctrl.style.display = isAnim ? 'none' : '';
  var volWrap = document.getElementById('gallery-vol-wrapper') || document.querySelector('.gallery-vol-wrapper');
  if (volWrap) volWrap.style.display = isAnim ? 'none' : '';
  if (isAnim) {
    var playBtn = document.getElementById('gallery-vid-play');
    if (playBtn) playBtn.innerHTML = GALLERY_ICONS.play;
  }
}

function replayAnim() {
  var el = document.getElementById('gallery-main-anim');
  if (!el) return;
  var s = el.getAttribute('src') || galleryState.videoURL || '';
  if (!s) return;
  el.removeAttribute('src');
  void el.offsetWidth;
  el.setAttribute('src', s);
  galleryState.videoPlayingState = true;
}

function stopAnim() {
  var el = document.getElementById('gallery-main-anim');
  if (el) el.removeAttribute('src');
  galleryState.videoPlayingState = false;
  var playBtn = document.getElementById('gallery-vid-play');
  if (playBtn) playBtn.innerHTML = GALLERY_ICONS.play;
}

function _describeVideoError(vidEl) {
  var code = vidEl && vidEl.error ? vidEl.error.code : 0;
  if (code === 4) return 'Video format not supported or source unavailable';
  if (code === 3) return 'Video decode error';
  if (code === 2) return 'Network error while loading video';
  return 'Video failed to load';
}

function bindVideoControls() {
  var vidEl = document.getElementById('gallery-main-video');
  var animEl = document.getElementById('gallery-main-anim');
  var seeker = document.getElementById('gallery-video-seeker');
  var playBtn = document.getElementById('gallery-vid-play');
  var stopBtn = document.getElementById('gallery-vid-stop');
  var volBtn = document.getElementById('gallery-vol-btn');
  var volSlider = document.getElementById('gallery-vol-slider');
  var timeTxt = document.getElementById('gallery-vid-time');

  if (!vidEl && !animEl) return;

  if (animEl) {
    animEl.onload = function() {
      autoBalanceFullscreenSplitRatio();
    };
  }

  if (playBtn) {
    playBtn.onclick = function() {
      var curItem = galleryState.videoItems[galleryState.videoIndex];
      if (curItem && isAnimatedImg(curItem)) {
        replayAnim();
        return;
      }
      if (vidEl) {
        galleryState._videoSwitching = false;
        if (vidEl.paused) safePlayVideo(vidEl);
        else { try { vidEl.pause(); } catch (e) {} }
      }
    };
  }

  if (stopBtn) {
    stopBtn.onclick = function() {
      var curItem = galleryState.videoItems[galleryState.videoIndex];
      if (curItem && isAnimatedImg(curItem)) {
        stopAnim();
        return;
      }
      if (!vidEl) return;
      galleryState._videoSwitching = false;
      try { vidEl.pause(); } catch (e) {}
      try { vidEl.currentTime = 0; } catch (e) {}
      galleryState.videoPlayingState = false;
      if (seeker) seeker.value = '0';
      if (timeTxt && isValidDuration(vidEl.duration)) {
        timeTxt.textContent = formatTime(0) + ' / ' + formatTime(vidEl.duration);
      }
    };
  }

  if (vidEl) {
    var isSeeking = false;
    var seekThrottleTimer = null;
    var pendingSeekTime = null;
    var winSeekCleanup = null;

    var clearSeekTimer = function() {
      if (seekThrottleTimer) {
        clearTimeout(seekThrottleTimer);
        seekThrottleTimer = null;
      }
      if (winSeekCleanup) {
        try { winSeekCleanup(); } catch (e) {}
        winSeekCleanup = null;
      }
      pendingSeekTime = null;
      isSeeking = false;
    };
    vidEl._cleanupSeekTimer = clearSeekTimer;

    var flushPendingSeek = function() {
      if (seekThrottleTimer) {
        clearTimeout(seekThrottleTimer);
        seekThrottleTimer = null;
      }
      if (pendingSeekTime !== null && isValidDuration(vidEl.duration)) {
        var clamped = Math.max(0, Math.min(vidEl.duration, pendingSeekTime));
        pendingSeekTime = null;
        try { vidEl.currentTime = clamped; } catch (e) {}
      }
    };

    vidEl.onplay = function() {
      galleryState._videoSwitching = false;
      galleryState.videoPlayingState = true;
      if (playBtn) playBtn.innerHTML = GALLERY_ICONS.pause;
    };

    vidEl.onpause = function() {
      // 切条更换 src 触发的浏览器隐式 pause 不得覆盖用户原本的播放意图
      if (!galleryState._videoSwitching) {
        galleryState.videoPlayingState = false;
      }
      if (playBtn) playBtn.innerHTML = GALLERY_ICONS.play;
    };

    vidEl.onended = function() {
      var curItem = galleryState.videoItems[galleryState.videoIndex];
      var hasSrc = (typeof vidEl.getAttribute === 'function')
        ? (vidEl.getAttribute('src') !== null)
        : !!vidEl.src;
      if (!hasSrc || (curItem && isAnimatedImg(curItem))) return;
      galleryState.videoPlayingState = true;
      setVideoActive(galleryState.videoIndex + 1);
    };

    vidEl.ontimeupdate = function() {
      if (isSeeking || !isValidDuration(vidEl.duration)) return;
      if (seeker) {
        seeker.value = String(vidEl.currentTime);
      }
      if (timeTxt) {
        timeTxt.textContent = formatTime(vidEl.currentTime) + ' / ' + formatTime(vidEl.duration);
      }
    };

    vidEl.onloadedmetadata = function() {
      var info = document.getElementById('gallery-video-info') || document.getElementById('gallery-info');
      if (info) {
        info.textContent = _formatVideoInfoText(galleryState.videoIndex, vidEl);
      }
      if (isValidDuration(vidEl.duration)) {
        if (seeker) {
          seeker.min = '0';
          seeker.max = String(vidEl.duration);
          seeker.step = vidEl.duration > 600 ? '0.2' : '0.05';
          if (!isSeeking) seeker.value = String(vidEl.currentTime || 0);
        }
        if (timeTxt) {
          timeTxt.textContent = formatTime(vidEl.currentTime || 0) + ' / ' + formatTime(vidEl.duration);
        }
      }
      autoBalanceFullscreenSplitRatio();
    };

    if (typeof vidEl.addEventListener === 'function') {
      var onBuffering = function(label) {
        return function() {
          var hasSrc = (typeof vidEl.getAttribute === 'function')
            ? (vidEl.getAttribute('src') !== null)
            : !!vidEl.src;
          if (!hasSrc) return;
          showVideoStatus(label, false, 180);
        };
      };
      vidEl.addEventListener('loadstart', onBuffering('Loading...'));
      vidEl.addEventListener('waiting', onBuffering('Buffering...'));
      vidEl.addEventListener('stalled', onBuffering('Buffering...'));
      vidEl.addEventListener('seeking', onBuffering('Seeking...'));

      var onReady = function() {
        hideVideoStatus();
      };
      vidEl.addEventListener('playing', onReady);
      vidEl.addEventListener('seeked', onReady);
      vidEl.addEventListener('canplay', function() {
        hideVideoStatus();
        scheduleNextVideoWarm(galleryState.videoIndex);
      });

      vidEl.addEventListener('error', function() {
        var srcAttr = (typeof vidEl.getAttribute === 'function') ? vidEl.getAttribute('src') : vidEl.src;
        if (!srcAttr) return; // 主动卸载清空 src 引发的空事件忽略
        galleryState._videoSwitching = false;
        var baseMsg = _describeVideoError(vidEl);
        showVideoStatus(baseMsg, true, 0);
        if (typeof showMsg === 'function') showMsg(baseMsg, 'gallery-pane-video');
        if (String(srcAttr).indexOf('/api/gallery/file') === 0 && typeof fetch === 'function') {
          var capturedSeq = galleryState._videoLoadSeq;
          fetch(srcAttr, { method: 'HEAD' }).then(function(r) {
            if (galleryState._videoLoadSeq !== capturedSeq || !r) return;
            if (r.status === 403) {
              var msg403 = 'Grant expired — please re-open folder';
              showVideoStatus(msg403, true, 0);
              if (typeof showMsg === 'function') showMsg(msg403, 'gallery-pane-video');
            } else if (r.status === 404) {
              var msg404 = 'Video file not found on disk';
              showVideoStatus(msg404, true, 0);
              if (typeof showMsg === 'function') showMsg(msg404, 'gallery-pane-video');
            }
          }).catch(function() {});
        }
      });
    }

    if (seeker) {
      var unbindWindowSeek = function() {
        if (winSeekCleanup) {
          try { winSeekCleanup(); } catch (e) {}
          winSeekCleanup = null;
        }
      };

      var finishSeek = function() {
        unbindWindowSeek();
        if (!isSeeking && pendingSeekTime === null) return;
        if (isValidDuration(vidEl.duration)) {
          var targetSec = parseFloat(seeker.value);
          if (!isNaN(targetSec)) {
            pendingSeekTime = Math.max(0, Math.min(vidEl.duration, targetSec));
          }
          flushPendingSeek();
        } else if (seekThrottleTimer) {
          clearTimeout(seekThrottleTimer);
          seekThrottleTimer = null;
          pendingSeekTime = null;
        }
        isSeeking = false;
      };

      var beginSeek = function() {
        isSeeking = true;
        // 在 window 上挂一次性兜底释放，防止拖出滑条边界且值未变时松手导致 isSeeking 粘滞
        unbindWindowSeek();
        if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
          var onWinUp = function() { finishSeek(); };
          window.addEventListener('pointerup', onWinUp, true);
          window.addEventListener('pointercancel', onWinUp, true);
          window.addEventListener('mouseup', onWinUp, true);
          winSeekCleanup = function() {
            if (typeof window.removeEventListener === 'function') {
              window.removeEventListener('pointerup', onWinUp, true);
              window.removeEventListener('pointercancel', onWinUp, true);
              window.removeEventListener('mouseup', onWinUp, true);
            }
          };
        }
      };

      if (typeof seeker.addEventListener === 'function') {
        seeker.addEventListener('pointerdown', beginSeek);
        seeker.addEventListener('mousedown', beginSeek);
        seeker.addEventListener('touchstart', beginSeek);
        seeker.addEventListener('pointerup', finishSeek);
        seeker.addEventListener('pointercancel', finishSeek);
        seeker.addEventListener('mouseup', finishSeek);
        seeker.addEventListener('touchend', finishSeek);
        seeker.addEventListener('blur', finishSeek);
      }

      seeker.oninput = function() {
        isSeeking = true;
        if (!isValidDuration(vidEl.duration)) return;
        var targetSec = Math.max(0, Math.min(vidEl.duration, parseFloat(seeker.value) || 0));
        if (timeTxt) {
          timeTxt.textContent = formatTime(targetSec) + ' / ' + formatTime(vidEl.duration);
        }
        pendingSeekTime = targetSec;
        if (!seekThrottleTimer) {
          seekThrottleTimer = setTimeout(flushPendingSeek, 100);
        }
      };

      seeker.onchange = finishSeek;
    }
  }

  if (volSlider) {
    volSlider.oninput = function() {
      var val = parseInt(volSlider.value, 10);
      if (isNaN(val)) val = 0;
      galleryState.videoVolume = val;
      galleryState.videoMuted = (val === 0);
      if (val > 0) galleryState.videoPrevVolume = val;
      if (vidEl) {
        vidEl.volume = val / 100;
        vidEl.muted = (val === 0);
      }
      updateVolumeUI(val, galleryState.videoMuted);
    };
  }

  if (volBtn) {
    volBtn.onclick = function() {
      if (galleryState.videoMuted || galleryState.videoVolume === 0) {
        var restore = (galleryState.videoPrevVolume > 0) ? galleryState.videoPrevVolume : 80;
        galleryState.videoVolume = restore;
        galleryState.videoMuted = false;
        if (vidEl) {
          vidEl.muted = false;
          vidEl.volume = restore / 100;
        }
      } else {
        galleryState.videoPrevVolume = galleryState.videoVolume || 80;
        galleryState.videoVolume = 0;
        galleryState.videoMuted = true;
        if (vidEl) {
          vidEl.muted = true;
          vidEl.volume = 0;
        }
      }
      updateVolumeUI(galleryState.videoVolume, galleryState.videoMuted);
    };
  }
}
