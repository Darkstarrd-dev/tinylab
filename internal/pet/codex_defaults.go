package pet

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/tinylab/tinylab/internal/config"
)

// Codex .codex-pet spritesheet defaults, mirroring Orca's codex-pet-sprite-defaults.ts
// so standard 192x208 8-column 9-row Codex pet bundles work out of the box.
const (
	CodexPetSpritesheetPath  = "spritesheet.webp"
	CodexPetFrameWidth       = 192
	CodexPetFrameHeight      = 208
	CodexPetDefaultAnimation = "idle"
	CodexPetDefaultFPS       = 8.0
	CodexPetDefaultColumns   = 8
)

var codexSpritesheetPathRe = regexp.MustCompile(`(?i)(^|[/\\])spritesheet\.webp$`)

// PetManifestFrame declares uniform cell dimensions in pet.json.
type PetManifestFrame struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

// PetManifestSheet declares one named spritesheet entry in an extended pet.json.
type PetManifestSheet struct {
	Path            string            `json:"path,omitempty"`
	SpritesheetPath string            `json:"spritesheetPath,omitempty"`
	Frame           *PetManifestFrame `json:"frame,omitempty"`
	FPS             *float64          `json:"fps,omitempty"`
}

// EffectivePath returns the sheet's declared relative path, accepting either
// "path" or "spritesheetPath" for authoring convenience.
func (s PetManifestSheet) EffectivePath() string {
	if p := strings.TrimSpace(s.Path); p != "" {
		return p
	}
	return strings.TrimSpace(s.SpritesheetPath)
}

// TriggerTargets decodes a trigger mapping value in pet.json that may be
// either a single animation name ("happy") or a prioritized list (["happy", "waving"]).
type TriggerTargets []string

// UnmarshalJSON accepts either a JSON string or a JSON array of strings.
func (t *TriggerTargets) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*t = nil
		return nil
	}
	if strings.HasPrefix(trimmed, "\"") {
		var single string
		if err := json.Unmarshal(data, &single); err != nil {
			return err
		}
		if s := strings.TrimSpace(single); s != "" {
			*t = TriggerTargets{s}
		} else {
			*t = nil
		}
		return nil
	}
	var list []string
	if err := json.Unmarshal(data, &list); err != nil {
		return fmt.Errorf("trigger target must be string or string array: %w", err)
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s := strings.TrimSpace(item); s != "" {
			out = append(out, s)
		}
	}
	*t = out
	return nil
}

// PetManifest represents the validated subset of a .codex-pet pet.json manifest,
// supporting both standard single-sheet Codex manifests and extended multi-sheet,
// dynamic-action manifests with optional scenario trigger mappings.
// Additional generator metadata keys are tolerated by JSON decoding.
type PetManifest struct {
	SchemaVersion    int                               `json:"schemaVersion,omitempty"`
	ID               string                            `json:"id,omitempty"`
	DisplayName      string                            `json:"displayName,omitempty"`
	Description      string                            `json:"description,omitempty"`
	SpritesheetPath  string                            `json:"spritesheetPath,omitempty"`
	Frame            *PetManifestFrame                 `json:"frame,omitempty"`
	FPS              *float64                          `json:"fps,omitempty"`
	DefaultAnimation string                            `json:"defaultAnimation,omitempty"`
	Sheets           map[string]PetManifestSheet       `json:"sheets,omitempty"`
	Animations       map[string]config.SpriteAnimation `json:"animations,omitempty"`
	Triggers         map[string]TriggerTargets         `json:"triggers,omitempty"`
}

func appStateDurations(frames int, frameMs, finalMs float64) []float64 {
	out := make([]float64, frames)
	for i := 0; i < frames; i++ {
		if i == frames-1 {
			out[i] = finalMs
		} else {
			out[i] = frameMs
		}
	}
	return out
}

// CodexPetAnimations returns a fresh copy of the canonical 9-row Codex CLI
// pet animation definitions with per-frame hold durations.
func CodexPetAnimations() map[string]config.SpriteAnimation {
	return map[string]config.SpriteAnimation{
		"idle":          {Row: 0, Frames: 6, FrameDurationsMs: []float64{1680, 660, 660, 840, 840, 1920}},
		"running-right": {Row: 1, Frames: 8, FrameDurationsMs: appStateDurations(8, 120, 220)},
		"running-left":  {Row: 2, Frames: 8, FrameDurationsMs: appStateDurations(8, 120, 220)},
		"waving":        {Row: 3, Frames: 4, FrameDurationsMs: appStateDurations(4, 140, 280)},
		"jumping":       {Row: 4, Frames: 5, FrameDurationsMs: appStateDurations(5, 140, 280)},
		"failed":        {Row: 5, Frames: 8, FrameDurationsMs: appStateDurations(8, 140, 240)},
		"waiting":       {Row: 6, Frames: 6, FrameDurationsMs: appStateDurations(6, 150, 260)},
		"running":       {Row: 7, Frames: 6, FrameDurationsMs: appStateDurations(6, 120, 220)},
		"review":        {Row: 8, Frames: 6, FrameDurationsMs: appStateDurations(6, 150, 280)},
	}
}

// CodexAnimationsAtUniformFPS builds the 9 standard Codex rows with uniform
// per-frame holds matching an explicit manifest fps.
func CodexAnimationsAtUniformFPS(fps float64) map[string]config.SpriteAnimation {
	if fps <= 0 {
		fps = CodexPetDefaultFPS
	}
	frameMs := 1000.0 / fps
	base := CodexPetAnimations()
	out := make(map[string]config.SpriteAnimation, len(base))
	for name, anim := range base {
		durs := make([]float64, anim.Frames)
		for i := range durs {
			durs[i] = frameMs
		}
		out[name] = config.SpriteAnimation{
			Row:              anim.Row,
			Frames:           anim.Frames,
			FrameDurationsMs: durs,
		}
	}
	return out
}

func isCodexPetSpritePath(p string) bool {
	return strings.TrimSpace(p) == "" || codexSpritesheetPathRe.MatchString(p)
}

// ApplyCodexPetDefaults fills Codex 192x208 8x9 layout defaults when a bundle
// uses spritesheet.webp without explicit sheets/frame/animations declarations.
func ApplyCodexPetDefaults(m *PetManifest) {
	if m == nil {
		return
	}
	hasSheets := len(m.Sheets) > 0
	shouldApply := !hasSheets &&
		isCodexPetSpritePath(m.SpritesheetPath) &&
		m.Frame == nil &&
		len(m.Animations) == 0

	if !hasSheets && strings.TrimSpace(m.SpritesheetPath) == "" {
		m.SpritesheetPath = CodexPetSpritesheetPath
	}
	if !shouldApply {
		return
	}
	m.Frame = &PetManifestFrame{
		Width:  CodexPetFrameWidth,
		Height: CodexPetFrameHeight,
	}
	if m.DefaultAnimation == "" {
		m.DefaultAnimation = CodexPetDefaultAnimation
	}
	if m.FPS == nil {
		def := CodexPetDefaultFPS
		m.FPS = &def
		m.Animations = CodexPetAnimations()
	} else {
		m.Animations = CodexAnimationsAtUniformFPS(*m.FPS)
	}
}
