package app

import (
	"io"
	"net/http"

	"github.com/tinylab/tinylab/internal/jethub"
)

// bridgedAugmenter dispatches the single injected proxy.RequestAugmenter slot
// to the jethub bridge.
//
// ⚠️ The proxy exposes exactly ONE augmenter slot
// (Handler.SetRequestAugmenter). jethub (HTTP protocol bridge) is the only
// hub that needs it; non-jethub provider IDs pass through untouched (the
// jethub manager itself ignores IDs outside its jethub- prefix).
//
// It implements all three optional capabilities (RequestCustomizer,
// ResponseInterceptor, plus the base Augment) so the proxy's type assertions
// succeed.
type bridgedAugmenter struct {
	jethub *jethub.Manager
}

func (b *bridgedAugmenter) Augment(r *http.Request, body []byte, providerID, keyID, upstreamModel string) ([]byte, error) {
	if b.jethub != nil {
		return b.jethub.Augment(r, body, providerID, keyID, upstreamModel)
	}
	return body, nil
}

func (b *bridgedAugmenter) Customize(r *http.Request, body []byte, providerID, keyID, upstreamModel string) (string, []byte, error) {
	if b.jethub != nil {
		return b.jethub.Customize(r, body, providerID, keyID, upstreamModel)
	}
	return "", body, nil
}

func (b *bridgedAugmenter) InterceptResponse(clientReq *http.Request, resp *http.Response, providerID, keyID, upstreamModel string, isStream bool) (io.Reader, int64, error) {
	if b.jethub != nil {
		return b.jethub.InterceptResponse(clientReq, resp, providerID, keyID, upstreamModel, isStream)
	}
	return nil, 0, nil
}
