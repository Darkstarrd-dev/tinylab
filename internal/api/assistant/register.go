package assistant

import (
	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/owner"
)

// Register mounts all /api/assistant/* endpoints on the provided chi router.
func (h *Handler) Register(r chi.Router) {
	r.Use(owner.Middleware)

	// Intelligent assistant foundation endpoints
	r.Get("/capabilities", h.getCapabilities)
	r.Get("/sessions", h.listSessions)
	r.Post("/sessions", h.createSession)
	r.Get("/sessions/{id}", h.getSession)
	r.Delete("/sessions/{id}", h.deleteSession)
	r.Get("/sessions/{id}/log", h.getSessionLog)
	r.Post("/sessions/{id}/log/save", h.saveSessionLog)
	r.Post("/sessions/{id}/analyze", h.analyzeSession)
	r.Post("/runs", h.startRun)
	r.Post("/runs/{runId}/approvals/{approvalId}", h.resolveApproval)
	r.Post("/runs/{runId}/cancel", h.cancelRun)
	r.Get("/media/{mediaId}", h.getMedia)

	// Spritesheet serving (retained for Demo 2D testbed / Survivor game plugin)
	r.Post("/sheet-preview", h.sheetPreviewRegister)
	r.Get("/sheet-preview/{id}", h.sheetPreviewServe)
	r.Get("/sheet-image/{name}", h.sheetImageServe)
}
