// ===================== pet-kit / index.js =====================
// Aggregated entrypoint for @tinylab/pet-kit (Browser global + CommonJS).
(function (root, factory) {
  var api = factory(root);
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  }
  if (root) {
    root.PetKit = api;
  }
})(typeof window !== 'undefined' ? window : (typeof globalThis !== 'undefined' ? globalThis : this), function (root) {
  'use strict';

  var isCJS = typeof module === 'object' && module.exports && typeof require === 'function';
  var existing = (root && root.PetKit) || {};

  var Runtime = existing.Runtime || (isCJS ? require('./pet-runtime.js') : null);
  var ActorWorld = existing.ActorWorld || (isCJS ? require('./actor-world.js') : null);
  var Render2D = existing.Render2D || (isCJS ? require('./render2d.js') : null);
  var AiBrain = existing.AiBrain || (isCJS ? require('./ai-brain.js') : null);
  var InputCore = existing.InputCore || (isCJS ? require('./input-core.js') : null);
  var CombatCore = existing.CombatCore || (isCJS ? require('./combat-core.js') : null);

  return {
    VERSION: '0.3.0',
    Runtime: Runtime,
    ActorWorld: ActorWorld,
    Render2D: Render2D,
    AiBrain: AiBrain,
    InputCore: InputCore,
    CombatCore: CombatCore
  };
});
