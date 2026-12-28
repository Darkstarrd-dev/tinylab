// gallery-tree.js — Gallery directory tree, navigation, thumbnails, and image render.

'use strict';

// ---------- directory tree & folder navigation helpers -------------
function getDirPath(itemPath) {
  if (!itemPath) return 'Root';
  var parts = itemPath.split('/');
  if (parts.length <= 1) return 'Root';
  parts.pop();
  return parts.join('/') || 'Root';
}

function updateDirStructure() {
  galleryState.dirMap = {};
  galleryState.dirPathList = [];
  for (var i = 0; i < galleryState.items.length; i++) {
    var item = galleryState.items[i];
    var dir = getDirPath(item.path);
    if (!galleryState.dirMap[dir]) {
      galleryState.dirMap[dir] = [];
      galleryState.dirPathList.push(dir);
    }
    galleryState.dirMap[dir].push(i);
  }
  renderTreePanel('image');
}

// ---------- tree multi-selection (batch delete) -------------------
// Ctrl+click toggles a node, Shift+click selects the dirPathList range from
// the anchor node, plain click with an active selection clears it. Selected
// nodes render a ☑/☐ prefix (same markup as the AI Review select mode).

function clearTreeSelection() {
  resetTreeSelection();
  renderTreePanel('image');
}

function toggleTreeSelectionNode(dir) {
  var sel = galleryState.treeSel;
  var pos = sel.nodes.indexOf(dir);
  if (pos >= 0) sel.nodes.splice(pos, 1);
  else sel.nodes.push(dir);
  sel.anchor = dir;
  renderTreePanel('image');
}

function rangeTreeSelectionNodes(dir) {
  var sel = galleryState.treeSel;
  var list = galleryState.dirPathList;
  var anchor = sel.anchor;
  if ((anchor === null || anchor === undefined) && galleryState.curDirPath) anchor = galleryState.curDirPath;
  var ai = list.indexOf(anchor);
  if (ai < 0 && anchor === 'Root') ai = list.indexOf('');
  var bi = list.indexOf(dir);
  if (bi < 0 && dir === 'Root') bi = list.indexOf('');
  if (ai < 0 || bi < 0) {
    sel.nodes = [dir];
    sel.anchor = dir;
    renderTreePanel('image');
    return;
  }
  var lo = Math.min(ai, bi);
  var hi = Math.max(ai, bi);
  sel.nodes = [];
  for (var i = lo; i <= hi; i++) sel.nodes.push(list[i]);
  renderTreePanel('image');
}

// itemsUnderTreeNode enumerates the items of a tree node's whole subtree
// ('' = Root node → every item).
function itemsUnderTreeNode(dir) {
  if (dir === '') return galleryState.items.slice();
  return galleryState.items.filter(function(it) {
    var d = getDirPath(it.path);
    if (d === 'Root') return false;
    return d === dir || d.indexOf(dir + '/') === 0;
  });
}

function toggleTreePanel() {
  // In split mode, detect which pane actually has DOM focus (via Tab or
  // button clicks) and sync galleryState.focus before toggling. This
  // prevents the "press T twice" issue where the logical focus lags
  // behind the DOM focus.
  if (galleryState.viewMode === 'split') {
    var ae = document.activeElement;
    if (ae) {
      var vidPane = document.getElementById('gallery-pane-video');
      var imgPane = document.getElementById('gallery-pane-image');
      if (vidPane && vidPane.contains(ae) && galleryState.focus !== 'video') {
        galleryState.focus = 'video';
        updateFocusUIOnly();
      } else if (imgPane && imgPane.contains(ae) && galleryState.focus !== 'image') {
        galleryState.focus = 'image';
        updateFocusUIOnly();
      }
    }
  }
  galleryState.treeOpen = !galleryState.treeOpen;
  var isVidActive = (galleryState.viewMode === 'split') ? (galleryState.focus === 'video') : (galleryState.mediaType === 'video');
  var activeTreeId = isVidActive ? 'gallery-video-tree-panel' : 'gallery-tree-panel';
  var activeBtnId = isVidActive ? 'gallery-vid-tree-btn' : 'gallery-tree-btn';

  var panel = document.getElementById(activeTreeId);
  var btn = document.getElementById(activeBtnId);

  if (panel) panel.classList.toggle('hidden', !galleryState.treeOpen);
  if (btn) btn.classList.toggle('active', galleryState.treeOpen);
  renderTreePanel();
}

// buildTreeSortControlHTML renders the image tree sort button plus its hover
// dropdown (reuses the autoplay interval-dropdown pattern). Only embedded in
// the standard image header; video/select/review headers stay untouched.
function buildTreeSortControlHTML() {
  var cfg = galleryState.imageTreeSort || { key: 'name', dir: 1 };
  var label = T('galleryTreeSort') || 'Sort';
  var opts = [
    { key: 'name', label: T('galleryTreeSortName') || 'Name' },
    { key: 'size', label: T('galleryTreeSortSize') || 'Size' },
    { key: 'playTime', label: T('galleryTreeSortPlayTime') || 'Play Time' }
  ];
  var dirs = [
    { d: 1, arrow: '↑' },
    { d: -1, arrow: '↓' }
  ];
  var items = '';
  for (var i = 0; i < opts.length; i++) {
    for (var j = 0; j < dirs.length; j++) {
      var act = (cfg.key === opts[i].key && cfg.dir === dirs[j].d) ? ' active' : '';
      items += '<div class="gallery-interval-item' + act + '" data-sort-key="' + opts[i].key + '" data-sort-dir="' + dirs[j].d + '">' +
                 '<span>' + dirs[j].arrow + ' ' + escapeHtml(opts[i].label) + '</span>' +
               '</div>';
    }
  }
  return '<div class="gallery-sort-wrapper">' +
           '<button type="button" id="gallery-tree-sort-btn" class="gallery-tree-clear-btn" data-tooltip="' + escapeHtml(label) + '">' + GALLERY_ICONS.sort + '</button>' +
           '<div class="gallery-interval-dropdown" id="gallery-tree-sort-dropdown">' + items + '</div>' +
         '</div>';
}

// treeSortSuffixFor builds the per-directory suffix shown right of the node
// count when a non-name image tree sort is active:
//   size → prettySize, playTime → zero-padded seconds (≥3 digits).
function treeSortSuffixFor(dirKey, aggs, sortKey) {
  if (!sortKey || sortKey === 'name') return '';
  var a = aggs[dirKey] || { size: 0, playMs: 0 };
  if (sortKey === 'size') return prettySize(a.size);
  if (sortKey === 'playTime') {
    var s = String(Math.floor(a.playMs / 1000));
    while (s.length < 3) s = '0' + s;
    return s;
  }
  return '';
}

// renderVideoTreePanel 专门重建视频目录树（#gallery-video-tree-panel），
// 不依赖 galleryState.focus，避免分屏模式下误刷图片树。
// 节点点击改由面板级事件委托统一处理，不再在循环中逐节点绑定 onclick。
function renderVideoTreePanel() {
  var panel = document.getElementById('gallery-video-tree-panel');
  if (!panel) return;

  if (!panel._vidTreeClickBound) {
    panel._vidTreeClickBound = true;
    panel.onclick = function(e) {
      var vidNode = e.target && e.target.closest ? e.target.closest('[data-vid-idx]') : null;
      if (!vidNode) return;
      e.preventDefault();
      e.stopPropagation();
      if (galleryState.viewMode === 'split' && galleryState.focus !== 'video') {
        galleryState.focus = 'video';
        updateFocusUIOnly();
        flashFocusOverlay('video');
      }
      var idx = parseInt(vidNode.getAttribute('data-vid-idx'), 10);
      if (!isNaN(idx)) setVideoActive(idx);
    };
  }

  if (!galleryState.videoItems || !galleryState.videoItems.length) {
    panel.innerHTML = '<div style="padding:10px;font-size:12px;color:var(--text-muted)">No Videos</div>';
    return;
  }

  var hasDirs = false;
  for (var v = 0; v < galleryState.videoItems.length; v++) {
    if ((galleryState.videoItems[v].path || '').indexOf('/') !== -1) {
      hasDirs = true;
      break;
    }
  }

  var html = '';
  if (!hasDirs) {
    for (var i = 0; i < galleryState.videoItems.length; i++) {
      var item = galleryState.videoItems[i];
      var vName = item.name || item.path || ('Video ' + (i + 1));
      var isAct = (i === galleryState.videoIndex) ? ' active' : '';
      html += '<div class="gallery-tree-node' + isAct + '" data-vid-idx="' + i + '" style="padding-left:8px" data-tooltip="' + escapeHtml(vName) + '">' +
                '<span class="tree-icon">🎬</span>' +
                '<span class="tree-name">' + escapeHtml(vName) + '</span>' +
              '</div>';
    }
  } else {
    var vDirMap = {};
    var vDirList = [];
    for (var j = 0; j < galleryState.videoItems.length; j++) {
      var vp = galleryState.videoItems[j].path || '';
      var parts = vp.split('/');
      var dPath = parts.length > 1 ? parts.slice(0, -1).join('/') : '';
      if (!vDirMap[dPath]) {
        vDirMap[dPath] = [];
        vDirList.push(dPath);
      }
      vDirMap[dPath].push(j);
    }

    for (var d = 0; d < vDirList.length; d++) {
      var dirKey = vDirList[d];
      var vIndices = vDirMap[dirKey];
      if (dirKey) {
        var dParts = dirKey.split('/');
        var dName = dParts[dParts.length - 1];
        var dIndent = (dParts.length - 1) * 12 + 8;
        html += '<div class="gallery-tree-node tree-folder-node" style="padding-left:' + dIndent + 'px;font-weight:600" data-tooltip="' + escapeHtml(dirKey) + '">' +
                  '<span class="tree-icon">📁</span>' +
                  '<span class="tree-name">' + escapeHtml(dName) + '</span>' +
                  '<span class="tree-count">' + vIndices.length + '</span>' +
                '</div>';
      }
      var fileIndent = (dirKey ? dirKey.split('/').length * 12 : 0) + 8;
      for (var k = 0; k < vIndices.length; k++) {
        var vIdx = vIndices[k];
        var vItem = galleryState.videoItems[vIdx];
        var fName = vItem.name || (vItem.path ? vItem.path.split('/').pop() : ('Video ' + (vIdx + 1)));
        var vAct = (vIdx === galleryState.videoIndex) ? ' active' : '';
        html += '<div class="gallery-tree-node' + vAct + '" data-vid-idx="' + vIdx + '" style="padding-left:' + fileIndent + 'px" data-tooltip="' + escapeHtml(fName) + '">' +
                  '<span class="tree-icon">🎬</span>' +
                  '<span class="tree-name">' + escapeHtml(fName) + '</span>' +
                '</div>';
      }
    }
  }
  panel.innerHTML = html;
}

// updateVideoTreeActive 仅对视频目录树执行 O(1) 局部高亮切换并保持滚动位置，
// 不重写 innerHTML、不触碰图片树，也不依赖 galleryState.focus。
function updateVideoTreeActive(index) {
  var panel = document.getElementById('gallery-video-tree-panel');
  if (!panel) return;
  if (galleryState.videoItems && galleryState.videoItems.length > 0 && !panel.querySelector('[data-vid-idx]')) {
    renderVideoTreePanel();
  }
  var prev = panel.querySelector('.gallery-tree-node.active');
  if (prev) prev.classList.remove('active');
  var next = panel.querySelector('[data-vid-idx="' + index + '"]');
  if (next) {
    next.classList.add('active');
    if ((!panel.classList || !panel.classList.contains('hidden')) && typeof next.scrollIntoView === 'function') {
      next.scrollIntoView({ block: 'nearest' });
    }
  }
}

function renderTreePanel(targetSide) {
  var isVidActive;
  if (targetSide === 'image') isVidActive = false;
  else if (targetSide === 'video') isVidActive = true;
  else isVidActive = (galleryState.viewMode === 'split') ? (galleryState.focus === 'video') : (galleryState.mediaType === 'video');
  if (isVidActive) {
    renderVideoTreePanel();
    return;
  }
  var panel = document.getElementById('gallery-tree-panel');
  if (!panel) return;
  galleryState._activeImgTreeNode = null;

  var rs = galleryState.reviewState;
  var headerHTML = '';

  if (rs.selectMode) {
    // 1. 节点选择模式 Header
    var allSelected = galleryState.dirPathList.length > 0 && rs.selectedNodes.length >= galleryState.dirPathList.length;
    var toggleLabel = allSelected ? (T('galleryReviewDeselect') || 'Deselect') : (T('galleryReviewSelectAll') || 'Select All');
    headerHTML = '<div class="gallery-tree-header">' +
      '<button class="gallery-tree-clear-btn" type="button" id="gallery-review-toggle-all-btn">' + escapeHtml(toggleLabel) + '</button>' +
      '<button class="gallery-tree-clear-btn gallery-review-start-active" type="button" id="gallery-review-start-selected-btn">' + escapeHtml(T('galleryReviewStartSelected') || 'Start') + '</button>' +
      '<button class="gallery-tree-clear-btn" type="button" id="gallery-review-cancel-select-btn">' + escapeHtml(T('cancel') || 'Cancel') + '</button>' +
      '</div>';
  } else if (rs.active) {
    // 2. 审核中/已完成 Header
    headerHTML = '<div class="gallery-tree-header">' +
      '<button class="gallery-tree-clear-btn" type="button" id="gallery-review-exit-btn" data-tooltip="' + escapeHtml(T('cancel') || 'Cancel') + '">' + escapeHtml(T('cancel') || 'Cancel') + '</button>' +
      '</div>';
  } else {
    // 3. 标准 Header
    var exOn = !!(galleryState.exclude && galleryState.exclude.config && galleryState.exclude.config.enabled);
    var exTip = (typeof getExcludeButtonTooltip === 'function') ? getExcludeButtonTooltip() : (T('galleryExcludeBtn') || 'Exclude Hash');
    headerHTML = '<div class="gallery-tree-header">' +
      '<button class="gallery-tree-clear-btn" type="button" id="gallery-tree-batch-btn" data-tooltip="' + escapeHtml(T('geTreeBatchConvert') || 'Batch Convert') + '">' + GALLERY_ICONS.batchConvert + '</button>' +
      '<button class="gallery-tree-clear-btn' + (exOn ? ' active' : '') + '" type="button" id="gallery-exclude-btn" style="margin-right:auto" data-tooltip="' + escapeHtml(exTip) + '">' + GALLERY_ICONS.excludeHash + '</button>' +
      '<button class="gallery-tree-clear-btn' + (rs.selectMode ? ' active' : '') + '" type="button" id="gallery-ai-review-btn" data-tooltip="' + T('galleryReviewBtn') + '">' + GALLERY_ICONS.aiReview + '</button>' +
      buildTreeSortControlHTML() +
      '</div>';
  }

  var contentHTML = '';
  var needImageNodeBinding = false;

  // Image & Zip Tree rendering
  if (!galleryState.items || !galleryState.items.length) {
    contentHTML = '<div style="padding:10px;font-size:12px;color:var(--text-muted)">No Images</div>';
  } else {
      // Build hierarchical tree structure for images & zips
      var treeMap = {};
      var treeOrder = [];

      for (var idx = 0; idx < galleryState.items.length; idx++) {
        var itemPath = galleryState.items[idx].path || '';
        var segs = itemPath.split('/');
        if (segs.length > 1) {
          segs.pop(); // Remove filename
          var fullDir = segs.join('/');
          var acc = '';
          for (var s = 0; s < segs.length; s++) {
            var seg = segs[s];
            acc = acc ? (acc + '/' + seg) : seg;
            if (!treeMap[acc]) {
              treeMap[acc] = { key: acc, name: seg, count: 0, firstIndex: idx, level: s };
              treeOrder.push(acc);
            }
          }
          if (treeMap[fullDir]) {
            treeMap[fullDir].count++;
          }
        } else {
          // Direct root images
          if (!treeMap['']) {
            treeMap[''] = { key: '', name: 'Root', count: 0, firstIndex: idx, level: 0 };
            treeOrder.unshift('');
          }
          treeMap[''].count++;
        }
      }

      var treeSortKey = (galleryState.imageTreeSort && galleryState.imageTreeSort.key) || 'name';
      var treeAggs = (treeSortKey === 'name') ? null : dirAggregates(galleryState.items);

      var htmlImg = '';
      for (var t = 0; t < treeOrder.length; t++) {
        var tKey = treeOrder[t];
        var node = treeMap[tKey];
        var indent = node.level * 12 + 8;
        var icon = '📁';
        if (isArchiveName(node.name) || tKey.indexOf('.zip/') !== -1 || isArchiveName(tKey) ||
            tKey.indexOf('.7z/') !== -1 || tKey.indexOf('.rar/') !== -1) {
          icon = '📦';
        } else if (tKey === '') {
          icon = '🖼';
        }
        var sortSpan = '';
        if (treeAggs) {
          var sortInfo = treeSortSuffixFor(tKey, treeAggs, treeSortKey);
          if (sortInfo) sortSpan = '<span class="tree-sort-info">' + escapeHtml(sortInfo) + '</span>';
        }

        if (rs.selectMode) {
          // A) 节点选择模式
          var isSelected = rs.selectedNodes.indexOf(tKey) >= 0;
          var checkIcon = isSelected ? '☑' : '☐';
          htmlImg += '<div class="gallery-tree-node' + (isSelected ? ' review-selected' : '') + '" data-dir="' + escapeHtml(tKey) + '" data-select-node="true" style="padding-left:' + indent + 'px" data-tooltip="' + escapeHtml(tKey || 'Root') + '">' +
                       '<span class="tree-select-check">' + checkIcon + '</span>' +
                       '<span class="tree-icon">' + icon + '</span>' +
                       '<span class="tree-name">' + escapeHtml(node.name) + '</span>' +
                       '<span class="tree-count">' + node.count + '</span>' + sortSpan +
                     '</div>';
        } else if (rs.active) {
          // B) 审核模式（运行中/已完成）
          var nStatus = rs.nodeStatus[tKey] || '';
          var nMatches = (rs.nodeResults[tKey] || []).length;
          var isFocusedNode = (tKey === rs.focusedReviewNode) ? ' active' : '';

          var statusIcon = icon;
          if (nStatus === 'running') statusIcon = '⏳';
          else if (nStatus === 'completed') statusIcon = (nMatches > 0 ? '⚠️' : '✓');
          else if (nStatus === 'pending') statusIcon = '⏸';

          if (rs.selectedNodes.indexOf(tKey) >= 0 || nStatus) {
            htmlImg += '<div class="gallery-tree-node' + isFocusedNode + '" data-dir="' + escapeHtml(tKey) + '" data-review-node="true" style="padding-left:' + indent + 'px" data-tooltip="' + escapeHtml(tKey || 'Root') + '">' +
                         '<span class="tree-icon">' + statusIcon + '</span>' +
                         '<span class="tree-name">' + escapeHtml(node.name) + '</span>' +
                         '<span class="tree-count">' + (nMatches > 0 ? nMatches : '') + '</span>' + sortSpan +
                       '</div>';
          }
        } else {
          // C) 标准模式
          var isActive = (tKey === galleryState.curDirPath) ? ' active' : '';
          var isSel = galleryState.treeSel.nodes.length > 0 && galleryState.treeSel.nodes.indexOf(tKey) >= 0;
          var checkSpan = isSel ? '<span class="tree-select-check">☑</span>'
            : (galleryState.treeSel.nodes.length > 0 ? '<span class="tree-select-check">☐</span>' : '');
          htmlImg += '<div class="gallery-tree-node' + isActive + (isSel ? ' review-selected' : '') + '" data-dir="' + escapeHtml(tKey) + '" data-first-idx="' + node.firstIndex + '" style="padding-left:' + indent + 'px" data-tooltip="' + escapeHtml(tKey || 'Root') + '">' +
                       checkSpan +
                       '<span class="tree-icon">' + icon + '</span>' +
                       '<span class="tree-name">' + escapeHtml(node.name) + '</span>' +
                       '<span class="tree-count">' + node.count + '</span>' + sortSpan +
                     '</div>';
        }
      }
      contentHTML = htmlImg;
      needImageNodeBinding = true;
  }

  panel.innerHTML = headerHTML + contentHTML;
  if (panel.querySelector) {
    galleryState._activeImgTreeNode = panel.querySelector('.gallery-tree-node.active') || null;
  }

  // ---- AI Review Section ----
  if (typeof window.renderReviewPanel === 'function') {
    window.renderReviewPanel(panel);
    var reviewSection = document.getElementById('gallery-review-section');
    if (reviewSection) {
      reviewSection.style.display = rs.reviewOpen ? '' : 'none';
    }
  }

  // 绑定 Header 按钮事件
  if (rs.selectMode) {
    // 全选 / 取消全选
    var toggleBtn = panel.querySelector('#gallery-review-toggle-all-btn');
    if (toggleBtn) {
      toggleBtn.onclick = function(e) {
        if (e) { e.preventDefault(); e.stopPropagation(); }
        if (rs.selectedNodes.length >= galleryState.dirPathList.length) {
          rs.selectedNodes = [];
        } else {
          rs.selectedNodes = galleryState.dirPathList.slice();
        }
        rs.lastSelectedNode = null;
        renderTreePanel('image');
      };
    }
    // Start -> 打开审核配置面板
    var startSelBtn = panel.querySelector('#gallery-review-start-selected-btn');
    if (startSelBtn) {
      startSelBtn.onclick = function(e) {
        if (e) { e.preventDefault(); e.stopPropagation(); }
        if (!rs.selectedNodes.length) {
          showMsg(T('galleryReviewNoNodeSelected') || 'Please select at least one node');
          return;
        }
        rs.reviewOpen = true;
        renderReviewPanel();
      };
    }
    // Cancel -> 退出选择模式并收起面板
    var cancelSelBtn = panel.querySelector('#gallery-review-cancel-select-btn');
    if (cancelSelBtn) {
      cancelSelBtn.onclick = function(e) {
        if (e) { e.preventDefault(); e.stopPropagation(); }
        rs.selectMode = false;
        rs.reviewOpen = false;
        rs.selectedNodes = [];
        rs.lastSelectedNode = null;
        renderTreePanel('image');
      };
    }
  } else if (rs.active) {
    // 退出审核模式
    var exitBtn = panel.querySelector('#gallery-review-exit-btn');
    if (exitBtn) {
      exitBtn.onclick = function(e) {
        if (e) { e.preventDefault(); e.stopPropagation(); }
        if (typeof window.resetReview === 'function') window.resetReview();
      };
    }
  } else {
    // AI Review 按钮 -> 点击同时展开面板并进入节点选择模式
    var aiBtn = panel.querySelector('#gallery-ai-review-btn');
    if (aiBtn) aiBtn.onclick = function(e) {
      if (e) { e.preventDefault(); e.stopPropagation(); }
      rs.selectMode = true;
      rs.reviewOpen = true;
      if (!rs.selectedNodes.length && galleryState.dirPathList.length) {
        // 默认全选所有节点
        rs.selectedNodes = galleryState.dirPathList.slice();
      }
      renderTreePanel('image');
    };
    // Batch Convert 按钮 -> 瘦身版原地批量转换弹窗（仅 image 侧标准 Header）
    var treeBatchBtn = panel.querySelector('#gallery-tree-batch-btn');
    if (treeBatchBtn) treeBatchBtn.onclick = function(e) {
      if (e) { e.preventDefault(); e.stopPropagation(); }
      if (typeof window.openTreeBatchConvert === 'function') window.openTreeBatchConvert();
    };
    // Exclude Hash 设置按钮
    var excludeBtn = panel.querySelector('#gallery-exclude-btn');
    if (excludeBtn) excludeBtn.onclick = function(e) {
      if (e) { e.preventDefault(); e.stopPropagation(); }
      if (typeof openGalleryExcludeModal === 'function') openGalleryExcludeModal();
    };
    // 排序下拉（独立 id 绑定：树内 .gallery-tree-clear-btn 被共享绑定，
    // 不能依赖 class 选择器）。点击选项写入 imageTreeSort 并全量重排。
    var sortDropdown = panel.querySelector('#gallery-tree-sort-dropdown');
    if (sortDropdown) {
      sortDropdown.onclick = function(e) {
        if (e) { e.preventDefault(); e.stopPropagation(); }
        var item = e.target.closest('[data-sort-key]');
        if (!item) return;
        var k = item.getAttribute('data-sort-key');
        var d = parseInt(item.getAttribute('data-sort-dir'), 10);
        if (!k || isNaN(d)) return;
        galleryState.imageTreeSort = { key: k, dir: d };
        if (!galleryState.items.length) { renderTreePanel('image'); return; }
        var curItem = galleryState.items[galleryState.index] || null;
        if (galleryState.rawItems && galleryState.rawItems.length) sortItems(galleryState.rawItems);
        sortItems(galleryState.items);
        if (curItem) {
          for (var ri = 0; ri < galleryState.items.length; ri++) {
            if (galleryState.items[ri] === curItem) { galleryState.index = ri; break; }
          }
        }
        updateDirStructure();
        updateCurrentFolderItems(galleryState.index);
        renderThumbnails();
        if (galleryState.index >= 0 && galleryState.index < galleryState.items.length) {
          renderActive(galleryState.index);
        }
      };
    }
  }

  // 图片目录树点击统一采用面板级事件委托，不再对数千节点逐个绑定 onclick。
  if (needImageNodeBinding && !panel._imgTreeClickBound) {
    panel._imgTreeClickBound = true;
    panel.addEventListener('click', function(e) {
      var node = e.target && e.target.closest ? e.target.closest('.gallery-tree-node') : null;
      if (!node || !panel.contains(node)) return;
      e.preventDefault();
      e.stopPropagation();
      if (galleryState.viewMode === 'split' && galleryState.focus !== 'image') {
        galleryState.focus = 'image';
        updateFocusUIOnly();
        flashFocusOverlay('image');
      }
      var curRs = galleryState.reviewState;
      var dir = node.getAttribute('data-dir');
      if (dir === null) return;

      if (node.getAttribute('data-select-node') === 'true' && curRs.selectMode) {
        if (e.shiftKey && curRs.lastSelectedNode !== null) {
          var startIdx = galleryState.dirPathList.indexOf(curRs.lastSelectedNode);
          var endIdx = galleryState.dirPathList.indexOf(dir);
          if (startIdx >= 0 && endIdx >= 0) {
            var lo = Math.min(startIdx, endIdx);
            var hi = Math.max(startIdx, endIdx);
            for (var s = lo; s <= hi; s++) {
              var d = galleryState.dirPathList[s];
              if (curRs.selectedNodes.indexOf(d) < 0) curRs.selectedNodes.push(d);
            }
          }
        } else {
          var pos = curRs.selectedNodes.indexOf(dir);
          if (pos >= 0) curRs.selectedNodes.splice(pos, 1);
          else curRs.selectedNodes.push(dir);
          curRs.lastSelectedNode = dir;
        }
        renderTreePanel('image');
        return;
      }

      if (node.getAttribute('data-review-node') === 'true' && curRs.active) {
        if (typeof window.showReviewNodeThumbnails === 'function') {
          window.showReviewNodeThumbnails(dir);
          renderTreePanel('image');
        }
        return;
      }

      var targetIdx = -1;
      if (galleryState.dirMap[dir] && galleryState.dirMap[dir].length) {
        targetIdx = galleryState.dirMap[dir][0];
      } else {
        var fIdx = parseInt(node.getAttribute('data-first-idx'), 10);
        if (!isNaN(fIdx)) targetIdx = fIdx;
      }
      if (e.ctrlKey || e.metaKey) {
        toggleTreeSelectionNode(dir);
      } else if (e.shiftKey) {
        rangeTreeSelectionNodes(dir);
      } else if (galleryState.treeSel.nodes.length) {
        clearTreeSelection();
      }
      if (targetIdx >= 0) setActive(targetIdx);
    });
  }
}

// releaseZipSessions fires best-effort DELETE for every distinct archive
// source (sourceId → /api/archive/sources) and zip session (sessionId →
// /api/gallery/zip) referenced by removedItems, skipping any id still
// referenced by a surviving item (so sibling entries of the same pack keep
// their source alive). Fire-and-forget: errors are swallowed (the source may
// already be expired) and the UI never blocks on this.
function releaseZipSessions(removedItems) {
  if (!removedItems || !removedItems.length) return;
  var srcIds = {};
  var sids = {};
  for (var i = 0; i < removedItems.length; i++) {
    var it = removedItems[i];
    if (!it || it.kind !== 'zip') continue;
    if (it.sourceId) srcIds[it.sourceId] = true;
    else if (it.sessionId) sids[it.sessionId] = true;
  }
  var survivors = ((galleryState.rawItems && galleryState.rawItems.length) ? galleryState.rawItems : (galleryState.items || [])).concat(galleryState.videoItems || []);
  var aliveSrc = {};
  var aliveSess = {};
  for (var j = 0; j < survivors.length; j++) {
    var s = survivors[j];
    if (!s || s.kind !== 'zip') continue;
    if (s.sourceId) aliveSrc[s.sourceId] = true;
    else if (s.sessionId) aliveSess[s.sessionId] = true;
  }
  for (var srcId in srcIds) {
    if (aliveSrc[srcId]) continue;
    fetch('/api/archive/sources/' + encodeURIComponent(srcId), { method: 'DELETE' })
      .catch(function() { /* already expired */ });
  }
  for (var sid in sids) {
    if (aliveSess[sid]) continue;
    var url = '/api/gallery/zip/' + encodeURIComponent(sid);
    fetch(url, { method: 'DELETE' }).catch(function() { /* already evicted */ });
  }
}

function clearActiveSideTree(forceVid) {
  // forceVid (boolean) targets an explicit pane; undefined keeps the
  // historical "logically focused side" behaviour for keyboard/tree callers.
  var isVidActive = (typeof forceVid === 'boolean') ? forceVid
    : ((galleryState.viewMode === 'split') ? (galleryState.focus === 'video') : (galleryState.mediaType === 'video'));

  if (isVidActive) {
    if (typeof cancelVideoPreload === 'function') cancelVideoPreload();
    var hadArchiveVideo = false;
    for (var i = 0; i < galleryState.videoItems.length; i++) {
      var vi = galleryState.videoItems[i];
      if (vi && vi.sourceId) hadArchiveVideo = true;
      if (vi && vi.mainURL && String(vi.mainURL).indexOf('blob:') === 0) _revokeBlobURL(vi.mainURL);
      if (vi && vi.thumbURL && String(vi.thumbURL).indexOf('blob:') === 0) _revokeBlobURL(vi.thumbURL);
    }
    galleryState.videoItems = [];
    galleryState.videoIndex = -1;
    galleryState.videoURL = null;
    galleryState.videoPlayingState = false;
    galleryState._restoreVideoTime = null;
    galleryState._restoreVideoPaused = null;
    galleryState._restoreVideoSrc = null;
    galleryState._restoreVideoIndex = null;
    galleryState.videoCurDirPath = '';
    galleryState.videoDirMap = {};
    galleryState.videoDirPathList = [];
    galleryState.currentVideoFolderIndices = [];
    galleryState.currentVideoSubIndex = -1;
    var vidEl = document.getElementById('gallery-main-video');
    if (typeof resetVideoElement === 'function') {
      resetVideoElement(vidEl);
    } else if (vidEl) {
      try { vidEl.pause(); } catch (e2) {}
      vidEl.removeAttribute('src');
      try { vidEl.load(); } catch (e3) {}
    }
    var animEl = document.getElementById('gallery-main-anim');
    if (animEl) animEl.removeAttribute('src');
    if (typeof resetVideoUIControls === 'function') resetVideoUIControls();
    var vPath = document.getElementById('gallery-video-path') || document.getElementById('gallery-path');
    var vInfo = document.getElementById('gallery-video-info') || document.getElementById('gallery-info');
    if (vPath) { vPath.textContent = '-'; vPath.removeAttribute('data-tooltip'); }
    if (vInfo) vInfo.textContent = '0 / 0 | Video';
    renderVideoTreePanel();
    if (hadArchiveVideo) {
      fetch('/api/gallery/clear', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ scope: 'video' })
      }).catch(function() {});
    }
    return;
  }

  // 图片侧清理：中止在途缩略图/主图/预加载/导入缓冲/排除请求，不误伤视频侧后端会话。
  if (typeof cancelAllThumbs === 'function') cancelAllThumbs();
  if (typeof cancelMainImageLoad === 'function') cancelMainImageLoad();
  if (typeof cancelImagePreload === 'function') cancelImagePreload();
  if (typeof cancelProgressiveImportFlush === 'function') cancelProgressiveImportFlush();
  if (typeof cancelExcludeCheck === 'function') cancelExcludeCheck();
  if (galleryState._markAdvanceTimer) {
    clearTimeout(galleryState._markAdvanceTimer);
    galleryState._markAdvanceTimer = null;
  }
  var cleared = (galleryState.rawItems && galleryState.rawItems.length) ? galleryState.rawItems.slice() : galleryState.items.slice();
  for (var j = 0; j < cleared.length; j++) {
    var im = cleared[j];
    if (im && im.mainURL && String(im.mainURL).indexOf('blob:') === 0) _revokeBlobURL(im.mainURL);
    if (im && im.thumbURL && String(im.thumbURL).indexOf('blob:') === 0) _revokeBlobURL(im.thumbURL);
    if (im) {
      im.mainURL = null;
      im.thumbURL = null;
      im.thumbReady = false;
      im._thumbLoading = false;
    }
  }
  if (galleryState._mainBlobLRU) galleryState._mainBlobLRU.length = 0;
  if (galleryState._thumbBlobLRU) galleryState._thumbBlobLRU.length = 0;
  if (typeof syncRawItemsClear === 'function') syncRawItemsClear();
  galleryState.items = [];
  // Free the backend zip sessions of the cleared packs immediately (no
  // surviving items reference them, so all are released).
  releaseZipSessions(cleared);
  galleryState.index = -1;
  galleryState.mainURL = null;
  galleryState.curDirPath = '';
  galleryState.dirMap = {};
  galleryState.dirPathList = [];
  galleryState.currentFolderIndices = [];
  galleryState.currentSubIndex = -1;
  galleryState._activeThumbEl = null;
  galleryState._activeImgTreeNode = null;
  resetPlayTime();
  resetTreeSelection();
  updateDirStructure();
  renderThumbnails();
  renderActive(-1);
  fetch('/api/gallery/clear', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ scope: 'image' })
  }).catch(function() {});
}

function updateCurrentFolderItems(index) {
  if (index < 0 || index >= galleryState.items.length) {
    galleryState.curDirPath = '';
    if (!galleryState.reviewState.active) {
      galleryState.currentFolderIndices = [];
    }
    galleryState.currentSubIndex = -1;
    return;
  }
  var item = galleryState.items[index];
  var dir = getDirPath(item.path);
  var prevDir = galleryState.curDirPath;
  galleryState.curDirPath = dir;

  if (galleryState.reviewState.active) {
    // 审核模式：维持当前节点的匹配索引列表 currentFolderIndices 不被重置为全量文件
    var revIndices = galleryState.currentFolderIndices || [];
    galleryState.currentSubIndex = revIndices.indexOf(index);
  } else {
    // 标准模式：更新当前文件夹的包含项列表
    var indices = galleryState.dirMap[dir] || [index];
    galleryState.currentFolderIndices = indices;
    galleryState.currentSubIndex = indices.indexOf(index);

    if (prevDir !== dir) {
      if (typeof cancelAllThumbs === 'function') cancelAllThumbs();
      renderThumbnails();
    }
  }

  var panel = document.getElementById('gallery-tree-panel');
  if (panel) {
    var prevNode = galleryState._activeImgTreeNode;
    if (prevNode && prevNode.classList && prevNode.getAttribute && prevNode.getAttribute('data-dir') !== dir) {
      prevNode.classList.remove('active');
      galleryState._activeImgTreeNode = null;
    }
    var targetNode = galleryState._activeImgTreeNode;
    if (!targetNode || !targetNode.isConnected) {
      var nodes = panel.querySelectorAll('.gallery-tree-node');
      for (var i = 0; i < nodes.length; i++) {
        var n = nodes[i];
        var isAct = (n.getAttribute('data-dir') === dir);
        if (isAct) {
          n.classList.add('active');
          targetNode = n;
        } else if (n.classList.contains('active')) {
          n.classList.remove('active');
        }
      }
      galleryState._activeImgTreeNode = targetNode;
    }
    if (targetNode && galleryState.treeOpen && typeof targetNode.scrollIntoView === 'function') {
      targetNode.scrollIntoView({ block: 'nearest', behavior: 'auto' });
    }
  }
}

function goPrevFolder() {
  if (!galleryState.dirPathList.length) return;
  var curIdx = galleryState.dirPathList.indexOf(galleryState.curDirPath);
  var targetIdx = (curIdx > 0) ? curIdx - 1 : galleryState.dirPathList.length - 1;
  var targetDir = galleryState.dirPathList[targetIdx];
  if (targetDir && galleryState.dirMap[targetDir] && galleryState.dirMap[targetDir].length) {
    setActive(galleryState.dirMap[targetDir][0]);
  }
}

function goNextFolder() {
  if (!galleryState.dirPathList.length) return;
  var curIdx = galleryState.dirPathList.indexOf(galleryState.curDirPath);
  var targetIdx = (curIdx >= 0) ? (curIdx + 1) % galleryState.dirPathList.length : 0;
  var targetDir = galleryState.dirPathList[targetIdx];
  if (targetDir && galleryState.dirMap[targetDir] && galleryState.dirMap[targetDir].length) {
    setActive(galleryState.dirMap[targetDir][0]);
  }
}

// ---------- main image load control & adjacent preload -------------
var _mainAbortCtrl = null;
var _imgStatusTimer = null;
var _imgPreloadAbortCtrl = null;
var _imgPreloadTimer = null;
var _imgPreloadKeep = null;

function cancelMainImageLoad() {
  if (_imgStatusTimer) {
    clearTimeout(_imgStatusTimer);
    _imgStatusTimer = null;
  }
  if (_mainAbortCtrl) {
    try { _mainAbortCtrl.abort(); } catch (e) {}
    _mainAbortCtrl = null;
  }
}

function cancelImagePreload() {
  if (_imgPreloadTimer) {
    clearTimeout(_imgPreloadTimer);
    _imgPreloadTimer = null;
  }
  if (_imgPreloadAbortCtrl) {
    try { _imgPreloadAbortCtrl.abort(); } catch (e) {}
    _imgPreloadAbortCtrl = null;
  }
  _imgPreloadKeep = null;
}

function _getImageStatusEl() {
  if (typeof _paneEl === 'function') {
    var scoped = _paneEl(false, '#gallery-img-status');
    if (scoped) return scoped;
  }
  var pane = document.getElementById('gallery-pane-image');
  if (pane && typeof pane.querySelector === 'function') {
    var el = pane.querySelector('#gallery-img-status');
    if (el) return el;
  }
  return document.getElementById('gallery-img-status');
}

function showImageStatus(text, isError) {
  var el = _getImageStatusEl();
  if (!el) return;
  el.textContent = text || '';
  if (el.classList) el.classList.toggle('is-error', !!isError);
  el.style.display = text ? '' : 'none';
}

function hideImageStatus() {
  if (_imgStatusTimer) {
    clearTimeout(_imgStatusTimer);
    _imgStatusTimer = null;
  }
  var el = _getImageStatusEl();
  if (!el) return;
  el.textContent = '';
  if (el.classList) el.classList.remove('is-error');
  el.style.display = 'none';
}

function _predecodeImageURL(url) {
  if (!url || typeof Image !== 'function') return Promise.resolve();
  return new Promise(function(resolve) {
    var pre = new Image();
    _imgPreloadKeep = pre;
    pre.onload = function() {
      if (typeof pre.decode === 'function') {
        pre.decode().then(resolve, resolve);
      } else {
        resolve();
      }
    };
    pre.onerror = function() { resolve(); };
    pre.src = url;
  });
}

function scheduleImagePreload(activeIndex) {
  cancelImagePreload();
  var items = galleryState.items || [];
  var n = items.length;
  if (n <= 1 || activeIndex < 0 || activeIndex >= n) return;
  var targets = [(activeIndex + 1) % n];
  if (n > 2) targets.push((activeIndex - 1 + n) % n);

  _imgPreloadTimer = setTimeout(function() {
    _imgPreloadTimer = null;
    if (galleryState.index !== activeIndex) return;
    if (typeof AbortController === 'function') {
      _imgPreloadAbortCtrl = new AbortController();
    }
    var sig = _imgPreloadAbortCtrl ? _imgPreloadAbortCtrl.signal : undefined;
    (async function() {
      for (var i = 0; i < targets.length; i++) {
        if ((sig && sig.aborted) || galleryState.index !== activeIndex) return;
        var target = galleryState.items[targets[i]];
        if (!target) continue;
        try {
          var url = await ensureMainSrc(target, sig);
          if ((sig && sig.aborted) || galleryState.index !== activeIndex) return;
          if (url) await _predecodeImageURL(url);
        } catch (e) {
          if (sig && sig.aborted) return;
        }
      }
    })();
  }, 150);
}

function renderThumbnails() {
  var wrap = document.getElementById('gallery-thumbnails');
  if (!wrap) return;
  // 一次性点击事件委托，避免大目录循环逐节点 addEventListener
  if (!wrap._thumbClickBound) {
    wrap._thumbClickBound = true;
    wrap.addEventListener('click', function(e) {
      var tEl = e.target && e.target.closest ? e.target.closest('.gallery-thumb') : null;
      if (!tEl || !wrap.contains(tEl)) return;
      var idx = parseInt(tEl.dataset.idx, 10);
      if (!isNaN(idx)) setActive(idx);
    });
  }
  wrap.innerHTML = '';
  galleryState._activeThumbEl = null;
  if (galleryState.thumbObserver) {
    galleryState.thumbObserver.disconnect();
    galleryState.thumbObserver = null;
  }
  if (!galleryState.currentFolderIndices || !galleryState.currentFolderIndices.length) return;

  if (typeof IntersectionObserver === 'function') {
    galleryState.thumbObserver = new IntersectionObserver(function(entries) {
      entries.forEach(function(en) {
        if (en.isIntersecting) {
          var idx = parseInt(en.target.dataset.idx, 10);
          var item = galleryState.items[idx];
          if (item && !item.thumbReady && !item._thumbLoading) ensureThumb(item);
        }
      });
    }, { root: wrap, rootMargin: '120px' });
  }

  for (var k = 0; k < galleryState.currentFolderIndices.length; k++) {
    var idx = galleryState.currentFolderIndices[k];
    var item = galleryState.items[idx];
    if (!item) continue;
    var div = document.createElement('div');
    var isAct = (idx === galleryState.index);
    div.className = 'gallery-thumb' + (isAct ? ' active' : '');
    if (isAct) galleryState._activeThumbEl = div;
    if (item.markedForDeletion) div.classList.add('thumb-marked-for-deletion');
    if (item._excludedByHash) div.classList.add('thumb-excluded-hash');
    div.dataset.idx = String(idx);
    var img = document.createElement('img');
    img.className = 'gallery-thumb-img';
    img.alt = '';
    item.thumbImgEl = img;
    div.appendChild(img);
    if (item._excludedByHash) {
      var badge = document.createElement('span');
      badge.className = 'thumb-exclude-badge';
      badge.textContent = (typeof T === 'function' ? T('galleryExcludeBadge') : '') || 'EXC';
      div.appendChild(badge);
    }
    wrap.appendChild(div);
    item.thumbDivEl = div;
    if (galleryState.thumbObserver) galleryState.thumbObserver.observe(div);
    if (item.thumbURL) img.src = item.thumbURL;
  }
}

function _formatImageInfo(countStr, imgEl, item) {
  var dim = (imgEl && imgEl.naturalWidth && imgEl.naturalHeight)
    ? (imgEl.naturalWidth + 'x' + imgEl.naturalHeight) : '?';
  var sz = (item && item.size > 0) ? prettySize(item.size) : '';
  return sz ? (countStr + ' | ' + dim + ' | ' + sz) : (countStr + ' | ' + dim);
}

function _imageErrorMessage(err) {
  var status = err && err.status;
  var msg = err && err.message ? String(err.message) : '';
  if (status === 403 || msg.indexOf('403') >= 0) {
    return 'Access expired (403) — please re-open the folder';
  }
  if (status === 404 || msg.indexOf('404') >= 0) {
    return 'File not found or moved (404)';
  }
  return 'Failed to load image';
}

function renderActive(index) {
  galleryState._imgLoadSeq = (galleryState._imgLoadSeq || 0) + 1;
  var seq = galleryState._imgLoadSeq;
  cancelMainImageLoad();
  cancelImagePreload();
  hideImageStatus();

  var item = galleryState.items[index];
  var imgEl = document.getElementById('gallery-main-img');
  var pathEl = document.getElementById('gallery-path');
  var info = document.getElementById('gallery-info');
  var empty = document.getElementById('gallery-empty');

  updateCurrentFolderItems(index);

  // O(1) 切换缩略图高亮，避免每次切图遍历整个目录缩略图 DOM
  if (galleryState._activeThumbEl && galleryState._activeThumbEl !== (item && item.thumbDivEl)) {
    if (galleryState._activeThumbEl.classList) galleryState._activeThumbEl.classList.remove('active');
    galleryState._activeThumbEl = null;
  }
  if (item && item.thumbDivEl) {
    if (item.thumbDivEl.classList) item.thumbDivEl.classList.add('active');
    galleryState._activeThumbEl = item.thumbDivEl;
    if (typeof item.thumbDivEl.scrollIntoView === 'function') {
      item.thumbDivEl.scrollIntoView({ inline: 'center', block: 'nearest' });
    }
  }

  if (!item) {
    if (typeof resumeThumbsForMain === 'function') resumeThumbsForMain();
    updateDeleteOverlay(null);
    if (typeof updateExcludeIndicator === 'function') updateExcludeIndicator(null);
    if (imgEl) {
      imgEl.onload = null;
      imgEl.onerror = null;
      imgEl.removeAttribute('src');
    }
    if (pathEl) { pathEl.textContent = '-'; pathEl.removeAttribute('data-tooltip'); }
    if (info) info.textContent = '0 / 0';
    if (empty) empty.style.display = '';
    return;
  }

  updateDeleteOverlay(item);
  if (typeof updateExcludeIndicator === 'function') updateExcludeIndicator(item);

  var displayPath = item.path || item.name || '';
  if (pathEl) {
    pathEl.textContent = displayPath;
    pathEl.setAttribute('data-tooltip', displayPath);
  }

  var subIdx = (galleryState.currentSubIndex >= 0) ? (galleryState.currentSubIndex + 1) : 0;
  var totalFolder = galleryState.currentFolderIndices ? galleryState.currentFolderIndices.length : 0;
  var countStr = subIdx + ' / ' + totalFolder;
  if (info) info.textContent = countStr;

  var alreadyHasMain = !!item.mainURL;
  if (!alreadyHasMain && typeof pauseThumbsForMain === 'function') {
    pauseThumbsForMain();
  }
  _imgStatusTimer = setTimeout(function() {
    _imgStatusTimer = null;
    if (galleryState._imgLoadSeq === seq && galleryState.index === index) {
      showImageStatus('Loading...', false);
    }
  }, 180);

  if (typeof AbortController === 'function') {
    _mainAbortCtrl = new AbortController();
  }
  var sig = _mainAbortCtrl ? _mainAbortCtrl.signal : undefined;

  ensureMainSrc(item, sig).then(function() {
    if (galleryState._imgLoadSeq !== seq || galleryState.index !== index || (sig && sig.aborted)) {
      return;
    }
    if (!imgEl || !item.mainURL) {
      hideImageStatus();
      if (typeof resumeThumbsForMain === 'function') resumeThumbsForMain();
      return;
    }
    galleryState.mainURL = item.mainURL;

    var loadedOnce = false;
    var onLoaded = function() {
      if (loadedOnce) return;
      if (galleryState._imgLoadSeq !== seq || galleryState.index !== index) return;
      loadedOnce = true;
      hideImageStatus();
      if (typeof resumeThumbsForMain === 'function') resumeThumbsForMain();
      if (empty) empty.style.display = 'none';
      if (typeof autoBalanceFullscreenSplitRatio === 'function') autoBalanceFullscreenSplitRatio();
      if (info) info.textContent = _formatImageInfo(countStr, imgEl, item);
      // 仅对本地 FS Handle 且未知字节数时轻量读取 size，不再二次 HTTP 下载图片。
      if ((!item.size || item.size <= 0) && item.kind === 'fs' && item.handle && typeof item.handle.getFile === 'function') {
        item.handle.getFile().then(function(f) {
          if (f && f.size > 0) item.size = f.size;
          if (galleryState._imgLoadSeq === seq && galleryState.index === index && info) {
            info.textContent = _formatImageInfo(countStr, imgEl, item);
          }
        }).catch(function() {});
      }
      scheduleImagePreload(index);
    };

    var onFailed = function() {
      if (galleryState._imgLoadSeq !== seq || galleryState.index !== index) return;
      hideImageStatus();
      if (typeof resumeThumbsForMain === 'function') resumeThumbsForMain();
      var failedURL = item.mainURL;
      imgEl.onload = null;
      imgEl.onerror = null;
      imgEl.removeAttribute('src');
      showImageStatus(_imageErrorMessage(null), true);
      if (info) info.textContent = countStr + ' | Error';
      // 后端直连图片加载失败时发起可中止 HEAD 探测，精准区分 403 授权过期与 404 文件缺失。
      if (failedURL && String(failedURL).indexOf('/api/') === 0 && typeof fetch === 'function') {
        fetch(failedURL, { method: 'HEAD', signal: sig }).then(function(res) {
          if (galleryState._imgLoadSeq !== seq || galleryState.index !== index || (sig && sig.aborted)) return;
          if (res && !res.ok) {
            showImageStatus(_imageErrorMessage({ status: res.status }), true);
          }
        }).catch(function() {});
      }
    };

    imgEl.onload = onLoaded;
    imgEl.onerror = onFailed;
    imgEl.src = item.mainURL;
    if (empty) empty.style.display = 'none';
    if (imgEl.complete && imgEl.naturalWidth > 0) {
      onLoaded();
    }
  }).catch(function(e) {
    if ((sig && sig.aborted) || (e && e.name === 'AbortError')) return;
    if (galleryState._imgLoadSeq !== seq || galleryState.index !== index) return;
    hideImageStatus();
    if (typeof resumeThumbsForMain === 'function') resumeThumbsForMain();
    if (imgEl) {
      imgEl.onload = null;
      imgEl.onerror = null;
      imgEl.removeAttribute('src');
    }
    showImageStatus(_imageErrorMessage(e), true);
    if (info) info.textContent = countStr + ' | Error';
    console.warn('renderActive failed:', e);
  });

  // Keep the metadata sidebar in sync with the rendered item.
  if (typeof renderMetaSidebar === 'function') renderMetaSidebar(false);
}

function setActive(index) {
  var n = galleryState.items.length;
  if (!n) return;
  // 边界回绕，与 setVideoActive 对齐，避免首张按 ← 或末张/Autoplay 播完越界清屏。
  index = ((index % n) + n) % n;
  if (galleryState.autoplayTimer) flushPlayTime();
  galleryState.index = index;
  // Point the shared zipSessionId at the currently-viewed pack (AI Review and
  // the getItemBlob fallback read it) and bump the session's LRU position so
  // the viewed pack resists eviction. Archive-source items (sourceId) are
  // managed by the server TTL and have no LRU touch endpoint; only legacy
  // in-memory zip sessions are touched. Fire-and-forget; a 404 just means
  // rehydrateZipSession will recreate it on next entry fetch.
  var cur = galleryState.items[index];
  if (galleryState.autoplayTimer && cur) beginPlayTime(cur.path);
  if (cur && cur.kind === 'zip' && cur.sessionId && !cur.sourceId) {
    galleryState.zipSessionId = cur.sessionId;
    fetch('/api/gallery/zip/' + encodeURIComponent(cur.sessionId) + '/touch', { method: 'POST' }).catch(function() {});
  }
  renderActive(galleryState.index);
  if (cur && typeof checkExcludeForDir === 'function') {
    checkExcludeForDir(getDirPath(cur.path));
  }
}

// ---------- deletion interactions ------------------------------------------

// updateDeleteOverlay toggles the red overlay on the main image based on the
// item's markedForDeletion flag.
function updateDeleteOverlay(item) {
  var overlay = document.getElementById('gallery-delete-overlay');
  if (!overlay) return;
  if (item && item.markedForDeletion) {
    overlay.classList.add('active');
  } else {
    overlay.classList.remove('active');
  }
}

// deleteItemMark marks the current item for deletion, shows a red overlay, and
// advances to the next item after a brief delay (300ms) so the user can
// perceive the mark. If the user presses Delete again during the 300ms window,
// immediately advance and mark the next item so rapid marking never drops keys.
function deleteItemMark() {
  // Del 对视频无效
  var isVidActive = (galleryState.viewMode === 'split') ? (galleryState.focus === 'video') : (galleryState.mediaType === 'video');
  if (isVidActive) return;
  if (!galleryState.items.length) return;
  if (galleryState._markAdvanceTimer) {
    clearTimeout(galleryState._markAdvanceTimer);
    galleryState._markAdvanceTimer = null;
    if (galleryState.index < galleryState.items.length - 1) {
      setActive(galleryState.index + 1);
    }
  }
  var idx = galleryState.index;
  var item = galleryState.items[idx];
  if (!item) return;
  // Set true (mark — not a toggle; subsequent tasks may add unmark via Shift+Del)
  item.markedForDeletion = true;
  updateDeleteOverlay(item);
  if (item.thumbDivEl) item.thumbDivEl.classList.add('thumb-marked-for-deletion');
  // Advance to next item after a short delay, no wrap if last
  if (idx < galleryState.items.length - 1) {
    galleryState._markAdvanceTimer = setTimeout(function() {
      galleryState._markAdvanceTimer = null;
      // Only auto-advance if user hasn't manually navigated away
      if (galleryState.index === idx) setActive(idx + 1);
    }, 300);
  }
}

// removeItem removes the item at removedIndex from galleryState.items, revokes
// its blob URLs, adjusts the current index (no wrap-around), rebuilds the
// directory structure, and re-renders. Safe to call when the removed item is
// the current one (jumps to next, or stays at new last if was last).
function removeItem(removedIndex) {
  if (removedIndex < 0 || removedIndex >= galleryState.items.length) return;
  var item = galleryState.items[removedIndex];
  // Revoke blob URLs of the removed item
  if (item) {
    if (item.mainURL && String(item.mainURL).indexOf('blob:') === 0) _revokeBlobURL(item.mainURL);
    if (item.thumbURL && String(item.thumbURL).indexOf('blob:') === 0) _revokeBlobURL(item.thumbURL);
  }
  // Splice
  galleryState.items.splice(removedIndex, 1);
  if (item && typeof syncRawItemsRemove === 'function') syncRawItemsRemove([item]);
  // Release the backend zip session if no surviving item still references it.
  if (item && item.kind === 'zip') releaseZipSessions([item]);
  // Adjust current index (no wrap)
  var cur = galleryState.index;
  if (removedIndex < cur) {
    galleryState.index = cur - 1;
  } else if (removedIndex === cur) {
    // Was viewing the removed one: stay at same index (now points to next),
    // or clamp to new last if beyond end.
    if (galleryState.index >= galleryState.items.length) {
      galleryState.index = galleryState.items.length - 1; // -1 if empty
    }
  }
  // removedIndex > cur: index unchanged
  // Rebuild dir structure + re-render (合并冗余重建)
  updateDirStructure();
  if (galleryState.items.length === 0) {
    galleryState.index = -1;
    galleryState.currentFolderIndices = [];
    renderThumbnails();
    renderActive(-1);
  } else {
    var ni = Math.max(0, Math.min(galleryState.index, galleryState.items.length - 1));
    galleryState.index = ni;
    galleryState.curDirPath = ''; // force folder strip refresh once inside renderActive
    renderActive(ni);
  }
}

// removeItemsByFilter removes all items for which filterFn(item) returns true,
// revokes their blob URLs, adjusts the current index, rebuilds the directory
// structure, and re-renders. If the current item is among the removed, the
// index moves to the next surviving item (or clamps to the new last).
function removeItemsByFilter(filterFn) {
  var removed = [];
  var kept = [];
  for (var i = 0; i < galleryState.items.length; i++) {
    var it = galleryState.items[i];
    if (filterFn(it)) removed.push(it);
    else kept.push(it);
  }
  if (removed.length === 0) return 0;
  // Revoke blobs of removed items
  for (var j = 0; j < removed.length; j++) {
    var r = removed[j];
    if (r.mainURL && String(r.mainURL).indexOf('blob:') === 0) _revokeBlobURL(r.mainURL);
    if (r.thumbURL && String(r.thumbURL).indexOf('blob:') === 0) _revokeBlobURL(r.thumbURL);
  }
  // Determine current item's fate (by reference)
  var curItem = galleryState.items[galleryState.index];
  galleryState.items = kept;
  if (typeof syncRawItemsRemove === 'function') syncRawItemsRemove(removed);
  // Release backend zip sessions whose packs are fully removed (no kept item
  // still references them). Sibling entries of a partially-removed pack keep
  // their session alive. Must run after the splice so survivors are read from
  // the new galleryState.items.
  releaseZipSessions(removed);
  var newIdx = -1;
  if (curItem) {
    for (var k = 0; k < kept.length; k++) {
      if (kept[k] === curItem) { newIdx = k; break; }
    }
  }
  if (newIdx < 0) {
    newIdx = Math.min(galleryState.index, kept.length - 1);
  }
  galleryState.index = newIdx;
  resetTreeSelection();
  updateDirStructure();
  if (kept.length === 0) {
    galleryState.index = -1;
    galleryState.currentFolderIndices = [];
    renderThumbnails();
    renderActive(-1);
  } else {
    var ni = Math.max(0, Math.min(galleryState.index, kept.length - 1));
    galleryState.index = ni;
    galleryState.curDirPath = ''; // force folder strip refresh once inside renderActive
    renderActive(ni);
  }
  return removed.length;
}

// removeVideoItem removes the video at the given index from
// galleryState.videoItems, revokes its blob URLs, adjusts the video index,
// and re-renders the video area.
function removeVideoItem(removedIndex) {
  if (removedIndex < 0 || removedIndex >= galleryState.videoItems.length) return;
  var item = galleryState.videoItems[removedIndex];
  // Revoke blob URLs
  if (item) {
    if (item.mainURL && item.mainURL.indexOf('blob:') === 0) FsApi.BlobTracker.revoke(item.mainURL);
    if (item.thumbURL && item.thumbURL.indexOf('blob:') === 0) FsApi.BlobTracker.revoke(item.thumbURL);
  }
  // Splice
  galleryState.videoItems.splice(removedIndex, 1);
  // Adjust video index
  var cur = galleryState.videoIndex;
  if (removedIndex < cur) {
    galleryState.videoIndex = cur - 1;
  } else if (removedIndex === cur) {
    if (galleryState.videoIndex >= galleryState.videoItems.length) {
      galleryState.videoIndex = galleryState.videoItems.length - 1;
    }
  }
  // Re-render
  if (galleryState.videoItems.length === 0) {
    galleryState.videoIndex = -1;
    galleryState.videoURL = null;
    galleryState.videoPlayingState = false;
    var vidEl = document.getElementById('gallery-main-video');
    if (vidEl) {
      try { vidEl.pause(); } catch (e2) {}
      vidEl.removeAttribute('src');
      try { vidEl.load(); } catch (e3) {}
    }
    var animEl = document.getElementById('gallery-main-anim');
    if (animEl) animEl.removeAttribute('src');
    renderActiveVideo(-1);
  } else {
    var ni = Math.max(0, Math.min(galleryState.videoIndex, galleryState.videoItems.length - 1));
    galleryState.videoIndex = ni;
    renderActiveVideo(ni);
  }
  updateVideoDirStructure();
  renderVideoTreePanel();
}

