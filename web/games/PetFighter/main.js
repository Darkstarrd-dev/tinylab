// ===================== PetFighter — 街机格斗演示插件 =====================
// 原生基于 TinyLab 解耦内核 host.petKit 启动的 60Hz 确定性格斗 Demo：
//   - 支持 PvAI / PvP / AIvAI / Training 模式
//   - 动态聚合内置 Pet、自定义 .codex-pet 与场上实例（零额外图片即可开打）
//   - 支持 Keyboard P1/P2 与多手柄热插拔识别及按键重映射持久化
//   - 支持输入序列历史 HUD、判定框调试层、动态出招表与可选 LLM 性格台词
//   - 严格通过 { dispose() } 清理全部 rAF / 监听 / 定时器 / AbortController
(function () {
  'use strict';

  var GAME_ID = 'PetFighter';
  var FIXED_DT = 1 / 60;
  var MAX_FRAME_DT = 0.1;
  var MAX_DPR = 2;
  var REMAP_ACTIONS = ['up', 'down', 'left', 'right', 'LP', 'HP', 'LK', 'HK', 'MP', 'MK'];
  var DIR_SYMBOL_MAP = { '1': '↙', '2': '↓', '3': '↘', '4': '←', '5': '●', '6': '→', '7': '↖', '8': '↑', '9': '↗' };

  function el(tag, className, text) {
    var node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined && text !== null) node.textContent = String(text);
    return node;
  }

  function injectStyleOnce(container) {
    var st = document.createElement('style');
    st.textContent = [
      '.pf-root{position:relative;width:100%;height:100%;min-height:360px;overflow:hidden;background:#0b1020;color:#e2e8f0;font-family:system-ui,-apple-system,sans-serif;user-select:none;display:flex;flex-direction:column;}',
      '.pf-topbar{display:flex;flex-wrap:wrap;align-items:center;gap:6px;padding:6px 10px;background:rgba(10,14,26,0.92);border-bottom:1px solid rgba(255,255,255,0.12);font-size:12px;z-index:4;}',
      '.pf-group{display:flex;align-items:center;gap:4px;}',
      '.pf-label{color:#94a3b8;font-size:11px;white-space:nowrap;}',
      '.pf-select,.pf-btn{background:#161e34;color:#e2e8f0;border:1px solid rgba(255,255,255,0.18);border-radius:4px;padding:3px 7px;font-size:11px;cursor:pointer;line-height:1.3;}',
      '.pf-select{max-width:148px;}',
      '.pf-btn:hover{background:#222e4e;border-color:#38bdf8;}',
      '.pf-btn.is-on{background:#0c4a6e;border-color:#38bdf8;color:#e0f2fe;}',
      '.pf-btn.is-primary{background:#1d4ed8;border-color:#60a5fa;color:#fff;font-weight:600;}',
      '.pf-btn.is-primary:hover{background:#2563eb;}',
      '.pf-spacer{flex:1 1 auto;}',
      '.pf-stage-wrap{position:relative;flex:1 1 auto;min-height:280px;overflow:hidden;}',
      '.pf-canvas{display:block;width:100%;height:100%;}',
      '.pf-bubble{position:absolute;max-width:260px;padding:6px 10px;border-radius:8px;background:rgba(15,23,42,0.92);border:1px solid rgba(250,204,21,0.65);color:#fef08a;font-size:12px;pointer-events:none;z-index:5;box-shadow:0 6px 18px rgba(0,0,0,0.45);transition:opacity 0.2s;}',
      '.pf-bubble.p1{left:18px;bottom:56px;}',
      '.pf-bubble.p2{right:18px;bottom:56px;}',
      '.pf-modal{position:absolute;inset:0;display:flex;align-items:center;justify-content:center;background:rgba(4,8,18,0.72);z-index:10;padding:16px;}',
      '.pf-card{width:min(680px,96%);max-height:88%;overflow:auto;background:#0f172a;border:1px solid rgba(255,255,255,0.2);border-radius:8px;padding:14px;color:#e2e8f0;box-shadow:0 16px 40px rgba(0,0,0,0.6);}',
      '.pf-card-head{display:flex;align-items:center;justify-content:space-between;margin-bottom:10px;padding-bottom:6px;border-bottom:1px solid rgba(255,255,255,0.12);}',
      '.pf-card-title{font-size:14px;font-weight:700;color:#f8fafc;}',
      '.pf-table{width:100%;border-collapse:collapse;font-size:12px;}',
      '.pf-table th,.pf-table td{padding:5px 7px;border-bottom:1px solid rgba(255,255,255,0.08);text-align:left;}',
      '.pf-table th{color:#94a3b8;font-weight:600;font-size:11px;}',
      '.pf-badge{display:inline-block;padding:1px 6px;border-radius:999px;font-size:10px;background:#1e293b;color:#cbd5e1;border:1px solid rgba(255,255,255,0.12);}',
      '.pf-badge.super{background:#451a03;color:#fde68a;border-color:#f59e0b;}',
      '.pf-badge.special{background:#082f49;color:#bae6fd;border-color:#38bdf8;}',
      '.pf-badge.throw{background:#3b0764;color:#e9d5ff;border-color:#a855f7;}',
      '.pf-remap-grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(130px,1fr));gap:6px;margin-bottom:10px;}',
      '.pf-remap-item{display:flex;align-items:center;justify-content:space-between;padding:5px 8px;background:#162036;border:1px solid rgba(255,255,255,0.12);border-radius:5px;font-size:11px;}',
      '.pf-remap-key{font-family:monospace;color:#7dd3fc;font-weight:600;}'
    ].join('\n');
    container.appendChild(st);
  }

  function formatMotionLabel(input) {
    if (!input) return '—';
    var m = String(input.motion || '').trim();
    var motionPart = '';
    if (m) {
      if (m.charAt(0) === '[' && m.indexOf(']') > 1) {
        var hold = m.slice(1, m.indexOf(']'));
        var rel = m.slice(m.indexOf(']') + 1);
        motionPart = '蓄[' + (DIR_SYMBOL_MAP[hold] || hold) + ']→' + (DIR_SYMBOL_MAP[rel] || rel);
      } else {
        var chars = [];
        for (var i = 0; i < m.length; i++) chars.push(DIR_SYMBOL_MAP[m[i]] || m[i]);
        motionPart = chars.join(' ');
      }
    }
    var btns = Array.isArray(input.buttons) ? input.buttons.join(' / ') : String(input.buttons || '');
    return motionPart ? (motionPart + ' + ' + btns) : btns;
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

  function makePaletteVariant(baseEntry, variantId, label, archetype, paletteFilter) {
    var baseArch = (baseEntry.manifest && baseEntry.manifest.combat && baseEntry.manifest.combat.archetype) || baseEntry.archetype || '';
    var manifest = cloneManifestSafe(baseEntry.manifest || {});
    manifest.id = baseEntry.petId || DEFAULT_BUILTIN_ID;
    manifest.displayName = label;
    manifest.persona = Object.assign({}, manifest.persona || {}, { defaultName: label });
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
      model: '',
      manifest: manifest,
      overrides: { combatArchetype: archetype }
    };
  }

  function pickInitialP2Choice(list, p1Item) {
    if (!Array.isArray(list) || list.length === 0) return '';
    if (!p1Item || list.length < 2) return list[0].key;
    var p1Key = p1Item.key;
    var p1Pet = p1Item.petId || '';
    var p1Filter = p1Item.paletteFilter || '';
    var p1Arch = p1Item.archetype || '';
    var candidates = list.filter(function (x) { return x && x.key !== p1Key; });
    if (candidates.length === 0) return p1Key;
    var isVisuallyDistinct = function (x) {
      return (x.petId || '') !== p1Pet || (x.paletteFilter || '') !== p1Filter;
    };
    var chosen =
      candidates.find(function (x) { return isVisuallyDistinct(x) && (x.archetype || '') !== p1Arch; }) ||
      candidates.find(isVisuallyDistinct) ||
      candidates.find(function (x) { return (x.archetype || '') !== p1Arch; }) ||
      candidates[0];
    return chosen.key;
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
      model: '',
      manifest: { id: DEFAULT_BUILTIN_ID, displayName: 'Neko Ojousama', combat: { archetype: 'shoto' } },
      overrides: {}
    };
    return [
      base,
      makePaletteVariant(base, 'noir', 'Noir Ojousama (Rushdown)', 'rushdown', 'hue-rotate(195deg) saturate(0.85) brightness(0.92)'),
      makePaletteVariant(base, 'crimson', 'Crimson Ojousama (Heavy)', 'heavy', 'hue-rotate(-32deg) saturate(1.35) brightness(0.90) contrast(1.06)')
    ];
  }

  function cloneMap(m) {
    var out = {};
    var keys = Object.keys(m || {});
    for (var i = 0; i < keys.length; i++) {
      var k = keys[i];
      out[k] = Array.isArray(m[k]) ? m[k].slice() : [m[k]];
    }
    return out;
  }

  function buildControlOptions(gamepads) {
    var opts = [
      { value: 'keyboard-p1', label: 'Keyboard P1 (WASD+UIJK)' },
      { value: 'keyboard-p2', label: 'Keyboard P2 (Arrows+Num)' },
      { value: 'ai:easy', label: 'AI (Easy)' },
      { value: 'ai:normal', label: 'AI (Normal)' },
      { value: 'ai:hard', label: 'AI (Hard)' }
    ];
    for (var i = 0; i < gamepads.length; i++) {
      var gp = gamepads[i];
      var shortId = gp.id.length > 18 ? (gp.id.slice(0, 18) + '…') : gp.id;
      opts.push({ value: 'gamepad:' + gp.index, label: 'Gamepad #' + gp.index + ' (' + shortId + ')' });
    }
    return opts;
  }

  function drawProceduralFighter(ctx, pt, fighter, timeSec) {
    var z = pt.zoom;
    var facing = fighter.facing === -1 ? -1 : 1;
    var color = fighter.archetype === 'rushdown' ? '#39d9a9' : (fighter.archetype === 'heavy' ? '#ff8a3d' : '#58b7ff');
    var h = (fighter.archetype === 'heavy' ? 142 : (fighter.archetype === 'rushdown' ? 116 : 128)) * z;
    var w = (fighter.archetype === 'heavy' ? 74 : (fighter.archetype === 'rushdown' ? 54 : 62)) * z;
    if (fighter.state === 'crouch' || fighter.displayAnim === 'block-low') {
      h *= 0.7;
      w *= 1.08;
    }
    var bob = fighter.state === 'idle' ? Math.sin(timeSec * 6) * 3 * z : 0;
    var lean = fighter.state === 'walk_f' || fighter.state === 'dash_f' ? 0.14 : (fighter.state === 'hitstun' ? -0.22 : (fighter.state === 'attack' ? 0.18 : 0));

    ctx.save();
    ctx.translate(pt.x, pt.y);
    ctx.scale(facing, 1);
    ctx.rotate(lean);

    // 身体躯干
    ctx.fillStyle = fighter.flashFrames > 0 ? '#ffffff' : color;
    ctx.strokeStyle = '#0f172a';
    ctx.lineWidth = Math.max(1.5, 2.5 * z);
    ctx.beginPath();
    ctx.roundRect ? ctx.roundRect(-w / 2, -h + bob, w, h, 10 * z) : ctx.rect(-w / 2, -h + bob, w, h);
    ctx.fill();
    ctx.stroke();

    // 头部护目镜与眼睛（体现朝向）
    ctx.fillStyle = '#0f172a';
    ctx.fillRect(-w * 0.15, -h * 0.84 + bob, w * 0.56, h * 0.16);
    ctx.fillStyle = fighter.state === 'ko' ? '#ef4444' : '#f8fafc';
    ctx.fillRect(w * 0.10, -h * 0.80 + bob, w * 0.18, h * 0.08);

    // 出招延伸拳套/腿部提示
    if (fighter.state === 'attack' && fighter.movePhase === 'active') {
      ctx.fillStyle = '#ffd166';
      ctx.beginPath();
      ctx.arc(w * 0.75, -h * 0.55 + bob, 16 * z, 0, Math.PI * 2);
      ctx.fill();
      ctx.stroke();
    } else if (fighter.state === 'blockstun') {
      ctx.strokeStyle = '#70d6ff';
      ctx.lineWidth = 4 * z;
      ctx.beginPath();
      ctx.arc(w * 0.35, -h * 0.52 + bob, h * 0.36, -0.9, 0.9);
      ctx.stroke();
    }
    ctx.restore();
  }

  function drawArenaBackground(ctx, viewW, viewH, groundY, camState) {
    var sky = ctx.createLinearGradient(0, 0, 0, groundY);
    sky.addColorStop(0, '#090e1d');
    sky.addColorStop(0.58, '#13203d');
    sky.addColorStop(1, '#263458');
    ctx.fillStyle = sky;
    ctx.fillRect(0, 0, viewW, groundY);

    // 远景城市剪影（视差滚动）
    var parallax = ((camState.centerX - 640) * -0.25);
    ctx.fillStyle = '#0d1629';
    for (var i = -2; i < 16; i++) {
      var bx = parallax + i * 110;
      var bh = 80 + ((i * 53) & 63);
      ctx.fillRect(bx, groundY - bh, 96, bh);
    }

    // 舞台地板与透视网格线
    var floor = ctx.createLinearGradient(0, groundY, 0, viewH);
    floor.addColorStop(0, '#1e293b');
    floor.addColorStop(1, '#0b1020');
    ctx.fillStyle = floor;
    ctx.fillRect(0, groundY, viewW, viewH - groundY);

    ctx.strokeStyle = 'rgba(56, 189, 248, 0.38)';
    ctx.lineWidth = 2;
    ctx.beginPath();
    ctx.moveTo(0, groundY);
    ctx.lineTo(viewW, groundY);
    ctx.stroke();

    ctx.strokeStyle = 'rgba(148, 163, 184, 0.14)';
    ctx.lineWidth = 1;
    var gridOffset = ((camState.centerX * -0.8) % 80 + 80) % 80;
    for (var gx = gridOffset - 80; gx < viewW + 80; gx += 80) {
      ctx.beginPath();
      ctx.moveTo(gx, groundY);
      ctx.lineTo(gx + (gx - viewW / 2) * 0.45, viewH);
      ctx.stroke();
    }
  }

  window.TRGames.register({
    id: GAME_ID,
    title: 'Pet Fighter — 街机格斗演示',
    launch: function (host) {
      var pk = host && host.petKit;
      var container = host && host.container;
      if (!container) throw new Error('PetFighter: missing host.container');
      container.innerHTML = '';

      if (!pk || !pk.Runtime || !pk.Render2D || !pk.AiBrain || !pk.InputCore || !pk.CombatCore) {
        container.appendChild(el('div', '', 'PetKit 格斗内核未加载（需确保 /pet-kit/index.js 已加载）'));
        return { dispose: function () { container.innerHTML = ''; } };
      }

      var Runtime = pk.Runtime;
      var Render2D = pk.Render2D;
      var AiBrain = pk.AiBrain;
      var InputCore = pk.InputCore;
      var CombatCore = pk.CombatCore;

      injectStyleOnce(container);

      var root = el('div', 'pf-root');
      var topbar = el('div', 'pf-topbar');
      var stageWrap = el('div', 'pf-stage-wrap');
      var canvas = el('canvas', 'pf-canvas');
      stageWrap.appendChild(canvas);
      root.appendChild(topbar);
      root.appendChild(stageWrap);
      container.appendChild(root);

      var ctx = canvas.getContext('2d');
      var disposed = false;
      var rafId = 0;
      var lastTs = 0;
      var accumulator = 0;
      var timeSec = 0;

      var roster = buildFallbackRoster();
      var p1Choice = roster[0].key;
      var p2Choice = roster[1].key;
      var matchMode = 'pvai'; // 'pvai' | 'pvp' | 'aivai' | 'training'
      var p1Ctrl = 'keyboard-p1';
      var p2Ctrl = 'ai:normal';
      var showInputHistory = true;
      var showBoxes = false;
      var llmLinesEnabled = false;

      var customKeyMaps = {
        'keyboard-p1': cloneMap(InputCore.DEFAULT_KEY_MAPS['keyboard-p1']),
        'keyboard-p2': cloneMap(InputCore.DEFAULT_KEY_MAPS['keyboard-p2']),
        gamepad: cloneMap(InputCore.DEFAULT_KEY_MAPS.gamepad)
      };

      var device1 = null;
      var device2 = null;
      var ai1 = null;
      var ai2 = null;
      var match = null;
      var camera = Render2D.createStageCamera({ stageWidth: 1280 });
      var fx = Render2D.createFxSystem();
      var p1Clock = null;
      var p2Clock = null;
      var p1Profile = null;
      var p2Profile = null;
      var p1Asset = null;
      var p2Asset = null;
      var lastMatchEndSentRound = -1;
      var bubbleTimers = { p1: 0, p2: 0 };
      var activeLlmAborts = [];
      var activeModal = null;
      var remapCleanup = null;

      var bubbleP1 = el('div', 'pf-bubble p1');
      var bubbleP2 = el('div', 'pf-bubble p2');
      bubbleP1.style.opacity = '0';
      bubbleP2.style.opacity = '0';
      stageWrap.appendChild(bubbleP1);
      stageWrap.appendChild(bubbleP2);

      var assetLoader = Runtime.createAssetLoader({
        maxEntries: 16,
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

      function showBubble(slot, text) {
        var box = slot === 'p1' ? bubbleP1 : bubbleP2;
        if (!box || !text) return;
        box.textContent = String(text).slice(0, 96);
        box.style.opacity = '1';
        if (bubbleTimers[slot]) clearTimeout(bubbleTimers[slot]);
        bubbleTimers[slot] = setTimeout(function () {
          bubbleTimers[slot] = 0;
          if (!disposed) box.style.opacity = '0';
        }, 4200);
      }

      function abortAllLlm() {
        for (var i = 0; i < activeLlmAborts.length; i++) {
          try { activeLlmAborts[i].abort(); } catch (_) {}
        }
        activeLlmAborts.length = 0;
      }

      function maybeSpeakLine(slot, kind) {
        if (!llmLinesEnabled || disposed || typeof host.llmChat !== 'function') return;
        var item = findRosterItem(slot === 'p1' ? p1Choice : p2Choice);
        if (!item || !item.model) return;
        var profile = slot === 'p1' ? p1Profile : p2Profile;
        var name = (profile && profile.persona && profile.persona.defaultName) || item.label;
        var prompt = (profile && profile.persona && profile.persona.systemPrompt) || '';
        var ctrl = typeof AbortController === 'function' ? new AbortController() : null;
        if (ctrl) activeLlmAborts.push(ctrl);

        var lineGoal = kind === 'intro' ? '开场放一句简短有性格的格斗宣言（<=22字）。' :
          (kind === 'victory' ? '赢得比赛后说一句简短胜利感言（<=22字）。' : '落败后说一句简短不服气或欣赏对手的台词（<=22字）。');

        host.llmChat({
          model: item.model,
          signal: ctrl ? ctrl.signal : undefined,
          messages: [
            { role: 'system', content: '你是格斗游戏角色「' + name + '」。' + prompt + ' 只输出一句中文台词，不加引号和解释。' },
            { role: 'user', content: lineGoal }
          ]
        }).then(function (data) {
          if (disposed || !data) return;
          var txt = data.choices && data.choices[0] && data.choices[0].message && data.choices[0].message.content;
          if (txt) showBubble(slot, String(txt).replace(/\s+/g, ' ').trim());
        }).catch(function () {
          // 可选 LLM 台词失败静默忽略，绝不影响 60fps 主循环
        }).then(function () {
          if (ctrl) {
            var idx = activeLlmAborts.indexOf(ctrl);
            if (idx >= 0) activeLlmAborts.splice(idx, 1);
          }
        });
      }

      function findRosterItem(key) {
        for (var i = 0; i < roster.length; i++) {
          if (roster[i].key === key) return roster[i];
        }
        return roster[0];
      }

      function destroyDevices() {
        if (device1) { device1.destroy(); device1 = null; }
        if (device2) { device2.destroy(); device2 = null; }
        ai1 = null;
        ai2 = null;
      }

      function buildDeviceForCtrl(ctrlSpec) {
        if (ctrlSpec.indexOf('ai:') === 0) return { kind: 'ai', difficulty: ctrlSpec.slice(3) };
        if (ctrlSpec.indexOf('gamepad:') === 0) {
          var gpIdx = Number(ctrlSpec.slice(8)) || 0;
          return {
            kind: 'device',
            device: InputCore.createInputDevice({
              type: 'gamepad',
              gamepadIndex: gpIdx,
              keyMap: customKeyMaps.gamepad
            })
          };
        }
        var type = ctrlSpec === 'keyboard-p2' ? 'keyboard-p2' : 'keyboard-p1';
        return {
          kind: 'device',
          device: InputCore.createInputDevice({
            type: type,
            keyMap: customKeyMaps[type]
          })
        };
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

      function startMatch() {
        if (disposed) return;
        destroyDevices();
        abortAllLlm();
        fx.clear();
        lastMatchEndSentRound = -1;

        var item1 = findRosterItem(p1Choice);
        var item2 = findRosterItem(p2Choice);

        p1Profile = Runtime.resolveCharacterProfile(item1.manifest || {}, item1.overrides || {});
        p2Profile = Runtime.resolveCharacterProfile(item2.manifest || {}, item2.overrides || {});
        p1Clock = Runtime.createSpriteClock(p1Profile, { initialAnimation: 'fight-idle' });
        p2Clock = Runtime.createSpriteClock(p2Profile, { initialAnimation: 'fight-idle' });

        var isTraining = matchMode === 'training';
        match = CombatCore.createFighterMatch({
          mode: isTraining ? 'training' : 'versus',
          stageWidth: 1280,
          stageHeight: 720,
          roundsToWin: 2,
          roundTimeSec: 99,
          p1Profile: p1Profile,
          p2Profile: p2Profile,
          seed: Date.now() & 0xfffffff
        });

        var c1 = buildDeviceForCtrl(p1Ctrl);
        var c2 = buildDeviceForCtrl(p2Ctrl);
        if (c1.kind === 'ai') ai1 = AiBrain.createFighterAI({ difficulty: c1.difficulty, profile: p1Profile });
        else device1 = c1.device;
        if (c2.kind === 'ai') ai2 = AiBrain.createFighterAI({ difficulty: c2.difficulty, profile: p2Profile });
        else device2 = c2.device;

        camera = Render2D.createStageCamera({ stageWidth: 1280 });
        p1Asset = null;
        p2Asset = null;
        loadRosterAsset(item1).then(function (a) { if (!disposed && findRosterItem(p1Choice) === item1) p1Asset = a; });
        loadRosterAsset(item2).then(function (a) { if (!disposed && findRosterItem(p2Choice) === item2) p2Asset = a; });

        if (llmLinesEnabled) {
          maybeSpeakLine('p1', 'intro');
          maybeSpeakLine('p2', 'intro');
        }
      }

      function savePrefs() {
        if (typeof host.saveState !== 'function') return;
        try {
          Promise.resolve(host.saveState({
            keyMaps: customKeyMaps,
            showInputHistory: showInputHistory,
            showBoxes: showBoxes,
            matchMode: matchMode
          })).catch(function () {});
        } catch (_) {}
      }

      function closeModal() {
        if (remapCleanup) {
          remapCleanup();
          remapCleanup = null;
        }
        if (activeModal && activeModal.parentNode) {
          activeModal.parentNode.removeChild(activeModal);
        }
        activeModal = null;
      }

      function openMoveListModal() {
        closeModal();
        var modal = el('div', 'pf-modal');
        var card = el('div', 'pf-card');
        var head = el('div', 'pf-card-head');
        head.appendChild(el('span', 'pf-card-title', '出招表 / Move List'));
        var closeBtn = el('button', 'pf-btn', '关闭');
        closeBtn.type = 'button';
        closeBtn.addEventListener('click', closeModal);
        head.appendChild(closeBtn);
        card.appendChild(head);

        [{ label: 'P1', profile: p1Profile }, { label: 'P2', profile: p2Profile }].forEach(function (side) {
          if (!side.profile) return;
          var sub = el('div', 'pf-label', side.label + ' — ' + side.profile.displayName + ' [' + side.profile.combat.archetype.toUpperCase() + ']');
          sub.style.margin = '8px 0 4px';
          sub.style.color = '#e2e8f0';
          sub.style.fontWeight = '700';
          card.appendChild(sub);

          var tbl = el('table', 'pf-table');
          var thead = el('thead');
          var hrow = el('tr');
          ['招式', '分类', '搓招指令', '气耗', '伤害', '取消链'].forEach(function (h) {
            hrow.appendChild(el('th', '', h));
          });
          thead.appendChild(hrow);
          tbl.appendChild(thead);

          var tbody = el('tbody');
          var skills = side.profile.skills || [];
          for (var i = 0; i < skills.length; i++) {
            var sk = skills[i];
            var tr = el('tr');
            tr.appendChild(el('td', '', sk.name || sk.id));
            var catTd = el('td');
            var badge = el('span', 'pf-badge ' + (sk.category || 'normal'), sk.category || 'normal');
            catTd.appendChild(badge);
            tr.appendChild(catTd);
            tr.appendChild(el('td', '', formatMotionLabel(sk.input)));
            tr.appendChild(el('td', '', sk.meterCost ? String(sk.meterCost) : '—'));
            tr.appendChild(el('td', '', sk.hit ? String(sk.hit.damage) : '—'));
            tr.appendChild(el('td', '', Array.isArray(sk.cancelInto) && sk.cancelInto.length ? sk.cancelInto.join(', ') : '—'));
            tbody.appendChild(tr);
          }
          tbl.appendChild(tbody);
          card.appendChild(tbl);
        });

        modal.appendChild(card);
        modal.addEventListener('click', function (e) { if (e.target === modal) closeModal(); });
        root.appendChild(modal);
        activeModal = modal;
      }

      function openRemapModal() {
        closeModal();
        var modal = el('div', 'pf-modal');
        var card = el('div', 'pf-card');
        var head = el('div', 'pf-card-head');
        head.appendChild(el('span', 'pf-card-title', '按键重映射 / Key Remap'));
        var closeBtn = el('button', 'pf-btn', '关闭');
        closeBtn.type = 'button';
        closeBtn.addEventListener('click', closeModal);
        head.appendChild(closeBtn);
        card.appendChild(head);

        var hint = el('div', 'pf-label', '点击任意动作按钮后，按下新键盘键或手柄键即可绑定（Esc 取消）。更改自动保存。');
        hint.style.marginBottom = '10px';
        card.appendChild(hint);

        var activeCapture = null;
        function stopCapture() {
          if (activeCapture) {
            if (activeCapture.onKey) window.removeEventListener('keydown', activeCapture.onKey, true);
            if (activeCapture.rafId) window.cancelAnimationFrame(activeCapture.rafId);
            activeCapture.btn.textContent = activeCapture.origText;
            activeCapture = null;
          }
        }
        remapCleanup = stopCapture;

        function applyUpdatedMap(mapKey) {
          if (mapKey === 'gamepad') {
            if (device1 && p1Ctrl.indexOf('gamepad:') === 0) device1.setKeyMap(customKeyMaps.gamepad);
            if (device2 && p2Ctrl.indexOf('gamepad:') === 0) device2.setKeyMap(customKeyMaps.gamepad);
          } else {
            if (device1 && p1Ctrl === mapKey) device1.setKeyMap(customKeyMaps[mapKey]);
            if (device2 && p2Ctrl === mapKey) device2.setKeyMap(customKeyMaps[mapKey]);
          }
        }

        ['keyboard-p1', 'keyboard-p2'].forEach(function (mapKey) {
          var sectionTitle = el('div', 'pf-label', mapKey === 'keyboard-p1' ? 'Keyboard P1' : 'Keyboard P2');
          sectionTitle.style.color = '#f8fafc';
          sectionTitle.style.fontWeight = '700';
          sectionTitle.style.margin = '6px 0';
          card.appendChild(sectionTitle);

          var grid = el('div', 'pf-remap-grid');
          REMAP_ACTIONS.forEach(function (act) {
            var item = el('div', 'pf-remap-item');
            item.appendChild(el('span', '', act));
            var curCodes = customKeyMaps[mapKey][act] || [];
            var btn = el('button', 'pf-btn pf-remap-key', curCodes[0] || '—');
            btn.type = 'button';
            btn.addEventListener('click', function () {
              stopCapture();
              var origText = btn.textContent;
              btn.textContent = '按键...';
              var onKey = function (ev) {
                ev.preventDefault();
                ev.stopPropagation();
                if (ev.code === 'Escape') {
                  stopCapture();
                  return;
                }
                customKeyMaps[mapKey][act] = [ev.code];
                btn.textContent = ev.code;
                window.removeEventListener('keydown', onKey, true);
                activeCapture = null;
                applyUpdatedMap(mapKey);
                savePrefs();
              };
              activeCapture = { onKey: onKey, rafId: 0, btn: btn, origText: origText };
              window.addEventListener('keydown', onKey, true);
            });
            item.appendChild(btn);
            grid.appendChild(item);
          });
          card.appendChild(grid);
        });

        // 手柄按键重映射分区（按任意手柄按键捕获索引，Esc 取消）
        var connectedCount = InputCore.listConnectedGamepads().length;
        var gpTitle = el('div', 'pf-label', 'Gamepad (已连接 ' + connectedCount + ' 个手柄)');
        gpTitle.style.color = '#f8fafc';
        gpTitle.style.fontWeight = '700';
        gpTitle.style.margin = '6px 0';
        card.appendChild(gpTitle);

        var gpGrid = el('div', 'pf-remap-grid');
        REMAP_ACTIONS.forEach(function (act) {
          var item = el('div', 'pf-remap-item');
          item.appendChild(el('span', '', act));
          var curIdx = customKeyMaps.gamepad[act] || [];
          var btn = el('button', 'pf-btn pf-remap-key', curIdx.length ? ('B' + curIdx[0]) : '—');
          btn.type = 'button';
          btn.addEventListener('click', function () {
            stopCapture();
            if (typeof navigator === 'undefined' || typeof navigator.getGamepads !== 'function') return;
            var origText = btn.textContent;
            btn.textContent = '手柄键...';
            // 记录点击瞬间已按住的键，仅响应新按下的按钮索引
            var baseline = {};
            try {
              var initPads = navigator.getGamepads() || [];
              for (var ip = 0; ip < initPads.length; ip++) {
                var p0 = initPads[ip];
                if (!p0 || !p0.buttons) continue;
                for (var ib = 0; ib < p0.buttons.length; ib++) {
                  var b0 = p0.buttons[ib];
                  if (b0 && (b0.pressed || (typeof b0.value === 'number' && b0.value > 0.5))) {
                    baseline[ip + ':' + ib] = true;
                  }
                }
              }
            } catch (_) {}
            var onEsc = function (ev) {
              if (ev.code === 'Escape') {
                ev.preventDefault();
                ev.stopPropagation();
                stopCapture();
              }
            };
            var cap = { onKey: onEsc, rafId: 0, btn: btn, origText: origText };
            activeCapture = cap;
            window.addEventListener('keydown', onEsc, true);

            function pollGamepad() {
              if (disposed || activeCapture !== cap) return;
              try {
                var pads = navigator.getGamepads() || [];
                for (var pi = 0; pi < pads.length; pi++) {
                  var gp = pads[pi];
                  if (!gp || gp.connected === false || !gp.buttons) continue;
                  for (var bi = 0; bi < gp.buttons.length; bi++) {
                    var bt = gp.buttons[bi];
                    var down = bt && (bt.pressed || (typeof bt.value === 'number' && bt.value > 0.5));
                    if (down && !baseline[pi + ':' + bi]) {
                      customKeyMaps.gamepad[act] = [bi];
                      btn.textContent = 'B' + bi;
                      window.removeEventListener('keydown', onEsc, true);
                      activeCapture = null;
                      applyUpdatedMap('gamepad');
                      savePrefs();
                      return;
                    }
                  }
                }
              } catch (_) {}
              cap.rafId = window.requestAnimationFrame(pollGamepad);
            }
            cap.rafId = window.requestAnimationFrame(pollGamepad);
          });
          item.appendChild(btn);
          gpGrid.appendChild(item);
        });
        card.appendChild(gpGrid);

        var resetBtn = el('button', 'pf-btn', '恢复默认键位');
        resetBtn.type = 'button';
        resetBtn.addEventListener('click', function () {
          stopCapture();
          customKeyMaps['keyboard-p1'] = cloneMap(InputCore.DEFAULT_KEY_MAPS['keyboard-p1']);
          customKeyMaps['keyboard-p2'] = cloneMap(InputCore.DEFAULT_KEY_MAPS['keyboard-p2']);
          customKeyMaps.gamepad = cloneMap(InputCore.DEFAULT_KEY_MAPS.gamepad);
          savePrefs();
          applyUpdatedMap('keyboard-p1');
          applyUpdatedMap('keyboard-p2');
          applyUpdatedMap('gamepad');
          openRemapModal();
        });
        card.appendChild(resetBtn);

        modal.appendChild(card);
        modal.addEventListener('click', function (e) { if (e.target === modal) closeModal(); });
        root.appendChild(modal);
        activeModal = modal;
      }

      var modeSel, p1CharSel, p2CharSel, p1CtrlSel, p2CtrlSel;

      function applyModePreset(mode) {
        matchMode = mode;
        if (mode === 'pvai') {
          p1Ctrl = 'keyboard-p1';
          if (p2Ctrl.indexOf('ai:') !== 0) p2Ctrl = 'ai:normal';
        } else if (mode === 'pvp') {
          p1Ctrl = 'keyboard-p1';
          p2Ctrl = 'keyboard-p2';
        } else if (mode === 'aivai') {
          if (p1Ctrl.indexOf('ai:') !== 0) p1Ctrl = 'ai:normal';
          if (p2Ctrl.indexOf('ai:') !== 0) p2Ctrl = 'ai:normal';
        } else if (mode === 'training') {
          p1Ctrl = 'keyboard-p1';
          p2Ctrl = 'ai:easy';
        }
        if (p1CtrlSel) p1CtrlSel.value = p1Ctrl;
        if (p2CtrlSel) p2CtrlSel.value = p2Ctrl;
        savePrefs();
        startMatch();
      }

      function refreshSelectOptions() {
        var gpList = InputCore.listConnectedGamepads();
        var ctrlOpts = buildControlOptions(gpList);

        function fillSelect(sel, items, curVal) {
          if (!sel) return;
          sel.innerHTML = '';
          for (var i = 0; i < items.length; i++) {
            var opt = el('option', '', items[i].label);
            opt.value = items[i].value;
            sel.appendChild(opt);
          }
          var exists = items.some(function (x) { return x.value === curVal; });
          sel.value = exists ? curVal : (items[0] ? items[0].value : '');
        }

        var charOpts = roster.map(function (r) { return { value: r.key, label: r.label }; });
        fillSelect(p1CharSel, charOpts, p1Choice);
        fillSelect(p2CharSel, charOpts, p2Choice);
        fillSelect(p1CtrlSel, ctrlOpts, p1Ctrl);
        fillSelect(p2CtrlSel, ctrlOpts, p2Ctrl);
        p1Choice = p1CharSel.value;
        p2Choice = p2CharSel.value;
        p1Ctrl = p1CtrlSel.value;
        p2Ctrl = p2CtrlSel.value;
      }

      function buildToolbar() {
        topbar.innerHTML = '';

        var modeGroup = el('div', 'pf-group');
        modeGroup.appendChild(el('span', 'pf-label', '模式'));
        modeSel = el('select', 'pf-select');
        [
          ['pvai', 'PvAI'],
          ['pvp', 'PvP'],
          ['aivai', 'AIvAI'],
          ['training', 'Training']
        ].forEach(function (pair) {
          var o = el('option', '', pair[1]);
          o.value = pair[0];
          modeSel.appendChild(o);
        });
        modeSel.value = matchMode;
        modeSel.addEventListener('change', function () { applyModePreset(modeSel.value); });
        modeGroup.appendChild(modeSel);
        topbar.appendChild(modeGroup);

        var p1Group = el('div', 'pf-group');
        p1Group.appendChild(el('span', 'pf-label', 'P1'));
        p1CharSel = el('select', 'pf-select');
        p1CtrlSel = el('select', 'pf-select');
        p1CharSel.addEventListener('change', function () { p1Choice = p1CharSel.value; startMatch(); });
        p1CtrlSel.addEventListener('change', function () { p1Ctrl = p1CtrlSel.value; startMatch(); });
        p1Group.appendChild(p1CharSel);
        p1Group.appendChild(p1CtrlSel);
        topbar.appendChild(p1Group);

        var p2Group = el('div', 'pf-group');
        p2Group.appendChild(el('span', 'pf-label', 'P2'));
        p2CharSel = el('select', 'pf-select');
        p2CtrlSel = el('select', 'pf-select');
        p2CharSel.addEventListener('change', function () { p2Choice = p2CharSel.value; startMatch(); });
        p2CtrlSel.addEventListener('change', function () { p2Ctrl = p2CtrlSel.value; startMatch(); });
        p2Group.appendChild(p2CharSel);
        p2Group.appendChild(p2CtrlSel);
        topbar.appendChild(p2Group);

        var restartBtn = el('button', 'pf-btn is-primary', '开战 / 重开');
        restartBtn.type = 'button';
        restartBtn.addEventListener('click', startMatch);
        topbar.appendChild(restartBtn);

        topbar.appendChild(el('span', 'pf-spacer'));

        var histBtn = el('button', 'pf-btn' + (showInputHistory ? ' is-on' : ''), '输入 HUD');
        histBtn.type = 'button';
        histBtn.addEventListener('click', function () {
          showInputHistory = !showInputHistory;
          histBtn.classList.toggle('is-on', showInputHistory);
          savePrefs();
        });
        topbar.appendChild(histBtn);

        var boxBtn = el('button', 'pf-btn' + (showBoxes ? ' is-on' : ''), '判定框');
        boxBtn.type = 'button';
        boxBtn.addEventListener('click', function () {
          showBoxes = !showBoxes;
          boxBtn.classList.toggle('is-on', showBoxes);
          savePrefs();
        });
        topbar.appendChild(boxBtn);

        var moveBtn = el('button', 'pf-btn', '出招表');
        moveBtn.type = 'button';
        moveBtn.addEventListener('click', openMoveListModal);
        topbar.appendChild(moveBtn);

        var remapBtn = el('button', 'pf-btn', '键位映射');
        remapBtn.type = 'button';
        remapBtn.addEventListener('click', openRemapModal);
        topbar.appendChild(remapBtn);

        var llmBtn = el('button', 'pf-btn' + (llmLinesEnabled ? ' is-on' : ''), 'LLM 台词');
        llmBtn.type = 'button';
        llmBtn.addEventListener('click', function () {
          llmLinesEnabled = !llmLinesEnabled;
          llmBtn.classList.toggle('is-on', llmLinesEnabled);
          if (!llmLinesEnabled) abortAllLlm();
        });
        topbar.appendChild(llmBtn);

        refreshSelectOptions();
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

      function drawWithPaletteFilter(targetCtx, filterStr, fn) {
        if (!filterStr || !('filter' in targetCtx)) {
          return fn();
        }
        var prevFilter = targetCtx.filter;
        targetCtx.save();
        targetCtx.filter = filterStr;
        try {
          return fn();
        } finally {
          targetCtx.filter = prevFilter;
          targetCtx.restore();
        }
      }

      function renderFighter(fighter, clock, asset, pt, groundY) {
        Render2D.drawGroundShadow(ctx, pt.x, groundY, 44 * pt.zoom, fighter.y * pt.zoom, { maxHeight: 320 * pt.zoom });
        if (asset && asset.source) {
          if (asset.isSingleImage) {
            var baseScale = (fighter.archetype === 'heavy' ? 1.08 : (fighter.archetype === 'rushdown' ? 0.90 : 0.98)) * pt.zoom;
            var drawH = 148 * baseScale;
            var aspect = (asset.height > 0 ? asset.width / asset.height : 1);
            var drawW = drawH * Math.max(0.5, Math.min(1.6, aspect));
            var squashY = fighter.state === 'crouch' ? 0.72 : (fighter.state === 'attack' && fighter.movePhase === 'active' ? 1.06 : 1.0);
            var squashX = fighter.state === 'crouch' ? 1.18 : (fighter.state === 'attack' && fighter.movePhase === 'active' ? 1.12 : 1.0);
            drawWithPaletteFilter(ctx, asset.paletteFilter, function () {
              Render2D.drawPetFrame(ctx, asset.source, {
                x: pt.x,
                y: pt.y,
                width: drawW,
                height: drawH,
                facing: fighter.facing,
                squashX: squashX,
                squashY: squashY,
                flashAlpha: fighter.flashFrames > 0 ? 0.75 : 0
              });
            });
          } else {
            var frame = clock.getCurrentFrame();
            var sheetEntry = (frame.sheet && asset.sheets && asset.sheets[frame.sheet]) || asset.primary || asset;
            var sheetScale = (fighter.archetype === 'heavy' ? 0.92 : 0.78) * pt.zoom;
            drawWithPaletteFilter(ctx, asset.paletteFilter, function () {
              Render2D.drawPetFrame(ctx, {
                image: sheetEntry.source,
                sx: frame.sx,
                sy: frame.sy,
                sw: frame.sw,
                sh: frame.sh
              }, {
                x: pt.x,
                y: pt.y,
                scale: sheetScale,
                facing: fighter.facing,
                flashAlpha: fighter.flashFrames > 0 ? 0.75 : 0
              });
            });
          }
        } else {
          drawProceduralFighter(ctx, pt, fighter, timeSec);
        }
      }

      function stepSimulation() {
        if (!match) return;
        var stBefore = match.getState();
        var in1 = ai1 ? ai1.nextInput(stBefore, 'p1') : (device1 ? device1.sample() : { rawDir: 5, buttons: [] });
        var in2 = ai2 ? ai2.nextInput(stBefore, 'p2') : (device2 ? device2.sample() : { rawDir: 5, buttons: [] });
        var res = match.stepFrame(in1, in2);
        fx.consumeEvents(res.events, camera);
        fx.update(FIXED_DT);
        camera.update(res.state.p1, res.state.p2);

        if (p1Clock) {
          p1Clock.setAnimation(res.state.p1.displayAnim);
          if (res.state.p1.moveTotal > 0) p1Clock.setNormalizedProgress(res.state.p1.moveFrame / res.state.p1.moveTotal);
          else p1Clock.step(FIXED_DT * 1000);
        }
        if (p2Clock) {
          p2Clock.setAnimation(res.state.p2.displayAnim);
          if (res.state.p2.moveTotal > 0) p2Clock.setNormalizedProgress(res.state.p2.moveFrame / res.state.p2.moveTotal);
          else p2Clock.step(FIXED_DT * 1000);
        }

        if (res.state.phase === 'match_end' && lastMatchEndSentRound !== res.state.round) {
          lastMatchEndSentRound = res.state.round;
          if (llmLinesEnabled) {
            maybeSpeakLine('p1', res.state.winner === 'p1' ? 'victory' : 'defeat');
            maybeSpeakLine('p2', res.state.winner === 'p2' ? 'victory' : 'defeat');
          }
        }
      }

      function drawFrame() {
        var sz = syncCanvasSize();
        ctx.save();
        ctx.setTransform(sz.dpr, 0, 0, sz.dpr, 0, 0);
        var groundY = Math.round(sz.h * 0.84);
        var toScreen = function (wx, wy) {
          return camera.worldToScreen(wx, wy, sz.w, sz.h, groundY);
        };

        drawArenaBackground(ctx, sz.w, sz.h, groundY, camera.getState());
        camera.drawSuperOverlay(ctx, sz.w, sz.h, groundY);

        if (match) {
          var st = match.getState();
          renderFighter(st.p1, p1Clock, p1Asset, toScreen(st.p1.x, st.p1.y), groundY);
          renderFighter(st.p2, p2Clock, p2Asset, toScreen(st.p2.x, st.p2.y), groundY);
          fx.drawProjectiles(ctx, st.projectiles, toScreen);
          fx.drawWorld(ctx, toScreen);
          Render2D.drawFighterHUD(ctx, sz.w, sz.h, st, {
            showInputHistory: showInputHistory,
            showBoxes: showBoxes,
            toScreen: toScreen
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
        if (!disposed) refreshSelectOptions();
      });

      function onResize() {
        if (!disposed) drawFrame();
      }
      window.addEventListener('resize', onResize);

      function hydrateFromHost() {
        var stateP = (typeof host.loadState === 'function')
          ? host.loadState().catch(function () { return null; })
          : Promise.resolve(null);
        var petP = (typeof host.getPetState === 'function')
          ? host.getPetState().catch(function () { return null; })
          : Promise.resolve(null);

        Promise.all([stateP, petP]).then(function (arr) {
          if (disposed) return;
          var saved = arr[0];
          if (saved && typeof saved === 'object') {
            if (saved.keyMaps && typeof saved.keyMaps === 'object') {
              if (saved.keyMaps['keyboard-p1']) customKeyMaps['keyboard-p1'] = cloneMap(saved.keyMaps['keyboard-p1']);
              if (saved.keyMaps['keyboard-p2']) customKeyMaps['keyboard-p2'] = cloneMap(saved.keyMaps['keyboard-p2']);
              if (saved.keyMaps.gamepad) customKeyMaps.gamepad = cloneMap(saved.keyMaps.gamepad);
            }
            if (typeof saved.showInputHistory === 'boolean') showInputHistory = saved.showInputHistory;
            if (typeof saved.showBoxes === 'boolean') showBoxes = saved.showBoxes;
            if (saved.matchMode === 'pvai' || saved.matchMode === 'pvp' || saved.matchMode === 'aivai' || saved.matchMode === 'training') {
              matchMode = saved.matchMode;
              if (matchMode === 'pvp') {
                p1Ctrl = 'keyboard-p1';
                p2Ctrl = 'keyboard-p2';
              } else if (matchMode === 'aivai') {
                p1Ctrl = 'ai:normal';
                p2Ctrl = 'ai:normal';
              } else if (matchMode === 'training') {
                p1Ctrl = 'keyboard-p1';
                p2Ctrl = 'ai:easy';
              }
            }
          }

          var snap = arr[1];
          if (snap && typeof snap === 'object') {
            var nextRoster = [];
            var builtins = Array.isArray(snap.builtinPets) ? snap.builtinPets : [];
            var customs = (snap.config && Array.isArray(snap.config.customPets)) ? snap.config.customPets : [];
            var instances = (snap.config && Array.isArray(snap.config.instances)) ? snap.config.instances : [];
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
                model: '',
                manifest: { id: bp.id, displayName: bp.label || bp.id, sprite: bp.sprite || null, combat: { archetype: 'shoto' } },
                overrides: {}
              };
              nextRoster.push(entry);
              if (typeof host.getPetManifest === 'function') {
                manifestPromises.push(host.getPetManifest(bp.id).then(function (ex) {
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
                model: '',
                manifest: { id: cp.id, displayName: cp.label || cp.id, sprite: cp.sprite || null },
                overrides: {}
              };
              nextRoster.push(entry);
              if (typeof host.getPetManifest === 'function') {
                manifestPromises.push(host.getPetManifest(cp.id).then(function (ex) {
                  if (ex && typeof ex === 'object') {
                    entry.manifest = Object.assign({}, entry.manifest, ex);
                    if (ex.combat && ex.combat.archetype) entry.archetype = ex.combat.archetype;
                  }
                }).catch(function () {}));
              }
            });

            Promise.all(manifestPromises).then(function () {
              if (disposed) return;
              // 叠加场上实例（带独立昵称、模型、性格与战斗原型覆盖）
              instances.forEach(function (inst) {
                var base = nextRoster.find(function (x) { return x.petId === inst.petId; });
                if (!base) return;
                nextRoster.push({
                  key: 'inst:' + inst.id,
                  petId: inst.petId,
                  fileName: base.fileName || '',
                  sheets: base.sheets || null,
                  label: (inst.name || base.label) + ' (场上)',
                  archetype: inst.combatArchetype || base.archetype,
                  url: base.url,
                  isSingleImage: base.isSingleImage,
                  model: inst.model || '',
                  manifest: base.manifest,
                  overrides: {
                    id: inst.id,
                    name: inst.name || '',
                    personaPrompt: inst.personaPrompt || '',
                    traits: inst.traits || null,
                    combatArchetype: inst.combatArchetype || ''
                  }
                });
              });

              var primaryBase = nextRoster[0] || buildFallbackRoster()[0];
              if (!nextRoster.some(function (r) { return r.archetype === 'rushdown'; })) {
                nextRoster.push(makePaletteVariant(primaryBase, 'noir', 'Noir Ojousama (Rushdown)', 'rushdown', 'hue-rotate(195deg) saturate(0.85) brightness(0.92)'));
              }
              if (!nextRoster.some(function (r) { return r.archetype === 'heavy'; })) {
                nextRoster.push(makePaletteVariant(primaryBase, 'crimson', 'Crimson Ojousama (Heavy)', 'heavy', 'hue-rotate(-32deg) saturate(1.35) brightness(0.90) contrast(1.06)'));
              }
              if (nextRoster.length >= 2) {
                roster = nextRoster;
                p1Choice = roster[0].key;
                p2Choice = pickInitialP2Choice(roster, roster[0]);
              }
              buildToolbar();
              startMatch();
            });
            return;
          }

          buildToolbar();
          startMatch();
        });
      }

      buildToolbar();
      startMatch();
      hydrateFromHost();
      rafId = window.requestAnimationFrame(loop);

      function dispose() {
        if (disposed) return;
        disposed = true;
        if (rafId) {
          window.cancelAnimationFrame(rafId);
          rafId = 0;
        }
        closeModal();
        abortAllLlm();
        destroyDevices();
        if (gpListener) {
          gpListener.destroy();
          gpListener = null;
        }
        window.removeEventListener('resize', onResize);
        if (bubbleTimers.p1) { clearTimeout(bubbleTimers.p1); bubbleTimers.p1 = 0; }
        if (bubbleTimers.p2) { clearTimeout(bubbleTimers.p2); bubbleTimers.p2 = 0; }
        fx.clear();
        assetLoader.clear();
        container.innerHTML = '';
        if (window.__trgame === trgameHandle) {
          window.__trgame = null;
        }
      }

      var trgameHandle = {
        getState: function () { return match ? match.getState() : null; },
        get match() { return match; },
        dispose: dispose
      };
      window.__trgame = trgameHandle;
      return trgameHandle;
    }
  });
})();
