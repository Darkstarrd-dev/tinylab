// gallery-edit-batch.js — batch convert/compress flow, archive mode, zip-outputs/zip-writeback integration.
// Split from gallery-edit.js (refactor Fix 5).
// Backend: internal/api/gallery/edit_handlers.go (zip-outputs/zip-writeback).

// ---------- batch mode helpers ----------------------------------------

// _getSiblingImages returns all items in galleryState.items that share the
// same folder/archive as _editCurrentItem, regardless of how they were loaded
// (backend native picker, File System Access API, drag-drop, or zip). The
// grouping key is chosen per item kind so it mirrors the canonical node
// matcher itemsInNode() in gallery-fullscreen.js:
//   kind 'backend' → rootDirPath (fallback: directory of absPath)
//   kind 'fs'      → rootDirHandle (top-level dir the handle was picked from)
//   kind 'zip'     → zipAbsPath (on-disk archive) or sessionId (FSAA zip)
//   kind 'plain'   → excluded (single blob, no shared folder)
function _dirOfPath(p) {
  if (!p) return '';
  var sep = Math.max(p.lastIndexOf('/'), p.lastIndexOf('\\'));
  return sep >= 0 ? p.substring(0, sep) : '';
}
function _normDir(d) {
  return d ? d.replace(/\\/g, '/').replace(/\/+$/, '') : '';
}
function _getSiblingImages() {
  if (!_editCurrentItem) return [];
  var cur = _editCurrentItem;
  var items = galleryState.items || [];
  var out = [];

  if (cur.kind === 'zip') {
    // Archive grouping: prefer the archive sourceId (/api/archive-registered
    // packs), then the on-disk absolute path (backend folders), then the
    // in-memory session id (legacy FSAA / drag-drop zips). All three are
    // stable pack identifiers shared by every entry of the same archive.
    var zipKey = cur.sourceId || cur.grantId || ('@sess:' + (cur.sessionId || ''));
    for (var i = 0; i < items.length; i++) {
      var it = items[i];
      if (!it || it.kind !== 'zip') continue;
      var k = it.sourceId || it.grantId || ('@sess:' + (it.sessionId || ''));
      if (k === zipKey) out.push(it);
    }
    return out;
  }

  if (cur.kind === 'fs') {
    // FSAA folder grouping: the top-level FileSystemDirectoryHandle saved by
    // walkDir() is identity-equal across all files picked from the same dir.
    var rootHandle = cur.rootDirHandle;
    if (!rootHandle) return [];
    for (var j = 0; j < items.length; j++) {
      var it2 = items[j];
      if (!it2 || it2.kind !== 'fs') continue;
      if (it2.rootDirHandle === rootHandle) out.push(it2);
    }
    return out;
  }

  if (cur.kind === 'backend') {
    var srcDir = cur.rootDirPath ? _normDir(cur.rootDirPath)
                                 : (cur.absPath ? _normDir(_dirOfPath(cur.absPath)) : '');
    if (!srcDir) return [];
    for (var m = 0; m < items.length; m++) {
      var it3 = items[m];
      if (!it3 || it3.kind !== 'backend') continue;
      var itDir = it3.rootDirPath ? _normDir(it3.rootDirPath)
                                  : (it3.absPath ? _normDir(_dirOfPath(it3.absPath)) : '');
      if (itDir === srcDir) out.push(it3);
    }
    return out;
  }

  // kind 'plain' (single pasted blob) and unknown kinds have no disk folder:
  // batching applies to one's siblings, and a lone blob has none.
  return [];
}

// _stripExt returns the name without its last extension ("a.b.png" → "a.b").
function _stripExt(name) {
  if (!name) return '';
  var dot = name.lastIndexOf('.');
  return dot > 0 ? name.substring(0, dot) : name;
}

// _batchOriginZipName derives the zipped-output filename from the current
// edit item's source folder/archive, so the result keeps a recognisable name
// instead of "converted_images.zip". Mirrors the grouping keys used by
// _getSiblingImages: zip items → archive base name (or first path segment for
// FSAA zips), fs items → root dir handle name, backend items → rootDirPath
// base name. Output: "<origin>_converted.zip", base-only + .zip enforced
// server-side to prevent path traversal.
// Derives the output zip/folder name. If the "Set Name" toggle is on, it
// uses the custom name from `ge-img-setname-input`; otherwise falls back to
// the original source folder/archive name. Always sanitised server-side
// (filepath.Base + .zip forced).
function _batchOriginZipName() {
  // Honour the explicit "Set Name" input when present and filled.
  var renameReq = '';
  if (_batchCfg && _batchCfg.renameName) renameReq = _batchCfg.renameName;
  else {
    var cb = document.getElementById('ge-img-setname');
    var el = document.getElementById('ge-img-setname-input');
    if (cb && cb.checked && el) renameReq = (el.value || '').trim();
  }
  if (renameReq) {
    return _stripExt(renameReq) || 'converted_images';
  }
  var stem = _batchOriginStem();
  return stem + '_converted.zip';
}

// _refreshBatchUXVisibility syncs the image dialog's toggle-gated inputs:
function _refreshBatchUXVisibility() {
  function _syncToggle(toggleId, inputIds) {
    var cb = document.getElementById(toggleId);
    if (!cb) return;
    var on = !!cb.checked;
    for (var i = 0; i < inputIds.length; i++) {
      var el = document.getElementById(inputIds[i]);
      if (el) el.disabled = !on;
    }
  }
  _syncToggle('ge-img-setpath', ['ge-dest-dir', 'ge-browse-dir-btn']);
  _syncToggle('ge-img-setname', ['ge-img-setname-input']);
  // Uniform (sequential batch rename) is only meaningful in archive mode
  // (renaming many images). In single mode the toggle itself is disabled so it
  // cannot be turned on; when on (in archive mode) it enables the prefix/digits.
  var archiveOn = _isArchiveMode();
  var uniCb = document.getElementById('ge-img-uniform');
  if (uniCb) {
    uniCb.disabled = !archiveOn;
    var uniOn = archiveOn && uniCb.checked;
    var pEl = document.getElementById('ge-img-uniform-prefix');
    var dEl = document.getElementById('ge-img-uniform-digits');
    if (pEl) pEl.disabled = !uniOn;
    if (dEl) dEl.disabled = !uniOn;
  }
}
function _padNum(n, digits) {
  var s = String(n);
  while (s.length < digits) s = '0' + s;
  return s;
}

// _batchOriginStem returns the original folder/archive stem (no extension,
// no trailing _converted) for use as the custom-name fallback and the
// sequential-rename default folder/zip name.
function _batchOriginStem() {
  var it = _editCurrentItem;
  if (!it) return 'converted_images';
  var stem = '';
  if (it.kind === 'zip') {
    if (it.grantId) stem = (it.zipRel || it.name || 'archive.zip').split(/[\\/]/).pop();
    else stem = (it.path || '').split('/')[0] || it.name || '';
  } else if (it.kind === 'fs' && it.rootDirHandle && it.rootDirHandle.name) {
    stem = it.rootDirHandle.name;
  } else if (it.kind === 'backend' && it.grantId) {
    stem = (it.rel || it.name || 'output').split(/[\\/]/).pop();
  }
  stem = _stripExt(stem) || 'converted_images';
  return stem;
}

// _captureBatchCfg reads the current state of the rename / sequential-rename
// controls so the result handler can honour them even after the controls reset.
function _captureBatchCfg() {
  var uniCb = document.getElementById('ge-img-uniform');
  var uniOn = !!(uniCb && uniCb.checked);
  var prefix = '';
  var digits = 2;
  if (uniOn) {
    var pEl = document.getElementById('ge-img-uniform-prefix');
    var dEl = document.getElementById('ge-img-uniform-digits');
    prefix = (pEl && pEl.value) ? pEl.value.trim() : '';
    digits = dEl ? (parseInt(dEl.value, 10) || 2) : 2;
    if (digits < 1) digits = 1;
    if (!prefix) prefix = T('geRenormPrefixPh');
  }
  var setNameCb = document.getElementById('ge-img-setname');
  var setNameEl = document.getElementById('ge-img-setname-input');
  var renameName = (setNameCb && setNameCb.checked && setNameEl) ? (setNameEl.value || '').trim() : '';
  return { renormalise: uniOn, prefix: prefix, digits: digits, renameName: renameName };
}

var _batchJobs = [];
var _batchTotal = 0;
var _batchDone = 0;
var _batchDest = null;
var _batchParams = null;
var _batchOp = null;
var _batchCompress = false;
// Captured UX options at the moment the batch starts ({ renormalise, prefix,
// digits, renameName }) so _onBatchComplete (which runs async after all jobs
// finish and the controls may have been reset) can still honour them.
var _batchCfg = null;
var _BATCH_CONCURRENCY = 4;
var _batchPollDelays = [100, 150, 300, 600];
var _batchRetryDelays = [150, 300, 600, 1000];
var _batchMax429Retries = 40;
var _batchSeq = 0;
var _batchTimers = [];

function _clearBatchTimers() {
  for (var i = 0; i < _batchTimers.length; i++) {
    clearTimeout(_batchTimers[i].tid);
    try { _batchTimers[i].resolve(); } catch (e) {}
  }
  _batchTimers = [];
}

function _cancelBatchScheduler() {
  _batchSeq++;
  _clearBatchTimers();
}

function _batchDelay(ms, seq) {
  if (seq !== _batchSeq) return Promise.resolve();
  return new Promise(function(resolve) {
    var entry = { tid: null, resolve: resolve };
    entry.tid = setTimeout(function() {
      var idx = _batchTimers.indexOf(entry);
      if (idx >= 0) _batchTimers.splice(idx, 1);
      resolve();
    }, ms);
    _batchTimers.push(entry);
  });
}

function _updateBatchProgressUI() {
  _setProgressStatus(pgT('geBatchProgress', [String(_batchDone), String(_batchTotal)]), false);
  var bar = document.getElementById('ge-progress-bar');
  if (bar) bar.value = _batchTotal > 0 ? Math.round((_batchDone / _batchTotal) * 100) : 0;
}

// _resolveBatchInput resolves the server-side input descriptor for a single
// batch item, mirroring the per-item resolution triggerMediaEditor() already
// uses for single-file editing. Items that already carry an assetId or a
// grantId pass through directly; FSAA/drag-drop files are uploaded to a
// registered asset (/edit/upload-temp); zip entries are extracted to a
// registered asset (/edit/extract-zip-entry) — archive-source items via
// sourceId, legacy sessions/on-disk zips via sessionId/zipAbsPath. Both
// endpoints return { assetId } (no tempPath anymore), which /edit/start
// resolves server-side.
// Returns a promise that resolves to an input descriptor
// { inputAssetId | inputGrantId+inputRel } for /edit/start, or rejects on
// failure.
function _resolveBatchInput(it) {
  if (it.assetId) return Promise.resolve({ inputAssetId: it.assetId });
  if (it.grantId && it.kind !== 'zip') return Promise.resolve({ inputGrantId: it.grantId, inputRel: it.rel || '' });
  if (it.kind === 'zip' && (it.grantId || it.sessionId || it.sourceId)) {
    var body = { zipPath: it.zipPath };
    if (it.sourceId) body.sourceId = it.sourceId;
    else if (it.grantId) body.grantId = it.grantId;
    else body.sessionId = it.sessionId;
    return fetch('/api/gallery/edit/extract-zip-entry', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body)
    }).then(function(r) {
      return r.json().then(function(d) { if (!r.ok) throw new Error(d.error || ('HTTP ' + r.status)); return d; });
    }).then(function(d) { return { inputAssetId: d.assetId }; });
  }
  if (typeof it.getBlob === 'function') {
    return it.getBlob().then(function(blob) {
      return fetch('/api/gallery/edit/upload-temp?name=' + encodeURIComponent(it.name || 'file'), {
        method: 'POST',
        body: blob
      }).then(function(r) {
        return r.json().then(function(d) { if (!r.ok) throw new Error(d.error || ('HTTP ' + r.status)); return d; });
      }).then(function(d) { return { inputAssetId: d.assetId }; });
    });
  }
  return Promise.reject(new Error('no disk path'));
}

function _startBatchItemWithRetry(seq, body) {
  function send(attempt) {
    if (seq !== _batchSeq) return Promise.resolve({ cancelled: true });
    return fetch('/api/gallery/edit/start', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body)
    }).then(function(r) {
      return r.json().catch(function() { return {}; }).then(function(d) {
        if (seq !== _batchSeq) {
          if (r.ok && d && d.jobId) {
            fetch('/api/gallery/edit/cancel/' + encodeURIComponent(d.jobId), { method: 'POST' }).catch(function() {});
          }
          return { cancelled: true };
        }
        if (r.status === 429 && attempt < _batchMax429Retries) {
          var delay = _batchRetryDelays[Math.min(attempt, _batchRetryDelays.length - 1)];
          return _batchDelay(delay, seq).then(function() {
            return send(attempt + 1);
          });
        }
        if (!r.ok) throw new Error((d && d.error) || ('HTTP ' + r.status));
        return d;
      });
    });
  }
  return send(0);
}

function _waitBatchJob(seq, idx, jobId) {
  return new Promise(function(resolve) {
    function poll(attempt) {
      if (seq !== _batchSeq) { resolve(); return; }
      var j0 = _batchJobs[idx];
      if (!j0 || j0.done) { resolve(); return; }
      fetch('/api/gallery/edit/status/' + encodeURIComponent(jobId))
        .then(function(r) {
          return r.json().catch(function() { return {}; }).then(function(data) {
            return { ok: r.ok, status: r.status, data: data };
          });
        })
        .then(function(res) {
          if (seq !== _batchSeq) { resolve(); return; }
          var j = _batchJobs[idx];
          if (!j || j.done) { resolve(); return; }
          var data = res.data || {};
          if (!res.ok) {
            j.done = true;
            j.error = data.error || ('HTTP ' + res.status);
            _batchDone++;
            _updateBatchProgressUI();
            resolve();
            return;
          }
          if (data.command || data.logTail) {
            var block = _geConsoleBlock(jobId, (j.item && j.item.name) || '');
            if (block) {
              var cmdEl = block.querySelector('.ge-console-block-cmd');
              if (cmdEl && data.command) cmdEl.textContent = '$ ' + data.command;
              var logEl = block.querySelector('.ge-console-block-log');
              if (logEl && data.logTail) { logEl.textContent = data.logTail; logEl.scrollTop = logEl.scrollHeight; }
            }
          }
          if (data.status === 'running') {
            var delay = _batchPollDelays[Math.min(attempt, _batchPollDelays.length - 1)];
            _batchDelay(delay, seq).then(function() {
              poll(attempt + 1);
            });
            return;
          }
          j.done = true;
          if (data.status === 'completed') {
            j.overwritten = !!data.overwritten;
            j.assetId = data.assetId;
            j.outputName = data.outputName;
          } else {
            j.error = data.error || data.status || 'failed';
          }
          _batchDone++;
          _updateBatchProgressUI();
          resolve();
        })
        .catch(function(err) {
          if (seq === _batchSeq) {
            var j = _batchJobs[idx];
            if (j && !j.done) {
              j.done = true;
              j.error = (err && err.message) || String(err);
              _batchDone++;
              _updateBatchProgressUI();
            }
          }
          resolve();
        });
    }
    poll(0);
  });
}

function _startBatch(op, params, dest, compress, targets) {
  var siblings = (targets && targets.length) ? targets : _getSiblingImages();
  if (siblings.length === 0) {
    var re0 = document.getElementById('ge-result-area');
    if (re0) { re0.innerHTML = '<div class="gallery-edit-result" style="border-color:var(--danger)"><span style="color:var(--danger);font-weight:600">' + escapeHtml(T('geNoBatchItems')) + '</span></div>'; re0.style.display = 'block'; }
    return;
  }
  var seq = ++_batchSeq;
  _clearBatchTimers();
  _batchJobs = [];
  _batchTotal = siblings.length;
  _batchDone = 0;
  _batchDest = dest;
  _batchParams = params;
  _batchOp = op;
  _batchCompress = !!compress;
  _geActiveJob = { kind: 'batch', mediaType: _editMediaType, item: _editCurrentItem, probe: _editProbe };
  _geBatchPollingEnabled = true;

  // Capture the user's UX choices once, so the async _onBatchComplete path
  // (which runs after all polling finishes and the controls may have been
  // reset by then) can still honour rename / sequential-rename.
  _batchCfg = _captureBatchCfg();

  // In compress mode, force save-to-dir (never overwrite) and use the
  // download default dir when the user left the directory empty.
  var batchDest = dest;
  if (_batchCompress) {
    batchDest = { overwrite: false, outputDir: dest.outputDir || _editDefaultDir || '' };
  }

  // Pre-compute each sibling's output stem (no extension; server appends the
  // format extension). Sequential-rename overrides the per-item original name.
  var digits = (_batchCfg && _batchCfg.renormalise) ? Math.max(1, parseInt(_batchCfg.digits, 10) || 2) : 0;

  _stopPolling();
  var resultEl = document.getElementById('ge-result-area');
  if (resultEl) { resultEl.innerHTML = ''; resultEl.style.display = 'none'; }
  _showProgressSection();
  _updateBatchProgressUI();

  for (var i = 0; i < siblings.length; i++) {
    var it = siblings[i];
    var job = { item: it, jobId: null, done: false, error: null, outStem: '' };
    job.outStem = digits > 0
      ? (_batchCfg.prefix || T('geRenormPrefixPh')) + _padNum(i + 1, digits)
      : (_batchTotal === 1 && _batchCfg && _batchCfg.renameName ? _batchCfg.renameName : '');
    _batchJobs.push(job);
  }

  // Sliding-window worker pool capped at _BATCH_CONCURRENCY (matches server
  // maxConcurrentJobs = 4): each worker waits for its ffmpeg job to finish
  // before claiming the next item, preventing /edit/start 429 bursts.
  var concurrency = Math.min(_BATCH_CONCURRENCY, _batchJobs.length);
  var nextIdx = 0;
  function runWorker() {
    if (seq !== _batchSeq || nextIdx >= _batchJobs.length) {
      return Promise.resolve();
    }
    var idx = nextIdx++;
    var job = _batchJobs[idx];
    var item = siblings[idx];
    var outStem = job.outStem;
    return _resolveBatchInput(item).then(function(inputPath) {
      if (seq !== _batchSeq) return { cancelled: true };
      var ow = !!(dest && dest.overwrite);
      var body = {
        inputAssetId: inputPath.inputAssetId,
        inputGrantId: inputPath.inputGrantId,
        inputRel: inputPath.inputRel,
        operation: op,
        overwrite: ow,
        params: params
      };
      if (outStem && !ow) body.outputName = outStem;
      return _startBatchItemWithRetry(seq, body);
    }).then(function(data) {
      if (seq !== _batchSeq || !data || data.cancelled) return;
      var j = _batchJobs[idx];
      if (!j || j.done) return;
      j.jobId = data.jobId;
      return _waitBatchJob(seq, idx, data.jobId);
    }).catch(function(err) {
      if (seq !== _batchSeq) return;
      var j = _batchJobs[idx];
      if (!j || j.done) return;
      j.done = true;
      j.error = (err && err.message) || String(err);
      _batchDone++;
      _updateBatchProgressUI();
    }).then(function() {
      if (seq !== _batchSeq) return;
      return runWorker();
    });
  }

  var workers = [];
  for (var w = 0; w < concurrency; w++) {
    workers.push(runWorker());
  }
  Promise.all(workers).then(function() {
    if (seq !== _batchSeq) return;
    _clearBatchTimers();
    _onBatchComplete();
  });
}

// _refreshTreeBatchOutputs refreshes gallery items after an in-place
// (overwrite) tree batch:
// - Same format (png→png): invalidates cache for the overwritten item and refreshes thumbs/view.
// - Cross format (png→webp): retains the original item (which is NOT deleted on disk)
//   and adds a new item for the converted format to galleryState.items.
function _refreshTreeBatchOutputs() {
  if (typeof galleryState === 'undefined' || !galleryState.items) return;
  var curChanged = false;
  for (var i = 0; i < _batchJobs.length; i++) {
    var j = _batchJobs[i];
    if (!j || j.error || !j.overwritten || !j.item || !j.outputName) continue;

    var sep = Math.max((j.item.rel || '').lastIndexOf('/'), (j.item.rel || '').lastIndexOf('\\'));
    var newRel = (sep >= 0 ? j.item.rel.substring(0, sep + 1) : '') + j.outputName;

    if (j.item.name === j.outputName) {
      // 相同格式覆盖：源文件在磁盘上被同名替换，递增 _cacheBust 绕过 300s HTTP 强缓存并重置缩略图
      if (j.item.mainURL && j.item.mainURL.indexOf('blob:') === 0 && typeof FsApi !== 'undefined') FsApi.BlobTracker.revoke(j.item.mainURL);
      if (j.item.thumbURL && j.item.thumbURL.indexOf('blob:') === 0 && typeof FsApi !== 'undefined') FsApi.BlobTracker.revoke(j.item.thumbURL);
      j.item.mainURL = null;
      j.item.thumbURL = null;
      j.item.thumbReady = false;
      j.item._thumbLoading = false;
      j.item.size = 0;
      j.item._cacheBust = Math.max(Date.now(), (Number(j.item._cacheBust) || 0) + 1);
      if (galleryState.items[galleryState.index] === j.item) curChanged = true;
    } else {
      // 跨格式转换保存：源文件未被删除、仍保存在磁盘上，保留原 item；
      // 将新转码生成的目标文件加入画廊列表
      var existing = null;
      for (var k = 0; k < galleryState.items.length; k++) {
        if (galleryState.items[k].rel === newRel || galleryState.items[k].name === j.outputName) {
          existing = galleryState.items[k];
          break;
        }
      }
      if (existing) {
        if (existing.mainURL && existing.mainURL.indexOf('blob:') === 0 && typeof FsApi !== 'undefined') FsApi.BlobTracker.revoke(existing.mainURL);
        if (existing.thumbURL && existing.thumbURL.indexOf('blob:') === 0 && typeof FsApi !== 'undefined') FsApi.BlobTracker.revoke(existing.thumbURL);
        existing.mainURL = null;
        existing.thumbURL = null;
        existing.thumbReady = false;
        existing._thumbLoading = false;
        existing.size = 0;
        existing._cacheBust = Math.max(Date.now(), (Number(existing._cacheBust) || 0) + 1);
      } else {
        var newItem = {
          name: j.outputName,
          rel: newRel,
          path: newRel,
          kind: j.item.kind || 'backend',
          grantId: j.item.grantId || '',
          size: 0,
          thumbReady: false,
          mainURL: null,
          thumbURL: null,
          getBlob: (function(gid, r) {
            return function(sig) {
              return fetch('/api/gallery/file?grantId=' + encodeURIComponent(gid) + '&rel=' + encodeURIComponent(r), sig ? { signal: sig } : undefined).then(function(res) {
                if (!res.ok) { var er = new Error('file http ' + res.status); er.status = res.status; throw er; }
                return res.blob();
              });
            };
          })(j.item.grantId, newRel)
        };
        var itemIdx = galleryState.items.indexOf(j.item);
        if (itemIdx >= 0) {
          galleryState.items.splice(itemIdx + 1, 0, newItem);
        } else {
          galleryState.items.push(newItem);
        }
        if (galleryState.rawItems) {
          var rawIdx = galleryState.rawItems.indexOf(j.item);
          if (rawIdx >= 0) {
            galleryState.rawItems.splice(rawIdx + 1, 0, newItem);
          } else {
            galleryState.rawItems.push(newItem);
          }
          if (galleryState.exclude && galleryState.exclude.checkedPacks && typeof getDirPath === 'function') {
            delete galleryState.exclude.checkedPacks[getDirPath(newItem.path)];
          }
        }
      }
    }
  }
  if (typeof renderThumbnails === 'function') renderThumbnails();
  if (typeof renderTreePanel === 'function') renderTreePanel();
  if (curChanged && typeof renderActive === 'function') renderActive(galleryState.index);
}

function _onBatchComplete() {
  _editJobId = null;
  _geActiveJob = null;
  _geBatchPollingEnabled = false;
  var ok = 0, fail = 0;
  var outputPaths = [];
  var firstGrant = null;
  var firstRel = '';
  for (var i = 0; i < _batchJobs.length; i++) {
    if (_batchJobs[i].error) { fail++; continue; }
    ok++;
    if (_batchJobs[i].assetId) outputPaths.push(_batchJobs[i].assetId);
    if (!firstGrant && _batchJobs[i].item && _batchJobs[i].item.grantId) {
      firstGrant = _batchJobs[i].item.grantId;
      firstRel = _batchJobs[i].item.rel || '';
    }
  }

  // 原地覆盖批量（tree Batch Convert 非 compress）：刷新缩略图/tree/主视图。
  if (_batchDest && _batchDest.overwrite && !_batchCompress) _refreshTreeBatchOutputs();

  // Replace-original on a backend zip (kind:'zip' with zipAbsPath): repack
  // the on-disk archive in place, overwriting each image entry with its
  // transcoded temp output at the same inner zip path. This must run BEFORE
  // the compress branch (compress mode forces non-overwrite so they are
  // mutually exclusive) and before the generic non-compress results.
  if (_batchDest && _batchDest.overwrite && _editCurrentItem && _editCurrentItem.kind === 'zip' && _editCurrentItem.grantId) {
    _zipWritebackBatch(_editCurrentItem.grantId, _editCurrentItem.sessionId || '', ok, fail);
    return;
  }

  // If compress mode and we have outputs, create a zip.
  if (_batchCompress && outputPaths.length > 0) {
    _setProgressStatus(T('geZipping'), false);
    var zipDest = _batchDest.outputDir || _editDefaultDir || '';
    fetch('/api/gallery/edit/zip-outputs', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ assetIds: outputPaths, zipName: _batchOriginZipName(), cleanUp: true })
    })
    .then(function(r) { return r.json().then(function(d) { if (!r.ok) throw new Error(d.error || ('HTTP ' + r.status)); return d; }); })
    .then(function(data) {
      _hideProgressSection();
      var resultEl = document.getElementById('ge-result-area');
      if (resultEl) {
        var html = '<div class="gallery-edit-result">';
        html += '<span style="color:var(--accent2);font-weight:600">\u2714 ' + escapeHtml(pgT('geBatchDone', [String(ok), String(fail)])) + '</span>';
        html += '<div class="gallery-edit-actions">';
        html += '<button class="pg-btn" id="ge-open-folder-btn">' + escapeHtml(T('geBatchOpenFolder')) + '</button>';
        html += '</div></div>';
        resultEl.innerHTML = html;
        resultEl.style.display = 'block';
      }
      var openBtn = document.getElementById('ge-open-folder-btn');
      if (openBtn && data.assetId) {
        openBtn.onclick = function() { window.open('/api/gallery/file?assetId=' + encodeURIComponent(data.assetId), '_blank'); };
      }
      _batchJobs = [];
    })
    .catch(function(err) {
      _hideProgressSection();
      var resultEl = document.getElementById('ge-result-area');
      if (resultEl) {
        resultEl.innerHTML = '<div class="gallery-edit-result" style="border-color:var(--danger)"><span style="color:var(--danger);font-weight:600">Zip failed: ' + escapeHtml(err.message || String(err)) + '</span></div>';
        resultEl.style.display = 'block';
      }
      _batchJobs = [];
    });
    return;
  }

  // Non-compress mode: show individual results.
  _hideProgressSection();
  var resultEl = document.getElementById('ge-result-area');
  var html = '<div class="gallery-edit-result">';
  if (fail > 0) {
    // Surface the first error so a single-image failure is visible, not just a count.
    var firstErr = '';
    for (var e = 0; e < _batchJobs.length; e++) { if (_batchJobs[e].error) { firstErr = _batchJobs[e].error; break; } }
    html += '<span style="color:var(--danger);font-weight:600">\u2718 ' + escapeHtml(pgT('geBatchDone', [String(ok), String(fail)])) + '</span>';
    if (firstErr) html += '<div style="font-size:12px;color:var(--danger);margin-top:4px;white-space:pre-wrap;word-break:break-all">' + escapeHtml(firstErr) + '</div>';
  } else {
    html += '<span style="color:var(--accent2);font-weight:600">\u2714 ' + escapeHtml(pgT('geBatchDone', [String(ok), String(fail)])) + '</span>';
  }
  if (ok > 0) {
    html += '<div class="gallery-edit-actions">';
    html += '<button class="pg-btn" id="ge-open-folder-btn">' + escapeHtml(T('geBatchOpenFolder')) + '</button>';
    html += '</div>';
  }
  html += '</div>';
  if (resultEl) {
    resultEl.innerHTML = html;
    resultEl.style.display = 'block';
  }
  var openBtnN = document.getElementById('ge-open-folder-btn');
  if (openBtnN) {
    var firstOutId = outputPaths.length > 0 ? outputPaths[0] : '';
    var openGrant = firstGrant;
    var openRel = firstRel;
    if (_batchJobs[0] && _batchJobs[0].outputName && _batchJobs[0].item && _batchJobs[0].item.rel) {
      var sep = Math.max(_batchJobs[0].item.rel.lastIndexOf('/'), _batchJobs[0].item.rel.lastIndexOf('\\'));
      openRel = (sep >= 0 ? _batchJobs[0].item.rel.substring(0, sep + 1) : '') + _batchJobs[0].outputName;
    }
    openBtnN.onclick = function() {
      if (firstOutId) { window.open('/api/gallery/file?assetId=' + encodeURIComponent(firstOutId), '_blank'); return; }
      if (openGrant) { _openInFileManager(openGrant, openRel); }
    };
  }

  _batchJobs = [];
}

// _zipWritebackBatch completes a replace-original convert-all flow against an
// on-disk zip archive: it POSTs each successfully converted job's temp output
// mapped to its inner zip path to /edit/zip-writeback, which repacks the
// archive and atomically writes it back to archivePath. Renders the result
// area with the same success markup as the non-compress branch plus an Open
// Folder button.
function _zipWritebackBatch(grantId, sessionId, ok, fail) {
  var entries = [];
  for (var i = 0; i < _batchJobs.length; i++) {
    var j = _batchJobs[i];
    if (!j.error && j.assetId && j.item && j.item.zipPath) {
      entries.push({ zipPath: j.item.zipPath, assetId: j.assetId });
    }
  }

  _setProgressStatus(T('geZipping') || 'Repacking archive...', false);
  fetch('/api/gallery/edit/zip-writeback', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ sessionId: sessionId, grantId: grantId, entries: entries })
  })
  .then(function(r) { return r.json().then(function(d) { if (!r.ok) throw new Error(d.error || ('HTTP ' + r.status)); return d; }); })
  .then(function() {
    _hideProgressSection();
    var resultEl = document.getElementById('ge-result-area');
    if (resultEl) {
      // Single action button: "Open Folder" if translation exists, else fall
      // back to the "Show in Gallery" label (still wired to open the folder,
      // since the archive is replaced in place, not added as a new entry).
      var openLabel = T('geBatchOpenFolder') || T('geShowInGallery');
      var html = '<div class="gallery-edit-result">';
      html += '<span style="color:var(--accent2);font-weight:600">\u2714 ' + escapeHtml(pgT('geBatchDone', [String(ok), String(fail)])) + '</span>';
      html += '<div class="gallery-edit-actions">';
      html += '<button class="pg-btn" id="ge-open-folder-btn">' + escapeHtml(openLabel) + '</button>';
      html += '</div></div>';
      resultEl.innerHTML = html;
      resultEl.style.display = 'block';
    }
    var openBtn = document.getElementById('ge-open-folder-btn');
    if (openBtn && grantId) {
      openBtn.onclick = function() { _openInFileManager(grantId, _editCurrentItem.zipRel || ''); };
    }
    _batchJobs = [];
  })
  .catch(function(err) {
    _hideProgressSection();
    var resultEl = document.getElementById('ge-result-area');
    if (resultEl) {
      resultEl.innerHTML = '<div class="gallery-edit-result" style="border-color:var(--danger)"><span style="color:var(--danger);font-weight:600">Writeback failed: ' + escapeHtml(err.message || String(err)) + '</span></div>';
      resultEl.style.display = 'block';
    }
    _batchJobs = [];
  });
}

// _openInFileManager asks the server to open a path's containing directory in
// the OS file manager. On error it surfaces a message via geBatchOpenError.
function _openInFileManager(grantId, rel) {
  fetch('/api/gallery/open-folder', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ grantId: grantId, rel: rel || '' })
  })
  .then(function(r) { return r.json().then(function(d) { if (!r.ok) throw new Error(d.error || ('HTTP ' + r.status)); return d; }); })
  .catch(function(err) {
    showMsg((T('geBatchOpenError') || 'Failed to open folder') + ': ' + (err.message || err));
  });
}

// ---------- tree batch convert (Batch Convert button) --------------------
// 瘦身版 Image Convert：仅保留格式/画质/缩放（+Compress 打包开关），去掉
// source-info/Set Path/Set Name/Uniform 行。目标 = tree 已加载的全部非压缩包
// 图片，按各自原路径原地保存（overwrite:true，后端跨格式自动换扩展名+删旧文件）。
// 仅 backend kind（grantId）可写：fs/plain 无服务端可写路径，zip 走压缩包内路径，
// 统一跳过并计数提示。
function _treeBatchTargets() {
  var items = (typeof galleryState !== 'undefined' && galleryState.items) || [];
  var writable = [];
  var skipped = 0;
  for (var i = 0; i < items.length; i++) {
    var it = items[i];
    if (!it) { skipped++; continue; }
    if (it.kind === 'backend' && it.grantId) { writable.push(it); continue; }
    skipped++;
  }
  return { writable: writable, skipped: skipped };
}

function _treeBatchFormatSelectHtml(srcExt) {
  var formatOptions = [
    { value: 'jpeg', label: 'JPEG' },
    { value: 'png', label: 'PNG' },
    { value: 'webp', label: 'WEBP' },
    { value: 'bmp', label: 'BMP' },
    { value: 'tiff', label: 'TIFF' },
    { value: 'gif', label: 'GIF' }
  ];
  if (srcExt === 'jpg') srcExt = 'jpeg';
  var has = false;
  for (var i = 0; i < formatOptions.length; i++) {
    if (formatOptions[i].value === srcExt) { has = true; break; }
  }
  if (!has) srcExt = 'png';
  if (typeof renderCustomSelectHtml === 'function') {
    return renderCustomSelectHtml(
      'ge-treebatch-format-wrap',
      'ge-treebatch-format',
      formatOptions,
      srcExt,
      null,
      'width:95px;flex:none;height:32px;'
    );
  }
  var html = '<select class="pg-param-row-select" id="ge-treebatch-format" style="width:95px;flex:none">';
  for (var j = 0; j < formatOptions.length; j++) {
    var f = formatOptions[j].value;
    html += '<option value="' + f + '"' + (f === srcExt ? ' selected' : '') + '>' + formatOptions[j].label + '</option>';
  }
  html += '</select>';
  return html;
}

function _treeBatchFitStepperHtml() {
  if (typeof renderStepperHtml === 'function') {
    return renderStepperHtml('ge-treebatch-fit-val', 1920, { min: 16, max: 16384, step: 64, style: 'width:130px;height:32px;' });
  }
  return '<div class="number-stepper" style="width:130px;height:32px;">' +
    '<button type="button" class="stepper-btn stepper-minus" tabindex="-1" onclick="changeStepper(\'ge-treebatch-fit-val\', -64)">-</button>' +
    '<input type="number" class="stepper-input" id="ge-treebatch-fit-val" value="1920" min="16" max="16384">' +
    '<button type="button" class="stepper-btn stepper-plus" tabindex="-1" onclick="changeStepper(\'ge-treebatch-fit-val\', 64)">+</button>' +
    '</div>';
}

function _bindTreeBatchDialog(summary) {
  var fmtSelect = document.getElementById('ge-treebatch-format');
  var losslessNote = document.getElementById('ge-treebatch-lossless-note');
  var qualitySlider = document.getElementById('ge-treebatch-quality');
  var qualityVal = document.getElementById('ge-treebatch-quality-val');
  var scaleInput = document.getElementById('ge-treebatch-scale');
  var scaleVal = document.getElementById('ge-treebatch-scale-val');
  var scaleGroup = document.getElementById('ge-treebatch-scale-group');
  var fitCb = document.getElementById('ge-treebatch-fit');
  var fitStepperWrap = document.getElementById('ge-treebatch-fit-stepper-wrap');
  var fitValInput = document.getElementById('ge-treebatch-fit-val');

  if (fmtSelect && losslessNote) {
    fmtSelect.onchange = function() {
      losslessNote.style.display = (fmtSelect.value === 'png') ? '' : 'none';
    };
    fmtSelect.onchange();
  }
  if (qualitySlider && qualityVal) {
    qualitySlider.oninput = function() { qualityVal.textContent = qualitySlider.value; };
  }
  if (scaleInput && scaleVal) {
    scaleInput.oninput = function() { scaleVal.textContent = (parseFloat(scaleInput.value) || 100) + '%'; };
  }

  var updateFitScaleState = function() {
    var fitOn = !!(fitCb && fitCb.checked);
    if (scaleInput) {
      scaleInput.disabled = fitOn;
    }
    if (scaleGroup) {
      scaleGroup.style.opacity = fitOn ? '0.45' : '1';
      scaleGroup.style.pointerEvents = fitOn ? 'none' : '';
    }
    if (fitStepperWrap) {
      fitStepperWrap.style.opacity = fitOn ? '1' : '0.45';
      fitStepperWrap.style.pointerEvents = fitOn ? '' : 'none';
    }
    if (fitValInput) {
      fitValInput.disabled = !fitOn;
    }
  };
  if (fitCb) {
    fitCb.onchange = updateFitScaleState;
    updateFitScaleState();
  }

  var startBtn = document.getElementById('ge-treebatch-start-btn');
  if (startBtn) {
    startBtn.onclick = function() {
      for (var r = 0; r < _batchJobs.length; r++) {
        if (_batchJobs[r] && !_batchJobs[r].done) return;
      }
      var format = fmtSelect ? fmtSelect.value : 'png';
      var quality = qualitySlider ? (parseInt(qualitySlider.value, 10) || 85) : 85;
      var scalePercent = scaleInput ? (parseInt(scaleInput.value, 10) || 100) : 100;
      var fitOn = !!(fitCb && fitCb.checked);
      var fitTo = (fitOn && fitValInput) ? (parseInt(fitValInput.value, 10) || 0) : 0;
      if (fitTo < 0) fitTo = 0;

      var params = {
        format: format,
        quality: quality,
        scalePercent: fitTo > 0 ? 100 : scalePercent,
        fitTo: fitTo,
        stripMetadata: false
      };
      // Tree Batch Convert 始终原地保存（同格式原地覆盖，跨格式同目录下新增并保留源文件）
      var dest = { overwrite: true, outputDir: null };
      _editMediaType = 'image';
      _editCurrentItem = summary.writable[0] || null;
      _startBatch('image_transcode', params, dest, false, summary.writable);
    };
  }
}

window.openTreeBatchConvert = function() {
  if (_geActiveJob) { _geResumeActive(); return; }
  var summary = _treeBatchTargets();
  if (!summary.writable.length) {
    showMsg(T('geTreeBatchNoWritable') || 'No writable images. Open a folder first.');
    return;
  }
  var first = summary.writable[0];
  var srcExt = first ? ((typeof extOf === 'function' ? extOf(first.name) : '') || 'png').toLowerCase() : 'png';
  var html = '';
  html += '<div class="pg-modal-header">';
  html += '<span class="pg-modal-title ge-title-center">' + escapeHtml(T('geTreeBatchConvert') || 'Batch Convert') + '</span>';
  html += '<button class="pg-modal-close" onclick="pgCloseModal()">\u2715</button>';
  html += '</div>';
  html += '<div class="pg-modal-body gallery-edit-body" id="ge-treebatch-modal-body" style="overflow:visible;min-height:300px">';
  html += '<div class="ge-src-info"><div class="ge-src-row ge-src-meta">' + escapeHtml(pgT('geTreeBatchSummary', [String(summary.writable.length)]));
  if (summary.skipped > 0) html += ' · ' + escapeHtml(pgT('geTreeBatchSkipped', [String(summary.skipped)]));
  html += '</div></div>';
  html += '<div class="gallery-edit-row" style="align-items:center">';
  html += '<div style="display:flex;align-items:center;gap:8px">';
  html += '<label class="gallery-edit-label" style="width:auto;margin:0">' + escapeHtml(T('geFormat')) + '</label>';
  html += _treeBatchFormatSelectHtml(srcExt);
  html += '</div>';
  html += '<div style="margin-left:auto;display:flex;align-items:center;gap:8px" data-tooltip="' + escapeHtml(T('geFitToTip') || '') + '">';
  html += '<label class="toggle-switch" for="ge-treebatch-fit" style="margin:0;cursor:pointer"><input type="checkbox" id="ge-treebatch-fit"><span class="toggle-slider"></span></label>';
  html += '<label for="ge-treebatch-fit" style="font-size:13px;color:var(--text);font-weight:500;cursor:pointer;user-select:none;margin:0">' + escapeHtml(T('geFitTo') || 'Fit to') + '</label>';
  html += '<div id="ge-treebatch-fit-stepper-wrap" style="width:130px;transition:opacity 0.15s ease">';
  html += _treeBatchFitStepperHtml();
  html += '</div>';
  html += '</div>';
  html += '</div>';
  html += '<div class="gallery-edit-row" style="align-items:center">';
  html += '<div id="ge-treebatch-scale-group" style="display:flex;align-items:center;gap:8px;transition:opacity 0.15s ease">';
  html += '<label class="gallery-edit-label" style="width:auto;margin:0">' + escapeHtml(T('geScalePercent')) + '</label>';
  html += '<input type="range" id="ge-treebatch-scale" min="10" max="200" value="100" style="width:130px">';
  html += '<span class="gallery-edit-val" id="ge-treebatch-scale-val" style="min-width:36px">100%</span>';
  html += '</div>';
  html += '<div id="ge-treebatch-quality-group" style="margin-left:auto;display:flex;align-items:center;gap:8px">';
  html += '<label class="gallery-edit-label" style="width:auto;margin:0">' + escapeHtml(T('geQuality')) + '</label>';
  html += '<input type="range" id="ge-treebatch-quality" min="0" max="100" value="85" style="width:130px">';
  html += '<span class="gallery-edit-val" id="ge-treebatch-quality-val" style="min-width:24px;text-align:right">85</span>';
  html += '</div>';
  html += '</div>';
  html += '<div class="gallery-edit-row" id="ge-treebatch-lossless-note" style="display:none;margin-top:-6px">';
  html += '<span style="font-size:11px;color:var(--text-muted);margin-left:auto">' + escapeHtml(T('geQualityHint')) + '</span>';
  html += '</div>';
  html += '<div class="gallery-edit-section" id="ge-progress-section" style="display:none">';
  html += '<div style="display:flex;align-items:center;gap:10px;margin-bottom:6px">';
  html += '<progress id="ge-progress-bar" value="0" max="100" style="flex:1;height:8px"></progress>';
  html += '<button class="pg-btn danger" id="ge-cancel-btn" style="font-size:11px;padding:2px 8px">' + escapeHtml(T('geCancelJob')) + '</button>';
  html += '</div>';
  html += '<span id="ge-progress-text" style="font-size:12px;color:var(--text-muted)">' + escapeHtml(T('geRunning')) + '</span>';
  html += '</div>';
  html += '<div id="ge-result-area" style="display:none"></div>';
  html += '</div>';
  html += '<div class="pg-modal-footer">';
  html += '<button type="button" class="btn btn-ghost" onclick="pgCloseModal()">' + escapeHtml(T('geCancel')) + '</button>';
  html += '<button type="button" class="btn btn-primary" id="ge-treebatch-start-btn">' + escapeHtml(T('geStart')) + '</button>';
  html += '</div>';
  pgShowModal(html);
  _geEnsureConsole();
  var applyModalSize = function() {
    var modal = document.querySelector('#pg-modal-overlay .pg-modal');
    if (modal) {
      modal.style.width = '520px';
      modal.style.minWidth = '520px';
      modal.style.minHeight = '460px';
    }
  };
  applyModalSize();
  setTimeout(applyModalSize, 0);
  _checkFfmpegStatus();
  _bindTreeBatchDialog(summary);
  var cancelBtn = document.getElementById('ge-cancel-btn');
  if (cancelBtn) { cancelBtn.onclick = _cancelJob; }
};
