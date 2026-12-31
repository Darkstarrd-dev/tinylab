/* TinyLab · Neko Ojousama v3 交互式制作记录指南
 * 零外部依赖、零 fetch、零 getImageData；全量数据同步读取 window.PET_GUIDE_DATA
 * 所有动态内容一律经 escapeHtml / textContent 写入，严防 XSS
 */
(function () {
  'use strict';

  const DATA = window.PET_GUIDE_DATA;
  if (!DATA) {
    const main = document.getElementById('top');
    if (main) {
      main.textContent = '未能加载 ./data.js（请确认同目录存在 data.js）。';
    }
    return;
  }

  // ---------------------------------------------------------------------------
  // 通用安全与工具函数
  // ---------------------------------------------------------------------------
  function escapeHtml(str) {
    return String(str == null ? '' : str)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function safeRelUrl(path) {
    const s = String(path || '').trim();
    if (!s || /^(https?:|javascript:|data:)/i.test(s)) return '';
    return s.startsWith('./') ? s : './' + s.replace(/^\/+/, '');
  }

  function fmtBytes(bytes) {
    const n = Number(bytes || 0);
    if (!n) return '0 B';
    if (n >= 1024 * 1024) return (n / (1024 * 1024)).toFixed(2) + ' MiB';
    if (n >= 1024) return (n / 1024).toFixed(1) + ' KiB';
    return n + ' B';
  }

  function fmtInt(n) {
    return Number(n || 0).toLocaleString('zh-CN');
  }

  function highlightJson(objOrText) {
    const raw = typeof objOrText === 'string'
      ? objOrText
      : JSON.stringify(objOrText, null, 2);
    const re = /("(?:\\.|[^"\\])*")(\s*:)?|\b(true|false|null)\b|-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?/g;
    let out = '';
    let last = 0;
    let m;
    while ((m = re.exec(raw)) !== null) {
      out += escapeHtml(raw.slice(last, m.index));
      if (m[1] !== undefined) {
        if (m[2] !== undefined) {
          out += '<span class="json-key">' + escapeHtml(m[1]) + '</span>' + escapeHtml(m[2]);
        } else {
          out += '<span class="json-str">' + escapeHtml(m[1]) + '</span>';
        }
      } else if (m[3] !== undefined) {
        const cls = m[3] === 'null' ? 'json-null' : 'json-bool';
        out += '<span class="' + cls + '">' + escapeHtml(m[3]) + '</span>';
      } else {
        out += '<span class="json-num">' + escapeHtml(m[0]) + '</span>';
      }
      last = m.index + m[0].length;
    }
    out += escapeHtml(raw.slice(last));
    return out;
  }

  let toastTimer = null;
  function showToast(msg) {
    const el = document.getElementById('toast');
    if (!el) return;
    el.textContent = msg;
    el.hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => { el.hidden = true; }, 2200);
  }

  function copyText(text, okMsg) {
    const str = String(text || '');
    const done = () => showToast(okMsg || '已复制到剪贴板');
    if (navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
      navigator.clipboard.writeText(str).then(done).catch(() => fallbackCopy(str, done));
    } else {
      fallbackCopy(str, done);
    }
  }

  function fallbackCopy(str, done) {
    try {
      const ta = document.createElement('textarea');
      ta.value = str;
      ta.setAttribute('readonly', '');
      ta.style.position = 'fixed';
      ta.style.left = '-9999px';
      document.body.appendChild(ta);
      ta.select();
      document.execCommand('copy');
      document.body.removeChild(ta);
      done();
    } catch (_) {
      showToast('复制失败，请手动选中复制');
    }
  }

  function safeStorageGet(key) {
    try { return window.localStorage.getItem(key); } catch (_) { return null; }
  }

  function safeStorageSet(key, val) {
    try { window.localStorage.setItem(key, val); } catch (_) {}
  }

  // ---------------------------------------------------------------------------
  // 主题切换 & 灯箱
  // ---------------------------------------------------------------------------
  function initTheme() {
    const btn = document.getElementById('theme-toggle');
    const saved = safeStorageGet('tinylab-guide-theme');
    const prefersLight = window.matchMedia && window.matchMedia('(prefers-color-scheme: light)').matches;
    let theme = saved === 'light' || saved === 'dark' ? saved : (prefersLight ? 'light' : 'dark');

    function apply(next) {
      theme = next;
      document.documentElement.setAttribute('data-theme', theme);
      if (btn) btn.textContent = theme === 'dark' ? '浅色' : '深色';
      safeStorageSet('tinylab-guide-theme', theme);
    }
    apply(theme);
    if (btn) {
      btn.addEventListener('click', () => apply(theme === 'dark' ? 'light' : 'dark'));
    }
  }

  function initLightbox() {
    const box = document.getElementById('lightbox');
    const img = document.getElementById('lightbox-img');
    const title = document.getElementById('lightbox-title');
    const caption = document.getElementById('lightbox-caption');
    const openRaw = document.getElementById('lightbox-open-raw');
    const stage = document.getElementById('lightbox-stage');
    const checkerBtn = document.getElementById('lightbox-checker-toggle');
    if (!box || !img) return;

    let bgMode = 0; // 0 checker, 1 solid-dark, 2 solid-white
    if (checkerBtn && stage) {
      checkerBtn.addEventListener('click', () => {
        bgMode = (bgMode + 1) % 3;
        stage.classList.toggle('checker-bg', bgMode === 0);
        stage.classList.toggle('solid-dark', bgMode === 1);
        stage.classList.toggle('solid-white', bgMode === 2);
      });
    }

    function open(opts) {
      const src = safeRelUrl(opts.src);
      if (!src) return;
      img.src = src;
      img.alt = opts.title || '预览图';
      if (title) title.textContent = opts.title || '图片预览';
      if (caption) caption.textContent = opts.caption || '';
      if (openRaw) openRaw.href = src;
      box.hidden = false;
      document.body.style.overflow = 'hidden';
    }

    function close() {
      box.hidden = true;
      img.removeAttribute('src');
      document.body.style.overflow = '';
    }

    box.addEventListener('click', (e) => {
      if (e.target && e.target.getAttribute('data-close-lightbox') === '1') close();
    });
    document.addEventListener('keydown', (e) => {
      if (e.key === 'Escape' && !box.hidden) close();
    });

    // 全局代理所有带 data-lightbox-src 的元素
    document.addEventListener('click', (e) => {
      const target = e.target.closest ? e.target.closest('[data-lightbox-src]') : null;
      if (!target) return;
      if (e.target.closest('input[type="range"]')) return;
      if (target.tagName === 'A') e.preventDefault();
      open({
        src: target.getAttribute('data-lightbox-src'),
        title: target.getAttribute('data-lightbox-title') || '图片预览',
        caption: target.getAttribute('data-lightbox-caption') || '',
      });
    });
  }

  // ---------------------------------------------------------------------------
  // 顶部导航高亮
  // ---------------------------------------------------------------------------
  function initScrollSpy() {
    const links = Array.from(document.querySelectorAll('.section-nav a'));
    const sections = links.map((a) => document.querySelector(a.getAttribute('href'))).filter(Boolean);
    if (!('IntersectionObserver' in window) || !sections.length) return;
    const obs = new IntersectionObserver((entries) => {
      entries.forEach((en) => {
        if (en.isIntersecting) {
          links.forEach((a) => a.classList.toggle('active', a.getAttribute('href') === '#' + en.target.id));
        }
      });
    }, { rootMargin: '-25% 0px -65% 0px', threshold: 0 });
    sections.forEach((s) => obs.observe(s));
  }

  // ---------------------------------------------------------------------------
  // Hero KPI
  // ---------------------------------------------------------------------------
  function renderHero() {
    const kpis = document.getElementById('hero-kpis');
    if (!kpis) return;
    const items = [
      { val: DATA.finalBundle.sheets.length + ' 图集', label: DATA.finalBundle.animationCount + ' 条动画 · 13 招式', accent: true },
      { val: DATA.finalBundle.totalEmbedMiB.toFixed(2) + ' MiB', label: '无损精确 WebP（预算 ≤4.5 MiB）', accent: false },
      { val: DATA.meta.totalSteps + ' 步', label: DATA.meta.totalAttempts + ' 次尝试 · ' + DATA.meta.totalRejected + ' 次退回重绘', accent: false },
      { val: '0 缺陷', label: 'badRgb / clipped / resMag 全清零', accent: true },
    ];
    kpis.innerHTML = items.map((it) => (
      '<div class="kpi-card">' +
        '<div class="kpi-val' + (it.accent ? ' accent' : '') + '">' + escapeHtml(it.val) + '</div>' +
        '<div class="kpi-label">' + escapeHtml(it.label) + '</div>' +
      '</div>'
    )).join('');

    const anchorEl = document.getElementById('hero-anchor-note');
    if (anchorEl && DATA.styleAnchor) {
      anchorEl.textContent = '基准站高 ' + DATA.styleAnchor.standingAvgHeight + 'px · 底边留白 ' + DATA.styleAnchor.standingAvgBottomPad + 'px · 蕾丝阳伞';
    }
  }

  // ---------------------------------------------------------------------------
  // 第 1 段：原始素材剖析
  // ---------------------------------------------------------------------------
  function renderSection1() {
    const host = document.getElementById('sec-1-body');
    if (!host) return;
    const orig = DATA.original;
    const m = orig.metrics;
    const rowEntries = Object.entries(m.rowStats || {});

    const metricsRowsHtml = rowEntries.map(([name, s]) => (
      '<tr>' +
        '<td><code>' + escapeHtml(name) + '</code></td>' +
        '<td class="num-cell">' + escapeHtml(s.frames) + '</td>' +
        '<td class="num-cell">' + escapeHtml(s.avgWidth) + ' × ' + escapeHtml(s.avgHeight) + '</td>' +
        '<td class="num-cell">' + escapeHtml(s.minHeight) + '–' + escapeHtml(s.maxHeight) + '</td>' +
        '<td class="num-cell">' + escapeHtml(s.avgBottomPad) + ' px</td>' +
      '</tr>'
    )).join('');

    const refTilesHtml = (orig.refFrames || []).map((rf) => (
      '<div class="ref-frame-tile" data-lightbox-src="' + escapeHtml(rf.path) + '" data-lightbox-title="' + escapeHtml(rf.label) + '" data-lightbox-caption="从原版 1536×1872（8×9）图集提取的风格锚点帧">' +
        '<div class="tile-stage checker-bg"><img decoding="async" src="' + escapeHtml(safeRelUrl(rf.path)) + '" alt="' + escapeHtml(rf.label) + '" /></div>' +
        '<div class="tile-cap">' + escapeHtml(rf.label) + '</div>' +
      '</div>'
    )).join('');

    host.innerHTML =
      '<div class="grid-2">' +
        '<div class="card">' +
          '<div class="card-head"><h3>原始 Tier 1 最小清单（仅 6 行）</h3><span class="pill pill-slate">v1 Baseline</span></div>' +
          '<div class="code-box">' +
            '<div class="code-box-bar"><span>assets/00-original/pet.json</span><button type="button" class="btn btn-sm btn-ghost" id="btn-copy-orig-json">复制</button></div>' +
            '<pre>' + highlightJson(orig.petJsonText) + '</pre>' +
          '</div>' +
          '<div class="mt-16">' +
            '<h3 style="margin:0 0 8px;font-size:0.98rem;">为什么单张 8×9 图集无法支撑 2D 全形态？</h3>' +
            '<ul class="limit-list">' +
              '<li><strong>缺横版动作维度</strong>：没有下蹲（<code>crouch</code>）、蹲走、8 向瞄准射击与蹲射帧，无法运行 Platformer 与 Run &amp; Gun。</li>' +
              '<li><strong>缺俯视与 STG 视角</strong>：原表仅有正面与侧面，没有纯背影向上行走（<code>walk-up</code>）、斜向走跑、也没有横/竖版 STG 撑伞浮空姿态。</li>' +
              '<li><strong>单格太窄（192×208）</strong>：格斗挥舞蕾丝阳伞、长腿重脚、突进与玫瑰风暴需要横向余量，否则缩放后角色本体被压矮 ~25%。</li>' +
              '<li><strong>无社交表情与判定元数据</strong>：缺少 <code>social</code> 情绪表达以及 <code>locomotion</code>/<code>combat</code>/<code>skills</code> 声明，引擎只能硬编码猜动作。</li>' +
            '</ul>' +
          '</div>' +
        '</div>' +
        '<div class="card">' +
          '<div class="card-head"><h3>原图集结构（' + m.sheetSize[0] + '×' + m.sheetSize[1] + ' · ' + m.cols + '×' + m.rows + '）</h3><span class="pill pill-rose">' + fmtBytes(orig.spritesheetBytes) + '</span></div>' +
          '<div class="img-frame checker-bg" style="max-height:260px;overflow:auto;" data-lightbox-src="' + escapeHtml(orig.spritesheetPath) + '" data-lightbox-title="原版 spritesheet.webp（1536×1872 · 8×9）" data-lightbox-caption="保留在 base 图集中零改动，包含 Codex 经典 9 态动画">' +
            '<img decoding="async" src="' + escapeHtml(safeRelUrl(orig.spritesheetPath)) + '" alt="原版 Neko Ojousama spritesheet.webp" />' +
            '<span class="zoom-hint">点击放大检视</span>' +
          '</div>' +
          '<p class="muted mt-16" style="margin-bottom:8px;">原版站立平均身高 <strong>' + escapeHtml(m.standingAvgHeight) + ' px</strong>，平均脚底留白 <strong>' + escapeHtml(m.standingAvgBottomPad) + ' px</strong>（作为 Phase 1–2 统一缩放与脚底锚点基准）：</p>' +
          '<div class="table-wrap">' +
            '<table class="data-table">' +
              '<thead><tr><th>动作行</th><th style="text-align:right;">帧数</th><th style="text-align:right;">平均宽高</th><th style="text-align:right;">身高区间</th><th style="text-align:right;">脚底留白</th></tr></thead>' +
              '<tbody>' + metricsRowsHtml + '</tbody>' +
            '</table>' +
          '</div>' +
        '</div>' +
      '</div>' +
      '<div class="card mt-20">' +
        '<div class="card-head"><h3>提取的风格锚点参考帧（喂给 image-generator 锁人设）</h3><span class="pill pill-slate">scripts/build_sheet.py extract-ref</span></div>' +
        '<div class="ref-frames-grid">' + refTilesHtml + '</div>' +
        '<div class="mt-16">' +
          '<div class="img-frame" style="background:#fff;max-width:760px;" data-lightbox-src="' + escapeHtml(orig.refCompositePath) + '" data-lightbox-title="白底合成锚点图 ref-composite-white.png" data-lightbox-caption="包含 idle-0、running-right-0、running-right-2、jumping-2 四姿态，作为全阶段统一引用参考图">' +
            '<img decoding="async" src="' + escapeHtml(safeRelUrl(orig.refCompositePath)) + '" alt="白底合成参考图" />' +
            '<span class="zoom-hint">点击放大</span>' +
          '</div>' +
        '</div>' +
      '</div>';

    const copyBtn = document.getElementById('btn-copy-orig-json');
    if (copyBtn) copyBtn.addEventListener('click', () => copyText(orig.petJsonText, '已复制原始 pet.json'));
  }

  // ---------------------------------------------------------------------------
  // 第 2 段：协议扩展与 4 图集设计蓝图
  // ---------------------------------------------------------------------------
  function renderSection2() {
    const host = document.getElementById('sec-2-body');
    if (!host) return;
    const pet = DATA.finalPet;
    const loco = pet.locomotion || {};
    const sheetRoleDesc = {
      base: '原版 Tier 1 经典 9 态零改动保留（idle / running-right / running-left / waving / jumping / failed / waiting / running / review）',
      locomotion: '2D 全形态补齐：下蹲、蹲走、仰/斜下瞄准、ARPG 四向走与攻击、横/竖版 STG 撑阳伞浮空与倾侧',
      social: '社交与情绪扩展：talk / happy / angry / shy / sleep，供桌面宠自治对话与情绪气泡驱动',
      combat: '256×256 宽格全朝右：完整格斗 29 轨 + 3 条持长阳伞需宽格的瞄准轨（aim-right / crouch-shoot / aim-diag-up）',
    };

    const sheetCardsHtml = DATA.finalBundle.sheets.map((s) => (
      '<div class="card sheet-card">' +
        '<div class="card-head"><h3><code>' + escapeHtml(s.id) + '</code></h3><span class="pill pill-rose">' + fmtBytes(s.webpBytes) + '</span></div>' +
        '<p class="muted" style="margin:0;">' + escapeHtml(sheetRoleDesc[s.id] || '') + '</p>' +
        '<dl class="sheet-kv">' +
          '<dt>文件</dt><dd>' + escapeHtml(s.bundlePath) + '</dd>' +
          '<dt>单格</dt><dd>' + s.frame[0] + '×' + s.frame[1] + '</dd>' +
          '<dt>网格</dt><dd>' + escapeHtml(s.grid) + '（' + s.frames + ' 帧）</dd>' +
          '<dt>分辨率</dt><dd>' + s.size[0] + '×' + s.size[1] + '</dd>' +
          '<dt>默认 FPS</dt><dd>' + s.fps + '</dd>' +
        '</dl>' +
        '<button type="button" class="btn btn-sm btn-ghost" data-jump-sheet="' + escapeHtml(s.id) + '">在预览器中打开 →</button>' +
      '</div>'
    )).join('');

    const modeMeta = [
      ['platformer', 'Scroller · Platformer', '有重力 · X + 跳 + 下蹲', '左右跑跳、地面下蹲（矮化碰撞盒）与蹲走'],
      ['run-and-gun', 'Scroller · Run & Gun', '有重力 · X + 跳 + 8 向瞄准', '魂斗罗式水平/仰角/斜角/蹲射玫瑰魔法弹'],
      ['beat-em-up', 'Scroller · Beat ’Em Up', '2.5D · X + Z 纵深 + Y 跳', '纯上下移动锁定当前左右朝向，带高度阴影'],
      ['side-stg', 'Scroller · Side STG', '无重力 · X + Y 全向', '恒朝右，后退不转身；上下倾侧撑阳伞连射'],
      ['arpg-8dir', 'Topdown · ARPG', '无重力 · 8 方向自由移动', '对称左向自动镜像，停步保持末朝向'],
      ['vert-stg', 'Topdown · Vert STG', '无重力 · X + Y 全向', '恒纯背影朝上，左右倾侧向上发射弹幕'],
      ['survivor', 'Topdown · Survivor', '无重力 · 8 向 + 鼠标瞄准', '光标方位覆盖左右镜像并向光标发射攻击'],
      ['iso-tactic', 'Isometric · Tactic', '10×10 菱形棋盘 · A* 寻路', '按步进向量切 8 向，停步保持末朝向'],
    ];

    const policyRowsHtml = modeMeta.map(([key, label, axis, desc]) => {
      const pol = (loco.facingPolicies && loco.facingPolicies[key]) || 'auto-lr';
      const mirrorNote = (pol === 'lock-right' || pol === 'lock-up')
        ? '<span class="pill pill-amber">禁止镜像翻转</span>'
        : '<span class="pill pill-emerald">右→左自动镜像</span>';
      return '<tr>' +
        '<td><strong>' + escapeHtml(label) + '</strong><br /><code>' + escapeHtml(key) + '</code></td>' +
        '<td>' + escapeHtml(axis) + '</td>' +
        '<td><code>' + escapeHtml(pol) + '</code></td>' +
        '<td>' + mirrorNote + '</td>' +
        '<td class="muted">' + escapeHtml(desc) + '</td>' +
      '</tr>';
    }).join('');

    const leftNative = (loco.symmetricMirror && loco.symmetricMirror.leftNativeAnimations) || [];

    host.innerHTML =
      '<div class="grid-4">' + sheetCardsHtml + '</div>' +
      '<div class="grid-2 mt-20">' +
        '<div class="card">' +
          '<div class="card-head"><h3><code>locomotion</code> 顶层节契约（v3 新增）</h3><span class="pill pill-slate">白名单只读透传</span></div>' +
          '<div class="code-box">' +
            '<div class="code-box-bar"><span>assets/final/pet.json → locomotion</span><button type="button" class="btn btn-sm btn-ghost" id="btn-copy-loco">复制</button></div>' +
            '<pre>' + highlightJson(loco) + '</pre>' +
          '</div>' +
          '<p class="muted mt-16" style="margin-bottom:0;">水平镜像防二次翻转规则：当 <code>horizontalMirrorRightToLeft: true</code> 时，引擎仅对非原生左向动作执行水平镜像；<code>leftNativeAnimations</code>（当前：' + leftNative.map((n) => '<code>' + escapeHtml(n) + '</code>').join(' ') + '）与任何 <code>-left</code>/<code>_left</code> 结尾动作严禁再次翻转。</p>' +
        '</div>' +
        '<div class="card">' +
          '<div class="card-head"><h3>四视角与蕾丝阳伞基准参考表</h3><span class="pill pill-emerald">Step 01 首轮通过</span></div>' +
          '<div class="img-frame" style="background:#fff;" data-lightbox-src="' + escapeHtml(DATA.original.turnaroundPath) + '" data-lightbox-title="四视角与蕾丝阳伞道具基准参考表" data-lightbox-caption="正面 · 严格 90° 右侧面(+X) · 纯背面 · 3/4 持蕾丝阳伞与绯红玫瑰图标；锁定全阶段一致性">' +
            '<img decoding="async" src="' + escapeHtml(safeRelUrl(DATA.original.turnaroundPath)) + '" alt="Neko Ojousama 四视角与道具基准表" />' +
            '<span class="zoom-hint">点击放大检视</span>' +
          '</div>' +
          '<p class="muted mt-16" style="margin-bottom:0;">本表在 Phase 1 人工视觉检查点拍板定稿：所有侧向动作严格遵守 #2 号 <strong>90° 纯侧面单眼轮廓</strong>（暴露双眼会被 QA 直接退回重绘），所有背向动作严格遵守 #3 号纯背面无五官且保留猫尾。</p>' +
        '</div>' +
      '</div>' +
      '<div class="card mt-20">' +
        '<div class="card-head"><h3>7+1 全形态朝向锁定与镜像矩阵</h3><span class="pill pill-rose">8 种 Demo 形态全覆盖</span></div>' +
        '<div class="table-wrap">' +
          '<table class="data-table">' +
            '<thead><tr><th>形态（type1 · type2）</th><th>重力与移动轴</th><th>朝向策略</th><th>镜像规则</th><th>行为说明</th></tr></thead>' +
            '<tbody>' + policyRowsHtml + '</tbody>' +
          '</table>' +
        '</div>' +
      '</div>';

    const copyLoco = document.getElementById('btn-copy-loco');
    if (copyLoco) copyLoco.addEventListener('click', () => copyText(JSON.stringify(loco, null, 2), '已复制 locomotion 节'));

    host.querySelectorAll('[data-jump-sheet]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const sid = btn.getAttribute('data-jump-sheet');
        if (window.__guidePreviewSelectSheet) window.__guidePreviewSelectSheet(sid);
        const sec6 = document.getElementById('sec-6');
        if (sec6) sec6.scrollIntoView({ behavior: 'smooth' });
      });
    });
  }

  // ---------------------------------------------------------------------------
  // 第 3 段：逐轮生图与编辑全实录
  // ---------------------------------------------------------------------------
  function inferStepSheet(step) {
    if (step.stepId === 'step-01-turnaround-ref') return 'ref';
    const cs = (step.spec && step.spec.cellSize) || '';
    const title = step.title || '';
    if (cs.includes('combat') || title.includes('combat 轨')) return 'combat';
    if (cs.includes('social') || title.includes('social 轨')) return 'social';
    if (cs.includes('locomotion') || title.includes('locomotion 轨') || step.phase === 1) return 'locomotion';
    return 'locomotion';
  }

  function stepHasRetry(step) {
    return (step.attempts || []).some((a) => a.status === 'rejected');
  }

  function sourceLabel(src) {
    if (!src) return 'Phase 1 CLI';
    if (src === 'gemini-desktop') return 'Gemini Desktop';
    if (src === 'cli+gemini-desktop') return 'CLI + Gemini Desktop';
    return src;
  }

  function renderSection3() {
    const host = document.getElementById('sec-3-body');
    if (!host) return;
    const steps = DATA.steps || [];
    const retryStepCount = steps.filter(stepHasRetry).length;

    // 默认展开 Phase 1 的 5 步 + 前 2 个含退回的 Phase 2 步，保持首屏轻盈且直击重点
    const openSet = new Set();
    let p2RetryOpened = 0;
    steps.forEach((s) => {
      if (s.phase === 1) openSet.add(s.stepId);
      else if (stepHasRetry(s) && p2RetryOpened < 2) {
        openSet.add(s.stepId);
        p2RetryOpened++;
      }
    });

    const state = {
      phase: 'all',
      sheet: 'all',
      retryOnly: false,
      query: '',
      attemptIdx: {},   // stepId -> 选中的 attempt 数组下标
      compareMode: {},  // stepId -> 'slider' | 'compare' | 'row'
    };

    // 默认每个 step 选中最后一个 accepted attempt（若无则 0）
    steps.forEach((s) => {
      const atts = s.attempts || [];
      let def = 0;
      for (let i = 0; i < atts.length; i++) {
        if (atts[i].status === 'accepted') def = i;
      }
      state.attemptIdx[s.stepId] = def;
      state.compareMode[s.stepId] = (atts[def] && atts[def].keyedImage) ? 'slider' : 'compare';
    });

    const srcStats = DATA.meta.generationSources || {};

    host.innerHTML =
      '<div class="kpi-grid mb-12">' +
        '<div class="kpi-card"><div class="kpi-val accent">' + steps.length + ' 步</div><div class="kpi-label">Phase 1: ' + DATA.meta.phase1Steps + ' · Phase 2: ' + DATA.meta.phase2Steps + '</div></div>' +
        '<div class="kpi-card"><div class="kpi-val">' + DATA.meta.totalAttempts + ' 次</div><div class="kpi-label">全部真实生成与编辑尝试</div></div>' +
        '<div class="kpi-card"><div class="kpi-val" style="color:var(--amber);">' + DATA.meta.totalRejected + ' 次</div><div class="kpi-label">涉及 ' + retryStepCount + ' 个步骤的真实退回重绘</div></div>' +
        '<div class="kpi-card"><div class="kpi-val">' + (srcStats.totalUniqueTracks || 53) + ' 轨</div><div class="kpi-label">P1复用3 + CLI2 + 桌面端48</div></div>' +
      '</div>' +
      '<div class="filter-bar">' +
        '<div class="filter-group" id="f-phase">' +
          '<button type="button" class="btn btn-sm is-active" data-phase="all">全部阶段</button>' +
          '<button type="button" class="btn btn-sm" data-phase="1">Phase 1</button>' +
          '<button type="button" class="btn btn-sm" data-phase="2">Phase 2</button>' +
        '</div>' +
        '<div class="filter-group" id="f-sheet">' +
          '<button type="button" class="btn btn-sm is-active" data-sheet="all">全部图集</button>' +
          '<button type="button" class="btn btn-sm" data-sheet="ref">基准表</button>' +
          '<button type="button" class="btn btn-sm" data-sheet="locomotion">locomotion</button>' +
          '<button type="button" class="btn btn-sm" data-sheet="social">social</button>' +
          '<button type="button" class="btn btn-sm" data-sheet="combat">combat</button>' +
        '</div>' +
        '<label class="toggle-chip"><input type="checkbox" id="f-retry-only" /> 仅看含退回重试 (' + retryStepCount + ')</label>' +
        '<input type="search" class="search-input" id="f-search" placeholder="搜索动作名 / 缺陷原因 / Prompt 关键词…" />' +
        '<div class="filter-group">' +
          '<button type="button" class="btn btn-sm btn-ghost" id="btn-expand-visible">展开当前</button>' +
          '<button type="button" class="btn btn-sm btn-ghost" id="btn-collapse-all">全部折叠</button>' +
        '</div>' +
      '</div>' +
      '<div class="muted mb-12" id="timeline-count"></div>' +
      '<div class="timeline-list" id="timeline-list"></div>';

    const listEl = document.getElementById('timeline-list');
    const countEl = document.getElementById('timeline-count');

    function getFiltered() {
      const q = state.query.trim().toLowerCase();
      return steps.filter((s) => {
        if (state.phase !== 'all' && String(s.phase) !== state.phase) return false;
        if (state.sheet !== 'all' && inferStepSheet(s) !== state.sheet) return false;
        if (state.retryOnly && !stepHasRetry(s)) return false;
        if (q) {
          const hay = [
            s.stepId,
            s.title,
            s.purpose,
            s.prompt,
            (s.attempts || []).map((a) => a.qaNotes || '').join(' '),
          ].join(' ').toLowerCase();
          if (!hay.includes(q)) return false;
        }
        return true;
      });
    }

    function renderAttemptMedia(step, att) {
      if (att.status === 'rejected') {
        const rawUrl = safeRelUrl(att.rawImage);
        return (
          '<div class="attempt-qa-note rejected"><strong>退回重绘原因：</strong>' + escapeHtml(att.qaNotes || '未达标') + '</div>' +
          (rawUrl
            ? '<div class="img-frame checker-bg" style="max-width:720px;" data-lightbox-src="' + escapeHtml(rawUrl) + '" data-lightbox-title="' + escapeHtml(step.title + ' · 退回原稿') + '" data-lightbox-caption="' + escapeHtml(att.qaNotes || '') + '">' +
                '<img loading="lazy" decoding="async" src="' + escapeHtml(rawUrl) + '" alt="退回原稿" />' +
                '<span class="zoom-hint">被退回原稿 · 点击放大</span>' +
              '</div>'
            : '') +
          (att.prompt && att.prompt !== step.prompt
            ? '<details class="mt-16"><summary style="cursor:pointer;font-size:0.84rem;color:var(--text-dim);">查看 / 复制本次退回尝试的 Prompt</summary>' +
                '<div class="code-box mt-16">' +
                  '<div class="code-box-bar"><span>rejected attempt prompt</span><button type="button" class="btn btn-sm btn-ghost" data-copy-att-prompt="1">复制</button></div>' +
                  '<pre class="wrap-pre" style="max-height:260px;">' + escapeHtml(att.prompt) + '</pre>' +
                '</div>' +
              '</details>'
            : '')
        );
      }

      // 已采纳条目：支持滑块对比 / 预生成三联对比 / 对齐行条
      const hasKeyed = Boolean(att.keyedImage);
      const hasCompare = Boolean(att.compareImage);
      const hasRow = Boolean(att.processedImage);
      let mode = state.compareMode[step.stepId] || (hasKeyed ? 'slider' : (hasCompare ? 'compare' : 'row'));
      if (mode === 'slider' && !hasKeyed) mode = hasCompare ? 'compare' : 'row';
      if (mode === 'compare' && !hasCompare) mode = hasRow ? 'row' : 'slider';

      const toolbarBtns = [];
      if (hasKeyed) toolbarBtns.push('<button type="button" class="btn btn-sm' + (mode === 'slider' ? ' is-active' : '') + '" data-cmp-mode="slider" data-step-id="' + escapeHtml(step.stepId) + '">原稿 ↔ 抠图滑块</button>');
      if (hasCompare) toolbarBtns.push('<button type="button" class="btn btn-sm' + (mode === 'compare' ? ' is-active' : '') + '" data-cmp-mode="compare" data-step-id="' + escapeHtml(step.stepId) + '">预生成对比图</button>');
      if (hasRow && att.processedImage !== att.rawImage) toolbarBtns.push('<button type="button" class="btn btn-sm' + (mode === 'row' ? ' is-active' : '') + '" data-cmp-mode="row" data-step-id="' + escapeHtml(step.stepId) + '">最终对齐行条</button>');

      let mediaHtml = '';
      if (mode === 'slider' && hasKeyed) {
        const rawUrl = safeRelUrl(att.rawImage);
        const keyedUrl = safeRelUrl(att.keyedImage);
        mediaHtml =
          '<div class="compare-slider-box checker-bg" data-slider-box="1">' +
            '<img loading="lazy" decoding="async" src="' + escapeHtml(keyedUrl) + '" alt="抠图后（透明棋盘格）" />' +
            '<div class="compare-before-wrap" data-slider-clip="1"><img loading="lazy" decoding="async" src="' + escapeHtml(rawUrl) + '" alt="生图原稿" /></div>' +
            '<div class="compare-divider" data-slider-div="1"></div>' +
            '<div class="compare-handle" data-slider-handle="1">↔</div>' +
            '<span class="compare-label left">生图原稿</span>' +
            '<span class="compare-label right">抠图透明底</span>' +
            '<input type="range" class="compare-range" min="0" max="100" value="50" aria-label="拖动对比原稿与抠图成品" data-slider-input="1" />' +
          '</div>' +
          '<div class="muted" style="margin-top:6px;">拖动红色分割线左右对比，验证裙摆、猫耳与蕾丝边缘无紫边无残影 · ' +
            '<a href="#sec-3" class="inline-action-link" data-lightbox-src="' + escapeHtml(keyedUrl) + '" data-lightbox-title="' + escapeHtml(step.title + ' · 抠图结果') + '">放大查看抠图</a> · ' +
            '<a href="#sec-3" class="inline-action-link" data-lightbox-src="' + escapeHtml(rawUrl) + '" data-lightbox-title="' + escapeHtml(step.title + ' · 原始生图') + '">放大查看原稿</a>' +
          '</div>';
      } else if (mode === 'compare' && hasCompare) {
        const cmpUrl = safeRelUrl(att.compareImage);
        mediaHtml =
          '<div class="img-frame checker-bg" style="max-width:860px;" data-lightbox-src="' + escapeHtml(cmpUrl) + '" data-lightbox-title="' + escapeHtml(step.title + ' · 对比图') + '" data-lightbox-caption="' + escapeHtml(att.qaNotes || '') + '">' +
            '<img loading="lazy" decoding="async" src="' + escapeHtml(cmpUrl) + '" alt="预生成对比图" />' +
            '<span class="zoom-hint">点击放大检视</span>' +
          '</div>';
      } else {
        const target = att.processedImage || att.rawImage;
        const url = safeRelUrl(target);
        mediaHtml =
          '<div class="img-frame checker-bg" style="max-width:860px;" data-lightbox-src="' + escapeHtml(url) + '" data-lightbox-title="' + escapeHtml(step.title) + '" data-lightbox-caption="' + escapeHtml(att.qaNotes || '') + '">' +
            '<img loading="lazy" decoding="async" src="' + escapeHtml(url) + '" alt="' + escapeHtml(step.title) + '" />' +
            '<span class="zoom-hint">点击放大检视</span>' +
          '</div>';
      }

      // QA 指标
      let qaBadges = '';
      const qm = att.qaMetrics;
      if (qm && Array.isArray(qm.cells) && qm.cells.length) {
        const heights = qm.cells.map((c) => c.height).filter((v) => typeof v === 'number');
        const minH = heights.length ? Math.min.apply(null, heights) : 0;
        const maxH = heights.length ? Math.max.apply(null, heights) : 0;
        const badRgb = qm.cells.reduce((acc, c) => acc + (c.badTransparentRgb || 0), 0);
        const clipped = qm.cells.reduce((acc, c) => acc + (c.clippedBorder ? 1 : 0), 0);
        const resMag = qm.cells.reduce((acc, c) => acc + (c.residualMagentaPixels || 0), 0);
        qaBadges =
          '<div class="qa-metrics-row">' +
            '<span class="pill pill-slate">帧数: ' + qm.frames + '</span>' +
            '<span class="pill pill-slate">身高区间: ' + minH + '–' + maxH + ' px</span>' +
            '<span class="pill ' + (badRgb === 0 ? 'pill-emerald' : 'pill-danger') + '">badTransparentRgb: ' + badRgb + '</span>' +
            '<span class="pill ' + (clipped === 0 ? 'pill-emerald' : 'pill-danger') + '">clippedBorder: ' + clipped + '</span>' +
            '<span class="pill ' + (resMag === 0 ? 'pill-emerald' : 'pill-danger') + '">residualMagenta: ' + resMag + '</span>' +
          '</div>';
      }

      return (
        '<div class="attempt-qa-note accepted"><strong>已采纳 QA 结论：</strong>' + escapeHtml(att.qaNotes || '通过') + '</div>' +
        (toolbarBtns.length ? '<div class="compare-toolbar"><div class="filter-group">' + toolbarBtns.join('') + '</div></div>' : '') +
        mediaHtml +
        qaBadges
      );
    }

    function renderCardBody(step) {
      const spec = step.spec || {};
      const atts = step.attempts || [];
      const curIdx = Math.min(state.attemptIdx[step.stepId] || 0, Math.max(0, atts.length - 1));
      const curAtt = atts[curIdx];

      const specPills = [
        '<span class="pill pill-slate">工具: ' + escapeHtml(step.tool || 'image-generator') + '</span>',
        step.aspectRatio ? '<span class="pill pill-slate">比例: ' + escapeHtml(step.aspectRatio) + '</span>' : '',
        '<span class="pill pill-slate">来源: ' + escapeHtml(sourceLabel(step.source)) + '</span>',
      ];
      Object.entries(spec).forEach(([k, v]) => {
        const valStr = Array.isArray(v) ? v.join(',') : String(v);
        specPills.push('<span class="pill">' + escapeHtml(k) + ': ' + escapeHtml(valStr) + '</span>');
      });

      const refsHtml = (step.references || []).map((r) => (
        '<div class="step-ref-thumb checker-bg" title="点击放大参考图" data-lightbox-src="' + escapeHtml(r) + '" data-lightbox-title="' + escapeHtml(step.stepId + ' 参考图') + '" data-lightbox-caption="' + escapeHtml(r) + '">' +
          '<img loading="lazy" decoding="async" src="' + escapeHtml(safeRelUrl(r)) + '" alt="参考图" />' +
        '</div>'
      )).join('');

      const attTabsHtml = atts.map((a, i) => {
        const isAcc = a.status === 'accepted';
        const srcTag = a.source ? ' · ' + escapeHtml(a.source) : '';
        return '<button type="button" class="attempt-tab ' + (isAcc ? 'is-accepted' : 'is-rejected') + (i === curIdx ? ' is-active' : '') + '" data-att-step="' + escapeHtml(step.stepId) + '" data-att-idx="' + i + '">' +
          (isAcc ? '✓' : '✕') + ' 第 ' + (i + 1) + ' 轮' + srcTag +
        '</button>';
      }).join('');

      return (
        '<div class="step-meta-row">' + specPills.filter(Boolean).join('') + '</div>' +
        '<p class="step-purpose">' + escapeHtml(step.purpose || '') + '</p>' +
        (refsHtml ? '<div class="step-refs"><span class="muted">引用参考图：</span>' + refsHtml + '</div>' : '') +
        '<div class="code-box">' +
          '<div class="code-box-bar"><span>完整 Prompt（未截断，' + (step.prompt || '').length + ' 字符）</span><button type="button" class="btn btn-sm btn-ghost" data-copy-prompt="' + escapeHtml(step.stepId) + '">复制 Prompt</button></div>' +
          '<pre class="wrap-pre" style="max-height:220px;">' + escapeHtml(step.prompt || '') + '</pre>' +
        '</div>' +
        (atts.length > 1 ? '<div class="attempt-tabs">' + attTabsHtml + '</div>' : '') +
        (curAtt ? '<div class="mt-16">' + renderAttemptMedia(step, curAtt) + '</div>' : '')
      );
    }

    function renderList() {
      const filtered = getFiltered();
      countEl.textContent = '当前筛选显示 ' + filtered.length + ' / ' + steps.length + ' 个步骤（点击卡片标题展开或折叠，图片按需懒加载）';

      if (!filtered.length) {
        listEl.innerHTML = '<div class="card muted" style="text-align:center;padding:30px;">没有匹配当前筛选条件的步骤。</div>';
        return;
      }

      listEl.innerHTML = filtered.map((s) => {
        const idx = steps.indexOf(s) + 1;
        const isOpen = openSet.has(s.stepId);
        const retryCnt = (s.attempts || []).filter((a) => a.status === 'rejected').length;
        const sheetKey = inferStepSheet(s);
        const sheetLabel = sheetKey === 'ref' ? '基准表' : sheetKey;
        const isRemake = s.stepId === 'step-17-stg-vert-idle';

        return (
          '<article class="step-card' + (retryCnt ? ' has-retry' : '') + (isOpen ? ' is-open' : '') + '" data-step-card="' + escapeHtml(s.stepId) + '">' +
            '<button type="button" class="step-header" data-toggle-step="' + escapeHtml(s.stepId) + '" aria-expanded="' + (isOpen ? 'true' : 'false') + '">' +
              '<div class="step-header-left">' +
                '<span class="step-idx">#' + String(idx).padStart(2, '0') + '</span>' +
                '<span class="step-title">' + escapeHtml(s.title) + '</span>' +
              '</div>' +
              '<div class="step-badges">' +
                '<span class="pill pill-slate">P' + escapeHtml(s.phase) + '</span>' +
                '<span class="pill">' + escapeHtml(sheetLabel) + '</span>' +
                (isRemake ? '<span class="pill pill-rose">重制定稿</span>' : '') +
                (retryCnt ? '<span class="pill pill-amber">退回 ' + retryCnt + ' 次</span>' : '<span class="pill pill-emerald">一次通过</span>') +
                '<span class="step-caret" aria-hidden="true">▸</span>' +
              '</div>' +
            '</button>' +
            (isOpen ? '<div class="step-body">' + renderCardBody(s) + '</div>' : '') +
          '</article>'
        );
      }).join('');
    }

    // 对比滑块实时拖动
    listEl.addEventListener('input', (e) => {
      if (e.target && e.target.getAttribute('data-slider-input') === '1') {
        const box = e.target.closest('[data-slider-box="1"]');
        if (!box) return;
        const pct = Math.max(0, Math.min(100, Number(e.target.value || 50)));
        const clip = box.querySelector('[data-slider-clip="1"]');
        const div = box.querySelector('[data-slider-div="1"]');
        const handle = box.querySelector('[data-slider-handle="1"]');
        if (clip) clip.style.clipPath = 'inset(0 ' + (100 - pct) + '% 0 0)';
        if (div) div.style.left = pct + '%';
        if (handle) handle.style.left = pct + '%';
      }
    });

    // 卡片交互事件代理
    listEl.addEventListener('click', (e) => {
      const toggleBtn = e.target.closest('[data-toggle-step]');
      if (toggleBtn) {
        const sid = toggleBtn.getAttribute('data-toggle-step');
        if (openSet.has(sid)) openSet.delete(sid); else openSet.add(sid);
        renderList();
        return;
      }

      const attBtn = e.target.closest('[data-att-step]');
      if (attBtn) {
        const sid = attBtn.getAttribute('data-att-step');
        const idx = Number(attBtn.getAttribute('data-att-idx') || 0);
        state.attemptIdx[sid] = idx;
        renderList();
        return;
      }

      const cmpBtn = e.target.closest('[data-cmp-mode]');
      if (cmpBtn) {
        const sid = cmpBtn.getAttribute('data-step-id');
        state.compareMode[sid] = cmpBtn.getAttribute('data-cmp-mode');
        renderList();
        return;
      }

      const copyBtn = e.target.closest('[data-copy-prompt]');
      if (copyBtn) {
        const sid = copyBtn.getAttribute('data-copy-prompt');
        const st = steps.find((x) => x.stepId === sid);
        if (st) copyText(st.prompt, '已复制完整 Prompt');
        return;
      }

      const copyAttBtn = e.target.closest('[data-copy-att-prompt]');
      if (copyAttBtn) {
        const card = copyAttBtn.closest('[data-step-card]');
        const sid = card && card.getAttribute('data-step-card');
        const st = steps.find((x) => x.stepId === sid);
        const att = st && st.attempts && st.attempts[state.attemptIdx[sid] || 0];
        if (att && att.prompt) copyText(att.prompt, '已复制退回尝试 Prompt');
      }
    });

    // 筛选控件
    document.getElementById('f-phase').addEventListener('click', (e) => {
      const b = e.target.closest('[data-phase]');
      if (!b) return;
      state.phase = b.getAttribute('data-phase');
      e.currentTarget.querySelectorAll('button').forEach((x) => x.classList.toggle('is-active', x === b));
      renderList();
    });

    document.getElementById('f-sheet').addEventListener('click', (e) => {
      const b = e.target.closest('[data-sheet]');
      if (!b) return;
      state.sheet = b.getAttribute('data-sheet');
      e.currentTarget.querySelectorAll('button').forEach((x) => x.classList.toggle('is-active', x === b));
      renderList();
    });

    document.getElementById('f-retry-only').addEventListener('change', (e) => {
      state.retryOnly = Boolean(e.target.checked);
      renderList();
    });

    document.getElementById('f-search').addEventListener('input', (e) => {
      state.query = e.target.value || '';
      renderList();
    });

    document.getElementById('btn-expand-visible').addEventListener('click', () => {
      getFiltered().forEach((s) => openSet.add(s.stepId));
      renderList();
    });

    document.getElementById('btn-collapse-all').addEventListener('click', () => {
      openSet.clear();
      renderList();
    });

    renderList();
  }

  // ---------------------------------------------------------------------------
  // 第 4 段：切片对齐、Contact Sheet QA 与体积压缩
  // ---------------------------------------------------------------------------
  function renderSection4() {
    const host = document.getElementById('sec-4-body');
    if (!host) return;
    const ks = DATA.keyingSummary || {};
    const fb = DATA.finalBundle;
    const sn = DATA.buildPipelineSnippets || {};

    const maxBytes = Math.max.apply(null, fb.sheets.map((s) => Math.max(s.rowPngBytes || 0, s.webpBytes || 0)));

    const sizeRowsHtml = fb.sheets.map((s) => {
      const pngPct = s.rowPngBytes ? Math.max(4, Math.round((s.rowPngBytes / maxBytes) * 100)) : 0;
      const webpPct = Math.max(3, Math.round((s.webpBytes / maxBytes) * 100));
      return (
        '<tr>' +
          '<td><code>' + escapeHtml(s.id) + '</code><br /><span class="muted">' + escapeHtml(s.grid) + ' · ' + s.frames + ' 帧</span></td>' +
          '<td class="num-cell">' + (s.rowPngBytes ? fmtBytes(s.rowPngBytes) : '<span class="muted">— (原图直入)</span>') + '</td>' +
          '<td class="num-cell"><strong>' + fmtBytes(s.webpBytes) + '</strong><br /><span class="muted">' + fmtInt(s.bytesPerFrame) + ' B/帧</span></td>' +
          '<td class="num-cell">' + (s.ratio ? '<span class="pill pill-emerald">' + s.ratio + '×</span>' : '<span class="muted">1.00×</span>') + '</td>' +
          '<td style="min-width:170px;">' +
            (s.rowPngBytes ? '<div class="bar-track" style="margin-bottom:4px;" title="行条 RGBA PNG"><div class="bar-fill-png" style="width:' + pngPct + '%"></div></div>' : '') +
            '<div class="bar-track" title="成品无损精确 WebP"><div class="bar-fill-webp" style="width:' + webpPct + '%"></div></div>' +
          '</td>' +
          '<td class="muted">' + escapeHtml(s.strategy) + '</td>' +
        '</tr>'
      );
    }).join('');

    const csCardsHtml = (DATA.contactSheets || []).map((cs) => (
      '<div class="card cs-card">' +
        '<div class="card-head"><h3 style="font-size:0.96rem;">' + escapeHtml(cs.title) + '</h3><span class="pill pill-slate">' + fmtBytes(cs.imageBytes) + '</span></div>' +
        '<div class="cs-thumb checker-bg" data-lightbox-src="' + escapeHtml(cs.imagePath) + '" data-lightbox-title="' + escapeHtml(cs.title) + '" data-lightbox-caption="网格 ' + cs.columns + '×' + cs.rows + '（' + cs.frames + ' 帧）· badRgb=' + cs.totalBadTransparentRgb + ' · clipped=' + cs.totalClippedBorder + ' · resMag=' + cs.totalResidualMagenta + '">' +
          '<img loading="lazy" decoding="async" src="' + escapeHtml(safeRelUrl(cs.imagePath)) + '" alt="' + escapeHtml(cs.title) + '" />' +
        '</div>' +
        '<div class="qa-metrics-row">' +
          '<span class="pill pill-slate">' + cs.rows + ' 行 / ' + cs.frames + ' 帧</span>' +
          '<span class="pill pill-emerald">badRgb: ' + cs.totalBadTransparentRgb + '</span>' +
          '<span class="pill pill-emerald">clipped: ' + cs.totalClippedBorder + '</span>' +
          '<span class="pill pill-emerald">resMag: ' + cs.totalResidualMagenta + '</span>' +
        '</div>' +
      '</div>'
    )).join('');

    const fixLogsHtml = (DATA.pipelineFixLog || []).map((f) => (
      '<div class="fix-log-item">' +
        '<h4><span class="pill pill-rose">' + escapeHtml(f.id) + '</span><span class="pill pill-slate">' + escapeHtml(f.stage) + '</span></h4>' +
        '<p><strong>问题：</strong>' + escapeHtml(f.issue) + '</p>' +
        '<p><strong>验证：</strong>' + escapeHtml(f.verification) + '</p>' +
        '<p><strong>修复：</strong>' + escapeHtml(f.resolution) + '</p>' +
      '</div>'
    )).join('');

    host.innerHTML =
      '<div class="kpi-grid mb-12">' +
        '<div class="kpi-card"><div class="kpi-val accent">' + fmtInt(ks.totalHoleRemoved) + ' px</div><div class="kpi-label">Phase 2 清理封闭洋红孔洞（' + ks.trackCount + ' 轨）</div></div>' +
        '<div class="kpi-card"><div class="kpi-val">' + fmtInt(ks.totalDespilled) + ' px</div><div class="kpi-label">2px 边缘带去紫边（despill）</div></div>' +
        '<div class="kpi-card"><div class="kpi-val">' + fb.newSheetsRatio + '×</div><div class="kpi-label">3 张新图集 PNG→无损 WebP 压缩比</div></div>' +
        '<div class="kpi-card"><div class="kpi-val" style="color:var(--emerald);">' + fb.totalEmbedMiB.toFixed(2) + ' / 4.50 MiB</div><div class="kpi-label">总包体积（含 36.5 KiB pet.json）</div></div>' +
      '</div>' +

      '<div class="grid-2">' +
        '<div class="card">' +
          '<div class="card-head"><h3>① 洋红纯度评分与边缘去紫边</h3><span class="pill pill-slate">magenta_score</span></div>' +
          '<p class="muted" style="margin-top:0;">洪泛背景外加高纯度孔洞清理（默认 <code>hole_score=0.30</code>），避开珊瑚粉蝴蝶结（R/B 差值与 G 优势阈值双重约束），不会误伤发饰。</p>' +
          '<div class="code-box"><div class="code-box-bar"><span>scripts/build_sheet.py</span></div><pre>' + escapeHtml(sn.magentaScore || '') + '</pre></div>' +
        '</div>' +
        '<div class="card">' +
          '<div class="card-head"><h3>② alpha==0 RGB 强制清零</h3><span class="pill pill-emerald">零紫边/黑框</span></div>' +
          '<p class="muted" style="margin-top:0;">将所有完全透明像素的 RGB 强制归零为 <code>(0,0,0,0)</code>，彻底杜绝 Canvas 双线性缩放和 GPU 纹理采样时渗出洋红/黑色鬼边。</p>' +
          '<div class="code-box"><div class="code-box-bar"><span>scripts/build_sheet.py</span></div><pre>' + escapeHtml(sn.clearTransparentRgb || '') + '</pre></div>' +
        '</div>' +
        '<div class="card">' +
          '<div class="card-head"><h3>③ 统一缩放与脚底中心对齐公式</h3><span class="pill pill-slate">pack_frames_to_row</span></div>' +
          '<p class="muted" style="margin-top:0;">同一轨共用单一缩放系数 <code>scale</code>，绝不逐帧拉伸；缩放后二次去溢色，并固定脚底留白 <code>bottom_pad=10</code>：<code>dx = i*fw + (fw-nw)//2</code>，<code>dy = fh - bottom_pad - nh</code>。</p>' +
          '<div class="code-box"><div class="code-box-bar"><span>scripts/build_sheet.py</span></div><pre>' + escapeHtml(sn.packAlign || '') + '</pre></div>' +
        '</div>' +
        '<div class="card">' +
          '<div class="card-head"><h3>④ 256 色无抖动量化 + 无损精确 WebP</h3><span class="pill pill-rose">3.36 MiB 秘诀</span></div>' +
          '<p class="muted" style="margin-top:0;">若直接把原始 7.4 万色 RGBA 编码为 lossless exact WebP，总包估算达 ~9.1 MiB；赛璐璐平涂经 <code>FASTOCTREE</code> 256 色无抖动量化并再次清零透明 RGB 后，仍保持 <code>lossless=True, exact=True</code> 且回读校验 <code>decodedBadTransparentRgb=0</code>。</p>' +
          '<div class="code-box"><div class="code-box-bar"><span>scripts/build_sheet.py</span></div><pre>' + escapeHtml(sn.quantizeAndWebp || '') + '</pre></div>' +
        '</div>' +
      '</div>' +

      '<div class="card mt-20">' +
        '<div class="card-head"><h3>WebP 压缩前后真实体积对比表</h3><span class="pill pill-slate">蓝条=行条 RGBA PNG · 红条=成品 WebP</span></div>' +
        '<div class="table-wrap">' +
          '<table class="data-table">' +
            '<thead><tr><th>图集</th><th style="text-align:right;">行条 PNG 合计</th><th style="text-align:right;">成品 WebP</th><th style="text-align:right;">压缩比</th><th>视觉比例</th><th>编码策略</th></tr></thead>' +
            '<tbody>' + sizeRowsHtml +
              '<tr style="font-weight:700;background:var(--bg-soft);">' +
                '<td>3 张新图集合计</td>' +
                '<td class="num-cell">' + fmtBytes(fb.totalRowPngBytes) + '</td>' +
                '<td class="num-cell">' + fmtBytes(fb.totalNewWebpBytes) + '</td>' +
                '<td class="num-cell"><span class="pill pill-emerald">' + fb.newSheetsRatio + '×</span></td>' +
                '<td colspan="2" class="muted">另加 base 原图 1.69 MiB + pet.json 36.5 KiB = <strong>' + fmtBytes(fb.totalEmbedBytes) + '（' + fb.totalEmbedMiB.toFixed(2) + ' MiB）</strong></td>' +
              '</tr>' +
            '</tbody>' +
          '</table>' +
        '</div>' +
      '</div>' +

      '<div class="card mt-20">' +
        '<div class="card-head"><h3>全部 4 张棋盘格 Contact Sheet（点击放大检视原图）</h3><span class="pill pill-emerald">全指标零缺陷</span></div>' +
        '<div class="grid-4">' + csCardsHtml + '</div>' +
      '</div>' +

      '<div class="card mt-20">' +
        '<div class="card-head"><h3>6 条真实管线工程修复日志（pipelineFixLog）</h3><span class="pill pill-amber">实测踩坑记录</span></div>' +
        '<div class="grid-2">' + fixLogsHtml + '</div>' +
      '</div>';
  }

  // ---------------------------------------------------------------------------
  // 第 5 段：pet.json 完整定义与 v1 -> v3 字段逐段详解
  // ---------------------------------------------------------------------------
  function renderSection5() {
    const host = document.getElementById('sec-5-body');
    if (!host) return;
    const pet = DATA.finalPet;
    const fb = DATA.finalBundle;

    const coreFields = {
      schemaVersion: pet.schemaVersion,
      id: pet.id,
      displayName: pet.displayName,
      description: pet.description,
      spritesheetPath: pet.spritesheetPath,
      frame: pet.frame,
      fps: pet.fps,
      defaultAnimation: pet.defaultAnimation,
    };

    const tabs = [
      { id: 'all', label: '完整 pet.json', desc: '共 17 个顶层字段、' + fb.animationCount + ' 条动画、' + fb.triggerCount + ' 条触发器、' + fb.skillCount + ' 个技能。', get: () => pet },
      { id: 'core', label: '基础字段', desc: 'v3 版本标识、默认图集回退路径、基准帧尺寸 192×208 与默认动作 idle。', get: () => coreFields },
      { id: 'sheets', label: 'sheets (4)', desc: '声明全部 4 张图集的文件路径、独立单格尺寸（combat 为 256×256 宽格）、行列与默认 FPS。', get: () => pet.sheets },
      { id: 'animations', label: 'animations (' + fb.animationCount + ')', desc: '每条动画精确指定 sheet、row、col、frames、逐帧时长 frameDurationsMs、loop 与 tags（含别名映射）。', get: () => pet.animations },
      { id: 'triggers', label: 'triggers (' + fb.triggerCount + ')', desc: '悬停、拖拽、社交情绪、闲置变体、胜利与挑衅事件到动画轨的映射。', get: () => pet.triggers },
      { id: 'locomotion', label: 'locomotion', desc: 'v3 新增顶层节：8 形态支持列表、朝向策略、水平镜像与原生左向防翻转清单、玫瑰弹幕配色。', get: () => pet.locomotion },
      { id: 'persona', label: 'persona', desc: '默认昵称、大小姐人设 systemPrompt、性格倾向滑块 traits、口头禅与对话触发钩子。', get: () => pet.persona },
      { id: 'stats', label: 'stats', desc: '格斗与动作通用物理数值（生命、气条、走速、冲刺、跳跃、重力、体重与攻击力）。', get: () => pet.stats },
      { id: 'combat', label: 'combat', desc: '格斗原型（shoto）、键位、pushbox、站/蹲/空三态受击盒 hurtbox、2.5D 纵深带与 AI 风格。', get: () => pet.combat },
      { id: 'skills', label: 'skills (' + fb.skillCount + ')', desc: '13 招完整帧数据、hitbox、多段判定、取消链 cancelInto、突进位移与绯红玫瑰弹道定义。', get: () => pet.skills },
      { id: 'rpg', label: 'rpg', desc: 'ARPG/SRPG 扩展属性（spellblade · rose · lace-parasol 与四维基础值）。', get: () => pet.rpg },
    ];

    const diffs = [
      { title: '协议版本与图集', before: '隐式 v1 · 仅 1 张 spritesheet.webp', after: 'schemaVersion: 3 · 4 图集混合格宽 (192×208 + 256×256)' },
      { title: '动画轨规模', before: '依赖前端硬编码 9 态', after: fb.animationCount + ' 条显式定义（逐帧时长 + loop + tags）' },
      { title: '2D 全形态元数据', before: '无朝向锁与镜像声明', after: '新增 locomotion（8 形态策略 + 防二次翻转白名单 + 弹幕风格）' },
      { title: '触发与社交人格', before: '无 triggers / persona', after: '10 条 triggers + 大小姐人设 Prompt / 4 维 traits / 口头禅' },
      { title: '格斗与清版数据', before: '无战斗数值与招式', after: 'stats + combat（三态 hurtbox）+ 13 个完整帧数据 skills' },
      { title: 'RPG 扩展与总体积', before: '230 B 最小描述', after: 'rpg 节 + 完整清单 ' + fmtBytes(fb.petJsonBytes) + ' · 整包 ' + fb.totalEmbedMiB.toFixed(2) + ' MiB' },
    ];

    host.innerHTML =
      '<div class="download-banner mb-12">' +
        '<div>' +
          '<h3 style="margin:0 0 4px;">下载成品 <code>neko-ojousama-v3.codex-pet</code></h3>' +
          '<p class="muted" style="margin:0;">标准 ZIP 封装（内含 <code>pet.json</code> + 4 张无损精确 WebP），真实体积 <strong>' + fmtBytes(fb.distZipBytes) + '</strong>（' + fmtInt(fb.distZipBytes) + ' B）。可在 TinyLab <code>Settings → Desktop Pet → Import .codex-pet</code> 直接导入。</p>' +
        '</div>' +
        '<div style="display:flex;gap:8px;flex-wrap:wrap;">' +
          '<a class="btn btn-primary" href="./assets/dist/neko-ojousama-v3.codex-pet" download="neko-ojousama-v3.codex-pet">下载 .codex-pet</a>' +
          '<button type="button" class="btn btn-secondary" id="btn-copy-full-pet">复制完整 pet.json</button>' +
        '</div>' +
      '</div>' +

      '<div class="diff-card mb-12">' +
        diffs.map((d) => (
          '<div class="diff-item">' +
            '<strong>' + escapeHtml(d.title) + '</strong>' +
            '<div class="diff-before">' + escapeHtml(d.before) + '</div>' +
            '<div class="diff-after">→ ' + escapeHtml(d.after) + '</div>' +
          '</div>'
        )).join('') +
      '</div>' +

      '<div class="card">' +
        '<div class="tab-strip" id="pet-json-tabs">' +
          tabs.map((tb, i) => (
            '<button type="button" class="btn btn-sm' + (i === 0 ? ' is-active' : '') + '" data-pjson-tab="' + escapeHtml(tb.id) + '">' + escapeHtml(tb.label) + '</button>'
          )).join('') +
        '</div>' +
        '<p class="muted" id="pet-json-desc" style="margin:0 0 10px;"></p>' +
        '<div class="code-box">' +
          '<div class="code-box-bar"><span id="pet-json-path">assets/final/pet.json</span><button type="button" class="btn btn-sm btn-ghost" id="btn-copy-cur-section">复制当前节</button></div>' +
          '<pre id="pet-json-pre"></pre>' +
        '</div>' +
      '</div>';

    let activeTab = tabs[0];
    const descEl = document.getElementById('pet-json-desc');
    const preEl = document.getElementById('pet-json-pre');
    const pathEl = document.getElementById('pet-json-path');

    function renderTab(tb) {
      activeTab = tb;
      descEl.textContent = tb.desc;
      pathEl.textContent = tb.id === 'all' ? 'assets/final/pet.json' : 'assets/final/pet.json → ' + tb.id;
      preEl.innerHTML = highlightJson(tb.get());
    }

    document.getElementById('pet-json-tabs').addEventListener('click', (e) => {
      const b = e.target.closest('[data-pjson-tab]');
      if (!b) return;
      const tid = b.getAttribute('data-pjson-tab');
      const found = tabs.find((x) => x.id === tid);
      if (!found) return;
      e.currentTarget.querySelectorAll('button').forEach((x) => x.classList.toggle('is-active', x === b));
      renderTab(found);
    });

    document.getElementById('btn-copy-full-pet').addEventListener('click', () => {
      copyText(JSON.stringify(pet, null, 2), '已复制完整 pet.json');
    });
    document.getElementById('btn-copy-cur-section').addEventListener('click', () => {
      copyText(JSON.stringify(activeTab.get(), null, 2), '已复制 ' + activeTab.label);
    });

    renderTab(tabs[0]);
  }

  // ---------------------------------------------------------------------------
  // 第 6 段：内置纯原生 Canvas 2D 全形态交互式预览器（严禁 getImageData）
  // ---------------------------------------------------------------------------
  function initPreviewer() {
    const host = document.getElementById('sec-6-body');
    if (!host) return;
    const pet = DATA.finalPet;
    const sheetsDef = pet.sheets || {};
    const animsDef = pet.animations || {};
    const loco = pet.locomotion || {};
    const leftNative = new Set((loco.symmetricMirror && loco.symmetricMirror.leftNativeAnimations) || ['running-left']);
    const projStyle = loco.projectileStyle || { color: '#f43f5e', accentColor: '#fda4af' };

    const quickList = ['idle', 'crouch', 'crouch-walk', 'walk-up', 'walk-down', 'aim-right', 'crouch-shoot', 'stg-side-idle', 'stg-vert-idle', 'happy', 'sleep', 'atk-hp', 'sp-projectile', 'super-art']
      .filter((k) => Boolean(animsDef[k]));

    const sandboxModes = [
      { id: 'platformer', label: 'Platformer (含蹲)', policy: 'auto-lr', hint: '←→ 移动 · ↓ 下蹲/蹲走 · Space 跳 · J 挥伞' },
      { id: 'run-and-gun', label: 'Run & Gun', policy: 'auto-lr', hint: '←→ 移动 · ↑/↓ 8 向瞄准/蹲射 · Space 跳 · J 发射玫瑰弹' },
      { id: 'beat-em-up', label: 'Beat ’Em Up (锁左右)', policy: 'lock-lr-on-z', hint: 'WASD/方向键 2.5D 纵深移动（纯上下不转身）· Space 跳 · J 攻击' },
      { id: 'side-stg', label: 'Side STG (锁右)', policy: 'lock-right', hint: '方向键全向浮空（恒朝右）· J 连发向右玫瑰弹幕' },
      { id: 'arpg-8dir', label: 'ARPG (8 向)', policy: '8dir', hint: '方向键 8 向行走（停步保持末朝向，左向自动镜像）· J 攻击' },
      { id: 'vert-stg', label: 'Vert STG (锁上)', policy: 'lock-up', hint: '方向键全向浮空（恒背朝上）· J 向上连发玫瑰弹幕' },
    ];

    host.innerHTML =
      '<div class="preview-shell">' +
        '<div class="canvas-wrap">' +
          '<div class="canvas-toolbar">' +
            '<div class="filter-group">' +
              '<button type="button" class="btn btn-sm is-active" id="pv-mode-inspect">图集动作检查</button>' +
              '<button type="button" class="btn btn-sm" id="pv-mode-sandbox">6 形态互动试玩</button>' +
            '</div>' +
            '<div class="filter-group">' +
              '<span class="pill pill-slate" id="pv-load-status">加载图集 0/4…</span>' +
              '<button type="button" class="btn btn-sm btn-ghost" id="pv-bg-btn">底色: 暗棋盘</button>' +
            '</div>' +
          '</div>' +
          '<div class="canvas-stage checker-bg checker-dark" id="pv-stage">' +
            '<canvas id="pv-canvas" width="760" height="380" tabindex="0" aria-label="Neko Ojousama v3 动画预览画布"></canvas>' +
          '</div>' +
          '<div class="sandbox-bar" id="pv-sandbox-bar" hidden>' +
            sandboxModes.map((m) => (
              '<button type="button" class="btn btn-sm' + (m.id === 'platformer' ? ' is-active' : '') + '" data-sb-mode="' + escapeHtml(m.id) + '">' + escapeHtml(m.label) + '</button>'
            )).join('') +
          '</div>' +
          '<div class="virtual-pad" id="pv-vpad" hidden>' +
            '<div class="vpad-keys">' +
              '<button type="button" class="vpad-btn" data-vk="left">←</button>' +
              '<button type="button" class="vpad-btn" data-vk="up">↑</button>' +
              '<button type="button" class="vpad-btn" data-vk="down">↓</button>' +
              '<button type="button" class="vpad-btn" data-vk="right">→</button>' +
            '</div>' +
            '<div class="vpad-keys">' +
              '<button type="button" class="vpad-btn" data-vk="jump">跳 Space</button>' +
              '<button type="button" class="vpad-btn" data-vk="attack">攻/射 J</button>' +
            '</div>' +
          '</div>' +
          '<div class="canvas-status-bar" id="pv-status-bar"></div>' +
        '</div>' +

        '<div class="card preview-controls">' +
          '<div id="pv-inspect-panel">' +
            '<div class="control-field mb-12">' +
              '<label for="pv-sheet-select">筛选图集</label>' +
              '<select id="pv-sheet-select" class="control-select">' +
                '<option value="all">全部图集（' + Object.keys(animsDef).length + ' 条）</option>' +
                Object.keys(sheetsDef).map((sid) => '<option value="' + escapeHtml(sid) + '">' + escapeHtml(sid) + '（' + sheetsDef[sid].frame.width + '×' + sheetsDef[sid].frame.height + '）</option>').join('') +
              '</select>' +
            '</div>' +
            '<div class="control-field mb-12">' +
              '<label for="pv-anim-select">选择动画轨</label>' +
              '<select id="pv-anim-select" class="control-select"></select>' +
            '</div>' +
            '<div class="control-field mb-12">' +
              '<label>常用快捷切换</label>' +
              '<div class="quick-chips" id="pv-quick-chips">' +
                quickList.map((k) => '<button type="button" class="chip-btn" data-quick-anim="' + escapeHtml(k) + '">' + escapeHtml(k) + '</button>').join('') +
              '</div>' +
            '</div>' +
            '<div class="filter-group mb-12">' +
              '<button type="button" class="btn btn-sm btn-primary" id="pv-play-btn">暂停</button>' +
              '<button type="button" class="btn btn-sm" id="pv-step-btn">+1f</button>' +
              '<button type="button" class="btn btn-sm" id="pv-mirror-btn">镜像: 关</button>' +
              '<button type="button" class="btn btn-sm is-active" id="pv-guide-btn">辅助线: 开</button>' +
            '</div>' +
            '<div class="control-field mb-12">' +
              '<label for="pv-speed-select">播放倍速</label>' +
              '<select id="pv-speed-select" class="control-select">' +
                '<option value="0.25">0.25×</option>' +
                '<option value="0.5">0.5×</option>' +
                '<option value="1" selected>1.0×</option>' +
                '<option value="1.5">1.5×</option>' +
                '<option value="2">2.0×</option>' +
              '</select>' +
            '</div>' +
          '</div>' +

          '<div id="pv-sandbox-hint-panel" hidden>' +
            '<div class="attempt-qa-note accepted" id="pv-sb-hint" style="margin-top:0;"></div>' +
            '<p class="muted" style="margin:6px 0 0;">点击画布后可直接使用键盘 <code>WASD</code> / 方向键、<code>Space</code>、<code>J</code>/<code>Z</code> 体验；移动端或鼠标也可长按画布下方虚拟按键。</p>' +
          '</div>' +

          '<hr style="border:none;border-top:1px solid var(--border);width:100%;margin:6px 0;" />' +
          '<dl class="meta-kv" id="pv-meta-kv"></dl>' +
        '</div>' +
      '</div>';

    const canvas = document.getElementById('pv-canvas');
    const ctx = canvas.getContext('2d');
    const stageEl = document.getElementById('pv-stage');
    const loadEl = document.getElementById('pv-load-status');
    const statusBar = document.getElementById('pv-status-bar');
    const metaKv = document.getElementById('pv-meta-kv');
    const sheetSel = document.getElementById('pv-sheet-select');
    const animSel = document.getElementById('pv-anim-select');
    const playBtn = document.getElementById('pv-play-btn');
    const mirrorBtn = document.getElementById('pv-mirror-btn');
    const guideBtn = document.getElementById('pv-guide-btn');
    const bgBtn = document.getElementById('pv-bg-btn');
    const speedSel = document.getElementById('pv-speed-select');
    const sbBar = document.getElementById('pv-sandbox-bar');
    const vpadEl = document.getElementById('pv-vpad');
    const inspectPanel = document.getElementById('pv-inspect-panel');
    const sbHintPanel = document.getElementById('pv-sandbox-hint-panel');
    const sbHintText = document.getElementById('pv-sb-hint');
    const modeInspectBtn = document.getElementById('pv-mode-inspect');
    const modeSandboxBtn = document.getElementById('pv-mode-sandbox');

    // 异步加载同目录 ./assets/final/* 四张成品图集（绝不调 getImageData）
    const sheetImages = {};
    const sheetIds = Object.keys(sheetsDef);
    let loadedCount = 0;
    let failedCount = 0;

    function updateLoadBadge() {
      if (failedCount > 0) {
        loadEl.textContent = '已加载 ' + loadedCount + '/' + sheetIds.length + '（失败 ' + failedCount + '）';
        loadEl.className = 'pill pill-amber';
      } else if (loadedCount === sheetIds.length) {
        loadEl.textContent = '4/4 图集就绪';
        loadEl.className = 'pill pill-emerald';
      } else {
        loadEl.textContent = '加载图集 ' + loadedCount + '/' + sheetIds.length + '…';
        loadEl.className = 'pill pill-slate';
      }
    }

    sheetIds.forEach((sid) => {
      const def = sheetsDef[sid];
      const img = new Image();
      img.onload = () => {
        loadedCount++;
        sheetImages[sid] = img;
        updateLoadBadge();
      };
      img.onerror = () => {
        failedCount++;
        updateLoadBadge();
      };
      img.src = safeRelUrl('assets/final/' + def.path);
    });

    // 状态
    const pv = {
      mode: 'inspect', // 'inspect' | 'sandbox'
      sheetFilter: 'all',
      animName: 'idle',
      frameIdx: 0,
      frameTimerMs: 0,
      playing: true,
      speed: 1,
      mirror: false,
      showGuide: true,
      bgIdx: 0,
      // 沙盒
      sbMode: 'platformer',
      x: 380,
      y: 0,     // 地面高度偏移（向上为正）
      z: 270,   // 2.5D/俯视屏幕脚底 Y
      vx: 0,
      vy: 0,
      facing: 1, // 1=右, -1=左
      lastDir: 'down', // ARPG 8向记忆
      crouching: false,
      attackTimer: 0,
      fireCooldown: 0,
      projectiles: [],
      keys: { left: false, right: false, up: false, down: false, jump: false, attack: false },
      visible: true,
    };

    const bgModes = [
      { cls: 'checker-bg checker-dark', label: '底色: 暗棋盘' },
      { cls: 'checker-bg checker-light', label: '底色: 亮棋盘' },
      { cls: 'solid-white', label: '底色: 纯白' },
      { cls: 'solid-dark', label: '底色: 深炭' },
    ];

    function shouldMirrorAuto(animName, facing, policy) {
      if (facing !== -1) return false;
      if (policy === 'lock-right' || policy === 'lock-up') return false;
      if (leftNative.has(animName)) return false;
      if (animName.endsWith('-left') || animName.endsWith('_left')) return false;
      return true;
    }

    function getAnimDef(name) {
      return animsDef[name] || animsDef.idle;
    }

    function getFrameDuration(def, idx) {
      if (Array.isArray(def.frameDurationsMs) && def.frameDurationsMs[idx] > 0) {
        return def.frameDurationsMs[idx];
      }
      const s = sheetsDef[def.sheet || 'base'];
      const fps = def.fps || (s && s.fps) || pet.fps || 8;
      return Math.max(40, Math.round(1000 / fps));
    }

    function populateAnimSelect() {
      const names = Object.keys(animsDef).filter((k) => {
        if (pv.sheetFilter === 'all') return true;
        return (animsDef[k].sheet || 'base') === pv.sheetFilter;
      });
      animSel.innerHTML = names.map((k) => {
        const s = animsDef[k].sheet || 'base';
        return '<option value="' + escapeHtml(k) + '">' + escapeHtml(k) + '  [' + escapeHtml(s) + ' · ' + animsDef[k].frames + 'f]</option>';
      }).join('');
      if (!names.includes(pv.animName) && names.length) {
        pv.animName = names[0];
        pv.frameIdx = 0;
        pv.frameTimerMs = 0;
      }
      animSel.value = pv.animName;
      syncQuickChips();
    }

    function syncQuickChips() {
      host.querySelectorAll('[data-quick-anim]').forEach((b) => {
        b.classList.toggle('is-active', b.getAttribute('data-quick-anim') === pv.animName);
      });
    }

    function selectAnim(name, resetFrame) {
      if (!animsDef[name]) return;
      if (resetFrame || pv.animName !== name) {
        pv.animName = name;
        pv.frameIdx = 0;
        pv.frameTimerMs = 0;
      }
      if (pv.mode === 'inspect') {
        if (pv.sheetFilter !== 'all' && (animsDef[name].sheet || 'base') !== pv.sheetFilter) {
          pv.sheetFilter = 'all';
          sheetSel.value = 'all';
          populateAnimSelect();
        }
        animSel.value = name;
        syncQuickChips();
      }
    }

    // 暴露给第 2 段图集卡片快捷跳转
    window.__guidePreviewSelectSheet = function (sid) {
      setMode('inspect');
      pv.sheetFilter = sheetsDef[sid] ? sid : 'all';
      sheetSel.value = pv.sheetFilter;
      populateAnimSelect();
      const first = Object.keys(animsDef).find((k) => (animsDef[k].sheet || 'base') === sid);
      if (first) selectAnim(first, true);
    };

    function setMode(next) {
      pv.mode = next;
      const isSb = next === 'sandbox';
      modeInspectBtn.classList.toggle('is-active', !isSb);
      modeSandboxBtn.classList.toggle('is-active', isSb);
      sbBar.hidden = !isSb;
      vpadEl.hidden = !isSb;
      inspectPanel.hidden = isSb;
      sbHintPanel.hidden = !isSb;
      pv.projectiles = [];
      if (isSb) {
        resetSandboxActor();
        const cur = sandboxModes.find((m) => m.id === pv.sbMode) || sandboxModes[0];
        sbHintText.textContent = cur.label + '：' + cur.hint;
      } else {
        pv.playing = true;
        playBtn.textContent = '暂停';
      }
    }

    function resetSandboxActor() {
      const W = canvas.width;
      const H = canvas.height;
      pv.x = W * 0.5;
      pv.y = 0;
      pv.vx = 0;
      pv.vy = 0;
      pv.z = (pv.sbMode === 'arpg-8dir' || pv.sbMode === 'vert-stg' || pv.sbMode === 'side-stg') ? H * 0.56 : H - 62;
      pv.facing = 1;
      pv.lastDir = 'down';
      pv.crouching = false;
      pv.attackTimer = 0;
      pv.fireCooldown = 0;
      pv.projectiles = [];
      pv._holdFrame = false;
    }

    function spawnRose(x, y, vx, vy) {
      if (pv.projectiles.length >= 36) pv.projectiles.shift();
      pv.projectiles.push({ x, y, vx, vy, age: 0, life: 1.8 });
    }

    function drawRoseProjectile(p) {
      const r = 9;
      ctx.save();
      ctx.translate(p.x, p.y);
      ctx.rotate(p.age * 7);
      // 外发光环
      ctx.globalAlpha = 0.28;
      ctx.fillStyle = projStyle.accentColor || '#fda4af';
      ctx.beginPath();
      ctx.arc(0, 0, r * 1.65, 0, Math.PI * 2);
      ctx.fill();
      // 玫瑰花瓣
      ctx.globalAlpha = 1;
      for (let i = 0; i < 5; i++) {
        ctx.save();
        ctx.rotate((i * Math.PI * 2) / 5);
        ctx.fillStyle = i % 2 === 0 ? (projStyle.color || '#f43f5e') : (projStyle.accentColor || '#fda4af');
        ctx.beginPath();
        ctx.ellipse(0, -r * 0.55, r * 0.52, r * 0.72, 0, 0, Math.PI * 2);
        ctx.fill();
        ctx.restore();
      }
      ctx.fillStyle = '#fff1f2';
      ctx.beginPath();
      ctx.arc(0, 0, r * 0.3, 0, Math.PI * 2);
      ctx.fill();
      ctx.restore();
    }

    function stepSandbox(dt) {
      const W = canvas.width;
      const H = canvas.height;
      const k = pv.keys;
      const dx = (k.right ? 1 : 0) - (k.left ? 1 : 0);
      const dy = (k.down ? 1 : 0) - (k.up ? 1 : 0);
      const groundY = H - 62;

      pv.fireCooldown = Math.max(0, pv.fireCooldown - dt);
      pv.attackTimer = Math.max(0, pv.attackTimer - dt);

      let targetAnim = 'idle';
      let policy = 'auto-lr';
      let autoMirror = false;

      if (pv.sbMode === 'platformer') {
        policy = 'auto-lr';
        pv.crouching = (k.down && pv.y <= 0.1);
        if (dx !== 0) pv.facing = dx > 0 ? 1 : -1;
        const spd = pv.crouching ? 105 : 220;
        pv.x += dx * spd * dt;
        if (k.jump && pv.y <= 0.1) pv.vy = 470;
        pv.vy -= 1250 * dt;
        pv.y += pv.vy * dt;
        if (pv.y <= 0) { pv.y = 0; pv.vy = 0; }
        pv.z = groundY;
        if (k.attack && pv.attackTimer <= 0) pv.attackTimer = 0.42;

        if (pv.attackTimer > 0) targetAnim = animsDef['atk-hp'] ? 'atk-hp' : 'waving';
        else if (pv.y > 1) targetAnim = 'jumping';
        else if (pv.crouching) targetAnim = dx !== 0 && animsDef['crouch-walk'] ? 'crouch-walk' : 'crouch';
        else if (dx !== 0) targetAnim = pv.facing === -1 ? 'running-left' : 'running-right';
        else targetAnim = 'idle';
      } else if (pv.sbMode === 'run-and-gun') {
        policy = 'auto-lr';
        const onGround = pv.y <= 0.1;
        pv.crouching = onGround && k.down && dx === 0;
        if (dx !== 0) pv.facing = dx > 0 ? 1 : -1;
        pv.x += dx * (pv.crouching ? 0 : 210) * dt;
        if (k.jump && onGround) pv.vy = 460;
        pv.vy -= 1250 * dt;
        pv.y += pv.vy * dt;
        if (pv.y <= 0) { pv.y = 0; pv.vy = 0; }
        pv.z = groundY;

        let aimKey = 'aim-right';
        let shootVx = pv.facing * 430;
        let shootVy = 0;
        if (pv.crouching) {
          aimKey = 'crouch-shoot';
        } else if (k.up && dx !== 0) {
          aimKey = 'aim-diag-up';
          shootVx = pv.facing * 310;
          shootVy = -310;
        } else if (k.up) {
          aimKey = 'aim-up';
          shootVx = 0;
          shootVy = -430;
        } else if (!onGround && k.down) {
          aimKey = 'aim-diag-down';
          shootVx = pv.facing * 310;
          shootVy = 310;
        }

        if (k.attack && pv.fireCooldown <= 0) {
          pv.fireCooldown = 0.22;
          pv.attackTimer = 0.25;
          spawnRose(pv.x + pv.facing * 32, pv.z - pv.y - (pv.crouching ? 56 : 88), shootVx, shootVy);
        }

        if (pv.attackTimer > 0 || k.up || pv.crouching) targetAnim = animsDef[aimKey] ? aimKey : 'idle';
        else if (!onGround) targetAnim = 'jumping';
        else if (dx !== 0) targetAnim = pv.facing === -1 ? 'running-left' : 'running-right';
        else targetAnim = 'idle';
      } else if (pv.sbMode === 'beat-em-up') {
        policy = 'lock-lr-on-z';
        // 只有水平移动才改变左右朝向，纯上下移动锁定当前朝向
        if (dx !== 0) pv.facing = dx > 0 ? 1 : -1;
        pv.x += dx * 210 * dt;
        pv.z += dy * 135 * dt;
        pv.z = Math.max(H - 165, Math.min(H - 36, pv.z));
        if (k.jump && pv.y <= 0.1) pv.vy = 450;
        pv.vy -= 1250 * dt;
        pv.y += pv.vy * dt;
        if (pv.y <= 0) { pv.y = 0; pv.vy = 0; }
        if (k.attack && pv.attackTimer <= 0) pv.attackTimer = 0.42;

        if (pv.attackTimer > 0) targetAnim = animsDef['atk-hp'] ? 'atk-hp' : 'waving';
        else if (pv.y > 1) targetAnim = 'jumping';
        else if (dx !== 0 || dy !== 0) targetAnim = pv.facing === -1 ? 'running-left' : 'running-right';
        else targetAnim = animsDef['fight-idle'] ? 'fight-idle' : 'idle';
      } else if (pv.sbMode === 'side-stg') {
        policy = 'lock-right';
        pv.facing = 1;
        pv.x += dx * 240 * dt;
        pv.z += dy * 220 * dt;
        pv.y = 0;
        pv.z = Math.max(120, Math.min(H - 34, pv.z));
        if (k.attack && pv.fireCooldown <= 0) {
          pv.fireCooldown = 0.16;
          spawnRose(pv.x + 42, pv.z - 84, 520, -55);
          spawnRose(pv.x + 46, pv.z - 84, 540, 0);
          spawnRose(pv.x + 42, pv.z - 84, 520, 55);
        }
        if (dy < 0 && animsDef['stg-side-up']) targetAnim = 'stg-side-up';
        else if (dy > 0 && animsDef['stg-side-down']) targetAnim = 'stg-side-down';
        else targetAnim = animsDef['stg-side-idle'] ? 'stg-side-idle' : 'idle';
      } else if (pv.sbMode === 'arpg-8dir') {
        policy = '8dir';
        const len = Math.hypot(dx, dy);
        if (len > 0) {
          pv.x += (dx / len) * 200 * dt;
          pv.z += (dy / len) * 165 * dt;
          if (dx !== 0) pv.facing = dx > 0 ? 1 : -1;
          if (dy < 0 && dx !== 0) pv.lastDir = 'up-right';
          else if (dy > 0 && dx !== 0) pv.lastDir = 'down-right';
          else if (dy < 0) pv.lastDir = 'up';
          else if (dy > 0) pv.lastDir = 'down';
          else pv.lastDir = 'side';
        }
        pv.y = 0;
        pv.z = Math.max(125, Math.min(H - 30, pv.z));
        if (k.attack && pv.attackTimer <= 0) pv.attackTimer = 0.35;

        if (pv.attackTimer > 0) {
          if (pv.lastDir === 'up' && animsDef['atk-up']) targetAnim = 'atk-up';
          else if (pv.lastDir === 'down' && animsDef['atk-down']) targetAnim = 'atk-down';
          else targetAnim = animsDef['atk-hp'] ? 'atk-hp' : 'waving';
        } else {
          if (pv.lastDir === 'up') targetAnim = animsDef['walk-up'] ? 'walk-up' : 'idle';
          else if (pv.lastDir === 'down') targetAnim = animsDef['walk-down'] ? 'walk-down' : 'idle';
          else if (pv.lastDir === 'up-right') targetAnim = animsDef['walk-up-right'] ? 'walk-up-right' : 'running-right';
          else if (pv.lastDir === 'down-right') targetAnim = animsDef['walk-down-right'] ? 'walk-down-right' : 'running-right';
          else targetAnim = len > 0 ? (pv.facing === -1 ? 'running-left' : 'running-right') : 'idle';
        }
      } else if (pv.sbMode === 'vert-stg') {
        policy = 'lock-up';
        pv.facing = 1;
        pv.x += dx * 235 * dt;
        pv.z += dy * 215 * dt;
        pv.y = 0;
        pv.z = Math.max(130, Math.min(H - 32, pv.z));
        if (k.attack && pv.fireCooldown <= 0) {
          pv.fireCooldown = 0.16;
          spawnRose(pv.x - 10, pv.z - 122, -65, -460);
          spawnRose(pv.x, pv.z - 128, 0, -490);
          spawnRose(pv.x + 10, pv.z - 122, 65, -460);
        }
        if (dx < 0 && animsDef['stg-vert-left']) targetAnim = 'stg-vert-left';
        else if (dx > 0 && animsDef['stg-vert-right']) targetAnim = 'stg-vert-right';
        else targetAnim = animsDef['stg-vert-idle'] ? 'stg-vert-idle' : 'walk-up';
      }

      pv.x = Math.max(70, Math.min(W - 70, pv.x));

      // ARPG 停步时定格末向第 0 帧（同步清零计时器并在 tick 中暂停推进，避免闪帧）
      const movingNow = dx !== 0 || dy !== 0 || pv.attackTimer > 0 || pv.y > 0.1;
      if (targetAnim !== pv.animName) {
        pv.animName = targetAnim;
        pv.frameIdx = 0;
        pv.frameTimerMs = 0;
      }
      pv._holdFrame = (pv.sbMode === 'arpg-8dir' && !movingNow && pv.lastDir !== 'side');
      if (pv._holdFrame) {
        pv.frameIdx = 0;
        pv.frameTimerMs = 0;
      }

      autoMirror = shouldMirrorAuto(pv.animName, pv.facing, policy);
      pv._activePolicy = policy;
      pv._activeMirror = autoMirror;

      // 更新弹幕
      for (let i = pv.projectiles.length - 1; i >= 0; i--) {
        const p = pv.projectiles[i];
        p.x += p.vx * dt;
        p.y += p.vy * dt;
        p.age += dt;
        if (p.age > p.life || p.x < -30 || p.x > W + 30 || p.y < -30 || p.y > H + 30) {
          pv.projectiles.splice(i, 1);
        }
      }
    }

    function drawFrame() {
      const W = canvas.width;
      const H = canvas.height;
      ctx.clearRect(0, 0, W, H);

      const def = getAnimDef(pv.animName);
      const sheetKey = def.sheet || 'base';
      const sMeta = sheetsDef[sheetKey] || sheetsDef.base;
      const img = sheetImages[sheetKey];
      const fw = sMeta.frame.width;
      const fh = sMeta.frame.height;
      const col = (def.col || 0) + (pv.frameIdx % Math.max(1, def.frames || 1));
      const row = def.row || 0;

      // 沙盒地面参考线与纵深带
      if (pv.mode === 'sandbox') {
        if (pv.sbMode === 'beat-em-up') {
          ctx.fillStyle = 'rgba(123, 147, 184, 0.14)';
          ctx.fillRect(0, H - 175, W, 150);
          ctx.strokeStyle = 'rgba(253, 164, 175, 0.35)';
          ctx.setLineDash([6, 6]);
          ctx.beginPath();
          ctx.moveTo(0, H - 175);
          ctx.lineTo(W, H - 175);
          ctx.stroke();
          ctx.setLineDash([]);
        } else if (pv.sbMode === 'platformer' || pv.sbMode === 'run-and-gun') {
          ctx.fillStyle = 'rgba(244, 63, 94, 0.12)';
          ctx.fillRect(0, H - 62, W, 62);
          ctx.strokeStyle = 'rgba(253, 164, 175, 0.55)';
          ctx.lineWidth = 2;
          ctx.beginPath();
          ctx.moveTo(0, H - 62);
          ctx.lineTo(W, H - 62);
          ctx.stroke();
        } else if (pv.sbMode === 'arpg-8dir') {
          ctx.strokeStyle = 'rgba(148, 163, 184, 0.15)';
          ctx.lineWidth = 1;
          for (let gx = 0; gx < W; gx += 48) { ctx.beginPath(); ctx.moveTo(gx, 0); ctx.lineTo(gx, H); ctx.stroke(); }
          for (let gy = 0; gy < H; gy += 48) { ctx.beginPath(); ctx.moveTo(0, gy); ctx.lineTo(W, gy); ctx.stroke(); }
        }
      }

      // 绘制比例：以 192x208 脚底留白 10px 为基准，确保 192x208 与 256x256 切换零跳动
      const baseScale = pv.mode === 'inspect' ? 1.25 : 0.92;
      const drawW = fw * baseScale;
      const drawH = fh * baseScale;
      const footPad = 10 * baseScale;

      const anchorX = pv.mode === 'inspect' ? W * 0.5 : pv.x;
      const anchorFootY = pv.mode === 'inspect' ? H * 0.5 + drawH * 0.44 : pv.z;

      // 辅助线与脚底阴影
      if (pv.mode === 'inspect' && pv.showGuide) {
        ctx.save();
        ctx.strokeStyle = 'rgba(56, 189, 248, 0.45)';
        ctx.lineWidth = 1;
        ctx.strokeRect(anchorX - drawW * 0.5, anchorFootY - drawH + footPad, drawW, drawH);
        // 脚底基准线
        ctx.strokeStyle = 'rgba(244, 63, 94, 0.85)';
        ctx.lineWidth = 1.5;
        ctx.setLineDash([5, 4]);
        ctx.beginPath();
        ctx.moveTo(anchorX - drawW * 0.72, anchorFootY);
        ctx.lineTo(anchorX + drawW * 0.72, anchorFootY);
        ctx.stroke();
        // 中轴线
        ctx.strokeStyle = 'rgba(148, 163, 184, 0.4)';
        ctx.beginPath();
        ctx.moveTo(anchorX, anchorFootY - drawH - 8);
        ctx.lineTo(anchorX, anchorFootY + 18);
        ctx.stroke();
        ctx.restore();
      } else if (pv.mode === 'sandbox') {
        // 动态高度椭圆影
        const shadowScale = Math.max(0.45, 1 - pv.y / 280);
        ctx.save();
        ctx.fillStyle = 'rgba(0, 0, 0, 0.34)';
        ctx.beginPath();
        ctx.ellipse(anchorX, anchorFootY - 2, 34 * shadowScale, 9 * shadowScale, 0, 0, Math.PI * 2);
        ctx.fill();
        ctx.restore();
      }

      const flip = pv.mode === 'inspect' ? pv.mirror : Boolean(pv._activeMirror);
      const drawY = anchorFootY - pv.y;

      if (img) {
        ctx.save();
        ctx.translate(anchorX, drawY);
        if (flip) ctx.scale(-1, 1);
        ctx.drawImage(
          img,
          col * fw, row * fh, fw, fh,
          -drawW * 0.5, -drawH + footPad, drawW, drawH
        );
        ctx.restore();
      } else {
        ctx.fillStyle = 'rgba(244, 63, 94, 0.85)';
        ctx.font = '14px ' + getComputedStyle(document.body).fontFamily;
        ctx.textAlign = 'center';
        ctx.fillText('正在加载 ' + sMeta.path + ' …', anchorX, drawY - 60);
      }

      // 绘制玫瑰弹幕
      if (pv.mode === 'sandbox') {
        pv.projectiles.forEach(drawRoseProjectile);
      }

      // 更新状态栏与右侧元数据（缓存键变化时才更新 DOM，避免 60fps 重复重排）
      const frameDur = getFrameDuration(def, pv.frameIdx);
      const totalDur = Array.isArray(def.frameDurationsMs)
        ? def.frameDurationsMs.reduce((a, b) => a + b, 0)
        : frameDur * (def.frames || 1);

      const statusKey = [pv.mode, pv.animName, sheetKey, pv.frameIdx, flip ? 1 : 0, pv._activePolicy || '', pv.projectiles.length].join('|');
      if (statusKey !== pv._lastStatusKey) {
        pv._lastStatusKey = statusKey;
        statusBar.innerHTML =
          '<span>anim: <strong>' + escapeHtml(pv.animName) + '</strong></span>' +
          '<span>sheet: <strong>' + escapeHtml(sheetKey) + '</strong> (' + fw + '×' + fh + ')</span>' +
          '<span>frame: <strong>' + (pv.frameIdx + 1) + '/' + (def.frames || 1) + '</strong> (' + frameDur + 'ms)</span>' +
          '<span>grid: (' + col + ',' + row + ')</span>' +
          (flip ? '<span style="color:var(--rose-soft);">[MIRROR]</span>' : '') +
          (pv.mode === 'sandbox' ? '<span>policy: <strong>' + escapeHtml(pv._activePolicy || 'auto-lr') + '</strong></span><span>rose: ' + pv.projectiles.length + '</span>' : '');
      }

      if (pv.animName !== pv._lastMetaAnim) {
        pv._lastMetaAnim = pv.animName;
        metaKv.innerHTML =
          '<dt>动画名</dt><dd>' + escapeHtml(pv.animName) + '</dd>' +
          '<dt>显示标签</dt><dd>' + escapeHtml(def.label || pv.animName) + '</dd>' +
          '<dt>图集来源</dt><dd>' + escapeHtml(sMeta.path) + '</dd>' +
          '<dt>单格尺寸</dt><dd>' + fw + ' × ' + fh + '</dd>' +
          '<dt>行列坐标</dt><dd>row ' + row + ', col ' + (def.col || 0) + '..' + ((def.col || 0) + (def.frames || 1) - 1) + '</dd>' +
          '<dt>循环模式</dt><dd>' + (def.loop === false ? '单次播放' : '循环') + '</dd>' +
          '<dt>总时长</dt><dd>' + totalDur + ' ms</dd>' +
          '<dt>标签</dt><dd>' + escapeHtml((def.tags || []).join(', ') || '—') + '</dd>';
      }
    }

    let lastTs = performance.now();
    function tick(now) {
      const dt = Math.min(0.05, Math.max(0, (now - lastTs) / 1000));
      lastTs = now;

      if (pv.visible) {
        if (pv.mode === 'sandbox') {
          stepSandbox(dt);
        }
        const def = getAnimDef(pv.animName);
        if ((pv.playing || pv.mode === 'sandbox') && !(pv.mode === 'sandbox' && pv._holdFrame)) {
          const speed = pv.mode === 'sandbox' ? 1 : pv.speed;
          pv.frameTimerMs += dt * 1000 * speed;
          const dur = getFrameDuration(def, pv.frameIdx);
          if (pv.frameTimerMs >= dur) {
            pv.frameTimerMs -= dur;
            const n = Math.max(1, def.frames || 1);
            if (pv.frameIdx + 1 < n) pv.frameIdx++;
            else pv.frameIdx = def.loop === false && pv.mode === 'inspect' ? n - 1 : 0;
          }
        }
        drawFrame();
      }
      requestAnimationFrame(tick);
    }

    // 控件事件
    sheetSel.addEventListener('change', () => {
      pv.sheetFilter = sheetSel.value;
      populateAnimSelect();
    });
    animSel.addEventListener('change', () => selectAnim(animSel.value, true));
    host.querySelectorAll('[data-quick-anim]').forEach((b) => {
      b.addEventListener('click', () => selectAnim(b.getAttribute('data-quick-anim'), true));
    });
    playBtn.addEventListener('click', () => {
      pv.playing = !pv.playing;
      playBtn.textContent = pv.playing ? '暂停' : '播放';
    });
    document.getElementById('pv-step-btn').addEventListener('click', () => {
      pv.playing = false;
      playBtn.textContent = '播放';
      const def = getAnimDef(pv.animName);
      pv.frameIdx = (pv.frameIdx + 1) % Math.max(1, def.frames || 1);
      pv.frameTimerMs = 0;
      drawFrame();
    });
    mirrorBtn.addEventListener('click', () => {
      pv.mirror = !pv.mirror;
      mirrorBtn.textContent = '镜像: ' + (pv.mirror ? '开' : '关');
      mirrorBtn.classList.toggle('is-active', pv.mirror);
    });
    guideBtn.addEventListener('click', () => {
      pv.showGuide = !pv.showGuide;
      guideBtn.textContent = '辅助线: ' + (pv.showGuide ? '开' : '关');
      guideBtn.classList.toggle('is-active', pv.showGuide);
    });
    speedSel.addEventListener('change', () => {
      pv.speed = Number(speedSel.value || 1);
    });
    bgBtn.addEventListener('click', () => {
      pv.bgIdx = (pv.bgIdx + 1) % bgModes.length;
      stageEl.className = 'canvas-stage ' + bgModes[pv.bgIdx].cls;
      bgBtn.textContent = bgModes[pv.bgIdx].label;
    });

    modeInspectBtn.addEventListener('click', () => setMode('inspect'));
    modeSandboxBtn.addEventListener('click', () => setMode('sandbox'));

    sbBar.addEventListener('click', (e) => {
      const b = e.target.closest('[data-sb-mode]');
      if (!b) return;
      pv.sbMode = b.getAttribute('data-sb-mode');
      sbBar.querySelectorAll('button').forEach((x) => x.classList.toggle('is-active', x === b));
      resetSandboxActor();
      const cur = sandboxModes.find((m) => m.id === pv.sbMode);
      if (cur) sbHintText.textContent = cur.label + '：' + cur.hint;
      canvas.focus();
    });

    // 虚拟按键（鼠标/触摸）
    vpadEl.querySelectorAll('[data-vk]').forEach((btn) => {
      const keyName = btn.getAttribute('data-vk');
      const down = (ev) => {
        ev.preventDefault();
        pv.keys[keyName] = true;
        btn.classList.add('is-down');
      };
      const up = () => {
        pv.keys[keyName] = false;
        btn.classList.remove('is-down');
      };
      btn.addEventListener('pointerdown', down);
      btn.addEventListener('pointerup', up);
      btn.addEventListener('pointerleave', up);
      btn.addEventListener('pointercancel', up);
    });

    // 键盘映射（仅在 sandbox 模式下且非输入框聚焦时响应）
    function mapKey(code) {
      if (code === 'ArrowLeft' || code === 'KeyA') return 'left';
      if (code === 'ArrowRight' || code === 'KeyD') return 'right';
      if (code === 'ArrowUp' || code === 'KeyW') return 'up';
      if (code === 'ArrowDown' || code === 'KeyS') return 'down';
      if (code === 'Space') return 'jump';
      if (code === 'KeyJ' || code === 'KeyZ') return 'attack';
      return null;
    }

    document.addEventListener('keydown', (e) => {
      if (pv.mode !== 'sandbox') return;
      const tag = (e.target && e.target.tagName) || '';
      if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return;
      const k = mapKey(e.code);
      if (!k) return;
      e.preventDefault();
      pv.keys[k] = true;
    });

    document.addEventListener('keyup', (e) => {
      const k = mapKey(e.code);
      if (!k) return;
      pv.keys[k] = false;
    });

    window.addEventListener('blur', () => {
      Object.keys(pv.keys).forEach((k) => { pv.keys[k] = false; });
    });

    // 离屏暂停节省 CPU
    if ('IntersectionObserver' in window) {
      const obs = new IntersectionObserver((entries) => {
        entries.forEach((en) => { pv.visible = en.isIntersecting; });
      }, { threshold: 0.05 });
      obs.observe(canvas);
    }

    populateAnimSelect();
    drawFrame();
    requestAnimationFrame(tick);
  }

  // ---------------------------------------------------------------------------
  // 启动
  // ---------------------------------------------------------------------------
  initTheme();
  initLightbox();
  renderHero();
  renderSection1();
  renderSection2();
  renderSection3();
  renderSection4();
  renderSection5();
  initPreviewer();
  initScrollSpy();
})();
