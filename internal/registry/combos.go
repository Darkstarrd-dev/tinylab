package registry

import "github.com/tinylab/tinylab/internal/config"

// --- Combos ---

func (r *Registry) ListCombos() []config.Combo {
	r.cfgMu.RLock()
	defer r.cfgMu.RUnlock()
	out := make([]config.Combo, len(r.config.Combos))
	copy(out, r.config.Combos)
	return out
}

func (r *Registry) GetComboByName(name string) (*config.Combo, bool) {
	r.cfgMu.RLock()
	defer r.cfgMu.RUnlock()
	if r.config == nil {
		return nil, false
	}
	if idx, ok := r.combosByName[name]; ok && idx >= 0 && idx < len(r.config.Combos) && r.config.Combos[idx].Name == name {
		c := r.config.Combos[idx]
		return &c, true
	}
	return nil, false
}

// HasCombo reports whether a combo with the given ID already exists.
func (r *Registry) HasCombo(id string) bool {
	r.cfgMu.RLock()
	defer r.cfgMu.RUnlock()
	for i := range r.config.Combos {
		if r.config.Combos[i].ID == id {
			return true
		}
	}
	return false
}

func (r *Registry) AddCombo(c config.Combo) {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	r.config.Combos = append(r.config.Combos, c)
	r.rebuildComboIndexesLocked()
	r.route.notifyCombo(c.Name)
}

func (r *Registry) UpdateCombo(id string, updates config.Combo) bool {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	for i := range r.config.Combos {
		if r.config.Combos[i].ID == id {
			prev := r.config.Combos[i]
			changed := !comboRoutingEqual(prev, updates)
			r.config.Combos[i].Name = updates.Name
			r.config.Combos[i].Strategy = updates.Strategy
			r.config.Combos[i].Models = updates.Models
			r.config.Combos[i].Disabled = updates.Disabled
			r.config.Combos[i].DisabledModels = updates.DisabledModels
			if prev.Name != updates.Name {
				r.rebuildComboIndexesLocked()
			}
			if changed {
				if prev.Name != updates.Name {
					r.route.notifyCombo(prev.Name, updates.Name)
				} else {
					r.route.notifyCombo(updates.Name)
				}
			}
			return true
		}
	}
	return false
}

func (r *Registry) DeleteCombo(id string) bool {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	for i, c := range r.config.Combos {
		if c.ID == id {
			deletedName := c.Name
			r.config.Combos = append(r.config.Combos[:i], r.config.Combos[i+1:]...)
			r.rebuildComboIndexesLocked()
			// QuickSlots may reference combos by name: drop dangling refs so
			// the header button and dropdown never show a deleted combo.
			r.sweepStaleQuickSlotModelsLocked()
			r.route.notifyCombo(deletedName)
			return true
		}
	}
	return false
}

// GetComboByID returns a pointer to the combo with the given ID, or nil if not found.
func (r *Registry) GetComboByID(id string) (*config.Combo, bool) {
	r.cfgMu.RLock()
	defer r.cfgMu.RUnlock()
	for i := range r.config.Combos {
		if r.config.Combos[i].ID == id {
			c := r.config.Combos[i]
			return &c, true
		}
	}
	return nil, false
}

// ReorderCombos reorders r.config.Combos to follow ids; any existing combos
// not listed in ids are preserved at the end in their original relative order.
// Duplicate or unknown IDs in ids are ignored.
func (r *Registry) ReorderCombos(ids []string) {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	if len(r.config.Combos) <= 1 || len(ids) == 0 {
		return
	}
	byID := make(map[string]config.Combo, len(r.config.Combos))
	for _, c := range r.config.Combos {
		byID[c.ID] = c
	}
	seen := make(map[string]bool, len(r.config.Combos))
	reordered := make([]config.Combo, 0, len(r.config.Combos))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		if c, ok := byID[id]; ok {
			reordered = append(reordered, c)
			seen[id] = true
		}
	}
	for _, c := range r.config.Combos {
		if !seen[c.ID] {
			reordered = append(reordered, c)
		}
	}
	r.config.Combos = reordered
	r.rebuildComboIndexesLocked()
}
