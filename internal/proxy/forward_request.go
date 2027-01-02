package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/tinylab/tinylab/internal/combo"
	"github.com/tinylab/tinylab/internal/util"
)

func (h *Handler) handleProxy(w http.ResponseWriter, r *http.Request, path string, entryFormat combo.EntryFormat) {
	defer r.Body.Close()
	// 32 MB 代理请求体上限（LLM prompt 可能很大，32MB 足够）
	r.Body = http.MaxBytesReader(w, r.Body, 32<<20)
	bodyBytes, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "failed to read request body")
		return
	}

	// multipart/form-data（图像编辑等）：不做 JSON 解析，只提取 model 字段
	// 用于路由；请求体保持原样转发（model 字段在解析后重写为上游模型）。
	isMultipart := strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/")

	var parsed map[string]any
	modelStr := ""
	isStream := false
	msgCount := 0
	sessionKey := ""
	if isMultipart {
		m, merr := multipartModelField(bodyBytes, r.Header.Get("Content-Type"))
		if merr != nil {
			writeError(w, http.StatusBadRequest, "invalid multipart body: "+merr.Error())
			return
		}
		modelStr = m
		if modelStr == "" {
			writeError(w, http.StatusBadRequest, "missing 'model' field")
			return
		}
		// parsed 保持 nil：forwardAttempt 对 nil parsed 跳过 JSON 改写，
		// 原样转发 bodyBytes。
	} else {
		if err := json.Unmarshal(bodyBytes, &parsed); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		modelStr, _ = parsed["model"].(string)
		if modelStr == "" {
			writeError(w, http.StatusBadRequest, "missing 'model' field")
			return
		}
		if s, ok := parsed["stream"].(bool); ok {
			isStream = s
		}
		if msgs, ok := parsed["messages"].([]any); ok {
			msgCount = len(msgs)
		}
		// sessionKey is an inferred per-conversation hash (system + first user
		// message root). Empty for single-shot/non-chat requests → ungrouped.
		sessionKey = sessionKeyFromMessages(parsed)
	}

	// multipart 不参与 Combo/QuickSlot 路由（图像编辑是单目标调用）。
	origModelStr := modelStr
	for reroute := 0; ; reroute++ {
		var rw *routeWatch
		if !isMultipart && h.routeWatch != nil && reroute < maxRouteReroutes {
			rw = &routeWatch{}
		}
		modelStr = origModelStr

		if !isMultipart {
			if rw != nil {
				rw.watchCombo(h.routeWatch, modelStr)
			}
			if h.comboRes.IsComboName(modelStr) {
				if h.handleComboWatch(w, r, modelStr, bodyBytes, parsed, isStream, msgCount, path, entryFormat, sessionKey, rw) {
					r.Header.Del(RetryDropHeaderMarker)
					continue
				}
				return
			}
			// Not a combo name yet; clear combo watch before checking quickslot.
			if rw != nil {
				rw.comboName, rw.comboVer, rw.comboCh = "", 0, nil
			}
		}

		if !isMultipart {
			if rw != nil {
				rw.watchQuickSlot(h.routeWatch, modelStr)
			}
			if qs, ok := h.quickSlots.GetQuickSlotByName(modelStr); ok {
				if rw != nil && rw.stale() {
					r.Header.Del(RetryDropHeaderMarker)
					continue
				}
				resolved, qerr := resolveQuickSlotModel(qs)
				if qerr != nil {
					writeError(w, http.StatusBadRequest, qerr.Error())
					return
				}
				modelStr = resolved
			} else if rw != nil {
				// Not a quickslot name; clear quickslot watch.
				rw.qsName, rw.qsVer, rw.qsCh = "", 0, nil
			}
		}

		if !isMultipart {
			if rw != nil {
				rw.watchCombo(h.routeWatch, modelStr)
			}
			if h.comboRes.IsComboName(modelStr) {
				if h.handleComboWatch(w, r, modelStr, bodyBytes, parsed, isStream, msgCount, path, entryFormat, sessionKey, rw) {
					r.Header.Del(RetryDropHeaderMarker)
					continue
				}
				return
			}
			if rw != nil {
				rw.comboName, rw.comboVer, rw.comboCh = "", 0, nil
			}
		}

		providerID, upstreamModel := util.SplitModel(modelStr)
		if providerID == "" {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid model format: %s (expected provider/model)", modelStr))
			return
		}

		// Resolve prefix to actual provider ID
		provider, ok := h.providers.GetProviderByPrefix(providerID)
		if !ok {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("unknown provider prefix: %s", providerID))
			return
		}
		providerID = provider.ID

		// Clean up potential duplicate provider prefix/ID in upstreamModel
		for {
			trimmed := false
			if provider.Prefix != "" && strings.HasPrefix(upstreamModel, provider.Prefix+"/") {
				upstreamModel = strings.TrimPrefix(upstreamModel, provider.Prefix+"/")
				trimmed = true
			}
			if provider.ID != "" && strings.HasPrefix(upstreamModel, provider.ID+"/") {
				upstreamModel = strings.TrimPrefix(upstreamModel, provider.ID+"/")
				trimmed = true
			}
			if !trimmed {
				break
			}
		}

		// NOTE: entry-format ↔ provider protocol matching was removed. TinyLab
		// fronts aggregating proxies (e.g. newapi / 2api) that serve multiple
		// protocols from the same provider, and capabilities are per-model rather
		// than per-provider. Whatever protocol the client requests, the proxy
		// forwards it upstream; rejection (if any) is the upstream's call, not ours.
		// The anthropic vs OpenAI upstream construction is still chosen by
		// entryFormat (see forwardUpstream), so proto routing continues to work.

		// Resolve alias to real model ID: if the user specified an alias, find
		// the actual model ID before forwarding to the upstream.
		originalModel := upstreamModel
		if realID, found := h.aliases.ResolveModelAlias(provider.Prefix, upstreamModel); found {
			upstreamModel = realID
		}

		// multipart：把请求体中的 model 字段重写为解析后的上游模型（与 JSON
		// 路径的 parsed["model"] 重写语义一致）。
		if isMultipart {
			nb, rerr := rewriteMultipartModelField(bodyBytes, r.Header.Get("Content-Type"), upstreamModel)
			if rerr != nil {
				writeError(w, http.StatusBadRequest, "failed to rewrite multipart model field: "+rerr.Error())
				return
			}
			bodyBytes = nb
		}

		// NIM providers must not participate in Combo routing: the model name
		// carries a nv/* prefix and never matches a combo name, so no combo
		// resolution is attempted for them — fall through to the forward path.
		// 活跃 routeWatch（QuickSlot 在途可触发 reroute）时深拷贝 parsed，防止原目标改写泄漏到新目标；
		// 纯直连单目标（rw 未激活）跳过 cloneJSONValue 以节省热路径分配。
		outcome, reqID := h.forwardWithRetryOpt(w, r, providerID, upstreamModel, path, bodyBytes, parsed, isStream, msgCount, "", provider.Name, entryFormat, originalModel, sessionKey, rw, rw.active())
		switch outcome {
		case forwardRerouted:
			r.Header.Del(RetryDropHeaderMarker)
			continue
		case forwardWritten, forwardAborted:
			return
		default:
			if r.Context().Err() != nil {
				// Client is gone (F-01 silent exit); the 502 would never arrive.
				return
			}
			if rw != nil && rw.stale() {
				r.Header.Del(RetryDropHeaderMarker)
				continue
			}
			writeProxyError(w, reqID, nil, http.StatusBadGateway, "all keys exhausted")
			return
		}
	}
}
