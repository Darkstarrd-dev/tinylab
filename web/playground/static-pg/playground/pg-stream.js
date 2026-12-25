// pg-stream.js
function pgSend(i, assistantIdx) {
  var w = pgWinAt(i);
  var body;
  try { body = pgBuildBodyForWin(i); } catch (e) {
    pgToast(e.message, 'error'); return;
  }
  w.sseEvents = [];
  w.lastProvider = '';
  w.lastKey = '';
  w.pendingContent = '';
  w.pendingContentLen = 0;
  w.pendingReasoning = '';
  w.pendingSources = [];
  w.reasoningStartedAt = null;
  w.reasoningCompletedAt = null;
  // A new request always follows the output again: the reader may have scrolled
  // up while the previous reply was streaming.
  w.msgsPinned = true;
  w.thinkingBlockOpen = false;

  var lastUser = null;
  if (Array.isArray(body.contents)) {
    for (var j = body.contents.length - 1; j >= 0; j--) {
      if (body.contents[j].role === 'user') { lastUser = body.contents[j]; break; }
    }
  } else if (Array.isArray(body.messages)) {
    for (var j = body.messages.length - 1; j >= 0; j--) {
      if (body.messages[j].role === 'user') { lastUser = body.messages[j]; break; }
    }
  }
  body = pgFinalizeBodyForSend(body, lastUser, i);
  w.debugRequest = JSON.stringify(body, null, 2);
  w.debugResponse = '';
  w.debugTimestamp = new Date().toISOString();
  // Normal mode: the send opens a left-panel row holding this conversation's
  // message snapshot (memory only, never persisted), so the row can switch the
  // pane back to this conversation later.
  var assistantMsg = w.messages[assistantIdx];
  if (pgState.mode === 'normal' && assistantMsg && typeof pgConvCreate === 'function') {
    assistantMsg.convRowId = pgConvCreate(pgConvTitleFromText(pgLastUserText(body)), w.messages.slice()).id;
  }

  if (w.config.stream) {
    pgStream(i, body, assistantIdx);
  } else {
    pgSendNonStream(i, body, assistantIdx);
  }
}

function pgStream(i, body, assistantIdx) {
  var w = pgWinAt(i);
  w.streaming = true;
  w.abortCtrl = new AbortController();
  pgUpdateInputBar();

  var isGoogle = (typeof pgGetTextProtocol === 'function') && pgGetTextProtocol(w.config.model) === 'google';
  var url = isGoogle ? '/v1/generateContent' : '/v1/chat/completions';
  var headers = { 'Content-Type': 'application/json', 'Accept': 'text/event-stream', 'X-TinyLab-Source': 'playground' };
  if (w.config.useCustomEndpoint && w.config.customEndpoint && w.config.customEndpoint.trim()) {
    url = w.config.customEndpoint.trim();
    headers = { 'Content-Type': 'application/json', 'Accept': 'text/event-stream' };
    if (w.config.customEndpointKey) headers['Authorization'] = 'Bearer ' + w.config.customEndpointKey;
  }
  fetch(url, {
    method: 'POST',
    headers: headers,
    body: JSON.stringify(body),
    signal: w.abortCtrl.signal,
  }).then(function(resp) {
    w.lastProvider = w.config.useCustomEndpoint ? 'custom' : (resp.headers.get('X-TinyLab-Provider') || '');
    w.lastKey = w.config.useCustomEndpoint ? 'custom' : (resp.headers.get('X-TinyLab-Key') || '');
    pgCaptureRequestId(resp, w, assistantIdx);
    if (!resp.ok || !resp.body) {
      resp.text().then(function(text) {
        var details = pgParseErrorDetails(text);
        pgFail(i, assistantIdx, details.errorMessage || ('HTTP ' + resp.status), details.errorCode);
      }).catch(function() {
        pgFail(i, assistantIdx, 'HTTP ' + resp.status);
      });
      return Promise.reject(new Error('HTTP ' + resp.status));
    }
    var reader = resp.body.getReader();
    var decoder = new TextDecoder();
    var buffer = '';
    function pump() {
      return reader.read().then(function(chunk) {
        if (chunk.done) {
          pgFinish(i, assistantIdx);
          var w2 = pgWinAt(i);
          w2.streaming = false;
          pgUpdateInputBar();
          return;
        }
        buffer += decoder.decode(chunk.value, { stream: true });
        var events = buffer.split('\n');
        buffer = events.pop();
        for (var j = 0; j < events.length; j++) {
          var line = events[j].trim();
          if (!line) continue;
          if (line.indexOf('data:') === 0) {
            var w3 = pgWinAt(i);
            w3.sseEvents.push(line);
          }
          var data = pgParseSSELine(line);
          if (!data) continue;
          if (data.done) {
            pgFinish(i, assistantIdx);
            var w4 = pgWinAt(i);
            w4.streaming = false;
            pgUpdateInputBar();
            return;
          }
          pgApplyChunk(i, data, assistantIdx);
        }
        pgFlushRender(i, assistantIdx);
        return pump();
      });
    }
    return pump();
  }).catch(function(err) {
    if (err && err.name === 'AbortError') {
      pgFinish(i, assistantIdx);
    } else {
      var w5 = pgWinAt(i);
      if (w5.streaming) {
        pgFail(i, assistantIdx, err && err.message ? err.message : String(err));
      } else {
        pgUpdateInputBar();
      }
    }
  });
}

function pgApplyChunk(i, data, assistantIdx) {
  var w = pgWinAt(i);
  var choices = data.choices;
  if (!choices || !choices.length) {
    pgApplySourcesFromObject(i, data);
    return;
  }
  var delta = choices[0].delta || {};
  if (delta.content) w.pendingContent = pgMergeChunk(w.pendingContent, delta.content);
  var reasonChunk = delta.reasoning_content || delta.reasoning || delta.thinking || delta.thought;
  if (reasonChunk) {
    if (!w.reasoningStartedAt) w.reasoningStartedAt = Date.now();
    w.pendingReasoning = pgMergeChunk(w.pendingReasoning, reasonChunk);
  }
  pgApplySourcesFromObject(i, delta);
  if (choices[0].message) {
    pgApplySourcesFromObject(i, choices[0].message);
  }
}

// pgStreamSplitContent classifies the not-yet-classified suffix of
// `w.pendingContent` (the text that arrived since the last call) and folds the
// result into the window's stream accumulators:
//   w.pendingContentLen — length of the classified content prefix of
//                         w.pendingContent. Everything before it is already
//                         routed and must not be re-scanned: re-scanning it
//                         while a think block is open would move earlier answer
//                         text into reasoning.
//   w.pendingContent    — classified content + the unclassified tag tail
//                         (pgMergeChunk's cumulative-chunk heuristic and the
//                         live group-chat preview both read this as "the reply
//                         text so far").
//   w.pendingReasoning  — accumulated reasoning.
// Returns { content } — the reply text classified so far.
function pgStreamSplitContent(w) {
  var text = String(w.pendingContent || '');
  var known = w.pendingContentLen || 0;
  var split = pgSplitStreamReasoning(text.slice(known), w);
  // Rebuild the buffer as classified content + the still-unclassified tail.
  // It cannot be `text.slice(0, len)` because tags consumed in this pass are
  // dropped from the buffer, so the offsets no longer line up.
  w.pendingContentLen = known + split.content.length;
  w.pendingContent = text.slice(0, known) + split.content + split.tail;
  if (split.reasoning) {
    w.pendingReasoning = w.pendingReasoning ? w.pendingReasoning + split.reasoning : split.reasoning;
    if (!w.reasoningStartedAt) w.reasoningStartedAt = Date.now();
  }
  return { content: w.pendingContent.slice(0, w.pendingContentLen) };
}

function pgApplySourcesFromObject(i, obj) {
  var w = pgWinAt(i);
  if (!obj || typeof obj !== 'object') return;
  var candidates = ['sources', 'citations', 'web_search_citation', 'web_search'];
  for (var j = 0; j < candidates.length; j++) {
    var key = candidates[j];
    var val = obj[key];
    if (!val) continue;
    if (Array.isArray(val)) {
      val.forEach(function(item) {
        if (!item) return;
        var href = item.url || item.href || item.link || (typeof item === 'string' ? item : '');
        if (!href) return;
        var title = item.title || item.name || item.snippet || (typeof item === 'string' ? '' : '');
        if (!w.pendingSources.some(function(s) { return s.href === href; })) {
          w.pendingSources.push({ href: href, title: title || href });
        }
      });
    }
  }
}

function pgFlushRender(i, assistantIdx) {
  var w = pgWinAt(i);
  if (w.renderTimer) return;
  w.renderTimer = setTimeout(function() {
    var w2 = pgWinAt(i);
    w2.renderTimer = null;
    if (!w2.streaming) return;
    var msg = w2.messages[assistantIdx];
    if (!msg) return;
    var split = pgStreamSplitContent(w2);
    msg.content = split.content;
    msg.reasoning = w2.pendingReasoning;
    msg.sources = w2.pendingSources.slice();
    if (w2.reasoningStartedAt) {
      msg.reasoningStartedAt = w2.reasoningStartedAt;
      if (w2.reasoningCompletedAt) {
        msg.reasoningCompletedAt = w2.reasoningCompletedAt;
        msg.reasoningDurationMs = w2.reasoningCompletedAt - w2.reasoningStartedAt;
      } else {
        msg.reasoningDurationMs = Date.now() - w2.reasoningStartedAt;
      }
    }
    msg.status = 'streaming';
    if (w2.reasoningStartedAt && !w2.reasoningCompletedAt && msg.content) {
      w2.reasoningCompletedAt = Date.now();
      msg.reasoningCompletedAt = w2.reasoningCompletedAt;
      msg.reasoningDurationMs = w2.reasoningCompletedAt - w2.reasoningStartedAt;
    }
    pgRenderBubble(i, assistantIdx);
    pgRenderDebug();
    pgScrollBottom(i);
    // Group chat modal live-stream hook (guarded; optional module).
    if (typeof pgGcOnStreamChunk === 'function') {
      pgGcOnStreamChunk(i, assistantIdx);
    }
  }, 50);
}

function pgSendNonStream(i, body, assistantIdx) {
  var w = pgWinAt(i);
  w.streaming = true;
  w.abortCtrl = new AbortController();
  pgUpdateInputBar();
  var isGoogleNS = (typeof pgGetTextProtocol === 'function') && pgGetTextProtocol(w.config.model) === 'google';
  var url = isGoogleNS ? '/v1/generateContent' : '/v1/chat/completions';
  var headers = { 'Content-Type': 'application/json', 'X-TinyLab-Source': 'playground' };
  if (w.config.useCustomEndpoint && w.config.customEndpoint && w.config.customEndpoint.trim()) {
    url = w.config.customEndpoint.trim();
    headers = { 'Content-Type': 'application/json' };
    if (w.config.customEndpointKey) headers['Authorization'] = 'Bearer ' + w.config.customEndpointKey;
  }
  fetch(url, {
    method: 'POST',
    headers: headers,
    body: JSON.stringify(body),
    signal: w.abortCtrl.signal,
  }).then(function(resp) {
    w.lastProvider = w.config.useCustomEndpoint ? 'custom' : (resp.headers.get('X-TinyLab-Provider') || '');
    w.lastKey = w.config.useCustomEndpoint ? 'custom' : (resp.headers.get('X-TinyLab-Key') || '');
    pgCaptureRequestId(resp, w, assistantIdx);
    return resp.json().then(function(j) {
      if (!resp.ok) {
        var details = pgParseErrorDetails(JSON.stringify(j));
        var err2 = new Error(details.errorMessage || ('HTTP ' + resp.status));
        if (details.errorCode) {
          var msg2 = w.messages[assistantIdx];
          if (msg2) msg2.errorCode = details.errorCode;
        }
        throw err2;
      }
      var msg = w.messages[assistantIdx];
      var choice = j.choices && j.choices[0];
      msg.startedAt = msg.startedAt || Date.now();
      msg.completedAt = Date.now();
      msg.durationMs = msg.completedAt - msg.startedAt;
      if (choice && choice.message) {
        msg.content = choice.message.content || '';
        msg.reasoning = choice.message.reasoning_content || '';
        msg.status = 'complete';
        pgApplySourcesFromObject(i, choice.message);
        msg.sources = w.pendingSources.slice();
        if (msg.reasoning) {
          msg.reasoningStartedAt = msg.startedAt;
          msg.reasoningCompletedAt = msg.completedAt;
          msg.reasoningDurationMs = msg.reasoningCompletedAt - msg.reasoningStartedAt;
        }
      } else {
        msg.content = '';
        msg.status = 'complete';
      }
      w.sseEvents.push(JSON.stringify(j, null, 2));
      w.debugResponse = JSON.stringify(j, null, 2);
      pgRenderBubble(i, assistantIdx);
      pgRenderDebug();
      pgSave();
      pgUpdateInputBar();
    });
  }).catch(function(err) {
    if (err && err.name === 'AbortError') {
      pgFinish(i, assistantIdx);
    } else {
      var ec = (w.messages[assistantIdx] && w.messages[assistantIdx].errorCode) || null;
      pgFail(i, assistantIdx, err && err.message ? err.message : String(err), ec);
    }
  });
}

function pgAutoSaveImageArtifact(url, imgObj, generationId, assetId) {
  if (!url) return;
  var body = { url: url };
  if (imgObj && imgObj.meta) body.metadata = imgObj.meta;
  pgApiPost('/save-image', body).then(function(res) {
    if (res && res.path && imgObj) {
      imgObj.savedPath = res.path;
      imgObj.savedFilename = res.filename || res.path;
      if (generationId && assetId && typeof pgState !== 'undefined') {
        for (var wi = 0; wi < pgState.windows.length; wi++) {
          var st = pgState.windows[wi].image;
          if (!st || !st.generations) continue;
          for (var gi = 0; gi < st.generations.length; gi++) {
            if (st.generations[gi].id !== generationId) continue;
            for (var ai = 0; ai < st.generations[gi].assets.length; ai++) {
              if (st.generations[gi].assets[ai].id === assetId) {
                st.generations[gi].assets[ai].savedPath = res.path;
                st.generations[gi].assets[ai].savedFilename = res.filename || res.path;
              }
            }
          }
        }
      }
      pgSave();
      if (typeof pgRefreshImageModalMeta === 'function') pgRefreshImageModalMeta(url, res.path, res.filename);
      if (typeof pgImageRenderCanvas === 'function' && typeof pgState !== 'undefined' && pgState.mode === 'image') pgImageRenderCanvas(pgState.activeWin);
    }
  }).catch(function(err) { console.warn('[Playground] Auto-save image artifact failed:', err); });
}

function pgFinish(i, assistantIdx) {
  var w = pgWinAt(i);
  if (!w.streaming) return;
  w.streaming = false;
  if (w.renderTimer) { clearTimeout(w.renderTimer); w.renderTimer = null; }
  w.abortCtrl = null;
  var msg = w.messages[assistantIdx];
  if (msg) {
    var split = pgStreamSplitContent(w);
    msg.content = split.content;
    if (msg.status !== 'error') msg.status = 'complete';
    msg.reasoning = w.pendingReasoning;
    msg.sources = w.pendingSources.slice();
    if (w.reasoningStartedAt && !w.reasoningCompletedAt) {
      w.reasoningCompletedAt = Date.now();
    }
    if (msg.reasoningStartedAt && !msg.reasoningCompletedAt && w.reasoningCompletedAt) {
      msg.reasoningCompletedAt = w.reasoningCompletedAt;
    }
    if (msg.reasoningStartedAt && msg.reasoningCompletedAt) {
      msg.reasoningDurationMs = msg.reasoningCompletedAt - msg.reasoningStartedAt;
    }
    if (!msg.completedAt) {
      msg.completedAt = Date.now();
      if (msg.startedAt) msg.durationMs = msg.completedAt - msg.startedAt;
    }
  }
  w.pendingContent = '';
  w.pendingContentLen = 0;
  w.pendingReasoning = '';
  w.pendingSources = [];
  w.reasoningStartedAt = null;
  w.reasoningCompletedAt = null;
  w.thinkingBlockOpen = false;
  if (i === 0) pgSave();
  pgRenderBubble(i, assistantIdx);
  pgRenderDebug();
  pgUpdateInputBar();
  // Auto chat hook: notify round orchestration (guarded; optional module).
  if (typeof pgAutoChatOnFinish === 'function' && pgState.autoChat && pgState.autoChat.isRunning) {
    pgAutoChatOnFinish(i);
  }
}

function pgFail(i, assistantIdx, errMsg, errorCode) {
  var w = pgWinAt(i);
  w.streaming = false;
  if (w.renderTimer) { clearTimeout(w.renderTimer); w.renderTimer = null; }
  w.abortCtrl = null;
  var msg = w.messages[assistantIdx];
  if (msg) {
    msg.error = errMsg;
    if (errorCode) msg.errorCode = errorCode;
    msg.content = pgStreamSplitContent(w).content;
    msg.reasoning = w.pendingReasoning;
    msg.status = 'error';
    if (!msg.completedAt) {
      msg.completedAt = Date.now();
      if (msg.startedAt) msg.durationMs = msg.completedAt - msg.startedAt;
    }
  }
  w.sseEvents.push('[ERROR] ' + errMsg);
  if (i === 0) pgSave();
  pgRenderBubble(i, assistantIdx);
  pgRenderDebug();
  pgUpdateInputBar();
  // Auto chat failure retry (guarded; optional module). Returns true and
  // schedules a retry without triggering onFinish.
  if (typeof pgAutoChatShouldRetry === 'function' &&
      pgState.autoChat && pgState.autoChat.isRunning) {
    if (pgAutoChatShouldRetry(i, assistantIdx)) {
      return;
    }
  }
  // Auto chat: a failed window still counts as a completed reply.
  if (typeof pgAutoChatOnFinish === 'function' && pgState.autoChat && pgState.autoChat.isRunning) {
    pgAutoChatOnFinish(i);
  }
}

// ----- Module 6: Stop / Clear / Global controls --------------------
function pgStop() {
  if (typeof pgIsAssistantMode === 'function' && pgIsAssistantMode()) {
    if (typeof pgAssistantStop === 'function') pgAssistantStop();
    return;
  }
  // Signal auto chat to suppress finish hooks during shutdown.
  if (pgState.autoChat && pgState.autoChat.isRunning) {
    pgState.autoChat.abortFlag = true;
    pgState.autoChat.session++;
  }
  for (var i = 0; i < pgState.windows.length; i++) {
    var w = pgWinAt(i);
    if (w.abortCtrl) {
      try { w.abortCtrl.abort(); } catch (e) {}
      w.abortCtrl = null;
    }
    if (w.streaming) {
      var last = w.messages.length - 1;
      for (var j = last; j >= 0; j--) {
        if (w.messages[j].role === 'assistant'
            && (w.messages[j].status === 'streaming'
                || w.messages[j].status === 'loading')) {
          pgFinish(i, j);
          break;
        }
      }
    }
    // Safety: force streaming off
    if (pgWinAt(i).streaming) {
      pgWinAt(i).streaming = false;
    }
  }
  // Terminate auto chat loop if active.
  if (typeof pgAutoChatStop === 'function' && pgState.autoChat && pgState.autoChat.isRunning) {
    pgAutoChatStop();
  }
  pgUpdateInputBar();
}

function pgClear() {
  if (typeof pgIsAssistantMode === 'function' && pgIsAssistantMode()) {
    if (typeof pgAssistantClear === 'function') pgAssistantClear();
    return;
  }
  pgStop();
  if (pgState.mode === 'search') {
    // In search mode, clear the active search's messages and reset state
    var s = pgActiveSearch();
    if (s) {
      s.messages = [];
    }
    pgState.activeSearchId = null;
    var w0 = pgWinAt(0);
    if (w0) {
      w0.messages = [];
      w0.sseEvents = [];
    }
    pgRenderMessages(0);
    pgRenderSidebar();
    pgUpdateInputBar();
    return;
  }
  for (var i = 0; i < pgState.splitCount; i++) {
    var w = pgWinAt(i);
    w.messages = [];
    w.sseEvents = [];
    pgRenderMessages(i);
  }
  pgSave();
  pgRenderDebug();
}

function pgClearWindowMessages(winIdx) {
  var w = pgWinAt(winIdx);
  if (!w) return;
  if (!confirm(pgT('pgClearConfirm'))) return;
  if (w.streaming && w.abortCtrl) { try { w.abortCtrl.abort(); } catch(e){} w.streaming = false; }
  w.messages = [];
  w.sseEvents = [];
  pgRenderMessages(winIdx);
  pgSave();
  if (winIdx === pgState.activeWin) pgRenderDebug();
}

function pgIsGenerating() {
  if (pgState.assistant && pgState.assistant.running) return true;
  return pgState.windows.some(function(w) { return w.streaming; });
}

function pgAnyWindowHasModel() {
  for (var i = 0; i < pgState.splitCount; i++) {
    if (pgWinAt(i).config.model) return true;
  }
  return false;
}

// pgCaptureRequestId binds the proxy-issued request ID (X-TinyLab-Request-Id)
// of a response to its assistant message, which is how the bubble finds its
// usage entry (request/response modal + ttft/gt/in/res/ct/spd rows). Requests
// sent to a Custom Endpoint bypass the proxy and carry no ID.
function pgCaptureRequestId(resp, w, assistantIdx) {
  if (!resp || !resp.headers || typeof resp.headers.get !== 'function') return;
  var rid = resp.headers.get('X-TinyLab-Request-Id') || '';
  if (!rid) return;
  var msg = w.messages[assistantIdx];
  if (!msg) return;
  msg.reqId = rid;
  if (msg.convRowId && typeof pgConvBindEntry === 'function') pgConvBindEntry(msg.convRowId, rid);
  // The entry normally lands in the cache from the request-start SSE event that
  // preceded this response; refresh so the metric rows show immediately.
  if (typeof pgRefreshBubbleMetrics === 'function') pgRefreshBubbleMetrics();
}
