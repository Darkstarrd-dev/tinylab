// ===================== Assistant Demo Page (header nav F6) =====================
// 2D 精灵全形态测试台（覆盖 Scroller 4 态 / Topdown 3 态 / Isometric 1 态共 7+1 形态）。
// 渲染当前激活的桌面宠物（Settings > Desktop Pet：内置 Neko Ojousama v3 多图集
// 或自定义单图 / 多图集 .codex-pet bundle），消费 /api/pet/manifest/{id} 的
// locomotion 扩展元数据，支持跨图集脚底锚点稳定、连字符+下划线双向别名、
// 自动水平镜像（原生左向不二次翻转）、轻量程序化玫瑰魔法弹幕与等距网格寻路。
//
// 全部状态仅驻留在 Demo 页模块内存中，不侵入全局 Desktop Pet 悬浮窗行为。
//
// 复用后端只读接口（无新增端点）：
//   - GET /api/pet/state                  -> 激活宠物与多图集元数据
//   - GET /api/pet/manifest/{id}          -> locomotion 朝向策略、镜像与弹幕样式
//   - GET /api/pet/assets/{id}/{fileName} -> 图集 / 单图资源
//   - 本地文件选择 + ObjectURL             -> 背景图预览
//
// 测试缝：window.__ademo 暴露状态机、实体、粒子池、等距网格与 step() 供 VM 无头回归测试。
'use strict';

// ---- 可调物理与上限常量 ------------------------------------------------------
var ADEMO_GRAVITY = 2200;            // px/s^2
var ADEMO_JUMP_VEL = 760;            // px/s
var ADEMO_SPEED_SLOW = 70;           // Shift 慢走
var ADEMO_SPEED_WALK = 160;          // 默认走
var ADEMO_SPEED_RUN = 340;           // Ctrl 奔跑
var ADEMO_FASTFALL = 1400;           // 空中按 ↓ 额外下落加速度
var ADEMO_TERMINAL_VY = 1600;
var ADEMO_MIN_BODY = 8;              // px，最小可绘制碰撞体边长
var ADEMO_ATTACK_MS = 400;           // 攻击事件保持时长
var ADEMO_CROUCH_SCALE = 0.65;       // 下蹲碰撞箱高度比例（缩小 35%）
var ADEMO_DASH_SPEED = 560;          // px/s，短程冲刺速度
var ADEMO_DASH_MS = 180;             // ms，冲刺持续时间
var ADEMO_DASH_COOLDOWN_MS = 420;    // ms，冲刺冷却时间
var ADEMO_DOUBLE_TAP_MS = 260;       // ms，双击左/右触发冲刺窗口
var ADEMO_SHOOT_COOLDOWN_MS = 140;   // ms，连射节流间隔
var ADEMO_PROJ_SPEED = 620;          // px/s，玫瑰魔法弹速度
var ADEMO_PROJ_LIFE_MS = 2200;       // ms，弹幕最大存活时间
var ADEMO_PROJ_RADIUS = 7;           // px，弹幕碰撞半径
var ADEMO_PROJ_MAX = 48;             // 在途弹幕硬上限
var ADEMO_SPARK_MAX = 64;            // 消散花瓣火花硬上限
var ADEMO_BEATEMUP_BAND_TOP = 0.56;  // 2.5D 清版可行走纵深带上边界比例
var ADEMO_ISO_COLS = 10;             // 等距战棋网格列数
var ADEMO_ISO_ROWS = 10;             // 等距战棋网格行数
var ADEMO_ISO_TILE_W = 64;           // 标准 2:1 等距菱形宽
var ADEMO_ISO_TILE_H = 32;           // 标准 2:1 等距菱形高
var ADEMO_ISO_SPEED = 175;           // px/s，等距沿路径移动速度
var ADEMO_ISO_DIR_COOLDOWN_MS = 90;  // ms，方向键逐格步进最短间隔

// ---- 7+1 全形态两级菜单定义 --------------------------------------------------
var ADEMO_TYPES = {
  scroller: ['Platformer', 'RunAndGun', 'BeatEmUp', 'SideSTG'],
  topdown: ['ARPG', 'VertSTG', 'Survivor'],
  isometric: ['Tactic']
};

var ADEMO_MODE_KEYS = {
  'scroller/Platformer': 'platformer',
  'scroller/RunAndGun': 'run-and-gun',
  'scroller/BeatEmUp': 'beat-em-up',
  'scroller/SideSTG': 'side-stg',
  'topdown/ARPG': 'arpg-8dir',
  'topdown/VertSTG': 'vert-stg',
  'topdown/Survivor': 'survivor',
  'isometric/Tactic': 'iso-tactic'
};

var ADEMO_DEFAULT_FACING_POLICIES = {
  platformer: 'auto-lr',
  'run-and-gun': 'auto-lr',
  'beat-em-up': 'lock-lr-on-z',
  'side-stg': 'lock-right',
  'arpg-8dir': '8dir',
  'vert-stg': 'lock-up',
  survivor: 'aim-lr',
  'iso-tactic': '8dir'
};

var ADEMO_DEFAULT_PROJECTILE_STYLE = {
  color: '#f43f5e',
  accentColor: '#fda4af',
  shape: 'rose-orb'
};

// ---- 会话内持久化状态（模块生命周期） ----------------------------------------
var ademoPersist = {
  bgPath: '',
  bgUrl: '',
  bgMode: 'fit-width',
  bodies: [],
  scale: 1,
  type1: 'scroller',
  type2: 'Platformer'
};

// 当前 Demo 页激活页签：'ademo' | 'games'。
var ademoActiveTab = 'ademo';

// ---- 单次渲染运行时句柄（cleanupAssistantDemo 释放） -------------------------
var ademoRt = null;
var ademoLoadGen = 0;

// 逻辑时钟（ms）：随 ademoStep 推进，确保 VM 无头测试中冷却与时长确定可控。
var ademoClockMs = 1;

// 双击方向冲刺检测（真实键盘时间戳）。
var ademoLastTap = { key: '', ts: 0 };

// 当前生效的 locomotion 策略（来自 GET /api/pet/manifest/{id}，缺失时降级默认）。
var ademoLocomotion = ademoDefaultLocomotion();
var ademoDefaultAnimName = 'idle';

// ---- 输入状态 ----------------------------------------------------------------
var ademoKeys = {
  left: false,
  right: false,
  up: false,
  down: false,
  shift: false,
  ctrl: false,
  shoot: false,
  block: false
};

// ---- 弹幕与火花对象池（严格上限，防内存泄漏） --------------------------------
var ademoProjectiles = [];
var ademoSparks = [];

// ---- 内联 SVG 图标（零外部资源） ---------------------------------------------
var ADEMO_SVG_ADD_BODY = '<svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="3" width="18" height="18" rx="2"/><path d="M12 8v8M8 12h8"/></svg>';
var ADEMO_SVG_UNDO_BODY = '<svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="3" width="18" height="18" rx="2"/><path d="M9 14l-3-3 3-3"/><path d="M12 11H6"/></svg>';
var ADEMO_SVG_CLEAR_BODY = '<svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="3" width="18" height="18" rx="2"/><path d="M8 8l8 8M16 8l-8 8"/></svg>';
var ADEMO_SVG_FULLSCREEN = '<svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M8 3H5a2 2 0 0 0-2 2v3"/><path d="M16 3h3a2 2 0 0 1 2 2v3"/><path d="M8 21H5a2 2 0 0 1-2-2v-3"/><path d="M16 21h3a2 2 0 0 0 2-2v-3"/></svg>';
var ADEMO_SVG_CLOSE = '<svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>';

// ---- locomotion 协议清洗与策略辅助 -------------------------------------------
function ademoIsSafeKey(key) {
  return typeof key === 'string' && key.length > 0 && key !== '__proto__' && key !== 'constructor' && key !== 'prototype';
}

function ademoCloneDefaultPolicies() {
  var out = {};
  var keys = Object.keys(ADEMO_DEFAULT_FACING_POLICIES);
  for (var i = 0; i < keys.length; i++) {
    out[keys[i]] = ADEMO_DEFAULT_FACING_POLICIES[keys[i]];
  }
  return out;
}

function ademoDefaultLocomotion() {
  return {
    supportedModes: Object.keys(ADEMO_DEFAULT_FACING_POLICIES),
    defaultMode: 'platformer',
    facingPolicies: ademoCloneDefaultPolicies(),
    symmetricMirror: {
      horizontalMirrorRightToLeft: true,
      leftNativeAnimations: ['running-left']
    },
    projectileStyle: {
      color: ADEMO_DEFAULT_PROJECTILE_STYLE.color,
      accentColor: ADEMO_DEFAULT_PROJECTILE_STYLE.accentColor,
      shape: ADEMO_DEFAULT_PROJECTILE_STYLE.shape
    }
  };
}

function ademoApplyLocomotion(raw) {
  var def = ademoDefaultLocomotion();
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    ademoLocomotion = def;
    return ademoLocomotion;
  }
  var policies = ademoCloneDefaultPolicies();
  if (raw.facingPolicies && typeof raw.facingPolicies === 'object' && !Array.isArray(raw.facingPolicies)) {
    var pKeys = Object.keys(raw.facingPolicies);
    for (var i = 0; i < pKeys.length; i++) {
      var k = String(pKeys[i]).trim();
      var v = typeof raw.facingPolicies[pKeys[i]] === 'string' ? raw.facingPolicies[pKeys[i]].trim() : '';
      if (ademoIsSafeKey(k) && v) policies[k] = v;
    }
  }
  var mirror = def.symmetricMirror;
  if (raw.symmetricMirror && typeof raw.symmetricMirror === 'object' && !Array.isArray(raw.symmetricMirror)) {
    var allowFlip = typeof raw.symmetricMirror.horizontalMirrorRightToLeft === 'boolean'
      ? raw.symmetricMirror.horizontalMirrorRightToLeft
      : true;
    var leftList = [];
    var seen = Object.create(null);
    if (Array.isArray(raw.symmetricMirror.leftNativeAnimations)) {
      for (var j = 0; j < raw.symmetricMirror.leftNativeAnimations.length && leftList.length < 64; j++) {
        var name = typeof raw.symmetricMirror.leftNativeAnimations[j] === 'string'
          ? raw.symmetricMirror.leftNativeAnimations[j].trim()
          : '';
        if (name && ademoIsSafeKey(name) && !seen[name.toLowerCase()]) {
          seen[name.toLowerCase()] = true;
          leftList.push(name);
        }
      }
    }
    mirror = {
      horizontalMirrorRightToLeft: allowFlip,
      leftNativeAnimations: leftList
    };
  }
  var proj = def.projectileStyle;
  if (raw.projectileStyle && typeof raw.projectileStyle === 'object' && !Array.isArray(raw.projectileStyle)) {
    var ps = raw.projectileStyle;
    proj = {
      color: (typeof ps.color === 'string' && ps.color.trim()) ? ps.color.trim() : def.projectileStyle.color,
      accentColor: (typeof ps.accentColor === 'string' && ps.accentColor.trim()) ? ps.accentColor.trim() : def.projectileStyle.accentColor,
      shape: (typeof ps.shape === 'string' && ps.shape.trim()) ? ps.shape.trim() : def.projectileStyle.shape
    };
  }
  var modes = def.supportedModes;
  if (Array.isArray(raw.supportedModes) && raw.supportedModes.length > 0) {
    modes = [];
    var mSeen = Object.create(null);
    for (var m = 0; m < raw.supportedModes.length && modes.length < 32; m++) {
      var mv = typeof raw.supportedModes[m] === 'string' ? raw.supportedModes[m].trim() : '';
      if (mv && ademoIsSafeKey(mv) && !mSeen[mv]) {
        mSeen[mv] = true;
        modes.push(mv);
      }
    }
    if (!modes.length) modes = def.supportedModes;
  }
  ademoLocomotion = {
    supportedModes: modes,
    defaultMode: (typeof raw.defaultMode === 'string' && raw.defaultMode.trim()) ? raw.defaultMode.trim() : def.defaultMode,
    facingPolicies: policies,
    symmetricMirror: mirror,
    projectileStyle: proj
  };
  return ademoLocomotion;
}

function ademoModeKey(t1, t2) {
  var k1 = t1 || ademoPersist.type1;
  var k2 = t2 || ademoPersist.type2;
  var pair = k1 + '/' + k2;
  if (ADEMO_MODE_KEYS[pair]) return ADEMO_MODE_KEYS[pair];
  if (k1 === 'topdown') return 'survivor';
  if (k1 === 'isometric') return 'iso-tactic';
  return 'platformer';
}

function ademoFacingPolicy(t1, t2) {
  var mk = ademoModeKey(t1, t2);
  var policies = ademoLocomotion && ademoLocomotion.facingPolicies;
  if (policies && ademoIsSafeKey(mk) && policies[mk]) return policies[mk];
  return ADEMO_DEFAULT_FACING_POLICIES[mk] || 'auto-lr';
}

function ademoIsLeftNative(name) {
  if (!name) return false;
  var lc = String(name).toLowerCase();
  if (lc.slice(-5) === '-left' || lc.slice(-5) === '_left') return true;
  var list = (ademoLocomotion && ademoLocomotion.symmetricMirror && ademoLocomotion.symmetricMirror.leftNativeAnimations) || [];
  for (var i = 0; i < list.length; i++) {
    if (String(list[i]).toLowerCase() === lc) return true;
  }
  return false;
}

function ademoShouldMirror(stateName, facing) {
  if (facing !== -1) return false;
  var policy = ademoFacingPolicy();
  if (policy === 'lock-right' || policy === 'lock-up') return false;
  var mirrorCfg = ademoLocomotion && ademoLocomotion.symmetricMirror;
  if (mirrorCfg && mirrorCfg.horizontalMirrorRightToLeft === false) return false;
  if (!stateName) return false;
  // 原生左向动作（如 running-left / stg-vert-left / leftNativeAnimations）绝不二次翻转。
  if (ademoIsLeftNative(stateName)) return false;
  return true;
}

function ademoUsesGravity(mk) {
  return mk === 'platformer' || mk === 'run-and-gun';
}

function ademoCanShootMode(mk) {
  return mk === 'run-and-gun' || mk === 'side-stg' || mk === 'vert-stg' || mk === 'survivor';
}

function ademoCanDashMode(mk) {
  return mk === 'platformer' || mk === 'beat-em-up' || mk === 'arpg-8dir';
}

function ademoCanBlockMode(mk) {
  return mk === 'platformer' || mk === 'beat-em-up' || mk === 'arpg-8dir';
}

function ademoCanCrouchMode(mk) {
  return mk === 'platformer' || mk === 'run-and-gun';
}

function ademoPreservesFacingOnStop(mk) {
  return mk === 'arpg-8dir' || mk === 'iso-tactic';
}

// ---- 全屏控制 ----------------------------------------------------------------
function ademoIsFullscreen() {
  return document.body.classList.contains('demo-stage-fullscreen');
}
function ademoApplyFullscreenChrome() {
  var on = ademoIsFullscreen();
  var toolbarFs = document.querySelector('.demo-toolbar .demo-fs-btn');
  if (toolbarFs) {
    toolbarFs.setAttribute('aria-label', on ? t('demoExitFullscreen') : t('demoEnterFullscreen'));
    toolbarFs.setAttribute('data-tooltip', on ? t('demoExitFullscreen') : t('demoEnterFullscreen'));
  }
  var ademoExit = document.querySelector('.ademo-fs-exit');
  var dgExit = document.querySelector('.dg-fs-exit');
  if (ademoExit) ademoExit.style.display = (on && ademoActiveTab === 'ademo') ? '' : 'none';
  if (dgExit) dgExit.style.display = (on && ademoActiveTab === 'games') ? '' : 'none';
  if (typeof window.toggleNativeFullscreen === 'function') {
    try { window.toggleNativeFullscreen(on); } catch (e0) {}
  }
  if (on) {
    document.documentElement.requestFullscreen && document.documentElement.requestFullscreen().catch(function () {});
  } else {
    if (document.fullscreenElement) document.exitFullscreen && document.exitFullscreen().catch(function () {});
  }
  requestAnimationFrame(ademoResize);
  try { window.dispatchEvent(new Event('resize')); } catch (e1) {}
  ademoSyncToolbar();
  if (typeof dgSyncUi === 'function') try { dgSyncUi(); } catch (e2) {}
}
function ademoSetFullscreen(on) {
  var will = !!on;
  document.body.classList.toggle('demo-stage-fullscreen', will);
  if (ademoRt && ademoRt.wrap) ademoRt.wrap.classList.toggle('ademo-fullscreen', will);
  var dgRoot = document.querySelector('.dg-root');
  if (dgRoot) dgRoot.classList.toggle('dg-fullscreen', will && ademoActiveTab === 'games');
  ademoApplyFullscreenChrome();
}
function ademoToggleFullscreen() { ademoSetFullscreen(!ademoIsFullscreen()); }
function ademoIsFullscreenActive() {
  return document.body.classList.contains('demo-stage-fullscreen');
}
function ademoFullscreenBlocksShortcut(e) {
  if (!ademoIsFullscreenActive()) return false;
  var isCtrlF = (e.key === 'f' || e.key === 'F') && (e.ctrlKey || e.metaKey) && !e.altKey && !e.shiftKey;
  if (isCtrlF) return false;
  if (e.key === 'Escape') return false;
  return true;
}

// ---- 鼠标瞄准坐标（舞台 CSS px） --------------------------------------------
var ademoAim = { x: 0, y: 0, active: false };

// ---- 舞台尺寸（CSS px） ------------------------------------------------------
var ademoStage = { w: 800, h: 450 };

// ---- 实体状态 ----------------------------------------------------------------
var ademoEnt = {
  x: 40, y: 0, w: 48, h: 64,
  vx: 0, vy: 0,
  z: 0, vz: 0, jumpY: 0, jumpVy: 0,
  facing: 1,
  onGround: false,
  crouching: false,
  blocking: false,
  moveTarget: null,
  attackUntil: 0,
  dashUntil: 0,
  dashCooldownUntil: 0,
  dashDir: { x: 1, y: 0 },
  shootCooldownUntil: 0,
  aimDir: { x: 1, y: 0 },
  moveDir: { x: 0, y: 0 },
  lastDir8: { x: 0, y: 1 },
  isoCol: 4,
  isoRow: 4,
  isoPath: [],
  isoDirCooldownUntil: 0
};

// ---- 精灵状态机（支持连字符+下划线双向别名、定格帧与 fallback 标记） ---------
var ademoSM = (function () {
  var states = {};   // name -> {img, cols, rows, start, end, fps, frameW, frameH, mirror}
  var order = [];
  var current = null;
  var frameIdx = 0;
  var acc = 0;
  var frozen = false;
  var isFallback = false;
  var _mirrorPending = false;

  // 连字符标准名（.codex-pet v3）与历史下划线别名双向兼容，
  // 严格避免 move_right / walk-up-right 在有右向帧时误选到 left 原生帧。
  var EVENT_ALIASES = {
    idle: ['idle', 'stand', 'default', 'waving'],
    'idle-up': ['idle-up', 'idle_up', 'walk-up', 'walk_up', 'idle'],
    idle_up: ['idle-up', 'idle_up', 'walk-up', 'walk_up', 'idle'],
    'idle-down': ['idle-down', 'idle_down', 'idle'],
    idle_down: ['idle-down', 'idle_down', 'idle'],
    'idle-right': ['idle-right', 'idle_right', 'fight-idle', 'idle'],
    idle_right: ['idle-right', 'idle_right', 'fight-idle', 'idle'],

    // 横向 / 八方向移动（连字符与下划线双入口）
    move_left: ['move_left', 'move-left', 'running-left', 'walk-left', 'walk_left', 'walk_l', 'left_walk', 'running-right', 'walk-right', 'walk_right', 'walk', 'move', 'running'],
    'move-left': ['move-left', 'move_left', 'running-left', 'walk-left', 'walk_left', 'walk_l', 'left_walk', 'running-right', 'walk-right', 'walk_right', 'walk', 'move', 'running'],
    move_right: ['move_right', 'move-right', 'running-right', 'walk-right', 'walk_right', 'walk_r', 'right_walk', 'walk', 'move', 'running'],
    'move-right': ['move-right', 'move_right', 'running-right', 'walk-right', 'walk_right', 'walk_r', 'right_walk', 'walk', 'move', 'running'],
    move_up: ['walk-up', 'walk_up', 'move_up', 'move-up', 'up_walk', 'walk_north', 'walk', 'move', 'running'],
    'move-up': ['walk-up', 'walk_up', 'move-up', 'move_up', 'up_walk', 'walk_north', 'walk', 'move', 'running'],
    move_down: ['walk-down', 'walk_down', 'move_down', 'move-down', 'down_walk', 'walk_south', 'walk', 'move', 'running'],
    'move-down': ['walk-down', 'walk_down', 'move-down', 'move_down', 'down_walk', 'walk_south', 'walk', 'move', 'running'],
    move_up_left: ['walk-up-left', 'walk_up_left', 'move_up_left', 'move-up-left', 'walk_ul', 'walk_nw', 'walk-up-right', 'walk_up_right', 'walk-up', 'walk_up', 'running-left', 'walk', 'move', 'running'],
    'move-up-left': ['walk-up-left', 'walk_up_left', 'move-up-left', 'move_up_left', 'walk_ul', 'walk_nw', 'walk-up-right', 'walk_up_right', 'walk-up', 'walk_up', 'running-left', 'walk', 'move', 'running'],
    move_down_left: ['walk-down-left', 'walk_down_left', 'move_down_left', 'move-down-left', 'walk_dl', 'walk_sw', 'walk-down-right', 'walk_down_right', 'walk-down', 'walk_down', 'running-left', 'walk', 'move', 'running'],
    'move-down-left': ['walk-down-left', 'walk_down_left', 'move-down-left', 'move_down_left', 'walk_dl', 'walk_sw', 'walk-down-right', 'walk_down_right', 'walk-down', 'walk_down', 'running-left', 'walk', 'move', 'running'],
    move_up_right: ['walk-up-right', 'walk_up_right', 'move_up_right', 'move-up-right', 'walk_ur', 'walk_ne', 'walk-up', 'walk_up', 'running-right', 'walk-right', 'walk', 'move', 'running'],
    'move-up-right': ['walk-up-right', 'walk_up_right', 'move-up-right', 'move_up_right', 'walk_ur', 'walk_ne', 'walk-up', 'walk_up', 'running-right', 'walk-right', 'walk', 'move', 'running'],
    move_down_right: ['walk-down-right', 'walk_down_right', 'move_down_right', 'move-down-right', 'walk_dr', 'walk_se', 'walk-down', 'walk_down', 'running-right', 'walk-right', 'walk', 'move', 'running'],
    'move-down-right': ['walk-down-right', 'walk_down_right', 'move-down-right', 'move_down_right', 'walk_dr', 'walk_se', 'walk-down', 'walk_down', 'running-right', 'walk-right', 'walk', 'move', 'running'],

    walk: ['walk', 'move', 'running-right', 'running', 'run'],
    run: ['run', 'running-right', 'walk-forward', 'running', 'dash', 'walk', 'move'],
    walk_left: ['walk_left', 'walk-left', 'running-left', 'move_left', 'move-left', 'walk_l', 'left_walk', 'running-right', 'walk', 'move', 'running'],
    'walk-left': ['walk-left', 'walk_left', 'running-left', 'move-left', 'move_left', 'walk_l', 'left_walk', 'running-right', 'walk', 'move', 'running'],
    walk_right: ['walk_right', 'walk-right', 'running-right', 'move_right', 'move-right', 'walk_r', 'right_walk', 'walk', 'move', 'running'],
    'walk-right': ['walk-right', 'walk_right', 'running-right', 'move-right', 'move_right', 'walk_r', 'right_walk', 'walk', 'move', 'running'],
    run_left: ['run_left', 'run-left', 'running-left', 'running-right', 'move_left', 'move-left', 'run_l', 'run', 'running', 'dash', 'walk', 'move'],
    'run-left': ['run-left', 'run_left', 'running-left', 'running-right', 'move-left', 'move_left', 'run_l', 'run', 'running', 'dash', 'walk', 'move'],
    run_right: ['run_right', 'run-right', 'running-right', 'move_right', 'move-right', 'run_r', 'right_run', 'run', 'running', 'dash', 'walk', 'move'],
    'run-right': ['run-right', 'run_right', 'running-right', 'move-right', 'move_right', 'run_r', 'right_run', 'run', 'running', 'dash', 'walk', 'move'],
    walk_up: ['walk-up', 'walk_up', 'move_up', 'move-up', 'up_walk', 'walk_north', 'walk', 'move', 'running'],
    'walk-up': ['walk-up', 'walk_up', 'move-up', 'move_up', 'up_walk', 'walk_north', 'walk', 'move', 'running'],
    walk_down: ['walk-down', 'walk_down', 'move_down', 'move-down', 'down_walk', 'walk_south', 'walk', 'move', 'running'],
    'walk-down': ['walk-down', 'walk_down', 'move-down', 'move_down', 'down_walk', 'walk_south', 'walk', 'move', 'running'],
    walk_up_left: ['walk-up-left', 'walk_up_left', 'move_up_left', 'move-up-left', 'walk_ul', 'walk_nw', 'walk-up-right', 'walk_up_right', 'walk-up', 'walk_up', 'running-left', 'walk', 'move', 'running'],
    'walk-up-left': ['walk-up-left', 'walk_up_left', 'move-up-left', 'move_up_left', 'walk_ul', 'walk_nw', 'walk-up-right', 'walk_up_right', 'walk-up', 'walk_up', 'running-left', 'walk', 'move', 'running'],
    walk_down_left: ['walk-down-left', 'walk_down_left', 'move_down_left', 'move-down-left', 'walk_dl', 'walk_sw', 'walk-down-right', 'walk_down_right', 'walk-down', 'walk_down', 'running-left', 'walk', 'move', 'running'],
    'walk-down-left': ['walk-down-left', 'walk_down_left', 'move-down-left', 'move_down_left', 'walk_dl', 'walk_sw', 'walk-down-right', 'walk_down_right', 'walk-down', 'walk_down', 'running-left', 'walk', 'move', 'running'],
    walk_up_right: ['walk-up-right', 'walk_up_right', 'move_up_right', 'move-up-right', 'walk_ur', 'walk_ne', 'walk-up', 'walk_up', 'running-right', 'walk-right', 'walk', 'move', 'running'],
    'walk-up-right': ['walk-up-right', 'walk_up_right', 'move-up-right', 'move_up_right', 'walk_ur', 'walk_ne', 'walk-up', 'walk_up', 'running-right', 'walk-right', 'walk', 'move', 'running'],
    walk_down_right: ['walk-down-right', 'walk_down_right', 'move_down_right', 'move-down-right', 'walk_dr', 'walk_se', 'walk-down', 'walk_down', 'running-right', 'walk-right', 'walk', 'move', 'running'],
    'walk-down-right': ['walk-down-right', 'walk_down_right', 'move-down-right', 'move_down_right', 'walk_dr', 'walk_se', 'walk-down', 'walk_down', 'running-right', 'walk-right', 'walk', 'move', 'running'],

    // 跳跃 / 下蹲 / 瞄准射击
    jump: ['jump', 'jumping', 'jump-rise', 'leap'],
    fall: ['fall', 'jump-fall', 'jumping', 'jump', 'leap'],
    crouch: ['crouch', 'crouch_idle', 'crouch-idle', 'block-low', 'idle'],
    'crouch-walk': ['crouch-walk', 'crouch_walk', 'crouch', 'running-right', 'walk', 'move', 'running'],
    crouch_walk: ['crouch-walk', 'crouch_walk', 'crouch', 'running-right', 'walk', 'move', 'running'],
    'aim-right': ['aim-right', 'aim_right', 'atk-hp', 'waving', 'idle'],
    aim_right: ['aim-right', 'aim_right', 'atk-hp', 'waving', 'idle'],
    'aim-up': ['aim-up', 'aim_up', 'aim-right', 'aim_right', 'jumping', 'waving', 'idle'],
    aim_up: ['aim-up', 'aim_up', 'aim-right', 'aim_right', 'jumping', 'waving', 'idle'],
    'aim-diag-up': ['aim-diag-up', 'aim_diag_up', 'aim-up', 'aim-right', 'waving', 'idle'],
    aim_diag_up: ['aim-diag-up', 'aim_diag_up', 'aim-up', 'aim-right', 'waving', 'idle'],
    'aim-diag-down': ['aim-diag-down', 'aim_diag_down', 'aim-right', 'crouch', 'waving', 'idle'],
    aim_diag_down: ['aim-diag-down', 'aim_diag_down', 'aim-right', 'crouch', 'waving', 'idle'],
    'crouch-shoot': ['crouch-shoot', 'crouch_shoot', 'crouch', 'aim-right', 'idle'],
    crouch_shoot: ['crouch-shoot', 'crouch_shoot', 'crouch', 'aim-right', 'idle'],

    // 攻击 / 冲刺 / 防御
    attack: ['attack', 'atk-hp', 'atk_hp', 'shoot', 'hit', 'waving', 'review'],
    'atk-hp': ['atk-hp', 'atk_hp', 'atk-lp', 'attack', 'shoot', 'hit', 'waving', 'review'],
    atk_hp: ['atk-hp', 'atk_hp', 'atk-lp', 'attack', 'shoot', 'hit', 'waving', 'review'],
    'atk-up': ['atk-up', 'atk_up', 'atk-hp', 'atk_hp', 'attack', 'waving', 'idle'],
    atk_up: ['atk-up', 'atk_up', 'atk-hp', 'atk_hp', 'attack', 'waving', 'idle'],
    'atk-down': ['atk-down', 'atk_down', 'atk-hp', 'atk_hp', 'attack', 'waving', 'idle'],
    atk_down: ['atk-down', 'atk_down', 'atk-hp', 'atk_hp', 'attack', 'waving', 'idle'],
    'sp-projectile': ['sp-projectile', 'sp_projectile', 'atk-hp', 'attack', 'waving', 'idle'],
    sp_projectile: ['sp-projectile', 'sp_projectile', 'atk-hp', 'attack', 'waving', 'idle'],
    dash: ['dash', 'sp-rush', 'running-right', 'run', 'running', 'walk'],
    backdash: ['backdash', 'dash', 'jumping', 'running-left', 'idle'],
    'block-high': ['block-high', 'block_high', 'block', 'waiting', 'idle'],
    block_high: ['block-high', 'block_high', 'block', 'waiting', 'idle'],
    'block-low': ['block-low', 'block_low', 'block-high', 'block_high', 'crouch', 'waiting', 'idle'],
    block_low: ['block-low', 'block_low', 'block-high', 'block_high', 'crouch', 'waiting', 'idle'],

    // 横版 / 竖版 STG
    'stg-side-idle': ['stg-side-idle', 'stg_side_idle', 'jumping', 'fight-idle', 'idle'],
    stg_side_idle: ['stg-side-idle', 'stg_side_idle', 'jumping', 'fight-idle', 'idle'],
    'stg-side-up': ['stg-side-up', 'stg_side_up', 'stg-side-idle', 'stg_side_idle', 'jumping', 'idle'],
    stg_side_up: ['stg-side-up', 'stg_side_up', 'stg-side-idle', 'stg_side_idle', 'jumping', 'idle'],
    'stg-side-down': ['stg-side-down', 'stg_side_down', 'stg-side-idle', 'stg_side_idle', 'crouch', 'idle'],
    stg_side_down: ['stg-side-down', 'stg_side_down', 'stg-side-idle', 'stg_side_idle', 'crouch', 'idle'],
    'stg-vert-idle': ['stg-vert-idle', 'stg_vert_idle', 'walk-up', 'walk_up', 'jumping', 'idle'],
    stg_vert_idle: ['stg-vert-idle', 'stg_vert_idle', 'walk-up', 'walk_up', 'jumping', 'idle'],
    'stg-vert-left': ['stg-vert-left', 'stg_vert_left', 'stg-vert-idle', 'stg_vert_idle', 'walk-up', 'idle'],
    stg_vert_left: ['stg-vert-left', 'stg_vert_left', 'stg-vert-idle', 'stg_vert_idle', 'walk-up', 'idle'],
    'stg-vert-right': ['stg-vert-right', 'stg_vert_right', 'stg-vert-idle', 'stg_vert_idle', 'walk-up', 'idle'],
    stg_vert_right: ['stg-vert-right', 'stg_vert_right', 'stg-vert-idle', 'stg_vert_idle', 'walk-up', 'idle']
  };

  function normName(s) {
    return String(s || '').toLowerCase().replace(/_/g, '-');
  }

  function resolveAliases(names) {
    for (var i = 0; i < names.length; i++) {
      if (states[names[i]]) return { name: names[i], index: i };
    }
    return null;
  }

  function defaultName() {
    var hit = resolveAliases(EVENT_ALIASES.idle);
    return (hit && hit.name) || order[0] || null;
  }

  function register(name, def) {
    if (!name || states[name]) return false;
    var rawCols = Math.floor(Number(def.cols));
    var rawRows = Math.floor(Number(def.rows));
    var cols = Math.max(1, isFinite(rawCols) && rawCols > 0 ? rawCols : 1);
    var rows = Math.max(1, isFinite(rawRows) && rawRows > 0 ? rawRows : 1);
    var maxIdx = cols * rows - 1;
    var rawStart = Math.floor(Number(def.start));
    var start = Math.min(maxIdx, Math.max(0, isFinite(rawStart) ? rawStart : 0));
    var rawEnd = def.end === undefined ? start : Math.floor(Number(def.end));
    var end = Math.min(maxIdx, Math.max(start, isFinite(rawEnd) ? rawEnd : start));
    var rawFps = Number(def.fps);
    states[name] = {
      img: def.img || null,
      cols: cols,
      rows: rows,
      start: start,
      end: end,
      fps: Math.max(1, isFinite(rawFps) && rawFps > 0 ? rawFps : 8),
      frameW: (def.frameW || (def.img ? def.img.naturalWidth : 0)) / cols,
      frameH: (def.frameH || (def.img ? def.img.naturalHeight : 0)) / rows,
      mirror: !!def.mirror
    };
    order.push(name);
    if (!current) current = defaultName();
    return true;
  }

  function setEvent(ev, opts) {
    var freeze = !!(opts && opts.freezeFrame0);
    var candidates = EVENT_ALIASES[ev];
    if (!candidates && typeof ev === 'string' && ev) {
      candidates = [ev, ev.replace(/-/g, '_'), ev.replace(/_/g, '-')];
    }
    var hit = candidates ? resolveAliases(candidates) : null;
    var target = hit ? hit.name : defaultName();
    if (!target) {
      current = null;
      frozen = false;
      isFallback = false;
      return false;
    }
    if (!hit) {
      isFallback = true;
    } else if (normName(target) === normName(ev)) {
      isFallback = false;
    } else if (hit.index >= 2 && (target === 'idle' || target === 'default' || target === 'waving')) {
      isFallback = true;
    } else {
      isFallback = false;
    }

    if (target === current) {
      if (freeze && (!frozen || frameIdx !== 0)) {
        frameIdx = 0;
        acc = 0;
      }
      frozen = freeze;
      return true;
    }
    current = target;
    frameIdx = 0;
    acc = 0;
    frozen = freeze;
    return true;
  }

  function tick(dtMs) {
    var st = states[current];
    if (!st || frozen) return;
    acc += dtMs;
    var step = 1000 / st.fps;
    var frames = st.end - st.start + 1;
    while (acc >= step) {
      acc -= step;
      frameIdx = (frameIdx + 1) % frames;
    }
  }

  function frame() {
    var st = states[current];
    if (!st || !st.img || !st.frameW || !st.frameH) return null;
    var f = st.start + (frameIdx % (st.end - st.start + 1));
    return {
      img: st.img,
      sx: (f % st.cols) * st.frameW,
      sy: Math.floor(f / st.cols) * st.frameH,
      w: st.frameW,
      h: st.frameH
    };
  }

  function frameSize() {
    var st = states[current];
    return st && st.frameW > 0 && st.frameH > 0 ? { w: st.frameW, h: st.frameH } : null;
  }

  function baseFrameSize(preferredName) {
    var key = preferredName && states[preferredName] ? preferredName : null;
    if (!key) key = defaultName();
    var st = key ? states[key] : null;
    return st && st.frameW > 0 && st.frameH > 0 ? { w: st.frameW, h: st.frameH } : null;
  }

  function hasState(name) {
    return !!(name && states[name]);
  }

  return {
    register: register,
    setEvent: setEvent,
    tick: tick,
    frame: frame,
    frameSize: frameSize,
    baseFrameSize: baseFrameSize,
    hasState: hasState,
    current: function () { return current; },
    frameIndex: function () { return frameIdx; },
    isFrozen: function () { return frozen; },
    isFallback: function () { return isFallback; },
    currentIsLeftVariant: function () {
      return ademoIsLeftNative(current);
    },
    isMirrorPending: function () { return !!_mirrorPending; },
    aliases: EVENT_ALIASES,
    hasActions: function () { return order.length > 0; },
    reset: function () {
      states = {};
      order = [];
      current = null;
      frameIdx = 0;
      acc = 0;
      frozen = false;
      isFallback = false;
      _mirrorPending = false;
    },
    _state: function (name) { return states[name] || null; }
  };
})();

// ---- 实体基准尺寸与下蹲碰撞箱管理 ------------------------------------------
// 基准尺寸锁定自 defaultAnimation/idle，避免从 192x208 切到 256x256 宽格动作
// （如 atk-hp、aim-right、dash）时碰撞箱突变抖动。
function ademoFrameRef() {
  return ademoSM.baseFrameSize(ademoDefaultAnimName) || { w: 48, h: 64 };
}

function ademoStandHeight() {
  var ref = ademoFrameRef();
  return Math.max(4, ref.h * ademoPersist.scale);
}

function ademoCrouchHeight() {
  return Math.max(4, Math.round(ademoStandHeight() * ADEMO_CROUCH_SCALE));
}

function ademoRectOverlap(ax, ay, aw, ah, b) {
  return ax < b.x + b.w && ax + aw > b.x && ay < b.y + b.h && ay + ah > b.y;
}

function ademoCanStandUp() {
  var e = ademoEnt;
  var standH = ademoStandHeight();
  var bottom = e.y + e.h;
  var top = bottom - standH;
  if (top < 0) return false;
  var bodies = ademoPersist.bodies;
  for (var i = 0; i < bodies.length; i++) {
    if (ademoRectOverlap(e.x, top, e.w, standH, bodies[i])) return false;
  }
  return true;
}

function ademoSetCrouch(wantCrouch) {
  var e = ademoEnt;
  var mk = ademoModeKey();
  if (!ademoCanCrouchMode(mk)) {
    if (e.crouching) {
      var bottom0 = e.y + e.h;
      e.h = ademoStandHeight();
      e.y = bottom0 - e.h;
      e.crouching = false;
    }
    return false;
  }
  var bottom = e.y + e.h;
  if (wantCrouch) {
    if (!e.onGround) return e.crouching;
    var ch = ademoCrouchHeight();
    e.h = ch;
    e.y = bottom - ch;
    e.crouching = true;
    return true;
  }
  if (!e.crouching) return false;
  if (!ademoCanStandUp()) return true;
  var sh = ademoStandHeight();
  e.h = sh;
  e.y = bottom - sh;
  e.crouching = false;
  return false;
}

function ademoSyncEntitySize() {
  var ref = ademoFrameRef();
  var s = ademoPersist.scale;
  var nw = Math.max(4, ref.w * s);
  var standH = Math.max(4, ref.h * s);
  var nh = ademoEnt.crouching ? Math.max(4, Math.round(standH * ADEMO_CROUCH_SCALE)) : standH;
  var e = ademoEnt;
  e.x += (e.w - nw) / 2;
  e.y += e.h - nh;
  e.w = nw;
  e.h = nh;
  if (ademoModeKey() === 'beat-em-up') {
    if (e.z <= 0) e.z = e.y + e.h;
    e.y = e.z - e.jumpY - e.h;
  }
  ademoClampEntity();
  ademoSyncScaleControls();
}

function ademoApplyScale(s) {
  if (!(s > 0)) return;
  ademoPersist.scale = Math.min(1, Math.max(0.01, s));
  ademoSyncEntitySize();
}

function ademoSyncScaleControls() {
  if (!ademoRt || !ademoRt.wrap) return;
  var shellQ = function (sel) {
    var sh = document.querySelector('.demo-shell');
    return (sh && sh.querySelector(sel)) || ademoRt.wrap.querySelector(sel) || document.querySelector(sel);
  };
  var fs = ademoFrameRef();
  var slider = shellQ('.ademo-scale');
  if (slider && document.activeElement !== slider) slider.value = String(ademoPersist.scale);
  var wIn = shellQ('.ademo-scaleto-w');
  if (wIn && document.activeElement !== wIn) wIn.value = String(Math.round(fs.w * ademoPersist.scale));
  var hIn = shellQ('.ademo-scaleto-h');
  if (hIn && document.activeElement !== hIn) hIn.value = String(Math.round(fs.h * ademoPersist.scale));
}

function ademoBeatEmUpBandTop() {
  return Math.max(24, Math.round(ademoStage.h * ADEMO_BEATEMUP_BAND_TOP));
}

function ademoClampEntity() {
  var e = ademoEnt;
  if (e.x < 0) e.x = 0;
  if (e.x > ademoStage.w - e.w) e.x = Math.max(0, ademoStage.w - e.w);
  if (ademoModeKey() === 'beat-em-up') {
    var top = ademoBeatEmUpBandTop();
    if (e.z < top) e.z = top;
    if (e.z > ademoStage.h) e.z = ademoStage.h;
    if (e.jumpY < 0) { e.jumpY = 0; e.jumpVy = 0; e.onGround = true; }
    e.y = e.z - e.jumpY - e.h;
    return;
  }
  if (e.y < 0) { e.y = 0; if (e.vy < 0) e.vy = 0; }
  if (e.y > ademoStage.h - e.h) {
    e.y = ademoStage.h - e.h;
    if (e.vy > 0) { e.vy = 0; e.onGround = true; }
  }
}

// ---- 粒子池：玫瑰魔法弹幕与消散花瓣火花 -------------------------------------
function ademoClearPools() {
  ademoProjectiles.length = 0;
  ademoSparks.length = 0;
}

function ademoSpawnSparks(x, y, color, count) {
  var n = count || 5;
  for (var i = 0; i < n; i++) {
    if (ademoSparks.length >= ADEMO_SPARK_MAX) ademoSparks.shift();
    var ang = (Math.PI * 2 * i) / n + (Math.random() - 0.5) * 0.5;
    var spd = 70 + Math.random() * 140;
    var life = 240 + Math.random() * 160;
    ademoSparks.push({
      x: x,
      y: y,
      vx: Math.cos(ang) * spd,
      vy: Math.sin(ang) * spd,
      color: color || ADEMO_DEFAULT_PROJECTILE_STYLE.accentColor,
      lifeMs: life,
      maxLifeMs: life,
      r: 2.5 + Math.random() * 2.5
    });
  }
}

function ademoSpawnProjectile(dx, dy, speed) {
  var len = Math.sqrt(dx * dx + dy * dy);
  if (!(len > 0.0001)) { dx = 1; dy = 0; len = 1; }
  var nx = dx / len;
  var ny = dy / len;
  var spd = speed || ADEMO_PROJ_SPEED;
  var style = (ademoLocomotion && ademoLocomotion.projectileStyle) || ADEMO_DEFAULT_PROJECTILE_STYLE;
  var e = ademoEnt;
  var cx = e.x + e.w / 2 + nx * Math.max(10, e.w * 0.36);
  var cy = e.y + e.h * (e.crouching ? 0.5 : 0.45) + ny * Math.max(8, e.h * 0.25);
  if (ademoProjectiles.length >= ADEMO_PROJ_MAX) ademoProjectiles.shift();
  var proj = {
    x: cx,
    y: cy,
    vx: nx * spd,
    vy: ny * spd,
    color: style.color || ADEMO_DEFAULT_PROJECTILE_STYLE.color,
    accent: style.accentColor || ADEMO_DEFAULT_PROJECTILE_STYLE.accentColor,
    shape: style.shape || 'rose-orb',
    r: ADEMO_PROJ_RADIUS,
    lifeMs: ADEMO_PROJ_LIFE_MS,
    angle: Math.atan2(ny, nx)
  };
  ademoProjectiles.push(proj);
  return proj;
}

function ademoComputeAimDir(mk) {
  var e = ademoEnt;
  if (mk === 'side-stg') return { x: 1, y: 0 };
  if (mk === 'vert-stg') return { x: 0, y: -1 };
  if (mk === 'survivor') {
    if (ademoAim.active) {
      var sx = ademoAim.x - (e.x + e.w / 2);
      var sy = ademoAim.y - (e.y + e.h / 2);
      var sl = Math.sqrt(sx * sx + sy * sy);
      if (sl > 0.01) return { x: sx / sl, y: sy / sl };
    }
    return { x: e.facing < 0 ? -1 : 1, y: 0 };
  }
  if (mk === 'run-and-gun') {
    if (e.crouching) return { x: e.facing < 0 ? -1 : 1, y: 0 };
    var hx = (ademoKeys.right ? 1 : 0) - (ademoKeys.left ? 1 : 0);
    var up = ademoKeys.up;
    var down = ademoKeys.down;
    var fx = hx !== 0 ? hx : (e.facing < 0 ? -1 : 1);
    if (up && hx !== 0) return { x: hx * Math.SQRT1_2, y: -Math.SQRT1_2 };
    if (up) return { x: 0, y: -1 };
    if (!e.onGround && down && hx !== 0) return { x: hx * Math.SQRT1_2, y: Math.SQRT1_2 };
    if (!e.onGround && down) return { x: 0, y: 1 };
    return { x: fx, y: 0 };
  }
  return { x: e.facing < 0 ? -1 : 1, y: 0 };
}

function ademoShoot(force) {
  var mk = ademoModeKey();
  if (!ademoCanShootMode(mk)) return false;
  if (!force && ademoEnt.shootCooldownUntil > ademoClockMs) return false;
  var dir = ademoComputeAimDir(mk);
  ademoEnt.aimDir.x = dir.x;
  ademoEnt.aimDir.y = dir.y;
  if (mk === 'side-stg') {
    // 横版弹幕 3 路小扇形：每发 vx 恒 > 0 向右飞。
    var sideAngles = [-0.12, 0, 0.12];
    for (var i = 0; i < sideAngles.length; i++) {
      ademoSpawnProjectile(Math.cos(sideAngles[i]), Math.sin(sideAngles[i]), ADEMO_PROJ_SPEED);
    }
  } else if (mk === 'vert-stg') {
    // 竖版弹幕 3 路小扇形：每发 vy 恒 < 0 向上飞。
    var vertAngles = [-Math.PI / 2 - 0.12, -Math.PI / 2, -Math.PI / 2 + 0.12];
    for (var j = 0; j < vertAngles.length; j++) {
      ademoSpawnProjectile(Math.cos(vertAngles[j]), Math.sin(vertAngles[j]), ADEMO_PROJ_SPEED);
    }
  } else {
    ademoSpawnProjectile(dir.x, dir.y, ADEMO_PROJ_SPEED);
  }
  ademoEnt.shootCooldownUntil = ademoClockMs + ADEMO_SHOOT_COOLDOWN_MS;
  ademoEnt.attackUntil = ademoClockMs + Math.min(ADEMO_ATTACK_MS, 240);
  return true;
}

function ademoUpdatePools(dt) {
  var W = ademoStage.w, H = ademoStage.h;
  var bodies = ademoPersist.bodies;
  var dtMs = dt * 1000;
  for (var i = ademoProjectiles.length - 1; i >= 0; i--) {
    var p = ademoProjectiles[i];
    p.x += p.vx * dt;
    p.y += p.vy * dt;
    p.lifeMs -= dtMs;
    p.angle += dt * 7;
    var hitWall = p.lifeMs <= 0 || p.x < -p.r || p.x > W + p.r || p.y < -p.r || p.y > H + p.r;
    var hitBody = false;
    if (!hitWall) {
      for (var bi = 0; bi < bodies.length; bi++) {
        var b = bodies[bi];
        if (p.x + p.r >= b.x && p.x - p.r <= b.x + b.w && p.y + p.r >= b.y && p.y - p.r <= b.y + b.h) {
          hitBody = true;
          break;
        }
      }
    }
    if (hitWall || hitBody) {
      if (hitBody) ademoSpawnSparks(p.x, p.y, p.accent, 5);
      ademoProjectiles.splice(i, 1);
    }
  }
  for (var k = ademoSparks.length - 1; k >= 0; k--) {
    var sp = ademoSparks[k];
    sp.x += sp.vx * dt;
    sp.y += sp.vy * dt;
    sp.vx *= Math.pow(0.08, dt);
    sp.vy *= Math.pow(0.08, dt);
    sp.lifeMs -= dtMs;
    if (sp.lifeMs <= 0) ademoSparks.splice(k, 1);
  }
}

// ---- 动作触发接口：跳 / 攻击 / 冲刺 -----------------------------------------
function ademoTryJump() {
  var mk = ademoModeKey();
  var e = ademoEnt;
  if (mk === 'beat-em-up') {
    if (!e.onGround) return false;
    e.jumpVy = ADEMO_JUMP_VEL;
    e.vy = -ADEMO_JUMP_VEL;
    e.onGround = false;
    return true;
  }
  if (!ademoUsesGravity(mk)) return false;
  if (!e.onGround) return false;
  if (e.crouching) {
    if (!ademoCanStandUp()) return false;
    ademoSetCrouch(false);
  }
  e.vy = -ADEMO_JUMP_VEL;
  e.onGround = false;
  return true;
}

function ademoAttack() {
  var mk = ademoModeKey();
  if (mk === 'iso-tactic') return false;
  ademoEnt.attackUntil = ademoClockMs + ADEMO_ATTACK_MS;
  if (ademoCanShootMode(mk)) {
    ademoShoot(true);
  }
  return true;
}

function ademoDash(dirX, dirY) {
  var mk = ademoModeKey();
  var e = ademoEnt;
  if (!ademoCanDashMode(mk)) return false;
  if (e.dashCooldownUntil > ademoClockMs) return false;
  if (e.crouching && ademoCanStandUp()) ademoSetCrouch(false);
  var dx = 0, dy = 0;
  if (typeof dirX === 'number' && typeof dirY === 'number' && (dirX !== 0 || dirY !== 0)) {
    dx = dirX;
    dy = dirY;
  } else if (mk === 'arpg-8dir') {
    var kx = (ademoKeys.right ? 1 : 0) - (ademoKeys.left ? 1 : 0);
    var ky = (ademoKeys.down ? 1 : 0) - (ademoKeys.up ? 1 : 0);
    if (kx !== 0 || ky !== 0) { dx = kx; dy = ky; }
    else { dx = e.lastDir8.x; dy = e.lastDir8.y; }
  } else {
    dx = e.facing < 0 ? -1 : 1;
    dy = 0;
  }
  var len = Math.sqrt(dx * dx + dy * dy);
  if (!(len > 0.001)) { dx = e.facing < 0 ? -1 : 1; dy = 0; len = 1; }
  e.dashDir.x = dx / len;
  e.dashDir.y = dy / len;
  if (Math.abs(e.dashDir.x) > 0.1) e.facing = e.dashDir.x > 0 ? 1 : -1;
  e.dashUntil = ademoClockMs + ADEMO_DASH_MS;
  e.dashCooldownUntil = ademoClockMs + ADEMO_DASH_MS + ADEMO_DASH_COOLDOWN_MS;
  e.moveTarget = null;
  e.vx = e.dashDir.x * ADEMO_DASH_SPEED;
  if (mk === 'arpg-8dir') e.vy = e.dashDir.y * ADEMO_DASH_SPEED;
  return true;
}

// ---- 等距网格 2:1 投影与 A* 寻路 --------------------------------------------
function ademoIsoGridLayout() {
  var cols = ADEMO_ISO_COLS;
  var rows = ADEMO_ISO_ROWS;
  var naturalW = (cols + rows) * (ADEMO_ISO_TILE_W / 2);
  var naturalH = (cols + rows) * (ADEMO_ISO_TILE_H / 2);
  var availW = Math.max(160, ademoStage.w - 40);
  var availH = Math.max(120, ademoStage.h - 72);
  var scale = Math.min(1, availW / naturalW, availH / naturalH);
  var tileW = ADEMO_ISO_TILE_W * scale;
  var tileH = tileW / 2;
  var boardH = (cols + rows) * (tileH / 2);
  return {
    cols: cols,
    rows: rows,
    tileW: tileW,
    tileH: tileH,
    originX: ademoStage.w / 2,
    originY: (ademoStage.h - boardH) / 2 + tileH / 2
  };
}

function ademoIsoToScreen(col, row) {
  var g = ademoIsoGridLayout();
  return {
    x: g.originX + (col - row) * (g.tileW / 2),
    y: g.originY + (col + row) * (g.tileH / 2)
  };
}

function ademoScreenToIso(sx, sy) {
  var g = ademoIsoGridLayout();
  var dx = (sx - g.originX) / (g.tileW / 2);
  var dy = (sy - g.originY) / (g.tileH / 2);
  return {
    col: Math.round((dx + dy) / 2),
    row: Math.round((dy - dx) / 2)
  };
}

function ademoIsoIsBlocked(col, row) {
  if (col < 0 || row < 0 || col >= ADEMO_ISO_COLS || row >= ADEMO_ISO_ROWS) return true;
  var bodies = ademoPersist.bodies;
  if (!bodies.length) return false;
  var p = ademoIsoToScreen(col, row);
  for (var i = 0; i < bodies.length; i++) {
    var b = bodies[i];
    if (p.x >= b.x && p.x <= b.x + b.w && p.y >= b.y && p.y <= b.y + b.h) return true;
  }
  return false;
}

function ademoIsoFindPath(sc, sr, tc, tr) {
  if (tc < 0 || tr < 0 || tc >= ADEMO_ISO_COLS || tr >= ADEMO_ISO_ROWS) return [];
  if (sc === tc && sr === tr) return [];
  if (ademoIsoIsBlocked(tc, tr)) return [];

  var keyOf = function (c, r) { return c + ',' + r; };
  var octile = function (c, r) {
    var dx = Math.abs(tc - c);
    var dy = Math.abs(tr - r);
    return (dx + dy) + (Math.SQRT2 - 2) * Math.min(dx, dy);
  };

  var open = [{ c: sc, r: sr, g: 0, f: octile(sc, sr) }];
  var gScore = Object.create(null);
  var cameFrom = Object.create(null);
  var closed = Object.create(null);
  gScore[keyOf(sc, sr)] = 0;

  var dirs = [
    [1, 0, 1], [-1, 0, 1], [0, 1, 1], [0, -1, 1],
    [1, 1, Math.SQRT2], [1, -1, Math.SQRT2], [-1, 1, Math.SQRT2], [-1, -1, Math.SQRT2]
  ];
  var maxIter = ADEMO_ISO_COLS * ADEMO_ISO_ROWS * 4;
  var iter = 0;

  while (open.length > 0 && iter++ < maxIter) {
    var bestIdx = 0;
    for (var i = 1; i < open.length; i++) {
      if (open[i].f < open[bestIdx].f) bestIdx = i;
    }
    var cur = open.splice(bestIdx, 1)[0];
    var ck = keyOf(cur.c, cur.r);
    if (closed[ck]) continue;
    closed[ck] = true;

    if (cur.c === tc && cur.r === tr) {
      var path = [];
      var trace = ck;
      while (cameFrom[trace]) {
        var parts = trace.split(',');
        path.push({ col: parseInt(parts[0], 10), row: parseInt(parts[1], 10) });
        trace = cameFrom[trace];
      }
      path.reverse();
      return path;
    }

    for (var d = 0; d < dirs.length; d++) {
      var nc = cur.c + dirs[d][0];
      var nr = cur.r + dirs[d][1];
      if (ademoIsoIsBlocked(nc, nr)) continue;
      // 禁止斜向穿角穿过两个相邻障碍之间。
      if (dirs[d][0] !== 0 && dirs[d][1] !== 0) {
        if (ademoIsoIsBlocked(cur.c + dirs[d][0], cur.r) || ademoIsoIsBlocked(cur.c, cur.r + dirs[d][1])) continue;
      }
      var nk = keyOf(nc, nr);
      if (closed[nk]) continue;
      var tentative = cur.g + dirs[d][2];
      if (gScore[nk] === undefined || tentative < gScore[nk]) {
        gScore[nk] = tentative;
        cameFrom[nk] = ck;
        open.push({ c: nc, r: nr, g: tentative, f: tentative + octile(nc, nr) });
      }
    }
  }
  return [];
}

function ademoMoveToIsoCell(tc, tr) {
  if (ademoModeKey() !== 'iso-tactic') return false;
  var e = ademoEnt;
  var path = ademoIsoFindPath(e.isoCol, e.isoRow, tc, tr);
  if (!path.length) return false;
  e.isoPath = path;
  return true;
}

function ademoStepIsoDir(dcol, drow) {
  if (ademoModeKey() !== 'iso-tactic') return false;
  var e = ademoEnt;
  var nc = e.isoCol + dcol;
  var nr = e.isoRow + drow;
  if (ademoIsoIsBlocked(nc, nr)) return false;
  // 与 ademoIsoFindPath 保持一致：禁止斜向逐格穿过相邻障碍夹角。
  if (dcol !== 0 && drow !== 0) {
    if (ademoIsoIsBlocked(e.isoCol + dcol, e.isoRow) || ademoIsoIsBlocked(e.isoCol, e.isoRow + drow)) return false;
  }
  e.isoPath = [{ col: nc, row: nr }];
  e.isoDirCooldownUntil = ademoClockMs + ADEMO_ISO_DIR_COOLDOWN_MS;
  return true;
}

// ---- 出生点与类型切换 --------------------------------------------------------
function ademoSpawnEntity() {
  ademoClearPools();
  var e = ademoEnt;
  e.crouching = false;
  e.blocking = false;
  e.vx = 0;
  e.vy = 0;
  e.vz = 0;
  e.jumpY = 0;
  e.jumpVy = 0;
  e.moveTarget = null;
  e.attackUntil = 0;
  e.dashUntil = 0;
  e.dashCooldownUntil = 0;
  e.shootCooldownUntil = 0;
  e.moveDir.x = 0;
  e.moveDir.y = 0;
  e.aimDir.x = 1;
  e.aimDir.y = 0;
  e.lastDir8.x = 0;
  e.lastDir8.y = 1;
  e.isoPath = [];
  e.isoDirCooldownUntil = 0;
  e.facing = 1;

  ademoSyncEntitySize();

  var mk = ademoModeKey();
  if (mk === 'iso-tactic') {
    e.isoCol = Math.floor(ADEMO_ISO_COLS / 2) - 1;
    e.isoRow = Math.floor(ADEMO_ISO_ROWS / 2) - 1;
    var p = ademoIsoToScreen(e.isoCol, e.isoRow);
    e.x = p.x - e.w / 2;
    e.y = p.y - e.h;
    e.onGround = true;
    return;
  }
  if (mk === 'beat-em-up') {
    e.x = 80;
    e.z = Math.round((ademoBeatEmUpBandTop() + ademoStage.h) / 2);
    e.y = e.z - e.h;
    e.onGround = true;
  } else if (ademoPersist.type1 === 'topdown' || mk === 'side-stg') {
    e.x = (ademoStage.w - e.w) / 2;
    e.y = (ademoStage.h - e.h) / 2;
    e.onGround = true;
  } else {
    e.x = 40;
    e.y = ademoStage.h - e.h;
    e.onGround = true;
  }
  ademoClampEntity();
}

// 全部 7+1 形态均已实现。
function ademoTypeImplemented() {
  return true;
}

function ademoSetType(t1, t2) {
  if (!ADEMO_TYPES[t1]) return;
  ademoPersist.type1 = t1;
  ademoPersist.type2 = (t2 && ADEMO_TYPES[t1].indexOf(t2) >= 0) ? t2 : ADEMO_TYPES[t1][0];
  ademoOnBlur();
  ademoAim.active = false;
  ademoClearPools();
  ademoSpawnEntity();
  ademoSyncType2Options();
  ademoSyncToolbar();
  var rm = ademoResolveMotion();
  ademoSM.setEvent(rm.event, { freezeFrame0: rm.freezeFrame0 });
}

function ademoSyncType2Options() {
  if (!ademoRt) return;
  if (typeof ademoRt.syncSubtypes === 'function') {
    ademoRt.syncSubtypes();
    return;
  }
  if (!ademoRt.wrap) return;
  var sel = ademoRt.wrap.querySelector('.ademo-type2');
  if (!sel) return;
  sel.innerHTML = '';
  var subs = ADEMO_TYPES[ademoPersist.type1] || [];
  for (var i = 0; i < subs.length; i++) {
    var opt = document.createElement('option');
    opt.value = subs[i];
    opt.textContent = t('demoSub' + subs[i]);
    sel.appendChild(opt);
  }
  sel.value = ademoPersist.type2;
}

// ---- 物理碰撞与分形态步进 ----------------------------------------------------
function ademoOverlap(e, b) {
  return e.x < b.x + b.w && e.x + e.w > b.x && e.y < b.y + b.h && e.y + e.h > b.y;
}

function ademoUpdateLastDir8(dx, dy) {
  var sx = Math.abs(dx) > 0.2 ? (dx > 0 ? 1 : -1) : 0;
  var sy = Math.abs(dy) > 0.2 ? (dy > 0 ? 1 : -1) : 0;
  if (sx !== 0 || sy !== 0) {
    ademoEnt.lastDir8.x = sx;
    ademoEnt.lastDir8.y = sy;
  }
}

function ademoResolveXYCollisions(e, st, bodies, axis) {
  if (axis === 'x') {
    e.x += e.vx * e._dt;
    if (e.x < 0) e.x = 0;
    if (e.x > st.w - e.w) e.x = Math.max(0, st.w - e.w);
    for (var i = 0; i < bodies.length; i++) {
      var b = bodies[i];
      if (!ademoOverlap(e, b)) continue;
      if (e.vx > 0) e.x = b.x - e.w;
      else if (e.vx < 0) e.x = b.x + b.w;
      else e.x = (e.x + e.w / 2 < b.x + b.w / 2) ? b.x - e.w : b.x + b.w;
    }
  } else {
    e.y += e.vy * e._dt;
    if (e.y < 0) e.y = 0;
    if (e.y > st.h - e.h) e.y = Math.max(0, st.h - e.h);
    for (var j = 0; j < bodies.length; j++) {
      var bb = bodies[j];
      if (!ademoOverlap(e, bb)) continue;
      if (e.vy > 0) e.y = bb.y - e.h;
      else if (e.vy < 0) e.y = bb.y + bb.h;
      else e.y = (e.y + e.h / 2 < bb.y + bb.h / 2) ? bb.y - e.h : bb.y + bb.h;
    }
  }
}

// 自由无重力 8 向步进（ARPG / SideSTG / VertSTG / Survivor 共用）。
function ademoSubstepFree2D(dt, mk) {
  var e = ademoEnt, st = ademoStage, bodies = ademoPersist.bodies;
  var policy = ademoFacingPolicy();
  var dashing = e.dashUntil > ademoClockMs && ademoCanDashMode(mk);
  var blocking = ademoKeys.block && ademoCanBlockMode(mk) && !dashing;
  e.blocking = blocking;
  e.onGround = true;

  var dx = 0, dy = 0;
  var speed = ademoKeys.shift ? ADEMO_SPEED_SLOW : (ademoKeys.ctrl ? ADEMO_SPEED_RUN : ADEMO_SPEED_WALK);

  if (dashing) {
    dx = e.dashDir.x;
    dy = e.dashDir.y;
    speed = ADEMO_DASH_SPEED;
  } else if (blocking) {
    dx = 0;
    dy = 0;
    speed = 0;
  } else {
    dx = (ademoKeys.right ? 1 : 0) - (ademoKeys.left ? 1 : 0);
    dy = (ademoKeys.down ? 1 : 0) - (ademoKeys.up ? 1 : 0);
    if (dx !== 0 || dy !== 0) {
      e.moveTarget = null;
      if (dx !== 0 && dy !== 0) { dx *= Math.SQRT1_2; dy *= Math.SQRT1_2; }
    } else if (e.moveTarget) {
      var tx = e.moveTarget.x - e.x;
      var ty = (e.moveTarget.y == null ? e.y : e.moveTarget.y) - e.y;
      var dist = Math.sqrt(tx * tx + ty * ty);
      if (dist <= Math.max(2, ADEMO_SPEED_WALK * dt)) {
        e.x = e.moveTarget.x;
        if (e.moveTarget.y != null) e.y = e.moveTarget.y;
        e.moveTarget = null;
      } else {
        dx = tx / dist;
        dy = ty / dist;
        speed = ADEMO_SPEED_WALK;
      }
    }
  }

  e.moveDir.x = dx;
  e.moveDir.y = dy;
  e.vx = dx * speed;
  e.vy = dy * speed;

  // 严格执行朝向策略锁。
  if (policy === 'lock-right' || policy === 'lock-up') {
    e.facing = 1;
  } else if (policy === 'aim-lr') {
    if (ademoAim.active) e.facing = ademoAim.x < e.x + e.w / 2 ? -1 : 1;
    else if (dx !== 0) e.facing = dx > 0 ? 1 : -1;
  } else if (policy === '8dir') {
    if (dx !== 0 || dy !== 0) {
      ademoUpdateLastDir8(dx, dy);
      if (Math.abs(dx) > 0.1) e.facing = dx > 0 ? 1 : -1;
      else e.facing = 1; // 纯上下背影/正面不镜像
    }
  } else {
    if (dx !== 0) e.facing = dx > 0 ? 1 : -1;
  }

  e._dt = dt;
  ademoResolveXYCollisions(e, st, bodies, 'x');
  ademoResolveXYCollisions(e, st, bodies, 'y');

  if (ademoKeys.shoot && ademoCanShootMode(mk)) ademoShoot(false);
}

// 2.5D 横版清版步进：X + Z 纵深 + Y 垂直跳跃；纯上下移动严锁左右朝向。
function ademoSubstepBeatEmUp(dt) {
  var e = ademoEnt, st = ademoStage, bodies = ademoPersist.bodies;
  var bandTop = ademoBeatEmUpBandTop();
  if (e.z <= 0) e.z = e.y + e.h;
  var dashing = e.dashUntil > ademoClockMs;
  var blocking = ademoKeys.block && e.onGround && !dashing;
  e.blocking = blocking;

  var dx = 0, dz = 0;
  var speed = ademoKeys.shift ? ADEMO_SPEED_SLOW : (ademoKeys.ctrl ? ADEMO_SPEED_RUN : ADEMO_SPEED_WALK);

  if (dashing) {
    dx = e.facing < 0 ? -1 : 1;
    dz = 0;
    speed = ADEMO_DASH_SPEED;
  } else if (blocking) {
    dx = 0;
    dz = 0;
    speed = 0;
  } else {
    dx = (ademoKeys.right ? 1 : 0) - (ademoKeys.left ? 1 : 0);
    dz = (ademoKeys.down ? 1 : 0) - (ademoKeys.up ? 1 : 0);
    if (dx !== 0 || dz !== 0) {
      e.moveTarget = null;
      if (dx !== 0 && dz !== 0) { dx *= Math.SQRT1_2; dz *= Math.SQRT1_2; }
    } else if (e.moveTarget) {
      var targetZ = e.moveTarget.y == null ? e.z : Math.max(bandTop, Math.min(st.h, e.moveTarget.y));
      var tx = e.moveTarget.x - e.x;
      var tz = targetZ - e.z;
      var dist = Math.sqrt(tx * tx + tz * tz);
      if (dist <= Math.max(2, ADEMO_SPEED_WALK * dt)) {
        e.x = e.moveTarget.x;
        e.z = targetZ;
        e.moveTarget = null;
      } else {
        dx = tx / dist;
        dz = tz / dist;
        speed = ADEMO_SPEED_WALK;
      }
    }
  }

  e.moveDir.x = dx;
  e.moveDir.y = dz;
  e.vx = dx * speed;
  e.vz = dz * speed;

  // lock-lr-on-z：仅水平移动 |vx| > 1 时翻转朝向，纯上下移动严锁当前朝向。
  if (Math.abs(e.vx) > 1) e.facing = e.vx > 0 ? 1 : -1;

  var footH = Math.max(10, Math.round(e.h * 0.25));
  e.x += e.vx * dt;
  if (e.x < 0) e.x = 0;
  if (e.x > st.w - e.w) e.x = Math.max(0, st.w - e.w);
  for (var i = 0; i < bodies.length; i++) {
    var b = bodies[i];
    if (!ademoRectOverlap(e.x, e.z - footH, e.w, footH, b)) continue;
    if (e.vx > 0) e.x = b.x - e.w;
    else if (e.vx < 0) e.x = b.x + b.w;
    else e.x = (e.x + e.w / 2 < b.x + b.w / 2) ? b.x - e.w : b.x + b.w;
  }

  e.z += e.vz * dt;
  if (e.z < bandTop) e.z = bandTop;
  if (e.z > st.h) e.z = st.h;
  for (var j = 0; j < bodies.length; j++) {
    var bb = bodies[j];
    if (!ademoRectOverlap(e.x, e.z - footH, e.w, footH, bb)) continue;
    if (e.vz > 0) e.z = bb.y;
    else if (e.vz < 0) e.z = bb.y + bb.h + footH;
    else e.z = (e.z - footH / 2 < bb.y + bb.h / 2) ? bb.y : bb.y + bb.h + footH;
  }

  if (!e.onGround || e.jumpVy > 0) {
    e.jumpVy -= ADEMO_GRAVITY * dt;
    e.jumpY += e.jumpVy * dt;
    if (e.jumpY <= 0) {
      e.jumpY = 0;
      e.jumpVy = 0;
      e.onGround = true;
    }
  }
  e.vy = -e.jumpVy;
  e.y = e.z - e.jumpY - e.h;
}

// 等距战棋步进：沿 A* 路径在菱形格间平滑移动，到达终点保持末朝向。
function ademoSubstepIso(dt) {
  var e = ademoEnt;
  e.blocking = false;
  e.crouching = false;
  e.onGround = true;
  e.vy = 0;

  if (!e.isoPath || !e.isoPath.length) {
    // 支持长按方向键连续逐格步进（受冷却保护）。
    if (e.isoDirCooldownUntil <= ademoClockMs) {
      var kx = (ademoKeys.right ? 1 : 0) - (ademoKeys.left ? 1 : 0);
      var ky = (ademoKeys.down ? 1 : 0) - (ademoKeys.up ? 1 : 0);
      if (kx !== 0 || ky !== 0) {
        ademoStepIsoDir(kx, ky);
      }
    }
  }

  if (!e.isoPath || !e.isoPath.length) {
    var rest = ademoIsoToScreen(e.isoCol, e.isoRow);
    e.x = rest.x - e.w / 2;
    e.y = rest.y - e.h;
    e.vx = 0;
    e.vy = 0;
    e.moveDir.x = 0;
    e.moveDir.y = 0;
    return;
  }

  var nextCell = e.isoPath[0];
  var targetPos = ademoIsoToScreen(nextCell.col, nextCell.row);
  var curFootX = e.x + e.w / 2;
  var curFootY = e.y + e.h;
  var tx = targetPos.x - curFootX;
  var ty = targetPos.y - curFootY;
  var dist = Math.sqrt(tx * tx + ty * ty);
  var stepDist = ADEMO_ISO_SPEED * dt;

  if (dist > 0.001) {
    var nx = tx / dist;
    var ny = ty / dist;
    e.moveDir.x = nx;
    e.moveDir.y = ny;
    e.vx = nx * ADEMO_ISO_SPEED;
    e.vy = ny * ADEMO_ISO_SPEED;
    ademoUpdateLastDir8(nx, ny);
    if (Math.abs(nx) > 0.15) e.facing = nx > 0 ? 1 : -1;
    else e.facing = 1;
  }

  if (dist <= Math.max(1.5, stepDist)) {
    e.x = targetPos.x - e.w / 2;
    e.y = targetPos.y - e.h;
    e.isoCol = nextCell.col;
    e.isoRow = nextCell.row;
    e.isoPath.shift();
    if (!e.isoPath.length) {
      e.vx = 0;
      e.vy = 0;
      e.moveDir.x = 0;
      e.moveDir.y = 0;
    }
  } else {
    e.x += (tx / dist) * stepDist;
    e.y += (ty / dist) * stepDist;
  }
}

// 平台跳跃 / 横版射击步进（含重力、碰撞、下蹲矮化碰撞箱与头顶防卡起身）。
function ademoSubstepPlatformer(dt, mk) {
  var e = ademoEnt, st = ademoStage, bodies = ademoPersist.bodies;
  var dashing = e.dashUntil > ademoClockMs && ademoCanDashMode(mk);
  var blocking = ademoKeys.block && e.onGround && ademoCanBlockMode(mk) && !dashing;
  e.blocking = blocking;

  var dir = (ademoKeys.right ? 1 : 0) - (ademoKeys.left ? 1 : 0);
  var speed = ademoKeys.shift ? ADEMO_SPEED_SLOW : (ademoKeys.ctrl ? ADEMO_SPEED_RUN : ADEMO_SPEED_WALK);

  if (dashing) {
    dir = e.dashDir.x < 0 ? -1 : 1;
    speed = ADEMO_DASH_SPEED;
    e.moveTarget = null;
  } else if (blocking) {
    dir = 0;
    speed = 0;
    e.moveTarget = null;
  } else if (dir !== 0) {
    e.moveTarget = null;
  } else if (e.moveTarget != null) {
    var dx = e.moveTarget.x - e.x;
    if (Math.abs(dx) <= Math.max(2, ADEMO_SPEED_WALK * dt)) {
      e.x = e.moveTarget.x;
      e.moveTarget = null;
    } else {
      dir = dx > 0 ? 1 : -1;
      speed = ADEMO_SPEED_WALK;
    }
  }

  if (e.crouching && !dashing) speed = Math.min(speed, ADEMO_SPEED_SLOW);
  if (dir !== 0) e.facing = dir;
  e.moveDir.x = dir;
  e.moveDir.y = 0;
  e.vx = dir * speed;

  // 重力与空中快落
  e.vy += ADEMO_GRAVITY * dt;
  if (ademoKeys.down && !e.onGround) e.vy += ADEMO_FASTFALL * dt;
  if (e.vy > ADEMO_TERMINAL_VY) e.vy = ADEMO_TERMINAL_VY;

  // X 轴碰撞
  e.x += e.vx * dt;
  if (e.x < 0) e.x = 0;
  if (e.x > st.w - e.w) e.x = Math.max(0, st.w - e.w);
  for (var i = 0; i < bodies.length; i++) {
    var b = bodies[i];
    if (!ademoOverlap(e, b)) continue;
    if (e.vx > 0) e.x = b.x - e.w;
    else if (e.vx < 0) e.x = b.x + b.w;
    else e.x = (e.x + e.w / 2 < b.x + b.w / 2) ? b.x - e.w : b.x + b.w;
  }

  // Y 轴碰撞
  var prevBottom = e.y + e.h;
  var prevTop = e.y;
  e.y += e.vy * dt;
  e.onGround = false;
  if (e.y < 0) { e.y = 0; if (e.vy < 0) e.vy = 0; }
  for (var j = 0; j < bodies.length; j++) {
    var bb = bodies[j];
    if (!ademoOverlap(e, bb)) continue;
    if (e.vy > 0 && prevBottom <= bb.y + 0.5) {
      e.y = bb.y - e.h;
      e.vy = 0;
      e.onGround = true;
    } else if (e.vy < 0 && prevTop >= bb.y + bb.h - 0.5) {
      e.y = bb.y + bb.h;
      e.vy = 0;
    } else {
      var pushUp = e.y + e.h - bb.y;
      var pushDown = bb.y + bb.h - e.y;
      if (pushUp <= pushDown) { e.y = bb.y - e.h; e.vy = 0; e.onGround = true; }
      else { e.y = bb.y + bb.h; if (e.vy < 0) e.vy = 0; }
    }
  }
  if (e.y + e.h >= st.h) {
    e.y = st.h - e.h;
    e.vy = 0;
    e.onGround = true;
  }

  // 下蹲态同步：空中按 ↓ 绝不下蹲；蹲走离台下落或松开 ↓ 时，头顶无阻挡则自动恢复站立。
  if (e.onGround && ademoKeys.down && !dashing) {
    ademoSetCrouch(true);
  } else if (e.crouching && (!ademoKeys.down || !e.onGround)) {
    ademoSetCrouch(false);
  }

  if (mk === 'run-and-gun') {
    var aim = ademoComputeAimDir(mk);
    e.aimDir.x = aim.x;
    e.aimDir.y = aim.y;
    if (ademoKeys.shoot) ademoShoot(false);
  }
}

function ademoSubstep(dt) {
  ademoClockMs += dt * 1000;
  var mk = ademoModeKey();
  if (mk === 'iso-tactic') ademoSubstepIso(dt);
  else if (mk === 'beat-em-up') ademoSubstepBeatEmUp(dt);
  else if (mk === 'side-stg' || ademoPersist.type1 === 'topdown') ademoSubstepFree2D(dt, mk);
  else ademoSubstepPlatformer(dt, mk);
  ademoUpdatePools(dt);
}

function ademoStep(dtSec) {
  var remain = Math.min(Math.max(dtSec, 0), 0.05);
  while (remain > 0) {
    var dt = Math.min(remain, 0.008);
    ademoSubstep(dt);
    remain -= dt;
  }
}

// ---- 动作事件解析（含 ARPG/Tactic 停步保持末朝向与第 0 帧定格） ------------
function ademoResolveStopMotion() {
  var e = ademoEnt;
  var lx = e.lastDir8.x;
  var ly = e.lastDir8.y;
  if (ly < 0 && lx === 0) {
    if (ademoSM.hasState('idle-up') || ademoSM.hasState('idle_up')) return { event: 'idle-up', freezeFrame0: false };
    return { event: 'walk-up', freezeFrame0: true };
  }
  if (ly < 0 && lx !== 0) {
    if (ademoSM.hasState('idle-up') || ademoSM.hasState('idle_up')) return { event: 'idle-up', freezeFrame0: false };
    return { event: lx < 0 ? 'walk-up-left' : 'walk-up-right', freezeFrame0: true };
  }
  if (ly > 0 && lx === 0) {
    if (ademoSM.hasState('idle-down') || ademoSM.hasState('idle_down')) return { event: 'idle-down', freezeFrame0: false };
    return { event: 'idle', freezeFrame0: false };
  }
  if (ly > 0 && lx !== 0) {
    if (ademoSM.hasState('idle-down') || ademoSM.hasState('idle_down')) return { event: 'idle-down', freezeFrame0: false };
    return { event: lx < 0 ? 'walk-down-left' : 'walk-down-right', freezeFrame0: true };
  }
  if (lx !== 0) {
    if (ademoSM.hasState('idle-right') || ademoSM.hasState('idle_right')) return { event: 'idle-right', freezeFrame0: false };
    return { event: lx < 0 ? 'move_left' : 'move_right', freezeFrame0: true };
  }
  return { event: 'idle', freezeFrame0: false };
}

function ademoResolveMotion() {
  var e = ademoEnt;
  var mk = ademoModeKey();
  var attacking = e.attackUntil > ademoClockMs;
  var dashing = e.dashUntil > ademoClockMs && ademoCanDashMode(mk);

  if (mk === 'side-stg') {
    if (e.vy < -1) return { event: 'stg-side-up', freezeFrame0: false };
    if (e.vy > 1) return { event: 'stg-side-down', freezeFrame0: false };
    return { event: 'stg-side-idle', freezeFrame0: false };
  }

  if (mk === 'vert-stg') {
    if (e.vx < -1) return { event: 'stg-vert-left', freezeFrame0: false };
    if (e.vx > 1) return { event: 'stg-vert-right', freezeFrame0: false };
    return { event: 'stg-vert-idle', freezeFrame0: false };
  }

  if (mk === 'survivor') {
    if (attacking) return { event: 'attack', freezeFrame0: false };
    if (Math.abs(e.vx) > 1 || Math.abs(e.vy) > 1) {
      var sLeft = e.moveDir.x < 0, sRight = e.moveDir.x > 0, sUp = e.moveDir.y < 0, sDown = e.moveDir.y > 0;
      // 鼠标瞄准激活时水平朝向优先跟随 e.facing，防止鼠标在右按左移动时播原生朝左动作。
      if (ademoAim.active && (sLeft || sRight)) {
        sLeft = e.facing < 0;
        sRight = e.facing > 0;
      }
      var sRun = ademoKeys.ctrl && !ademoKeys.shift;
      if (sUp && sLeft) return { event: 'move_up_left', freezeFrame0: false };
      if (sDown && sLeft) return { event: 'move_down_left', freezeFrame0: false };
      if (sUp && sRight) return { event: 'move_up_right', freezeFrame0: false };
      if (sDown && sRight) return { event: 'move_down_right', freezeFrame0: false };
      if (sUp) return { event: 'move_up', freezeFrame0: false };
      if (sDown) return { event: 'move_down', freezeFrame0: false };
      if (sLeft) return { event: sRun ? 'run_left' : 'move_left', freezeFrame0: false };
      if (sRight) return { event: sRun ? 'run' : 'move_right', freezeFrame0: false };
      return { event: 'walk', freezeFrame0: false };
    }
    return { event: 'idle', freezeFrame0: false };
  }

  if (mk === 'arpg-8dir' || mk === 'iso-tactic') {
    if (dashing) return { event: 'dash', freezeFrame0: false };
    if (e.blocking) return { event: 'block-high', freezeFrame0: false };
    if (attacking && mk === 'arpg-8dir') {
      if (e.lastDir8.y < 0 && e.lastDir8.x === 0) return { event: 'atk-up', freezeFrame0: false };
      if (e.lastDir8.y > 0 && e.lastDir8.x === 0) return { event: 'atk-down', freezeFrame0: false };
      return { event: 'atk-hp', freezeFrame0: false };
    }
    if (Math.abs(e.vx) > 1 || Math.abs(e.vy) > 1) {
      var aLeft = e.moveDir.x < -0.2, aRight = e.moveDir.x > 0.2, aUp = e.moveDir.y < -0.2, aDown = e.moveDir.y > 0.2;
      var aRun = ademoKeys.ctrl && !ademoKeys.shift;
      if (aUp && aLeft) return { event: 'move_up_left', freezeFrame0: false };
      if (aDown && aLeft) return { event: 'move_down_left', freezeFrame0: false };
      if (aUp && aRight) return { event: 'move_up_right', freezeFrame0: false };
      if (aDown && aRight) return { event: 'move_down_right', freezeFrame0: false };
      if (aUp) return { event: 'move_up', freezeFrame0: false };
      if (aDown) return { event: 'move_down', freezeFrame0: false };
      if (aLeft) return { event: aRun ? 'run_left' : 'move_left', freezeFrame0: false };
      if (aRight) return { event: aRun ? 'run' : 'move_right', freezeFrame0: false };
      return { event: 'walk', freezeFrame0: false };
    }
    return ademoResolveStopMotion();
  }

  if (mk === 'beat-em-up') {
    if (dashing) return { event: 'dash', freezeFrame0: false };
    if (e.blocking) return { event: 'block-high', freezeFrame0: false };
    if (attacking) return { event: 'atk-hp', freezeFrame0: false };
    if (!e.onGround) return { event: e.jumpVy > 0 ? 'jump' : 'fall', freezeFrame0: false };
    if (Math.abs(e.vx) > 1 || Math.abs(e.vz) > 1) {
      var bRun = ademoKeys.ctrl && !ademoKeys.shift;
      if (e.facing < 0) return { event: bRun ? 'run_left' : 'move_left', freezeFrame0: false };
      return { event: bRun ? 'run' : 'move_right', freezeFrame0: false };
    }
    return { event: 'idle', freezeFrame0: false };
  }

  if (mk === 'run-and-gun') {
    if (e.crouching) {
      if (attacking || ademoKeys.shoot) return { event: 'crouch-shoot', freezeFrame0: false };
      if (Math.abs(e.vx) > 1) return { event: 'crouch-walk', freezeFrame0: false };
      return { event: 'crouch', freezeFrame0: false };
    }
    var hx = (ademoKeys.right ? 1 : 0) - (ademoKeys.left ? 1 : 0);
    if (!e.onGround && ademoKeys.down) return { event: 'aim-diag-down', freezeFrame0: false };
    if (ademoKeys.up && hx !== 0) return { event: 'aim-diag-up', freezeFrame0: false };
    if (ademoKeys.up) return { event: 'aim-up', freezeFrame0: false };
    if (attacking || ademoKeys.shoot) return { event: 'aim-right', freezeFrame0: false };
    if (!e.onGround) return { event: e.vy < 0 ? 'jump' : 'fall', freezeFrame0: false };
    if (Math.abs(e.vx) > 1) {
      var rgRun = ademoKeys.ctrl && !ademoKeys.shift && (ademoKeys.left || ademoKeys.right);
      if (e.moveDir.x < 0) return { event: rgRun ? 'run_left' : 'move_left', freezeFrame0: false };
      if (e.moveDir.x > 0) return { event: rgRun ? 'run' : 'move_right', freezeFrame0: false };
      return { event: e.vx < 0 ? (rgRun ? 'run_left' : 'move_left') : (rgRun ? 'run' : 'move_right'), freezeFrame0: false };
    }
    return { event: 'idle', freezeFrame0: false };
  }

  // Platformer
  if (dashing) return { event: 'dash', freezeFrame0: false };
  if (e.blocking) return { event: e.crouching ? 'block-low' : 'block-high', freezeFrame0: false };
  if (attacking) return { event: e.crouching ? 'crouch-shoot' : 'atk-hp', freezeFrame0: false };
  if (e.crouching) {
    if (Math.abs(e.vx) > 1) return { event: 'crouch-walk', freezeFrame0: false };
    return { event: 'crouch', freezeFrame0: false };
  }
  if (!e.onGround) return { event: e.vy < 0 ? 'jump' : 'fall', freezeFrame0: false };
  if (Math.abs(e.vx) > 1) {
    var run = ademoKeys.ctrl && !ademoKeys.shift && (ademoKeys.left || ademoKeys.right);
    if (e.moveDir.x < 0) return { event: run ? 'run_left' : 'move_left', freezeFrame0: false };
    if (e.moveDir.x > 0) return { event: run ? 'run' : 'move_right', freezeFrame0: false };
    if (e.vx < 0) return { event: run ? 'run_left' : 'move_left', freezeFrame0: false };
    return { event: run ? 'run' : 'move_right', freezeFrame0: false };
  }
  return { event: 'idle', freezeFrame0: false };
}

function ademoMotionEvent() {
  return ademoResolveMotion().event;
}

// ---- 背景图 ------------------------------------------------------------------
function ademoClearBackground() {
  if (ademoPersist.bgUrl && typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
    try { URL.revokeObjectURL(ademoPersist.bgUrl); } catch (_) {}
  }
  ademoPersist.bgPath = '';
  ademoPersist.bgUrl = '';
  if (ademoRt) ademoRt.bgImg = null;
  ademoSyncToolbar();
}

function ademoPickBackground() {
  var inp = document.createElement('input');
  inp.type = 'file';
  inp.accept = 'image/png,image/jpeg,image/gif,image/webp,image/bmp,image/svg+xml';
  inp.addEventListener('change', function () {
    var file = inp.files && inp.files[0];
    if (!file) return;
    if (ademoPersist.bgUrl && typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
      try { URL.revokeObjectURL(ademoPersist.bgUrl); } catch (_) {}
    }
    ademoPersist.bgPath = file.name || 'background';
    ademoPersist.bgUrl = URL.createObjectURL(file);
    ademoReloadBackground();
    ademoSyncToolbar();
  }, { once: true });
  inp.click();
}

function ademoReloadBackground() {
  if (!ademoRt || !ademoPersist.bgUrl) return;
  var targetUrl = ademoPersist.bgUrl;
  var img = new Image();
  img.onload = function () {
    if (!ademoRt || ademoPersist.bgUrl !== targetUrl) return;
    ademoRt.bgImg = img;
  };
  img.onerror = function () {
    if (ademoPersist.bgUrl !== targetUrl) return;
    ademoClearBackground();
  };
  img.src = targetUrl;
}

// ---- 碰撞体操作 --------------------------------------------------------------
function ademoAddBody(b) {
  ademoPersist.bodies.push(b);
  ademoSyncToolbar();
}
function ademoUndoBody() {
  ademoPersist.bodies.pop();
  ademoSyncToolbar();
}
function ademoClearBodies() {
  ademoPersist.bodies.length = 0;
  ademoSyncToolbar();
}

function ademoBgScale(mode, iw, ih, W, H) {
  if (mode === 'pixel') return 1;
  if (mode === 'fit-height') return H / ih;
  return W / iw;
}

function ademoHintKey() {
  var mk = ademoModeKey();
  if (mk === 'run-and-gun') return 'demoHintRunAndGun';
  if (mk === 'beat-em-up') return 'demoHintBeatEmUp';
  if (mk === 'side-stg') return 'demoHintSideSTG';
  if (mk === 'arpg-8dir') return 'demoHintARPG';
  if (mk === 'vert-stg') return 'demoHintVertSTG';
  if (mk === 'survivor') return 'demoHintTopdown';
  if (mk === 'iso-tactic') return 'demoHintTactic';
  return 'demoHint';
}

// ---- 工具栏同步 --------------------------------------------------------------
function ademoSyncToolbar() {
  if (!ademoRt) return;
  var shellQ = function (sel) {
    var r = ademoRt.wrap.querySelector(sel);
    if (r) return r;
    if (ademoRt.toolbar) { r = ademoRt.toolbar.querySelector(sel); if (r) return r; }
    var sh = document.querySelector('.demo-shell');
    if (sh) { r = sh.querySelector(sel); if (r) return r; }
    return document.querySelector(sel);
  };
  var q = shellQ;
  var count = q('.ademo-body-count');
  if (count) count.textContent = t('demoBodyCount', [String(ademoPersist.bodies.length)]);
  var undo = q('.ademo-undo-body');
  if (undo) undo.disabled = ademoPersist.bodies.length === 0;
  var clear = q('.ademo-clear-bodies');
  if (clear) clear.disabled = ademoPersist.bodies.length === 0;
  var bgBtn = q('.ademo-set-bg');
  if (bgBtn) {
    bgBtn.textContent = ademoPersist.bgPath ? t('demoClearBackground') : t('demoSetBackground');
    bgBtn.classList.toggle('btn-ghost', !!ademoPersist.bgPath);
  }
  var bgMode = q('#ademo-bg-mode');
  if (bgMode && bgMode.tagName === 'SELECT' && bgMode.value !== ademoPersist.bgMode) bgMode.value = ademoPersist.bgMode;
  var addBtn = q('.ademo-add-body');
  if (addBtn) {
    addBtn.setAttribute('aria-pressed', ademoRt.bodyMode ? 'true' : 'false');
    addBtn.setAttribute('data-tooltip', ademoRt.bodyMode ? t('demoAddingBody') : t('demoAddBody'));
    addBtn.classList.toggle('btn-accent', !!ademoRt.bodyMode);
  }
  if (ademoRt.canvas) ademoRt.canvas.classList.toggle('ademo-draw-mode', !!ademoRt.bodyMode);
  var noAct = q('.ademo-no-actions');
  if (noAct) noAct.style.display = ademoSM.hasActions() ? 'none' : '';
  var hint = q('.ademo-hint');
  if (hint) hint.textContent = t(ademoHintKey());
  var fsBtn = q('.ademo-fs-btn');
  if (fsBtn) {
    fsBtn.setAttribute('aria-label', ademoIsFullscreen() ? t('demoExitFullscreen') : t('demoEnterFullscreen'));
    fsBtn.setAttribute('data-tooltip', ademoIsFullscreen() ? t('demoExitFullscreen') : t('demoEnterFullscreen'));
  }
  var fsExit = q('.ademo-fs-exit');
  if (fsExit) fsExit.style.display = ademoIsFullscreen() ? '' : 'none';
}

function ademoSyncShellTabs() {
  var shell = document.querySelector('.demo-shell');
  if (!shell) return;
  var toggle = shell.querySelector('.demo-toggle');
  if (toggle) {
    var isGames = ademoActiveTab === 'games';
    toggle.textContent = isGames ? t('demoTabGames') : t('demoTabAssistant');
    toggle.setAttribute('aria-pressed', isGames ? 'true' : 'false');
    toggle.setAttribute('data-tooltip', isGames ? t('demoTabAssistant') : t('demoTabGames'));
    toggle.setAttribute('aria-label', isGames ? t('demoTabGames') : t('demoTabAssistant'));
    toggle.classList.toggle('btn-ghost', isGames);
  }
  var toolbar = shell.querySelector('.demo-toolbar');
  var ademoPane = shell.querySelector('.demo-pane-ademo');
  var gamesPane = shell.querySelector('.demo-pane-games');
  var ademoFields = toolbar ? toolbar.querySelector('.ademo-toolbar-fields') : null;
  var gamesFields = toolbar ? toolbar.querySelector('.dg-toolbar-fields') : null;
  if (ademoFields) ademoFields.hidden = ademoActiveTab !== 'ademo';
  if (gamesFields) gamesFields.hidden = ademoActiveTab !== 'games';
  if (ademoPane) ademoPane.hidden = ademoActiveTab !== 'ademo';
  if (gamesPane) gamesPane.hidden = ademoActiveTab !== 'games';
  if (ademoActiveTab === 'games' && typeof dgEnsureToolbar === 'function') try { dgEnsureToolbar(); } catch (e3) {}
  if (ademoActiveTab === 'games') {
    if (typeof dgSyncUi === 'function') try { dgSyncUi(); } catch (e2) {}
  } else {
    ademoSyncToolbar();
  }
}

function ademoInjectGamesToolbar(html) {
  var shell = document.querySelector('.demo-shell');
  if (!shell) return null;
  var tbar = shell.querySelector('.demo-toolbar');
  if (!tbar) return null;
  var existing = tbar.querySelector('.dg-toolbar-fields');
  if (existing) return existing;
  var wrap = document.createElement('span');
  wrap.className = 'dg-toolbar-fields';
  wrap.innerHTML = html;
  var ademoFields = tbar.querySelector('.ademo-toolbar-fields');
  if (ademoFields && ademoFields.nextSibling) tbar.insertBefore(wrap, ademoFields.nextSibling);
  else tbar.appendChild(wrap);
  return wrap;
}

var ADEMO_SHORTCUTS = {
  fullscreen: { ctrlOrCmd: true, key: 'f' },
  exitBody: { key: 'Escape' }
};

function ademoMatchLocal(b, e) {
  if (typeof Shortcuts !== 'undefined' && typeof Shortcuts.matchBinding === 'function') {
    return Shortcuts.matchBinding(b, e);
  }
  if (!b || !e) return false;
  var mod = !!(e.ctrlKey || e.metaKey);
  if (!!b.ctrlOrCmd !== mod || !!b.alt !== !!e.altKey || !!b.shift !== !!e.shiftKey) return false;
  return b.key.length === 1 ? (e.key && e.key.toLowerCase() === b.key.toLowerCase()) : e.key === b.key;
}

function ademoHandleFullscreenShortcut(e) {
  if (!ademoMatchLocal(ADEMO_SHORTCUTS.fullscreen, e)) return false;
  var shell = document.querySelector('.demo-shell');
  if (!shell || shell.hidden) return false;
  var tag = document.activeElement && document.activeElement.tagName;
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || (document.activeElement && document.activeElement.isContentEditable)) return false;
  e.preventDefault();
  if (ademoActiveTab === 'games') {
    if (typeof dgToggleFullscreen === 'function') dgToggleFullscreen();
  } else {
    ademoToggleFullscreen();
  }
  return true;
}

function ademoSetBodyMode(on) {
  if (!ademoRt) return;
  ademoRt.bodyMode = !!on;
  ademoRt.dragRect = null;
  ademoSyncToolbar();
}

// ---- 绘制（等距网格 / 2.5D 地面带与阴影 / 自动镜像 / 玫瑰弹幕 / HUD） -------
function ademoDrawIsoDiamond(ctx, cx, cy, tileW, tileH) {
  ctx.beginPath();
  ctx.moveTo(cx, cy - tileH / 2);
  ctx.lineTo(cx + tileW / 2, cy);
  ctx.lineTo(cx, cy + tileH / 2);
  ctx.lineTo(cx - tileW / 2, cy);
  ctx.closePath();
}

function ademoDrawIsoBoard(ctx, accent) {
  var g = ademoIsoGridLayout();
  var hover = ademoAim.active ? ademoScreenToIso(ademoAim.x, ademoAim.y) : null;
  for (var r = 0; r < g.rows; r++) {
    for (var c = 0; c < g.cols; c++) {
      var pt = ademoIsoToScreen(c, r);
      var blocked = ademoIsoIsBlocked(c, r);
      ademoDrawIsoDiamond(ctx, pt.x, pt.y, g.tileW, g.tileH);
      if (blocked) {
        ctx.fillStyle = 'rgba(244,63,94,0.32)';
        ctx.strokeStyle = 'rgba(244,63,94,0.8)';
      } else if (c === ademoEnt.isoCol && r === ademoEnt.isoRow) {
        ctx.fillStyle = 'rgba(' + accent + ',0.32)';
        ctx.strokeStyle = 'rgba(' + accent + ',0.95)';
      } else if ((c + r) % 2 === 0) {
        ctx.fillStyle = 'rgba(148,163,184,0.14)';
        ctx.strokeStyle = 'rgba(148,163,184,0.35)';
      } else {
        ctx.fillStyle = 'rgba(15,23,42,0.34)';
        ctx.strokeStyle = 'rgba(148,163,184,0.28)';
      }
      ctx.lineWidth = 1;
      ctx.fill();
      ctx.stroke();

      if (hover && hover.col === c && hover.row === r && !blocked) {
        ademoDrawIsoDiamond(ctx, pt.x, pt.y, g.tileW - 2, g.tileH - 1);
        ctx.strokeStyle = 'rgba(255,255,255,0.72)';
        ctx.lineWidth = 1.5;
        ctx.stroke();
      }
    }
  }
  // 高亮规划路径与目标格。
  var path = ademoEnt.isoPath;
  if (path && path.length) {
    ctx.save();
    for (var pi = 0; pi < path.length; pi++) {
      var pp = ademoIsoToScreen(path[pi].col, path[pi].row);
      ademoDrawIsoDiamond(ctx, pp.x, pp.y, g.tileW - 4, g.tileH - 2);
      ctx.fillStyle = pi === path.length - 1 ? 'rgba(244,63,94,0.38)' : 'rgba(' + accent + ',0.24)';
      ctx.fill();
      ctx.strokeStyle = pi === path.length - 1 ? 'rgba(253,164,175,0.95)' : 'rgba(' + accent + ',0.8)';
      ctx.lineWidth = 1.5;
      ctx.stroke();
    }
    ctx.beginPath();
    var startPt = ademoIsoToScreen(ademoEnt.isoCol, ademoEnt.isoRow);
    ctx.moveTo(startPt.x, startPt.y);
    for (var li = 0; li < path.length; li++) {
      var lp = ademoIsoToScreen(path[li].col, path[li].row);
      ctx.lineTo(lp.x, lp.y);
    }
    ctx.strokeStyle = 'rgba(253,164,175,0.75)';
    ctx.lineWidth = 2;
    ctx.setLineDash([4, 3]);
    ctx.stroke();
    ctx.setLineDash([]);
    ctx.restore();
  }
}

function ademoDrawPools(ctx) {
  for (var i = 0; i < ademoProjectiles.length; i++) {
    var p = ademoProjectiles[i];
    ctx.save();
    ctx.translate(p.x, p.y);
    ctx.rotate(p.angle);
    // 外层光晕
    ctx.fillStyle = p.accent;
    ctx.globalAlpha = 0.35;
    ctx.beginPath();
    ctx.arc(0, 0, p.r * 1.6, 0, Math.PI * 2);
    ctx.fill();
    // 玫瑰花瓣轮廓
    ctx.globalAlpha = 0.9;
    ctx.fillStyle = p.color;
    for (var petal = 0; petal < 4; petal++) {
      ctx.save();
      ctx.rotate((Math.PI / 2) * petal);
      ctx.beginPath();
      ctx.ellipse(p.r * 0.55, 0, p.r * 0.65, p.r * 0.36, 0, 0, Math.PI * 2);
      ctx.fill();
      ctx.restore();
    }
    // 核心高光
    ctx.globalAlpha = 1;
    ctx.fillStyle = '#fff1f2';
    ctx.beginPath();
    ctx.arc(0, 0, p.r * 0.42, 0, Math.PI * 2);
    ctx.fill();
    ctx.restore();
  }

  for (var k = 0; k < ademoSparks.length; k++) {
    var sp = ademoSparks[k];
    var alpha = Math.max(0, Math.min(1, sp.lifeMs / sp.maxLifeMs));
    ctx.save();
    ctx.globalAlpha = alpha;
    ctx.fillStyle = sp.color;
    ctx.translate(sp.x, sp.y);
    ctx.rotate(alpha * 4);
    ctx.beginPath();
    ctx.moveTo(0, -sp.r);
    ctx.lineTo(sp.r * 0.7, 0);
    ctx.lineTo(0, sp.r);
    ctx.lineTo(-sp.r * 0.7, 0);
    ctx.closePath();
    ctx.fill();
    ctx.restore();
  }
}

function ademoDraw() {
  var rt = ademoRt;
  if (!rt || !rt.ctx) return;
  var ctx = rt.ctx, W = ademoStage.w, H = ademoStage.h;
  var mk = ademoModeKey();
  var accent = rt.accent || '56,189,248';

  ctx.clearRect(0, 0, W, H);
  if (rt.bgImg) {
    var iw = rt.bgImg.naturalWidth, ih = rt.bgImg.naturalHeight;
    if (iw > 0 && ih > 0) {
      var s = ademoBgScale(ademoPersist.bgMode, iw, ih, W, H);
      ctx.drawImage(rt.bgImg, (W - iw * s) / 2, (H - ih * s) / 2, iw * s, ih * s);
    }
  }

  // 2.5D 清版地面纵深带提示线
  if (mk === 'beat-em-up') {
    var bandTop = ademoBeatEmUpBandTop();
    ctx.fillStyle = 'rgba(15,23,42,0.28)';
    ctx.fillRect(0, bandTop, W, H - bandTop);
    ctx.strokeStyle = 'rgba(' + accent + ',0.38)';
    ctx.setLineDash([6, 4]);
    ctx.beginPath();
    ctx.moveTo(0, bandTop + 0.5);
    ctx.lineTo(W, bandTop + 0.5);
    ctx.stroke();
    ctx.setLineDash([]);
  }

  // 等距战棋网格
  if (mk === 'iso-tactic') {
    ademoDrawIsoBoard(ctx, accent);
  }

  // 碰撞体矩形
  ctx.fillStyle = 'rgba(' + accent + ',0.25)';
  ctx.strokeStyle = 'rgba(' + accent + ',0.9)';
  ctx.lineWidth = 1.5;
  var bodies = ademoPersist.bodies;
  for (var i = 0; i < bodies.length; i++) {
    ctx.fillRect(bodies[i].x, bodies[i].y, bodies[i].w, bodies[i].h);
    ctx.strokeRect(bodies[i].x + 0.5, bodies[i].y + 0.5, bodies[i].w - 1, bodies[i].h - 1);
  }
  if (rt.dragRect) {
    ctx.setLineDash([6, 4]);
    ctx.strokeRect(rt.dragRect.x + 0.5, rt.dragRect.y + 0.5, rt.dragRect.w - 1, rt.dragRect.h - 1);
    ctx.setLineDash([]);
  }

  var e = ademoEnt;
  // BeatEmUp 脚底高度感知椭圆阴影
  if (mk === 'beat-em-up') {
    var shScale = Math.max(0.42, 1 - e.jumpY / 260);
    ctx.save();
    ctx.fillStyle = 'rgba(0,0,0,' + (0.38 * shScale).toFixed(2) + ')';
    ctx.beginPath();
    ctx.ellipse(e.x + e.w / 2, e.z, Math.max(10, e.w * 0.42 * shScale), Math.max(4, 10 * shScale), 0, 0, Math.PI * 2);
    ctx.fill();
    ctx.restore();
  }

  // 绘制角色精灵（以脚底中心锚定，跨 192x208 / 256x256 多图集保持世界比例不跳帧）
  var fr = ademoSM.frame();
  var cur = ademoSM.current();
  var st = ademoSM._state && ademoSM._state(cur);
  var autoMirror = ademoShouldMirror(cur, e.facing);
  var needMirror = !!(autoMirror || (st && st.mirror));

  if (fr) {
    var baseRef = ademoFrameRef();
    var renderScale = baseRef.h > 0 ? (ademoStandHeight() / baseRef.h) : ademoPersist.scale;
    var drawW = fr.w * renderScale;
    var drawH = fr.h * renderScale;
    var footX = e.x + e.w / 2;
    var footY = (mk === 'beat-em-up') ? (e.z - e.jumpY) : (e.y + e.h);
    ctx.save();
    ctx.translate(footX, footY);
    if (needMirror) ctx.scale(-1, 1);
    ctx.drawImage(fr.img, fr.sx, fr.sy, fr.w, fr.h, -drawW / 2, -drawH, drawW, drawH);
    ctx.restore();
  } else {
    ctx.fillStyle = 'rgba(' + accent + ',0.85)';
    ctx.beginPath();
    if (ctx.roundRect) ctx.roundRect(e.x, e.y, e.w, e.h, Math.min(10, e.w / 4));
    else ctx.rect(e.x, e.y, e.w, e.h);
    ctx.fill();
    ctx.fillStyle = '#0b0c13';
    var eyeY = e.y + e.h * 0.3, eyeR = Math.max(2, e.w * 0.07);
    var eyeOff = e.w * 0.18 + e.facing * e.w * 0.06;
    ctx.beginPath();
    ctx.arc(e.x + e.w / 2 - eyeOff, eyeY, eyeR, 0, Math.PI * 2);
    ctx.arc(e.x + e.w / 2 + eyeOff, eyeY, eyeR, 0, Math.PI * 2);
    ctx.fill();
  }

  // 弹幕与火花
  ademoDrawPools(ctx);

  // HUD 调试面板（固定等宽英文，清晰展示策略/镜像/回退/弹幕诊断）
  var flags = (needMirror ? ' [mirror]' : '') + (ademoSM.isFallback() ? ' [fallback]' : '') + (ademoSM.isFrozen() ? ' [hold]' : '');
  var hudW = Math.min(Math.max(280, W - 12), 510);
  ctx.fillStyle = 'rgba(0,0,0,0.5)';
  ctx.fillRect(6, 6, hudW, 56);
  ctx.fillStyle = '#e5e7eb';
  ctx.font = '11px ui-monospace, Consolas, monospace';
  ctx.textBaseline = 'top';
  ctx.fillText('mode=' + ademoPersist.type1 + '/' + ademoPersist.type2 +
    '  policy=' + ademoFacingPolicy() +
    '  state=' + (cur || '-') + flags, 12, 11);
  ctx.fillText('event=' + ademoMotionEvent() +
    '  facing=' + (e.facing < 0 ? 'L' : 'R') +
    '  ground=' + e.onGround +
    '  crouch=' + e.crouching +
    '  aim=' + e.aimDir.x.toFixed(1) + ',' + e.aimDir.y.toFixed(1) +
    '  proj=' + ademoProjectiles.length, 12, 27);
  var extra = mk === 'iso-tactic'
    ? ('  iso=(' + e.isoCol + ',' + e.isoRow + ') path=' + (e.isoPath ? e.isoPath.length : 0))
    : (mk === 'beat-em-up' ? ('  z=' + Math.round(e.z) + ' jy=' + Math.round(e.jumpY)) : '');
  ctx.fillText('x=' + Math.round(e.x) + ' y=' + Math.round(e.y) +
    '  vx=' + Math.round(e.vx) + ' vy=' + Math.round(e.vy) +
    '  bodies=' + bodies.length + extra +
    (rt.bodyMode ? '  [DRAW MODE]' : ''), 12, 43);
}

// ---- 主循环（保留 __ademo.setPaused 暂停语义） -------------------------------
var ademoPaused = false;

function ademoLoop(ts) {
  var rt = ademoRt;
  if (!rt) return;
  if (rt.lastTs == null) rt.lastTs = ts;
  var dtMs = Math.min(ts - rt.lastTs, 100);
  rt.lastTs = ts;
  if (ademoTypeImplemented() && !ademoPaused) {
    ademoStep(dtMs / 1000);
    var rm = ademoResolveMotion();
    ademoSM.setEvent(rm.event, { freezeFrame0: rm.freezeFrame0 });
    ademoSM.tick(dtMs);
  }
  ademoDraw();
  rt.raf = requestAnimationFrame(ademoLoop);
}

// ---- 画布自适应 --------------------------------------------------------------
function ademoResize() {
  var rt = ademoRt;
  if (!rt || !rt.canvas || !rt.stageWrap) return;
  var w = rt.stageWrap.clientWidth, h = rt.stageWrap.clientHeight;
  if (w < 10 || h < 10) return;
  var dpr = window.devicePixelRatio || 1;
  rt.canvas.width = Math.round(w * dpr);
  rt.canvas.height = Math.round(h * dpr);
  rt.ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  ademoStage.w = w;
  ademoStage.h = h;
  if (ademoModeKey() === 'iso-tactic') {
    var pt = ademoIsoToScreen(ademoEnt.isoCol, ademoEnt.isoRow);
    ademoEnt.x = pt.x - ademoEnt.w / 2;
    ademoEnt.y = pt.y - ademoEnt.h;
  } else {
    ademoClampEntity();
  }
}

// ---- 键盘与鼠标输入 ----------------------------------------------------------
function ademoIsFormTarget(e) {
  var tag = e.target && e.target.tagName;
  return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || (e.target && e.target.isContentEditable);
}

function ademoCheckDoubleTapDash(dirKey, dirSign) {
  var now = Date.now();
  if (ademoLastTap.key === dirKey && now - ademoLastTap.ts <= ADEMO_DOUBLE_TAP_MS) {
    ademoLastTap.key = '';
    ademoLastTap.ts = 0;
    ademoDash(dirSign, 0);
    return;
  }
  ademoLastTap.key = dirKey;
  ademoLastTap.ts = now;
}

function ademoOnKeyDown(e) {
  if (ademoPaused) return;
  if (!ademoRt) return;
  if (typeof topOpenModal === 'function' && topOpenModal()) return;
  if (ademoIsFormTarget(e)) return;

  if (ademoMatchLocal(ADEMO_SHORTCUTS.exitBody, e) && ademoRt.bodyMode) {
    e.preventDefault();
    e.stopPropagation();
    ademoSetBodyMode(false);
    return;
  }

  var mk = ademoModeKey();
  var k = (e.key || '').toLowerCase();

  // 等距战棋支持方向键 / WASD 逐格移动。
  if (mk === 'iso-tactic') {
    if (e.key === 'ArrowLeft' || k === 'a') { ademoKeys.left = true; if (!e.repeat) ademoStepIsoDir(-1, 0); }
    else if (e.key === 'ArrowRight' || k === 'd') { ademoKeys.right = true; if (!e.repeat) ademoStepIsoDir(1, 0); }
    else if (e.key === 'ArrowUp' || k === 'w') { ademoKeys.up = true; if (!e.repeat) ademoStepIsoDir(0, -1); }
    else if (e.key === 'ArrowDown' || k === 's') { ademoKeys.down = true; if (!e.repeat) ademoStepIsoDir(0, 1); }
    else if (e.key === 'Shift') { ademoKeys.shift = true; return; }
    else if (e.key === 'Control') { ademoKeys.ctrl = true; return; }
    else return;
    e.preventDefault();
    return;
  }

  if (e.key === 'ArrowLeft' || k === 'a') {
    if (!e.repeat && !ademoKeys.left && ademoCanDashMode(mk)) ademoCheckDoubleTapDash('L', -1);
    ademoKeys.left = true;
    e.preventDefault();
    return;
  }
  if (e.key === 'ArrowRight' || k === 'd') {
    if (!e.repeat && !ademoKeys.right && ademoCanDashMode(mk)) ademoCheckDoubleTapDash('R', 1);
    ademoKeys.right = true;
    e.preventDefault();
    return;
  }
  if (e.key === 'ArrowDown' || k === 's') {
    ademoKeys.down = true;
    e.preventDefault();
    return;
  }
  if (e.key === 'ArrowUp' || k === 'w') {
    if (mk === 'platformer') {
      if (!e.repeat) ademoTryJump();
    } else {
      ademoKeys.up = true;
    }
    e.preventDefault();
    return;
  }
  if (e.key === 'Shift') { ademoKeys.shift = true; return; }
  if (e.key === 'Control') { ademoKeys.ctrl = true; return; }
  if (e.key === ' ') {
    if (mk === 'platformer' || mk === 'beat-em-up') {
      if (!e.repeat) ademoTryJump();
    } else {
      ademoKeys.shoot = true;
      if (!e.repeat) ademoAttack();
    }
    e.preventDefault();
    return;
  }
  if (k === 'j' || k === 'z') {
    ademoKeys.shoot = true;
    if (!e.repeat) ademoAttack();
    e.preventDefault();
    return;
  }
  if (k === 'k') {
    if (mk === 'run-and-gun') { if (!e.repeat) ademoTryJump(); }
    else if (!e.repeat) ademoDash();
    e.preventDefault();
    return;
  }
  if (k === 'x' && mk === 'run-and-gun') {
    if (!e.repeat) ademoTryJump();
    e.preventDefault();
    return;
  }
  if (k === 'l') {
    if (ademoCanBlockMode(mk)) ademoKeys.block = true;
    e.preventDefault();
    return;
  }
}

function ademoOnKeyUp(e) {
  if (!ademoRt) return;
  var k = (e.key || '').toLowerCase();
  if (e.key === 'ArrowLeft' || k === 'a') ademoKeys.left = false;
  else if (e.key === 'ArrowRight' || k === 'd') ademoKeys.right = false;
  else if (e.key === 'ArrowDown' || k === 's') ademoKeys.down = false;
  else if (e.key === 'ArrowUp' || k === 'w') ademoKeys.up = false;
  else if (e.key === 'Shift') ademoKeys.shift = false;
  else if (e.key === 'Control') ademoKeys.ctrl = false;
  else if (e.key === ' ' || k === 'j' || k === 'z') ademoKeys.shoot = false;
  else if (k === 'l') ademoKeys.block = false;
}

function ademoOnBlur() {
  ademoKeys.left = false;
  ademoKeys.right = false;
  ademoKeys.up = false;
  ademoKeys.down = false;
  ademoKeys.shift = false;
  ademoKeys.ctrl = false;
  ademoKeys.shoot = false;
  ademoKeys.block = false;
}

function ademoStagePos(e) {
  var rect = ademoRt.canvas.getBoundingClientRect();
  return { x: e.clientX - rect.left, y: e.clientY - rect.top };
}

function ademoNormRect(a, b) {
  return {
    x: Math.min(a.x, b.x), y: Math.min(a.y, b.y),
    w: Math.abs(a.x - b.x), h: Math.abs(a.y - b.y)
  };
}

// ---- 多图集与 locomotion 元数据加载 ----------------------------------------
function ademoFindActivePet(snap) {
  if (!snap || typeof snap !== 'object') return null;
  var cfg = snap.config || {};
  var activeId = cfg.petId || '';
  var customs = Array.isArray(cfg.customPets) ? cfg.customPets : [];
  var builtins = Array.isArray(snap.builtinPets) ? snap.builtinPets : [];
  for (var i = 0; i < customs.length; i++) {
    if (customs[i] && customs[i].id === activeId) return customs[i];
  }
  for (var bi = 0; bi < builtins.length; bi++) {
    if (builtins[bi] && builtins[bi].id === activeId) return builtins[bi];
  }
  return builtins.length > 0 ? builtins[0] : null;
}

function ademoExtractPetSprites(snap) {
  if (!snap || typeof snap !== 'object') return [];
  var pet = ademoFindActivePet(snap);
  if (!pet) return [];

  if (pet.kind === 'bundle' && pet.sprite) {
    var assetUrl = function (fileName) {
      return '/api/pet/assets/' + encodeURIComponent(pet.id) + '/' + encodeURIComponent(fileName);
    };
    var sp = pet.sprite;
    var sheets = (sp.sheets && typeof sp.sheets === 'object') ? sp.sheets : {};
    var anims = (sp.animations && typeof sp.animations === 'object') ? sp.animations : {};
    var names = Object.keys(anims);
    var out = [];
    for (var k = 0; k < names.length; k++) {
      var animName = names[k];
      var anim = anims[animName];
      if (!anim) continue;
      var shKey = anim.sheet || sp.defaultSheet || '';
      var sh = (shKey && sheets[shKey]) ? sheets[shKey] : null;
      var fileName = (sh && sh.fileName) ? sh.fileName : pet.fileName;
      if (!fileName) continue;
      var rawCols = Math.floor(Number((sh && sh.columns) || sp.columns));
      var rawRows = Math.floor(Number((sh && sh.rows) || sp.rows));
      var cols = Math.max(1, isFinite(rawCols) && rawCols > 0 ? rawCols : 1);
      var rows = Math.max(1, isFinite(rawRows) && rawRows > 0 ? rawRows : 1);
      var rawRow = Math.floor(Number(anim.row));
      var rawCol = Math.floor(Number(anim.col));
      var rawFrames = Math.floor(Number(anim.frames));
      var row = Math.min(rows - 1, Math.max(0, isFinite(rawRow) ? rawRow : 0));
      var col = Math.min(cols - 1, Math.max(0, isFinite(rawCol) ? rawCol : 0));
      var frames = Math.min(cols - col, Math.max(1, isFinite(rawFrames) && rawFrames > 0 ? rawFrames : 1));
      var start = row * cols + col;
      var end = start + frames - 1;
      var rawFps = Number(anim.fps || (sh && sh.fps) || sp.fps || pet.spriteFps);
      var fps = Math.max(1, Math.round(isFinite(rawFps) && rawFps > 0 ? rawFps : 8));
      out.push({
        name: animName,
        src: assetUrl(fileName),
        cols: cols,
        rows: rows,
        start: start,
        end: end,
        fps: fps,
        mirror: false
      });
    }
    if (out.length > 0) return out;
    if (pet.fileName) {
      var rawDefCols = Math.floor(Number(sp.columns));
      var rawDefRows = Math.floor(Number(sp.rows));
      var defCols = Math.max(1, isFinite(rawDefCols) && rawDefCols > 0 ? rawDefCols : 1);
      var defRows = Math.max(1, isFinite(rawDefRows) && rawDefRows > 0 ? rawDefRows : 1);
      var rawDefFps = Number(sp.fps || pet.spriteFps);
      return [{
        name: 'idle',
        src: assetUrl(pet.fileName),
        cols: defCols,
        rows: defRows,
        start: 0,
        end: Math.max(0, defCols * defRows - 1),
        fps: Math.max(1, Math.round(isFinite(rawDefFps) && rawDefFps > 0 ? rawDefFps : 8)),
        mirror: false
      }];
    }
    return [];
  }

  if (pet.fileName && pet.id && !pet.url && !pet.assetUrl) {
    return [{
      name: 'idle',
      src: '/api/pet/assets/' + encodeURIComponent(pet.id) + '/' + encodeURIComponent(pet.fileName),
      cols: 1,
      rows: 1,
      start: 0,
      end: 0,
      fps: 8,
      mirror: false
    }];
  }

  var directUrl = pet.url || pet.assetUrl;
  if (directUrl) {
    return [{
      name: 'idle',
      src: directUrl,
      cols: 1,
      rows: 1,
      start: 0,
      end: 0,
      fps: 8,
      mirror: false
    }];
  }
  return [];
}

function ademoLoadActions() {
  var myGen = ++ademoLoadGen;
  ademoSM.reset();
  ademoApplyLocomotion(null);
  ademoDefaultAnimName = 'idle';
  ademoSyncToolbar();

  fetch('/api/pet/state').then(function (r) { return r.json(); }).then(function (snap) {
    if (myGen !== ademoLoadGen || !ademoRt) return;
    var activePet = ademoFindActivePet(snap);
    if (activePet && activePet.sprite && activePet.sprite.defaultAnimation) {
      ademoDefaultAnimName = activePet.sprite.defaultAnimation;
    }

    // 并行拉取 /api/pet/manifest/{id} 读取 locomotion 扩展元数据（缺省降级默认）。
    if (activePet && activePet.id) {
      fetch('/api/pet/manifest/' + encodeURIComponent(activePet.id))
        .then(function (mr) { return mr.ok ? mr.json() : null; })
        .then(function (manifest) {
          if (myGen !== ademoLoadGen || !ademoRt) return;
          ademoApplyLocomotion(manifest && manifest.locomotion);
          ademoSyncToolbar();
        })
        .catch(function () {
          if (myGen !== ademoLoadGen || !ademoRt) return;
          ademoApplyLocomotion(null);
        });
    }

    var defs = ademoExtractPetSprites(snap);
    if (!defs.length) {
      ademoSyncToolbar();
      return;
    }

    // 按 URL 去重加载每张图集，并在单次运行时内复用已完成的 Image 对象。
    var bySrc = {};
    var srcOrder = [];
    defs.forEach(function (d) {
      if (!d || !d.src || !d.name) return;
      if (!bySrc[d.src]) { bySrc[d.src] = []; srcOrder.push(d.src); }
      bySrc[d.src].push(d);
    });
    var pending = srcOrder.length;
    if (pending === 0) {
      ademoSyncToolbar();
      return;
    }
    var sheetCache = (ademoRt && ademoRt.sheetCache) || {};
    var finishSheet = function () {
      if (--pending <= 0) {
        var rm = ademoResolveMotion();
        ademoSM.setEvent(rm.event, { freezeFrame0: rm.freezeFrame0 });
      }
      ademoSyncEntitySize();
      ademoSyncToolbar();
    };
    srcOrder.forEach(function (src) {
      var cached = sheetCache[src];
      if (cached && cached.complete && cached.naturalWidth > 0) {
        bySrc[src].forEach(function (d) {
          ademoSM.register(d.name, {
            img: cached, cols: d.cols, rows: d.rows, start: d.start, end: d.end, fps: d.fps, mirror: !!d.mirror
          });
        });
        finishSheet();
        return;
      }
      var img = new Image();
      img.onload = function () {
        if (myGen !== ademoLoadGen || !ademoRt) return;
        sheetCache[src] = img;
        bySrc[src].forEach(function (d) {
          ademoSM.register(d.name, {
            img: img, cols: d.cols, rows: d.rows, start: d.start, end: d.end, fps: d.fps, mirror: !!d.mirror
          });
        });
        finishSheet();
      };
      img.onerror = function () {
        if (myGen !== ademoLoadGen || !ademoRt) return;
        finishSheet();
      };
      img.src = src;
    });
  }).catch(function () {
    if (myGen !== ademoLoadGen || !ademoRt) return;
    ademoSyncToolbar();
  });
}

// ---- 页面生命周期 ------------------------------------------------------------
function renderAssistantDemo(container) {
  cleanupAssistantDemo();

  ademoPersist.scale = Math.min(1, Math.max(0.01, ademoPersist.scale || 1));

  container.innerHTML =
    '<div class="demo-shell">' +
      '<div class="demo-toolbar">' +
        '<button type="button" class="btn demo-toggle" data-tooltip="' + escapeHtml(t('demoTabGames')) + '">' + escapeHtml(ademoActiveTab === 'games' ? t('demoTabGames') : t('demoTabAssistant')) + '</button>' +
        '<span class="ademo-sep demo-toggle-sep"></span>' +
        '<span class="ademo-toolbar-fields" style="display:flex;align-items:center;gap:8px;flex:1;min-width:0">' +
        '<div class="ademo-type1-wrap"></div>' +
        '<div class="ademo-type2-wrap"></div>' +
        '<span class="ademo-sep"></span>' +
        '<button type="button" class="btn ademo-set-bg">' + escapeHtml(t(ademoPersist.bgPath ? 'demoClearBackground' : 'demoSetBackground')) + '</button>' +
        '<div class="ademo-bgmode-wrap"></div>' +
        '<span class="ademo-sep"></span>' +
        '<button type="button" class="btn ademo-body-sq ademo-add-body" data-tooltip="' + escapeHtml(t('demoAddBody')) + '" aria-label="' + escapeHtml(t('demoAddBody')) + '">' + ADEMO_SVG_ADD_BODY + '</button>' +
        '<button type="button" class="btn btn-ghost ademo-body-sq ademo-undo-body" data-tooltip="' + escapeHtml(t('demoUndoBody')) + '" aria-label="' + escapeHtml(t('demoUndoBody')) + '">' + ADEMO_SVG_UNDO_BODY + '</button>' +
        '<button type="button" class="btn btn-ghost ademo-body-sq ademo-clear-bodies" data-tooltip="' + escapeHtml(t('demoClearBodies')) + '" aria-label="' + escapeHtml(t('demoClearBodies')) + '">' + ADEMO_SVG_CLEAR_BODY + '</button>' +
        '<span class="ademo-body-count"></span>' +
        '<span class="ademo-sep"></span>' +
        '<label class="ademo-scale-label">' + escapeHtml(t('demoScale')) +
          ' <input type="range" class="ademo-scale" min="0.01" max="1" step="0.01" value="' + ademoPersist.scale + '">' +
        '</label>' +
        '<label class="ademo-scale-label" data-tooltip="' + escapeHtml(t('demoScaleToDesc')) + '">' + escapeHtml(t('demoScaleToW')) +
          ' <input type="number" class="input ademo-scaleto ademo-scaleto-w" min="1" step="1">' +
        '</label>' +
        '<label class="ademo-scale-label" data-tooltip="' + escapeHtml(t('demoScaleToDesc')) + '">' + escapeHtml(t('demoScaleToH')) +
          ' <input type="number" class="input ademo-scaleto ademo-scaleto-h" min="1" step="1">' +
        '</label>' +
        '<span class="ademo-no-actions" data-tooltip="' + escapeHtml(t('demoNoActions')) + '">!</span>' +
        '</span>' +
        '<button type="button" class="btn btn-ghost demo-fs-btn ademo-fs-btn" data-tooltip="' + escapeHtml(t('demoEnterFullscreen')) + '" aria-label="' + escapeHtml(t('demoEnterFullscreen')) + '">' + ADEMO_SVG_FULLSCREEN + '</button>' +
      '</div>' +
      '<div class="demo-pane-ademo"' + (ademoActiveTab !== 'ademo' ? ' hidden' : '') + '>' +
    '<div class="ademo-root">' +
      '<div class="ademo-stage-wrap"><canvas class="ademo-stage"></canvas><button type="button" class="ademo-fs-exit" data-tooltip="' + escapeHtml(t('demoExitFullscreen')) + '" aria-label="' + escapeHtml(t('demoExitFullscreen')) + '" style="display:none">' + ADEMO_SVG_CLOSE + '</button></div>' +
      '<div class="ademo-hint">' + escapeHtml(t(ademoHintKey())) + '</div>' +
      '</div>' +
      '</div>' +
      '<div class="demo-pane-games"' + (ademoActiveTab !== 'games' ? ' hidden' : '') + '></div>' +
    '</div>';

  (function bindDemoToggle() {
    var btn = container.querySelector('.demo-toggle');
    if (!btn) return;
    btn.addEventListener('click', function () {
      ademoActiveTab = ademoActiveTab === 'ademo' ? 'games' : 'ademo';
      ademoSyncShellTabs();
      btn.blur();
    });
  })();

  var wrap = container.querySelector('.ademo-root');
  var stageWrap = container.querySelector('.ademo-stage-wrap');
  var canvas = container.querySelector('.ademo-stage');
  var toolbar = container.querySelector('.demo-toolbar');
  var accentRaw = '';
  try {
    var hex = (getComputedStyle(document.documentElement).getPropertyValue('--accent') || '').trim();
    var m = /^#([0-9a-f]{2})([0-9a-f]{2})([0-9a-f]{2})$/i.exec(hex);
    if (m) accentRaw = parseInt(m[1], 16) + ',' + parseInt(m[2], 16) + ',' + parseInt(m[3], 16);
  } catch (e0) {}

  ademoRt = {
    wrap: wrap,
    stageWrap: stageWrap,
    canvas: canvas,
    toolbar: toolbar,
    ctx: canvas.getContext('2d'),
    ro: null,
    raf: 0,
    lastTs: null,
    bgImg: null,
    sheetCache: {},
    bodyMode: false,
    dragStart: null,
    dragRect: null,
    accent: accentRaw || '56,189,248'
  };
  if (!wrap || !stageWrap || !canvas) {
    console.error('renderAssistantDemo: missing stage elements', { wrap: !!wrap, stageWrap: !!stageWrap, canvas: !!canvas });
    ademoSyncToolbar();
    return;
  }

  (function bindFullscreenButtons() {
    var fsBtn = container.querySelector('.demo-fs-btn');
    if (fsBtn) fsBtn.addEventListener('click', function () { ademoToggleFullscreen(); this.blur(); });
    var fsExit = container.querySelector('.ademo-fs-exit');
    if (fsExit) fsExit.addEventListener('click', function () { ademoSetFullscreen(false); this.blur(); });
  })();
  ademoRt._fsKeyHandler = function (e) { ademoHandleFullscreenShortcut(e); };
  window.addEventListener('keydown', ademoRt._fsKeyHandler);
  ademoSyncToolbar();

  (function bindSetBg() {
    var setBg = container.querySelector('.ademo-set-bg');
    if (!setBg) return;
    setBg.addEventListener('click', function () {
      if (!ademoPersist.bgPath) { ademoPickBackground(); return; }
      ademoClearBackground();
    });
  })();

  function ademoMakeOpts(map, labelPrefix) {
    var opts = [];
    Object.keys(map).forEach(function (k) {
      var lab = labelPrefix ? t(labelPrefix + k.charAt(0).toUpperCase() + k.slice(1)) : k;
      opts.push({ value: k, label: lab || k });
    });
    return opts;
  }
  function escapeAttr(s) {
    if (typeof window.escapeAttr === 'function') return window.escapeAttr(s);
    return String(s).replace(/&/g, '&amp;').replace(/"/g, '&quot;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/'/g, '&#39;');
  }
  function ademoRenderType1() {
    var c = (toolbar || container).querySelector('.ademo-type1-wrap');
    if (!c) return;
    var opts = ademoMakeOpts(ADEMO_TYPES, 'demoType');
    if (typeof renderCustomSelectHtml === 'function') {
      c.innerHTML = renderCustomSelectHtml('ademo-type1-wrap', 'ademo-type1', opts, ademoPersist.type1, 'ademoOnType1Change(this.value)', 'min-width:92px;width:auto');
    } else {
      c.innerHTML = '<select class="input ademo-type1" id="ademo-type1">' + opts.map(function (o) {
        return '<option value="' + escapeAttr(o.value) + '"' + (o.value === ademoPersist.type1 ? ' selected' : '') + '>' + escapeHtml(o.label) + '</option>';
      }).join('') + '</select>';
      var sel = c.querySelector('#ademo-type1');
      if (sel) sel.addEventListener('change', function () { ademoOnType1Change(sel.value); });
    }
  }
  function ademoRenderType2() {
    var c = (toolbar || container).querySelector('.ademo-type2-wrap');
    if (!c) return;
    var keys = ADEMO_TYPES[ademoPersist.type1] || [];
    var opts = keys.map(function (k) { return { value: k, label: t('demoSub' + k) || k }; });
    if (typeof renderCustomSelectHtml === 'function') {
      c.innerHTML = renderCustomSelectHtml('ademo-type2-wrap', 'ademo-type2', opts, ademoPersist.type2, 'ademoOnType2Change(this.value)', 'min-width:108px;width:auto');
    } else {
      c.innerHTML = '<select class="input ademo-type2" id="ademo-type2">' + opts.map(function (o) {
        return '<option value="' + escapeAttr(o.value) + '"' + (o.value === ademoPersist.type2 ? ' selected' : '') + '>' + escapeHtml(o.label) + '</option>';
      }).join('') + '</select>';
      var sel = c.querySelector('#ademo-type2');
      if (sel) sel.addEventListener('change', function () { ademoOnType2Change(sel.value); });
    }
  }
  function ademoRenderBgMode() {
    var c = (toolbar || container).querySelector('.ademo-bgmode-wrap');
    if (!c) return;
    var opts = [
      { value: 'fit-width', label: t('demoBgFitWidth') },
      { value: 'fit-height', label: t('demoBgFitHeight') },
      { value: 'pixel', label: t('demoBgPixel') }
    ];
    if (typeof renderCustomSelectHtml === 'function') {
      c.innerHTML = renderCustomSelectHtml('ademo-bgmode-wrap', 'ademo-bg-mode', opts, ademoPersist.bgMode, 'ademoOnBgModeChange(this.value)', 'min-width:110px;width:auto');
    } else {
      c.innerHTML = '<select class="input ademo-bg-mode" id="ademo-bg-mode">' + opts.map(function (o) {
        return '<option value="' + escapeAttr(o.value) + '"' + (o.value === ademoPersist.bgMode ? ' selected' : '') + '>' + escapeHtml(o.label) + '</option>';
      }).join('') + '</select>';
      var sel = c.querySelector('#ademo-bg-mode');
      if (sel) sel.addEventListener('change', function () { ademoOnBgModeChange(sel.value); });
    }
  }
  window.ademoOnType1Change = function (v) { ademoSetType(v, null); ademoRenderType2(); };
  window.ademoOnType2Change = function (v) { ademoSetType(ademoPersist.type1, v); };
  window.ademoOnBgModeChange = function (v) { ademoPersist.bgMode = v; };
  ademoRenderType1();
  ademoRenderType2();
  ademoRenderBgMode();

  ademoRt.syncSubtypes = function () {
    ademoRenderType2();
    try {
      var sel = (toolbar || container).querySelector('#ademo-bg-mode');
      if (sel && sel.value !== ademoPersist.bgMode) ademoRenderBgMode();
    } catch (e1) {}
  };

  (function bindBodyAndScale() {
    var addBody = container.querySelector('.ademo-add-body');
    if (addBody) addBody.addEventListener('click', function () { ademoSetBodyMode(!ademoRt.bodyMode); });
    var undoBody = container.querySelector('.ademo-undo-body');
    if (undoBody) undoBody.addEventListener('click', ademoUndoBody);
    var clearBodies = container.querySelector('.ademo-clear-bodies');
    if (clearBodies) clearBodies.addEventListener('click', ademoClearBodies);
    var scaleInput = container.querySelector('.ademo-scale');
    if (scaleInput) {
      scaleInput.addEventListener('input', function () { ademoApplyScale(parseFloat(scaleInput.value)); });
      scaleInput.addEventListener('change', function () { scaleInput.blur(); });
    }
    var scaleWInput = container.querySelector('.ademo-scaleto-w');
    if (scaleWInput) scaleWInput.addEventListener('change', function () {
      var vw = parseFloat(scaleWInput.value);
      if (vw > 0) ademoApplyScale(vw / ademoFrameRef().w);
      ademoSyncScaleControls();
      scaleWInput.blur();
    });
    var scaleHInput = container.querySelector('.ademo-scaleto-h');
    if (scaleHInput) scaleHInput.addEventListener('change', function () {
      var vh = parseFloat(scaleHInput.value);
      if (vh > 0) ademoApplyScale(vh / ademoFrameRef().h);
      ademoSyncScaleControls();
      scaleHInput.blur();
    });
  })();

  // 舞台鼠标交互：绘制碰撞体 / 等距选格寻路 / 右键移动 / 左键攻击或连射。
  canvas.addEventListener('contextmenu', function (e) {
    e.preventDefault();
    if (!ademoRt || ademoRt.bodyMode) return;
    var p = ademoStagePos(e);
    var mk = ademoModeKey();
    if (mk === 'iso-tactic') {
      var rc = ademoScreenToIso(p.x, p.y);
      ademoMoveToIsoCell(rc.col, rc.row);
      return;
    }
    if (mk === 'beat-em-up') {
      var bandTop = ademoBeatEmUpBandTop();
      ademoEnt.moveTarget = {
        x: Math.max(0, Math.min(ademoStage.w - ademoEnt.w, p.x - ademoEnt.w / 2)),
        y: Math.max(bandTop, Math.min(ademoStage.h, p.y))
      };
      return;
    }
    if (ademoPersist.type1 === 'topdown' || mk === 'side-stg') {
      ademoEnt.moveTarget = {
        x: Math.max(0, Math.min(ademoStage.w - ademoEnt.w, p.x - ademoEnt.w / 2)),
        y: Math.max(0, Math.min(ademoStage.h - ademoEnt.h, p.y - ademoEnt.h / 2))
      };
      return;
    }
    ademoEnt.moveTarget = {
      x: Math.max(0, Math.min(ademoStage.w - ademoEnt.w, p.x - ademoEnt.w / 2)),
      y: null
    };
  });
  canvas.addEventListener('mousedown', function (e) {
    if (!ademoRt || e.button !== 0) return;
    if (ademoRt.bodyMode) {
      ademoRt.dragStart = ademoStagePos(e);
      ademoRt.dragRect = null;
      return;
    }
    var p = ademoStagePos(e);
    var mk = ademoModeKey();
    if (mk === 'iso-tactic') {
      var rc = ademoScreenToIso(p.x, p.y);
      ademoMoveToIsoCell(rc.col, rc.row);
      return;
    }
    ademoKeys.shoot = true;
    ademoAttack();
  });
  canvas.addEventListener('mousemove', function (e) {
    if (!ademoRt) return;
    var p = ademoStagePos(e);
    ademoAim.x = p.x;
    ademoAim.y = p.y;
    ademoAim.active = true;
    if (ademoRt.dragStart) ademoRt.dragRect = ademoNormRect(ademoRt.dragStart, p);
  });
  canvas.addEventListener('mouseup', function (e) {
    if (!ademoRt) return;
    if (e.button === 0) ademoKeys.shoot = false;
    if (!ademoRt.dragStart || e.button !== 0) return;
    var r = ademoNormRect(ademoRt.dragStart, ademoStagePos(e));
    ademoRt.dragStart = null;
    ademoRt.dragRect = null;
    if (r.w >= ADEMO_MIN_BODY && r.h >= ADEMO_MIN_BODY) {
      ademoAddBody({ x: Math.round(r.x), y: Math.round(r.y), w: Math.round(r.w), h: Math.round(r.h) });
    }
  });
  canvas.addEventListener('mouseleave', function () {
    if (!ademoRt) return;
    ademoRt.dragStart = null;
    ademoRt.dragRect = null;
    ademoAim.active = false;
    ademoKeys.shoot = false;
  });

  window.addEventListener('keydown', ademoOnKeyDown, true);
  window.addEventListener('keyup', ademoOnKeyUp, true);
  window.addEventListener('blur', ademoOnBlur);

  if (window.ResizeObserver) {
    ademoRt.ro = new ResizeObserver(ademoResize);
    ademoRt.ro.observe(stageWrap);
  }
  ademoResize();
  ademoSpawnEntity();
  ademoLoadActions();
  if (ademoPersist.bgUrl) ademoReloadBackground();
  ademoSyncToolbar();
  ademoRt.raf = requestAnimationFrame(ademoLoop);
}

function cleanupAssistantDemo() {
  ademoLoadGen++;
  ademoClearPools();
  if (!ademoRt) return;
  cancelAnimationFrame(ademoRt.raf);
  if (ademoRt.ro) ademoRt.ro.disconnect();
  window.removeEventListener('keydown', ademoOnKeyDown, true);
  window.removeEventListener('keyup', ademoOnKeyUp, true);
  window.removeEventListener('blur', ademoOnBlur);
  if (ademoRt._fsKeyHandler) window.removeEventListener('keydown', ademoRt._fsKeyHandler);
  document.body.classList.remove('demo-stage-fullscreen');
  if (typeof window.toggleNativeFullscreen === 'function') { try { window.toggleNativeFullscreen(false); } catch (e0) {} }
  try { if (document.fullscreenElement) document.exitFullscreen && document.exitFullscreen().catch(function () {}); } catch (e1) {}
  if (ademoRt.wrap) ademoRt.wrap.classList.remove('ademo-fullscreen');
  var dgRoot = document.querySelector('.dg-root');
  if (dgRoot) dgRoot.classList.remove('dg-fullscreen');
  ademoRt.sheetCache = null;
  ademoRt.syncSubtypes = null;
  ademoRt = null;
  ademoOnBlur();
}

window.__ademo = {
  types: ADEMO_TYPES,
  sm: ademoSM,
  ent: ademoEnt,
  keys: ademoKeys,
  aim: ademoAim,
  persist: ademoPersist,
  stage: ademoStage,
  step: ademoStep,
  tryJump: ademoTryJump,
  attack: ademoAttack,
  dash: ademoDash,
  shoot: ademoShoot,
  setCrouch: ademoSetCrouch,
  crouching: function () { return !!ademoEnt.crouching; },
  blocking: function () { return !!ademoEnt.blocking; },
  setType: ademoSetType,
  modeKey: ademoModeKey,
  facingPolicy: ademoFacingPolicy,
  locomotion: function () { return ademoLocomotion; },
  applyLocomotion: ademoApplyLocomotion,
  findActivePet: ademoFindActivePet,
  isLeftNative: ademoIsLeftNative,
  isMirroring: function () { return ademoShouldMirror(ademoSM.current(), ademoEnt.facing); },
  projectiles: ademoProjectiles,
  sparks: ademoSparks,
  clearPools: ademoClearPools,
  clockMs: function () { return ademoClockMs; },
  isoGrid: {
    cols: ADEMO_ISO_COLS,
    rows: ADEMO_ISO_ROWS,
    layout: ademoIsoGridLayout,
    toScreen: ademoIsoToScreen,
    fromScreen: ademoScreenToIso,
    isBlocked: ademoIsoIsBlocked,
    findPath: ademoIsoFindPath
  },
  moveToIsoCell: ademoMoveToIsoCell,
  stepIsoDir: ademoStepIsoDir,
  spawn: ademoSpawnEntity,
  bgScale: ademoBgScale,
  extractPetSprites: ademoExtractPetSprites,
  applyScale: ademoApplyScale,
  frameRef: ademoFrameRef,
  resolveMotion: ademoResolveMotion,
  motionEvent: ademoMotionEvent,
  syncSize: ademoSyncEntitySize,
  addBody: ademoAddBody,
  clearBodies: ademoClearBodies,
  cleanup: cleanupAssistantDemo,
  setPaused: function (v) { ademoPaused = !!v; },
  isPaused: function () { return ademoPaused; },
  activeTab: function () { return ademoActiveTab; },
  setActiveTab: function (v) { ademoActiveTab = v === 'games' ? 'games' : 'ademo'; ademoSyncShellTabs(); },
  isFullscreen: ademoIsFullscreen,
  setFullscreen: ademoSetFullscreen,
  toggleFullscreen: ademoToggleFullscreen
};

if (typeof ShortcutHints !== 'undefined' && typeof ShortcutHints.register === 'function') {
  (function registerAdemoHints() {
    var inDemo = function (ctx) { return !ctx.modal && !ctx.dropdown && !!(ctx.demo && ctx.demo.active); };
    ShortcutHints.register([
      {
        id: 'demo.fullscreen',
        binding: ADEMO_SHORTCUTS.fullscreen,
        group: 'page',
        priority: 60,
        labelKey: 'shActDemoFullscreen',
        when: inDemo,
        target: '.demo-toolbar .demo-fs-btn'
      },
      {
        id: 'demo.exit-body',
        binding: ADEMO_SHORTCUTS.exitBody,
        group: 'page',
        priority: 85,
        labelKey: 'shActDemoExitBody',
        when: function (ctx) { return inDemo(ctx) && ctx.demo.tab === 'ademo' && ctx.demo.bodyMode; },
        target: '.ademo-add-body'
      },
      {
        id: 'demo.move',
        formatKey: function (ctx) {
          var d = ctx.demo || {};
          if (d.type1 === 'scroller' && (!d.type2 || d.type2 === 'Platformer')) return '← / →';
          return 'WASD / ←↑↓→';
        },
        group: 'page',
        priority: 55,
        allowShare: true,
        labelKey: 'shActDemoMove',
        when: function (ctx) { return inDemo(ctx) && ctx.demo.tab === 'ademo'; }
      },
      {
        id: 'demo.action',
        formatKey: function (ctx) {
          var d = ctx.demo || {};
          if (d.type1 === 'isometric') return 'Click / ←↑↓→';
          if (d.type2 === 'RunAndGun') return 'J / Z / Space / K / X';
          if (d.type2 === 'ARPG') return 'J / Z / Space / K / L';
          if (d.type2 === 'SideSTG' || d.type2 === 'VertSTG' || d.type1 === 'topdown') return 'J / Z / Space';
          if (d.type2 === 'BeatEmUp') return 'Space / J / K / L';
          return '↑ / Space / S↓ / J / K / L';
        },
        group: 'page',
        priority: 55,
        allowShare: true,
        labelKey: 'shActDemoAction',
        when: function (ctx) { return inDemo(ctx) && ctx.demo.tab === 'ademo'; }
      }
    ]);
  })();
}
