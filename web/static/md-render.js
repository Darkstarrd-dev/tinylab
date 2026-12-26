// md-render.js
// 共享 Markdown / GFM 表格 / KaTeX 公式 / 代码高亮与复制渲染层。
// 同时兼容浏览器全局 (window.TinyLabMarkdown) 与 CommonJS / Node VM 测试环境。
(function (root, factory) {
  var api = factory(root);
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  }
  if (root) {
    root.TinyLabMarkdown = api;
  }
})(typeof window !== 'undefined' ? window : (typeof globalThis !== 'undefined' ? globalThis : this), function (root) {
  'use strict';

  var MEDIA_PATH_RE = /^\/api\/assistant\/media\/[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;
  var PROTOCOL_REL_RE = /^(?:\/\/|\\\\|\/\\|\\\/)/;
  var ENCODED_TRAVERSAL_RE = /%(?:2e|2f|5c)/i;
  var HL_CACHE_MAX = 256;
  var hlCache = new Map();
  var markedInstance = null;
  var markedSourceRef = null;
  var katexExtRef = null;

  // KaTeX 渲染所需的 MathML / SVG 标签与属性严格白名单。
  // 显式排除 foreignObject/script/iframe/style 以及具 mXSS/引用风险的 annotation-xml/maction/use/symbol/marker/defs。
  var PURIFY_MATH_CONFIG = (function () {
    var mathTags = [
      'math', 'semantics', 'annotation', 'mrow', 'mi', 'mo', 'mn',
      'msup', 'msub', 'msubsup', 'mfrac', 'mtable', 'mtr', 'mtd', 'mtext', 'mspace',
      'menclose', 'mstyle', 'merror', 'msqrt', 'mroot', 'mfenced', 'mover', 'munder',
      'munderover', 'mpadded', 'mphantom', 'maligngroup', 'malignmark',
      'mlongdiv', 'mscarries', 'mscarry', 'msgroup', 'mstack', 'msline', 'msrow',
    ];
    var svgTags = [
      'svg', 'g', 'path', 'line', 'rect', 'circle', 'ellipse', 'polygon',
      'polyline', 'clippath', 'clipPath', 'text', 'tspan', 'title', 'desc',
    ];
    var mathAttrs = [
      'aria-hidden', 'class', 'style', 'encoding', 'stretchy', 'fence', 'separator',
      'movablelimits', 'symmetric', 'maxsize', 'minsize', 'largeop', 'scriptlevel',
      'displaystyle', 'columnalign', 'rowalign', 'columnspacing', 'rowspacing',
      'columnlines', 'rowlines', 'frame', 'framespacing', 'mathbackground', 'mathcolor',
      'notation', 'lspace', 'rspace', 'depth', 'height', 'width', 'voffset', 'role',
      'crossout', 'location', 'form', 'linethickness', 'accent', 'accentunder', 'align',
      'stackalign', 'lquote', 'rquote', 'xref', 'columnspan', 'rowspan', 'bevelled',
      'close', 'open', 'separators', 'selection', 'side', 'decimalpoint', 'shift',
      'position', 'target', 'd', 'viewBox', 'preserveAspectRatio', 'fill', 'stroke',
      'stroke-width', 'stroke-linecap', 'stroke-linejoin', 'transform', 'cx', 'cy',
      'r', 'rx', 'ry', 'x', 'y', 'x1', 'x2', 'y1', 'y2', 'xmlns', 'mathvariant',
      'rel', 'loading', 'alt', 'data-tooltip',
    ];
    return {
      ADD_TAGS: mathTags.concat(svgTags),
      ADD_ATTR: mathAttrs,
      FORBID_TAGS: [
        'script', 'iframe', 'object', 'embed', 'form', 'input', 'textarea',
        'button', 'select', 'option', 'style', 'foreignObject', 'foreignobject',
        'base', 'meta', 'link', 'applet', 'annotation-xml', 'maction', 'use',
        'symbol', 'marker', 'defs',
      ],
      FORBID_ATTR: [
        'onerror', 'onload', 'onclick', 'onmouseover', 'onmouseenter', 'onmouseleave',
        'onfocus', 'onblur', 'onanimationstart', 'ontoggle', 'formaction', 'srcdoc',
        'xlink:href', 'srcset',
      ],
    };
  })();

  // 危险 CSS style 值拦截正则（防止通过内联 style 注入 url() / expression() / javascript: / behavior:）。
  var UNSAFE_STYLE_RE = /url\s*\(|expression\s*\(|@import|javascript\s*:|vbscript\s*:|behavior\s*:|-moz-binding/i;

  // 控制字符剥离正则，避免空白或控制字符混淆 URL 协议。
  var CTRL_CHARS_RE = /[\u0000-\u0020\u007f-\u009f]+/g;

  function escapeHtml(value) {
    if (root && typeof root.escapeHtml === 'function') {
      return root.escapeHtml(value);
    }
    return String(value == null ? '' : value)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function getOrigin() {
    if (root && root.location && root.location.origin && root.location.origin !== 'null') {
      return root.location.origin;
    }
    return 'http://localhost';
  }

  function resolveURLCtor() {
    if (root && typeof root.URL === 'function') return root.URL;
    if (typeof URL === 'function') return URL;
    return null;
  }

  // 严格仅允许 http: / https: 协议；拦截协议相对路径 (//, \\, /\, \/) 及非法/混淆地址，一律降级为 '#'。
  function safeHref(rawHref) {
    var href = rawHref == null ? '' : String(rawHref);
    var cleaned = href.replace(CTRL_CHARS_RE, '');
    if (!cleaned) return '#';
    if (PROTOCOL_REL_RE.test(cleaned)) return '#';
    var lower = cleaned.toLowerCase();
    if (
      lower.indexOf('javascript:') === 0 ||
      lower.indexOf('data:') === 0 ||
      lower.indexOf('vbscript:') === 0 ||
      lower.indexOf('file:') === 0 ||
      lower.indexOf('blob:') === 0
    ) {
      return '#';
    }
    var schemeMatch = /^([a-zA-Z][a-zA-Z0-9+.-]*):/.exec(cleaned);
    if (schemeMatch) {
      var scheme = schemeMatch[1].toLowerCase();
      if (scheme !== 'http' && scheme !== 'https') return '#';
    }
    var URLCtor = resolveURLCtor();
    if (!URLCtor) {
      return schemeMatch ? cleaned : '#';
    }
    try {
      var parsed = new URLCtor(cleaned, getOrigin());
      if (parsed.protocol === 'http:' || parsed.protocol === 'https:') {
        return parsed.href;
      }
    } catch (_) {}
    return '#';
  }

  // 助手/聊天 Markdown 图片白名单：仅放行同源精确 UUID v4 的 /api/assistant/media/{uuid}，禁止查询串、hash 与编码穿越。
  function safeMediaSrc(rawSrc) {
    var src = rawSrc == null ? '' : String(rawSrc);
    var cleaned = src.trim();
    if (!cleaned) return '';
    if (/[\u0000-\u001f\u007f]/.test(cleaned)) return '';
    if (PROTOCOL_REL_RE.test(cleaned)) return '';
    if (cleaned.indexOf('..') >= 0 || ENCODED_TRAVERSAL_RE.test(cleaned)) return '';
    if (cleaned.indexOf('?') >= 0 || cleaned.indexOf('#') >= 0) return '';
    var URLCtor = resolveURLCtor();
    if (!URLCtor) {
      return MEDIA_PATH_RE.test(cleaned) ? cleaned : '';
    }
    try {
      var origin = getOrigin();
      var parsed = new URLCtor(cleaned, origin);
      if (parsed.origin !== origin) return '';
      if (parsed.search !== '' || parsed.hash !== '') return '';
      if (!MEDIA_PATH_RE.test(parsed.pathname)) return '';
      return parsed.pathname;
    } catch (_) {
      return '';
    }
  }

  // 单遍代码保护扫描器：准确跳过闭合与流式未闭合的 ``` / ~~~ 围栏代码块，以及单/多反引号行内代码。
  function transformOutsideCode(text, transformFn) {
    var src = String(text == null ? '' : text);
    if (!src) return '';
    var out = '';
    var buf = '';
    var i = 0;
    var n = src.length;
    var atLineStart = true;
    var inFence = false;
    var fenceChar = '';
    var fenceLen = 0;

    function flushBuf() {
      if (buf) {
        out += transformFn(buf);
        buf = '';
      }
    }

    while (i < n) {
      // 围栏代码块开始/结束检测（行首允许 0-3 个前导空格，支持 ``` 与 ~~~ 且长度 >= 3）
      if (atLineStart) {
        var lineEnd = src.indexOf('\n', i);
        var hasNewline = lineEnd >= 0;
        var nextPos = hasNewline ? lineEnd + 1 : n;
        var line = src.slice(i, nextPos);
        var trimmedStart = line.replace(/^ {0,3}/, '');
        if (!inFence) {
          var openMatch = /^(`{3,}|~{3,})/.exec(trimmedStart);
          if (openMatch) {
            flushBuf();
            inFence = true;
            fenceChar = openMatch[1].charAt(0);
            fenceLen = openMatch[1].length;
            out += line;
            i = nextPos;
            atLineStart = hasNewline;
            continue;
          }
        } else {
          var closeRe = new RegExp('^' + (fenceChar === '`' ? '`' : '~') + '{' + fenceLen + ',}[ \\t]*\\r?\\n?$');
          out += line;
          if (closeRe.test(trimmedStart)) {
            inFence = false;
            fenceChar = '';
            fenceLen = 0;
          }
          i = nextPos;
          atLineStart = hasNewline;
          continue;
        }
      }

      if (inFence) {
        // 未闭合围栏一直吞到文本末尾，确保流式输出中的代码块绝不被改写。
        out += src.slice(i);
        break;
      }

      var ch = src.charAt(i);
      if (ch === '`') {
        var tickEnd = i;
        while (tickEnd < n && src.charAt(tickEnd) === '`') tickEnd++;
        var tickLen = tickEnd - i;
        // 查找完全等长的闭合反引号序列
        var search = tickEnd;
        var foundClose = -1;
        while (search < n) {
          var pos = src.indexOf('`', search);
          if (pos < 0) break;
          var runEnd = pos;
          while (runEnd < n && src.charAt(runEnd) === '`') runEnd++;
          if (runEnd - pos === tickLen) {
            foundClose = runEnd;
            break;
          }
          search = runEnd;
        }
        if (foundClose >= 0) {
          flushBuf();
          var codeSpan = src.slice(i, foundClose);
          out += codeSpan;
          atLineStart = codeSpan.charAt(codeSpan.length - 1) === '\n';
          i = foundClose;
          continue;
        }
        // 未闭合反引号作为普通字符处理，避免吞掉后续合法文本。
        buf += src.slice(i, tickEnd);
        atLineStart = false;
        i = tickEnd;
        continue;
      }

      buf += ch;
      atLineStart = (ch === '\n');
      i++;
    }
    flushBuf();
    return out;
  }

  function escapeBracketsInChunk(chunk) {
    return chunk.replace(/\\\[([\s\S]*?)\\\]|\\\(([\s\S]*?)\\\)/g, function (m, sq, rd) {
      if (sq !== undefined) {
        if (!sq.trim()) return m;
        return '$$' + sq + '$$';
      }
      if (rd !== undefined) {
        if (!rd.trim()) return m;
        return '$' + rd + '$';
      }
      return m;
    });
  }

  // 跳过围栏代码块（含流式未闭合与 ~~~）及单/多反引号行内代码，将 \[...\] 转为 $$...$$、\(...\) 转为 $...$。
  function escapeBrackets(text) {
    return transformOutsideCode(text, escapeBracketsInChunk);
  }

  function normalizeDisplayInChunk(chunk) {
    var out = chunk.replace(/\$\$([^\n$]+?)\$\$/g, function (_, inner) {
      return '\n$$\n' + inner.trim() + '\n$$\n';
    });
    out = out.replace(/\$\$(?!\n)([\s\S]*?)\$\$/g, function (_, inner) {
      return '\n$$\n' + inner.trim() + '\n$$\n';
    });
    return out;
  }

  // 跳过围栏代码块（含流式未闭合与 ~~~）及单/多反引号行内代码，规范化块级 $$...$$。
  function normalizeDisplayMath(text) {
    var src = String(text == null ? '' : text);
    if (!src || src.indexOf('$$') < 0) return src;
    return transformOutsideCode(src, normalizeDisplayInChunk);
  }

  // 兼容 Playground 的裸 HTML 文档自动包裹为 ```html 代码块逻辑。
  function tryWrapHtmlCode(text) {
    var src = String(text == null ? '' : text);
    if (src.indexOf('```') >= 0) return src;
    src = src.replace(/([`]*?)(\w*?)([\n\r]*?)(<!DOCTYPE html)/g, function (m, qs, lang, nl, dt) {
      return qs ? m : '\n```html\n' + dt;
    });
    src = src.replace(/(<\/body>)([\r\n\s]*?)(<\/html>)([\n\r]*)([`]*)([\n\r]*?)/g, function (m, b, sp, h, nl, qe) {
      return qe ? m : b + sp + h + '\n```\n';
    });
    return src;
  }

  // 安全纯转义基础渲染（无 DOMPurify / 无 marked / 解析异常时的零 XSS 兜底降级）。
  function renderFallback(text) {
    var raw = String(text == null ? '' : text).replace(/\r\n?/g, '\n');
    if (!raw) return '';
    var sentinel = '\u0000TLMD_' + Math.random().toString(36).slice(2) + '_';
    while (raw.indexOf(sentinel) >= 0) {
      sentinel += 'X';
    }
    var blocks = [];
    var escaped = raw.replace(/```([\w-]*)\n([\s\S]*?)```/g, function (_, lang, code) {
      var idx = blocks.length;
      blocks.push('<pre><code' + (lang ? ' class="lang-' + escapeHtml(lang) + '"' : '') + '>' + escapeHtml(code) + '</code></pre>');
      return sentinel + idx + '\u0000';
    });
    var inlines = [];
    escaped = escaped.replace(/`([^`\n]+)`/g, function (_, code) {
      var idx = inlines.length;
      inlines.push('<code>' + escapeHtml(code) + '</code>');
      return sentinel + 'I' + idx + '\u0000';
    });
    escaped = escapeHtml(escaped);
    escaped = escaped.replace(/\*\*([^*\n]+)\*\*/g, '<strong>$1</strong>');
    escaped = escaped.replace(/\n/g, '<br>');
    escaped = escaped.replace(new RegExp(sentinel + 'I(\\d+)\\u0000', 'g'), function (_, i) {
      return inlines[Number(i)] || '';
    });
    escaped = escaped.replace(new RegExp(sentinel + '(\\d+)\\u0000', 'g'), function (_, i) {
      return blocks[Number(i)] || '';
    });
    return escaped;
  }

  function resolveMarkedLib(opts) {
    if (opts && opts.marked) return opts.marked;
    if (root && root.marked) return root.marked;
    if (typeof marked !== 'undefined') return marked;
    return null;
  }

  function resolveMarkedKatex(opts) {
    if (opts && opts.markedKatex) return opts.markedKatex;
    if (root && root.markedKatex) return root.markedKatex;
    if (typeof markedKatex !== 'undefined') return markedKatex;
    return null;
  }

  function resolveDOMPurify(opts) {
    if (opts && opts.DOMPurify !== undefined) return opts.DOMPurify;
    if (root && root.DOMPurify) return root.DOMPurify;
    if (typeof DOMPurify !== 'undefined') return DOMPurify;
    return null;
  }

  function resolveHljs(opts) {
    if (opts && opts.hljs !== undefined) return opts.hljs;
    if (root && root.hljs) return root.hljs;
    if (typeof hljs !== 'undefined') return hljs;
    return null;
  }

  // 局部属性清洗 Hook：严禁永久挂在全局 window.DOMPurify 上造成跨模块副作用。
  function sanitizeAttributeHook(_node, data) {
    if (!data || !data.attrName) return;
    var name = String(data.attrName).toLowerCase();
    if (name.indexOf('on') === 0) {
      data.keepAttr = false;
      return;
    }
    if (name === 'style' && UNSAFE_STYLE_RE.test(String(data.attrValue || ''))) {
      data.keepAttr = false;
      return;
    }
    if (name === 'href') {
      data.attrValue = safeHref(data.attrValue);
    }
  }

  function sanitizeWithScopedHook(purify, html) {
    var hasHookAPI = typeof purify.addHook === 'function';
    if (hasHookAPI) {
      purify.addHook('uponSanitizeAttribute', sanitizeAttributeHook);
    }
    try {
      return purify.sanitize(html, PURIFY_MATH_CONFIG);
    } finally {
      if (hasHookAPI && typeof purify.removeHook === 'function') {
        purify.removeHook('uponSanitizeAttribute', sanitizeAttributeHook);
      }
    }
  }

  function getMarkedInstance(markedLib, katexExt) {
    if (markedInstance && markedSourceRef === markedLib && katexExtRef === katexExt) {
      return markedInstance;
    }
    var inst = (typeof markedLib.Marked === 'function') ? new markedLib.Marked() : markedLib;
    if (typeof katexExt === 'function') {
      try {
        // nonStandard: false 确保 "Price is $100 and $200" 等美元金额不被误识别为数学公式。
        inst.use(katexExt({ throwOnError: false, nonStandard: false }));
      } catch (_) {}
    }
    inst.use({
      renderer: {
        // 彻底禁用原生 raw HTML，所有原始 HTML token 一律转义显示。
        html: function (tokenOrRaw) {
          var raw = (tokenOrRaw && typeof tokenOrRaw === 'object')
            ? (tokenOrRaw.raw != null ? tokenOrRaw.raw : tokenOrRaw.text)
            : tokenOrRaw;
          return escapeHtml(raw);
        },
        // 兼容 marked@18 单 token 签名与旧版 (href, title, text) 三参签名。
        link: function (tokenOrHref, oldTitle, oldText) {
          var token = (tokenOrHref && typeof tokenOrHref === 'object') ? tokenOrHref : null;
          var href = token ? token.href : tokenOrHref;
          var title = token ? token.title : oldTitle;
          var text = token ? token.text : oldText;
          var safe = safeHref(href);
          var label = '';
          if (token && this.parser && typeof this.parser.parseInline === 'function' && token.tokens) {
            label = this.parser.parseInline(token.tokens);
          } else {
            label = escapeHtml(text || href || safe);
          }
          var out = '<a href="' + escapeHtml(safe) + '" target="_blank" rel="noopener noreferrer"';
          if (title) out += ' data-tooltip="' + escapeHtml(title) + '"';
          out += '>' + (label || escapeHtml(safe)) + '</a>';
          return out;
        },
        // 仅放行同源精确 UUID v4 /api/assistant/media/{uuid} 图片；外链图片降级为安全文本或外链占位。
        image: function (tokenOrHref, oldTitle, oldText) {
          var token = (tokenOrHref && typeof tokenOrHref === 'object') ? tokenOrHref : null;
          var src = token ? token.href : tokenOrHref;
          var alt = token ? (token.text || '') : (oldText || '');
          var title = token ? (token.title || '') : (oldTitle || '');
          var mediaSrc = safeMediaSrc(src);
          if (mediaSrc) {
            var img = '<img src="' + escapeHtml(mediaSrc) + '" alt="' + escapeHtml(alt) + '" class="tl-md-img" loading="lazy"';
            if (title) img += ' title="' + escapeHtml(title) + '"';
            return img + '>';
          }
          var label = alt || String(src || 'image');
          var link = safeHref(src);
          if (link !== '#') {
            return '<a href="' + escapeHtml(link) + '" target="_blank" rel="noopener noreferrer" class="tl-md-ext-img">[Image: ' + escapeHtml(label) + ']</a>';
          }
          return escapeHtml('[Image: ' + label + ']');
        },
      },
    });
    markedInstance = inst;
    markedSourceRef = markedLib;
    katexExtRef = katexExt;
    return inst;
  }

  // 主渲染入口：必须同时存在 marked 与 DOMPurify 才启用富文本渲染，否则安全降级为 renderFallback。
  function render(text, opts) {
    if (text == null || text === '') return '';
    var raw = String(text);
    var options = opts || {};
    var markedLib = resolveMarkedLib(options);
    var purify = resolveDOMPurify(options);

    // 安全降级红线：缺少 DOMPurify 时严禁返回未清洗的 marked HTML。
    if (!markedLib || typeof markedLib.parse !== 'function' || !purify || typeof purify.sanitize !== 'function') {
      return renderFallback(raw);
    }

    try {
      var katexExt = resolveMarkedKatex(options);
      var inst = getMarkedInstance(markedLib, katexExt);
      var pre = options.wrapHtmlCode ? tryWrapHtmlCode(raw) : raw;
      pre = escapeBrackets(pre);
      pre = normalizeDisplayMath(pre);
      var html = inst.parse(pre, { breaks: true, gfm: true });
      return sanitizeWithScopedHook(purify, html);
    } catch (_) {
      return renderFallback(raw);
    }
  }

  // FNV-1a 32-bit 哈希，用于缓存代码块高亮结果，避免流式重绘闪烁。
  function fnv1a(str) {
    var h = 0x811c9dc5;
    var s = String(str || '');
    for (var i = 0; i < s.length; i++) {
      h ^= s.charCodeAt(i);
      h = Math.imul(h, 0x01000193);
    }
    return (h >>> 0).toString(36) + ':' + s.length;
  }

  function lruGet(key) {
    if (!hlCache.has(key)) return undefined;
    var val = hlCache.get(key);
    hlCache.delete(key);
    hlCache.set(key, val);
    return val;
  }

  function lruSet(key, val) {
    if (hlCache.has(key)) hlCache.delete(key);
    hlCache.set(key, val);
    if (hlCache.size > HL_CACHE_MAX) {
      var oldest = hlCache.keys().next().value;
      hlCache.delete(oldest);
    }
  }

  function extractCodeLang(codeEl) {
    if (!codeEl || !codeEl.className) return '';
    var m = /(?:^|\s)(?:language|lang)-([\w+-]+)/.exec(String(codeEl.className));
    return m ? m[1].toLowerCase() : '';
  }

  // 对容器内代码块执行缓存高亮、外包 .tl-code-block 并挂载复制按钮；对表格外包 .tl-table-wrap。
  function highlightAndDecorate(container, opts) {
    if (!container || typeof container.querySelectorAll !== 'function') return;
    var options = opts || {};
    var hl = resolveHljs(options);
    var copyLabel = options.copyLabel || 'Copy';
    var doc = container.ownerDocument || (typeof document !== 'undefined' ? document : null);

    var pres = container.querySelectorAll('pre');
    for (var i = 0; i < pres.length; i++) {
      var pre = pres[i];
      if (!pre || (pre.classList && pre.classList.contains('pet-chat-json'))) continue;

      var codeEl = typeof pre.querySelector === 'function' ? pre.querySelector('code') : null;
      if (codeEl) {
        var lang = extractCodeLang(codeEl);
        var src = codeEl.textContent || '';
        var hashKey = lang + '|' + fnv1a(src);
        var prevKey = codeEl.getAttribute ? codeEl.getAttribute('data-tl-hl-key') : (codeEl.dataset ? codeEl.dataset.tlHlKey : '');
        if (prevKey !== hashKey) {
          var cached = lruGet(hashKey);
          if (cached !== undefined) {
            codeEl.innerHTML = cached;
            if (codeEl.classList && !codeEl.classList.contains('hljs')) codeEl.classList.add('hljs');
          } else if (hl && typeof hl.highlightElement === 'function') {
            try {
              hl.highlightElement(codeEl);
              lruSet(hashKey, codeEl.innerHTML);
            } catch (_) {}
          }
          if (codeEl.setAttribute) codeEl.setAttribute('data-tl-hl-key', hashKey);
        }
      }

      // 幂等包裹 .tl-code-block 与右上角 .tl-code-copy 按钮
      var parent = pre.parentNode;
      var alreadyWrapped = parent && parent.classList && parent.classList.contains('tl-code-block');
      if (!alreadyWrapped && doc && typeof doc.createElement === 'function' && parent && typeof parent.insertBefore === 'function') {
        var wrap = doc.createElement('div');
        wrap.className = 'tl-code-block';
        parent.insertBefore(wrap, pre);
        wrap.appendChild(pre);

        var btn = doc.createElement('button');
        btn.type = 'button';
        btn.className = 'tl-code-copy';
        btn.setAttribute('data-tl-copy-code', '1');
        btn.setAttribute('aria-label', copyLabel);
        btn.textContent = copyLabel;
        wrap.appendChild(btn);
      }
    }

    var tables = container.querySelectorAll('table');
    for (var j = 0; j < tables.length; j++) {
      var tbl = tables[j];
      if (!tbl) continue;
      var tParent = tbl.parentNode;
      var tWrapped = tParent && tParent.classList && tParent.classList.contains('tl-table-wrap');
      if (!tWrapped && doc && typeof doc.createElement === 'function' && tParent && typeof tParent.insertBefore === 'function') {
        var tw = doc.createElement('div');
        tw.className = 'tl-table-wrap';
        tParent.insertBefore(tw, tbl);
        tw.appendChild(tbl);
      }
    }
  }

  return {
    PURIFY_MATH_CONFIG: PURIFY_MATH_CONFIG,
    escapeHtml: escapeHtml,
    safeHref: safeHref,
    safeMediaSrc: safeMediaSrc,
    escapeBrackets: escapeBrackets,
    normalizeDisplayMath: normalizeDisplayMath,
    tryWrapHtmlCode: tryWrapHtmlCode,
    renderFallback: renderFallback,
    render: render,
    highlightAndDecorate: highlightAndDecorate,
    fnv1a: fnv1a,
    clearHighlightCache: function () { hlCache.clear(); },
  };
});
