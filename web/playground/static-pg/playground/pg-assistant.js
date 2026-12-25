// pg-assistant.js — Playground Normal-mode Intelligent Assistant testbench.
// Connects to /api/assistant/* (backed by internal/assistant Engine over Harness API).
// All dynamic click handlers use event delegation + data-* attributes (no inline
// JS-string interpolation) to prevent XSS from model/tool output.

function pgIsAssistantMode() {
  return !!(pgState && pgState.mode === 'normal' && pgState.assistant && pgState.assistant.enabled);
}

function pgAssistantState() {
  if (!pgState.assistant) {
    pgState.assistant = {
      enabled: false,
      savedSplitCount: 1,
      sessionId: '',
      activeRunId: '',
      abortCtrl: null,
      running: false,
      capabilities: null,
      activeDomains: [],
      messages: [],
      renderTimer: null,
    };
  }
  return pgState.assistant;
}

function pgAssistantToggle(enabled) {
  var ast = pgAssistantState();
  enabled = !!enabled;
  if (ast.enabled === enabled) return;
  if (typeof pgIsGenerating === 'function' && pgIsGenerating()) {
    pgToast(pgT('pgGenSwitchLock'), 'warning');
    pgRenderSidebar();
    return;
  }
  ast.enabled = enabled;
  if (enabled) {
    ast.savedSplitCount = pgState.splitCount || 1;
    pgState.splitCount = 1;
    pgState.activeWin = 0;
    if (pgState.modeSplitCounts) pgState.modeSplitCounts.normal = 1;
    if (typeof pgStopReqLeftPolling === 'function') pgStopReqLeftPolling();
    pgAssistantLoadCapabilities(false);
  } else {
    var restore = Math.max(1, Math.min(4, parseInt(ast.savedSplitCount, 10) || 1));
    pgState.splitCount = restore;
    if (pgState.modeSplitCounts) pgState.modeSplitCounts.normal = restore;
    while (pgState.windows.length < restore) {
      if (typeof makeWin === 'function') pgState.windows.push(makeWin());
      else break;
    }
    if (pgState.activeWin >= restore) pgState.activeWin = restore - 1;
  }
  pgRenderSidebar();
  pgRenderPanes();
  pgRenderInputBar();
}

function pgAssistantLoadCapabilities(force) {
  var ast = pgAssistantState();
  if (ast.capabilities && !force) return Promise.resolve(ast.capabilities);
  var getter = typeof apiGet === 'function' ? apiGet : pgApiGet;
  return getter('/assistant/capabilities').then(function(data) {
    if (data && !data.error) {
      ast.capabilities = data;
      pgAssistantUpdateHeaderMeta();
      if (pgIsAssistantMode() && (!ast.messages || ast.messages.length === 0)) {
        pgAssistantRenderMessages();
      }
    }
    return ast.capabilities;
  }).catch(function() {
    return ast.capabilities;
  });
}

function pgAssistantUpdateHeaderMeta() {
  var badge = document.getElementById('pg-ast-cap-pill');
  if (!badge) return;
  var ast = pgAssistantState();
  var caps = ast.capabilities;
  if (!caps) {
    badge.textContent = pgT('pgAssistantLoadingCaps');
    return;
  }
  var count = caps.totalTools || 0;
  var strat = caps.defaultStrategy || 'hybrid';
  var domCount = (ast.activeDomains && ast.activeDomains.length) || 0;
  var text = count + ' ' + pgT('pgAssistantToolsUnit') + ' · ' + strat;
  if (domCount > 0) text += ' (+' + domCount + ')';
  badge.textContent = text;
}

function pgAssistantSend(text) {
  var ast = pgAssistantState();
  if (ast.running) return;
  var w = pgWinAt(0);
  var model = (w && w.config && w.config.model) ? String(w.config.model).trim() : '';
  if (!model) {
    pgToast(pgT('pgSelectModel'), 'warning');
    return;
  }
  text = String(text || '').trim();
  if (!text) return;

  var now = Date.now();
  ast.messages.push({
    role: 'user',
    content: text,
    createdAt: now,
  });
  var msgIdx = ast.messages.length;
  ast.messages.push({
    role: 'assistant',
    content: '',
    thinking: '',
    steps: [],
    status: 'loading',
    startedAt: now,
    createdAt: now,
    model: model,
    reqId: '',
    provider: '',
    durationMs: null,
    error: '',
  });

  ast.running = true;
  ast.activeRunId = '';
  ast.abortCtrl = new AbortController();
  if (w) w.msgsPinned = true;

  pgAssistantRenderMessages();
  pgUpdateInputBar();
  pgScrollBottom(0, true);

  var payload = {
    sessionId: ast.sessionId || '',
    model: model,
    message: text,
  };

  fetch('/api/assistant/runs', {
    method: 'POST',
    headers: {
      'Content-Type': 'application/json',
      'Accept': 'text/event-stream',
    },
    body: JSON.stringify(payload),
    signal: ast.abortCtrl.signal,
  }).then(function(resp) {
    if (!resp.ok || !resp.body) {
      return resp.text().then(function(raw) {
        var msg = 'HTTP ' + resp.status;
        try {
          var j = JSON.parse(raw);
          if (j && j.error) msg = typeof j.error === 'string' ? j.error : (j.error.message || msg);
        } catch (e) {}
        throw new Error(msg);
      });
    }
    var reader = resp.body.getReader();
    var decoder = new TextDecoder();
    var buffer = '';

    function pump() {
      return reader.read().then(function(chunk) {
        if (chunk.done) {
          pgAssistantFinishRun(msgIdx);
          return;
        }
        buffer += decoder.decode(chunk.value, { stream: true });
        var frames = buffer.split('\n\n');
        buffer = frames.pop();
        for (var f = 0; f < frames.length; f++) {
          pgAssistantConsumeSSEFrame(frames[f], msgIdx);
        }
        return pump();
      });
    }
    return pump();
  }).catch(function(err) {
    var msg = ast.messages[msgIdx];
    if (err && err.name === 'AbortError') {
      if (msg && (msg.status === 'loading' || msg.status === 'streaming')) {
        msg.status = 'complete';
        msg.durationMs = Date.now() - (msg.startedAt || Date.now());
      }
    } else if (msg) {
      msg.status = 'error';
      msg.error = (err && err.message) ? err.message : String(err);
      msg.durationMs = Date.now() - (msg.startedAt || Date.now());
    }
    ast.running = false;
    ast.activeRunId = '';
    ast.abortCtrl = null;
    pgAssistantFlushRenderNow();
    pgUpdateInputBar();
  });
}

function pgAssistantConsumeSSEFrame(frame, msgIdx) {
  if (!frame || !frame.trim()) return;
  var lines = frame.split('\n');
  var dataLines = [];
  for (var i = 0; i < lines.length; i++) {
    var line = lines[i].trim();
    if (!line || line.charAt(0) === ':') continue;
    if (line.indexOf('data:') === 0) {
      dataLines.push(line.slice(5).trim());
    }
  }
  if (!dataLines.length) return;
  var ev;
  try {
    ev = JSON.parse(dataLines.join('\n'));
  } catch (e) {
    return;
  }
  pgAssistantHandleEvent(ev, msgIdx);
}

function pgAssistantHandleEvent(ev, msgIdx) {
  var ast = pgAssistantState();
  var msg = ast.messages[msgIdx];
  if (!ev || !msg) return;
  if (ev.sessionId) ast.sessionId = ev.sessionId;
  if (ev.runId) ast.activeRunId = ev.runId;
  var d = ev.data || {};

  switch (ev.type) {
    case 'run_start':
      msg.status = 'streaming';
      if (Array.isArray(d.activeDomains)) {
        ast.activeDomains = d.activeDomains.slice();
        pgAssistantUpdateHeaderMeta();
      }
      pgAssistantFlushRenderNow();
      break;

    case 'thinking_delta':
      msg.status = 'streaming';
      if (d.delta) msg.thinking += d.delta;
      pgAssistantScheduleRender();
      break;

    case 'text_delta':
      msg.status = 'streaming';
      if (d.delta) msg.content += d.delta;
      pgAssistantScheduleRender();
      break;

    case 'tool_call_start':
      msg.status = 'streaming';
      msg.steps.push({
        callId: d.callId || ('tc-' + msg.steps.length),
        name: d.name || '',
        domain: d.domain || '',
        risk: d.risk || 'read',
        arguments: d.arguments || {},
        status: 'running',
        approval: null,
        result: null,
        durationMs: null,
        truncated: false,
      });
      pgAssistantFlushRenderNow();
      break;

    case 'approval_required': {
      var st = pgAssistantFindStep(msg, d.callId);
      if (st) {
        st.status = 'awaiting_approval';
        st.approval = {
          approvalId: d.approvalId || '',
          runId: ev.runId || ast.activeRunId,
          summary: d.summary || d.name || '',
          reason: d.reason || '',
          risk: d.risk || st.risk || 'write',
          state: 'pending',
          submitting: false,
        };
      }
      pgAssistantFlushRenderNow();
      break;
    }

    case 'approval_resolved': {
      var st2 = pgAssistantFindStep(msg, d.callId);
      if (st2 && st2.approval) {
        st2.approval.submitting = false;
        st2.approval.state = d.approved ? 'approved' : (d.timedOut ? 'timed_out' : 'rejected');
        st2.approval.decisionReason = d.reason || '';
        st2.status = d.approved ? 'running' : 'rejected';
      }
      pgAssistantFlushRenderNow();
      break;
    }

    case 'tool_call_result': {
      var st3 = pgAssistantFindStep(msg, d.callId);
      if (st3) {
        st3.result = d.result || null;
        st3.durationMs = typeof d.durationMs === 'number' ? d.durationMs : null;
        st3.truncated = !!d.truncated;
        if (d.rejected) st3.status = 'rejected';
        else st3.status = d.ok ? 'ok' : 'error';
      }
      pgAssistantFlushRenderNow();
      break;
    }

    case 'domains_updated':
      if (Array.isArray(d.activeDomains)) {
        ast.activeDomains = d.activeDomains.slice();
        pgAssistantUpdateHeaderMeta();
      }
      break;

    case 'error':
      msg.error = d.message || pgT('pgError');
      msg.status = 'error';
      pgAssistantFlushRenderNow();
      break;

    case 'run_done':
      if (d.requestId) msg.reqId = d.requestId;
      if (Array.isArray(d.requestIds) && d.requestIds.length) {
        msg.reqIds = d.requestIds.slice();
        if (!msg.reqId) msg.reqId = d.requestIds[d.requestIds.length - 1];
      }
      if (d.provider) msg.provider = d.provider;
      if (d.keyName) msg.keyName = d.keyName;
      if (typeof d.durationMs === 'number') msg.durationMs = d.durationMs;
      if (Array.isArray(d.activeDomains)) {
        ast.activeDomains = d.activeDomains.slice();
        pgAssistantUpdateHeaderMeta();
      }
      if (d.status === 'error') {
        msg.status = 'error';
        if (d.error && !msg.error) msg.error = d.error;
      } else {
        msg.status = 'complete';
        if (d.status === 'max_steps' && d.error) {
          msg.error = d.error;
        }
      }
      ast.running = false;
      ast.activeRunId = '';
      ast.abortCtrl = null;
      pgAssistantFlushRenderNow();
      pgUpdateInputBar();
      break;
  }
}

function pgAssistantFindStep(msg, callId) {
  if (!msg || !Array.isArray(msg.steps)) return null;
  for (var i = msg.steps.length - 1; i >= 0; i--) {
    if (msg.steps[i].callId === callId) return msg.steps[i];
  }
  return msg.steps.length ? msg.steps[msg.steps.length - 1] : null;
}

function pgAssistantFinishRun(msgIdx) {
  var ast = pgAssistantState();
  var msg = ast.messages[msgIdx];
  if (msg && (msg.status === 'loading' || msg.status === 'streaming')) {
    msg.status = msg.error ? 'error' : 'complete';
    if (msg.durationMs == null) msg.durationMs = Date.now() - (msg.startedAt || Date.now());
  }
  ast.running = false;
  ast.activeRunId = '';
  ast.abortCtrl = null;
  pgAssistantFlushRenderNow();
  pgUpdateInputBar();
}

function pgAssistantScheduleRender() {
  var ast = pgAssistantState();
  if (ast.renderTimer) return;
  ast.renderTimer = setTimeout(function() {
    ast.renderTimer = null;
    pgAssistantRenderMessages();
  }, 50);
}

function pgAssistantFlushRenderNow() {
  var ast = pgAssistantState();
  if (ast.renderTimer) {
    clearTimeout(ast.renderTimer);
    ast.renderTimer = null;
  }
  pgAssistantRenderMessages();
}

function pgAssistantStop() {
  var ast = pgAssistantState();
  var runId = ast.activeRunId;
  if (runId) {
    var poster = typeof apiPost === 'function' ? apiPost : pgApiPost;
    poster('/assistant/runs/' + encodeURIComponent(runId) + '/cancel', {}).catch(function() {});
  }
  if (ast.abortCtrl) {
    try { ast.abortCtrl.abort(); } catch (e) {}
    ast.abortCtrl = null;
  }
  ast.running = false;
  ast.activeRunId = '';
  pgUpdateInputBar();
}

function pgAssistantClear() {
  var ast = pgAssistantState();
  pgAssistantStop();
  var sid = ast.sessionId;
  if (sid && typeof apiDelete === 'function') {
    apiDelete('/assistant/sessions/' + encodeURIComponent(sid)).catch(function() {});
  }
  ast.sessionId = '';
  ast.activeDomains = [];
  ast.messages = [];
  pgAssistantUpdateHeaderMeta();
  pgAssistantRenderMessages();
  pgUpdateInputBar();
}

function pgAssistantSubmitApproval(runId, approvalId, approved, reason) {
  var ast = pgAssistantState();
  // Mark submitting on matching step.
  for (var i = ast.messages.length - 1; i >= 0; i--) {
    var steps = ast.messages[i].steps || [];
    for (var j = 0; j < steps.length; j++) {
      if (steps[j].approval && steps[j].approval.approvalId === approvalId) {
        steps[j].approval.submitting = true;
      }
    }
  }
  pgAssistantFlushRenderNow();
  var poster = typeof apiPost === 'function' ? apiPost : pgApiPost;
  return poster('/assistant/runs/' + encodeURIComponent(runId) + '/approvals/' + encodeURIComponent(approvalId), {
    approved: !!approved,
    reason: String(reason || '').trim(),
  }).then(function(res) {
    if (res && res.error) {
      pgToast(res.error, 'error');
    }
  }).catch(function(err) {
    pgToast((err && err.message) || String(err), 'error');
  });
}

function pgAssistantRenderStep(step) {
  var statusCls = 'pg-ast-step-' + (step.status || 'running');
  var icon = '⏳';
  if (step.status === 'ok') icon = '✓';
  else if (step.status === 'error') icon = '✕';
  else if (step.status === 'awaiting_approval') icon = '⚠';
  else if (step.status === 'rejected') icon = '⊘';

  var riskCls = 'pg-ast-risk-' + (step.risk || 'read');
  var durHtml = step.durationMs != null ? '<span class="pg-ast-step-dur">' + pgEscapeHtml(String(step.durationMs) + 'ms') + '</span>' : '';

  var argsJson = '';
  try { argsJson = JSON.stringify(step.arguments || {}, null, 2); } catch (e) { argsJson = '{}'; }
  var resJson = '';
  if (step.result != null) {
    try { resJson = JSON.stringify(step.result, null, 2); } catch (e) { resJson = String(step.result); }
    if (resJson.length > 6000) resJson = resJson.slice(0, 6000) + '\n... (truncated for display)';
  }

  var approvalHtml = '';
  if (step.approval) {
    var ap = step.approval;
    if (ap.state === 'pending') {
      approvalHtml =
        '<div class="pg-ast-approval pg-ast-approval-pending" data-approval-box="' + pgEscapeAttr(ap.approvalId) + '">' +
          '<div class="pg-ast-approval-head">' +
            '<strong>' + pgEscapeHtml(pgT('pgAssistantApprovalRequired')) + '</strong>' +
            '<span>' + pgEscapeHtml(ap.summary || step.name) + '</span>' +
          '</div>' +
          '<div class="pg-ast-approval-controls">' +
            '<input type="text" class="pg-ast-approval-reason" placeholder="' + pgEscapeAttr(pgT('pgAssistantRejectReason')) + '"' + (ap.submitting ? ' disabled' : '') + '>' +
            '<button type="button" class="pg-btn pg-ast-btn-approve" data-ast-action="approve" data-run-id="' + pgEscapeAttr(ap.runId) + '" data-approval-id="' + pgEscapeAttr(ap.approvalId) + '"' + (ap.submitting ? ' disabled' : '') + '>' + pgEscapeHtml(pgT('pgAssistantApprove')) + '</button>' +
            '<button type="button" class="pg-btn danger pg-ast-btn-reject" data-ast-action="reject" data-run-id="' + pgEscapeAttr(ap.runId) + '" data-approval-id="' + pgEscapeAttr(ap.approvalId) + '"' + (ap.submitting ? ' disabled' : '') + '>' + pgEscapeHtml(pgT('pgAssistantReject')) + '</button>' +
          '</div>' +
        '</div>';
    } else {
      var resolvedText = ap.state === 'approved'
        ? pgT('pgAssistantApproved')
        : (ap.state === 'timed_out' ? pgT('pgAssistantTimedOut') : pgT('pgAssistantRejected'));
      if (ap.decisionReason) resolvedText += ' — ' + ap.decisionReason;
      approvalHtml = '<div class="pg-ast-approval pg-ast-approval-' + pgEscapeAttr(ap.state) + '">' + pgEscapeHtml(resolvedText) + '</div>';
    }
  }

  var openAttr = (step.status === 'awaiting_approval' || step.status === 'error') ? ' open' : '';
  return (
    '<details class="pg-ast-step ' + pgEscapeAttr(statusCls) + '"' + openAttr + '>' +
      '<summary class="pg-ast-step-head">' +
        '<span class="pg-ast-step-icon">' + icon + '</span>' +
        '<code class="pg-ast-step-name">' + pgEscapeHtml(step.name) + '</code>' +
        (step.domain ? '<span class="pg-ast-badge">' + pgEscapeHtml(step.domain) + '</span>' : '') +
        '<span class="pg-ast-badge ' + pgEscapeAttr(riskCls) + '">' + pgEscapeHtml(step.risk || 'read') + '</span>' +
        durHtml +
      '</summary>' +
      '<div class="pg-ast-step-body">' +
        approvalHtml +
        '<div class="pg-ast-json-sec">' +
          '<div class="pg-ast-json-label">' + pgEscapeHtml(pgT('pgAssistantArgs')) + '</div>' +
          '<pre class="pg-ast-json"><code>' + pgEscapeHtml(argsJson) + '</code></pre>' +
        '</div>' +
        (resJson ? (
          '<div class="pg-ast-json-sec">' +
            '<div class="pg-ast-json-label">' + pgEscapeHtml(pgT('pgAssistantResult')) + (step.truncated ? ' (truncated)' : '') + '</div>' +
            '<pre class="pg-ast-json"><code>' + pgEscapeHtml(resJson) + '</code></pre>' +
          '</div>'
        ) : '') +
      '</div>' +
    '</details>'
  );
}

function pgAssistantRenderMessages() {
  var box = document.getElementById('pg-messages-0');
  if (!box || !pgIsAssistantMode()) return;
  var ast = pgAssistantState();

  if (!ast.messages.length) {
    var caps = ast.capabilities;
    var totalTools = caps ? (caps.totalTools || 0) : '…';
    var domCount = caps && caps.domains ? caps.domains.length : '…';
    var samples = [
      pgT('pgAssistantSample1'),
      pgT('pgAssistantSample2'),
      pgT('pgAssistantSample3'),
      pgT('pgAssistantSample4'),
    ];
    var chipsHtml = samples.map(function(s) {
      return '<button type="button" class="pg-ast-sample-chip" data-ast-sample="' + pgEscapeAttr(s) + '">' + pgEscapeHtml(s) + '</button>';
    }).join('');
    box.innerHTML =
      '<div class="pg-ast-empty">' +
        '<div class="pg-ast-empty-title">' + pgEscapeHtml(pgT('pgAssistantWelcomeTitle')) + '</div>' +
        '<div class="pg-ast-empty-sub">' + pgEscapeHtml(pgT('pgAssistantWelcomeSub', [String(totalTools), String(domCount)])) + '</div>' +
        '<div class="pg-ast-samples">' + chipsHtml + '</div>' +
      '</div>';
    pgAssistantBindContainerEvents(box);
    return;
  }

  var html = '';
  for (var idx = 0; idx < ast.messages.length; idx++) {
    var m = ast.messages[idx];
    var isUser = m.role === 'user';
    var inner = '';
    if (isUser) {
      inner = '<div class="pg-bubble">' + pgRenderMarkdown(m.content || '', true) + '</div>';
    } else {
      if (m.thinking) {
        var thinkingOpen = m.status === 'streaming' && !m.content && !m.steps.length;
        inner += '<details class="pg-ast-thinking"' + (thinkingOpen ? ' open' : '') + '>' +
          '<summary>' + pgEscapeHtml(pgT('pgThinkingLabel') || 'Thinking') + '</summary>' +
          '<div class="pg-ast-thinking-body">' + pgRenderMarkdown(m.thinking, false) + '</div>' +
        '</details>';
      }
      if (m.steps && m.steps.length) {
        inner += '<div class="pg-ast-steps">' + m.steps.map(pgAssistantRenderStep).join('') + '</div>';
      }
      if (m.status === 'loading' && !m.content && !m.thinking && (!m.steps || !m.steps.length)) {
        inner += '<div class="pg-bubble"><span class="pg-thinking-spinner"></span> ' + pgEscapeHtml(pgT('pgAssistantRunning')) + '</div>';
      } else {
        var bodyHtml = m.content ? pgRenderMarkdown(m.content, false) : '';
        if (m.error) {
          bodyHtml += (bodyHtml ? '<br>' : '') + '<div class="pg-ast-err">[' + pgEscapeHtml(pgT('pgError')) + '] ' + pgEscapeHtml(m.error) + '</div>';
        }
        if (bodyHtml) {
          inner += '<div class="pg-bubble' + (m.status === 'error' ? ' pg-bubble-error' : '') + '">' + bodyHtml + '</div>';
        }
      }
      var metaParts = [];
      if (m.model) metaParts.push(m.model);
      if (m.steps && m.steps.length) metaParts.push(m.steps.length + ' ' + pgT('pgAssistantStepsUnit'));
      if (m.durationMs != null) metaParts.push(pgFormatDuration(m.durationMs));
      var actionsHtml = '';
      if (m.reqId || (m.reqIds && m.reqIds.length)) {
        actionsHtml += '<button type="button" class="pg-action" data-ast-req-info="' + idx + '" data-tooltip="' + pgEscapeAttr(pgT('pgReqDetailTip')) + '">' + PG_ICON_INFO + '</button>';
      }
      if (m.content) {
        actionsHtml += '<button type="button" class="pg-action" data-ast-copy="' + idx + '" data-tooltip="' + pgEscapeAttr(pgT('pgCopy')) + '">' + PG_ICON_COPY + '</button>';
      }
      inner += '<div class="pg-msg-meta"><span>' + pgEscapeHtml(metaParts.join(' · ')) + '</span>' +
        (actionsHtml ? '<div class="pg-msg-actions">' + actionsHtml + '</div>' : '') +
      '</div>';
    }
    html += '<div class="pg-msg ' + (isUser ? 'user' : 'assistant') + '">' +
      '<div class="pg-bubble-wrap">' + inner + '</div>' +
    '</div>';
  }
  box.innerHTML = html;
  pgHighlight(box);
  pgPostProcessCode(box, ast.running);
  pgAssistantBindContainerEvents(box);
  pgScrollBottom(0);
}

function pgAssistantBindContainerEvents(box) {
  if (!box || box.__pgAstBound) return;
  box.__pgAstBound = true;
  box.addEventListener('click', function(e) {
    var sampleBtn = e.target && e.target.closest ? e.target.closest('[data-ast-sample]') : null;
    if (sampleBtn) {
      var prompt = sampleBtn.getAttribute('data-ast-sample') || '';
      if (prompt) pgAssistantSend(prompt);
      return;
    }
    var reqInfoBtn = e.target && e.target.closest ? e.target.closest('[data-ast-req-info]') : null;
    if (reqInfoBtn) {
      var rIdx = parseInt(reqInfoBtn.getAttribute('data-ast-req-info'), 10);
      var astR = pgAssistantState();
      var rMsg = astR.messages[rIdx];
      var rId = rMsg && (rMsg.reqId || (Array.isArray(rMsg.reqIds) && rMsg.reqIds[rMsg.reqIds.length - 1]));
      if (rId && typeof pgShowReqEntry === 'function') {
        pgShowReqEntry(rId, rMsg);
      }
      return;
    }
    var copyBtn = e.target && e.target.closest ? e.target.closest('[data-ast-copy]') : null;
    if (copyBtn) {
      var idx = parseInt(copyBtn.getAttribute('data-ast-copy'), 10);
      var ast = pgAssistantState();
      if (ast.messages[idx] && ast.messages[idx].content) {
        pgCopyToClipboard(ast.messages[idx].content, pgT('pgCopied'));
      }
      return;
    }
    var actBtn = e.target && e.target.closest ? e.target.closest('[data-ast-action]') : null;
    if (actBtn) {
      var act = actBtn.getAttribute('data-ast-action');
      var runId = actBtn.getAttribute('data-run-id') || '';
      var approvalId = actBtn.getAttribute('data-approval-id') || '';
      var wrap = actBtn.closest('[data-approval-box]');
      var reasonEl = wrap ? wrap.querySelector('.pg-ast-approval-reason') : null;
      var reason = reasonEl ? reasonEl.value : '';
      pgAssistantSubmitApproval(runId, approvalId, act === 'approve', reason);
    }
  });
}

function pgAssistantOpenCapabilitiesModal() {
  pgAssistantLoadCapabilities(true).then(function(caps) {
    if (!caps) {
      pgToast(pgT('pgAssistantCapsUnavailable'), 'warning');
      return;
    }
    var ast = pgAssistantState();
    var activeSet = {};
    (ast.activeDomains || []).forEach(function(d) { activeSet[d] = true; });
    var toolsByDomain = {};
    (caps.tools || []).forEach(function(t) {
      if (!toolsByDomain[t.domain]) toolsByDomain[t.domain] = [];
      toolsByDomain[t.domain].push(t);
    });
    var sections = (caps.domains || []).map(function(dom) {
      var list = toolsByDomain[dom.name] || [];
      var rows = list.map(function(t) {
        return '<div class="pg-ast-cap-row">' +
          '<div class="pg-ast-cap-row-head">' +
            '<code>' + pgEscapeHtml(t.name) + '</code>' +
            '<span class="pg-ast-badge pg-ast-risk-' + pgEscapeAttr(t.risk) + '">' + pgEscapeHtml(t.risk) + '</span>' +
            (t.coreDirect ? '<span class="pg-ast-badge pg-ast-core">core</span>' : '') +
            (t.restMethod && t.restPath ? '<span class="pg-ast-cap-rest">' + pgEscapeHtml(t.restMethod + ' ' + t.restPath) + '</span>' : '') +
          '</div>' +
          '<div class="pg-ast-cap-desc">' + pgEscapeHtml(t.description || '') + '</div>' +
        '</div>';
      }).join('');
      return '<details class="pg-ast-cap-domain"' + (activeSet[dom.name] ? ' open' : '') + '>' +
        '<summary><strong>' + pgEscapeHtml(dom.name) + '</strong> (' + dom.toolCount + ')' +
          (activeSet[dom.name] ? ' <span class="pg-ast-badge pg-ast-core">active</span>' : '') +
        '</summary>' +
        '<div class="pg-ast-cap-list">' + rows + '</div>' +
      '</details>';
    }).join('');

    var html =
      '<div class="pg-modal-header"><span>' + pgEscapeHtml(pgT('pgAssistantCapTitle')) + ' (' + (caps.totalTools || 0) + ')</span>' +
        '<button class="pg-btn" onclick="pgCloseModal()">✕</button></div>' +
      '<div class="pg-ast-cap-meta">' +
        '<span>Strategy: <strong>' + pgEscapeHtml(caps.defaultStrategy || 'hybrid') + '</strong></span>' +
        '<span>Policy: <strong>' + pgEscapeHtml(caps.defaultPolicy || 'tiered') + '</strong></span>' +
        '<span>Resources: <strong>' + (caps.totalResources || 0) + '</strong></span>' +
        (caps.harnessReadOnly ? '<span class="pg-ast-badge pg-ast-risk-destructive">harness.readOnly</span>' : '') +
      '</div>' +
      '<div class="pg-ast-cap-scroll">' + sections + '</div>';
    if (typeof pgShowModal === 'function') {
      pgShowModal(html, 'pg-modal-card pg-ast-cap-modal');
    }
  });
}
