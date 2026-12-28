// Desktop Pet 公共模型解析与叠层选择器（供设置面板及后续 Wave 2 对话窗共用）
(function (root, factory) {
  var api = factory();
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  }
  if (root) {
    root.petFilterTextModels = api.petFilterTextModels;
    root.petResolveModel = api.petResolveModel;
    root.openPetModelPicker = api.openPetModelPicker;
    root.PetModelPicker = api;
  }
})(typeof window !== 'undefined' ? window : (typeof globalThis !== 'undefined' ? globalThis : this), function () {
  'use strict';

  var LOCAL_ENGINE_PROVIDER_ID = 'local-engine';

  function tr(key, fallback, args) {
    if (typeof t === 'function') {
      var val = args ? t(key, args) : t(key);
      if (val && val !== key) return val;
    }
    var out = fallback;
    if (Array.isArray(args)) {
      args.forEach(function (a, i) {
        out = out.replace('{' + i + '}', String(a == null ? '' : a));
      });
    }
    return out;
  }

  function esc(str) {
    return String(str == null ? '' : str)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function normalizeModelsList(raw) {
    if (Array.isArray(raw)) return raw;
    if (raw && Array.isArray(raw.models)) return raw.models;
    return [];
  }

  function normalizeQuickSlotsList(raw) {
    if (Array.isArray(raw)) return raw;
    if (raw && Array.isArray(raw.quickslots)) return raw.quickslots;
    return [];
  }

  function resolveQuickSlotModel(qs) {
    if (!qs || qs.disabled) return '';
    var models = Array.isArray(qs.models) ? qs.models : [];
    if (!models.length) return '';
    var disabledSet = {};
    if (Array.isArray(qs.disabledModels)) {
      qs.disabledModels.forEach(function (m) { disabledSet[String(m)] = true; });
    }
    var idx = typeof qs.selectedIndex === 'number' ? qs.selectedIndex : 0;
    if (idx >= 0 && idx < models.length) {
      var picked = String(models[idx] || '').trim();
      if (picked && !disabledSet[picked]) return picked;
    }
    for (var i = 0; i < models.length; i++) {
      var candidate = String(models[i] || '').trim();
      if (candidate && !disabledSet[candidate]) return candidate;
    }
    return '';
  }

  // petFilterTextModels 过滤掉 kind === 'image' 与 kind === 'embedding' 的非文本对话模型
  function petFilterTextModels(models) {
    var list = normalizeModelsList(models);
    return list.filter(function (m) {
      if (!m || typeof m !== 'object') return false;
      var id = String(m.id || '').trim();
      if (!id) return false;
      var kind = String(m.kind || '').trim().toLowerCase();
      if (kind === 'image' || kind === 'embedding') return false;
      return true;
    });
  }

  function collectActiveQuickSlotModels(quickslots, textModelIdSet, activeQuickSlotId) {
    var qsList = normalizeQuickSlotsList(quickslots)
      .filter(function (qs) { return qs && !qs.disabled; })
      .slice()
      .sort(function (a, b) { return (a.order || 0) - (b.order || 0); });

    // 若指定了当前激活 QuickSlot（对齐 qsGetActiveModel），优先排在最前
    if (activeQuickSlotId) {
      qsList.sort(function (a, b) {
        var aAct = a.id === activeQuickSlotId ? -1 : 0;
        var bAct = b.id === activeQuickSlotId ? -1 : 0;
        if (aAct !== bAct) return aAct - bAct;
        return (a.order || 0) - (b.order || 0);
      });
    }

    var results = [];
    var seen = {};
    qsList.forEach(function (qs) {
      var m = resolveQuickSlotModel(qs);
      if (!m) return;
      // 若有完整模型清单，排除明确的 image/embedding 模型；清单为空时保留供校验
      if (textModelIdSet && textModelIdSet.hasNonText && textModelIdSet.nonText[m]) return;
      if (textModelIdSet && textModelIdSet.hasModels && !textModelIdSet.text[m] && textModelIdSet.nonText[m]) return;
      results.push({
        id: m,
        quickslotId: qs.id || '',
        quickslotName: qs.name || ('QS ' + (qs.order || '')),
        order: qs.order || 0,
      });
      seen[m] = true;
    });
    return { items: results, seen: seen };
  }

  // petResolveModel 实现三级回退：
  //   1. 显式 preferredModel 非空且在活跃文本模型 / Combo / LocalEngine / QuickSlot 列表中
  //   2. 否则取活跃文本 QuickSlot
  //   3. 否则取第一个可用文本模型
  //   全空则返回 { model: '', source: 'none', invalidConfigured: !!preferred }
  function petResolveModel(preferredModel, modelsList, quickslots, opts) {
    var preferred = String(preferredModel == null ? '' : preferredModel).trim();
    var allModels = normalizeModelsList(modelsList);
    var textModels = petFilterTextModels(allModels);

    var textSet = {};
    var nonTextSet = {};
    var hasNonText = false;
    allModels.forEach(function (m) {
      if (!m || !m.id) return;
      var k = String(m.kind || '').trim().toLowerCase();
      if (k === 'image' || k === 'embedding') {
        nonTextSet[m.id] = true;
        hasNonText = true;
      }
    });
    textModels.forEach(function (m) {
      textSet[m.id] = true;
    });

    var activeQSId = (opts && opts.activeQuickSlotId) || '';
    if (!activeQSId && typeof window !== 'undefined' && typeof window._qsActiveId === 'string') {
      activeQSId = window._qsActiveId;
    }
    var qsInfo = collectActiveQuickSlotModels(quickslots, {
      hasModels: allModels.length > 0,
      hasNonText: hasNonText,
      text: textSet,
      nonText: nonTextSet,
    }, activeQSId);

    // 1. 显式配置优先（需命中活跃文本模型/Combo/LocalEngine 或有效文本 QuickSlot）
    if (preferred) {
      if (textSet[preferred] || (qsInfo.seen[preferred] && !nonTextSet[preferred])) {
        return {
          model: preferred,
          source: 'configured',
          invalidConfigured: false,
        };
      }
    }

    // 2. 活跃文本 QuickSlot
    for (var i = 0; i < qsInfo.items.length; i++) {
      var qm = qsInfo.items[i].id;
      if (allModels.length === 0 || textSet[qm] || !nonTextSet[qm]) {
        return {
          model: qm,
          source: 'quickslot',
          quickslotName: qsInfo.items[i].quickslotName,
          invalidConfigured: !!preferred,
        };
      }
    }

    // 3. 第一个可用文本模型
    if (textModels.length > 0) {
      return {
        model: textModels[0].id,
        source: 'fallback',
        invalidConfigured: !!preferred,
      };
    }

    return {
      model: '',
      source: 'none',
      invalidConfigured: !!preferred,
    };
  }

  function buildPickerGroups(modelsList, quickslots, activeQuickSlotId) {
    var allModels = normalizeModelsList(modelsList);
    var textModels = petFilterTextModels(allModels);
    var textSet = {};
    var nonTextSet = {};
    var hasNonText = false;
    allModels.forEach(function (m) {
      if (!m || !m.id) return;
      var k = String(m.kind || '').trim().toLowerCase();
      if (k === 'image' || k === 'embedding') {
        nonTextSet[m.id] = true;
        hasNonText = true;
      }
    });
    textModels.forEach(function (m) { textSet[m.id] = true; });

    var groups = [];

    // QuickSlots 组
    var qsInfo = collectActiveQuickSlotModels(quickslots, {
      hasModels: allModels.length > 0,
      hasNonText: hasNonText,
      text: textSet,
      nonText: nonTextSet,
    }, activeQuickSlotId);
    if (qsInfo.items.length > 0) {
      groups.push({
        key: 'quickslots',
        label: tr('petPickerGroupQuickSlots', 'QuickSlots'),
        items: qsInfo.items.map(function (q) {
          return {
            value: q.id,
            label: q.quickslotName + ' · ' + q.id,
            sub: q.id,
            search: (q.quickslotName + ' ' + q.id + ' quickslot').toLowerCase(),
          };
        }),
      });
    }

    // Combos / Local Engine / Providers 分组
    var comboItems = [];
    var localItems = [];
    var providerMap = {};
    var providerOrder = [];

    textModels.forEach(function (m) {
      var id = String(m.id || '').trim();
      var note = String(m.note || '').trim();
      var subParts = [];
      if (m.realModelId && m.realModelId !== id) subParts.push(m.realModelId);
      if (note) subParts.push(note);
      var item = {
        value: id,
        label: id,
        sub: subParts.join(' · '),
        search: (id + ' ' + (m.provider || '') + ' ' + (m.realModelId || '') + ' ' + note).toLowerCase(),
      };
      if (m.type === 'combo') {
        item.sub = m.provider ? ('strategy: ' + m.provider) : '';
        comboItems.push(item);
      } else if (m.providerId === LOCAL_ENGINE_PROVIDER_ID) {
        localItems.push(item);
      } else {
        var provName = String(m.provider || m.providerId || 'Provider');
        if (!providerMap[provName]) {
          providerMap[provName] = [];
          providerOrder.push(provName);
        }
        providerMap[provName].push(item);
      }
    });

    if (comboItems.length > 0) {
      groups.push({
        key: 'combos',
        label: tr('petPickerGroupCombos', 'Combos'),
        items: comboItems,
      });
    }
    if (localItems.length > 0) {
      groups.push({
        key: 'local-engine',
        label: tr('petPickerGroupLocalEngine', 'Local Engine'),
        items: localItems,
      });
    }
    providerOrder.forEach(function (provName) {
      groups.push({
        key: 'provider:' + provName,
        label: provName,
        items: providerMap[provName],
      });
    });

    return groups;
  }

  function closeExistingOverlay() {
    if (typeof document === 'undefined') return;
    var existing = document.querySelector('.pet-model-picker-overlay');
    if (existing && existing.parentNode) {
      if (typeof existing.__cleanup === 'function') existing.__cleanup();
      existing.parentNode.removeChild(existing);
    }
  }

  // openPetModelPicker 挂载为独立高优先级 overlay（z-index 高于 #modal-overlay，
  // 严格低于 #login-overlay / #harness-approval-layer / #native-picker-blocker）
  function openPetModelPicker(opts) {
    if (typeof document === 'undefined') return null;
    opts = opts || {};
    var currentModel = String(opts.currentModel == null ? '' : opts.currentModel).trim();
    var models = opts.models || [];
    var quickslots = opts.quickslots || [];
    var isLoading = !!opts.loading;
    var onRetry = typeof opts.onRetry === 'function' ? opts.onRetry : null;
    var onSelect = typeof opts.onSelect === 'function' ? opts.onSelect : function () {};

    closeExistingOverlay();

    var overlay = document.createElement('div');
    overlay.className = 'pet-model-picker-overlay';
    overlay.setAttribute('role', 'dialog');
    overlay.setAttribute('aria-modal', 'true');
    overlay.setAttribute('aria-label', tr('petModelPickerTitle', 'Select Pet Chat Model'));

    var panel = document.createElement('div');
    panel.className = 'pet-model-picker-panel';

    var header = document.createElement('div');
    header.className = 'pet-model-picker-header';
    header.innerHTML =
      '<span class="pet-model-picker-title">' + esc(tr('petModelPickerTitle', 'Select Default Chat Model')) + '</span>' +
      '<button type="button" class="pet-model-picker-close" aria-label="Close">&times;</button>';

    var searchWrap = document.createElement('div');
    searchWrap.className = 'pet-model-picker-search-wrap';
    var searchInput = document.createElement('input');
    searchInput.type = 'text';
    searchInput.className = 'pet-model-picker-search';
    searchInput.placeholder = tr('petModelPickerSearchPlaceholder', 'Filter models...');
    searchWrap.appendChild(searchInput);

    var listEl = document.createElement('div');
    listEl.className = 'pet-model-picker-list';

    panel.appendChild(header);
    panel.appendChild(searchWrap);
    panel.appendChild(listEl);
    overlay.appendChild(panel);
    document.body.appendChild(overlay);

    var resolved = petResolveModel('', models, quickslots, { activeQuickSlotId: opts.activeQuickSlotId });
    var groups = buildPickerGroups(models, quickslots, opts.activeQuickSlotId);
    var flatOptions = [];
    var activeIdx = 0;

    function destroy() {
      document.removeEventListener('keydown', onKeyDown, true);
      if (overlay.parentNode) overlay.parentNode.removeChild(overlay);
    }
    overlay.__cleanup = destroy;

    function pick(val) {
      destroy();
      onSelect(val);
    }

    function updateHighlight() {
      var btns = listEl.querySelectorAll('.pet-model-picker-item');
      for (var i = 0; i < btns.length; i++) {
        var isAct = i === activeIdx;
        btns[i].classList.toggle('is-active', isAct);
        if (isAct && typeof btns[i].scrollIntoView === 'function') {
          btns[i].scrollIntoView({ block: 'nearest' });
        }
      }
    }

    function render(keyword) {
      var q = String(keyword || '').trim().toLowerCase();
      listEl.textContent = '';
      flatOptions = [];

      // 顶项：自动跟随（Auto）
      var autoSub = resolved.model
        ? tr('petModelAutoCurrent', 'Current: {0}', [resolved.model])
        : tr('petModelNoneAvailable', 'No available text model');
      var autoSearch = ('auto follow automatic default ' + resolved.model).toLowerCase();
      if (!q || autoSearch.indexOf(q) >= 0) {
        var autoBtn = document.createElement('button');
        autoBtn.type = 'button';
        autoBtn.className = 'pet-model-picker-item pet-model-picker-auto' + (currentModel === '' ? ' is-selected' : '');
        autoBtn.dataset.value = '';
        autoBtn.innerHTML =
          '<span class="pet-model-picker-item-main">' + esc(tr('petModelAutoOption', 'Auto Follow (Default)')) + '</span>' +
          '<span class="pet-model-picker-item-sub">' + esc(autoSub) + '</span>';
        var autoIdx = flatOptions.length;
        autoBtn.addEventListener('mouseenter', function () { activeIdx = autoIdx; updateHighlight(); });
        autoBtn.addEventListener('click', function () { pick(''); });
        flatOptions.push('');
        listEl.appendChild(autoBtn);
      }

      var totalMatches = flatOptions.length;
      groups.forEach(function (g) {
        var matched = g.items.filter(function (it) {
          return !q || it.search.indexOf(q) >= 0 || g.label.toLowerCase().indexOf(q) >= 0;
        });
        if (!matched.length) return;
        var gHeader = document.createElement('div');
        gHeader.className = 'pet-model-picker-group-title';
        gHeader.textContent = g.label;
        listEl.appendChild(gHeader);

        matched.forEach(function (it) {
          var btn = document.createElement('button');
          btn.type = 'button';
          btn.className = 'pet-model-picker-item' + (currentModel === it.value ? ' is-selected' : '');
          btn.dataset.value = it.value;
          var html = '<span class="pet-model-picker-item-main">' + esc(it.label) + '</span>';
          if (it.sub) {
            html += '<span class="pet-model-picker-item-sub">' + esc(it.sub) + '</span>';
          }
          btn.innerHTML = html;
          var idx = flatOptions.length;
          btn.addEventListener('mouseenter', function () { activeIdx = idx; updateHighlight(); });
          btn.addEventListener('click', function () { pick(it.value); });
          flatOptions.push(it.value);
          totalMatches++;
          listEl.appendChild(btn);
        });
      });

      if (isLoading && groups.length === 0) {
        var loadingEl = document.createElement('div');
        loadingEl.className = 'pet-model-picker-empty';
        loadingEl.textContent = tr('loading', 'Loading models...');
        listEl.appendChild(loadingEl);
      } else if (!isLoading && groups.length === 0 && onRetry) {
        var retryWrap = document.createElement('div');
        retryWrap.className = 'pet-model-picker-empty';
        var retryBtn = document.createElement('button');
        retryBtn.type = 'button';
        retryBtn.className = 'btn btn-sm btn-ghost';
        retryBtn.textContent = tr('retry', 'Retry loading models');
        retryBtn.addEventListener('click', function () {
          isLoading = true;
          render(searchInput.value);
          onRetry();
        });
        retryWrap.appendChild(retryBtn);
        listEl.appendChild(retryWrap);
      }

      if (totalMatches === 0) {
        var empty = document.createElement('div');
        empty.className = 'pet-model-picker-empty';
        empty.textContent = tr('petModelPickerNoMatch', 'No matching text models');
        listEl.appendChild(empty);
        activeIdx = -1;
      } else {
        var curIdx = flatOptions.indexOf(currentModel);
        activeIdx = curIdx >= 0 ? curIdx : 0;
        updateHighlight();
      }
    }

    function update(nextOpts) {
      if (!overlay.parentNode) return;
      nextOpts = nextOpts || {};
      if (nextOpts.models !== undefined) models = nextOpts.models || [];
      if (nextOpts.quickslots !== undefined) quickslots = nextOpts.quickslots || [];
      if (nextOpts.loading !== undefined) isLoading = !!nextOpts.loading;
      resolved = petResolveModel('', models, quickslots, { activeQuickSlotId: opts.activeQuickSlotId });
      groups = buildPickerGroups(models, quickslots, opts.activeQuickSlotId);
      render(searchInput.value);
    }

    function onKeyDown(e) {
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        destroy();
        return;
      }
      if (!flatOptions.length) return;
      if (e.key === 'ArrowDown') {
        e.preventDefault();
        e.stopPropagation();
        activeIdx = (activeIdx + 1) % flatOptions.length;
        updateHighlight();
      } else if (e.key === 'ArrowUp') {
        e.preventDefault();
        e.stopPropagation();
        activeIdx = (activeIdx - 1 + flatOptions.length) % flatOptions.length;
        updateHighlight();
      } else if (e.key === 'Enter' && activeIdx >= 0 && activeIdx < flatOptions.length) {
        e.preventDefault();
        e.stopPropagation();
        pick(flatOptions[activeIdx]);
      }
    }

    searchInput.addEventListener('input', function () { render(searchInput.value); });
    header.querySelector('.pet-model-picker-close').addEventListener('click', destroy);
    overlay.addEventListener('click', function (e) {
      if (e.target === overlay) destroy();
    });
    document.addEventListener('keydown', onKeyDown, true);

    render('');
    if (typeof requestAnimationFrame === 'function') {
      requestAnimationFrame(function () {
        overlay.classList.add('show');
        searchInput.focus();
      });
    } else {
      overlay.classList.add('show');
      searchInput.focus();
    }

    return {
      overlay: overlay,
      close: destroy,
      filter: render,
      update: update,
      getOptions: function () { return flatOptions.slice(); },
    };
  }

  return {
    petFilterTextModels: petFilterTextModels,
    petResolveModel: petResolveModel,
    openPetModelPicker: openPetModelPicker,
    buildPickerGroups: buildPickerGroups,
  };
});
