# `@tinylab/pet-kit`

Zero-dependency, build-free vanilla JS + Canvas 2D runtime core shared by desktop pet stages and 2D/2.5D action games.

## Design Rules

- **Zero external dependencies**: Pure JavaScript and standard Canvas 2D APIs.
- **No host coupling**: Never references host-specific globals, hardcoded endpoints, or browser storage directly. Assets and persistence are injected via explicit adapters.
- **Dual environment**: Runs identically in browsers (`window.PetKit`) and headless Node/Bun (`require('./web/static/pet-kit')`).

## Modules (Phase 4 Baseline — v0.3.0)

| File | Export | Responsibility |
| --- | --- | --- |
| `pet-runtime.js` | `PetKit.Runtime` | Archetype defaults (`shoto`/`rushdown`/`heavy` with full normal/crouch/air/throw/special/super move sets), chroma keying (`keyMagenta`), frame detection, v1/v2/v3 character profile resolution, deterministic JS `SpriteClock`, and adapter-driven LRU asset loader |
| `actor-world.js` | `PetKit.ActorWorld` | Unified 3-axis `(x, y, z)` lightweight physics & anti-overlap solver supporting `ground`, `free2d`, `side2d`, and `belt25d` modes |
| `render2d.js` | `PetKit.Render2D` | Canvas 2D bottom-center aligned sprite frame drawing, height-aware ground shadows, dynamic fighter camera (`createStageCamera`), bounded procedural FX system (`createFxSystem`), arcade HUD & input history (`drawFighterHUD`), and hitbox/hurtbox/pushbox debug overlay (`drawDebugBoxes`) |
| `ai-brain.js` | `PetKit.AiBrain` | Dual-track AI: (1) zero-token social behavior controller (`ground`/`free2d`), bounded `MemoryManager` (`<= 16 KiB` + async LLM compaction & fallback + reset epoch guard), and token-guarded `SocialOrchestrator`; (2) 60Hz personality-driven fighting AI (`createFighterAI`) outputting real virtual motion sequences |
| `input-core.js` | `PetKit.InputCore` | SOCD resolution, facing-aware numpad notation, KOF 4-key / SF 6-key mapping, multi-gamepad polling with deadzone & hotplug listeners, bounded 60Hz ring buffer, SF/KOF motion & charge matching, negative edge, dash detection, and coalesced input history |
| `combat-core.js` | `PetKit.CombatCore` | 60Hz deterministic arcade fighting state machine (`createFighterMatch`), reusable hit/block/armor/zDepth resolver (`resolveAttackHit`), pushbox/hurtbox/hitbox (with reserved `zDepth`), high/mid/low blocking, throw/tech, hitstop, super flash, cancel chains, multi-hit, projectile clash, combo scaling, and Training auto-refill |
| `index.js` | `PetKit` | Aggregated entrypoint exporting `{ VERSION, Runtime, ActorWorld, Render2D, AiBrain, InputCore, CombatCore }` |

## Browser Usage

Load scripts in order before host glue code:

```html
<script src="/pet-kit/pet-runtime.js"></script>
<script src="/pet-kit/actor-world.js"></script>
<script src="/pet-kit/render2d.js"></script>
<script src="/pet-kit/ai-brain.js"></script>
<script src="/pet-kit/input-core.js"></script>
<script src="/pet-kit/combat-core.js"></script>
<script src="/pet-kit/index.js"></script>
```

## Headless Node / Bun Usage

```js
const PetKit = require('./web/static/pet-kit');
const profile = PetKit.Runtime.resolveCharacterProfile(manifest, { archetype: 'shoto' });
const match = PetKit.CombatCore.createFighterMatch({ p1Profile: profile, p2Archetype: 'rushdown', seed: 42 });
const ai = PetKit.AiBrain.createFighterAI({ difficulty: 'normal', profile });
const step = match.stepFrame(ai.nextInput(match.getState(), 'p1'), { rawDir: 5, buttons: [] });
```

## Adapter Injection

`Runtime.createAssetLoader(adapter)` accepts:

- `resolveUrl(petId, fileName) => string`
- `loadImage(url) => Promise<HTMLImageElement | ImageBitmap | Canvas>`
- Optional: `createCanvas(w, h)`, `createImageBitmap`, `revokeObjectURL`, `maxEntries`, `keyChroma`
