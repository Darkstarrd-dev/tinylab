// Package pet implements TinyLab's in-window desktop pet visual companion backend:
// pure-function Assistant state reduction, .codex-pet bundle and single-image
// asset validation/storage under {configDir}/pets/, v3 manifest extension read-only
// passthrough, compact per-instance memory persistence, and live SSE coordination.
package pet

import (
	"github.com/tinylab/tinylab/internal/config"
)

// BaseAnimation identifies the Assistant-driven animation track before
// transient pointer overrides (drag running-left/running-right, hover jumping).
type BaseAnimation string

const (
	AnimWaiting BaseAnimation = "waiting"
	AnimRunning BaseAnimation = "running"
	AnimFailed  BaseAnimation = "failed"
	AnimReview  BaseAnimation = "review"
	AnimWaving  BaseAnimation = "waving"
	AnimIdle    BaseAnimation = "idle"
)

// DefaultErrorHoldMs keeps the failed animation visible for 15 seconds unless
// acknowledged sooner or superseded by higher-priority Assistant activity.
const DefaultErrorHoldMs int64 = 15_000

// DefaultWaveDurationMs is the default duration of a wake/greet wave.
const DefaultWaveDurationMs int64 = 3_000

// StateInput captures the signals fed into the pure state reducer.
type StateInput struct {
	PendingApprovals int
	ActiveRuns       int
	ActiveAction     string
	ActionUntil      int64
	LastErrorAt      int64
	LastErrorAckAt   int64
	ErrorHoldMs      int64
	LastCompletedAt  int64
	LastReviewedAt   int64
	WavingUntil      int64
	Now              int64
}

// ReduceBaseAnimation computes the canonical base animation using strict
// priority order:
//
//	waiting (pending approvals) > running (active runs) > activeAction (dynamic trigger)
//	> failed (recent unacked error) > review (unviewed completion) > waving (wake/greet) > idle
func ReduceBaseAnimation(in StateInput) BaseAnimation {
	if in.PendingApprovals > 0 {
		return AnimWaiting
	}
	if in.ActiveRuns > 0 {
		return AnimRunning
	}
	if in.ActiveAction != "" && (in.ActionUntil == 0 || in.ActionUntil > in.Now) {
		return BaseAnimation(in.ActiveAction)
	}
	if in.LastErrorAt > 0 && in.LastErrorAt > in.LastErrorAckAt {
		if in.ErrorHoldMs <= 0 || in.Now-in.LastErrorAt <= in.ErrorHoldMs {
			return AnimFailed
		}
	}
	if in.LastCompletedAt > 0 && in.LastCompletedAt > in.LastReviewedAt {
		return AnimReview
	}
	if in.WavingUntil > in.Now {
		return AnimWaving
	}
	return AnimIdle
}

// BuiltinPet describes an embedded default pet asset served from web/static/pet/.
type BuiltinPet struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	URL      string `json:"url"`
	MimeType string `json:"mimeType"`
}

// BuiltinPets returns the list of built-in default pets bundled with TinyLab.
func BuiltinPets() []BuiltinPet {
	return []BuiltinPet{
		{
			ID:       config.DefaultBuiltinID,
			Label:    "TinyLab Bot",
			URL:      "/pet/builtin-tinylab.svg",
			MimeType: "image/svg+xml",
		},
		{
			ID:       "builtin-neko",
			Label:    "Pixel Neko",
			URL:      "/pet/builtin-neko.svg",
			MimeType: "image/svg+xml",
		},
	}
}

// BuiltinManifestExtras returns default v3 extension metadata summaries for
// TinyLab's built-in pet assets.
func BuiltinManifestExtras(id string) (map[string]any, bool) {
	switch id {
	case config.DefaultBuiltinID:
		return map[string]any{
			"schemaVersion": 3,
			"description":   "TinyLab built-in balanced shoto companion.",
			"persona": map[string]any{
				"defaultName": "TinyLab Bot",
				"traits": map[string]any{
					"liveliness":  0.65,
					"aggression":  0.45,
					"sociability": 0.75,
					"caution":     0.55,
				},
			},
			"combat": map[string]any{
				"archetype":    "shoto",
				"buttonLayout": "4btn",
			},
		}, true
	case "builtin-neko":
		return map[string]any{
			"schemaVersion": 3,
			"description":   "TinyLab built-in agile rushdown feline companion.",
			"persona": map[string]any{
				"defaultName": "Pixel Neko",
				"traits": map[string]any{
					"liveliness":  0.85,
					"aggression":  0.60,
					"sociability": 0.80,
					"caution":     0.40,
				},
			},
			"combat": map[string]any{
				"archetype":    "rushdown",
				"buttonLayout": "4btn",
			},
		}, true
	default:
		return nil, false
	}
}

// InstanceRuntimeState captures the live animation state and counters for a
// single pet instance on the in-window stage.
type InstanceRuntimeState struct {
	BaseAnimation    BaseAnimation `json:"baseAnimation"`
	ActiveAction     string        `json:"activeAction,omitempty"`
	ActionUntil      int64         `json:"actionUntil,omitempty"`
	ActiveRuns       int           `json:"activeRuns"`
	PendingApprovals int           `json:"pendingApprovals"`
	Unreviewed       bool          `json:"unreviewed"`
	LastError        string        `json:"lastError,omitempty"`
	LastErrorAt      int64         `json:"lastErrorAt,omitempty"`
	LastCompletedAt  int64         `json:"lastCompletedAt,omitempty"`
	WavingUntil      int64         `json:"wavingUntil,omitempty"`
}

// Snapshot is the immutable state payload broadcast over SSE (/api/pet/events)
// and returned by GET /api/pet/state. Top-level runtime fields mirror the
// primary instance for backward compatibility with single-pet consumers.
type Snapshot struct {
	Version          int64                           `json:"version"`
	BaseAnimation    BaseAnimation                   `json:"baseAnimation"`
	ActiveAction     string                          `json:"activeAction,omitempty"`
	ActionUntil      int64                           `json:"actionUntil,omitempty"`
	ActiveRuns       int                             `json:"activeRuns"`
	PendingApprovals int                             `json:"pendingApprovals"`
	Unreviewed       bool                            `json:"unreviewed"`
	LastError        string                          `json:"lastError,omitempty"`
	LastErrorAt      int64                           `json:"lastErrorAt,omitempty"`
	LastCompletedAt  int64                           `json:"lastCompletedAt,omitempty"`
	WavingUntil      int64                           `json:"wavingUntil,omitempty"`
	InstanceStates   map[string]InstanceRuntimeState `json:"instanceStates,omitempty"`
	Config           config.PetConfig                `json:"config"`
	BuiltinPets      []BuiltinPet                    `json:"builtinPets"`
}
