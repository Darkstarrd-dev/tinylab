// web/fighter-lab-editor.test.js — Deterministic math, diff, reset & 3-granularity export tests.
// Run: node web/fighter-lab-editor.test.js
'use strict';

const assert = require('assert');
const path = require('path');

const ROOT = path.resolve(__dirname, '..');
const PetKit = require(path.join(ROOT, 'web/static/pet-kit/index.js'));
const Editor = require(path.join(ROOT, 'web/static/demo-fighter-lab-editor.js'));

let passed = 0;
function check(name, fn) {
  fn();
  passed += 1;
  console.log('  PASS:', name);
}

function makeToScreen(opts) {
  const viewW = opts.viewW || 1280;
  const groundY = opts.groundY || 600;
  const centerX = opts.centerX !== undefined ? opts.centerX : 640;
  const zoom = opts.zoom !== undefined ? opts.zoom : 1.0;
  const shakeX = opts.shakeX || 0;
  const shakeY = opts.shakeY || 0;
  return function toScreen(wx, wy) {
    return {
      x: viewW / 2 + (wx - centerX) * zoom + shakeX,
      y: groundY - wy * zoom + shakeY,
      zoom
    };
  };
}

console.log('Running fighter-lab-editor tests...');

check('1. Round-trip precision across facing (+1/-1), zoom (0.75/1.0/1.35), centerX & shake', () => {
  const boxes = [
    { x: 26, y: -116, w: 74, h: 36 },
    { x: -34, y: -144, w: 68, h: 144 },
    { x: -30, y: -96, w: 162, h: 96 },
    { x: 12, y: -120, w: 66, h: 100 }
  ];
  const facings = [1, -1];
  const zooms = [0.75, 1.0, 1.35];
  const centers = [420, 640, 910];

  for (const facing of facings) {
    for (const zoom of zooms) {
      for (const centerX of centers) {
        const fighter = { x: centerX + (facing === 1 ? -90 : 110), y: 24, facing };
        const toScreen = makeToScreen({ centerX, zoom, shakeX: 3.5, shakeY: -2.2 });
        for (const box of boxes) {
          const sr = Editor.localBoxToScreenRect(box, fighter, toScreen);
          // Match pet-kit combat-core worldBoxFromLocal edges directly
          const wb = PetKit.CombatCore.worldBoxFromLocal(fighter, box);
          const tl = toScreen(wb.left, wb.top);
          const br = toScreen(wb.right, wb.bottom);
          assert.ok(Math.abs(sr.left - tl.x) < 1e-6, 'left must match worldBoxFromLocal');
          assert.ok(Math.abs(sr.right - br.x) < 1e-6, 'right must match worldBoxFromLocal');
          assert.ok(Math.abs(sr.top - tl.y) < 1e-6, 'top must match worldBoxFromLocal');
          assert.ok(Math.abs(sr.bottom - br.y) < 1e-6, 'bottom must match worldBoxFromLocal');

          const back = Editor.screenRectToLocalBox(sr, fighter, toScreen);
          assert.ok(Math.abs(back.x - box.x) <= 1, `x drift facing=${facing} zoom=${zoom}`);
          assert.ok(Math.abs(back.y - box.y) <= 1, `y drift facing=${facing} zoom=${zoom}`);
          assert.ok(Math.abs(back.w - box.w) <= 1, `w drift facing=${facing} zoom=${zoom}`);
          assert.ok(Math.abs(back.h - box.h) <= 1, `h drift facing=${facing} zoom=${zoom}`);
        }

        // Pushbox symmetric shape
        const pb = { w: 56, h: 120 };
        const psr = Editor.localBoxToScreenRect(pb, fighter, toScreen);
        const pback = Editor.screenRectToLocalBox(psr, fighter, toScreen, { kind: 'pushbox' });
        assert.deepStrictEqual(pback, pb);
      }
    }
  }
});

check('2. Directional drag consistency: facing=-1 right edge & Y-upward-negative top edge', () => {
  const fighterLeft = { x: 800, y: 0, facing: -1 };
  const toScreen = makeToScreen({ centerX: 640, zoom: 1.0 });
  const orig = { x: 26, y: -116, w: 74, h: 36 };
  const sr = Editor.localBoxToScreenRect(orig, fighterLeft, toScreen);

  // Drag screen RIGHT edge right by +20px: screen right moves right, left stays fixed
  const draggedE = Editor.applyScreenDrag(sr, 'e', 20, 0, 8);
  assert.strictEqual(draggedE.left, sr.left);
  assert.strictEqual(draggedE.right, sr.right + 20);
  const localAfterE = Editor.screenRectToLocalBox(draggedE, fighterLeft, toScreen);
  assert.strictEqual(localAfterE.w, orig.w + 20);
  assert.strictEqual(localAfterE.x, orig.x - 20);
  const roundAfterE = Editor.localBoxToScreenRect(localAfterE, fighterLeft, toScreen);
  assert.strictEqual(roundAfterE.left, sr.left, 'left edge must remain anchored');
  assert.strictEqual(roundAfterE.right, sr.right + 20, 'right edge must move right');

  // Drag screen TOP edge UP by -18px: y becomes more negative, h increases, bottom fixed
  const draggedN = Editor.applyScreenDrag(sr, 'n', 0, -18, 8);
  const localAfterN = Editor.screenRectToLocalBox(draggedN, fighterLeft, toScreen);
  assert.strictEqual(localAfterN.y, orig.y - 18);
  assert.strictEqual(localAfterN.h, orig.h + 18);
  assert.strictEqual(localAfterN.y + localAfterN.h, orig.y + orig.h, 'bottom edge unchanged');
});

check('3. All 8 handles + move hit testing, drag directions & extreme clamping', () => {
  const rect = { left: 100, top: 200, right: 200, bottom: 280, width: 100, height: 80 };
  const handles = Editor.getBoxHandles(rect);
  assert.strictEqual(handles.length, 8);
  const expectedIds = ['nw', 'n', 'ne', 'e', 'se', 's', 'sw', 'w'];
  assert.deepStrictEqual(handles.map((h) => h.id), expectedIds);

  for (const h of handles) {
    assert.strictEqual(Editor.hitTestBox(h.x, h.y, rect, 7), h.id);
    assert.ok(h.cursor && h.cursor.includes('resize'));
  }
  // Interior hit returns 'move', outside returns null
  assert.strictEqual(Editor.hitTestBox(150, 240, rect, 7), 'move');
  assert.strictEqual(Editor.hitTestBox(50, 50, rect, 7), null);

  // Move preserves size
  const moved = Editor.applyScreenDrag(rect, 'move', 35, -25, 8);
  assert.strictEqual(moved.left, 135);
  assert.strictEqual(moved.top, 175);
  assert.strictEqual(moved.width, 100);
  assert.strictEqual(moved.height, 80);

  // Each resize handle moves expected sides
  assert.strictEqual(Editor.applyScreenDrag(rect, 'nw', -10, -15, 8).left, 90);
  assert.strictEqual(Editor.applyScreenDrag(rect, 'nw', -10, -15, 8).top, 185);
  assert.strictEqual(Editor.applyScreenDrag(rect, 'se', 15, 20, 8).right, 215);
  assert.strictEqual(Editor.applyScreenDrag(rect, 'se', 15, 20, 8).bottom, 300);
  assert.strictEqual(Editor.applyScreenDrag(rect, 'ne', 12, -8, 8).right, 212);
  assert.strictEqual(Editor.applyScreenDrag(rect, 'ne', 12, -8, 8).top, 192);
  assert.strictEqual(Editor.applyScreenDrag(rect, 'sw', -12, 8, 8).left, 88);
  assert.strictEqual(Editor.applyScreenDrag(rect, 'sw', -12, 8, 8).bottom, 288);
  assert.strictEqual(Editor.applyScreenDrag(rect, 'n', 50, -10, 8).top, 190);
  assert.strictEqual(Editor.applyScreenDrag(rect, 's', 50, 10, 8).bottom, 290);
  assert.strictEqual(Editor.applyScreenDrag(rect, 'w', -10, 50, 8).left, 90);
  assert.strictEqual(Editor.applyScreenDrag(rect, 'e', 10, 50, 8).right, 210);

  // Extreme opposite drag clamps safely >= 8 with zero NaN
  for (const hId of expectedIds) {
    const extX = hId.includes('w') ? 5000 : (hId.includes('e') ? -5000 : 0);
    const extY = hId.includes('n') ? 5000 : (hId.includes('s') ? -5000 : 0);
    const clamped = Editor.applyScreenDrag(rect, hId, extX, extY, 8);
    assert.ok(Number.isFinite(clamped.width) && clamped.width >= 8, `handle ${hId} width clamp`);
    assert.ok(Number.isFinite(clamped.height) && clamped.height >= 8, `handle ${hId} height clamp`);
  }

  // NaN deltas produce no NaN
  const safeNaN = Editor.applyScreenDrag(rect, 'se', NaN, Infinity, 8);
  assert.strictEqual(safeNaN.width, 100);
  assert.strictEqual(safeNaN.height, 80);

  // Screen-to-local tiny box clamps to >= 8
  const tinyLocal = Editor.screenRectToLocalBox({ left: 100, top: 100, right: 101, bottom: 102 }, { x: 0, y: 0, facing: 1 }, makeToScreen({ zoom: 1.0 }));
  assert.strictEqual(tinyLocal.w, 8);
  assert.strictEqual(tinyLocal.h, 8);
});

check('4. Immutable baseline, dirty diff, invalid inputs & 3-tier reset isolation', () => {
  const baseManifest = {
    schemaVersion: 3,
    id: 'test-fighter',
    displayName: 'Test Fighter',
    description: 'Unit test bundle',
    spritesheetPath: 'base.png',
    frame: { width: 192, height: 208 },
    fps: 8,
    defaultAnimation: 'idle',
    sheets: {
      base: { fileName: 'base.png', frameWidth: 192, frameHeight: 208, columns: 8, rows: 9 },
      combat: { fileName: 'combat.png', frameWidth: 192, frameHeight: 208, columns: 8, rows: 6 }
    },
    animations: {
      idle: { row: 0, col: 0, frames: 6, loop: true },
      'atk-lp': { sheet: 'combat', row: 0, col: 0, frames: 4, loop: false }
    },
    triggers: { talk: 'waving' },
    persona: { defaultName: 'Tester', systemPrompt: 'Stay sharp.' },
    stats: { maxHp: 1050, maxMeter: 100 },
    puzzle: { tileColor: '#38bdf8' },
    rpg: { element: 'spark' },
    combat: { archetype: 'shoto', pushbox: { w: 56, h: 120 }, hurtboxStand: { x: -34, y: -144, w: 68, h: 144 } },
    skills: [
      {
        id: 'shoto-lp',
        name: 'Quick Jab',
        category: 'normal',
        input: { motion: '', buttons: ['LP'], priority: 10 },
        animation: 'atk-lp',
        frameData: { startup: 4, active: 3, recovery: 8, invulnFrames: [1, 2] },
        hit: { level: 'mid', damage: 40, chipDamage: 0, hitstun: 13, blockstun: 10, hitstop: 5, knockback: { vx: 120, vy: 0 }, zDepth: 28, hitbox: { x: 26, y: -116, w: 74, h: 36 } }
      }
    ]
  };
  const baseProfile = PetKit.Runtime.resolveCharacterProfile(baseManifest, {});
  const manifestSnap = JSON.stringify(baseManifest);
  const profileSnap = JSON.stringify(baseProfile);

  const session = Editor.createEditSession(baseManifest, baseProfile, { runtime: PetKit.Runtime });
  assert.strictEqual(session.getDirtySummary().hasChanges, false);

  // Edit hurtboxStand.w and shoto-lp.hit.hitbox.x
  assert.strictEqual(session.setCombatBox('hurtboxStand', { x: -34, y: -144, w: 88, h: 144 }), true);
  assert.strictEqual(session.setSkillField('shoto-lp', 'hit.hitbox', { x: 42, y: -116, w: 74, h: 36 }), true);

  let diff = session.getDirtySummary();
  assert.strictEqual(diff.hasChanges, true);
  assert.strictEqual(diff.combatDirty, true);
  assert.deepStrictEqual(diff.dirtyCombatFields, ['hurtboxStand']);
  assert.deepStrictEqual(diff.dirtySkillIds, ['shoto-lp']);
  assert.deepStrictEqual(diff.dirtySkillFields['shoto-lp'], ['hit.hitbox']);

  // Invalid values rejected without corrupting state
  assert.strictEqual(session.setSkillField('shoto-lp', 'hit.damage', NaN), false);
  assert.strictEqual(session.setSkillField('shoto-lp', 'hit.level', 'invalid-lvl'), false);
  assert.strictEqual(session.setCombatField('zDepthDefault', Infinity), false);

  // Clearing frame window via null deletes it in effective profile
  assert.strictEqual(session.setSkillField('shoto-lp', 'frameData.invulnFrames', null), true);
  const effAfterNull = session.getEffectiveProfile();
  const lpAfterNull = effAfterNull.skills.find((sk) => sk.id === 'shoto-lp');
  assert.strictEqual(lpAfterNull.frameData.invulnFrames, undefined);

  // resetSkill clears skill dirtiness while keeping combatDirty true
  session.resetSkill('shoto-lp');
  diff = session.getDirtySummary();
  assert.strictEqual(diff.combatDirty, true);
  assert.deepStrictEqual(diff.dirtySkillIds, []);

  // resetCombat clears remaining dirtiness
  session.resetCombat();
  diff = session.getDirtySummary();
  assert.strictEqual(diff.hasChanges, false);
  assert.strictEqual(diff.combatDirty, false);

  // Edit both again, verify resetAll restores exact baseline
  session.setCombatBox('pushbox', { w: 72, h: 132 });
  session.setSkillField('shoto-lp', 'hit.damage', 99);
  session.resetAll();
  assert.strictEqual(session.getDirtySummary().hasChanges, false);
  assert.deepStrictEqual(session.getEffectiveProfile().combat.pushbox, baseProfile.combat.pushbox);
  assert.strictEqual(session.getEffectiveProfile().skills.find((s) => s.id === 'shoto-lp').hit.damage, 40);

  // Originals untouched throughout
  assert.strictEqual(JSON.stringify(baseManifest), manifestSnap, 'baselineManifest input mutated!');
  assert.strictEqual(JSON.stringify(baseProfile), profileSnap, 'baselineProfile input mutated!');

  // Guard prototype pollution keys
  assert.strictEqual(session.setSkillField('shoto-lp', '__proto__.polluted', 1), false);
  assert.strictEqual(({}).polluted, undefined);
});

check('5. Three-granularity JSON exports preserve untouched manifest fields and auto-set v3', () => {
  const v1Manifest = {
    id: 'legacy-pet',
    displayName: 'Legacy Pet',
    description: 'v1 pack without schemaVersion',
    spritesheetPath: 'sheet.png',
    frame: { width: 192, height: 208 },
    fps: 8,
    defaultAnimation: 'idle',
    sheets: { base: { fileName: 'sheet.png', frameWidth: 192, frameHeight: 208, columns: 8, rows: 9 } },
    animations: { idle: { row: 0, col: 0, frames: 6, loop: true } },
    triggers: { happy: 'waving' },
    persona: { defaultName: 'Legacy', systemPrompt: 'Classic.' },
    stats: { maxHp: 980 },
    puzzle: { grid: 4 },
    rpg: { class: 'monk' }
  };
  const profile = PetKit.Runtime.resolveCharacterProfile(v1Manifest, {});
  const session = Editor.createEditSession(v1Manifest, profile, { runtime: PetKit.Runtime });

  session.setCombatBox('hurtboxStand', { x: -40, y: -150, w: 80, h: 150 });
  session.setSkillField('shoto-lp', 'frameData.startup', 6);
  session.setSkillField('shoto-lp', 'hit.hitbox', { x: 32, y: -120, w: 84, h: 42 });
  session.setSkillField('shoto-wave', 'projectile.speed', 620);

  // 1) Skill JSON
  const skillJson = JSON.parse(Editor.buildSkillExportJSON(session, 'shoto-lp'));
  assert.strictEqual(skillJson.id, 'shoto-lp');
  assert.strictEqual(skillJson.frameData.startup, 6);
  assert.deepStrictEqual(skillJson.hit.hitbox, { x: 32, y: -120, w: 84, h: 42 });

  // 2) Combat JSON
  const combatJson = JSON.parse(Editor.buildCombatExportJSON(session));
  assert.strictEqual(combatJson.archetype, 'shoto');
  assert.ok(combatJson.buttonLayout);
  assert.deepStrictEqual(combatJson.hurtboxStand, { x: -40, y: -150, w: 80, h: 150 });
  assert.ok(combatJson.pushbox && combatJson.hurtboxCrouch && combatJson.hurtboxAir && combatJson.aiStyle);

  // 3) Full pet.json
  const fullJson = JSON.parse(Editor.buildFullManifestJSON(session));
  assert.strictEqual(fullJson.schemaVersion, 3, 'auto-upgrades missing schemaVersion to 3');
  assert.strictEqual(fullJson.id, 'legacy-pet');
  assert.strictEqual(fullJson.displayName, 'Legacy Pet');
  assert.strictEqual(fullJson.description, 'v1 pack without schemaVersion');
  assert.strictEqual(fullJson.spritesheetPath, 'sheet.png');
  assert.deepStrictEqual(fullJson.frame, v1Manifest.frame);
  assert.strictEqual(fullJson.fps, 8);
  assert.strictEqual(fullJson.defaultAnimation, 'idle');
  assert.deepStrictEqual(fullJson.sheets, v1Manifest.sheets);
  assert.deepStrictEqual(fullJson.animations, v1Manifest.animations);
  assert.deepStrictEqual(fullJson.triggers, v1Manifest.triggers);
  assert.deepStrictEqual(fullJson.persona, v1Manifest.persona);
  assert.deepStrictEqual(fullJson.stats, v1Manifest.stats);
  assert.deepStrictEqual(fullJson.puzzle, v1Manifest.puzzle);
  assert.deepStrictEqual(fullJson.rpg, v1Manifest.rpg);
  assert.deepStrictEqual(fullJson.combat.hurtboxStand, { x: -40, y: -150, w: 80, h: 150 });
  const exportedWave = fullJson.skills.find((s) => s.id === 'shoto-wave');
  assert.ok(exportedWave && exportedWave.projectile.speed === 620);
});

console.log(`\nALL ${passed} fighter-lab-editor tests PASSED`);
