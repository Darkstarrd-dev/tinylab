# `@tinylab/pet-kit`

Zero-dependency, build-free vanilla JS + Canvas 2D runtime core shared by desktop pet stages and 2D/2.5D action games.

## Design Rules

- **Zero external dependencies**: Pure JavaScript and standard Canvas 2D APIs.
- **No host coupling**: Never references host-specific globals, hardcoded endpoints, or browser storage directly. Assets and persistence are injected via explicit adapters.
- **Dual environment**: Runs identically in browsers (`window.PetKit`) and headless Node/Bun (`require('./web/static/pet-kit')`).

## Modules (Phase 3 Baseline)

| File | Export | Responsibility |
| --- | --- | --- |
| `pet-runtime.js` | `PetKit.Runtime` | Archetype defaults (`shoto`/`rushdown`/`heavy`), chroma keying (`keyMagenta`), frame detection, v1/v2/v3 character profile resolution, deterministic JS `SpriteClock`, and adapter-driven LRU asset loader |
| `actor-world.js` | `PetKit.ActorWorld` | Unified 3-axis `(x, y, z)` lightweight physics & anti-overlap solver supporting `ground`, `free2d`, `side2d`, and `belt25d` modes |
| `render2d.js` | `PetKit.Render2D` | Canvas 2D bottom-center aligned sprite frame drawing (with facing flip, DPR scaling, squash/stretch, hit flash) and height-aware procedural ground shadows |
| `ai-brain.js` | `PetKit.AiBrain` | Zero-token social behavior controller (`ground`/`free2d`), bounded `MemoryManager` (`<= 16 KiB` + async LLM compaction & fallback + reset epoch guard), and token-guarded `SocialOrchestrator` |
| `index.js` | `PetKit` | Aggregated entrypoint exporting `{ VERSION, Runtime, ActorWorld, Render2D, AiBrain }` |

## Browser Usage

Load scripts in order before host glue code:

```html
<script src="/pet-kit/pet-runtime.js"></script>
<script src="/pet-kit/actor-world.js"></script>
<script src="/pet-kit/render2d.js"></script>
<script src="/pet-kit/ai-brain.js"></script>
<script src="/pet-kit/index.js"></script>
```

## Headless Node / Bun Usage

```js
const PetKit = require('./web/static/pet-kit');
const profile = PetKit.Runtime.resolveCharacterProfile(manifest, { archetype: 'shoto' });
const clock = PetKit.Runtime.createSpriteClock(profile);
const world = PetKit.ActorWorld.createWorld({ mode: 'ground', bounds: { minX: 0, maxX: 800, minY: 0, maxY: 600 } });
```

## Adapter Injection

`Runtime.createAssetLoader(adapter)` accepts:

- `resolveUrl(petId, fileName) => string`
- `loadImage(url) => Promise<HTMLImageElement | ImageBitmap | Canvas>`
- Optional: `createCanvas(w, h)`, `createImageBitmap`, `revokeObjectURL`, `maxEntries`, `keyChroma`
