// web/fighter-lab-pack.test.js — Pure Node unit tests for Fighter Lab memory ZIP/folder
// unpacker, security guards, and v3 bundle validator.
// Run: node web/fighter-lab-pack.test.js
'use strict';

const assert = require('assert');
const zlib = require('zlib');
const path = require('path');

const pack = require(path.join(__dirname, 'static', 'demo-fighter-lab-pack.js'));
const PetKit = require(path.join(__dirname, 'static', 'pet-kit', 'index.js'));

// Minimal CRC-32 for building authentic ZIP archives
const crcTable = new Uint32Array(256);
for (let i = 0; i < 256; i++) {
  let c = i;
  for (let k = 0; k < 8; k++) {
    c = (c & 1) ? (0xedb88320 ^ (c >>> 1)) : (c >>> 1);
  }
  crcTable[i] = c >>> 0;
}
function crc32(buf) {
  let c = 0xffffffff;
  for (let i = 0; i < buf.length; i++) {
    c = crcTable[(c ^ buf[i]) & 0xff] ^ (c >>> 8);
  }
  return (c ^ 0xffffffff) >>> 0;
}

/**
 * Builds a real binary ZIP archive.
 * items: [{ name, data (Buffer|Uint8Array|string), method (0|8), fakeUncompSize? }]
 */
function buildZip(items) {
  const localParts = [];
  const cdParts = [];
  let offset = 0;

  for (const item of items) {
    const nameBuf = Buffer.from(item.name, 'utf8');
    const raw = Buffer.isBuffer(item.data) ? item.data : Buffer.from(item.data);
    const method = item.method === 8 ? 8 : 0;
    const comp = method === 8 ? zlib.deflateRawSync(raw) : raw;
    const crc = crc32(raw);
    const uncompSize = item.fakeUncompSize !== undefined ? item.fakeUncompSize : raw.length;

    const lfh = Buffer.alloc(30);
    lfh.writeUInt32LE(0x04034b50, 0);
    lfh.writeUInt16LE(20, 4);
    lfh.writeUInt16LE(0, 6);
    lfh.writeUInt16LE(method, 8);
    lfh.writeUInt16LE(0, 10);
    lfh.writeUInt16LE(0, 12);
    lfh.writeUInt32LE(crc, 14);
    lfh.writeUInt32LE(comp.length, 18);
    lfh.writeUInt32LE(uncompSize, 22);
    lfh.writeUInt16LE(nameBuf.length, 26);
    lfh.writeUInt16LE(0, 28);
    localParts.push(lfh, nameBuf, comp);

    const cdh = Buffer.alloc(46);
    cdh.writeUInt32LE(0x02014b50, 0);
    cdh.writeUInt16LE(20, 4);
    cdh.writeUInt16LE(20, 6);
    cdh.writeUInt16LE(0, 8);
    cdh.writeUInt16LE(method, 10);
    cdh.writeUInt16LE(0, 12);
    cdh.writeUInt16LE(0, 14);
    cdh.writeUInt32LE(crc, 16);
    cdh.writeUInt32LE(comp.length, 20);
    cdh.writeUInt32LE(uncompSize, 24);
    cdh.writeUInt16LE(nameBuf.length, 28);
    cdh.writeUInt16LE(0, 30);
    cdh.writeUInt16LE(0, 32);
    cdh.writeUInt16LE(0, 34);
    cdh.writeUInt16LE(0, 36);
    cdh.writeUInt32LE(0, 38);
    cdh.writeUInt32LE(offset, 42);
    cdParts.push(cdh, nameBuf);

    offset += lfh.length + nameBuf.length + comp.length;
  }

  const cdBuf = Buffer.concat(cdParts);
  const eocd = Buffer.alloc(22);
  eocd.writeUInt32LE(0x06054b50, 0);
  eocd.writeUInt16LE(0, 4);
  eocd.writeUInt16LE(0, 6);
  eocd.writeUInt16LE(items.length, 8);
  eocd.writeUInt16LE(items.length, 10);
  eocd.writeUInt32LE(cdBuf.length, 12);
  eocd.writeUInt32LE(offset, 16);
  eocd.writeUInt16LE(0, 20);

  return Buffer.concat([...localParts, cdBuf, eocd]);
}

function makeCompliantV3Manifest() {
  const anims = {
    idle: { sheet: 'base', row: 0, col: 0, frames: 4, loop: true },
    'fight-idle': { sheet: 'combat', row: 0, col: 0, frames: 4, loop: true },
    crouch: { sheet: 'combat', row: 0, col: 0, frames: 2, loop: true },
    'walk-forward': { sheet: 'combat', row: 0, col: 0, frames: 4, loop: true },
    'walk-back': { sheet: 'combat', row: 0, col: 0, frames: 4, loop: true },
    dash: { sheet: 'combat', row: 0, col: 0, frames: 2, loop: false, next: 'fight-idle' },
    backdash: { sheet: 'combat', row: 0, col: 0, frames: 2, loop: false, next: 'fight-idle' },
    'jump-rise': { sheet: 'combat', row: 0, col: 0, frames: 2, loop: true },
    'jump-fall': { sheet: 'combat', row: 0, col: 0, frames: 2, loop: true },
    'block-high': { sheet: 'combat', row: 0, col: 0, frames: 2, loop: true },
    'block-low': { sheet: 'combat', row: 0, col: 0, frames: 2, loop: true },
    'hit-light': { sheet: 'combat', row: 0, col: 0, frames: 2, loop: false, next: 'fight-idle' },
    'hit-heavy': { sheet: 'combat', row: 0, col: 0, frames: 2, loop: false, next: 'fight-idle' },
    knockdown: { sheet: 'combat', row: 0, col: 0, frames: 2, loop: false },
    wakeup: { sheet: 'combat', row: 0, col: 0, frames: 2, loop: false, next: 'fight-idle' },
    ko: { sheet: 'combat', row: 0, col: 0, frames: 2, loop: false },
    victory: { sheet: 'combat', row: 0, col: 0, frames: 2, loop: true },
    'atk-lp': { sheet: 'combat', row: 1, col: 0, frames: 3, frameDurationsMs: [60, 80, 100], loop: false, next: 'fight-idle' }
  };
  return {
    schemaVersion: 3,
    id: 'test-fighter',
    displayName: 'Test Fighter',
    defaultSheet: 'base',
    defaultAnimation: 'idle',
    sheets: {
      base: { path: 'spritesheet.webp', frame: { width: 192, height: 208 }, fps: 8 },
      combat: { path: 'sheets/combat.webp', frame: { width: 256, height: 256 }, fps: 12 }
    },
    animations: anims,
    combat: {
      archetype: 'shoto',
      pushbox: { w: 56, h: 120 },
      hurtboxStand: { x: -34, y: -144, w: 68, h: 144 },
      hurtboxCrouch: { x: -36, y: -96, w: 72, h: 96 },
      hurtboxAir: { x: -34, y: -130, w: 68, h: 108 }
    },
    skills: [
      {
        id: 'tf-lp',
        name: 'Light Jab',
        category: 'normal',
        input: { motion: '', buttons: ['LP'], priority: 10 },
        animation: 'atk-lp',
        frameData: { startup: 4, active: 3, recovery: 8 },
        hit: { level: 'mid', damage: 40, chipDamage: 0, hitstun: 13, blockstun: 10, hitstop: 5, hitbox: { x: 26, y: -116, w: 72, h: 34 } }
      }
    ]
  };
}

let passed = 0;
async function test(name, fn) {
  await fn();
  passed += 1;
  console.log('  PASS:', name);
}

(async () => {
  console.log('Running fighter-lab-pack tests...');

  const imgBytes = Buffer.from([0x52, 0x49, 0x46, 0x46, 0x01, 0x02, 0x03, 0x04, 0xaa, 0xbb]);
  const manifestObj = makeCompliantV3Manifest();
  const manifestBuf = Buffer.from(JSON.stringify(manifestObj), 'utf8');

  await test('1a. Stored (method 0) ZIP extracts pet.json and binary image bytes', async () => {
    const zip = buildZip([
      { name: 'pet.json', data: manifestBuf, method: 0 },
      { name: 'spritesheet.webp', data: imgBytes, method: 0 }
    ]);
    const parsed = await pack.parseZipBuffer(zip);
    assert.ok(parsed.entries.has('pet.json'));
    assert.ok(parsed.entries.has('spritesheet.webp'));
    assert.deepStrictEqual(JSON.parse(Buffer.from(parsed.entries.get('pet.json')).toString('utf8')), manifestObj);
    assert.deepStrictEqual(Buffer.from(parsed.entries.get('spritesheet.webp')), imgBytes);
  });

  await test('1b. Deflate (method 8) ZIP extracts pet.json and binary image bytes', async () => {
    const zip = buildZip([
      { name: 'pet.json', data: manifestBuf, method: 8 },
      { name: 'sheets/combat.webp', data: imgBytes, method: 8 }
    ]);
    const parsed = await pack.parseZipBuffer(zip);
    assert.ok(parsed.entries.has('pet.json'));
    assert.ok(parsed.entries.has('sheets/combat.webp'));
    assert.deepStrictEqual(Buffer.from(parsed.entries.get('sheets/combat.webp')), imgBytes);
  });

  await test('2. Single top-level wrapper dir is auto-stripped and normalized', async () => {
    const zip = buildZip([
      { name: 'my-pet/pet.json', data: manifestBuf, method: 8 },
      { name: 'my-pet/sheets/combat.webp', data: imgBytes, method: 8 }
    ]);
    const parsed = await pack.parseZipBuffer(zip);
    assert.ok(parsed.entries.has('pet.json'), 'pet.json should be normalized to root');
    assert.ok(parsed.entries.has('sheets/combat.webp'), 'sheets/combat.webp should be normalized');
  });

  await test('3. Rejects path traversal entries (../, /abs, a\\..\\b, NUL)', async () => {
    const badNames = ['../evil.json', '/abs/path.json', 'a\\..\\b.json', 'dir/ok\0bad.json'];
    for (const bad of badNames) {
      const zip = buildZip([{ name: bad, data: '{}', method: 0 }]);
      let failed = false;
      try {
        await pack.parseZipBuffer(zip);
      } catch (err) {
        failed = true;
        assert.strictEqual(err.code, 'BAD_PATH', 'Expected BAD_PATH for ' + bad);
      }
      assert.ok(failed, 'Should reject unsafe entry path: ' + bad);
    }
  });

  await test('4a. Rejects pet.json exceeding 256 KiB (including forged Deflate header)', async () => {
    const big = Buffer.alloc(pack.MAX_PET_JSON_BYTES + 128, 0x20);
    const zipHonest = buildZip([{ name: 'pet.json', data: big, method: 8 }]);
    await assert.rejects(() => pack.parseZipBuffer(zipHonest), (err) => err && err.code === 'PET_JSON_TOO_LARGE');

    const zipForged = buildZip([{ name: 'pet.json', data: big, method: 8, fakeUncompSize: 64 }]);
    await assert.rejects(() => pack.parseZipBuffer(zipForged), (err) => err && (err.code === 'FILE_TOO_LARGE' || err.code === 'PET_JSON_TOO_LARGE'));
  });

  await test('4b. Rejects ZIP exceeding MAX_ZIP_ENTRIES (256)', async () => {
    const items = [];
    for (let i = 0; i < pack.MAX_ZIP_ENTRIES + 1; i++) {
      items.push({ name: 'f' + i + '.bin', data: 'x', method: 0 });
    }
    const zip = buildZip(items);
    await assert.rejects(() => pack.parseZipBuffer(zip), (err) => err && err.code === 'TOO_MANY_ENTRIES');
  });

  await test('5a. validatePetBundle passes compliant v3 bundle with zero errors', () => {
    const res = pack.validatePetBundle(manifestObj, {
      base: { sheetWidth: 192 * 8, sheetHeight: 208 * 9, bytes: 1024 },
      combat: { sheetWidth: 256 * 4, sheetHeight: 256 * 2, bytes: 2048 }
    }, manifestBuf.length, PetKit.Runtime);
    assert.strictEqual(res.ok, true, JSON.stringify(res.errors));
    assert.strictEqual(res.errors.length, 0);
  });

  await test('5b. validatePetBundle flags non-divisible sheet dimensions', () => {
    const res = pack.validatePetBundle(manifestObj, {
      base: { sheetWidth: 192 * 8 + 10, sheetHeight: 208 * 9, bytes: 1024 },
      combat: { sheetWidth: 256 * 4, sheetHeight: 256 * 2, bytes: 2048 }
    }, manifestBuf.length, PetKit.Runtime);
    assert.strictEqual(res.ok, false);
    assert.ok(res.errors.some((e) => e.code === 'SHEET_GRID_MISMATCH'));
  });

  await test('5c. validatePetBundle flags col + frames > columns out of bounds', () => {
    const bad = JSON.parse(JSON.stringify(manifestObj));
    bad.animations['atk-lp'].col = 2;
    bad.animations['atk-lp'].frames = 3; // 2+3=5 > 4
    const res = pack.validatePetBundle(bad, {
      base: { sheetWidth: 192 * 8, sheetHeight: 208 * 9, bytes: 1024 },
      combat: { sheetWidth: 256 * 4, sheetHeight: 256 * 2, bytes: 2048 }
    }, 512, PetKit.Runtime);
    assert.strictEqual(res.ok, false);
    assert.ok(res.errors.some((e) => e.code === 'ANIM_COL_OOB'));
  });

  await test('5d. validatePetBundle warns on missing skill animation with fallback target', () => {
    const bad = JSON.parse(JSON.stringify(manifestObj));
    bad.skills[0].animation = 'sp-projectile';
    const res = pack.validatePetBundle(bad, {
      base: { sheetWidth: 192 * 8, sheetHeight: 208 * 9, bytes: 1024 },
      combat: { sheetWidth: 256 * 4, sheetHeight: 256 * 2, bytes: 2048 }
    }, 512, PetKit.Runtime);
    const fb = res.animAudit.find((a) => a.requestedAnimation === 'sp-projectile');
    assert.ok(fb && fb.isFallback && fb.resolvedAnimation, 'Expected fallback audit entry');
    assert.ok(res.warnings.some((w) => w.code === 'ANIM_FALLBACK' && w.message.includes('sp-projectile') && w.message.includes(fb.resolvedAnimation)));
  });

  await test('5e. validatePetBundle errors on startup + active + recovery <= 0 & invalid boxes', () => {
    const bad = JSON.parse(JSON.stringify(manifestObj));
    bad.skills[0].frameData = { startup: 0, active: 0, recovery: 0 };
    bad.skills[0].hit.hitbox = { x: 10, y: -80, w: 0, h: -10 };
    bad.combat.pushbox = { w: 0, h: 120 };
    bad.animations['atk-lp'].frameDurationsMs = [60]; // mismatch vs frames=3
    bad.animations['atk-lp'].next = 'non-existent-anim';
    const res = pack.validatePetBundle(bad, {
      base: { sheetWidth: 192 * 8, sheetHeight: 208 * 9, bytes: 1024 },
      combat: { sheetWidth: 256 * 4, sheetHeight: 256 * 2, bytes: 2048 }
    }, 512, PetKit.Runtime);
    assert.strictEqual(res.ok, false);
    const codes = new Set(res.errors.map((e) => e.code));
    assert.ok(codes.has('SKILL_INVALID_TIMING'));
    assert.ok(codes.has('SKILL_INVALID_HITBOX'));
    assert.ok(codes.has('INVALID_PUSHBOX'));
    assert.ok(codes.has('ANIM_DURATIONS_INVALID'));
    assert.ok(codes.has('ANIM_NEXT_MISSING'));
  });

  await test('6. loadFolderFiles normalizes wrapper dir and revokeAll frees Blob URLs', async () => {
    const revoked = [];
    let urlSeq = 0;
    const origCreate = URL.createObjectURL;
    const origRevoke = URL.revokeObjectURL;
    URL.createObjectURL = () => 'blob:test-' + (++urlSeq);
    URL.revokeObjectURL = (u) => { revoked.push(u); };
    try {
      const files = [
        { name: 'pet.json', webkitRelativePath: 'fox/pet.json', size: manifestBuf.length, arrayBuffer: async () => manifestBuf },
        { name: 'spritesheet.webp', webkitRelativePath: 'fox/spritesheet.webp', size: imgBytes.length, arrayBuffer: async () => imgBytes },
        { name: 'combat.webp', webkitRelativePath: 'fox/sheets/combat.webp', size: imgBytes.length, arrayBuffer: async () => imgBytes }
      ];
      const entry = await pack.loadFolderFiles(files, {
        runtime: PetKit.Runtime,
        keyChroma: false,
        loadImage: async (u) => (u.endsWith('1') ? { width: 192 * 8, height: 208 * 9 } : { width: 256 * 4, height: 256 * 2 })
      });
      assert.strictEqual(entry.source, 'temp-folder');
      assert.strictEqual(entry.validation.ok, true);
      assert.strictEqual(entry.objectUrls.length, 2);
      pack.revokeAll();
      assert.strictEqual(revoked.length, 2);
    } finally {
      URL.createObjectURL = origCreate;
      URL.revokeObjectURL = origRevoke;
    }
  });

  await test('7. loadHostPetCatalog groups temp, custom (with sheets), instances, and builtins', async () => {
    const mockTemp = { key: 'temp:1', label: 'Temp Fox', archetype: 'shoto', isTemp: true };
    const cat = await pack.loadHostPetCatalog({
      tempPacks: [mockTemp],
      fetchJson: async (url) => {
        if (url === '/api/pet/state') {
          return {
            builtinPets: [{
              id: 'builtin-neko-ojousama',
              label: 'Neko Ojousama',
              url: '/api/pet/assets/builtin-neko-ojousama/spritesheet.webp',
              mimeType: 'image/webp',
              kind: 'bundle',
              fileName: 'spritesheet.webp',
              sprite: {
                frameWidth: 192, frameHeight: 208, sheetWidth: 1536, sheetHeight: 1872,
                sheets: { base: { fileName: 'spritesheet.webp', frameWidth: 192, frameHeight: 208, sheetWidth: 1536, sheetHeight: 1872 } }
              }
            }],
            config: {
              customPets: [{
                id: 'c1',
                label: 'Blaze',
                fileName: 'spritesheet.webp',
                sprite: {
                  frameWidth: 192, frameHeight: 208, sheetWidth: 1536, sheetHeight: 1872,
                  sheets: { combat: { fileName: 'combat.webp', frameWidth: 256, frameHeight: 256, sheetWidth: 1024, sheetHeight: 512 } }
                }
              }],
              instances: [{ id: 'i1', petId: 'c1', name: 'Blaze Alpha', combatArchetype: 'rushdown' }]
            }
          };
        }
        if (url === '/api/pet/manifest/c1') {
          return { schemaVersion: 3, combat: { archetype: 'shoto' } };
        }
        if (url === '/api/pet/manifest/builtin-neko-ojousama') {
          return { schemaVersion: 3, combat: { archetype: 'shoto' } };
        }
        return null;
      }
    });
    assert.strictEqual(cat.temp.length, 1);
    assert.strictEqual(cat.custom.length, 1);
    assert.ok(cat.custom[0].sheets.combat && cat.custom[0].sheets.combat.fileName === 'combat.webp');
    assert.strictEqual(cat.instances.length, 1);
    assert.strictEqual(cat.instances[0].archetype, 'rushdown');
    assert.ok(cat.builtins.some((b) => b.archetype === 'heavy' && b.paletteFilter), 'Should include heavy palette variant fallback');
    assert.strictEqual(cat.all[0].key, 'temp:1', 'Temp packs must appear first');
  });

  await test('8. P1-1: top-level spritesheetPath + sheets.combat preserves implicit default sheet', () => {
    const hybrid = {
      schemaVersion: 3,
      id: 'hybrid-pet',
      displayName: 'Hybrid Pet',
      spritesheetPath: 'spritesheet.webp',
      frame: { width: 192, height: 208 },
      fps: 8,
      sheets: {
        combat: { path: 'sheets/combat.webp', frame: { width: 256, height: 256 }, fps: 12 }
      },
      animations: {
        idle: { row: 0, col: 0, frames: 6, loop: true },
        'atk-lp': { sheet: 'combat', row: 0, col: 0, frames: 4, loop: false }
      },
      combat: { archetype: 'shoto', pushbox: { w: 56, h: 120 } },
      skills: [{ id: 'h-lp', name: 'Jab', category: 'normal', animation: 'atk-lp', frameData: { startup: 4, active: 3, recovery: 8 } }]
    };
    const res = pack.validatePetBundle(hybrid, {
      'spritesheet.webp': { sheetWidth: 192 * 8, sheetHeight: 208 * 9, bytes: 1024 },
      'sheets/combat.webp': { sheetWidth: 256 * 4, sheetHeight: 256 * 2, bytes: 2048 }
    }, 512, PetKit.Runtime);
    assert.strictEqual(res.ok, true, JSON.stringify(res.errors));
    assert.ok(res.sheets.some((s) => s.fileName === 'spritesheet.webp' && s.columns === 8 && s.rows === 9));
    assert.ok(res.sheets.some((s) => s.key === 'combat' && s.columns === 4 && s.rows === 2));
  });

  await test('9. P1-2: loadHostPetCatalog populates base dims when cp.sprite.sheets is empty {}', async () => {
    const cat = await pack.loadHostPetCatalog({
      fetchJson: async (url) => {
        if (url === '/api/pet/state') {
          return {
            builtinPets: [],
            config: {
              customPets: [{
                id: 'c-empty-sheets',
                label: 'Single Sheet Pet',
                fileName: 'spritesheet.webp',
                sprite: { frameWidth: 192, frameHeight: 208, sheetWidth: 1536, sheetHeight: 1872, sheets: {}, animations: { idle: { row: 0, col: 0, frames: 6 } } }
              }],
              instances: []
            }
          };
        }
        return null;
      }
    });
    assert.strictEqual(cat.custom.length, 1);
    assert.ok(cat.custom[0].sheetDimensions.base && cat.custom[0].sheetDimensions.base.sheetWidth === 1536 && !cat.custom[0].sheetDimensions.base.missing);
  });

  await test('10. P2-2: rejects ./C:/ drive prefix, ignores __MACOSX/.DS_Store, and survives prototype anim key', async () => {
    assert.throws(() => pack.normalizeEntryPath('./C:/evil.png'), (err) => err && err.code === 'BAD_PATH');
    const zipMac = buildZip([
      { name: 'my-pet/pet.json', data: manifestBuf, method: 0 },
      { name: 'my-pet/.DS_Store', data: 'junk', method: 0 },
      { name: '__MACOSX/my-pet/._pet.json', data: 'junk', method: 0 },
      { name: 'my-pet/spritesheet.webp', data: imgBytes, method: 0 }
    ]);
    const parsed = await pack.parseZipBuffer(zipMac);
    assert.ok(parsed.entries.has('pet.json'));
    assert.ok(parsed.entries.has('spritesheet.webp'));
    assert.ok(!parsed.fileList.some((p) => p.includes('__MACOSX') || p.includes('.DS_Store')));

    const proto = JSON.parse(JSON.stringify(manifestObj));
    proto.skills[0].animation = 'toString';
    const res = pack.validatePetBundle(proto, {
      base: { sheetWidth: 192 * 8, sheetHeight: 208 * 9, bytes: 1024 },
      combat: { sheetWidth: 256 * 4, sheetHeight: 256 * 2, bytes: 2048 }
    }, 512, PetKit.Runtime);
    const tsAudit = res.animAudit.find((a) => a.requestedAnimation === 'toString');
    assert.ok(tsAudit && tsAudit.isFallback, 'prototype key toString must be audited as fallback');
  });

  await test('11. P2-3: rejects forged headers claiming >64 MiB single file or >128 MiB archive total', async () => {
    const zipBigFile = buildZip([{ name: 'huge.webp', data: 'x', method: 0, fakeUncompSize: pack.MAX_SINGLE_FILE_BYTES + 1 }]);
    await assert.rejects(() => pack.parseZipBuffer(zipBigFile), (err) => err && err.code === 'FILE_TOO_LARGE');

    const zipBigTotal = buildZip([
      { name: 'a.webp', data: 'x', method: 0, fakeUncompSize: pack.MAX_SINGLE_FILE_BYTES },
      { name: 'b.webp', data: 'x', method: 0, fakeUncompSize: pack.MAX_SINGLE_FILE_BYTES },
      { name: 'c.webp', data: 'x', method: 0, fakeUncompSize: 16 }
    ]);
    await assert.rejects(() => pack.parseZipBuffer(zipBigTotal), (err) => err && err.code === 'TOTAL_TOO_LARGE');
  });

  await test('12. P0-5a: palette variants strip base shoto stats/skills/aiStyle and resolve clean 13-skill rushdown/heavy profiles', async () => {
    const fsNode = require('fs');
    const pathNode = require('path');
    const realManifest = JSON.parse(fsNode.readFileSync(pathNode.join(__dirname, 'static/pet/builtin/neko-ojousama/pet.json'), 'utf8'));
    const extras = {
      schemaVersion: realManifest.schemaVersion,
      description: realManifest.description,
      locomotion: realManifest.locomotion,
      persona: realManifest.persona,
      stats: realManifest.stats,
      combat: realManifest.combat,
      skills: realManifest.skills,
      rpg: realManifest.rpg
    };
    const spriteMeta = {
      frameWidth: 192, frameHeight: 208, columns: 8, rows: 9, sheetWidth: 1536, sheetHeight: 1872, fps: 8,
      defaultAnimation: 'idle', defaultSheet: 'base',
      sheets: {
        base: { fileName: 'spritesheet.webp', frameWidth: 192, frameHeight: 208, columns: 8, rows: 9, sheetWidth: 1536, sheetHeight: 1872, fps: 8 },
        combat: { fileName: 'sheet-1-combat.webp', frameWidth: 256, frameHeight: 256, columns: 8, rows: 32, sheetWidth: 2048, sheetHeight: 8192, fps: 12 }
      },
      animations: realManifest.animations
    };
    const cat = await pack.loadHostPetCatalog({
      fetchJson: async (url) => {
        if (url === '/api/pet/state') {
          return {
            builtinPets: [{
              id: 'builtin-neko-ojousama',
              label: 'Neko Ojousama',
              url: '/api/pet/assets/builtin-neko-ojousama/spritesheet.webp',
              mimeType: 'image/webp',
              kind: 'bundle',
              fileName: 'spritesheet.webp',
              sprite: spriteMeta
            }],
            config: {
              customPets: [],
              instances: [{ id: 'default', petId: 'builtin-neko-ojousama', isPrimary: true }]
            }
          };
        }
        if (url === '/api/pet/manifest/builtin-neko-ojousama') return extras;
        return null;
      }
    });

    const baseEntry = cat.builtins.find((b) => b.key === 'builtin-neko-ojousama');
    const noirEntry = cat.builtins.find((b) => b.archetype === 'rushdown');
    const crimsonEntry = cat.builtins.find((b) => b.archetype === 'heavy');
    assert.ok(baseEntry && noirEntry && crimsonEntry, 'base shoto + noir rushdown + crimson heavy must exist');

    const archRush = PetKit.Runtime.DEFAULT_ARCHETYPES.rushdown;
    const archHeavy = PetKit.Runtime.DEFAULT_ARCHETYPES.heavy;

    const noirProf = PetKit.Runtime.resolveCharacterProfile(noirEntry.manifest, noirEntry.overrides);
    assert.strictEqual(noirProf.combat.archetype, 'rushdown');
    assert.strictEqual(noirProf.skills.length, 13, 'rushdown variant must have exactly 13 skills');
    assert.ok(!noirProf.skills.some((s) => s.id.startsWith('shoto-')), 'rushdown variant must not inherit shoto-* skills');
    assert.strictEqual(noirProf.stats.maxHp, archRush.stats.maxHp);
    assert.strictEqual(noirProf.stats.walkSpeed, archRush.stats.walkSpeed);
    assert.strictEqual(noirProf.combat.aiStyle.preferRange, archRush.combat.aiStyle.preferRange);
    assert.strictEqual(noirProf.combat.aiStyle.projectileSkillId, archRush.combat.aiStyle.projectileSkillId);
    assert.ok(noirProf.locomotion && noirProf.locomotion.defaultMode === 'platformer', 'locomotion preserved');
    assert.ok(noirProf.sprite && noirProf.sprite.sheets && noirProf.sprite.sheets.combat, 'combat sheet preserved');

    const crimsonProf = PetKit.Runtime.resolveCharacterProfile(crimsonEntry.manifest, crimsonEntry.overrides);
    assert.strictEqual(crimsonProf.combat.archetype, 'heavy');
    assert.strictEqual(crimsonProf.skills.length, 13, 'heavy variant must have exactly 13 skills');
    assert.ok(!crimsonProf.skills.some((s) => s.id.startsWith('shoto-')), 'heavy variant must not inherit shoto-* skills');
    assert.strictEqual(crimsonProf.stats.maxHp, archHeavy.stats.maxHp);
    assert.strictEqual(crimsonProf.stats.walkSpeed, archHeavy.stats.walkSpeed);
    assert.strictEqual(crimsonProf.combat.aiStyle.preferRange, archHeavy.combat.aiStyle.preferRange);
    assert.strictEqual(crimsonProf.combat.aiStyle.projectileSkillId, archHeavy.combat.aiStyle.projectileSkillId);
    assert.ok(crimsonProf.locomotion && crimsonProf.locomotion.defaultMode === 'platformer', 'locomotion preserved');

    // rawManifest 也必须同步剥离，防止 Fighter Lab Tune & Export 编辑器看到冲突基座字段
    assert.strictEqual(noirEntry.rawManifest.stats, undefined);
    assert.strictEqual(noirEntry.rawManifest.skills, undefined);
    assert.strictEqual(noirEntry.rawManifest.combat.aiStyle, undefined);
    assert.strictEqual(crimsonEntry.rawManifest.stats, undefined);
    assert.strictEqual(crimsonEntry.rawManifest.skills, undefined);
    assert.strictEqual(crimsonEntry.rawManifest.combat.aiStyle, undefined);
  });

  console.log(`\nALL ${passed} fighter-lab-pack tests PASSED`);
})().catch((err) => {
  console.error('TEST FAILED:', err);
  process.exit(1);
});
