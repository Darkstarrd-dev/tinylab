package pet

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

// Register mounts all /api/pet/* endpoints on r (already scoped to /api/pet).
// Read-only state/SSE/asset routes accept either authMW or the process-local
// native pet window token; mutating routes strictly require authMW.
func (h *Handler) Register(r chi.Router, authMW func(http.Handler) http.Handler) {
	r.Group(func(r chi.Router) {
		r.Use(h.readAuthMiddleware(authMW))
		r.Get("/state", h.getState)
		r.Get("/events", h.streamEvents)
		r.Get("/assets/{id}/{fileName}", h.serveAsset)
	})

	r.Group(func(r chi.Router) {
		if authMW != nil {
			r.Use(authMW)
		}
		r.Patch("/config", h.patchConfig)
		r.Post("/wake", h.wake)
		r.Post("/action", h.triggerAction)
		r.Post("/ack", h.acknowledge)
		r.Post("/import/image", h.importImage)
		r.Post("/import/bundle", h.importBundle)
		r.Delete("/custom/{id}", h.deleteCustomPet)
	})
}
