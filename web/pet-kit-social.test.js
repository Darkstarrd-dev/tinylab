// web/pet-kit-social.test.js — Zero-DOM headless tests for pet-kit/ai-brain.js
// Covers SocialBehavior (ground/free2d patrol, encounter, anti-overlap with ActorWorld),
// MemoryManager (affinity clamping, labels, 16 KiB limit, async LLM compaction,
// fallback degradation, reset epoch guard), and SocialOrchestrator (all 5 token
// burn guards, mutex, abort/error lock release, emotion tags, bidirectional memory).
'use strict';

const assert = require('assert');
const PetKit = require('./static/pet-kit');

const { ActorWorld, AiBrain } = PetKit;

assert.ok(AiBrain, 'PetKit.AiBrain must be exported from web/static/pet-kit/index.js');

function createMemoryStoreFake() {
  const db = new Map();
  let saveCalls = 0;
  let resetCalls = 0;
  return {
    async load(id) {
      const hit = db.get(id);
      return hit ? JSON.parse(JSON.stringify(hit)) : {
        version: 1, instanceId: id, relations: {}, longTermNotes: [], recentMemories: [], lastCompactedAt: 0, updatedAt: 0
      };
    },
    async save(id, doc) {
      saveCalls++;
      const copy = JSON.parse(JSON.stringify(doc));
      db.set(id, copy);
      return copy;
    },
    async reset(id) {
      resetCalls++;
      const empty = {
        version: 1, instanceId: id, relations: {}, longTermNotes: [], recentMemories: [], lastCompactedAt: 0, updatedAt: 0
      };
      db.set(id, empty);
      return JSON.parse(JSON.stringify(empty));
    },
    peek(id) { return db.get(id) ? JSON.parse(JSON.stringify(db.get(id))) : null; },
    stats() { return { saveCalls, resetCalls }; }
  };
}

let failures = 0;
async function check(name, fn) {
  try {
    await fn();
    console.log('  ok  ' + name);
  } catch (err) {
    failures++;
    console.error('FAIL  ' + name + ': ' + (err && err.stack || err));
  }
}

(async () => {
  console.log('pet-kit/ai-brain.js headless behavioral tests:');

  await check('exports complete PetKit namespace with AiBrain', async () => {
    assert.ok(PetKit.Runtime && PetKit.ActorWorld && PetKit.Render2D && PetKit.AiBrain);
    assert.strictEqual(typeof AiBrain.createSocialBehavior, 'function');
    assert.strictEqual(typeof AiBrain.createMemoryManager, 'function');
    assert.strictEqual(typeof AiBrain.createSocialOrchestrator, 'function');
  });

  await check('SocialBehavior ground mode approaches peer, emits onEncounter, and ActorWorld prevents overlap', async () => {
    const encounters = [];
    let now = 10000;
    const world = ActorWorld.createWorld({
      mode: 'ground',
      bounds: { minX: 0, maxX: 800, minY: 0, maxY: 600, minZ: 0, maxZ: 0 }
    });
    world.addActor({ id: 'a', x: 200, y: 0, halfW: 40, height: 120 });
    world.addActor({ id: 'b', x: 420, y: 0, halfW: 40, height: 120 });

    const behavior = AiBrain.createSocialBehavior({
      viewRadius: 300,
      encounterRadius: 120,
      encounterCooldownMs: 30000,
      now: () => now,
      rng: () => 0.3,
      onEncounter(a, b, meta) { encounters.push({ a: a.id, b: b.id, mode: meta.mode }); }
    });

    const profiles = {
      a: { traits: { liveliness: 0.8, sociability: 0.9, caution: 0.2 } },
      b: { traits: { liveliness: 0.8, sociability: 0.9, caution: 0.2 } }
    };

    for (let i = 0; i < 180; i++) {
      now += 16;
      behavior.step(1 / 60, world, profiles, {});
      world.step(1 / 60);
      const actA = world.getActor('a');
      const actB = world.getActor('b');
      assert.ok(Number.isFinite(actA.x) && Number.isFinite(actB.x), 'no NaN coordinates');
      assert.ok(Math.abs(actB.x - actA.x) >= actA.halfW + actB.halfW - 1e-3, 'ground pushbox never overlaps');
      if (encounters.length === 1) break;
    }
    assert.strictEqual(encounters.length, 1, 'encounter emitted once within cooldown');
    assert.strictEqual(encounters[0].mode, 'ground');
    assert.strictEqual(behavior.getState('a').state, 'greet');
  });

  await check('SocialBehavior free2d mode respects assistant_busy and pinned drag, emits encounter without overlap', async () => {
    const encounters = [];
    let now = 50000;
    const world = ActorWorld.createWorld({
      mode: 'free2d',
      bounds: { minX: 0, maxX: 800, minY: 0, maxY: 600, minZ: 100, maxZ: 600 }
    });
    world.addActor({ id: 'p1', x: 200, y: 0, z: 200, halfW: 36, zHalf: 30, height: 100 });
    world.addActor({ id: 'p2', x: 340, y: 0, z: 320, halfW: 36, zHalf: 30, height: 100 });

    const behavior = AiBrain.createSocialBehavior({
      viewRadius: 300,
      encounterRadius: 110,
      now: () => now,
      rng: () => 0.4,
      onEncounter(a, b, meta) { encounters.push({ a: a.id, b: b.id, mode: meta.mode }); }
    });

    // When p1 is assistant_busy and p2 is dragging, neither should autonomously wander or encounter
    const blocked = behavior.step(1 / 60, world, {}, {
      p1: { activeRuns: 1, baseAnimation: 'running' },
      p2: { dragging: true }
    });
    assert.strictEqual(blocked.p1.state, 'assistant_busy');
    assert.strictEqual(blocked.p2.state, 'dragging');
    assert.strictEqual(encounters.length, 0);

    // Release both -> they approach and greet in free2d with elliptical separation
    for (let i = 0; i < 180; i++) {
      now += 16;
      behavior.step(1 / 60, world, {
        p1: { traits: { liveliness: 0.9, sociability: 0.95 } },
        p2: { traits: { liveliness: 0.9, sociability: 0.95 } }
      }, {});
      world.step(1 / 60);
      const a = world.getActor('p1');
      const b = world.getActor('p2');
      const u = (b.x - a.x) / (a.halfW + b.halfW);
      const v = (b.z - a.z) / (a.zHalf + b.zHalf);
      assert.ok(u * u + v * v >= 1 - 1e-2, 'free2d elliptical separation maintained');
    }
    assert.strictEqual(encounters.length, 1);
    assert.strictEqual(encounters[0].mode, 'free2d');
  });

  await check('MemoryManager clamps affinity [-100,100], maps labels, enforces <=16KiB, compacts via LLM & falls back on error', async () => {
    const store = createMemoryStoreFake();
    let llmCalls = 0;
    let shouldFailLLM = false;
    const llm = {
      async complete() {
        llmCalls++;
        if (shouldFailLLM) throw new Error('network down');
        return '["两人喜欢聊像素游戏","一起研究过代码优化"]';
      }
    };
    const mm = AiBrain.createMemoryManager(store, llm, { compactAt: 6, keepRecent: 3, now: () => 1000 });

    assert.strictEqual(AiBrain.relationLabelForAffinity(80), '挚友');
    assert.strictEqual(AiBrain.relationLabelForAffinity(30), '好友');
    assert.strictEqual(AiBrain.relationLabelForAffinity(0), '熟人');
    assert.strictEqual(AiBrain.relationLabelForAffinity(-35), '损友');
    assert.strictEqual(AiBrain.relationLabelForAffinity(-85), '劲敌');

    await mm.applyInteraction('a', { peerId: 'b', peerName: 'Neko', summary: '初次见面', relationDelta: 150, model: 'm1' });
    let doc = await mm.get('a');
    assert.strictEqual(doc.relations.b.affinity, 100, 'affinity clamped at +100');
    assert.strictEqual(doc.relations.b.label, '挚友');

    await mm.applyInteraction('a', { peerId: 'c', peerName: 'Bot', summary: '拌嘴了', relationDelta: -250, model: 'm1' });
    doc = await mm.get('a');
    assert.strictEqual(doc.relations.c.affinity, -100, 'affinity clamped at -100');
    assert.strictEqual(doc.relations.c.label, '劲敌');

    // Fill up to compactAt=6 -> triggers async LLM compaction
    for (let i = 0; i < 4; i++) {
      await mm.applyInteraction('a', {
        peerId: 'b',
        peerName: 'Neko',
        summary: '回忆条目 #' + i + ' ' + '长文本'.repeat(40),
        relationDelta: -1,
        model: 'm1',
        compactAt: 6
      });
    }
    await mm.waitForCompaction('a');
    assert.ok(llmCalls >= 1, 'compaction invoked LLM');
    doc = await mm.get('a');
    assert.ok(doc.longTermNotes.length > 0 && doc.longTermNotes.length <= 5, 'longTermNotes compacted <= 5');
    assert.ok(doc.recentMemories.length <= 3, 'kept latest 3 recent memories');
    assert.ok(doc.lastCompactedAt > 0, 'lastCompactedAt recorded');
    assert.ok(AiBrain.utf8ByteLength(JSON.stringify(doc)) <= AiBrain.MAX_MEMORY_BYTES, 'memory stays <= 16 KiB');

    // Verify graceful fallback when LLM fails
    shouldFailLLM = true;
    for (let i = 0; i < 5; i++) {
      await mm.applyInteraction('a', {
        peerId: 'b',
        peerName: 'Neko',
        summary: '降级测试 #' + i,
        relationDelta: 1,
        model: 'm1',
        compactAt: 6
      });
    }
    await mm.waitForCompaction('a');
    doc = await mm.get('a');
    assert.ok(doc.longTermNotes.length <= 5, 'fallback keeps <= 5 notes');
    assert.ok(AiBrain.utf8ByteLength(JSON.stringify(doc)) <= AiBrain.MAX_MEMORY_BYTES, 'fallback stays <= 16 KiB');

    // Verify reset clears cache & persists empty file
    const cleared = await mm.reset('a');
    assert.deepStrictEqual(cleared.relations, {});
    assert.deepStrictEqual(cleared.longTermNotes, []);
    assert.deepStrictEqual(cleared.recentMemories, []);
    assert.strictEqual(store.stats().resetCalls, 1);

    // Oversized manual payload trimmed strictly <= 16 KiB
    const huge = [];
    for (let i = 0; i < 40; i++) {
      huge.push({ id: 'h-' + i, peerId: 'b', peerName: 'Neko', summary: '中'.repeat(180), createdAt: i });
    }
    await store.save('over', { version: 1, instanceId: 'over', relations: {}, longTermNotes: ['N'.repeat(80)], recentMemories: huge, updatedAt: 1 });
    mm.invalidate('over');
    const trimmed = await mm.get('over');
    assert.ok(AiBrain.utf8ByteLength(JSON.stringify(trimmed)) <= AiBrain.MAX_MEMORY_BYTES, 'oversized doc trimmed <= 16 KiB');
  });

  await check('MemoryManager reset and invalidate epoch discard stale in-flight compaction results', async () => {
    const store = createMemoryStoreFake();
    let resolveLLM;
    const llm = {
      complete() {
        return new Promise((resolve) => { resolveLLM = resolve; });
      }
    };
    const mm = AiBrain.createMemoryManager(store, llm, { compactAt: 6, keepRecent: 3 });
    for (let i = 0; i < 6; i++) {
      await mm.applyInteraction('x', { peerId: 'y', peerName: 'Y', summary: 's' + i, relationDelta: 1, model: 'm1', compactAt: 6 });
    }
    const pending = mm.waitForCompaction('x');
    await mm.reset('x');
    resolveLLM('["不该复活的旧要点"]');
    await pending;
    const after = await mm.get('x');
    assert.deepStrictEqual(after.longTermNotes, [], 'stale compaction must not overwrite reset memory');
    assert.deepStrictEqual(after.recentMemories, [], 'reset recentMemories stays empty');

    // Verify invalidate() alone (used by host resetMemoryCache) also bumps epoch & discards in-flight compaction
    let resolveLLM2;
    const mm2 = AiBrain.createMemoryManager(store, {
      complete: () => new Promise((r) => { resolveLLM2 = r; })
    }, { compactAt: 6, keepRecent: 3 });
    for (let i = 0; i < 6; i++) {
      await mm2.applyInteraction('z', { peerId: 'y', peerName: 'Y', summary: 'sz' + i, relationDelta: 1, model: 'm1', compactAt: 6 });
    }
    const pending2 = mm2.waitForCompaction('z');
    mm2.invalidate('z');
    await store.reset('z');
    resolveLLM2('["invalidate后不该复活"]');
    await pending2;
    const afterInv = await mm2.get('z');
    assert.deepStrictEqual(afterInv.longTermNotes, [], 'invalidate must bump epoch to discard stale compaction');
    assert.deepStrictEqual(afterInv.recentMemories, [], 'memory stays empty after invalidate + external reset');
  });

  await check('SocialOrchestrator enforces all 5 token guards, mutex, abort/error lock release, and updates both memories', async () => {
    const store = createMemoryStoreFake();
    let llmCalls = 0;
    let now = 100000;
    let visible = true;
    let cfg = { autonomousEnabled: false, cooldownSec: 60, maxTurns: 3, memoryCompactAt: 12 };
    let failNext = false;
    const bubbles = [];
    const dialogueEvents = [];

    const llm = {
      async complete({ messages }) {
        llmCalls++;
        if (failNext) throw new Error('boom');
        const sys = messages[0].content || '';
        if (sys.includes('社交总结器')) {
          return '{"summary":"两人愉快地聊了天气。","deltaA":5,"deltaB":3}';
        }
        return '[happy] 今天天气真不错呀！';
      }
    };

    const mm = AiBrain.createMemoryManager(store, llm, { now: () => now });
    const pets = [
      { id: 'pet-a', name: 'A', enabled: true, model: 'm-a', personaPrompt: '活泼', traits: { sociability: 0.9 } },
      { id: 'pet-b', name: 'B', enabled: true, model: 'm-b', personaPrompt: '温和', traits: { sociability: 0.8 } }
    ];

    const orch = AiBrain.createSocialOrchestrator({
      getConfig: () => cfg,
      getActivePets: () => pets,
      isVisible: () => visible,
      memoryManager: mm,
      llmAdapter: llm,
      now: () => now,
      turnDelayMs: 0,
      maxSessionsPerHour: 2,
      onBubble: (id, payload) => bubbles.push({ id, payload }),
      onDialogueStateChange: (pair, active) => dialogueEvents.push({ pair, active })
    });

    // Guard 1: default autonomousEnabled=false -> zero LLM calls
    let res = await orch.tick();
    assert.strictEqual(res.ok, false);
    assert.strictEqual(res.reason, 'autonomous_disabled');
    assert.strictEqual(llmCalls, 0);

    // Guard 2: hidden -> skipped
    cfg.autonomousEnabled = true;
    visible = false;
    res = await orch.tick();
    assert.strictEqual(res.reason, 'hidden');
    assert.strictEqual(llmCalls, 0);

    // Happy path autonomous run (3 turns + 1 summary = 4 LLM calls)
    visible = true;
    res = await orch.tick(['pet-a', 'pet-b']);
    assert.strictEqual(res.ok, true);
    assert.strictEqual(res.turns, 3);
    assert.strictEqual(bubbles.length, 3);
    assert.strictEqual(bubbles[0].payload.emotion, 'happy');
    assert.strictEqual(bubbles[0].payload.text, '今天天气真不错呀！');
    assert.strictEqual(llmCalls, 4);
    assert.strictEqual(orch.isInFlight(), false);

    // Both memories updated with correct deltas
    const memA = await mm.get('pet-a');
    const memB = await mm.get('pet-b');
    assert.strictEqual(memA.relations['pet-b'].affinity, 5);
    assert.strictEqual(memB.relations['pet-a'].affinity, 3);

    // Guard 3: cooldown prevents immediate retry
    now += 10000; // only 10s < 60s
    res = await orch.tick();
    assert.strictEqual(res.reason, 'cooldown');
    assert.strictEqual(llmCalls, 4);

    // Advance past cooldown -> 2nd autonomous run succeeds (reaches hourly cap = 2)
    now += 60000;
    res = await orch.tick();
    assert.strictEqual(res.ok, true);

    // Guard 4: hourly budget exceeded
    now += 120000;
    res = await orch.tick();
    assert.strictEqual(res.reason, 'hourly_budget');

    // Manual trigger bypasses autonomousEnabled & cooldown & budget, but validates model presence
    cfg.autonomousEnabled = false;
    const missing = await orch.runConversation(pets[0], { id: 'pet-c', name: 'C', enabled: true, model: '' }, { manual: true });
    assert.strictEqual(missing.ok, false);
    assert.strictEqual(missing.reason, 'missing_model');

    // Guard 5: mutex blocks concurrent re-entry, and error releases inFlight lock cleanly
    failNext = true;
    const errRun = await orch.runConversation(pets[0], pets[1], { manual: true, maxTurns: 2 });
    assert.strictEqual(errRun.ok, false);
    assert.strictEqual(errRun.reason, 'llm_error');
    assert.strictEqual(orch.isInFlight(), false, 'inFlight mutex released after error');

    failNext = false;
    let releaseSlow;
    const slowOrch = AiBrain.createSocialOrchestrator({
      getConfig: () => ({ autonomousEnabled: true, cooldownSec: 30, maxTurns: 2 }),
      getActivePets: () => pets,
      isVisible: () => true,
      memoryManager: mm,
      turnDelayMs: 0,
      llmAdapter: {
        complete: () => new Promise((r) => { releaseSlow = r; })
      }
    });
    const p1 = slowOrch.runConversation(pets[0], pets[1], { manual: true });
    assert.strictEqual(slowOrch.isInFlight(), true);
    const p2 = await slowOrch.runConversation(pets[0], pets[1], { manual: true });
    assert.strictEqual(p2.reason, 'busy', 'concurrent run rejected by mutex');
    await new Promise((r) => setImmediate(r));
    slowOrch.abort();
    if (typeof releaseSlow === 'function') releaseSlow('[talk] 你好');
    const r1 = await p1;
    assert.strictEqual(r1.ok, false);
    assert.strictEqual(slowOrch.isInFlight(), false, 'inFlight released after abort');
  });

  if (failures > 0) {
    console.error('\n' + failures + ' check(s) FAILED');
    process.exit(1);
  }
  console.log('\nall pet-kit/ai-brain.js checks passed');
})();
