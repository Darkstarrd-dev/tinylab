// web/pet-kit-portable.test.js — Ultimate cross-project portability proof (Phase 5).
// Copies web/static/pet-kit/ recursively into an isolated directory under os.tmpdir()
// completely outside the TinyLab repository, scans every JS file for forbidden host
// couplings, and executes a clean child Node process requiring ONLY that temp copy
// to exercise all 6 modules (Runtime, ActorWorld, InputCore, CombatCore [1v1 + 2.5D],
// AiBrain [social/memory + fighter AI + brawler token AI], Render2D).
//
// Run: node web/pet-kit-portable.test.js
'use strict';

const assert = require('assert');
const fs = require('fs');
const os = require('os');
const path = require('path');
const { execFileSync } = require('child_process');

const SRC_DIR = path.join(__dirname, 'static', 'pet-kit');
const FORBIDDEN_PATTERN = /\b(apiGet|apiPost|apiPatch|apiDelete|apiFetch|TinyLabSSEHub|openPetChatModal|openPetModelPicker|localStorage)\b|\/api\/|\/v1\/|#modal-overlay/;

function copyDirRecursive(src, dest) {
  fs.mkdirSync(dest, { recursive: true });
  for (const entry of fs.readdirSync(src, { withFileTypes: true })) {
    const srcPath = path.join(src, entry.name);
    const destPath = path.join(dest, entry.name);
    if (entry.isDirectory()) {
      copyDirRecursive(srcPath, destPath);
    } else if (entry.isFile()) {
      fs.copyFileSync(srcPath, destPath);
    }
  }
}

function listJsFiles(dir) {
  const out = [];
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) out.push(...listJsFiles(full));
    else if (entry.isFile() && entry.name.endsWith('.js')) out.push(full);
  }
  return out;
}

const tmpRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'pet-kit-portable-'));
const isolatedKitDir = path.join(tmpRoot, 'pet-kit');

try {
  // 1. 完整递归复制到系统临时目录（彻底脱离 TinyLab 仓库路径）
  copyDirRecursive(SRC_DIR, isolatedKitDir);

  // 2. 确认无 TinyLab 宿主耦合且 package.json 无外部依赖
  const pkg = JSON.parse(fs.readFileSync(path.join(isolatedKitDir, 'package.json'), 'utf8'));
  assert.deepStrictEqual(pkg.dependencies || {}, {}, 'pet-kit package.json must have zero runtime dependencies');

  const jsFiles = listJsFiles(isolatedKitDir);
  assert.ok(jsFiles.length >= 7, `expected >= 7 JS modules in pet-kit, got ${jsFiles.length}`);
  for (const file of jsFiles) {
    const text = fs.readFileSync(file, 'utf8');
    const hit = text.match(FORBIDDEN_PATTERN);
    assert.strictEqual(hit, null, `forbidden host coupling found in ${path.basename(file)}: ${hit && hit[0]}`);
  }

  // 3. 在孤立临时目录写入零仓库引用验证脚本并用独立子进程执行
  const runnerPath = path.join(tmpRoot, 'verify-standalone.js');
  const runnerCode = `
'use strict';
const assert = require('assert');
const path = require('path');
const PetKit = require(path.join(__dirname, 'pet-kit'));

async function main() {
  const { VERSION, Runtime, ActorWorld, Render2D, AiBrain, InputCore, CombatCore } = PetKit;
  assert.strictEqual(VERSION, '0.5.0');
  assert.ok(Runtime && ActorWorld && Render2D && AiBrain && InputCore && CombatCore);

  // (a) Runtime
  const shoto = Runtime.resolveCharacterProfile({}, { archetype: 'shoto', name: 'A' });
  const rush = Runtime.resolveCharacterProfile({}, { archetype: 'rushdown', name: 'B' });
  const clock = Runtime.createSpriteClock(shoto, { initialAnimation: 'idle' });
  clock.step(200);
  assert.ok(clock.getCurrentFrame());
  const px = new Uint8ClampedArray([255, 0, 255, 255, 10, 200, 30, 255]);
  Runtime.keyMagenta(px);
  assert.strictEqual(px[3], 0);
  assert.strictEqual(px[7], 255);

  // (b) ActorWorld (belt25d + ground)
  const world = ActorWorld.createWorld({ mode: 'belt25d', bounds: { minX: 0, maxX: 1000, minY: 0, maxY: 600, minZ: 0, maxZ: 180 } });
  world.addActor({ id: 'hero', x: 120, y: 0, z: 90 });
  world.addActor({ id: 'bg', x: 120, y: 0, z: 20 });
  world.setHorizontalBounds(100, 800);
  world.step(1 / 60);
  assert.deepStrictEqual(world.getDepthSortedActors().map((a) => a.id), ['bg', 'hero']);

  // (c) InputCore
  const buf = InputCore.createInputBuffer();
  buf.pushFrame({ rawDir: 2, buttons: [], facing: 1 });
  buf.pushFrame({ rawDir: 3, buttons: [], facing: 1 });
  buf.pushFrame({ rawDir: 6, buttons: ['HP'], facing: 1 });
  const matched = InputCore.matchCommands(buf, shoto.skills, { meter: 0 });
  assert.strictEqual(matched && matched.id, 'shoto-wave');

  // (d) CombatCore 1v1 Fighter + FighterAI
  const match = CombatCore.createFighterMatch({ p1Profile: shoto, p2Profile: rush, seed: 7 });
  const fai1 = AiBrain.createFighterAI({ difficulty: 'normal', profile: shoto, rng: CombatCore.createMulberry32(1) });
  const fai2 = AiBrain.createFighterAI({ difficulty: 'normal', profile: rush, rng: CombatCore.createMulberry32(2) });
  for (let i = 0; i < 120; i++) {
    const st = match.getState();
    match.stepFrame(fai1.nextInput(st, 'p1'), fai2.nextInput(st, 'p2'));
  }
  assert.ok(Number.isFinite(match.getState().p1.x));

  // (e) CombatCore 2.5D Brawler + BrawlerEnemyAI
  const brawler = CombatCore.createBrawlerSession({
    actors: [
      { id: 'p1', team: 'player', role: 'hero', profile: shoto, x: 200, z: 90, meter: 50 },
      { id: 'e1', team: 'enemy', role: 'grunt', profile: rush, x: 320, z: 90, maxHp: 200, hp: 200 }
    ]
  });
  const eai = AiBrain.createBrawlerEnemyAI({ maxSimultaneousAttackers: 2, rng: CombatCore.createMulberry32(5) });
  for (let i = 0; i < 60; i++) {
    brawler.stepFrame({ rawDir: 6, buttons: i === 5 ? ['HP'] : [] }, (st, e) => eai.nextInput(st, e));
  }
  assert.ok(Number.isFinite(brawler.getState().player.x));

  // (f) AiBrain Social Behavior + MemoryManager
  const memMap = new Map();
  const store = {
    async load(id) { return memMap.get(id) || { version: 1, instanceId: id, relations: {}, longTermNotes: [], recentMemories: [] }; },
    async save(id, doc) { memMap.set(id, JSON.parse(JSON.stringify(doc))); return doc; },
    async reset(id) { const empty = { version: 1, instanceId: id, relations: {}, longTermNotes: [], recentMemories: [] }; memMap.set(id, empty); return empty; }
  };
  const mm = AiBrain.createMemoryManager(store, null);
  await mm.applyInteraction('a', { peerId: 'b', peerName: 'B', summary: 'hi', relationDelta: 5 });
  const doc = await mm.get('a');
  assert.strictEqual(doc.relations.b.affinity, 5);
  const social = AiBrain.createSocialBehavior({ rng: () => 0.4 });
  social.step(1 / 60, world, { hero: shoto, bg: rush }, {});

  // (g) v0.5.0 debug & dummy APIs
  const animList = Runtime.listAnimations(shoto);
  assert.ok(animList.length >= 9);
  const editedShoto = Runtime.applyProfileEdits(shoto, {
    skillsById: { 'shoto-lp': { hit: { hitbox: { x: 26, y: -116, w: 180, h: 36 } } } }
  });
  assert.strictEqual(shoto.skills.find((s) => s.id === 'shoto-lp').hit.hitbox.w, 74);
  assert.strictEqual(editedShoto.skills.find((s) => s.id === 'shoto-lp').hit.hitbox.w, 180);

  const dbgMatch = CombatCore.createFighterMatch({ mode: 'training', p1Profile: editedShoto, p2Profile: rush, seed: 9 });
  assert.strictEqual(dbgMatch.setDistancePreset('close').ok, true);
  assert.strictEqual(dbgMatch.forceSkill('p1', 'shoto-lp', { ignoreMeter: true }).ok, true);
  const dummy = AiBrain.createDummyController({ guard: 'all', stance: 'stand', rng: CombatCore.createMulberry32(3) });
  let sawFrameAdv = false;
  for (let i = 0; i < 15; i++) {
    const stepRes = dbgMatch.stepFrame({ rawDir: 5, buttons: [] }, dummy.nextInput(dbgMatch.getState(), 'p2'));
    if (stepRes.events.some((e) => (e.type === 'hit' || e.type === 'block') && typeof e.frameAdvantage === 'number')) {
      sawFrameAdv = true;
    }
  }
  assert.strictEqual(sawFrameAdv, true);

  // (h) Render2D smoke check (including layered drawDebugBoxes)
  const grad = { addColorStop() {} };
  const ctx = {
    globalAlpha: 1, fillStyle: '', strokeStyle: '', lineWidth: 1, font: '', textAlign: '', textBaseline: '',
    save() {}, restore() {}, translate() {}, scale() {}, setLineDash() {}, beginPath() {}, moveTo() {}, lineTo() {},
    arc() {}, ellipse() {}, fill() {}, stroke() {}, fillRect() {}, strokeRect() {}, fillText() {}, strokeText() {},
    drawImage() {}, createLinearGradient() { return grad; }
  };
  assert.strictEqual(Render2D.drawGroundShadow(ctx, 100, 200, 30, 0), true);
  Render2D.drawDebugBoxes(ctx, dbgMatch.getState(), (x, y) => ({ x, y: 400 - y, zoom: 1 }), {
    showHitbox: true, showHurtbox: false, showPushbox: false, showAnchor: true
  });
  Render2D.drawBrawlerScene(ctx, brawler.getState(), { viewW: 800, viewH: 480 });

  console.log('STANDALONE_PORTABLE_OK:' + VERSION);
}

main().catch((err) => { console.error(err); process.exit(1); });
`;
  fs.writeFileSync(runnerPath, runnerCode, 'utf8');

  const output = execFileSync(process.execPath, [runnerPath], {
    cwd: tmpRoot,
    encoding: 'utf8'
  });
  assert.ok(output.includes('STANDALONE_PORTABLE_OK:'), `unexpected output: ${output}`);
  console.log('  ok  isolated temp directory copy verified (' + isolatedKitDir + ')');
  console.log('  ok  ' + output.trim());
  console.log('All pet-kit portable checks passed.');
} finally {
  fs.rmSync(tmpRoot, { recursive: true, force: true });
}
