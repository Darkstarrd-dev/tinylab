// demo-fighter-lab-pack.js — Pure frontend memory unpacker (.codex-pet / .zip / folder),
// Blob URL lifecycle manager, v3 bundle validator, and host Desktop Pet catalog aggregator.
// UMD dual-mode: exposes window.FighterLabPack in browsers and module.exports in Node.
// Zero backend uploads, zero disk writes, zero external dependencies.
(function (root, factory) {
  var api = factory(root);
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  }
  if (root) {
    root.FighterLabPack = api;
  }
})(typeof window !== 'undefined' ? window : (typeof globalThis !== 'undefined' ? globalThis : this), function (root) {
  'use strict';

  var MAX_ZIP_ENTRIES = 256;
  var MAX_SINGLE_FILE_BYTES = 64 * 1024 * 1024; // 64 MiB
  var MAX_TOTAL_BYTES = 128 * 1024 * 1024;      // 128 MiB
  var MAX_PET_JSON_BYTES = 256 * 1024;          // 256 KiB
  var MAX_SHEETS = 32;
  var MAX_ANIMATIONS = 256;
  var MAX_FRAME_DIM = 1024;
  var MAX_FPS = 60;
  var MAX_DURATION_MS = 60000;
  var MAX_PATH_LEN = 255;

  var EOCD_SIGNATURE = 0x06054b50;
  var CD_SIGNATURE = 0x02014b50;
  var LOCAL_SIGNATURE = 0x04034b50;

  var ALLOWED_IMAGE_EXTS = {
    '.webp': 'image/webp',
    '.png': 'image/png',
    '.apng': 'image/png',
    '.gif': 'image/gif',
    '.jpg': 'image/jpeg',
    '.jpeg': 'image/jpeg'
  };

  var RECOMMENDED_COMBAT_ANIMS = [
    'fight-idle', 'crouch', 'walk-forward', 'walk-back',
    'dash', 'backdash', 'jump-rise', 'jump-fall',
    'block-high', 'block-low', 'hit-light', 'hit-heavy',
    'knockdown', 'wakeup', 'ko', 'victory'
  ];

  var trackedEntries = new Set();
  var tempPackSeq = 0;

  function utf8Len(str) {
    var s = String(str == null ? '' : str);
    if (typeof TextEncoder === 'function') {
      return new TextEncoder().encode(s).length;
    }
    var bytes = 0;
    for (var i = 0; i < s.length; i++) {
      var c = s.charCodeAt(i);
      if (c < 0x80) bytes += 1;
      else if (c < 0x800) bytes += 2;
      else if (c >= 0xd800 && c <= 0xdbff && i + 1 < s.length) {
        bytes += 4;
        i += 1;
      } else bytes += 3;
    }
    return bytes;
  }

  function decodeUtf8(bytes) {
    if (typeof TextDecoder === 'function') {
      return new TextDecoder('utf-8', { fatal: false }).decode(bytes);
    }
    if (typeof Buffer !== 'undefined') {
      return Buffer.from(bytes.buffer, bytes.byteOffset, bytes.byteLength).toString('utf8');
    }
    var out = '';
    for (var i = 0; i < bytes.length; i++) out += String.fromCharCode(bytes[i]);
    return out;
  }

  function toUint8Array(input) {
    if (!input) return new Uint8Array(0);
    if (input instanceof Uint8Array) return input;
    if (input instanceof ArrayBuffer) return new Uint8Array(input);
    if (ArrayBuffer.isView(input)) {
      return new Uint8Array(input.buffer, input.byteOffset, input.byteLength);
    }
    throw new Error('Expected ArrayBuffer or Uint8Array');
  }

  function readU16(bytes, off) {
    return bytes[off] | (bytes[off + 1] << 8);
  }

  function readU32(bytes, off) {
    return (
      bytes[off] |
      (bytes[off + 1] << 8) |
      (bytes[off + 2] << 16) |
      (bytes[off + 3] << 24)
    ) >>> 0;
  }

  function getExt(path) {
    var s = String(path || '');
    var slash = s.lastIndexOf('/');
    var base = slash >= 0 ? s.slice(slash + 1) : s;
    var dot = base.lastIndexOf('.');
    return dot >= 0 ? base.slice(dot).toLowerCase() : '';
  }

  function guessMimeType(fileName) {
    var ext = getExt(fileName);
    if (ALLOWED_IMAGE_EXTS[ext]) return ALLOWED_IMAGE_EXTS[ext];
    if (ext === '.svg') return 'image/svg+xml';
    if (ext === '.json') return 'application/json';
    return 'application/octet-stream';
  }

  function makeCodedError(code, message) {
    var err = new Error(message);
    err.code = code;
    return err;
  }

  /**
   * Normalizes a relative archive/folder entry path and rejects path traversal,
   * absolute paths, Windows drive prefixes, NUL bytes, and oversized paths.
   */
  function hasOwn(obj, key) {
    return !!obj && typeof obj === 'object' && Object.prototype.hasOwnProperty.call(obj, key);
  }

  function isMacJunkPath(p) {
    if (!p) return false;
    if (p === '__MACOSX' || p.indexOf('__MACOSX/') === 0) return true;
    var slash = p.lastIndexOf('/');
    var base = slash >= 0 ? p.slice(slash + 1) : p;
    return base === '.DS_Store';
  }

  function normalizeEntryPath(rawPath) {
    var p = String(rawPath == null ? '' : rawPath);
    if (!p) return '';
    if (p.indexOf('\0') >= 0) {
      throw makeCodedError('BAD_PATH', 'Invalid entry path containing NUL byte');
    }
    p = p.replace(/\\/g, '/');
    if (p.length > MAX_PATH_LEN) {
      throw makeCodedError('BAD_PATH', 'Entry path exceeds ' + MAX_PATH_LEN + ' characters: ' + p.slice(0, 48));
    }
    if (p.charAt(0) === '/') {
      throw makeCodedError('BAD_PATH', 'Absolute entry path is forbidden: ' + p);
    }
    if (/^[A-Za-z]:/.test(p)) {
      throw makeCodedError('BAD_PATH', 'Drive-prefixed entry path is forbidden: ' + p);
    }
    var isDir = p.charAt(p.length - 1) === '/';
    var rawParts = p.split('/');
    var outParts = [];
    for (var i = 0; i < rawParts.length; i++) {
      var seg = rawParts[i];
      if (!seg || seg === '.') continue;
      if (seg === '..') {
        throw makeCodedError('BAD_PATH', 'Path traversal entry is forbidden: ' + p);
      }
      outParts.push(seg);
    }
    if (outParts.length === 0) return '';
    if (/^[A-Za-z]:/.test(outParts[0])) {
      throw makeCodedError('BAD_PATH', 'Drive-prefixed entry path is forbidden: ' + p);
    }
    return outParts.join('/') + (isDir ? '/' : '');
  }

  /**
   * Strips a single shared top-level wrapper directory when no root-level pet.json exists.
   */
  function stripCommonTopDir(entriesMap) {
    var filtered = new Map();
    entriesMap.forEach(function (val, key) {
      if (!isMacJunkPath(key)) filtered.set(key, val);
    });
    var keys = Array.from(filtered.keys());
    if (keys.length === 0) return filtered;
    if (filtered.has('pet.json')) return filtered;

    var topDir = '';
    for (var i = 0; i < keys.length; i++) {
      var k = keys[i];
      var slash = k.indexOf('/');
      if (slash <= 0) {
        return filtered; // has another root-level file
      }
      var dir = k.slice(0, slash);
      if (!topDir) topDir = dir;
      else if (topDir !== dir) return filtered;
    }
    if (!topDir) return filtered;

    var prefix = topDir + '/';
    var out = new Map();
    for (var j = 0; j < keys.length; j++) {
      var orig = keys[j];
      var stripped = orig.slice(prefix.length);
      if (!stripped) continue;
      if (out.has(stripped)) {
        throw makeCodedError('DUPLICATE_ENTRY', 'Duplicate normalized entry path: ' + stripped);
      }
      out.set(stripped, filtered.get(orig));
    }
    return out;
  }

  async function inflateDeflateRawWithLimit(compSlice, perFileLimit, totalRemaining) {
    var maxAllowed = Math.min(perFileLimit, totalRemaining);
    if (typeof DecompressionStream !== 'function') {
      throw makeCodedError('NO_DECOMPRESSION_STREAM', 'DecompressionStream("deflate-raw") is unavailable in this environment');
    }
    var ds = new DecompressionStream('deflate-raw');
    var writer = ds.writable.getWriter();
    var reader = ds.readable.getReader();

    var writePromise = (async function () {
      await writer.write(compSlice);
      await writer.close();
    })();
    // Prevent unhandled rejection if reader cancels early due to size cap
    writePromise.catch(function () {});

    var chunks = [];
    var total = 0;
    try {
      while (true) {
        var step = await reader.read();
        if (step.done) break;
        var chunk = step.value;
        total += chunk.byteLength;
        if (total > maxAllowed) {
          try { await reader.cancel('size limit exceeded'); } catch (_) {}
          try { await writer.abort('size limit exceeded'); } catch (_) {}
          if (total > perFileLimit) {
            throw makeCodedError('FILE_TOO_LARGE', 'Decompressed entry exceeds per-file size limit (' + perFileLimit + ' bytes)');
          }
          throw makeCodedError('TOTAL_TOO_LARGE', 'Decompressed archive exceeds total size limit (' + MAX_TOTAL_BYTES + ' bytes)');
        }
        chunks.push(chunk);
      }
      await writePromise;
    } catch (err) {
      if (err && (err.code === 'FILE_TOO_LARGE' || err.code === 'TOTAL_TOO_LARGE')) throw err;
      throw makeCodedError('CORRUPT_DEFLATE', 'Failed to inflate ZIP entry: ' + (err && err.message ? err.message : String(err)));
    }

    var out = new Uint8Array(total);
    var offset = 0;
    for (var i = 0; i < chunks.length; i++) {
      out.set(chunks[i], offset);
      offset += chunks[i].byteLength;
    }
    return out;
  }

  /**
   * Parses a standard ZIP archive (.codex-pet / .zip) entirely in memory.
   * Supports Stored (0) and Deflate (8) via native DecompressionStream('deflate-raw').
   */
  async function parseZipBuffer(bufferOrView) {
    var bytes = toUint8Array(bufferOrView);
    var len = bytes.byteLength;
    if (len < 22) {
      throw makeCodedError('INVALID_ZIP', 'Archive is too short to be a valid ZIP file');
    }

    var searchStart = Math.max(0, len - 65557);
    var eocdOffset = -1;
    for (var pos = len - 22; pos >= searchStart; pos--) {
      if (readU32(bytes, pos) === EOCD_SIGNATURE) {
        var cmtLen = readU16(bytes, pos + 20);
        if (pos + 22 + cmtLen === len) {
          eocdOffset = pos;
          break;
        }
      }
    }
    if (eocdOffset < 0) {
      throw makeCodedError('INVALID_ZIP', 'End of Central Directory signature not found');
    }

    var totalEntries = readU16(bytes, eocdOffset + 10);
    var cdSize = readU32(bytes, eocdOffset + 12);
    var cdOffset = readU32(bytes, eocdOffset + 16);

    if (totalEntries === 0xffff || cdSize === 0xffffffff || cdOffset === 0xffffffff) {
      throw makeCodedError('UNSUPPORTED_ZIP64', 'ZIP64 archives are not supported');
    }
    if (totalEntries > MAX_ZIP_ENTRIES) {
      throw makeCodedError('TOO_MANY_ENTRIES', 'ZIP contains ' + totalEntries + ' entries (max ' + MAX_ZIP_ENTRIES + ')');
    }
    if (cdOffset + cdSize > len) {
      throw makeCodedError('INVALID_ZIP', 'Central directory bounds exceed archive size');
    }

    var rawEntries = new Map();
    var cursor = cdOffset;
    var totalDecompressed = 0;
    var totalDeclared = 0;

    for (var i = 0; i < totalEntries; i++) {
      if (cursor + 46 > len || readU32(bytes, cursor) !== CD_SIGNATURE) {
        throw makeCodedError('INVALID_ZIP', 'Corrupt central directory header at entry ' + i);
      }
      var flags = readU16(bytes, cursor + 8);
      var method = readU16(bytes, cursor + 10);
      var compSize = readU32(bytes, cursor + 20);
      var uncompSize = readU32(bytes, cursor + 24);
      var nameLen = readU16(bytes, cursor + 28);
      var extraLen = readU16(bytes, cursor + 30);
      var commentLen = readU16(bytes, cursor + 32);
      var extAttrs = readU32(bytes, cursor + 38);
      var localOffset = readU32(bytes, cursor + 42);

      var nameStart = cursor + 46;
      var nameEnd = nameStart + nameLen;
      if (nameEnd + extraLen + commentLen > len) {
        throw makeCodedError('INVALID_ZIP', 'Central directory entry overflows archive');
      }
      var rawName = decodeUtf8(bytes.subarray(nameStart, nameEnd));
      cursor = nameEnd + extraLen + commentLen;

      if ((flags & 0x1) !== 0) {
        throw makeCodedError('ENCRYPTED_ZIP', 'Encrypted ZIP entries are not supported: ' + rawName);
      }
      var unixMode = (extAttrs >>> 16) & 0xf000;
      if (unixMode === 0xa000) {
        throw makeCodedError('SYMLINK_FORBIDDEN', 'Symbolic link entries are forbidden: ' + rawName);
      }

      var normPath = normalizeEntryPath(rawName);
      if (!normPath || normPath.charAt(normPath.length - 1) === '/') {
        continue; // directory entry
      }

      var isPetJson = normPath === 'pet.json' || normPath.slice(-9) === '/pet.json';
      var perFileCap = isPetJson ? MAX_PET_JSON_BYTES : MAX_SINGLE_FILE_BYTES;
      if (uncompSize > perFileCap) {
        if (isPetJson) {
          throw makeCodedError('PET_JSON_TOO_LARGE', 'pet.json exceeds 256 KiB limit (' + uncompSize + ' bytes)');
        }
        throw makeCodedError('FILE_TOO_LARGE', normPath + ' exceeds 64 MiB limit (' + uncompSize + ' bytes)');
      }
      if (totalDecompressed + uncompSize > MAX_TOTAL_BYTES || totalDeclared + uncompSize > MAX_TOTAL_BYTES) {
        throw makeCodedError('TOTAL_TOO_LARGE', 'Archive exceeds 128 MiB uncompressed limit');
      }
      totalDeclared += uncompSize;

      if (localOffset + 30 > len || readU32(bytes, localOffset) !== LOCAL_SIGNATURE) {
        throw makeCodedError('INVALID_ZIP', 'Invalid local file header for ' + normPath);
      }
      var localNameLen = readU16(bytes, localOffset + 26);
      var localExtraLen = readU16(bytes, localOffset + 28);
      var dataStart = localOffset + 30 + localNameLen + localExtraLen;
      var dataEnd = dataStart + compSize;
      if (dataEnd > len) {
        throw makeCodedError('INVALID_ZIP', 'Compressed payload overflows archive for ' + normPath);
      }

      var compSlice = bytes.subarray(dataStart, dataEnd);
      var data;
      if (method === 0) {
        if (compSlice.byteLength > perFileCap) {
          throw makeCodedError(isPetJson ? 'PET_JSON_TOO_LARGE' : 'FILE_TOO_LARGE', normPath + ' exceeds size limit');
        }
        if (totalDecompressed + compSlice.byteLength > MAX_TOTAL_BYTES) {
          throw makeCodedError('TOTAL_TOO_LARGE', 'Archive exceeds 128 MiB uncompressed limit');
        }
        data = bytes.slice(dataStart, dataEnd);
      } else if (method === 8) {
        data = await inflateDeflateRawWithLimit(compSlice, perFileCap, MAX_TOTAL_BYTES - totalDecompressed);
      } else {
        throw makeCodedError('UNSUPPORTED_METHOD', 'Unsupported ZIP compression method ' + method + ' for ' + normPath + ' (only Store/Deflate supported)');
      }

      if (rawEntries.has(normPath)) {
        throw makeCodedError('DUPLICATE_ENTRY', 'Duplicate archive entry: ' + normPath);
      }
      totalDecompressed += data.byteLength;
      rawEntries.set(normPath, data);
    }

    var normalizedEntries = stripCommonTopDir(rawEntries);
    return {
      entries: normalizedEntries,
      fileList: Array.from(normalizedEntries.keys()),
      totalBytes: totalDecompressed
    };
  }

  function resolveSheetMeta(rawManifest) {
    var sprite = (rawManifest && typeof rawManifest.sprite === 'object' && rawManifest.sprite) ? rawManifest.sprite : rawManifest || {};
    var sheetsInput = (rawManifest && rawManifest.sheets && typeof rawManifest.sheets === 'object')
      ? rawManifest.sheets
      : ((sprite && sprite.sheets && typeof sprite.sheets === 'object') ? sprite.sheets : null);

    var fallbackFrameW = (sprite.frame && sprite.frame.width) || sprite.frameWidth || 192;
    var fallbackFrameH = (sprite.frame && sprite.frame.height) || sprite.frameHeight || 208;
    var fallbackFps = typeof sprite.fps === 'number' ? sprite.fps : 8;
    var topPath = String(
      (rawManifest && rawManifest.spritesheetPath) ||
      sprite.spritesheetPath ||
      sprite.fileName ||
      ''
    ).trim();
    var normTop = '';
    if (topPath) {
      try { normTop = normalizeEntryPath(topPath).toLowerCase(); } catch (_) { normTop = topPath.toLowerCase(); }
    }
    var animations = (rawManifest && rawManifest.animations && typeof rawManifest.animations === 'object')
      ? rawManifest.animations
      : ((sprite && sprite.animations && typeof sprite.animations === 'object') ? sprite.animations : {});

    var declared = {};
    var declaredKeys = [];
    var hasDeclaredSheets = !!(sheetsInput && Object.keys(sheetsInput).length > 0);
    if (hasDeclaredSheets) {
      var keys = Object.keys(sheetsInput);
      for (var i = 0; i < keys.length; i++) {
        var k = keys[i];
        var sh = sheetsInput[k];
        if (!sh || typeof sh !== 'object') continue;
        declared[k] = {
          key: k,
          fileName: String(sh.fileName || sh.path || ''),
          frameWidth: (sh.frame && sh.frame.width !== undefined) ? sh.frame.width : (sh.frameWidth !== undefined ? sh.frameWidth : fallbackFrameW),
          frameHeight: (sh.frame && sh.frame.height !== undefined) ? sh.frame.height : (sh.frameHeight !== undefined ? sh.frameHeight : fallbackFrameH),
          columns: sh.columns,
          rows: sh.rows,
          sheetWidth: sh.sheetWidth,
          sheetHeight: sh.sheetHeight,
          fps: sh.fps !== undefined ? sh.fps : fallbackFps
        };
        declaredKeys.push(k);
      }
    }

    var defaultKey = '';
    if (normTop) {
      for (var m = 0; m < declaredKeys.length; m++) {
        var dk = declaredKeys[m];
        var cleaned = '';
        try { cleaned = normalizeEntryPath(declared[dk].fileName).toLowerCase(); } catch (_) { cleaned = declared[dk].fileName.toLowerCase(); }
        if (cleaned && cleaned === normTop) {
          defaultKey = dk;
          break;
        }
      }
    }

    if (declaredKeys.length === 0) {
      defaultKey = 'base';
      declared.base = {
        key: 'base',
        fileName: topPath || 'spritesheet.webp',
        frameWidth: fallbackFrameW,
        frameHeight: fallbackFrameH,
        columns: sprite.columns,
        rows: sprite.rows,
        sheetWidth: sprite.sheetWidth,
        sheetHeight: sprite.sheetHeight,
        fps: fallbackFps
      };
      declaredKeys.push('base');
    } else if (topPath && !defaultKey) {
      // Align with backend store.go buildSheetPlan: preserve top-level spritesheetPath as implicit default sheet
      defaultKey = 'default';
      if (hasOwn(declared, defaultKey)) defaultKey = 'base';
      if (hasOwn(declared, defaultKey)) defaultKey = '_default';
      declared[defaultKey] = {
        key: defaultKey,
        fileName: topPath,
        frameWidth: fallbackFrameW,
        frameHeight: fallbackFrameH,
        columns: sprite.columns,
        rows: sprite.rows,
        sheetWidth: sprite.sheetWidth,
        sheetHeight: sprite.sheetHeight,
        fps: fallbackFps
      };
      declaredKeys.unshift(defaultKey);
    }

    var explicitDefault = (rawManifest && rawManifest.defaultSheet) || sprite.defaultSheet || '';
    if (!defaultKey && explicitDefault && hasOwn(declared, explicitDefault)) {
      defaultKey = explicitDefault;
    }
    if (!defaultKey) {
      var defAnimName = (rawManifest && rawManifest.defaultAnimation) || sprite.defaultAnimation || '';
      if (defAnimName && hasOwn(animations, defAnimName) && animations[defAnimName] && animations[defAnimName].sheet && hasOwn(declared, animations[defAnimName].sheet)) {
        defaultKey = animations[defAnimName].sheet;
      }
    }
    if (!defaultKey) {
      defaultKey = hasOwn(declared, 'base') ? 'base' : (declaredKeys[0] || 'base');
    }

    return {
      sprite: sprite,
      sheets: declared,
      hasDeclaredSheets: hasDeclaredSheets,
      defaultSheet: defaultKey,
      animations: animations
    };
  }

  function isPositiveFinite(v) {
    return typeof v === 'number' && isFinite(v) && v > 0;
  }

  function isValidBoxObj(box, requireXY) {
    if (!box || typeof box !== 'object') return false;
    if (!isPositiveFinite(box.w) || !isPositiveFinite(box.h)) return false;
    if (requireXY) {
      if (typeof box.x !== 'number' || !isFinite(box.x)) return false;
      if (typeof box.y !== 'number' || !isFinite(box.y)) return false;
    }
    return true;
  }

  function getRuntimeRef(runtimeOpt) {
    if (runtimeOpt && typeof runtimeOpt.getAnimationSpec === 'function') return runtimeOpt;
    if (root && root.PetKit && root.PetKit.Runtime) return root.PetKit.Runtime;
    return null;
  }

  /**
   * Validates a .codex-pet manifest + real image dimensions against v3 authoring rules.
   * Returns { ok, errors, warnings, info, animAudit, sheets }.
   */
  function validatePetBundle(manifest, sheetDimensionsMap, rawJsonBytes, runtimeOpt) {
    var errors = [];
    var warnings = [];
    var info = [];
    var animAudit = [];
    var sheetsReport = [];
    var dimMap = sheetDimensionsMap && typeof sheetDimensionsMap === 'object' ? sheetDimensionsMap : {};

    function addErr(code, message) { errors.push({ code: code, message: message }); }
    function addWarn(code, message) { warnings.push({ code: code, message: message }); }
    function addInfo(code, message) { info.push({ code: code, message: message }); }

    var jsonSize = typeof rawJsonBytes === 'number'
      ? rawJsonBytes
      : (rawJsonBytes && typeof rawJsonBytes.byteLength === 'number' ? rawJsonBytes.byteLength : 0);
    if (jsonSize > MAX_PET_JSON_BYTES) {
      addErr('PET_JSON_TOO_LARGE', 'pet.json exceeds 256 KiB (' + jsonSize + ' bytes)');
    }

    if (!manifest || typeof manifest !== 'object' || Array.isArray(manifest)) {
      addErr('INVALID_MANIFEST', 'pet.json must be a JSON object');
      return { ok: false, errors: errors, warnings: warnings, info: info, animAudit: animAudit, sheets: sheetsReport };
    }

    if (manifest.schemaVersion !== 3) {
      addWarn('SCHEMA_NOT_V3', 'Missing schemaVersion: 3 (current: ' + String(manifest.schemaVersion || 'none') + '); archetype defaults will fill missing sections.');
    }

    var meta = resolveSheetMeta(manifest);
    var sheetKeys = Object.keys(meta.sheets);
    if (sheetKeys.length > MAX_SHEETS) {
      addErr('TOO_MANY_SHEETS', 'Bundle declares ' + sheetKeys.length + ' sheets (max ' + MAX_SHEETS + ')');
    }

    var totalImageBytes = 0;
    var computedGridByKey = {};

    for (var i = 0; i < sheetKeys.length; i++) {
      var sk = sheetKeys[i];
      if (utf8Len(sk) > 64) {
        addErr('SHEET_KEY_TOO_LONG', 'Sheet key exceeds 64 UTF-8 bytes: ' + sk.slice(0, 32));
      }
      var sh = meta.sheets[sk];
      var fn = String(sh.fileName || '');
      if (!fn) {
        addErr('SHEET_FILE_MISSING', 'Sheet "' + sk + '" does not declare a file path');
        sheetsReport.push({ key: sk, fileName: '', frameWidth: sh.frameWidth, frameHeight: sh.frameHeight, sheetWidth: 0, sheetHeight: 0, columns: 0, rows: 0, missing: true });
        continue;
      }
      try {
        normalizeEntryPath(fn);
      } catch (ePath) {
        addErr('SHEET_BAD_PATH', 'Sheet "' + sk + '" has unsafe path "' + fn + '"');
      }
      var ext = getExt(fn);
      if (ext === '.svg') {
        addErr('SHEET_SVG_FORBIDDEN', 'Sheet "' + sk + '" references forbidden .svg format inside bundle: ' + fn);
      } else if (ext && !ALLOWED_IMAGE_EXTS[ext]) {
        addWarn('SHEET_UNKNOWN_EXT', 'Sheet "' + sk + '" uses non-standard image extension: ' + fn);
      }

      var dim = (hasOwn(dimMap, sk) ? dimMap[sk] : null) || (hasOwn(dimMap, fn) ? dimMap[fn] : null);
      var fw = sh.frameWidth;
      var fh = sh.frameHeight;
      var validFrame = (typeof fw === 'number' && Number.isInteger(fw) && fw >= 1 && fw <= MAX_FRAME_DIM) &&
                       (typeof fh === 'number' && Number.isInteger(fh) && fh >= 1 && fh <= MAX_FRAME_DIM);
      if (!validFrame) {
        addErr('INVALID_FRAME_DIM', 'Sheet "' + sk + '" frame dimensions (' + fw + 'x' + fh + ') must be integers in 1..' + MAX_FRAME_DIM);
      }
      if (sh.fps !== undefined && !(typeof sh.fps === 'number' && isFinite(sh.fps) && sh.fps > 0 && sh.fps <= MAX_FPS)) {
        addErr('SHEET_FPS_INVALID', 'Sheet "' + sk + '" fps must be in (0, ' + MAX_FPS + ']');
      }

      var sw = dim ? (dim.sheetWidth || dim.width || 0) : (sh.sheetWidth || 0);
      var shH = dim ? (dim.sheetHeight || dim.height || 0) : (sh.sheetHeight || 0);
      var fileBytes = dim && typeof dim.bytes === 'number' ? dim.bytes : 0;
      if (fileBytes > MAX_SINGLE_FILE_BYTES) {
        addErr('SHEET_TOO_LARGE', 'Sheet "' + sk + '" exceeds 64 MiB limit');
      }
      totalImageBytes += fileBytes;

      var missing = !dim || dim.missing || sw <= 0 || shH <= 0;
      if (missing) {
        addErr('SHEET_FILE_MISSING', 'Sheet "' + sk + '" file missing or failed to decode: ' + fn);
        sheetsReport.push({ key: sk, fileName: fn, frameWidth: fw, frameHeight: fh, sheetWidth: sw, sheetHeight: shH, columns: Number(sh.columns) || 0, rows: Number(sh.rows) || 0, missing: true });
        continue;
      }

      var cols = 0;
      var rows = 0;
      if (validFrame) {
        if (sw % fw !== 0 || shH % fh !== 0) {
          addErr('SHEET_GRID_MISMATCH', 'Sheet "' + sk + '" (' + sw + 'x' + shH + ') is not evenly divisible by frame ' + fw + 'x' + fh);
        } else {
          cols = sw / fw;
          rows = shH / fh;
          computedGridByKey[sk] = { columns: cols, rows: rows, sheetWidth: sw, sheetHeight: shH, frameWidth: fw, frameHeight: fh };
          if (typeof sh.columns === 'number' && sh.columns > 0 && sh.columns !== cols) {
            addWarn('SHEET_COLS_MISMATCH', 'Sheet "' + sk + '" declared columns ' + sh.columns + ' differs from image grid ' + cols);
          }
          if (typeof sh.rows === 'number' && sh.rows > 0 && sh.rows !== rows) {
            addWarn('SHEET_ROWS_MISMATCH', 'Sheet "' + sk + '" declared rows ' + sh.rows + ' differs from image grid ' + rows);
          }
        }
      }
      sheetsReport.push({ key: sk, fileName: fn, frameWidth: fw, frameHeight: fh, sheetWidth: sw, sheetHeight: shH, columns: cols, rows: rows, bytes: fileBytes, missing: false });
      addInfo('SHEET_SUMMARY', 'Sheet "' + sk + '": ' + fn + ' (' + sw + 'x' + shH + ', cell ' + fw + 'x' + fh + (cols && rows ? (', ' + cols + 'x' + rows) : '') + ')');
    }

    if (totalImageBytes > MAX_TOTAL_BYTES) {
      addErr('TOTAL_SHEETS_TOO_LARGE', 'Total spritesheet bytes exceed 128 MiB limit');
    }
    if (!hasOwn(meta.sheets, 'combat')) {
      addWarn('MISSING_COMBAT_SHEET', 'sheets.combat is not defined; wide combat animations reuse the base sheet.');
    }

    var animNames = Object.keys(meta.animations);
    if (animNames.length > MAX_ANIMATIONS) {
      addErr('TOO_MANY_ANIMATIONS', 'Manifest defines ' + animNames.length + ' animations (max ' + MAX_ANIMATIONS + ')');
    }

    for (var a = 0; a < animNames.length; a++) {
      var animName = animNames[a];
      var anim = meta.animations[animName];
      if (utf8Len(animName) > 64) {
        addErr('ANIM_NAME_TOO_LONG', 'Animation name exceeds 64 UTF-8 bytes: ' + animName.slice(0, 32));
      }
      if (!anim || typeof anim !== 'object') {
        addErr('ANIM_INVALID', 'Animation "' + animName + '" must be an object');
        continue;
      }
      var targetSheet = anim.sheet || meta.defaultSheet;
      if (!hasOwn(meta.sheets, targetSheet)) {
        addErr('ANIM_SHEET_UNDEFINED', 'Animation "' + animName + '" references undefined sheet "' + targetSheet + '"');
      }
      var frames = anim.frames;
      var col = anim.col !== undefined ? anim.col : 0;
      var row = anim.row !== undefined ? anim.row : 0;
      if (!(typeof frames === 'number' && Number.isInteger(frames) && frames >= 1 && frames <= 512)) {
        addErr('ANIM_FRAMES_INVALID', 'Animation "' + animName + '" frames must be integer 1..512');
      }
      if (!(typeof col === 'number' && Number.isInteger(col) && col >= 0 && col <= 512)) {
        addErr('ANIM_COL_INVALID', 'Animation "' + animName + '" col must be integer 0..512');
      }
      if (!(typeof row === 'number' && Number.isInteger(row) && row >= 0 && row <= 256)) {
        addErr('ANIM_ROW_INVALID', 'Animation "' + animName + '" row must be integer 0..256');
      }
      var grid = hasOwn(computedGridByKey, targetSheet) ? computedGridByKey[targetSheet] : null;
      if (grid && typeof row === 'number' && Number.isInteger(row) && row >= grid.rows) {
        addErr('ANIM_ROW_OOB', 'Animation "' + animName + '" row ' + row + ' >= sheet "' + targetSheet + '" rows (' + grid.rows + ')');
      }
      if (grid && typeof col === 'number' && typeof frames === 'number' && Number.isInteger(col) && Number.isInteger(frames) && (col + frames > grid.columns)) {
        addErr('ANIM_COL_OOB', 'Animation "' + animName + '" col(' + col + ')+frames(' + frames + ') > sheet "' + targetSheet + '" columns (' + grid.columns + ')');
      }
      if (anim.frameDurationsMs !== undefined) {
        if (!Array.isArray(anim.frameDurationsMs) || anim.frameDurationsMs.length !== frames) {
          addErr('ANIM_DURATIONS_INVALID', 'Animation "' + animName + '" frameDurationsMs length must equal frames (' + frames + ')');
        } else {
          for (var d = 0; d < anim.frameDurationsMs.length; d++) {
            var ms = anim.frameDurationsMs[d];
            if (!(typeof ms === 'number' && isFinite(ms) && ms > 0 && ms <= MAX_DURATION_MS)) {
              addErr('ANIM_DURATIONS_INVALID', 'Animation "' + animName + '" frameDurationsMs[' + d + '] must be in (0, ' + MAX_DURATION_MS + ']');
              break;
            }
          }
        }
      }
      if (anim.fps !== undefined && !(typeof anim.fps === 'number' && isFinite(anim.fps) && anim.fps > 0 && anim.fps <= MAX_FPS)) {
        addErr('ANIM_FPS_INVALID', 'Animation "' + animName + '" fps must be in (0, ' + MAX_FPS + ']');
      }
      if (anim.next !== undefined && anim.next !== '') {
        if (typeof anim.next !== 'string' || !Object.prototype.hasOwnProperty.call(meta.animations, anim.next)) {
          addErr('ANIM_NEXT_MISSING', 'Animation "' + animName + '" next target "' + String(anim.next) + '" does not exist');
        }
      }
    }

    var hasCombat = !!(manifest.combat && typeof manifest.combat === 'object');
    if (!hasCombat) {
      addWarn('MISSING_COMBAT_SECTION', 'Manifest omits "combat" section; archetype default boxes and AI style are active.');
    } else {
      if (manifest.combat.pushbox !== undefined && !isValidBoxObj(manifest.combat.pushbox, false)) {
        addErr('INVALID_PUSHBOX', 'combat.pushbox width/height must be > 0');
      }
      ['hurtboxStand', 'hurtboxCrouch', 'hurtboxAir'].forEach(function (bk) {
        if (manifest.combat[bk] !== undefined && !isValidBoxObj(manifest.combat[bk], true)) {
          addErr('INVALID_HURTBOX', 'combat.' + bk + ' width/height must be > 0 and x/y finite');
        }
      });
    }

    var hasSkills = Array.isArray(manifest.skills) && manifest.skills.length > 0;
    if (!hasSkills) {
      addWarn('MISSING_SKILLS_SECTION', 'Manifest omits "skills" array; archetype default movelist is active.');
    } else {
      for (var s = 0; s < manifest.skills.length; s++) {
        var skObj = manifest.skills[s];
        var label = (skObj && skObj.id) ? skObj.id : ('#' + s);
        if (!skObj || typeof skObj !== 'object' || !skObj.id || !String(skObj.id).trim()) {
          addErr('SKILL_MISSING_ID', 'Skill entry ' + label + ' is missing required "id"');
        }
        if (skObj && typeof skObj === 'object') {
          var fd = skObj.frameData;
          if (!fd || typeof fd !== 'object') {
            addErr('SKILL_INVALID_TIMING', 'Skill "' + label + '" is missing frameData');
          } else {
            var st = Number(fd.startup || 0);
            var ac = Number(fd.active || 0);
            var rc = Number(fd.recovery || 0);
            if (!isFinite(st) || !isFinite(ac) || !isFinite(rc) || st < 0 || ac < 0 || rc < 0 || (st + ac + rc) <= 0) {
              addErr('SKILL_INVALID_TIMING', 'Skill "' + label + '" startup + active + recovery must be > 0');
            }
          }
          if (skObj.hit && skObj.hit.hitbox !== undefined) {
            if (!isValidBoxObj(skObj.hit.hitbox, true)) {
              addErr('SKILL_INVALID_HITBOX', 'Skill "' + label + '" hit.hitbox width/height must be > 0');
            }
          }
        }
      }
    }

    // Animation Fallback Audit across all effective skills + recommended combat tracks
    var rt = getRuntimeRef(runtimeOpt);
    var effectiveProfile = null;
    if (rt && typeof rt.resolveCharacterProfile === 'function') {
      effectiveProfile = rt.resolveCharacterProfile(manifest, {});
    }
    var effectiveSkills = (effectiveProfile && Array.isArray(effectiveProfile.skills))
      ? effectiveProfile.skills
      : (hasSkills ? manifest.skills : []);

    var auditMap = {};
    var auditOrder = [];
    function registerAudit(name, source, skillId) {
      if (!name) return;
      if (!hasOwn(auditMap, name)) {
        auditMap[name] = { name: name, source: source, skillIds: [] };
        auditOrder.push(name);
      } else if (source === 'skill') {
        auditMap[name].source = 'skill';
      }
      if (skillId && auditMap[name].skillIds.indexOf(skillId) < 0) {
        auditMap[name].skillIds.push(skillId);
      }
    }
    for (var si = 0; si < effectiveSkills.length; si++) {
      var esk = effectiveSkills[si];
      if (esk && esk.animation) registerAudit(esk.animation, 'skill', esk.id || '');
    }
    for (var ri = 0; ri < RECOMMENDED_COMBAT_ANIMS.length; ri++) {
      registerAudit(RECOMMENDED_COMBAT_ANIMS[ri], 'recommended', '');
    }

    for (var ai = 0; ai < auditOrder.length; ai++) {
      var reqName = auditOrder[ai];
      var item = auditMap[reqName];
      var spec = null;
      var resolvedName = reqName;
      var isFallback = false;
      var resolvedSheet = '';
      if (rt && effectiveProfile && typeof rt.getAnimationSpec === 'function') {
        spec = rt.getAnimationSpec(effectiveProfile, reqName);
        resolvedName = spec.name;
        isFallback = !!spec.isFallback;
        resolvedSheet = spec.sheet || '';
      } else {
        isFallback = !hasOwn(meta.animations, reqName);
        resolvedName = isFallback ? (manifest.defaultAnimation || 'idle') : reqName;
        resolvedSheet = (hasOwn(meta.animations, resolvedName) && meta.animations[resolvedName] && meta.animations[resolvedName].sheet) || meta.defaultSheet;
      }
      animAudit.push({
        requestedAnimation: reqName,
        resolvedAnimation: resolvedName,
        isFallback: isFallback,
        sheet: resolvedSheet,
        source: item.source,
        skillIds: item.skillIds
      });
      if (isFallback) {
        var ctxTag = item.skillIds.length > 0 ? ('skill ' + item.skillIds.join(', ')) : 'recommended combat track';
        addWarn('ANIM_FALLBACK', 'Animation "' + reqName + '" (' + ctxTag + ') falls back to "' + resolvedName + '"');
      }
    }

    var archetype = (effectiveProfile && effectiveProfile.combat && effectiveProfile.combat.archetype) ||
      (manifest.combat && manifest.combat.archetype) || 'shoto';
    addInfo('BUNDLE_SUMMARY', 'Archetype: ' + archetype + ' | Skills: ' + effectiveSkills.length + ' | Animations: ' + animNames.length + ' | Sheets: ' + sheetKeys.length);

    return {
      ok: errors.length === 0,
      errors: errors,
      warnings: warnings,
      info: info,
      animAudit: animAudit,
      sheets: sheetsReport
    };
  }

  function defaultLoadImage(url) {
    return new Promise(function (resolve, reject) {
      if (typeof Image !== 'function') {
        reject(new Error('Image constructor unavailable'));
        return;
      }
      var img = new Image();
      img.onload = function () { resolve(img); };
      img.onerror = function () { reject(new Error('Failed to decode image: ' + url)); };
      img.src = url;
    });
  }

  function maybeKeyChroma(img, runtimeOpt) {
    var rt = getRuntimeRef(runtimeOpt);
    if (!rt || typeof rt.keyMagenta !== 'function') return img;
    if (typeof document === 'undefined' || !document.createElement) return img;
    var w = img.naturalWidth || img.width || 0;
    var h = img.naturalHeight || img.height || 0;
    if (w <= 0 || h <= 0) return img;
    try {
      var c = document.createElement('canvas');
      c.width = w;
      c.height = h;
      var ctx = c.getContext('2d', { willReadFrequently: true });
      if (!ctx || typeof ctx.getImageData !== 'function') return img;
      ctx.drawImage(img, 0, 0);
      var data = ctx.getImageData(0, 0, w, h);
      rt.keyMagenta(data.data);
      ctx.putImageData(data, 0, 0);
      return c;
    } catch (_) {
      return img;
    }
  }

  function revokeEntry(entry) {
    if (!entry) return;
    if (Array.isArray(entry.objectUrls)) {
      for (var i = 0; i < entry.objectUrls.length; i++) {
        var u = entry.objectUrls[i];
        if (u && typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
          try { URL.revokeObjectURL(u); } catch (_) {}
        }
      }
      entry.objectUrls.length = 0;
    }
    trackedEntries.delete(entry);
  }

  function revokeAll() {
    var all = Array.from(trackedEntries);
    for (var i = 0; i < all.length; i++) {
      revokeEntry(all[i]);
    }
    trackedEntries.clear();
  }

  async function buildTempEntryFromMap(entriesMap, opts) {
    opts = opts || {};
    var source = opts.source || 'temp-zip';
    var sourceName = String(opts.sourceName || 'bundle');
    var loadImgFn = typeof opts.loadImage === 'function' ? opts.loadImage : defaultLoadImage;
    var objectUrls = [];

    try {
      var petJsonBytes = entriesMap.get('pet.json');
      if (!petJsonBytes) {
        throw makeCodedError('MISSING_PET_JSON', 'Bundle does not contain pet.json at root or single top-level directory');
      }
      if (petJsonBytes.byteLength > MAX_PET_JSON_BYTES) {
        throw makeCodedError('PET_JSON_TOO_LARGE', 'pet.json exceeds 256 KiB limit (' + petJsonBytes.byteLength + ' bytes)');
      }

      var rawJsonText = decodeUtf8(petJsonBytes);
      if (rawJsonText.charCodeAt(0) === 0xfeff) {
        throw makeCodedError('INVALID_JSON', 'pet.json must not contain a UTF-8 BOM');
      }
      var rawManifest;
      try {
        rawManifest = JSON.parse(rawJsonText);
      } catch (eJson) {
        throw makeCodedError('INVALID_JSON', 'Failed to parse pet.json: ' + (eJson && eJson.message ? eJson.message : String(eJson)));
      }

      var meta = resolveSheetMeta(rawManifest);
      var sheetKeys = Object.keys(meta.sheets);
      var dimMap = {};
      var loadedSheets = {};
      var normalizedSheets = {};
      var urlByFile = {};
      var assetByFile = {};
      var primaryFileName = '';
      var primaryUrl = '';

      for (var i = 0; i < sheetKeys.length; i++) {
        var sk = sheetKeys[i];
        var sh = meta.sheets[sk];
        var rawFile = String(sh.fileName || '');
        var normFile = '';
        try { normFile = normalizeEntryPath(rawFile); } catch (_) { normFile = rawFile; }
        var bytes = entriesMap.get(normFile);
        if (!bytes) {
          dimMap[sk] = { fileName: normFile, sheetWidth: 0, sheetHeight: 0, bytes: 0, missing: true };
          continue;
        }
        var ext = getExt(normFile);
        if (ext === '.svg') {
          dimMap[sk] = { fileName: normFile, sheetWidth: 0, sheetHeight: 0, bytes: bytes.byteLength, missing: true };
          continue;
        }

        if (!assetByFile[normFile]) {
          var mime = guessMimeType(normFile);
          var blobUrl = '';
          if (typeof Blob === 'function' && typeof URL !== 'undefined' && typeof URL.createObjectURL === 'function') {
            blobUrl = URL.createObjectURL(new Blob([bytes], { type: mime }));
            objectUrls.push(blobUrl);
          }
          urlByFile[normFile] = blobUrl;
          try {
            var img = await loadImgFn(blobUrl || normFile);
            var w = img.naturalWidth || img.width || 0;
            var h = img.naturalHeight || img.height || 0;
            var keyed = opts.keyChroma === false ? img : maybeKeyChroma(img, opts.runtime);
            assetByFile[normFile] = { source: keyed, width: w, height: h, bytes: bytes.byteLength, url: blobUrl };
          } catch (_) {
            assetByFile[normFile] = { failed: true, width: 0, height: 0, bytes: bytes.byteLength, url: blobUrl };
          }
        }

        var loaded = assetByFile[normFile];
        if (!loaded || loaded.failed) {
          dimMap[sk] = { fileName: normFile, sheetWidth: 0, sheetHeight: 0, bytes: bytes.byteLength, missing: true };
          continue;
        }
        dimMap[sk] = { fileName: normFile, sheetWidth: loaded.width, sheetHeight: loaded.height, bytes: bytes.byteLength, missing: false };
        loadedSheets[sk] = { source: loaded.source, width: loaded.width, height: loaded.height };

        var fw = isPositiveFinite(sh.frameWidth) ? sh.frameWidth : loaded.width;
        var fh = isPositiveFinite(sh.frameHeight) ? sh.frameHeight : loaded.height;
        normalizedSheets[sk] = {
          fileName: normFile,
          mimeType: guessMimeType(normFile),
          frameWidth: fw,
          frameHeight: fh,
          columns: fw > 0 ? Math.floor(loaded.width / fw) : 1,
          rows: fh > 0 ? Math.floor(loaded.height / fh) : 1,
          sheetWidth: loaded.width,
          sheetHeight: loaded.height,
          fps: isPositiveFinite(sh.fps) ? sh.fps : 8,
          objectUrl: loaded.url
        };
        if (sk === meta.defaultSheet || !primaryFileName) {
          primaryFileName = normFile;
          primaryUrl = loaded.url;
        }
      }

      var primaryEntry = loadedSheets[meta.defaultSheet] || loadedSheets[Object.keys(loadedSheets)[0]] || null;
      if (primaryEntry) {
        for (var k = 0; k < sheetKeys.length; k++) {
          var keyName = sheetKeys[k];
          if (!loadedSheets[keyName]) loadedSheets[keyName] = primaryEntry;
        }
      }

      var validation = validatePetBundle(rawManifest, dimMap, petJsonBytes.byteLength, opts.runtime);
      var defSheetNorm = normalizedSheets[meta.defaultSheet] || normalizedSheets[Object.keys(normalizedSheets)[0]] || null;
      var normalizedManifest = Object.assign({}, rawManifest, {
        sprite: Object.assign({}, meta.sprite, {
          frameWidth: defSheetNorm ? defSheetNorm.frameWidth : ((meta.sprite.frame && meta.sprite.frame.width) || meta.sprite.frameWidth || 192),
          frameHeight: defSheetNorm ? defSheetNorm.frameHeight : ((meta.sprite.frame && meta.sprite.frame.height) || meta.sprite.frameHeight || 208),
          columns: defSheetNorm ? defSheetNorm.columns : (meta.sprite.columns || 8),
          rows: defSheetNorm ? defSheetNorm.rows : (meta.sprite.rows || 9),
          sheetWidth: defSheetNorm ? defSheetNorm.sheetWidth : (meta.sprite.sheetWidth || 0),
          sheetHeight: defSheetNorm ? defSheetNorm.sheetHeight : (meta.sprite.sheetHeight || 0),
          fps: defSheetNorm ? defSheetNorm.fps : (meta.sprite.fps || 8),
          defaultAnimation: rawManifest.defaultAnimation || meta.sprite.defaultAnimation || 'idle',
          defaultSheet: meta.defaultSheet,
          sheets: normalizedSheets,
          animations: meta.animations
        })
      });

      tempPackSeq += 1;
      var id = 'temp-' + tempPackSeq;
      var entry = {
        key: 'temp:' + id,
        id: id,
        petId: String(rawManifest.id || id),
        source: source,
        sourceName: sourceName,
        isTemp: true,
        isSingleImage: false,
        fileName: primaryFileName,
        url: primaryUrl,
        label: String(rawManifest.displayName || rawManifest.id || sourceName),
        archetype: (rawManifest.combat && rawManifest.combat.archetype) || 'shoto',
        model: '',
        manifest: normalizedManifest,
        rawManifest: rawManifest,
        rawJsonBytes: petJsonBytes.slice(),
        overrides: {},
        sheets: normalizedSheets,
        sheetDimensions: dimMap,
        asset: primaryEntry ? {
          isSingleImage: false,
          source: primaryEntry.source,
          width: primaryEntry.width,
          height: primaryEntry.height,
          primary: primaryEntry,
          sheets: loadedSheets
        } : null,
        objectUrls: objectUrls,
        validation: validation
      };
      trackedEntries.add(entry);
      return entry;
    } catch (err) {
      for (var u = 0; u < objectUrls.length; u++) {
        if (objectUrls[u] && typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
          try { URL.revokeObjectURL(objectUrls[u]); } catch (_) {}
        }
      }
      throw err;
    }
  }

  /**
   * Unpacks a .codex-pet / .zip File, Blob, ArrayBuffer, or Uint8Array purely in memory.
   */
  async function loadZipFile(fileOrBuffer, name, opts) {
    opts = opts || {};
    var displayName = name || (fileOrBuffer && fileOrBuffer.name) || 'bundle.codex-pet';
    var buf;
    if (fileOrBuffer && typeof fileOrBuffer.arrayBuffer === 'function') {
      buf = await fileOrBuffer.arrayBuffer();
    } else {
      buf = fileOrBuffer;
    }
    var parsed = await parseZipBuffer(buf);
    return buildTempEntryFromMap(parsed.entries, Object.assign({}, opts, {
      source: 'temp-zip',
      sourceName: displayName
    }));
  }

  /**
   * Loads an unpacked folder (FileList from webkitdirectory or dropped File[]) purely in memory.
   */
  async function loadFolderFiles(fileList, opts) {
    opts = opts || {};
    var files = Array.prototype.slice.call(fileList || []);
    if (files.length === 0) {
      throw makeCodedError('EMPTY_FOLDER', 'No files selected');
    }
    if (files.length > MAX_ZIP_ENTRIES) {
      throw makeCodedError('TOO_MANY_ENTRIES', 'Folder contains ' + files.length + ' files (max ' + MAX_ZIP_ENTRIES + ')');
    }
    var rawEntries = new Map();
    var totalBytes = 0;
    var rootLabel = '';

    for (var i = 0; i < files.length; i++) {
      var f = files[i];
      if (!f) continue;
      var rawRel = f.webkitRelativePath || f.relativePath || f.name || '';
      if (!rootLabel && rawRel.indexOf('/') > 0) {
        rootLabel = rawRel.slice(0, rawRel.indexOf('/'));
      }
      var normPath = normalizeEntryPath(rawRel);
      if (!normPath || normPath.charAt(normPath.length - 1) === '/') continue;
      var isPetJson = normPath === 'pet.json' || normPath.slice(-9) === '/pet.json';
      var perCap = isPetJson ? MAX_PET_JSON_BYTES : MAX_SINGLE_FILE_BYTES;
      if (typeof f.size === 'number' && f.size > perCap) {
        throw makeCodedError(isPetJson ? 'PET_JSON_TOO_LARGE' : 'FILE_TOO_LARGE', normPath + ' exceeds size limit');
      }
      if (typeof f.size === 'number' && totalBytes + f.size > MAX_TOTAL_BYTES) {
        throw makeCodedError('TOTAL_TOO_LARGE', 'Folder exceeds 128 MiB limit');
      }
      var ab = typeof f.arrayBuffer === 'function' ? await f.arrayBuffer() : f;
      var u8 = toUint8Array(ab);
      if (u8.byteLength > perCap) {
        throw makeCodedError(isPetJson ? 'PET_JSON_TOO_LARGE' : 'FILE_TOO_LARGE', normPath + ' exceeds size limit');
      }
      totalBytes += u8.byteLength;
      if (totalBytes > MAX_TOTAL_BYTES) {
        throw makeCodedError('TOTAL_TOO_LARGE', 'Folder exceeds 128 MiB limit');
      }
      if (!rawEntries.has(normPath)) {
        rawEntries.set(normPath, u8);
      }
    }

    var normalizedEntries = stripCommonTopDir(rawEntries);
    return buildTempEntryFromMap(normalizedEntries, Object.assign({}, opts, {
      source: 'temp-folder',
      sourceName: opts.sourceName || rootLabel || 'local-folder'
    }));
  }

  var DEFAULT_BUILTIN_ID = 'builtin-neko-ojousama';
  var DEFAULT_BUILTIN_FILE = 'spritesheet.webp';
  var DEFAULT_BUILTIN_URL = '/api/pet/assets/' + DEFAULT_BUILTIN_ID + '/' + DEFAULT_BUILTIN_FILE;

  function cloneJsonSafe(obj) {
    try { return JSON.parse(JSON.stringify(obj || {})); } catch (_) { return {}; }
  }

  function stripBaseArchetypeDefaults(targetManifest, baseArch, targetArch) {
    if (!targetManifest || typeof targetManifest !== 'object') return;
    if (targetArch && targetArch !== baseArch) {
      // 跨原型派生时剥离基座 stats / skills / combat.aiStyle，让 resolveCharacterProfile 干净采用目标原型默认表。
      delete targetManifest.stats;
      delete targetManifest.skills;
      if (targetManifest.combat && typeof targetManifest.combat === 'object') {
        delete targetManifest.combat.aiStyle;
      }
    }
  }

  function makePaletteVariantEntry(baseEntry, variantId, label, archetype, paletteFilter) {
    var baseArch = (baseEntry.manifest && baseEntry.manifest.combat && baseEntry.manifest.combat.archetype) || baseEntry.archetype || '';
    var manifest = cloneJsonSafe(baseEntry.manifest || {});
    manifest.id = baseEntry.petId || baseEntry.id || DEFAULT_BUILTIN_ID;
    manifest.displayName = label;
    manifest.persona = Object.assign({}, manifest.persona || {}, { defaultName: label });
    manifest.combat = Object.assign({}, manifest.combat || {}, { archetype: archetype });
    stripBaseArchetypeDefaults(manifest, baseArch, archetype);
    var rawManifest = cloneJsonSafe(baseEntry.rawManifest || baseEntry.manifest || {});
    rawManifest.id = manifest.id;
    rawManifest.displayName = label;
    rawManifest.persona = Object.assign({}, rawManifest.persona || {}, { defaultName: label });
    rawManifest.combat = Object.assign({}, rawManifest.combat || {}, { archetype: archetype });
    stripBaseArchetypeDefaults(rawManifest, baseArch, archetype);
    return {
      key: (baseEntry.key || DEFAULT_BUILTIN_ID) + ':' + variantId,
      id: (baseEntry.id || DEFAULT_BUILTIN_ID) + ':' + variantId,
      petId: baseEntry.petId || DEFAULT_BUILTIN_ID,
      source: 'builtin',
      isTemp: false,
      fileName: baseEntry.fileName || '',
      sheets: baseEntry.sheets || {},
      sheetDimensions: baseEntry.sheetDimensions || {},
      label: label,
      archetype: archetype,
      paletteFilter: paletteFilter,
      url: baseEntry.url || DEFAULT_BUILTIN_URL,
      isSingleImage: !!baseEntry.isSingleImage,
      model: '',
      manifest: manifest,
      rawManifest: rawManifest,
      overrides: { combatArchetype: archetype }
    };
  }

  function buildBuiltinFallbackEntries() {
    var base = {
      key: DEFAULT_BUILTIN_ID,
      id: DEFAULT_BUILTIN_ID,
      petId: DEFAULT_BUILTIN_ID,
      source: 'builtin',
      label: 'Neko Ojousama (Shoto)',
      archetype: 'shoto',
      paletteFilter: '',
      fileName: DEFAULT_BUILTIN_FILE,
      url: DEFAULT_BUILTIN_URL,
      isSingleImage: true,
      isTemp: false,
      model: '',
      sheets: {},
      sheetDimensions: {},
      manifest: { id: DEFAULT_BUILTIN_ID, displayName: 'Neko Ojousama', combat: { archetype: 'shoto' } },
      rawManifest: { id: DEFAULT_BUILTIN_ID, displayName: 'Neko Ojousama', combat: { archetype: 'shoto' } },
      overrides: {}
    };
    return [
      base,
      makePaletteVariantEntry(base, 'noir', 'Noir Ojousama (Rushdown)', 'rushdown', 'hue-rotate(195deg) saturate(0.85) brightness(0.92)'),
      makePaletteVariantEntry(base, 'crimson', 'Crimson Ojousama (Heavy)', 'heavy', 'hue-rotate(-32deg) saturate(1.35) brightness(0.90) contrast(1.06)')
    ];
  }

  /**
   * Aggregates temporary memory packs + host Custom bundles + Instances + Built-ins.
   */
  async function loadHostPetCatalog(deps) {
    deps = deps || {};
    var tempPacks = Array.isArray(deps.tempPacks) ? deps.tempPacks : [];
    var fetchJson = typeof deps.fetchJson === 'function'
      ? deps.fetchJson
      : function (url) {
          if (typeof fetch !== 'function') return Promise.resolve(null);
          return fetch(url, { credentials: 'same-origin' }).then(function (r) {
            return r.ok ? r.json() : null;
          }).catch(function () { return null; });
        };
    var assetUrl = typeof deps.assetUrl === 'function'
      ? deps.assetUrl
      : function (petId, fileName) {
          return '/api/pet/assets/' + encodeURIComponent(petId) + '/' + encodeURIComponent(fileName);
        };

    var snap = await Promise.resolve(fetchJson('/api/pet/state')).catch(function () { return null; });
    var customs = [];
    var instances = [];
    var builtins = [];

    if (snap && typeof snap === 'object') {
      var rawBuiltins = Array.isArray(snap.builtinPets) ? snap.builtinPets : [];
      var rawCustoms = (snap.config && Array.isArray(snap.config.customPets)) ? snap.config.customPets : [];
      var rawInstances = (snap.config && Array.isArray(snap.config.instances)) ? snap.config.instances : [];
      var manifestTasks = [];

      rawCustoms.forEach(function (cp) {
        if (!cp || !cp.id) return;
        var sheets = (cp.sprite && cp.sprite.sheets) || null;
        var hasSheetAnims = !!(cp.sprite && ((cp.sprite.animations && Object.keys(cp.sprite.animations).length > 0) || (sheets && Object.keys(sheets).length > 0)));
        var sheetDims = {};
        if (sheets && typeof sheets === 'object' && Object.keys(sheets).length > 0) {
          Object.keys(sheets).forEach(function (sk) {
            var sh = sheets[sk];
            if (sh) {
              sheetDims[sk] = {
                fileName: sh.fileName || '',
                sheetWidth: sh.sheetWidth || 0,
                sheetHeight: sh.sheetHeight || 0,
                missing: !(sh.sheetWidth > 0 && sh.sheetHeight > 0)
              };
            }
          });
        } else if (cp.sprite && cp.sprite.sheetWidth > 0) {
          sheetDims.base = {
            fileName: cp.fileName || '',
            sheetWidth: cp.sprite.sheetWidth,
            sheetHeight: cp.sprite.sheetHeight,
            missing: false
          };
        }

        var entry = {
          key: 'custom:' + cp.id,
          id: cp.id,
          petId: cp.id,
          source: 'custom',
          isTemp: false,
          fileName: cp.fileName || '',
          sheets: sheets || {},
          sheetDimensions: sheetDims,
          label: cp.label || cp.id,
          archetype: 'shoto',
          url: cp.fileName ? assetUrl(cp.id, cp.fileName) : '',
          isSingleImage: !hasSheetAnims,
          model: '',
          manifest: { id: cp.id, displayName: cp.label || cp.id, sprite: cp.sprite || null },
          rawManifest: { id: cp.id, displayName: cp.label || cp.id, sprite: cp.sprite || null },
          overrides: {}
        };
        customs.push(entry);
        manifestTasks.push(Promise.resolve(fetchJson('/api/pet/manifest/' + encodeURIComponent(cp.id))).then(function (ex) {
          if (ex && typeof ex === 'object') {
            entry.manifest = Object.assign({}, entry.manifest, ex);
            entry.rawManifest = Object.assign({}, entry.rawManifest, ex);
            if (ex.combat && ex.combat.archetype) entry.archetype = ex.combat.archetype;
          }
        }).catch(function () {}));
      });

      rawBuiltins.forEach(function (bp) {
        if (!bp || !bp.id) return;
        var bpSheets = (bp.sprite && bp.sprite.sheets) || null;
        var bpHasSheetAnims = !!(bp.sprite && ((bp.sprite.animations && Object.keys(bp.sprite.animations).length > 0) || (bpSheets && Object.keys(bpSheets).length > 0)));
        var bpSheetDims = {};
        if (bpSheets && typeof bpSheets === 'object' && Object.keys(bpSheets).length > 0) {
          Object.keys(bpSheets).forEach(function (sk) {
            var sh = bpSheets[sk];
            if (sh) {
              bpSheetDims[sk] = {
                fileName: sh.fileName || '',
                sheetWidth: sh.sheetWidth || 0,
                sheetHeight: sh.sheetHeight || 0,
                missing: !(sh.sheetWidth > 0 && sh.sheetHeight > 0)
              };
            }
          });
        } else if (bp.sprite && bp.sprite.sheetWidth > 0) {
          bpSheetDims.base = {
            fileName: bp.fileName || '',
            sheetWidth: bp.sprite.sheetWidth,
            sheetHeight: bp.sprite.sheetHeight,
            missing: false
          };
        }
        var defArch = 'shoto';
        var entry = {
          key: bp.id,
          id: bp.id,
          petId: bp.id,
          source: 'builtin',
          isTemp: false,
          fileName: bp.fileName || '',
          sheets: bpSheets || {},
          sheetDimensions: bpSheetDims,
          label: bp.label || bp.id,
          archetype: defArch,
          paletteFilter: '',
          url: bp.url || (bp.fileName ? assetUrl(bp.id, bp.fileName) : DEFAULT_BUILTIN_URL),
          isSingleImage: !bpHasSheetAnims,
          model: '',
          manifest: { id: bp.id, displayName: bp.label || bp.id, sprite: bp.sprite || null, combat: { archetype: defArch } },
          rawManifest: { id: bp.id, displayName: bp.label || bp.id, sprite: bp.sprite || null, combat: { archetype: defArch } },
          overrides: {}
        };
        builtins.push(entry);
        manifestTasks.push(Promise.resolve(fetchJson('/api/pet/manifest/' + encodeURIComponent(bp.id))).then(function (ex) {
          if (ex && typeof ex === 'object') {
            entry.manifest = Object.assign({}, entry.manifest, ex);
            entry.rawManifest = Object.assign({}, entry.rawManifest, ex);
            if (ex.combat && ex.combat.archetype) entry.archetype = ex.combat.archetype;
          }
        }).catch(function () {}));
      });

      await Promise.all(manifestTasks);

      var allBase = customs.concat(builtins);
      rawInstances.forEach(function (inst) {
        if (!inst || !inst.id) return;
        var base = null;
        for (var i = 0; i < allBase.length; i++) {
          if (allBase[i].petId === inst.petId) {
            base = allBase[i];
            break;
          }
        }
        if (!base) return;
        instances.push({
          key: 'inst:' + inst.id,
          id: inst.id,
          petId: inst.petId,
          source: 'instance',
          isTemp: false,
          fileName: base.fileName || '',
          sheets: base.sheets || {},
          sheetDimensions: base.sheetDimensions || {},
          label: inst.name || base.label,
          archetype: inst.combatArchetype || base.archetype,
          url: base.url,
          isSingleImage: base.isSingleImage,
          model: inst.model || '',
          manifest: base.manifest,
          rawManifest: base.rawManifest,
          overrides: {
            id: inst.id,
            name: inst.name || '',
            personaPrompt: inst.personaPrompt || '',
            traits: inst.traits || null,
            combatArchetype: inst.combatArchetype || ''
          }
        });
      });
    }

    if (builtins.length === 0) {
      builtins = buildBuiltinFallbackEntries();
    } else {
      var primaryBuiltin = builtins[0];
      var combined = customs.concat(instances, builtins);
      if (!combined.some(function (x) { return x.archetype === 'rushdown'; })) {
        builtins.push(makePaletteVariantEntry(primaryBuiltin, 'noir', 'Noir Ojousama (Rushdown)', 'rushdown', 'hue-rotate(195deg) saturate(0.85) brightness(0.92)'));
      }
      if (!customs.concat(instances, builtins).some(function (x) { return x.archetype === 'heavy'; })) {
        builtins.push(makePaletteVariantEntry(primaryBuiltin, 'crimson', 'Crimson Ojousama (Heavy)', 'heavy', 'hue-rotate(-32deg) saturate(1.35) brightness(0.90) contrast(1.06)'));
      }
    }

    return {
      temp: tempPacks.slice(),
      custom: customs,
      instances: instances,
      builtins: builtins,
      all: tempPacks.concat(customs, instances, builtins)
    };
  }

  return {
    MAX_ZIP_ENTRIES: MAX_ZIP_ENTRIES,
    MAX_SINGLE_FILE_BYTES: MAX_SINGLE_FILE_BYTES,
    MAX_TOTAL_BYTES: MAX_TOTAL_BYTES,
    MAX_PET_JSON_BYTES: MAX_PET_JSON_BYTES,
    RECOMMENDED_COMBAT_ANIMS: RECOMMENDED_COMBAT_ANIMS,
    normalizeEntryPath: normalizeEntryPath,
    stripCommonTopDir: stripCommonTopDir,
    parseZipBuffer: parseZipBuffer,
    loadZipFile: loadZipFile,
    loadFolderFiles: loadFolderFiles,
    validatePetBundle: validatePetBundle,
    loadHostPetCatalog: loadHostPetCatalog,
    revokeEntry: revokeEntry,
    revokeAll: revokeAll
  };
});
