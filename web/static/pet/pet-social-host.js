// ===================== TinyLab Pet Social Host Adapters =====================
// Host-specific adapters bridging zero-dependency pet-kit/ai-brain.js to
// TinyLab's /v1/chat/completions endpoint and /api/pet/instances/{id}/memory APIs.
// Intentionally lives under web/static/pet/ (NOT web/static/pet-kit/).
(function (root, factory) {
  var api = factory(root);
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  }
  if (root) {
    root.TinyLabPetSocialHost = api;
  }
})(typeof window !== 'undefined' ? window : (typeof globalThis !== 'undefined' ? globalThis : this), function (root) {
  'use strict';

  function extractMessageText(data) {
    var choice = data && Array.isArray(data.choices) ? data.choices[0] : null;
    if (!choice) return '';
    var msg = choice.message || choice.delta || null;
    if (msg && typeof msg.content === 'string') return msg.content;
    if (msg && Array.isArray(msg.content)) {
      var parts = [];
      for (var i = 0; i < msg.content.length; i++) {
        var part = msg.content[i];
        if (typeof part === 'string') parts.push(part);
        else if (part && typeof part.text === 'string') parts.push(part.text);
      }
      return parts.join('');
    }
    if (typeof choice.text === 'string') return choice.text;
    return '';
  }

  /**
   * Builds an llmAdapter compatible with PetKit.AiBrain using TinyLab's
   * non-streaming /v1/chat/completions proxy endpoint.
   */
  function createTinyLabLLMAdapter(opts) {
    opts = opts || {};
    var fetchFn = opts.fetch || (typeof fetch === 'function' ? fetch : null);
    var endpoint = opts.endpoint || '/v1/chat/completions';

    return {
      complete: async function (req) {
        req = req || {};
        var model = String(req.model || '').trim();
        if (!model) {
          throw new Error('pet social: model is required');
        }
        if (!fetchFn) {
          throw new Error('pet social: fetch unavailable');
        }
        var maxTokens = typeof req.maxTokens === 'number' && isFinite(req.maxTokens)
          ? Math.max(32, Math.min(240, Math.round(req.maxTokens)))
          : 180;
        var resp = await fetchFn(endpoint, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          signal: req.signal,
          body: JSON.stringify({
            model: model,
            messages: Array.isArray(req.messages) ? req.messages : [],
            stream: false,
            max_tokens: maxTokens
          })
        });
        var data = null;
        try {
          data = await resp.json();
        } catch (_) {
          data = null;
        }
        if (!resp.ok) {
          var errMsg = (data && data.error && (data.error.message || data.error)) || ('HTTP ' + resp.status);
          throw new Error(String(errMsg));
        }
        return extractMessageText(data);
      }
    };
  }

  /**
   * Builds a memoryStoreAdapter compatible with PetKit.AiBrain backed by
   * /api/pet/instances/{id}/memory and /reset.
   */
  function createTinyLabMemoryStoreAdapter(opts) {
    opts = opts || {};
    var getFn = opts.apiGet || (root && typeof root.apiGet === 'function' ? root.apiGet : null);
    var putFn = opts.apiPut || (root && typeof root.apiPut === 'function' ? root.apiPut : null);
    var postFn = opts.apiPost || (root && typeof root.apiPost === 'function' ? root.apiPost : null);

    function emptyDoc(id) {
      return {
        version: 1,
        instanceId: String(id || ''),
        relations: {},
        longTermNotes: [],
        recentMemories: [],
        lastCompactedAt: 0,
        updatedAt: 0
      };
    }

    return {
      load: async function (instanceId) {
        var id = String(instanceId || '').trim();
        if (!id || !getFn) return emptyDoc(id);
        var res = await getFn('/pet/instances/' + encodeURIComponent(id) + '/memory');
        if (!res || res.error) return emptyDoc(id);
        return res;
      },
      save: async function (instanceId, doc) {
        var id = String(instanceId || '').trim();
        if (!id || !putFn) return doc || emptyDoc(id);
        var res = await putFn('/pet/instances/' + encodeURIComponent(id) + '/memory', doc);
        if (!res || res.error) {
          throw new Error((res && res.error) || 'failed to save pet memory');
        }
        return res;
      },
      reset: async function (instanceId) {
        var id = String(instanceId || '').trim();
        if (!id || !postFn) return emptyDoc(id);
        var res = await postFn('/pet/instances/' + encodeURIComponent(id) + '/memory/reset', {});
        if (!res || res.error) {
          throw new Error((res && res.error) || 'failed to reset pet memory');
        }
        return res;
      }
    };
  }

  return {
    extractMessageText: extractMessageText,
    createTinyLabLLMAdapter: createTinyLabLLMAdapter,
    createTinyLabMemoryStoreAdapter: createTinyLabMemoryStoreAdapter
  };
});
