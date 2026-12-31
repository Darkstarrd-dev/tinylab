package pet

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

// Register mounts all /api/pet/* endpoints on r (already scoped to /api/pet).
// Every route is protected by the standard authMW management middleware.
func (h *Handler) Register(r chi.Router, authMW func(http.Handler) http.Handler) {
	r.Group(func(r chi.Router) {
		if authMW != nil {
			r.Use(authMW)
		}
		r.Get("/state", h.getState)
		r.Get("/events", h.streamEvents)
		r.Get("/assets/{id}/{fileName}", h.serveAsset)
		r.Get("/manifest/{id}", h.getManifest)
		r.Get("/export/{id}", h.exportPet)

		r.Patch("/config", h.patchConfig)
		r.Post("/wake", h.wake)
		r.Post("/action", h.triggerAction)
		r.Post("/ack", h.acknowledge)
		r.Post("/open-guide", h.openGuide)
		r.Post("/import/image", h.importImage)
		r.Post("/import/bundle", h.importBundle)
		r.Delete("/custom/{id}", h.deleteCustomPet)

		r.Post("/instances", h.createInstance)
		r.Patch("/instances/{id}", h.patchInstance)
		r.Delete("/instances/{id}", h.deleteInstance)
		r.Get("/instances/{id}/memory", h.getInstanceMemory)
		r.Put("/instances/{id}/memory", h.putInstanceMemory)
		r.Post("/instances/{id}/memory/reset", h.resetInstanceMemory)
	})
}
