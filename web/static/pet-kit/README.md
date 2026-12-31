# `@tinylab/pet-kit`

Zero-dependency, build-free vanilla JS + Canvas 2D runtime core shared by desktop pet stages, 2D arcade fighters, and 2.5D belt-scroller action games. Copy this single directory into any Web, Electron, WebView, Node, or Bun project with zero modifications.

## Design Rules

- **Zero external dependencies**: Pure JavaScript (ES5/ES6 compatible) and standard Canvas 2D APIs.
- **No host coupling**: Never references host globals, HTTP API paths, or browser storage. Assets, memory persistence, LLM calls, save states, and hardware input devices are injected explicitly via adapters.
- **Dual environment**: Works identically in browsers (`window.PetKit`) and headless Node/Bun (`require('./pet-kit')`).

## 1. Directory Structure & 6-Module API Reference (v0.5.0)

| File | Export | Key APIs |
| --- | --- | --- |
| `pet-runtime.js` | `PetKit.Runtime` | `resolveCharacterProfile(manifest, overrides)`, `resolveSheetFileName(profile, sheetKey)`, `getAnimationSpec(profile, animName)` (with `requestedName`/`isFallback`), `listAnimations(profile)`, `applyProfileEdits(baseProfile, edits)`, `keyMagenta(rgbaPixels)`, `createSpriteClock(profile, opts)` (exposes `requestedAnimation`/`resolvedAnimation`/`isFallback`), `createAssetLoader(assetAdapter)`, `DEFAULT_ARCHETYPES` (`shoto`/`rushdown`/`heavy`) |
| `actor-world.js` | `PetKit.ActorWorld` | `createWorld({ mode, bounds, gravity, onCollision })` with modes `'ground' \| 'free2d' \| 'side2d' \| 'belt25d'`; methods: `addActor`, `removeActor`, `getActor`, `listActors`, `getDepthSortedActors()`, `setBounds`, `setHorizontalBounds(minX, maxX)`, `setMode`, `step(dtSec)` |
| `render2d.js` | `PetKit.Render2D` | `drawPetFrame`, `drawGroundShadow`, `createStageCamera`, `createFxSystem`, `drawFighterHUD` (supports boolean or layered `showBoxes`, dims P2 when `enabled === false`), `drawDebugBoxes(ctx, matchState, toScreenFn, boxOpts)` (per-layer flags: `showPushbox`/`showHurtbox`/`showHitbox`/`showProjectiles`/`showAnchor`/`showFrameBorder`/`showFrameBadge`, `spriteRects`, `selectedBox` with 8 resize handles), `drawBeltStageBackground`, `drawBrawlerScene` |
| `ai-brain.js` | `PetKit.AiBrain` | `createSocialBehavior` (`ground`/`free2d`), `createMemoryManager(storeAdapter, llmAdapter, opts)` (`<= 16 KiB` + compaction + reset epoch), `createSocialOrchestrator`, `createFighterAI` (60Hz virtual motion sequences), `createDummyController(opts)` (`dummy`/`ai` mode, `stand`/`crouch`/`jump` stance, 6 guard modes `none`/`all`/`after_first`/`high_only`/`low_only`/`random`, first-frame wakeup/block/hit `reversal` via `forceSkillId`), `createBrawlerEnemyAI` (attack token pool + `grunt`/`elite`/`boss` two-phase strategy) |
| `input-core.js` | `PetKit.InputCore` | `resolveSOCD`, `toRelativeDir`, `DEFAULT_KEY_MAPS`, `listConnectedGamepads`, `attachGamepadListeners`, `createInputDevice`, `createInputBuffer`, `matchCommands`, `hasDash` |
| `combat-core.js` | `PetKit.CombatCore` | `resolveAttackHit` (shared hit/block/armor/`zDepth`/`strictZDepth` resolver), `worldBoxFromLocal`, `boxesOverlap`, `canSkillCancelInto`, `createMulberry32`, `createFighterMatch` (1v1 versus & training + debug controls: `forceSkill`, `setPositions`, `setDistancePreset`, `setTrainingOptions`, `setOpponentEnabled`, `updateProfile`, `input.forceSkillId`, `frameAdvantage` & extended actor snapshots), `createBrawlerSession` (2.5D multi-actor belt-scroller with team isolation, wave zones, pickups, strict `zDepth`, single-window multi-target dedup, and quick special) |
| `index.js` | `PetKit` | `{ VERSION, Runtime, ActorWorld, Render2D, AiBrain, InputCore, CombatCore }` |

## 2. Standalone Usage (Zero TinyLab Required)

### 2.1 Browser Native HTML Example

```html
<!doctype html>
<html>
  <body>
    <canvas id="stage" width="960" height="540"></canvas>
    <script src="./pet-kit/pet-runtime.js"></script>
    <script src="./pet-kit/actor-world.js"></script>
    <script src="./pet-kit/render2d.js"></script>
    <script src="./pet-kit/ai-brain.js"></script>
    <script src="./pet-kit/input-core.js"></script>
    <script src="./pet-kit/combat-core.js"></script>
    <script src="./pet-kit/index.js"></script>
    <script>
      const canvas = document.getElementById('stage');
      const ctx = canvas.getContext('2d');
      const { Runtime, InputCore, CombatCore, AiBrain, Render2D } = window.PetKit;

      const hero = Runtime.resolveCharacterProfile({}, { archetype: 'shoto', name: 'Hero' });
      const grunt = Runtime.resolveCharacterProfile({}, { archetype: 'rushdown', name: 'Grunt' });
      const input = InputCore.createInputDevice({ type: 'keyboard-p1' });
      const ai = AiBrain.createBrawlerEnemyAI({ maxSimultaneousAttackers: 2 });
      const fx = Render2D.createFxSystem();
      const session = CombatCore.createBrawlerSession({
        actors: [
          { id: 'hero', team: 'player', role: 'hero', profile: hero, x: 180, z: 90, meter: 50 },
          { id: 'g1', team: 'enemy', role: 'grunt', profile: grunt, x: 760, z: 90, maxHp: 240, hp: 240 }
        ],
        zones: [{ id: 'z1', triggerX: 100, lockMinX: 0, lockMaxX: 1280, waves: [] }]
      });

      function tick() {
        const res = session.stepFrame(input.sample(), (st, e) => ai.nextInput(st, e));
        fx.consumeEvents(res.events, null);
        fx.update(1 / 60);
        Render2D.drawBrawlerScene(ctx, res.state, { viewW: 960, viewH: 540, fx });
        requestAnimationFrame(tick);
      }
      requestAnimationFrame(tick);
    </script>
  </body>
</html>
```

### 2.2 Headless Node / Bun Deterministic Simulation

```js
const PetKit = require('./pet-kit');
const { Runtime, CombatCore, AiBrain } = PetKit;

const p1 = Runtime.resolveCharacterProfile({}, { archetype: 'shoto' });
const p2 = Runtime.resolveCharacterProfile({}, { archetype: 'heavy' });

// 1v1 Fighter simulation
const match = CombatCore.createFighterMatch({ p1Profile: p1, p2Profile: p2, seed: 42 });
const ai1 = AiBrain.createFighterAI({ difficulty: 'normal', profile: p1, rng: CombatCore.createMulberry32(1) });
const ai2 = AiBrain.createFighterAI({ difficulty: 'hard', profile: p2, rng: CombatCore.createMulberry32(2) });
for (let i = 0; i < 60; i++) {
  match.stepFrame(ai1.nextInput(match.getState(), 'p1'), ai2.nextInput(match.getState(), 'p2'));
}

// 2.5D Belt-Scroller simulation
const brawler = CombatCore.createBrawlerSession({
  actors: [{ id: 'p1', team: 'player', role: 'hero', profile: p1, x: 200, z: 90, meter: 50 }],
  zones: [
    {
      id: 'zone-1', triggerX: 150, lockMinX: 0, lockMaxX: 1280,
      waves: [{ enemies: [{ id: 'e1', role: 'grunt', profile: p2, x: 320, z: 90, maxHp: 200, hp: 200 }] }]
    }
  ]
});
const enemyAI = AiBrain.createBrawlerEnemyAI({ maxSimultaneousAttackers: 2 });
brawler.stepFrame({ rawDir: 6, buttons: ['HP'] }, (st, e) => enemyAI.nextInput(st, e));
```

## 3. Host Adapter Contracts (5 Orthogonal Interfaces)

| Adapter | Required Methods | Optional Methods | Purpose |
| --- | --- | --- | --- |
| **AssetAdapter** (`Runtime.createAssetLoader`) | `resolveUrl(petId, fileName) => string`, `loadImage(url) => Promise<Img\|Canvas\|Bitmap>` | `createCanvas(w, h)`, `createImageBitmap`, `revokeObjectURL`, `maxEntries`, `keyChroma` | Load raster images/spritesheets with LRU eviction and optional magenta chroma keying |
| **MemoryStoreAdapter** (`AiBrain.createMemoryManager`) | `load(instanceId) => Promise<doc>`, `save(instanceId, doc) => Promise<doc>`, `reset(instanceId) => Promise<doc>` | — | Persist per-instance relations, notes, and recent memories (`<= 16 KiB`) |
| **LLMAdapter** (`AiBrain.createMemoryManager` / `createSocialOrchestrator`) | `chat({ model?, messages, signal? }) => Promise<string \| { choices }>` | `maxTokens`, `timeoutMs` | Optional dialogue generation and asynchronous memory compaction (deterministic fallback if absent) |
| **SaveStateAdapter** (Host game wrapper) | `loadState() => Promise<obj \| null>`, `saveState(obj) => Promise<void>` | — | Persist high scores, key remaps, or campaign progress outside `pet-kit` |
| **InputDeviceAdapter** (`InputCore.createInputDevice`) | `sample() => { rawDir, buttons }`, `destroy()` | `setKeyMap(map)`, `getKeyMap()`, `setDevice(opts)` | Swap between keyboard zones, multi-gamepad polling, AI controllers, or touch pads |

## 4. Future Genre Integration Blueprints (Zero Core Changes)

### 4.1 Puzzle Fighter (街霸方块)
- Keep the match-3 / falling-block board state machine in a separate plugin module.
- Map chain clears / crash gems to a character's `skills[]` index (e.g., 1-chain → `normal`, 2-chain → `special`, 3+-chain → `super`).
- Trigger `CombatCore.resolveAttackHit` for deterministic damage/meter/combo scaling and feed events into `Render2D.createFxSystem` + `Runtime.createSpriteClock` to play authentic attack/hit/KO choreography above the board.

### 4.2 Top-Down ARPG
- Instantiate `ActorWorld.createWorld({ mode: 'free2d', bounds: mapBounds })` (gravity disabled, elliptical `(x, z)` MTV separation).
- Reuse `CombatCore.createBrawlerSession` by mapping top-down plane coordinates `(x, y)` onto `(x, z)`, enabling `team: 'player' | 'enemy'`, `strictZDepth` hitbox ranges, pickups, and skill cooldowns/meter costs.
- Drive dungeon enemies and bosses directly via `AiBrain.createBrawlerEnemyAI` with room lock zones (`zones[]`).

### 4.3 Top-Down SRPG (战棋)
- Read `Runtime.resolveCharacterProfile(manifest)` directly for tactical unit `stats`, `persona`, and `skills[]` (displaying idle/walk animations on grid tiles via `Runtime.createSpriteClock` + `Render2D.drawPetFrame`).
- On combat engagement, spawn a short-lived `CombatCore.createFighterMatch` (or script a deterministic skill sequence via `resolveAttackHit`) inside a battle cut-in canvas to replay attack, guard, hitstop, and super FX, then sync resulting HP/MP back to the tactical grid.

## 5. Portability Verification

Run the isolated copy test to confirm zero repository or host leakage:

```bash
node web/pet-kit-portable.test.js
node web/pet-kit-debug.test.js
node web/pet-kit-brawler.test.js
```

## 6. v0.5.0 Debugging & Dummy APIs

- **Runtime diagnostics & immutable edits (`pet-runtime.js`)**:
  - `getAnimationSpec(profile, animName)` returns `requestedName` and `isFallback` (`true` whenever the requested track is not directly present in `profile.animations` and resolved via `triggers`, fallback chains, or default `idle`). `createSpriteClock` surfaces `requestedAnimation`, `resolvedAnimation`, and `isFallback` on both `getCurrentFrame()` and `getState()`.
  - `listAnimations(profile)` enumerates all tracks in `profile.animations` with resolved `fileName`, timing totals (`totalMs`), `fps`, `loop`, `next`, `label`, and `tags`.
  - `applyProfileEdits(baseProfile, edits)` deep-clones `baseProfile` (never mutates it), merges `{ combat, skillsById }`, validates positive finite box dimensions, and ensures `frameData` segments are non-negative integers with `startup + active + recovery >= 1` (note: at combat runtime `getMoveTiming` enforces `Math.max(1, ...)` per phase).
- **Combat debugging & frame advantage (`combat-core.js`)**:
  - `snapshotCombatActor` exposes `stateTimer`, `moveLevel`, `moveActive`, `moveRecovery`, `crouching`, `invulnActive`, `armorActive`, `invulnWindow`, `armorWindow`, and `enabled`.
  - `hit`, `block`, and `armor` events include `skillId`, `skillName`, `level`, `chip`, `hitstun`, `blockstun`, `attackerRecoveryLeft`, and `frameAdvantage` (`defenderStun - attackerRecoveryLeft`, knockdown-aware on `hit`, `0 - attackerRecoveryLeft` on `armor`). Projectile hits compute `attackerRecoveryLeft = 0` once the attacker exits that move.
  - `createFighterMatch` adds `forceSkill(slot, skillId, opts)`, `setPositions(p1X, p2X, opts)`, `setDistancePreset(preset)` (`close`/`mid`/`far`/`corner-left`/`corner-right`), `setTrainingOptions({ autoRefillHp, infiniteMeter, fixedHp, refillDelayFrames })`, `setOpponentEnabled(enabled)`, `updateProfile(slot, nextProfile)`, and `stepFrame` consumption of `input.forceSkillId` for first-frame reversals.
- **Training Dummy Controller (`ai-brain.js`)**:
  - `createDummyController(opts)` runs headless with `mode: 'dummy' | 'ai'`, `stance: 'stand' | 'crouch' | 'jump'`, `guard: 'none' | 'all' | 'after_first' | 'high_only' | 'low_only' | 'random'`, `reversal: { enabled, onWakeup, onBlock, onHit, skillId }`, deterministic RNG, and automatic facing-mirrored raw direction output.
- **Layered debug overlay (`render2d.js`)**:
  - `drawDebugBoxes(ctx, matchState, toScreenFn, boxOpts)` supports independent layer toggles, `showAnchor` crosshair, dashed `showFrameBorder` using `spriteRects`, `ARMOR` badge highlighting, `selectedBox` 8-handle highlight, and auto-skips disabled actors. `drawFighterHUD` remains backward compatible with boolean `showBoxes: true` and passes object configs straight through.
