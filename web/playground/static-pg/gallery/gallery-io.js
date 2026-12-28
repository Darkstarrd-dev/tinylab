// gallery-io.js — Gallery item accessors, filesystem traversal, zip loading, and collectors.

'use strict';

// ---------- item accessors ---------------------------------------
function getItemBlob(item) {
  if (!item) return Promise.resolve(null);
  if (typeof item.getBlob === 'function') return Promise.resolve(item.getBlob());
  try {
    if (item.kind === 'fs' && item.handle) {
      return item.handle.getFile();
    }
    if (item.kind === 'plain') {
      return Promise.resolve(item.file);
    }
    if (item.kind === 'zip') {
      return getZipEntryBlob(item);
    }
  } catch (e) {
    return Promise.reject(e);
  }
  return Promise.resolve(null);
}
// _isArchiveImageExt mirrors the backend's gallery image whitelist
// (internal/gallery SupportedExts): the /api/archive manifest lists ALL
// entries, so the import filter must keep the same image-only set the legacy
// zip session manifest used (no videos, no documents, no avif).
var _ARCHIVE_IMG_EXTS = ['webp', 'png', 'jpg', 'jpeg', 'bmp', 'gif', 'tiff', 'tif', 'avif']; // P1-04b synced with gallery-state + backend
function _isArchiveImageExt(name) {
  if (!name) return false;
  var dot = name.lastIndexOf('.');
  if (dot < 0) return false;
  return _ARCHIVE_IMG_EXTS.indexOf(name.slice(dot + 1).toLowerCase()) >= 0;
}

// getZipEntryBlob fetches a single zip entry image. Archive-source items
// (sourceId, registered through POST /api/archive/sources) read through the
// /api/archive entries endpoint, re-registering the source on a 404 (TTL
// expiry). Legacy session items keep the in-memory gallery zip session URL.
function getZipEntryBlob(item) {
  var zPath = item.zipPath || item.entryPath || item.path || '';
  var identifier = zPath.split('/').map(encodeURIComponent).join('/');
  if (item.sourceId) {
    var aurl = '/api/archive/sources/' + encodeURIComponent(item.sourceId) + '/entries/' + identifier;
    return fetch(aurl).then(function(r) {
      if (r.ok) return r.blob();
      if (r.status !== 404) throw new Error('archive entry http ' + r.status);
      // Source expired (TTL) — re-register from the pack's source and retry.
      return rehydrateZipSession(item).then(function(newSourceId) {
        if (!newSourceId) throw new Error('archive source rehydrate failed');
        var nurl = '/api/archive/sources/' + encodeURIComponent(item.sourceId) + '/entries/' + identifier;
        return fetch(nurl).then(function(r2) {
          if (!r2.ok) throw new Error('archive entry http ' + r2.status);
          return r2.blob();
        });
      });
    });
  }
  var sid = item.sessionId || galleryState.zipSessionId;
  var url = '/api/gallery/zip/' + encodeURIComponent(sid) + '/' + identifier;
  return fetch(url).then(function(r) {
    if (r.ok) return r.blob();
    if (r.status !== 404) throw new Error('zip entry http ' + r.status);
    // Session evicted by LRU — rehydrate from the pack's source and retry once.
    return rehydrateZipSession(item).then(function(newSid) {
      if (!newSid) throw new Error('zip session rehydrate failed');
      var nurl = '/api/gallery/zip/' + encodeURIComponent(item.sessionId) + '/' + identifier;
      return fetch(nurl).then(function(r2) {
        if (!r2.ok) throw new Error('zip entry http ' + r2.status);
        return r2.blob();
      });
    });
  });
}
// rehydrateZipSession re-creates an evicted/expired backend zip session or
// archive source from the pack's original source and migrates every item of
// the same pack to the fresh id. Archive-source items re-register through
// POST /api/archive/sources; legacy session items re-use zip-from-path (on
// disk) or the /api/gallery/zip upload. Deduped per old id so concurrent 404s
// for the same pack share a single re-upload. Returns the new id, or null on
// failure.
var _rehydrateInFlight = {}; // oldId -> Promise<newId|null>
function rehydrateZipSession(item) {
  var oldId = item.sourceId || item.sessionId;
  if (oldId && _rehydrateInFlight[oldId]) return _rehydrateInFlight[oldId];
  var p = (async function() {
    try {
      var newId = null;
      if (item.sourceId) {
        // Archive-source packs re-register from the browser-held bytes (FSAA
        // handle or pasted blob). On-disk packs keep the legacy zip session
        // model and never carry a sourceId.
        var blob = null;
        if (item.zipFileHandle) {
          blob = await item.zipFileHandle.getFile();
        } else if (item.zipFile) {
          blob = item.zipFile;
        }
        if (!blob) return null;
        var buf = await blob.arrayBuffer();
        var aName = item.archiveName || 'archive.zip';
        var aRes = await fetch('/api/archive/sources?name=' + encodeURIComponent(aName), {
          method: 'POST',
          headers: { 'Content-Type': 'application/octet-stream' },
          body: buf
        });
        if (!aRes.ok) return null;
        var aData = await aRes.json();
        newId = aData.sourceId;
        if (newId && oldId) {
          // Migrate all items of the expired pack to the fresh source (both raw and visible).
          var srcLists = [galleryState.rawItems || [], galleryState.items || []];
          for (var sl = 0; sl < srcLists.length; sl++) {
            for (var a = 0; a < srcLists[sl].length; a++) {
              var ait = srcLists[sl][a];
              if (ait && ait.kind === 'zip' && ait.sourceId === oldId) ait.sourceId = newId;
            }
          }
        }
        return newId;
      }
      if (item.grantId) {
        // Grant-based packs re-create from the granted on-disk zip (no upload).
        var res = await fetch('/api/gallery/zip-from-path', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ grantId: item.grantId, rel: item.zipRel || '' })
        });
        if (!res.ok) return null;
        var d = await res.json();
        newId = d.sessionId;
      } else {
        // FS Access API or pasted blob packs re-upload the zip bytes.
        var zblob = null;
        if (item.zipFileHandle) {
          zblob = await item.zipFileHandle.getFile();
        } else if (item.zipFile) {
          zblob = item.zipFile;
        }
        if (!zblob) return null;
        var zbuf = await zblob.arrayBuffer();
        var zres = await fetch('/api/gallery/zip', {
          method: 'POST',
          headers: { 'Content-Type': 'application/zip' },
          body: zbuf
        });
        if (!zres.ok) return null;
        var zd = await zres.json();
        newId = zd.sessionId;
      }
      if (newId && oldId) {
        // Migrate all items of the evicted pack to the fresh session (both raw and visible).
        var sessLists = [galleryState.rawItems || [], galleryState.items || []];
        for (var sl2 = 0; sl2 < sessLists.length; sl2++) {
          for (var i = 0; i < sessLists[sl2].length; i++) {
            var it = sessLists[sl2][i];
            if (it && it.kind === 'zip' && it.sessionId === oldId) it.sessionId = newId;
          }
        }
      }
      return newId;
    } catch (e) {
      console.warn('rehydrateZipSession failed:', e);
      return null;
    } finally {
      if (oldId) delete _rehydrateInFlight[oldId];
    }
  })();
  if (oldId) _rehydrateInFlight[oldId] = p;
  return p;
}

// getVideoStreamURL returns a direct streaming URL for video items that can
// be served via the Go handler's http.ServeFile with Range support. Using a
// direct URL avoids the full-blob fetch + URL.createObjectURL copy that
// dominated the previous 2 s+ switch delay for <100 MB PCIe4 SSD files.
// Supported: backend grant videos (grantId+rel), asset-backed bridge videos
// (already have a /api/... URL), and plain bridge videos with mainURL.
function getVideoStreamURL(item) {
  if (!item) return null;
  if (item.mainURL && String(item.mainURL).indexOf('/api/gallery/file') === 0) return item.mainURL;
  if (item.mainURL && String(item.mainURL).indexOf('/api/archive/') === 0) return item.mainURL;
  // Backend gallery items (from open-dir / paste-paths grants) can stream
  // directly — the handler serves via http.ServeFile with Range + Accept-Ranges: bytes.
  // kind==='backend' guard: zip items also carry grantId (the paste grant)
  // but have NO rel — their entry bytes live inside the archive. Without the
  // guard, an animated .webp/.gif entry (isVideoExt true) took this path and
  // its mainURL pointed at the grant root instead of the image, leaving the
  // main view blank while thumbnails (getItemBlob) stayed correct.
  if (item.grantId && item.kind === 'backend') {
    var directURL = '/api/gallery/file?grantId=' + encodeURIComponent(item.grantId);
    if (item.rel) directURL += '&rel=' + encodeURIComponent(item.rel);
    return directURL;
  }
  // FS handle videos (File System Access API) cannot stream via grant, but
  // plain bridge videos with assetId can use the controlled URL.
  if (item.assetId && item.url) return item.url;
  // For File objects dropped directly, no streaming URL — will use blob path.
  return null;
}

async function ensureMainSrc(item) {
  if (!item) return;
  try {
    if (item.mainURL) return;
    // Video fast path: prefer direct streaming URL (Range-capable ServeFile)
    // over blob fetch. This makes next/prev switches hit the browser's media
    // streaming pipeline instead of downloading the whole file into a blob.
    var _isVid = false;
    try { _isVid = isVideoExt(item.name || item.path || ''); } catch (e) {}
    if (_isVid) {
      var direct = getVideoStreamURL(item);
      if (direct) {
        item.mainURL = direct; // mainURL = '/api/gallery/file?grantId='
        return;
      }
      // Plain File videos (drag/drop/paste, no grant): create blob URL
      // synchronously from the already-held File object. This avoids the
      // extra async tick that previously made every switch pay a blob copy.
      if (item.file && typeof item.file.size === 'number' && item.file.size > 0) {
        setMainURL(item, trackURL(FsApi.BlobTracker.create(item.file)));
        // Warm adjacent already — main switching path now sync.
        return;
      }
      // FS handle videos without grant: File still retrievable via handle.
      // Fall through to getItemBlob which will handle handle.getFile().
    }
    var blob;
    if (isTiff(item.name)) {
      blob = await getItemBlob(item);
      if (!blob) return;
      var conv = await fetch('/api/gallery/tiff', {
        method: 'POST',
        body: blob
      });
      if (!conv.ok) throw new Error('tiff http ' + conv.status);
      blob = await conv.blob();
    } else {
      blob = await getItemBlob(item);
    }
    if (!blob) return;
    setMainURL(item, trackURL(FsApi.BlobTracker.create(blob)));
  } catch (e) {
    console.warn('ensureMainSrc failed:', e);
  }
}
async function ensureThumb(item) {
  if (!item || item.thumbReady) return;
  try {
    var blob = await getItemBlob(item);
    if (!blob) return;
    var url;
    try {
      var bitmap = await createImageBitmap(blob, { imageOrientation: 'from-image' });
      var maxDim = THUMB_SIZE;
      var scale = Math.min(maxDim / bitmap.width, maxDim / bitmap.height);
      var w = Math.round(bitmap.width * scale);
      var h = Math.round(bitmap.height * scale);
      var canvas = new OffscreenCanvas(w, h);
      var ctx = canvas.getContext('2d');
      ctx.drawImage(bitmap, 0, 0, w, h);
      bitmap.close && bitmap.close();
      var tblob = await canvas.convertToBlob({ type: 'image/jpeg', quality: 0.8 });
      url = trackURL(FsApi.BlobTracker.create(tblob));
    } catch (e) {
      url = trackURL(FsApi.BlobTracker.create(blob));
    }
    setThumbURL(item, url);
    item.thumbReady = true;
    var imgEl = item.thumbImgEl;
    if (imgEl) imgEl.src = url;
  } catch (e) {
    console.warn('ensureThumb failed:', e);
  }
}

// ---------- filesystem traversal ---------------------------------
async function walkDir(dirHandle, prefix, out, outVid) {
  var root = dirHandle; // capture the top-level directory handle
  var queue = [];
  queue.push({ handle: dirHandle, prefix: prefix });
  while (queue.length) {
    var cur = queue.shift();
    var entries = [];
    try {
      for await (var entry of cur.handle.values()) {
        entries.push(entry);
      }
    } catch (e) {
      console.warn('walkDir values failed:', e);
      continue;
    }
    for (var i = 0; i < entries.length; i++) {
      var ent = entries[i];
      var rel = cur.prefix ? cur.prefix + '/' + ent.name : ent.name;
      if (ent.kind === 'directory') {
        queue.push({ handle: ent, prefix: rel });
      } else if (ent.kind === 'file') {
        if (isArchiveName(ent.name)) {
          // Collect the archive File for progressive registration by the
          // caller (processZipFilesProgressive) — walkDir stays pure
          // traversal so one slow pack upload cannot stall the whole walk.
          try {
            var ff = await ent.getFile();
            out.push({ kind: 'zipfile', file: ff, zipFileHandle: ent });
          } catch (e) {
            console.warn('walkDir zip read failed:', e);
          }
        } else if (isSupportedExt(ent.name)) {
          if (isVideoExt(ent.name)) {
            if (outVid) outVid.push({
              name: ent.name,
              path: rel,
              kind: 'fs',
              handle: ent,
              rootDirHandle: root, // points to the top-level directory
              getBlob: function(h) { return function() { return h.getFile(); }; }(ent),
              size: 0
            });
          } else {
            out.push({
              name: ent.name,
              path: rel,
              kind: 'fs',
              handle: ent,
              rootDirHandle: root, // points to the top-level directory
              getBlob: function(h) { return function() { return h.getFile(); }; }(ent),
              size: 0
            });
          }
        }
      }
    }
  }
}

// ---------- recursive directory reader for Drag & Drop / Paste -----------
function readEntryRecursive(entry, prefix) {
  return new Promise(function(resolve) {
    if (!entry) return resolve([]);
    if (entry.isFile) {
      entry.file(function(file) {
        var name = file.name || entry.name || '';
        if (file && file.size > 0 && (isSupportedExt(name) || isArchiveName(name))) {
          var rel = prefix ? prefix + '/' + name : name;
          resolve([{ kind: isArchiveName(name) ? 'zipfile' : 'plain', file: file, path: rel }]);
        } else {
          resolve([]);
        }
      }, function() { resolve([]); });
    } else if (entry.isDirectory) {
      var reader = entry.createReader();
      var allEntries = [];
      var readBatch = function() {
        reader.readEntries(function(results) {
          if (!results || !results.length) {
            var dirPrefix = prefix ? prefix + '/' + entry.name : entry.name;
            var promises = allEntries.map(function(child) {
              return readEntryRecursive(child, dirPrefix);
            });
            Promise.all(promises).then(function(nested) {
              var flat = [];
              for (var i = 0; i < nested.length; i++) {
                flat = flat.concat(nested[i]);
              }
              resolve(flat);
            });
          } else {
            allEntries = allEntries.concat(Array.prototype.slice.call(results));
            readBatch();
          }
        }, function() { resolve([]); });
      };
      readBatch();
    } else {
      resolve([]);
    }
  });
}

// ---------- collectors & lazy zip loader ---------------------------
async function loadNextZipChunk() {
  if (!galleryState.pendingZipQueue.length || galleryState.loadingZip) return;
  galleryState.loadingZip = true;
  var nextZip = galleryState.pendingZipQueue.shift();
  var newItems = [];
  await addArchive(nextZip, newItems);
  galleryState.loadingZip = false;
  if (newItems.length) {
    appendNewItems(newItems);
  }
}

function appendNewItems(newItems) {
  sortItems(newItems);
  if (typeof syncRawItemsAppend === 'function') {
    galleryState.items = syncRawItemsAppend(newItems);
  } else {
    galleryState.items = galleryState.items.concat(newItems);
  }
  updateDirStructure();
  renderThumbnails();
  if (galleryState.index >= 0 && galleryState.index < galleryState.items.length) {
    renderActive(galleryState.index);
  }
  if (galleryState.curDirPath && typeof checkExcludeForDir === 'function') {
    for (var ni = 0; ni < newItems.length; ni++) {
      if (getDirPath(newItems[ni].path) === galleryState.curDirPath) {
        checkExcludeForDir(galleryState.curDirPath);
        break;
      }
    }
  }
}

// appendProgressiveItems appends a batch of newly-resolved items while the
// import is still running. The first batch establishes the active item (tree
// + main image render immediately); later batches merge in without stealing
// focus. Used by the progressive loaders so users interact with content
// while the rest is still loading.
function appendProgressiveItems(newItems) {
  if (!newItems || !newItems.length) return;
  if (galleryState.items.length === 0) {
    appendItems(newItems);
  } else {
    appendNewItems(newItems);
  }
}

// queueProgressiveItems coalesces incremental appends: packs completing close
// together share one strip/tree rebuild instead of triggering one each. The
// first batch (empty gallery) flushes immediately so first display stays at
// manifest latency; later batches wait at most PROGRESSIVE_FLUSH_MS. Callers
// MUST flushProgressiveItems() when their import loop finishes so buffered
// items land before the import promise resolves.
var PROGRESSIVE_FLUSH_MS = 120;
var _pgBuffer = [];
var _pgTimer = null;
function queueProgressiveItems(newItems) {
  if (!newItems || !newItems.length) return;
  _pgBuffer = _pgBuffer.concat(newItems);
  if (galleryState.items.length === 0) {
    flushProgressiveItems();
    return;
  }
  if (!_pgTimer) {
    _pgTimer = setTimeout(flushProgressiveItems, PROGRESSIVE_FLUSH_MS);
  }
}

function flushProgressiveItems() {
  if (_pgTimer) { clearTimeout(_pgTimer); _pgTimer = null; }
  if (!_pgBuffer.length) return;
  var batch = _pgBuffer;
  _pgBuffer = [];
  appendProgressiveItems(batch);
}

// processZipFilesProgressive registers dropped/pasted archive blobs with the
// backend using bounded concurrency and appends each pack's items as soon as
// its manifest arrives, instead of blocking the whole import on every
// upload. The cap of 6 preserves the LRU working-set constraint documented
// in processCollectedEntries (session eviction protection).
async function processZipFilesProgressive(zipEntries) {
  if (!zipEntries || !zipEntries.length) return;
  zipEntries.sort(function(a, b) {
    var an = (a.file && a.file.name) || '';
    var bn = (b.file && b.file.name) || '';
    return an.localeCompare(bn, undefined, { numeric: true, sensitivity: 'base' });
  });
  await runWithConcurrency(zipEntries, 6, function(zf) {
    var packItems = [];
    return addArchive(zf.file, packItems, zf.zipFileHandle || null)
      .then(function() { queueProgressiveItems(packItems); });
  });
  flushProgressiveItems();
}

// fetchZipManifest creates a backend zip session for an on-disk archive.
function fetchZipManifest(grantId, rel) {
  var body = { grantId: grantId };
  if (rel) body.rel = rel;
  return fetch('/api/gallery/zip-from-path', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body)
  }).then(function(r) {
    if (!r.ok) throw new Error('zip-from-path http ' + r.status);
    return r.json();
  });
}

// pushZipPackItems expands a zip manifest into gallery zip items.
function pushZipPackItems(zData, displayName, grantId, zipRel, out) {
  var entries = (zData.manifest && zData.manifest.entries) || [];
  for (var j = 0; j < entries.length; j++) {
    var ze = entries[j];
    out.push({
      name: ze.path.split('/').pop(),
      path: displayName + '/' + ze.path,
      kind: 'zip', index: ze.index, zipPath: ze.path,
      sessionId: zData.sessionId, size: ze.size || 0,
      getBlob: null, zipFileHandle: null,
      grantId: grantId, zipRel: zipRel || ''
    });
  }
}

// processBackendZipsProgressive expands on-disk archive grants with bounded
// concurrency, appending each pack's items to the gallery as soon as its
// manifest is ready so the tree grows incrementally instead of appearing all
// at once after the slowest pack.
// Concurrency 12: unlike FSAA-dropped packs (processZipFilesProgressive, cap
// 6) nothing is uploaded here — zip-from-path sessions reference on-disk
// files, so an LRU-evicted session rehydrates by re-reading the same cheap
// disk op. The higher cap only shortens manifest wall time.
var BACKEND_ZIP_CONCURRENCY = 12;
async function processBackendZipsProgressive(zipJobs) {
  if (!zipJobs || !zipJobs.length) return;
  await runWithConcurrency(zipJobs, BACKEND_ZIP_CONCURRENCY, function(zj) {
    var packItems = [];
    return fetchZipManifest(zj.grantId, zj.rel)
      .then(function(zData) {
        pushZipPackItems(zData, zj.name, zj.grantId, zj.rel, packItems);
        queueProgressiveItems(packItems);
      })
      .catch(function(e) { console.warn('zip-from-path failed:', e); });
  });
  flushProgressiveItems();
}

// runWithConcurrency runs task(item) over every item with at most `limit`
// in-flight at once. Preserves input order of completion tracking but does not
// wait for earlier items to finish before starting later ones up to the cap.
// Returns a promise that resolves when all tasks have settled.
function runWithConcurrency(items, limit, task) {
  if (!items || !items.length) return Promise.resolve();
  var cap = Math.max(1, limit || 1);
  var i = 0;
  return new Promise(function(resolve) {
    var active = 0;
    function next() {
      while (active < cap && i < items.length) {
        // let (not var): the closure below must capture THIS iteration's
        // index. With `var` the whole first wave of `cap` microtasks read the
        // loop-final idx and all ran task(items[cap-1]) — silently dropping
        // items[0..cap-2] and duplicating one pack cap times.
        let idx = i++;
        active++;
        Promise.resolve()
          .then(function() { return task(items[idx]); })
          .then(function() { settle(); }, function() { settle(); });
      }
      if (i >= items.length && active === 0) resolve();
    }
    function settle() {
      active--;
      if (i >= items.length && active === 0) resolve();
      else next();
    }
    next();
  });
}

async function processCollectedEntries(collected) {
  galleryState.pendingZipQueue = [];
  galleryState.loadingZip = false;
  var outImg = [];
  var outVid = [];
  var zipFiles = [];
  for (var i = 0; i < collected.length; i++) {
    var item = collected[i];
    if (item.kind === 'zipfile') {
      zipFiles.push({ file: item.file, zipFileHandle: item.zipFileHandle || null });
    } else if (item.kind === 'plain' && item.file && item.file.size > 0) {
      var plainObj = {
        name: item.file.name || item.path.split('/').pop(),
        path: item.path || item.file.name,
        kind: 'plain',
        file: item.file,
        size: item.file.size || 0
      };
      if (isVideoExt(plainObj.path)) {
        outVid.push(plainObj);
      } else {
        outImg.push(plainObj);
      }
    }
  }

  // Append videos (preserve existing)
  if (outVid.length) {
    var hadNoVideos = (galleryState.videoItems.length === 0);
    sortItems(outVid);
    galleryState.videoItems = galleryState.videoItems.concat(outVid);
    updateVideoDirStructure();
    if (hadNoVideos) {
      galleryState.videoIndex = -1;
      if (galleryState.viewMode === 'single' && outImg.length === 0 && zipFiles.length === 0 && galleryState.items.length === 0) {
        galleryState.mediaType = 'video';
        updateLayoutMode();
      }
      setVideoActive(0);
    } else if (typeof renderVideoTreePanel === 'function') {
      renderVideoTreePanel();
    } else {
      renderTreePanel();
    }
  }

  // Append images BEFORE archive registration so the tree and the first
  // image render immediately; packs then stream in progressively below.
  if (outImg.length) {
    appendItems(outImg);
  }
  // Progressive zip registration. Bounded concurrency: uploading hundreds of
  // zips at once previously let the backend LRU evict the earliest sessions
  // before their thumbnails were fetched (the "first N packs fail" bug).
  // Capping at 6 keeps the working set within the session store and avoids a
  // thundering-herd upload burst.
  await processZipFilesProgressive(zipFiles);

  renderTreePanel();
}

async function processHandles(handles, leaves) {
  var collected = [];
  for (var i = 0; i < handles.length; i++) {
    var h = handles[i];
    if (h.kind === 'directory') {
      await walkDir(h.handle, '', collected);
    } else if (h.kind === 'file' && h.handle) {
      var name = h.handle.name;
      if (isArchiveName(name)) {
        try {
          var file = await h.handle.getFile();
          collected.push({ kind: 'zipfile', file: file, zipFileHandle: h.handle });
        } catch (e) { console.warn('zip handle read failed:', e); }
      } else {
        try {
          var ff = await h.handle.getFile();
          collected.push({ kind: 'plain', file: ff, path: name });
        } catch (e) {}
      }
    }
  }
  if (leaves && leaves.length) {
    for (var j = 0; j < leaves.length; j++) {
      var lf = leaves[j];
      if (lf.kind === 'ziphandle') {
        try {
          var zf = await lf.handle.getFile();
          collected.push({ kind: 'zipfile', file: zf, zipFileHandle: lf.handle });
        } catch (e) {}
      } else if (lf.kind === 'file' && lf.handle) {
        try {
          var f2 = await lf.handle.getFile();
          collected.push({ kind: 'plain', file: f2, path: f2.name });
        } catch (e) {}
      } else if (lf.kind === 'blob' && lf.file) {
        collected.push({ kind: 'plain', file: lf.file, path: lf.file.name });
      }
    }
  }
  await processCollectedEntries(collected);
}

function processFiles(files) {
  var collected = [];
  for (var i = 0; i < files.length; i++) {
    var f = files[i];
    if (isArchiveName(f.name)) collected.push({ kind: 'zipfile', file: f });
    else if (isSupportedExt(f.name) && f.size > 0) collected.push({ kind: 'plain', file: f, path: f.name });
  }
  processCollectedEntries(collected);
}

function processBlobs(blobs) {
  var collected = [];
  for (var i = 0; i < blobs.length; i++) {
    var b = blobs[i];
    if (b.type === 'application/zip' || isArchiveName(b.name)) collected.push({ kind: 'zipfile', file: b });
    else if (isSupportedExt(b.name) || (b.type && (b.type.startsWith('image/') || b.type.startsWith('video/')))) {
      if (b.size > 0) collected.push({ kind: 'plain', file: b, path: b.name || ('paste' + (b.type.startsWith('video/') ? '.mp4' : extOf(b.type))) });
    }
  }
  processCollectedEntries(collected);
}

function makePlainItem(file) {
  return {
    name: file.name || ('blob' + extOf(file.type)),
    path: file.name || ('blob' + extOf(file.type)),
    kind: 'plain',
    file: file,
    size: file.size
  };
}

async function addArchive(file, out, zipFileHandle) {
  try {
    var buf = await file.arrayBuffer();
    var zipName = file.path || file.name || 'archive.zip';
    var res = await fetch('/api/archive/sources?name=' + encodeURIComponent(zipName), {
      method: 'POST',
      headers: { 'Content-Type': 'application/octet-stream' },
      body: buf
    });
    if (!res.ok) {
      showMsg('archive http ' + res.status);
      console.warn('archive upload failed:', res.status);
      return;
    }
    var data = await res.json();
    var sourceId = data.sourceId;
    var format = data.format || 'zip';
    // The archive manifest lists ALL entries (directories and non-images
    // included); filter to the image entries the gallery serves so the item
    // list matches the legacy zip session manifest exactly.
    var all = (data.manifest && (data.manifest.Entries || data.manifest.entries)) || [];
    var imgs = [];
    for (var i = 0; i < all.length; i++) {
      var e = all[i];
      var ePath = e.Path || e.path || '';
      if (e.IsDir || e.isDir) continue;
      if (!_isArchiveImageExt(ePath)) continue;
      imgs.push(e);
    }
    // zipFileHandle: FileSystemFileHandle|null — null means the zip cannot be
    // written back to disk (e.g. pasted blob, legacy drop). UI will degrade
    // delete/overwrite actions accordingly.
    var handle = zipFileHandle || null;
    // Retain the original Blob only when there is no FS handle to re-create
    // the source from — those cases (pasted/legacy-drop zips) need it for
    // rehydrateZipSession on a source TTL expiry. FS-handle packs rehydrate
    // via handle.getFile().
    var rehydrateBlob = handle ? null : file;
    for (var j = 0; j < imgs.length; j++) {
      var en = imgs[j];
      var p = en.Path || en.path;
      out.push({
        name: p.split('/').pop(),
        path: zipName + '/' + p,
        kind: 'zip',
        // Position in the filtered image list — the same ordering the review
        // backend uses for archive sources, so review results map back.
        index: j,
        zipPath: p,
        sourceId: sourceId,
        archiveFormat: format,
        archiveName: zipName,
        size: en.Size || en.size || 0,
        getBlob: null,
        zipFileHandle: handle,
        zipFile: rehydrateBlob
      });
    }
  } catch (e) {
    showMsg('archive error');
    console.warn('addArchive failed:', e);
  }
}

function finalizeItems(out) {
  clearObjectURLs();
  if (!out.length) {
    if (typeof syncRawItemsClear === 'function') syncRawItemsClear();
    galleryState.items = [];
    galleryState.index = -1;
    updateDirStructure();
    renderThumbnails();
    renderActive(-1);
    return;
  }
  sortItems(out);
  if (typeof syncRawItemsReplace === 'function') {
    galleryState.items = syncRawItemsReplace(out);
  } else {
    galleryState.items = out;
  }
  galleryState.index = -1;
  updateDirStructure();
  renderThumbnails();
  setActive(0);
}

function appendItems(out) {
  if (!out.length) return;
  sortItems(out);
  if (typeof syncRawItemsAppend === 'function') {
    galleryState.items = syncRawItemsAppend(out);
  } else {
    galleryState.items = galleryState.items.concat(out);
  }
  updateDirStructure();
  renderThumbnails();
  if (galleryState.index >= 0 && galleryState.index < galleryState.items.length) {
    renderActive(galleryState.index);
  } else if (galleryState.items.length) {
    setActive(0);
  }
  renderTreePanel();
}

function appendVideoItems(outVid) {
  if (!outVid.length) return;
  var hadNoVideos = (galleryState.videoItems.length === 0);
  // Video items must not go through sortItems(): the image tree sort option
  // (size/created/playTime aggregates) is meaningless for the video list.
  outVid.sort(function(a, b) {
    return naturalComparePath(a.path, b.path);
  });
  galleryState.videoItems = galleryState.videoItems.concat(outVid);
  updateVideoDirStructure();
  if (hadNoVideos) {
    galleryState.videoIndex = -1;
    if (galleryState.viewMode === 'single' && galleryState.items.length === 0) {
      galleryState.mediaType = 'video';
      updateLayoutMode();
    }
    setVideoActive(0);
  } else if (typeof renderVideoTreePanel === 'function') {
    renderVideoTreePanel();
  } else {
    renderTreePanel();
  }
}

// ---------- MediaBridge import entry --------------------------------
// The ONLY sanctioned way for external producers (GIF editor exports,
// Download "Play", future Archive pack outputs) to push media into Gallery.
// Gallery owns its own state: this function is the sole writer of
// galleryState on behalf of a handoff — callers register a MediaAsset via
// MediaBridge.register() and call MediaBridge.openGallery(assetId); they must
// NOT touch galleryState or hand absolute temp paths.
var _bridgeImported = {}; // assetId -> true; dedupe across handoffs

function buildBridgeVideoItem(a) {
  return {
    name: a.name,
    path: a.name,
    kind: 'plain',
    mainURL: a.url || null,
    size: a.size || 0,
    assetId: a.assetId
  };
}

function importBridgeImageAsset(a, out) {
  return window.MediaBridge.getAssetBlob(a.assetId).then(function(blob) {
    if (!blob) return;
    out.push({
      name: a.name,
      path: a.name,
      kind: 'plain',
      file: blob,
      size: blob.size || a.size || 0,
      assetId: a.assetId
    });
  });
}

function importBridgeArchiveAsset(a, out) {
  return window.MediaBridge.getAssetBlob(a.assetId).then(function(blob) {
    if (!blob) return;
    // Register the pack bytes as an archive source (/api/archive/sources) and
    // let addArchive expand the manifest into Gallery items (deduped by
    // assetId). The source is server-side; no absolute path crosses the bridge.
    var f = new File([blob], a.name || 'archive.zip', { type: a.mime || 'application/zip' });
    return addArchive(f, out, null);
  });
}

/**
 * galleryImportAssets(assets) — import a batch of MediaBridge assets into
 * Gallery. `assets` entries: {assetId, name, mime, kind, format?, url?,
 * serverAssetId?}. Images are added as plain items (their bytes are resolved
 * through MediaBridge.getAssetBlob so the bridge may release its copy after
 * import); videos stream straight from the asset's controlled server URL;
 * archives (kind 'archive' or zip mime) are registered as archive sources
 * through /api/archive/sources and expanded by addArchive (deduped by
 * assetId). Duplicate assetIds are skipped. Returns a Promise resolving to
 * the number of items appended.
 */
function galleryImportAssets(assets) {
  if (!assets || !assets.length) return Promise.resolve(0);
  var out = [];
  var outVid = [];
  var tasks = [];
  var pending = [];
  for (var i = 0; i < assets.length; i++) {
    var a = assets[i];
    if (!a || !a.assetId || _bridgeImported[a.assetId]) continue;
    _bridgeImported[a.assetId] = true; // claim first; rolled back on failure
    pending.push(a.assetId);
    if (a.kind === 'video' || (a.mime && a.mime.indexOf('video/') === 0)) {
      outVid.push(buildBridgeVideoItem(a));
    } else if (a.kind === 'archive' || (a.mime && a.mime.indexOf('zip') >= 0)) {
      tasks.push(importBridgeArchiveAsset(a, out));
    } else {
      tasks.push(importBridgeImageAsset(a, out));
    }
  }
  if (!pending.length) return Promise.resolve(0);
  return Promise.all(tasks).then(function() {
    var base = galleryState.items.length;
    appendItems(out);
    var vbase = galleryState.videoItems.length;
    appendVideoItems(outVid);
    if (out.length && outVid.length === 0 && galleryState.items.length > base) {
      setActive(base); // jump to the first newly imported image
    }
    if (outVid.length && galleryState.videoItems.length > vbase) {
      if (galleryState.mediaType !== 'video') {
        galleryState.mediaType = 'video';
        if (typeof updateLayoutMode === 'function') updateLayoutMode();
      }
      setVideoActive(vbase); // play the first newly imported video
    }
    var count = out.length + outVid.length;
    if (count > 0 && typeof toast === 'function') {
      toast(t('mediaBridgeImported', [String(count)]), 'success');
    }
    return count;
  }).catch(function(err) {
    // Roll back claims so a later retry can re-attempt the failed assets.
    pending.forEach(function(id) { delete _bridgeImported[id]; });
    console.warn('galleryImportAssets failed:', err);
    return 0;
  });
}

// ---------- event handlers ---------------------------------------
function onDragOver(e) {
  e.preventDefault();
  if (e.dataTransfer) e.dataTransfer.dropEffect = 'copy';
}

function onDragEnter(e) {
  e.preventDefault();
  var zone = document.getElementById('gallery-layout');
  if (zone) zone.classList.add('drag-active');
}

function onDragLeave(e) {
  var zone = document.getElementById('gallery-layout');
  if (zone) zone.classList.remove('drag-active');
}

function showPermissionNoticeModal() {
  return new Promise(function(resolve) {
    var overlay = document.createElement('div');
    overlay.className = 'pg-modal-overlay show';
    overlay.style.cssText = 'position:fixed;inset:0;z-index:10000;display:flex;align-items:center;justify-content:center;background:rgba(0,0,0,0.6);backdrop-filter:blur(10px);-webkit-backdrop-filter:blur(10px);opacity:1;pointer-events:auto;';
    
    var modal = document.createElement('div');
    modal.className = 'pg-modal';
    modal.style.cssText = 'background:var(--modal-bg);border:1px solid var(--glass-border);border-radius:var(--radius-lg);padding:24px;width:90%;max-width:440px;box-shadow:0 20px 50px rgba(0,0,0,0.5);color:var(--text);font-family:inherit;text-align:center;';
    
    modal.innerHTML = 
      '<div style="font-size:36px;margin-bottom:12px">📁</div>' +
      '<div style="font-size:16px;font-weight:700;margin-bottom:8px">' + (pgT('File Permission Required') || '需要文件读写权限确认') + '</div>' +
      '<div style="font-size:13px;color:var(--text-secondary);line-height:1.6;margin-bottom:20px">' + 
        (pgT('To allow file deletion, renaming, and editing directly within Gallery, browser read/write permission is required. Please click "Allow" in the upcoming browser prompt.') || '为了支持在 Gallery 中对拖入的文件进行重命名、修改与删除，稍后浏览器将在窗口顶部弹出读写授权请求，请点击“允许”。') + 
      '</div>' +
      '<button id="perm-notice-ok-btn" class="pg-btn" style="width:100%;padding:10px 16px;background:var(--accent);color:#fff;border-radius:var(--radius-sm);font-weight:600;cursor:pointer;border:none">' + 
        (pgT('Continue') || '我知道了，继续授权') + 
      '</button>';
      
    overlay.appendChild(modal);
    document.body.appendChild(overlay);
    
    var btn = modal.querySelector('#perm-notice-ok-btn');
    btn.onclick = function() {
      if (overlay.parentNode) overlay.parentNode.removeChild(overlay);
      resolve();
    };
  });
}

async function onDrop(e) {
  e.preventDefault();
  var zone = document.getElementById('gallery-layout');
  if (zone) zone.classList.remove('drag-active');
  var dt = e.dataTransfer;
  if (!dt || !dt.items) {
    if (dt && dt.files && dt.files.length) {
      processFiles(Array.prototype.slice.call(dt.files));
    }
    return;
  }

  // Modern path: File System Access API (Chrome/Edge 86+)
  // Provides FileSystemFileHandle / FileSystemDirectoryHandle with
  // remove() and createWritable() capabilities.
  if (typeof DataTransferItem.prototype.getAsFileSystemHandle === 'function') {
    // IMPORTANT: getAsFileSystemHandle() must be called synchronously in the
    // same tick — the promise must be collected, not awaited between calls.
    var handlePromises = [];
    for (var i = 0; i < dt.items.length; i++) {
      var item = dt.items[i];
      if (item.kind !== 'file') continue;
      try {
        var p = item.getAsFileSystemHandle();
        if (p) handlePromises.push(p);
      } catch (err) {
        console.warn('getAsFileSystemHandle error:', err);
      }
    }
    if (handlePromises.length) {
      var handles = await Promise.all(handlePromises);
      // Front-load readwrite permission: request on the FIRST handle that
      // needs it only. Chromium shares the grant across handles from the same
      // parent directory, so a single dialog covers all dropped files.
      var _permRequested = false;
      for (var pi = 0; pi < handles.length; pi++) {
        if (!handles[pi] || !handles[pi].requestPermission) continue;
        try {
          var _ps = await handles[pi].queryPermission({ mode: 'readwrite' });
          if (_ps === 'granted') continue;
          if (!_permRequested) {
            await showPermissionNoticeModal();
            await handles[pi].requestPermission({ mode: 'readwrite' });
            _permRequested = true;
          }
        } catch (e) { /* best-effort */ }
      }
      var out = [];
      var outVid = [];
      for (var j = 0; j < handles.length; j++) {
        var h = handles[j];
        if (!h) continue;
        if (h.kind === 'directory') {
          try {
            await walkDir(h, '', out, outVid);
          } catch (err) {
            console.warn('walkDir drop failed:', err);
          }
        } else if (h.kind === 'file') {
          if (isArchiveName(h.name)) {
            try {
              var ff = await h.getFile();
              out.push({ kind: 'zipfile', file: ff, zipFileHandle: h });
            } catch (err) {
              console.warn('drop zip handle failed:', err);
            }
          } else if (isSupportedExt(h.name)) {
            if (isVideoExt(h.name)) {
              outVid.push({
                name: h.name,
                path: h.name,
                kind: 'fs',
                handle: h,
                rootDirHandle: null, // individual file, no directory context
                getBlob: function(v) { return function() { return v.getFile(); }; }(h),
                size: 0
              });
            } else {
              out.push({
                name: h.name,
                path: h.name,
                kind: 'fs',
                handle: h,
                rootDirHandle: null, // individual file, no directory context
                getBlob: function(v) { return function() { return v.getFile(); }; }(h),
                size: 0
              });
            }
          }
        }
      }
      // walkDir now collects dropped archives as zipfile entries; show the
      // plain files immediately, then register packs progressively.
      var dropZips = [];
      var dropPlain = [];
      for (var k = 0; k < out.length; k++) {
        if (out[k].kind === 'zipfile') dropZips.push(out[k]);
        else dropPlain.push(out[k]);
      }
      if (dropPlain.length) {
        appendItems(dropPlain);
      }
      if (outVid.length) {
        appendVideoItems(outVid);
      }
      await processZipFilesProgressive(dropZips);
      return;
    }
  }

  // Fallback: webkitGetAsEntry / getAsFile (no handle — items cannot be
  // deleted from disk; UI will degrade delete/overwrite actions accordingly).
  var promises = [];
  for (var i = 0; i < dt.items.length; i++) {
    var item = dt.items[i];
    if (item.kind !== 'file') continue;
    if (typeof item.webkitGetAsEntry === 'function') {
      var entry = item.webkitGetAsEntry();
      if (entry) {
        promises.push(readEntryRecursive(entry, ''));
        continue;
      }
    }
    var f = item.getAsFile();
    if (f && f.size > 0) {
      if (isArchiveName(f.name)) promises.push(Promise.resolve([{ kind: 'zipfile', file: f, path: f.name }]));
      else if (isSupportedExt(f.name)) promises.push(Promise.resolve([{ kind: 'plain', file: f, path: f.name }]));
    }
  }

  if (promises.length) {
    Promise.all(promises).then(function(results) {
      var flat = [];
      for (var r = 0; r < results.length; r++) {
        flat = flat.concat(results[r]);
      }
      processCollectedEntries(flat);
    }).catch(function(err) { console.warn('drop parse failed:', err); });
  }
}

async function onPaste(e) {
  // 1. 优先尝试调后端 paste-paths 读取 Windows 系统剪贴板 (CF_HDROP) 路径
  try {
    var cpRes = await fetch('/api/gallery/paste-paths', { method: 'POST' });
    if (cpRes.ok) {
      var cpData = await cpRes.json();
      if (cpData.grants && cpData.grants.length) {
        if (e) e.preventDefault();
        await loadBackendGrants(cpData.grants);
        return;
      }
    }
  } catch (err) {
    console.warn('paste-paths failed, falling back:', err);
  }

  var cd = e.clipboardData;
  if (!cd || !cd.items) return;

  // 2. 检查前端剪贴板中是否有 file 元素或纯文本
  var hasFiles = false;
  for (var fi = 0; fi < cd.items.length; fi++) {
    if (cd.items[fi].kind === 'file' || (cd.items[fi].kind === 'string' && cd.items[fi].type === 'text/plain')) {
      hasFiles = true;
      break;
    }
  }
  if (!hasFiles) return;

  // Fallback: File System Access API (screenshots, non-Windows, etc.)
  // Modern path: File System Access API
  if (typeof DataTransferItem.prototype.getAsFileSystemHandle === 'function') {
    var handlePromises = [];
    for (var i = 0; i < cd.items.length; i++) {
      var it = cd.items[i];
      if (it.kind !== 'file') continue;
      try {
        var p = it.getAsFileSystemHandle();
        if (p) handlePromises.push(p);
      } catch (err) {
        console.warn('getAsFileSystemHandle paste error:', err);
      }
    }
    if (handlePromises.length) {
      var handles = await Promise.all(handlePromises);
      var out = [];
      var outVid = [];
      for (var j = 0; j < handles.length; j++) {
        var h = handles[j];
        if (!h) continue;
        if (h.kind === 'directory') {
          try {
            await walkDir(h, '', out, outVid);
          } catch (err) {
            console.warn('walkDir paste failed:', err);
          }
        } else if (h.kind === 'file') {
          if (isArchiveName(h.name)) {
            try {
              var ff = await h.getFile();
              out.push({ kind: 'zipfile', file: ff, zipFileHandle: h });
            } catch (err) {
              console.warn('paste zip handle failed:', err);
            }
          } else if (isSupportedExt(h.name)) {
            if (isVideoExt(h.name)) {
              outVid.push({
                name: h.name,
                path: h.name,
                kind: 'fs',
                handle: h,
                rootDirHandle: null, // individual file, no directory context
                getBlob: function(v) { return function() { return v.getFile(); }; }(h),
                size: 0
              });
            } else {
              out.push({
                name: h.name,
                path: h.name,
                kind: 'fs',
                handle: h,
                rootDirHandle: null, // individual file, no directory context
                getBlob: function(v) { return function() { return v.getFile(); }; }(h),
                size: 0
              });
            }
          }
        }
      }
      // Plain files first (tree + first image now), packs stream in.
      var pasteZips = [];
      var pastePlain = [];
      for (var k = 0; k < out.length; k++) {
        if (out[k].kind === 'zipfile') pasteZips.push(out[k]);
        else pastePlain.push(out[k]);
      }
      if (pastePlain.length) {
        appendItems(pastePlain);
      }
      if (outVid.length) {
        appendVideoItems(outVid);
      }
      await processZipFilesProgressive(pasteZips);
      e.preventDefault();
      return;
    }
  }

  // Fallback: webkitGetAsEntry / getAsFile (no handle)
  var promises = [];
  for (var i = 0; i < cd.items.length; i++) {
    var it = cd.items[i];
    if (it.kind !== 'file') continue;
    if (typeof it.webkitGetAsEntry === 'function') {
      var entry = it.webkitGetAsEntry();
      if (entry) {
        promises.push(readEntryRecursive(entry, ''));
        continue;
      }
    }
    var blob = it.getAsFile();
    if (blob && blob.size > 0) {
      var nm = blob.name || '';
      if (isArchiveName(nm)) promises.push(Promise.resolve([{ kind: 'zipfile', file: blob, path: nm }]));
      else if (isSupportedExt(nm) || (blob.type && blob.type.startsWith('image/'))) {
        promises.push(Promise.resolve([{ kind: 'plain', file: blob, path: nm || ('paste' + extOf(blob.type)) }]));
      }
    }
  }
  if (!promises.length) return;
  e.preventDefault();
  Promise.all(promises).then(function(results) {
    var flat = [];
    for (var r = 0; r < results.length; r++) {
      flat = flat.concat(results[r]);
    }
    processCollectedEntries(flat);
  }).catch(function(err) { console.warn('paste parse failed:', err); });
}

function onOpenClick() {
  // Prefer backend native picker (returns absolute paths, zero browser
  // permission dialogs for subsequent disk operations).
  onOpenDirBackend().catch(function(err) {
    console.warn('backend open-dir failed, falling back to FSAA:', err);
    // Fallback: File System Access API (for non-local or unsupported platforms)
    if (typeof window.showDirectoryPicker === 'function') {
      onOpenDir().catch(function(e2) { console.warn('showDirectoryPicker failed:', e2); });
    } else if (typeof window.showOpenFilePicker === 'function') {
      onOpenFiles().catch(function(e2) { console.warn('showOpenFilePicker failed:', e2); });
    } else {
      var input = document.getElementById('gallery-file-input');
      if (input) input.click();
    }
  });
}

// onOpenDirBackend calls the backend native directory picker and loads files
// via the backend file-serving API. Items get kind:'backend' with absolute
// paths — all disk operations (delete/rename) go through the Go backend with
// zero browser permission dialogs.
async function onOpenDirBackend() {
  var res = await fetch('/api/gallery/open-dir', { method: 'POST' });
  if (!res.ok) throw new Error('open-dir http ' + res.status);
  var data = await res.json();
  if (!data.grantId || !data.files || !data.files.length) return;
  var grantId = data.grantId;

  var out = [];
  var outVid = [];
  var zipJobs = [];
  for (var i = 0; i < data.files.length; i++) {
    var f = data.files[i];
    if (f.kind === 'zip') {
      // Deferred: the pack is expanded progressively after the loose files
      // are shown, so one slow manifest cannot delay first display.
      zipJobs.push({ grantId: grantId, rel: f.rel, name: f.rel });
    } else if (f.kind === 'video') {
      outVid.push({
        name: f.name,
        path: f.rel,
        kind: 'backend',
        grantId: grantId,
        rel: f.rel,
        getBlob: function(gid, rel) { return function() {
          return fetch('/api/gallery/file?grantId=' + encodeURIComponent(gid) + '&rel=' + encodeURIComponent(rel)).then(function(r) {
            if (!r.ok) throw new Error('file http ' + r.status);
            return r.blob();
          });
        }; }(grantId, f.rel),
        size: f.size
      });
    } else {
      out.push({
        name: f.name,
        path: f.rel,
        kind: 'backend',
        grantId: grantId,
        rel: f.rel,
        getBlob: function(gid, rel) { return function() {
          return fetch('/api/gallery/file?grantId=' + encodeURIComponent(gid) + '&rel=' + encodeURIComponent(rel)).then(function(r) {
            if (!r.ok) throw new Error('file http ' + r.status);
            return r.blob();
          });
        }; }(grantId, f.rel),
        size: f.size
      });
    }
  }
  // Loose files first (tree + first image render now), packs stream in.
  if (outVid.length) { appendVideoItems(outVid); }
  if (out.length) { appendItems(out); }
  await processBackendZipsProgressive(zipJobs);
}

// loadBackendPaths loads gallery items from absolute file/directory paths
// loadBackendPaths handles array of absolute local file system paths
// (obtained from clipboard CF_HDROP or other backend sources). Directories
async function loadBackendGrants(grants) {
  var out = [];
  var outVid = [];
  var zipJobs = [];
  for (var i = 0; i < grants.length; i++) {
    var g = grants[i];
    var grantId = g.pathGrantId;
    var name = g.name || 'file';
    if (!grantId) continue;

    if (g.isDir) {
      // Directory grant: expand via list-dir (same grant id).
      try {
        var listRes = await fetch('/api/gallery/list-dir', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ grantId: grantId })
        });
        if (listRes.ok) {
          var listData = await listRes.json();
          if (listData.files && listData.files.length) {
            processBackendFileList(listData.files, grantId, out, outVid, zipJobs);
            continue;
          }
        }
      } catch (e) { console.warn('list-dir failed:', e); }
    }

    // 单个文件分类处理
    if (g.kind === 'zip' || isZipName(name)) {
      // Deferred: expanded progressively after the loose files are shown.
      zipJobs.push({ grantId: grantId, rel: '', name: name });
    } else if (isSupportedExt(name)) {
      var item = {
        name: name, path: name, kind: 'backend',
        grantId: grantId, rel: '',
        getBlob: function(gid) { return function() {
          return fetch('/api/gallery/file?grantId=' + encodeURIComponent(gid)).then(function(r) {
            if (!r.ok) throw new Error('file http ' + r.status);
            return r.blob();
          });
        }; }(grantId),
        size: g.size || 0
      };
      if (isVideoExt(name)) { outVid.push(item); } else { out.push(item); }
    }
  }
  // Loose files first so the tree + first image render immediately.
  if (outVid.length) { appendVideoItems(outVid); }
  if (out.length) { appendItems(out); }
  // Packs then stream in progressively (bounded concurrency).
  await processBackendZipsProgressive(zipJobs);
}

// processBackendFileList converts a backend file listing into gallery items.
// Zip entries are NOT expanded here — they are pushed onto zipJobs and
// processed progressively by processBackendZipsProgressive so the listing's
// loose files can render immediately.
function processBackendFileList(files, grantId, out, outVid, zipJobs) {
  for (var i = 0; i < files.length; i++) {
    var f = files[i];
    if (f.kind === 'zip') {
      if (zipJobs) zipJobs.push({ grantId: grantId, rel: f.rel, name: f.rel });
      continue;
    } else if (f.kind === 'video') {
      outVid.push({
        name: f.name, path: f.rel, kind: 'backend',
        grantId: grantId, rel: f.rel,
        getBlob: function(gid, rel) { return function() {
          return fetch('/api/gallery/file?grantId=' + encodeURIComponent(gid) + '&rel=' + encodeURIComponent(rel)).then(function(r) {
            if (!r.ok) throw new Error('file http ' + r.status);
            return r.blob();
          });
        }; }(grantId, f.rel),
        size: f.size
      });
    } else {
      out.push({
        name: f.name, path: f.rel, kind: 'backend',
        grantId: grantId, rel: f.rel,
        getBlob: function(gid, rel) { return function() {
          return fetch('/api/gallery/file?grantId=' + encodeURIComponent(gid) + '&rel=' + encodeURIComponent(rel)).then(function(r) {
            if (!r.ok) throw new Error('file http ' + r.status);
            return r.blob();
          });
        }; }(grantId, f.rel),
        size: f.size
      });
    }
  }
}

async function onOpenDir() {
  var dirHandle = await window.showDirectoryPicker({ mode: 'readwrite' });
  var out = [];
  var outVid = [];
  await walkDir(dirHandle, '', out, outVid);
  // walkDir collects archives as zipfile entries; show plain files first,
  // then register packs progressively.
  var openZips = [];
  var openPlain = [];
  for (var i = 0; i < out.length; i++) {
    if (out[i].kind === 'zipfile') openZips.push(out[i]);
    else openPlain.push(out[i]);
  }
  if (outVid.length) { appendVideoItems(outVid); }
  if (openPlain.length) { appendItems(openPlain); }
  await processZipFilesProgressive(openZips);
}

async function onOpenFiles() {
  var handles = await window.showOpenFilePicker({ multiple: true, mode: 'readwrite' });
  var fsHandles = [];
  var blobs = [];
  for (var i = 0; i < handles.length; i++) {
    var h = handles[i];
    if (h.kind === 'directory') {
      await walkDir(h.handle, '', fsHandles);
    } else {
      if (isArchiveName(h.name)) blobs.push({ kind: 'ziphandle', handle: h });
      else fsHandles.push({ kind: 'file', handle: h });
    }
  }
  await processHandles(fsHandles, blobs);
}