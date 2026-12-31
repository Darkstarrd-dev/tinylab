// ===================== PetBeatEmUp — 2.5D 清版横版闯关演示 =====================
// 原生基于 TinyLab 解耦内核 host.petKit 驱动：
//   - 3 个锁屏波次区域（~3200px 卷轴）+ 多性格/外观 Pet 杂兵 + 双阶段 Boss 战
//   - 复用 Runtime / ActorWorld(belt25d) / InputCore / CombatCore / AiBrain / Render2D
//   - 支持键盘 P1 与多手柄热插拔、完整街机搓招 + 一键快捷必杀（E / 手柄 RB）
//   - 结算展示综合评分并经 host.saveState / host.loadState 持久化历史最高分（失败不阻塞游玩）
//   - 严格通过 { dispose() } 释放全部 rAF、输入监听器、定时器、缓存与 DOM
(function () {
  'use strict';

  var GAME_ID = 'PetBeatEmUp';
  var FIXED_DT = 1 / 60;
  var MAX_FRAME_DT = 0.1;
  var MAX_DPR = 2;
  var STAGE_WIDTH = 3200;
  var VIEW_WIDTH = 1280;
  var MIN_Z = 0;
  var MAX_Z = 180;

  function el(tag, className, text) {
    var node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined && text !== null) node.textContent = String(text);
    return node;
  }

  function injectStyleOnce(container) {
    var st = document.createElement('style');
    st.textContent = [
      '.pbu-root{position:relative;width:100%;height:100%;min-height:360px;overflow:hidden;background:#070b18;color:#e2e8f0;font-family:system-ui,-apple-system,sans-serif;user-select:none;display:flex;flex-direction:column;}',
      '.pbu-topbar{display:flex;flex-wrap:wrap;align-items:center;gap:6px;padding:6px 10px;background:rgba(10,14,26,0.94);border-bottom:1px solid rgba(255,255,255,0.12);font-size:12px;z-index:4;}',
      '.pbu-group{display:flex;align-items:center;gap:4px;}',
      '.pbu-label{color:#94a3b8;font-size:11px;white-space:nowrap;}',
      '.pbu-select,.pbu-btn{background:#161e34;color:#e2e8f0;border:1px solid rgba(255,255,255,0.18);border-radius:4px;padding:3px 7px;font-size:11px;cursor:pointer;line-height:1.3;}',
      '.pbu-select{max-width:168px;}',
      '.pbu-btn:hover{background:#222e4e;border-color:#38bdf8;}',
      '.pbu-btn.is-on{background:#0c4a6e;border-color:#38bdf8;color:#e0f2fe;}',
      '.pbu-btn.is-primary{background:#1d4ed8;border-color:#60a5fa;color:#fff;font-weight:600;}',
      '.pbu-btn.is-primary:hover{background:#2563eb;}',
      '.pbu-spacer{flex:1 1 auto;}',
      '.pbu-best{color:#fde68a;font-family:monospace;font-size:11px;font-weight:700;}',
      '.pbu-stage-wrap{position:relative;flex:1 1 auto;min-height:260px;overflow:hidden;}',
      '.pbu-canvas{display:block;width:100%;height:100%;}',
      '.pbu-footer{padding:4px 10px;background:rgba(10,14,26,0.9);border-top:1px solid rgba(255,255,255,0.1);font-size:11px;color:#94a3b8;display:flex;justify-content:space-between;gap:8px;}',
      '.pbu-callout{position:absolute;top:70px;left:50%;transform:translateX(-50%);padding:6px 14px;border-radius:999px;background:rgba(15,23,42,0.92);border:1px solid rgba(250,204,21,0.75);color:#fef08a;font-size:12px;font-weight:700;pointer-events:none;z-index:6;opacity:0;transition:opacity 0.2s;}',
      '.pbu-callout.is-visible{opacity:1;}',
      '.pbu-overlay{position:absolute;inset:0;display:flex;align-items:center;justify-content:center;background:rgba(4,8,18,0.74);z-index:10;padding:16px;}',
      '.pbu-card{width:min(420px,94%);background:#0f172a;border:1px solid rgba(255,255,255,0.22);border-radius:10px;padding:18px;text-align:center;box-shadow:0 16px 40px rgba(0,0,0,0.65);}',
      '.pbu-card h3{margin:0 0 8px;font-size:22px;color:#ffd166;}',
      '.pbu-card p{margin:4px 0;font-size:13px;color:#cbd5e1;}',
      '.pbu-card .pbu-score{font-size:28px;font-weight:800;font-family:monospace;color:#38bdf8;margin:10px 0;}',
      '.pbu-card .pbu-actions{margin-top:14px;display:flex;justify-content:center;gap:10px;}'
    ].join('\n');
    container.appendChild(st);
  }

  var DEFAULT_BUILTIN_ID = 'builtin-neko-ojousama';
  var DEFAULT_BUILTIN_FILE = 'spritesheet.webp';
  var DEFAULT_BUILTIN_URL = '/api/pet/assets/' + DEFAULT_BUILTIN_ID + '/' + DEFAULT_BUILTIN_FILE;

  function cloneManifestSafe(m) {
    try { return JSON.parse(JSON.stringify(m || {})); } catch (_) { return {}; }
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

  function makePaletteVariant(baseEntry, variantId, label, archetype, paletteFilter, rageLine) {
    var baseArch = (baseEntry.manifest && baseEntry.manifest.combat && baseEntry.manifest.combat.archetype) || baseEntry.archetype || '';
    var manifest = cloneManifestSafe(baseEntry.manifest || {});
    manifest.id = baseEntry.petId || DEFAULT_BUILTIN_ID;
    manifest.displayName = label;
    manifest.persona = Object.assign({}, manifest.persona || {}, { defaultName: label });
    if (rageLine) {
      manifest.persona.dialogueHooks = Object.assign({}, manifest.persona.dialogueHooks || {}, { rage: rageLine });
    }
    manifest.combat = Object.assign({}, manifest.combat || {}, { archetype: archetype });
    stripBaseArchetypeDefaults(manifest, baseArch, archetype);
    return {
      key: (baseEntry.key || DEFAULT_BUILTIN_ID) + ':' + variantId,
      petId: baseEntry.petId || DEFAULT_BUILTIN_ID,
      fileName: baseEntry.fileName || '',
      sheets: baseEntry.sheets || null,
      label: label,
      archetype: archetype,
      paletteFilter: paletteFilter,
      url: baseEntry.url || DEFAULT_BUILTIN_URL,
      isSingleImage: !!baseEntry.isSingleImage,
      manifest: manifest,
      overrides: { combatArchetype: archetype }
    };
  }

  function buildFallbackRoster() {
    var base = {
      key: DEFAULT_BUILTIN_ID,
      petId: DEFAULT_BUILTIN_ID,
      fileName: DEFAULT_BUILTIN_FILE,
      sheets: null,
      label: 'Neko Ojousama (Shoto)',
      archetype: 'shoto',
      paletteFilter: '',
      url: DEFAULT_BUILTIN_URL,
      isSingleImage: true,
      manifest: { id: DEFAULT_BUILTIN_ID, displayName: 'Neko Ojousama', combat: { archetype: 'shoto' } },
      overrides: {}
    };
    return [
      base,
      makePaletteVariant(base, 'noir', 'Noir Ojousama (Rushdown)', 'rushdown', 'hue-rotate(195deg) saturate(0.85) brightness(0.92)'),
      makePaletteVariant(base, 'crimson', 'Crimson Ojousama (Heavy)', 'heavy', 'hue-rotate(-32deg) saturate(1.35) brightness(0.90) contrast(1.06)', '呵呵，现在可要认真起来了——绯红玫瑰风暴！')
    ];
  }

  function buildBrawlerKeyMap(inputCore, ctrlType) {
    var base = inputCore.DEFAULT_KEY_MAPS[ctrlType] || inputCore.DEFAULT_KEY_MAPS['keyboard-p1'];
    var out = {};
    var keys = Object.keys(base);
    for (var i = 0; i < keys.length; i++) {
      out[keys[i]] = base[keys[i]].slice();
    }
    if (ctrlType === 'gamepad') {
      out.JUMP = [6];     // LT
      out.QUICK_SP = [5]; // RB 一键快捷必杀
    } else {
      out.JUMP = ['Space'];
      out.QUICK_SP = ['KeyE'];
    }
    return out;
  }

  function pickEnemyRosterItem(roster, playerKey, preferArchetype, offset) {
    var candidates = roster.filter(function (r) { return r.key !== playerKey; });
    if (candidates.length === 0) candidates = roster;
    var byArch = candidates.filter(function (r) { return r.archetype === preferArchetype; });
    if (byArch.length > 0) return byArch[offset % byArch.length];
    return candidates[offset % candidates.length];
  }

  function computeClearRating(state) {
    var elapsedSec = Math.max(1, (state.frame || 0) / 60);
    var hpBonus = state.player ? Math.round(state.player.hp * 1.2) : 0;
    var comboBonus = Math.round((state.maxCombo || 0) * 180);
    var timeBonus = Math.max(0, Math.round(Math.max(0, 180 - elapsedSec) * 15));
    var total = Math.round((state.score || 0) + hpBonus + comboBonus + timeBonus);
    var rank = total >= 10000 ? 'S' : (total >= 7500 ? 'A' : (total >= 5000 ? 'B' : 'C'));
    return { elapsedSec: elapsedSec, hpBonus: hpBonus, comboBonus: comboBonus, timeBonus: timeBonus, total: total, rank: rank };
  }

  window.TRGames.register({
    id: GAME_ID,
    title: 'Pet Beat \'em Up — 2.5D 清版横版闯关',
    launch: function (host) {
      var pk = host && host.petKit;
      var container = host && host.container;
      if (!container) throw new Error('PetBeatEmUp: missing host.container');
      container.innerHTML = '';

      if (!pk || !pk.Runtime || !pk.Render2D || !pk.AiBrain || !pk.InputCore || !pk.CombatCore) {
        container.appendChild(el('div', '', 'PetKit 内核未加载（需确保 /pet-kit/index.js 已加载）'));
        return { dispose: function () { container.innerHTML = ''; } };
      }

      var Runtime = pk.Runtime;
      var Render2D = pk.Render2D;
      var AiBrain = pk.AiBrain;
      var InputCore = pk.InputCore;
      var CombatCore = pk.CombatCore;

      injectStyleOnce(container);

      var root = el('div', 'pbu-root');
      var topbar = el('div', 'pbu-topbar');
      var stageWrap = el('div', 'pbu-stage-wrap');
      var canvas = el('canvas', 'pbu-canvas');
      var callout = el('div', 'pbu-callout');
      var footer = el('div', 'pbu-footer');
      footer.appendChild(el('span', '', '移动: WASD / 摇杆 · 跳跃: Space / LT · 攻击: U/I/J/K · 快捷必杀: E / RB · 搓招: 236+P / 623+P / 214+K'));
      var statusHint = el('span', '', 'Zone 1/3');
      footer.appendChild(statusHint);

      stageWrap.appendChild(canvas);
      stageWrap.appendChild(callout);
      root.appendChild(topbar);
      root.appendChild(stageWrap);
      root.appendChild(footer);
      container.appendChild(root);

      var ctx = canvas.getContext('2d');
      var disposed = false;
      var rafId = 0;
      var lastTs = 0;
      var accumulator = 0;
      var timeSec = 0;

      var roster = buildFallbackRoster();
      var heroChoice = roster[0].key;
      var ctrlChoice = 'keyboard-p1';
      var showInputHistory = false;
      var showBoxes = false;
      var bestScore = 0;
      var bestRank = '—';

      var inputDevice = null;
      var enemyAI = null;
      var session = null;
      var fx = Render2D.createFxSystem();
      var actorAssets = new Map();
      var actorClocks = new Map();
      var actorMeta = new Map();
      var overlayEl = null;
      var calloutTimer = 0;
      var resultShown = false;

      var assetLoader = Runtime.createAssetLoader({
        maxEntries: 24,
        keyChroma: true,
        resolveUrl: function (petId, fileName) {
          if (fileName && (fileName.indexOf('/') === 0 || fileName.indexOf('http') === 0)) {
            return fileName;
          }
          if (typeof host.petAssetUrl === 'function') {
            return host.petAssetUrl(petId, fileName);
          }
          return '/pet/' + encodeURIComponent(fileName);
        },
        loadImage: function (url) {
          return new Promise(function (resolve, reject) {
            var img = new Image();
            img.onload = function () { resolve(img); };
            img.onerror = function () { reject(new Error('image load failed: ' + url)); };
            img.src = url;
          });
        }
      });

      function showCallout(text, durationMs) {
        if (!callout || !text) return;
        callout.textContent = String(text);
        callout.classList.add('is-visible');
        if (calloutTimer) clearTimeout(calloutTimer);
        calloutTimer = setTimeout(function () {
          calloutTimer = 0;
          if (!disposed) callout.classList.remove('is-visible');
        }, durationMs || 2400);
      }

      function clearOverlay() {
        if (overlayEl && overlayEl.parentNode) {
          overlayEl.parentNode.removeChild(overlayEl);
        }
        overlayEl = null;
      }

      function findRosterItem(key) {
        for (var i = 0; i < roster.length; i++) {
          if (roster[i].key === key) return roster[i];
        }
        return roster[0];
      }

      function loadRosterAsset(item) {
        if (!item) return Promise.resolve(null);
        var paletteFilter = item.paletteFilter || '';
        var url = item.url || '';
        var isSvg = url && url.toLowerCase().indexOf('.svg') >= 0;
        if (item.isSingleImage || isSvg) {
          if (!url) return Promise.resolve(null);
          return new Promise(function (resolve) {
            var img = new Image();
            img.onload = function () {
              var entry = {
                source: img,
                width: img.naturalWidth || img.width || 128,
                height: img.naturalHeight || img.height || 128
              };
              resolve({ isSingleImage: true, source: img, width: entry.width, height: entry.height, primary: entry, sheets: {}, paletteFilter: paletteFilter });
            };
            img.onerror = function () { resolve(null); };
            img.src = url;
          });
        }

        var spriteMeta = (item.manifest && item.manifest.sprite) || null;
        var sheetsMeta = item.sheets || (spriteMeta && spriteMeta.sheets) || {};
        var defaultSheet = (spriteMeta && spriteMeta.defaultSheet) || '';
        var sheetKeys = Object.keys(sheetsMeta);
        var primaryFile = item.fileName || (Runtime.resolveSheetFileName ? Runtime.resolveSheetFileName({ sheets: sheetsMeta, defaultSheet: defaultSheet }) : '') || url;
        var pendingByFile = {};
        var sheetFileMap = {};

        function queueFile(fileName) {
          if (!fileName || pendingByFile[fileName]) return;
          pendingByFile[fileName] = assetLoader.load(item.petId, fileName).then(function (entry) {
            return { source: entry.source, width: entry.width, height: entry.height };
          }).catch(function () { return null; });
        }

        if (primaryFile) queueFile(primaryFile);
        for (var i = 0; i < sheetKeys.length; i++) {
          var sk = sheetKeys[i];
          var sf = Runtime.resolveSheetFileName
            ? Runtime.resolveSheetFileName({ sheets: sheetsMeta }, sk)
            : String((sheetsMeta[sk] && (sheetsMeta[sk].fileName || sheetsMeta[sk].path)) || '');
          if (sf) {
            sheetFileMap[sk] = sf;
            queueFile(sf);
          }
        }

        var fileNames = Object.keys(pendingByFile);
        if (fileNames.length === 0) return Promise.resolve(null);

        return Promise.all(fileNames.map(function (fn) {
          return pendingByFile[fn].then(function (entry) { return { fileName: fn, entry: entry }; });
        })).then(function (results) {
          var loadedByFile = {};
          var firstLoaded = null;
          for (var r = 0; r < results.length; r++) {
            if (results[r].entry) {
              loadedByFile[results[r].fileName] = results[r].entry;
              if (!firstLoaded) firstLoaded = results[r].entry;
            }
          }
          var primaryEntry = (primaryFile && loadedByFile[primaryFile]) || firstLoaded;
          if (!primaryEntry) return null;
          var loadedSheets = {};
          for (var k = 0; k < sheetKeys.length; k++) {
            var key = sheetKeys[k];
            var mapped = sheetFileMap[key];
            if (mapped && loadedByFile[mapped]) {
              loadedSheets[key] = loadedByFile[mapped];
            } else {
              loadedSheets[key] = primaryEntry;
            }
          }
          return {
            isSingleImage: false,
            source: primaryEntry.source,
            width: primaryEntry.width,
            height: primaryEntry.height,
            primary: primaryEntry,
            sheets: loadedSheets,
            paletteFilter: paletteFilter
          };
        });
      }

      function ensureActorVisual(actorId, item, profile) {
        if (actorClocks.has(actorId)) return;
        var clock = Runtime.createSpriteClock(profile, { initialAnimation: 'fight-idle' });
        actorClocks.set(actorId, clock);
        actorMeta.set(actorId, { item: item, profile: profile });
        if (!item) return;

        var hasSheets = item.sheets && Object.keys(item.sheets).length > 0;
        if (!item.url && !item.fileName && !hasSheets) return;

        if (actorAssets.has(item.key)) return;
        actorAssets.set(item.key, null);
        loadRosterAsset(item).then(function (loaded) {
          if (!disposed && loaded) actorAssets.set(item.key, loaded);
        });
      }

      function buildProfileFromItem(item, archetypeOverride) {
        var ov = Object.assign({}, item.overrides || {});
        if (archetypeOverride) ov.combatArchetype = archetypeOverride;
        return Runtime.resolveCharacterProfile(item.manifest || {}, ov);
      }

      function buildZones(heroKey) {
        var gruntA = pickEnemyRosterItem(roster, heroKey, 'rushdown', 0);
        var gruntB = pickEnemyRosterItem(roster, heroKey, 'shoto', 1);
        var eliteItem = pickEnemyRosterItem(roster, heroKey, 'shoto', 2);
        var bossItem = pickEnemyRosterItem(roster, heroKey, 'heavy', 0);

        function makeEnemySpec(id, role, item, archetype, x, z, maxHp, scoreValue, dropPickup, extraName) {
          var prof = buildProfileFromItem(item, archetype);
          ensureActorVisual(id, item, prof);
          return {
            id: id,
            team: 'enemy',
            role: role,
            name: extraName || prof.displayName || id,
            profile: prof,
            x: x,
            z: z,
            facing: -1,
            maxHp: maxHp,
            hp: maxHp,
            meter: role === 'boss' ? 100 : (role === 'elite' ? 50 : 0),
            scoreValue: scoreValue,
            dropPickup: dropPickup || null
          };
        }

        return [
          {
            id: 'zone-1',
            name: '街头热身',
            triggerX: 280,
            lockMinX: 0,
            lockMaxX: 1280,
            waves: [
              {
                enemies: [
                  makeEnemySpec('z1-w1-g1', 'grunt', gruntA, 'rushdown', 880, 56, 260, 150, null, '街头小弟 A'),
                  makeEnemySpec('z1-w1-g2', 'grunt', gruntB, 'shoto', 1020, 128, 260, 150, null, '街头小弟 B')
                ]
              },
              {
                enemies: [
                  makeEnemySpec('z1-w2-g1', 'grunt', gruntB, 'shoto', 180, 88, 290, 180, { kind: 'heal', value: 260 }, '巡逻打手 C'),
                  makeEnemySpec('z1-w2-g2', 'grunt', gruntA, 'rushdown', 1090, 52, 290, 180, null, '巡逻打手 D'),
                  makeEnemySpec('z1-w2-g3', 'grunt', gruntA, 'rushdown', 1150, 146, 290, 180, null, '巡逻打手 E')
                ]
              }
            ]
          },
          {
            id: 'zone-2',
            name: '危机夹击',
            triggerX: 1320,
            lockMinX: 960,
            lockMaxX: 2240,
            waves: [
              {
                enemies: [
                  makeEnemySpec('z2-w1-g1', 'grunt', gruntA, 'rushdown', 1080, 44, 300, 180, null, '疾风突击手'),
                  makeEnemySpec('z2-w1-e1', 'elite', eliteItem, 'shoto', 2060, 96, 460, 500, { kind: 'meter', value: 65 }, '波动精英'),
                  makeEnemySpec('z2-w1-g2', 'grunt', gruntB, 'shoto', 2140, 146, 300, 180, { kind: 'heal', value: 280 }, '街区护卫')
                ],
                pickups: [
                  { kind: 'meter', x: 1620, z: 96, value: 45 }
                ]
              }
            ]
          },
          {
            id: 'zone-3',
            name: '终局 Boss 战',
            triggerX: 2260,
            lockMinX: 1920,
            lockMaxX: 3200,
            waves: [
              {
                enemies: [
                  makeEnemySpec('z3-boss', 'boss', bossItem, 'heavy', 2920, 94, 1450, 2200, { kind: 'heal', value: 300 }, '铁甲霸主 · ' + (bossItem.manifest.displayName || 'Boss')),
                  makeEnemySpec('z3-add-1', 'grunt', gruntA, 'rushdown', 2100, 44, 280, 200, null, '铁甲随从 A'),
                  makeEnemySpec('z3-add-2', 'elite', eliteItem, 'shoto', 3060, 148, 420, 520, { kind: 'meter', value: 80 }, '铁甲护法 B')
                ],
                pickups: [
                  { kind: 'heal', x: 2420, z: 36, value: 320 }
                ]
              }
            ]
          }
        ];
      }

      function rebuildDevice() {
        if (inputDevice) {
          inputDevice.destroy();
          inputDevice = null;
        }
        if (ctrlChoice.indexOf('gamepad:') === 0) {
          inputDevice = InputCore.createInputDevice({
            type: 'gamepad',
            gamepadIndex: Number(ctrlChoice.slice(8)) || 0,
            keyMap: buildBrawlerKeyMap(InputCore, 'gamepad')
          });
        } else {
          inputDevice = InputCore.createInputDevice({
            type: 'keyboard-p1',
            keyMap: buildBrawlerKeyMap(InputCore, 'keyboard-p1')
          });
        }
      }

      function saveBestIfNeeded(rating) {
        if (!rating || rating.total <= bestScore) return;
        bestScore = rating.total;
        bestRank = rating.rank;
        refreshBestBadge();
        if (typeof host.saveState === 'function') {
          try {
            Promise.resolve(host.saveState({
              bestScore: bestScore,
              bestRank: bestRank,
              showInputHistory: showInputHistory,
              showBoxes: showBoxes
            })).catch(function () {});
          } catch (_) {}
        }
      }

      function savePrefsOnly() {
        if (typeof host.saveState === 'function') {
          try {
            Promise.resolve(host.saveState({
              bestScore: bestScore,
              bestRank: bestRank,
              showInputHistory: showInputHistory,
              showBoxes: showBoxes
            })).catch(function () {});
          } catch (_) {}
        }
      }

      function showResultOverlay(victory, st) {
        clearOverlay();
        var overlay = el('div', 'pbu-overlay');
        var card = el('div', 'pbu-card');
        card.appendChild(el('h3', '', victory ? 'STAGE CLEAR!' : 'GAME OVER'));

        var rating = computeClearRating(st);
        if (victory) {
          saveBestIfNeeded(rating);
          card.appendChild(el('div', 'pbu-score', String(rating.total) + ' pts  [' + rating.rank + ']'));
          card.appendChild(el('p', '', '基础分 ' + st.score + ' · 血量奖励 +' + rating.hpBonus + ' · 连击奖励 +' + rating.comboBonus + ' · 时间奖励 +' + rating.timeBonus));
          card.appendChild(el('p', '', '最高连击: ' + st.maxCombo + ' · 通关用时: ' + rating.elapsedSec.toFixed(1) + 's · 历史最佳: ' + bestScore + ' [' + bestRank + ']'));
        } else {
          card.appendChild(el('div', 'pbu-score', String(st.score || 0) + ' pts'));
          card.appendChild(el('p', '', '击倒敌人: ' + (st.kills || 0) + ' · 最高连击: ' + (st.maxCombo || 0) + ' · 历史最佳: ' + bestScore));
        }

        var actions = el('div', 'pbu-actions');
        var retryBtn = el('button', 'pbu-btn is-primary', victory ? '再战一局' : '重新挑战');
        retryBtn.type = 'button';
        retryBtn.addEventListener('click', startRun);
        actions.appendChild(retryBtn);
        card.appendChild(actions);

        overlay.appendChild(card);
        stageWrap.appendChild(overlay);
        overlayEl = overlay;
      }

      function startRun() {
        if (disposed) return;
        clearOverlay();
        resultShown = false;
        fx.clear();
        actorClocks.clear();
        actorMeta.clear();

        var heroItem = findRosterItem(heroChoice);
        var heroProfile = buildProfileFromItem(heroItem);
        ensureActorVisual('player', heroItem, heroProfile);

        enemyAI = AiBrain.createBrawlerEnemyAI({
          maxSimultaneousAttackers: 2,
          rng: CombatCore.createMulberry32(Date.now() & 0xfffffff)
        });

        session = CombatCore.createBrawlerSession({
          stageWidth: STAGE_WIDTH,
          stageHeight: 720,
          viewWidth: VIEW_WIDTH,
          minZ: MIN_Z,
          maxZ: MAX_Z,
          quickSpecialMeterCost: 25,
          actors: [{
            id: 'player',
            team: 'player',
            role: 'hero',
            profile: heroProfile,
            x: 180,
            z: 96,
            facing: 1,
            meter: 50,
            maxHp: Math.max(1000, heroProfile.stats.maxHp)
          }],
          zones: buildZones(heroItem.key),
          seed: Date.now() & 0xfffffff
        });

        rebuildDevice();
        showCallout('前进！向右清扫 3 个街头区域！', 2200);
      }

      var bestEl, charSel, ctrlSel;

      function refreshBestBadge() {
        if (bestEl) bestEl.textContent = 'BEST: ' + bestScore + (bestRank !== '—' ? (' [' + bestRank + ']') : '');
      }

      function refreshSelects() {
        if (charSel) {
          charSel.innerHTML = '';
          roster.forEach(function (r) {
            var opt = el('option', '', r.label);
            opt.value = r.key;
            charSel.appendChild(opt);
          });
          charSel.value = roster.some(function (r) { return r.key === heroChoice; }) ? heroChoice : roster[0].key;
          heroChoice = charSel.value;
        }
        if (ctrlSel) {
          var pads = InputCore.listConnectedGamepads();
          var ctrls = [{ value: 'keyboard-p1', label: 'Keyboard (WASD+UIJK+Space/E)' }];
          pads.forEach(function (gp) {
            var shortName = gp.id.length > 16 ? (gp.id.slice(0, 16) + '…') : gp.id;
            ctrls.push({ value: 'gamepad:' + gp.index, label: 'Gamepad #' + gp.index + ' (' + shortName + ')' });
          });
          ctrlSel.innerHTML = '';
          ctrls.forEach(function (c) {
            var o = el('option', '', c.label);
            o.value = c.value;
            ctrlSel.appendChild(o);
          });
          ctrlSel.value = ctrls.some(function (c) { return c.value === ctrlChoice; }) ? ctrlChoice : ctrls[0].value;
          ctrlChoice = ctrlSel.value;
        }
      }

      function buildToolbar() {
        topbar.innerHTML = '';

        var charGroup = el('div', 'pbu-group');
        charGroup.appendChild(el('span', 'pbu-label', '角色'));
        charSel = el('select', 'pbu-select');
        charSel.addEventListener('change', function () {
          heroChoice = charSel.value;
          startRun();
        });
        charGroup.appendChild(charSel);
        topbar.appendChild(charGroup);

        var ctrlGroup = el('div', 'pbu-group');
        ctrlGroup.appendChild(el('span', 'pbu-label', '操控'));
        ctrlSel = el('select', 'pbu-select');
        ctrlSel.addEventListener('change', function () {
          ctrlChoice = ctrlSel.value;
          rebuildDevice();
        });
        ctrlGroup.appendChild(ctrlSel);
        topbar.appendChild(ctrlGroup);

        var restartBtn = el('button', 'pbu-btn is-primary', '一键重开');
        restartBtn.type = 'button';
        restartBtn.addEventListener('click', startRun);
        topbar.appendChild(restartBtn);

        topbar.appendChild(el('span', 'pbu-spacer'));

        bestEl = el('span', 'pbu-best', 'BEST: 0');
        topbar.appendChild(bestEl);

        var histBtn = el('button', 'pbu-btn' + (showInputHistory ? ' is-on' : ''), '输入序列 HUD');
        histBtn.type = 'button';
        histBtn.addEventListener('click', function () {
          showInputHistory = !showInputHistory;
          histBtn.classList.toggle('is-on', showInputHistory);
          savePrefsOnly();
        });
        topbar.appendChild(histBtn);

        var boxBtn = el('button', 'pbu-btn' + (showBoxes ? ' is-on' : ''), '判定框调试');
        boxBtn.type = 'button';
        boxBtn.addEventListener('click', function () {
          showBoxes = !showBoxes;
          boxBtn.classList.toggle('is-on', showBoxes);
          savePrefsOnly();
        });
        topbar.appendChild(boxBtn);

        refreshSelects();
        refreshBestBadge();
      }

      function syncCanvasSize() {
        var rect = stageWrap.getBoundingClientRect ? stageWrap.getBoundingClientRect() : null;
        var w = Math.max(320, Math.round((rect && rect.width) || host.width || 800));
        var h = Math.max(240, Math.round((rect && rect.height) || host.height || 450));
        var dpr = Math.max(1, Math.min(MAX_DPR, window.devicePixelRatio || 1));
        if (canvas.width !== Math.round(w * dpr) || canvas.height !== Math.round(h * dpr)) {
          canvas.width = Math.round(w * dpr);
          canvas.height = Math.round(h * dpr);
        }
        return { w: w, h: h, dpr: dpr };
      }

      function drawSpriteActor(drawCtx, act, pt, scale) {
        var meta = actorMeta.get(act.id);
        var clock = actorClocks.get(act.id);
        var asset = meta && meta.item ? actorAssets.get(meta.item.key) : null;
        var roleScale = act.role === 'boss' ? 1.24 : (act.role === 'elite' ? 1.06 : (act.team === 'player' ? 1.0 : 0.90));

        if (!asset || !asset.source) {
          // 未加载完成时采用干净几何剪影，并标注兵种色调
          var w = 52 * roleScale * scale;
          var h = 116 * roleScale * scale;
          drawCtx.save();
          drawCtx.translate(pt.x, pt.y);
          drawCtx.scale(act.facing === -1 ? -1 : 1, 1);
          drawCtx.globalAlpha = act.state === 'ko' ? 0.5 : 1;
          drawCtx.fillStyle = act.flashFrames > 0 ? '#ffffff' : (act.team === 'player' ? '#38bdf8' : (act.role === 'boss' ? '#ef4444' : (act.role === 'elite' ? '#f59e0b' : '#a855f7')));
          drawCtx.strokeStyle = '#090d18';
          drawCtx.lineWidth = 2;
          drawCtx.fillRect(-w / 2, -h, w, h);
          drawCtx.strokeRect(-w / 2, -h, w, h);
          drawCtx.restore();
          return;
        }

        var applyFilter = function (fn) {
          if (!asset.paletteFilter || !('filter' in drawCtx)) return fn();
          var prevFilter = drawCtx.filter;
          drawCtx.save();
          drawCtx.filter = asset.paletteFilter;
          try {
            return fn();
          } finally {
            drawCtx.filter = prevFilter;
            drawCtx.restore();
          }
        };

        if (asset.isSingleImage) {
          var drawH = 136 * roleScale * scale;
          var aspect = asset.height > 0 ? (asset.width / asset.height) : 1;
          var drawW = drawH * Math.max(0.5, Math.min(1.6, aspect));
          var squashX = (act.state === 'attack' && act.movePhase === 'active') ? 1.12 : 1;
          var squashY = (act.state === 'attack' && act.movePhase === 'active') ? 1.05 : 1;
          applyFilter(function () {
            Render2D.drawPetFrame(drawCtx, asset.source, {
              x: pt.x,
              y: pt.y,
              width: drawW,
              height: drawH,
              facing: act.facing,
              squashX: squashX,
              squashY: squashY,
              alpha: act.state === 'ko' ? 0.45 : 1,
              flashAlpha: act.flashFrames > 0 ? 0.72 : 0,
              flashColor: act.role === 'boss' ? '#fde68a' : '#ffffff'
            });
          });
        } else if (clock) {
          var fr = clock.getCurrentFrame();
          var sheetEntry = (asset.sheets && fr.sheet && asset.sheets[fr.sheet]) || asset.primary || asset;
          applyFilter(function () {
            Render2D.drawPetFrame(drawCtx, {
              image: sheetEntry.source,
              sx: fr.sx,
              sy: fr.sy,
              sw: fr.sw,
              sh: fr.sh
            }, {
              x: pt.x,
              y: pt.y,
              scale: 0.76 * roleScale * scale,
              facing: act.facing,
              alpha: act.state === 'ko' ? 0.45 : 1,
              flashAlpha: act.flashFrames > 0 ? 0.72 : 0,
              flashColor: act.role === 'boss' ? '#fde68a' : '#ffffff'
            });
          });
        }
      }

      function stepSimulation() {
        if (!session) return;
        var pIn = inputDevice ? inputDevice.sample() : { rawDir: 5, buttons: [] };
        var res = session.stepFrame(pIn, function (state, enemyActor) {
          return enemyAI ? enemyAI.nextInput(state, enemyActor) : { rawDir: 5, buttons: [] };
        });

        fx.consumeEvents(res.events, null);
        fx.update(FIXED_DT);

        for (var i = 0; i < res.events.length; i++) {
          var ev = res.events[i];
          if (ev.type === 'zone_locked') showCallout('区域锁屏：' + (ev.name || ev.zoneId) + '！清空所有敌人！', 2200);
          else if (ev.type === 'zone_cleared') showCallout('区域清空！继续向右前进 →', 2000);
          else if (ev.type === 'boss_phase') showCallout(ev.name + '：' + (ev.line || '狂暴阶段开始！'), 2800);
          else if (ev.type === 'pickup') showCallout(ev.kind === 'heal' ? ('回复 HP +' + ev.value) : ('充能 SP +' + ev.value), 1200);
        }

        var actors = res.state.actors || [];
        for (var a = 0; a < actors.length; a++) {
          var act = actors[a];
          var clock = actorClocks.get(act.id);
          if (!clock) continue;
          clock.setAnimation(act.displayAnim);
          if (act.moveTotal > 0) clock.setNormalizedProgress(act.moveFrame / act.moveTotal);
          else clock.step(FIXED_DT * 1000);
        }

        if (statusHint) {
          var cur = Math.min((res.state.zonesCleared || 0) + (res.state.zoneLocked ? 1 : 0), res.state.zonesTotal || 3);
          statusHint.textContent = 'Zone ' + Math.max(1, cur) + '/' + (res.state.zonesTotal || 3) + ' · KO ' + (res.state.kills || 0);
        }

        if (!resultShown && (res.state.phase === 'victory' || res.state.phase === 'gameover')) {
          resultShown = true;
          showResultOverlay(res.state.phase === 'victory', res.state);
        }
      }

      function drawFrame() {
        var sz = syncCanvasSize();
        ctx.save();
        ctx.setTransform(sz.dpr, 0, 0, sz.dpr, 0, 0);
        if (session) {
          Render2D.drawBrawlerScene(ctx, session.getState(), {
            viewW: sz.w,
            viewH: sz.h,
            showInputHistory: showInputHistory,
            showBoxes: showBoxes,
            timeSec: timeSec,
            fx: fx,
            drawActor: drawSpriteActor
          });
        }
        ctx.restore();
      }

      function loop(ts) {
        if (disposed) return;
        if (!lastTs) lastTs = ts;
        var dt = Math.min(MAX_FRAME_DT, Math.max(0, (ts - lastTs) / 1000));
        lastTs = ts;
        timeSec += dt;
        accumulator += dt;
        var steps = 0;
        while (accumulator >= FIXED_DT && steps < 4) {
          stepSimulation();
          accumulator -= FIXED_DT;
          steps += 1;
        }
        drawFrame();
        rafId = window.requestAnimationFrame(loop);
      }

      var gpListener = InputCore.attachGamepadListeners(function () {
        if (!disposed) refreshSelects();
      });

      function onResize() {
        if (!disposed) drawFrame();
      }
      window.addEventListener('resize', onResize);

      function rosterSignature(list) {
        return (list || []).map(function (r) {
          var sh = r.sheets ? Object.keys(r.sheets).sort().map(function (k) {
            return k + '=' + ((r.sheets[k] && (r.sheets[k].fileName || r.sheets[k].path)) || '');
          }).join(',') : '';
          return r.key + ':' + r.archetype + ':' + (r.paletteFilter || '') + ':' + (r.url || '') + ':' + sh;
        }).join('|');
      }

      function hydrateFromHost() {
        var prevSig = rosterSignature(roster);
        var stateP = (typeof host.loadState === 'function')
          ? Promise.resolve().then(function () { return host.loadState(); }).catch(function () { return null; })
          : Promise.resolve(null);
        var petP = (typeof host.getPetState === 'function')
          ? Promise.resolve().then(function () { return host.getPetState(); }).catch(function () { return null; })
          : Promise.resolve(null);

        Promise.all([stateP, petP]).then(function (arr) {
          if (disposed) return;
          var saved = arr[0];
          if (saved && typeof saved === 'object') {
            if (typeof saved.bestScore === 'number' && isFinite(saved.bestScore)) bestScore = Math.max(0, Math.round(saved.bestScore));
            if (typeof saved.bestRank === 'string' && saved.bestRank) bestRank = saved.bestRank;
            if (typeof saved.showInputHistory === 'boolean') showInputHistory = saved.showInputHistory;
            if (typeof saved.showBoxes === 'boolean') showBoxes = saved.showBoxes;
          }

          var snap = arr[1];
          if (snap && typeof snap === 'object') {
            var nextRoster = [];
            var builtins = Array.isArray(snap.builtinPets) ? snap.builtinPets : [];
            var customs = (snap.config && Array.isArray(snap.config.customPets)) ? snap.config.customPets : [];
            var manifestPromises = [];

            builtins.forEach(function (bp) {
              var bpSheets = (bp.sprite && bp.sprite.sheets) || null;
              var bpIsSheet = !!(bp.sprite && ((bp.sprite.animations && Object.keys(bp.sprite.animations).length > 0) || (bpSheets && Object.keys(bpSheets).length > 0)));
              var entry = {
                key: bp.id,
                petId: bp.id,
                fileName: bp.fileName || '',
                sheets: bpSheets,
                label: bp.label || bp.id,
                archetype: 'shoto',
                paletteFilter: '',
                url: bp.url || (bp.fileName && typeof host.petAssetUrl === 'function' ? host.petAssetUrl(bp.id, bp.fileName) : DEFAULT_BUILTIN_URL),
                isSingleImage: !bpIsSheet,
                manifest: { id: bp.id, displayName: bp.label || bp.id, sprite: bp.sprite || null, combat: { archetype: 'shoto' } },
                overrides: {}
              };
              nextRoster.push(entry);
              if (typeof host.getPetManifest === 'function') {
                manifestPromises.push(Promise.resolve().then(function () {
                  return host.getPetManifest(bp.id);
                }).then(function (ex) {
                  if (ex && typeof ex === 'object') {
                    entry.manifest = Object.assign({}, entry.manifest, ex);
                    if (ex.combat && ex.combat.archetype) entry.archetype = ex.combat.archetype;
                  }
                }).catch(function () {}));
              }
            });

            customs.forEach(function (cp) {
              var sheets = (cp.sprite && cp.sprite.sheets) || null;
              var isSheet = !!(cp.sprite && ((cp.sprite.animations && Object.keys(cp.sprite.animations).length > 0) || (sheets && Object.keys(sheets).length > 0)));
              var entry = {
                key: 'custom:' + cp.id,
                petId: cp.id,
                fileName: cp.fileName || '',
                sheets: sheets,
                label: (cp.label || cp.id) + ' (Custom)',
                archetype: 'shoto',
                url: typeof host.petAssetUrl === 'function' ? host.petAssetUrl(cp.id, cp.fileName) : '',
                isSingleImage: !isSheet,
                manifest: { id: cp.id, displayName: cp.label || cp.id, sprite: cp.sprite || null },
                overrides: {}
              };
              nextRoster.push(entry);
              if (typeof host.getPetManifest === 'function') {
                manifestPromises.push(Promise.resolve().then(function () {
                  return host.getPetManifest(cp.id);
                }).then(function (ex) {
                  if (ex && typeof ex === 'object') {
                    entry.manifest = Object.assign({}, entry.manifest, ex);
                    if (ex.combat && ex.combat.archetype) entry.archetype = ex.combat.archetype;
                  }
                }).catch(function () {}));
              }
            });

            Promise.all(manifestPromises).then(function () {
              if (disposed) return;
              var primaryBase = nextRoster[0] || buildFallbackRoster()[0];
              if (!nextRoster.some(function (r) { return r.archetype === 'rushdown'; })) {
                nextRoster.push(makePaletteVariant(primaryBase, 'noir', 'Noir Ojousama (Rushdown)', 'rushdown', 'hue-rotate(195deg) saturate(0.85) brightness(0.92)'));
              }
              if (!nextRoster.some(function (r) { return r.archetype === 'heavy'; })) {
                nextRoster.push(makePaletteVariant(primaryBase, 'crimson', 'Crimson Ojousama (Heavy)', 'heavy', 'hue-rotate(-32deg) saturate(1.35) brightness(0.90) contrast(1.06)', '呵呵，现在可要认真起来了——绯红玫瑰风暴！'));
              }
              var rosterChanged = false;
              if (nextRoster.length >= 2) {
                var nextSig = rosterSignature(nextRoster);
                if (nextSig !== prevSig) {
                  roster = nextRoster;
                  heroChoice = roster[0].key;
                  rosterChanged = true;
                }
              }
              buildToolbar();
              if (rosterChanged) startRun();
            });
            return;
          }

          buildToolbar();
        });
      }

      buildToolbar();
      startRun();
      hydrateFromHost();
      rafId = window.requestAnimationFrame(loop);

      function dispose() {
        if (disposed) return;
        disposed = true;
        if (rafId) {
          window.cancelAnimationFrame(rafId);
          rafId = 0;
        }
        clearOverlay();
        if (calloutTimer) {
          clearTimeout(calloutTimer);
          calloutTimer = 0;
        }
        if (inputDevice) {
          inputDevice.destroy();
          inputDevice = null;
        }
        if (gpListener) {
          gpListener.destroy();
          gpListener = null;
        }
        window.removeEventListener('resize', onResize);
        fx.clear();
        actorClocks.clear();
        actorMeta.clear();
        actorAssets.clear();
        assetLoader.clear();
        container.innerHTML = '';
        if (window.__trgame === trgameHandle) {
          window.__trgame = null;
        }
      }

      var trgameHandle = {
        getState: function () { return session ? session.getState() : null; },
        get session() { return session; },
        dispose: dispose
      };
      window.__trgame = trgameHandle;
      return trgameHandle;
    }
  });
})();
