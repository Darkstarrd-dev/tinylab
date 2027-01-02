package registry

import (
	"strings"

	"github.com/tinylab/tinylab/internal/config"
)

func sanitizeQuickSlotModels(models []string) []string {
	if len(models) == 0 {
		return models
	}
	out := make([]string, len(models))
	for i, m := range models {
		parts := strings.Split(m, "/")
		for len(parts) > 2 && parts[0] == parts[1] {
			parts = parts[1:]
		}
		out[i] = strings.Join(parts, "/")
	}
	return out
}

// --- QuickSlots ---

func (r *Registry) ListQuickSlots() []config.QuickSlot {
	r.cfgMu.RLock()
	defer r.cfgMu.RUnlock()
	out := make([]config.QuickSlot, len(r.config.QuickSlots))
	copy(out, r.config.QuickSlots)
	return out
}

// GetQuickSlotByName returns a pointer to the quickslot with the given name.
func (r *Registry) GetQuickSlotByName(name string) (*config.QuickSlot, bool) {
	r.cfgMu.RLock()
	defer r.cfgMu.RUnlock()
	if r.config == nil {
		return nil, false
	}
	if idx, ok := r.quickSlotsByName[name]; ok && idx >= 0 && idx < len(r.config.QuickSlots) && r.config.QuickSlots[idx].Name == name {
		qs := r.config.QuickSlots[idx]
		return &qs, true
	}
	return nil, false
}

// GetQuickSlot returns a pointer to the quickslot with the given ID.
func (r *Registry) GetQuickSlot(id string) (*config.QuickSlot, bool) {
	r.cfgMu.RLock()
	defer r.cfgMu.RUnlock()
	for i := range r.config.QuickSlots {
		if r.config.QuickSlots[i].ID == id {
			qs := r.config.QuickSlots[i]
			return &qs, true
		}
	}
	return nil, false
}

// HasQuickSlot reports whether a quickslot with the given ID already exists.
func (r *Registry) HasQuickSlot(id string) bool {
	r.cfgMu.RLock()
	defer r.cfgMu.RUnlock()
	for i := range r.config.QuickSlots {
		if r.config.QuickSlots[i].ID == id {
			return true
		}
	}
	return false
}

func (r *Registry) AddQuickSlot(qs config.QuickSlot) {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	qs.Models = sanitizeQuickSlotModels(qs.Models)
	qs.DisabledModels = sanitizeQuickSlotModels(qs.DisabledModels)
	r.config.QuickSlots = append(r.config.QuickSlots, qs)
	r.rebuildQuickSlotIndexesLocked()
	r.route.notifyQuickSlot(qs.Name)
}

func (r *Registry) UpdateQuickSlot(id string, updates config.QuickSlot) bool {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	for i := range r.config.QuickSlots {
		if r.config.QuickSlots[i].ID == id {
			prev := r.config.QuickSlots[i]
			updates.Models = sanitizeQuickSlotModels(updates.Models)
			updates.DisabledModels = sanitizeQuickSlotModels(updates.DisabledModels)
			changed := !quickSlotRoutingEqual(prev, updates)
			r.config.QuickSlots[i].Name = updates.Name
			r.config.QuickSlots[i].Models = updates.Models
			r.config.QuickSlots[i].Disabled = updates.Disabled
			r.config.QuickSlots[i].DisabledModels = updates.DisabledModels
			r.config.QuickSlots[i].Order = updates.Order
			r.config.QuickSlots[i].SelectedIndex = updates.SelectedIndex
			if prev.Name != updates.Name {
				r.rebuildQuickSlotIndexesLocked()
			}
			if changed {
				if prev.Name != updates.Name {
					r.route.notifyQuickSlot(prev.Name, updates.Name)
				} else {
					r.route.notifyQuickSlot(updates.Name)
				}
			}
			return true
		}
	}
	return false
}

// SetQuickSlotSelectedIndex atomically sets the SelectedIndex of a quickslot,
// clamping it to the models slice (out-of-range values snap to the nearest
// valid index; an empty model list stays 0). Returns the updated quickslot and
// whether the id matched. Unlike a full UpdateQuickSlot PUT this cannot race
// with concurrent selection changes.
func (r *Registry) SetQuickSlotSelectedIndex(id string, idx int) (config.QuickSlot, bool) {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	for i := range r.config.QuickSlots {
		if r.config.QuickSlots[i].ID == id {
			prevIdx := r.config.QuickSlots[i].SelectedIndex
			models := r.config.QuickSlots[i].Models
			if len(models) == 0 {
				r.config.QuickSlots[i].SelectedIndex = 0
			} else if idx < 0 {
				r.config.QuickSlots[i].SelectedIndex = 0
			} else if idx >= len(models) {
				r.config.QuickSlots[i].SelectedIndex = len(models) - 1
			} else {
				r.config.QuickSlots[i].SelectedIndex = idx
			}
			if r.config.QuickSlots[i].SelectedIndex != prevIdx {
				r.route.notifyQuickSlot(r.config.QuickSlots[i].Name)
			}
			return r.config.QuickSlots[i], true
		}
	}
	return config.QuickSlot{}, false
}

func (r *Registry) DeleteQuickSlot(id string) bool {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	for i, qs := range r.config.QuickSlots {
		if qs.ID == id {
			deletedName := qs.Name
			r.config.QuickSlots = append(r.config.QuickSlots[:i], r.config.QuickSlots[i+1:]...)
			r.rebuildQuickSlotIndexesLocked()
			r.route.notifyQuickSlot(deletedName)
			return true
		}
	}
	return false
}

// ReorderQuickSlots reorders r.config.QuickSlots to follow ids and assigns
// sequential 1-based Order values (1, 2, ...). Any existing quickslots not
// listed in ids are preserved at the end in their previous Order sequence.
// Duplicate or unknown IDs in ids are ignored.
func (r *Registry) ReorderQuickSlots(ids []string) {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	if len(r.config.QuickSlots) == 0 || len(ids) == 0 {
		return
	}
	byID := make(map[string]config.QuickSlot, len(r.config.QuickSlots))
	for _, qs := range r.config.QuickSlots {
		byID[qs.ID] = qs
	}
	seen := make(map[string]bool, len(r.config.QuickSlots))
	reordered := make([]config.QuickSlot, 0, len(r.config.QuickSlots))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		if qs, ok := byID[id]; ok {
			reordered = append(reordered, qs)
			seen[id] = true
		}
	}
	// Preserve unlisted quickslots in ascending Order (stable).
	rest := make([]config.QuickSlot, 0, len(r.config.QuickSlots)-len(reordered))
	for _, qs := range r.config.QuickSlots {
		if !seen[qs.ID] {
			rest = append(rest, qs)
		}
	}
	for i := 1; i < len(rest); i++ {
		for j := i; j > 0 && rest[j].Order < rest[j-1].Order; j-- {
			rest[j], rest[j-1] = rest[j-1], rest[j]
		}
	}
	reordered = append(reordered, rest...)
	for i := range reordered {
		reordered[i].Order = i + 1
	}
	r.config.QuickSlots = reordered
	r.rebuildQuickSlotIndexesLocked()
}

// --- QuickSlot Presets ---

// ListQuickSlotPresets returns all saved QuickSlot presets.
func (r *Registry) ListQuickSlotPresets() []config.QuickSlotPreset {
	r.cfgMu.RLock()
	defer r.cfgMu.RUnlock()
	out := make([]config.QuickSlotPreset, len(r.config.QuickSlotPresets))
	copy(out, r.config.QuickSlotPresets)
	return out
}

// AddQuickSlotPreset snapshots the current QuickSlot configurations and saves
// them as a named preset. If a preset with the same name already exists, it is
// overwritten.
func (r *Registry) AddQuickSlotPreset(name string) {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	slots := make([]config.QuickSlotPresetSlot, len(r.config.QuickSlots))
	for i, qs := range r.config.QuickSlots {
		models := make([]string, len(qs.Models))
		copy(models, qs.Models)
		slots[i] = config.QuickSlotPresetSlot{
			QsID:          qs.ID,
			Models:        models,
			SelectedIndex: qs.SelectedIndex,
		}
	}
	// 覆盖同名 preset
	for i, p := range r.config.QuickSlotPresets {
		if p.Name == name {
			r.config.QuickSlotPresets[i].Slots = slots
			return
		}
	}
	r.config.QuickSlotPresets = append(r.config.QuickSlotPresets, config.QuickSlotPreset{
		Name:  name,
		Slots: slots,
	})
}

// DeleteQuickSlotPreset removes a preset by name.
func (r *Registry) DeleteQuickSlotPreset(name string) bool {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	for i, p := range r.config.QuickSlotPresets {
		if p.Name == name {
			r.config.QuickSlotPresets = append(
				r.config.QuickSlotPresets[:i],
				r.config.QuickSlotPresets[i+1:]...,
			)
			return true
		}
	}
	return false
}

// ApplyQuickSlotPreset restores QuickSlot model configurations from a named
// preset. Only QuickSlots whose ID matches a slot in the preset are updated;
// other QuickSlots remain unchanged. Returns true if the preset was found.
func (r *Registry) ApplyQuickSlotPreset(name string) bool {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	var preset *config.QuickSlotPreset
	for i := range r.config.QuickSlotPresets {
		if r.config.QuickSlotPresets[i].Name == name {
			preset = &r.config.QuickSlotPresets[i]
			break
		}
	}
	if preset == nil {
		return false
	}
	// 按 qsId 建索引
	slotMap := make(map[string]*config.QuickSlotPresetSlot, len(preset.Slots))
	for i := range preset.Slots {
		slotMap[preset.Slots[i].QsID] = &preset.Slots[i]
	}
	var changedNames []string
	for i := range r.config.QuickSlots {
		s, ok := slotMap[r.config.QuickSlots[i].ID]
		if !ok {
			continue
		}
		prev := r.config.QuickSlots[i]
		models := make([]string, len(s.Models))
		copy(models, s.Models)
		r.config.QuickSlots[i].Models = models
		idx := s.SelectedIndex
		if idx < 0 {
			idx = 0
		} else if len(models) > 0 && idx >= len(models) {
			idx = len(models) - 1
		}
		r.config.QuickSlots[i].SelectedIndex = idx
		if !quickSlotRoutingEqual(prev, r.config.QuickSlots[i]) {
			changedNames = append(changedNames, r.config.QuickSlots[i].Name)
		}
	}
	if len(changedNames) > 0 {
		r.route.notifyQuickSlot(changedNames...)
	}
	r.rebuildQuickSlotIndexesLocked()
	return true
}
