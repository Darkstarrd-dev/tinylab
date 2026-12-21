// combos_quickslots.go — Harness Combo 与 QuickSlot 管理（读取、增删、开关、排序）。
//
// 12 个工具 / REST 端点（各 6 个：list / get / create / update / delete / reorder）：
//   - Combo：模型组合路由（fallback / round-robin / greedy-squirrel）；
//     combo_update 支持改名、切策略、模型增删与排序（models）、组合级开关（disabled）、
//     单模型级开关（disabledModels）；combo_reorder 调整组合列表顺序。
//   - QuickSlot：快速切换槽（按 order 升序展示，selectedIndex/selectedModel 选定活跃模型）；
//     quickslot_update 支持改名、模型增删与排序（models，自动跟随原选中模型）、
//     槽位级开关（disabled）、单模型级开关（disabledModels）、序号调整（order）与
//     活跃模型切换（selectedIndex / selectedModel）；quickslot_reorder 批量重排并重赋 1..N order。
//
// 所有写操作受 checkWrite（harness.readOnly）守卫，落盘经 saveConfig()。
package harness

import (
	"fmt"
	"sort"
	"strings"

	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/config"
)

// ValidComboStrategies 是 Combo 路由策略合法值集合。
var ValidComboStrategies = []string{"fallback", "round-robin", "greedy-squirrel"}

func isValidComboStrategy(s string) bool {
	for _, v := range ValidComboStrategies {
		if s == v {
			return true
		}
	}
	return false
}

// normalizeStringList 清理字符串切片：去首尾空白并丢弃空串，始终返回非 nil 切片。
func normalizeStringList(in []string) []string {
	out := make([]string, 0, len(in))
	for _, item := range in {
		if v := strings.TrimSpace(item); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func nonNilStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func clampIndex(idx, length int) int {
	if length <= 0 || idx < 0 {
		return 0
	}
	if idx >= length {
		return length - 1
	}
	return idx
}

// ---------------------------------------------------------------------------
// G. Combo 管理
// ---------------------------------------------------------------------------

// ComboDTO 是 Combo 的完整视图。
type ComboDTO struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Strategy        string   `json:"strategy"`
	Models          []string `json:"models"`
	Disabled        bool     `json:"disabled"`
	DisabledModels  []string `json:"disabledModels"`
	AvailableModels int      `json:"availableModelCount"`
}

// ComboCreateRequest 是 combo_create 的请求体。
type ComboCreateRequest struct {
	ID             string   `json:"id,omitempty"`
	Name           string   `json:"name"`
	Strategy       string   `json:"strategy,omitempty"`
	Models         []string `json:"models,omitempty"`
	Disabled       bool     `json:"disabled,omitempty"`
	DisabledModels []string `json:"disabledModels,omitempty"`
}

// ComboPatch 是 combo_update 的部分更新体（nil = 不修改）。
type ComboPatch struct {
	Name           *string   `json:"name,omitempty"`
	Strategy       *string   `json:"strategy,omitempty"`
	Models         *[]string `json:"models,omitempty"`
	Disabled       *bool     `json:"disabled,omitempty"`
	DisabledModels *[]string `json:"disabledModels,omitempty"`
}

// ReorderRequest 是 combo_reorder / quickslot_reorder 的请求体。
type ReorderRequest struct {
	IDs []string `json:"ids"`
}

func (s *Service) comboDTO(c config.Combo) ComboDTO {
	strategy := c.Strategy
	if strategy == "" {
		strategy = "fallback"
	}
	disabledSet := make(map[string]bool, len(c.DisabledModels))
	for _, m := range c.DisabledModels {
		disabledSet[m] = true
	}
	avail := 0
	if !c.Disabled && s.deps.Selector != nil {
		for _, ref := range c.Models {
			if disabledSet[ref] {
				continue
			}
			if pid, mid, ok := splitModelRef(ref); ok {
				if realID, ok := s.resolveComboMemberProviderID(pid); ok &&
					s.deps.Selector.IsModelAvailable(realID, mid) {
					avail++
				}
			}
		}
	}
	return ComboDTO{
		ID:              c.ID,
		Name:            c.Name,
		Strategy:        strategy,
		Models:          nonNilStrings(c.Models),
		Disabled:        c.Disabled,
		DisabledModels:  nonNilStrings(c.DisabledModels),
		AvailableModels: avail,
	}
}

// ComboList 实现工具 combo_list：按配置顺序返回全部 Combo。
func (s *Service) ComboList() ([]ComboDTO, *APIError) {
	combos := s.deps.Reg.ListCombos()
	out := make([]ComboDTO, 0, len(combos))
	for _, c := range combos {
		out = append(out, s.comboDTO(c))
	}
	return out, nil
}

// ComboGet 实现工具 combo_get：按 ID 获取单个 Combo 详情。
func (s *Service) ComboGet(id string) (*ComboDTO, *APIError) {
	c, ok := s.deps.Reg.GetComboByID(id)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "combo "+id+" not found")
	}
	dto := s.comboDTO(*c)
	return &dto, nil
}

// ComboCreate 实现工具 combo_create。
func (s *Service) ComboCreate(req ComboCreateRequest) (*ComboDTO, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, NewAPIError(ErrCodeValidation, "name is required")
	}
	if existing, ok := s.deps.Reg.GetComboByName(name); ok {
		return nil, NewAPIError(ErrCodeConflict, fmt.Sprintf("combo name %q already used by %s", name, existing.ID))
	}
	strategy := strings.TrimSpace(req.Strategy)
	if strategy == "" {
		strategy = "fallback"
	}
	if !isValidComboStrategy(strategy) {
		return nil, NewAPIError(ErrCodeValidation, fmt.Sprintf("invalid strategy %q (legal: %s)", strategy, strings.Join(ValidComboStrategies, ", ")))
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = apibase.GenerateID("combo")
		for s.deps.Reg.HasCombo(id) {
			id = apibase.GenerateID("combo")
		}
	} else if s.deps.Reg.HasCombo(id) {
		return nil, NewAPIError(ErrCodeConflict, "combo "+id+" already exists")
	}
	c := config.Combo{
		ID:             id,
		Name:           name,
		Strategy:       strategy,
		Models:         normalizeStringList(req.Models),
		Disabled:       req.Disabled,
		DisabledModels: normalizeStringList(req.DisabledModels),
	}
	s.deps.Reg.AddCombo(c)
	if err := s.saveConfig(); err != nil {
		return nil, err
	}
	s.logf("combo created: %s (%s)", c.ID, c.Name)
	saved, _ := s.deps.Reg.GetComboByID(c.ID)
	dto := s.comboDTO(*saved)
	return &dto, nil
}

// ComboUpdate 实现工具 combo_update（部分更新：名称/策略/模型列表与顺序/组合开关/单模型开关）。
func (s *Service) ComboUpdate(id string, patch ComboPatch) (*ComboDTO, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	cur, ok := s.deps.Reg.GetComboByID(id)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "combo "+id+" not found")
	}
	merged := *cur
	if patch.Name != nil {
		name := strings.TrimSpace(*patch.Name)
		if name == "" {
			return nil, NewAPIError(ErrCodeValidation, "name cannot be empty")
		}
		if existing, exists := s.deps.Reg.GetComboByName(name); exists && existing.ID != id {
			return nil, NewAPIError(ErrCodeConflict, fmt.Sprintf("combo name %q already used by %s", name, existing.ID))
		}
		merged.Name = name
	}
	if patch.Strategy != nil {
		st := strings.TrimSpace(*patch.Strategy)
		if !isValidComboStrategy(st) {
			return nil, NewAPIError(ErrCodeValidation, fmt.Sprintf("invalid strategy %q (legal: %s)", st, strings.Join(ValidComboStrategies, ", ")))
		}
		merged.Strategy = st
	}
	if patch.Models != nil {
		merged.Models = normalizeStringList(*patch.Models)
	}
	if patch.Disabled != nil {
		merged.Disabled = *patch.Disabled
	}
	if patch.DisabledModels != nil {
		merged.DisabledModels = normalizeStringList(*patch.DisabledModels)
	}
	if !s.deps.Reg.UpdateCombo(id, merged) {
		return nil, NewAPIError(ErrCodeInternal, "update combo failed")
	}
	if err := s.saveConfig(); err != nil {
		return nil, err
	}
	s.logf("combo updated: %s", id)
	saved, _ := s.deps.Reg.GetComboByID(id)
	dto := s.comboDTO(*saved)
	return &dto, nil
}

// ComboDelete 实现工具 combo_delete（registry 同步清理 QuickSlot 陈旧引用）。
func (s *Service) ComboDelete(id string) (map[string]any, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	if !s.deps.Reg.DeleteCombo(id) {
		return nil, NewAPIError(ErrCodeNotFound, "combo "+id+" not found")
	}
	if err := s.saveConfig(); err != nil {
		return nil, err
	}
	s.logf("combo deleted: %s", id)
	return map[string]any{"ok": true, "id": id}, nil
}

// ComboReorder 实现工具 combo_reorder：按 ids 顺序重排 Combo 列表，未列出的
// 既有 Combo 保持相对顺序追加在末尾。
func (s *Service) ComboReorder(ids []string) ([]ComboDTO, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, NewAPIError(ErrCodeValidation, "ids is required and must be non-empty")
	}
	seen := make(map[string]bool, len(ids))
	cleaned := make([]string, 0, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			return nil, NewAPIError(ErrCodeValidation, "ids must not contain empty values")
		}
		if seen[id] {
			return nil, NewAPIError(ErrCodeValidation, "duplicate combo id in ids: "+id)
		}
		if !s.deps.Reg.HasCombo(id) {
			return nil, NewAPIError(ErrCodeNotFound, "combo "+id+" not found")
		}
		seen[id] = true
		cleaned = append(cleaned, id)
	}
	s.deps.Reg.ReorderCombos(cleaned)
	if err := s.saveConfig(); err != nil {
		return nil, err
	}
	s.logf("combos reordered: %v", cleaned)
	return s.ComboList()
}

// ---------------------------------------------------------------------------
// H. QuickSlot 管理
// ---------------------------------------------------------------------------

// QuickSlotDTO 是 QuickSlot 的完整视图。
type QuickSlotDTO struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Models         []string `json:"models"`
	Disabled       bool     `json:"disabled"`
	DisabledModels []string `json:"disabledModels"`
	Order          int      `json:"order"`
	SelectedIndex  int      `json:"selectedIndex"`
	SelectedModel  string   `json:"selectedModel,omitempty"`
}

// QuickSlotCreateRequest 是 quickslot_create 的请求体。
type QuickSlotCreateRequest struct {
	ID             string   `json:"id,omitempty"`
	Name           string   `json:"name"`
	Models         []string `json:"models,omitempty"`
	Disabled       bool     `json:"disabled,omitempty"`
	DisabledModels []string `json:"disabledModels,omitempty"`
	Order          *int     `json:"order,omitempty"`
	SelectedIndex  int      `json:"selectedIndex,omitempty"`
	SelectedModel  *string  `json:"selectedModel,omitempty"`
}

// QuickSlotPatch 是 quickslot_update 的部分更新体（nil = 不修改）。
type QuickSlotPatch struct {
	Name           *string   `json:"name,omitempty"`
	Models         *[]string `json:"models,omitempty"`
	Disabled       *bool     `json:"disabled,omitempty"`
	DisabledModels *[]string `json:"disabledModels,omitempty"`
	Order          *int      `json:"order,omitempty"`
	SelectedIndex  *int      `json:"selectedIndex,omitempty"`
	SelectedModel  *string   `json:"selectedModel,omitempty"`
}

func quickSlotDTO(qs config.QuickSlot) QuickSlotDTO {
	models := nonNilStrings(qs.Models)
	idx := clampIndex(qs.SelectedIndex, len(models))
	selected := ""
	if len(models) > 0 {
		selected = models[idx]
	}
	return QuickSlotDTO{
		ID:             qs.ID,
		Name:           qs.Name,
		Models:         models,
		Disabled:       qs.Disabled,
		DisabledModels: nonNilStrings(qs.DisabledModels),
		Order:          qs.Order,
		SelectedIndex:  idx,
		SelectedModel:  selected,
	}
}

func indexOfModel(models []string, target string) int {
	for i, m := range models {
		if m == target {
			return i
		}
	}
	return -1
}

// QuickSlotList 实现工具 quickslot_list：按 Order 升序返回全部 QuickSlot。
func (s *Service) QuickSlotList() ([]QuickSlotDTO, *APIError) {
	list := s.deps.Reg.ListQuickSlots()
	sort.SliceStable(list, func(i, j int) bool {
		return list[i].Order < list[j].Order
	})
	out := make([]QuickSlotDTO, 0, len(list))
	for _, qs := range list {
		out = append(out, quickSlotDTO(qs))
	}
	return out, nil
}

// QuickSlotGet 实现工具 quickslot_get：按 ID 获取单个 QuickSlot 详情。
func (s *Service) QuickSlotGet(id string) (*QuickSlotDTO, *APIError) {
	qs, ok := s.deps.Reg.GetQuickSlot(id)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "quickslot "+id+" not found")
	}
	dto := quickSlotDTO(*qs)
	return &dto, nil
}

// QuickSlotCreate 实现工具 quickslot_create。
func (s *Service) QuickSlotCreate(req QuickSlotCreateRequest) (*QuickSlotDTO, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, NewAPIError(ErrCodeValidation, "name is required")
	}
	if existing, ok := s.deps.Reg.GetQuickSlotByName(name); ok {
		return nil, NewAPIError(ErrCodeConflict, fmt.Sprintf("quickslot name %q already used by %s", name, existing.ID))
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = apibase.GenerateID("qs")
		for s.deps.Reg.HasQuickSlot(id) {
			id = apibase.GenerateID("qs")
		}
	} else if s.deps.Reg.HasQuickSlot(id) {
		return nil, NewAPIError(ErrCodeConflict, "quickslot "+id+" already exists")
	}
	order := 1
	if req.Order != nil {
		order = *req.Order
	} else {
		maxOrder := 0
		for _, qs := range s.deps.Reg.ListQuickSlots() {
			if qs.Order > maxOrder {
				maxOrder = qs.Order
			}
		}
		order = maxOrder + 1
	}
	models := normalizeStringList(req.Models)
	selIdx := clampIndex(req.SelectedIndex, len(models))
	if req.SelectedModel != nil && strings.TrimSpace(*req.SelectedModel) != "" {
		target := strings.TrimSpace(*req.SelectedModel)
		idx := indexOfModel(models, target)
		if idx < 0 {
			return nil, NewAPIError(ErrCodeValidation, fmt.Sprintf("selectedModel %q is not in models", target))
		}
		selIdx = idx
	}
	qs := config.QuickSlot{
		ID:             id,
		Name:           name,
		Models:         models,
		Disabled:       req.Disabled,
		DisabledModels: normalizeStringList(req.DisabledModels),
		Order:          order,
		SelectedIndex:  selIdx,
	}
	s.deps.Reg.AddQuickSlot(qs)
	if err := s.saveConfig(); err != nil {
		return nil, err
	}
	s.logf("quickslot created: %s (%s)", qs.ID, qs.Name)
	saved, _ := s.deps.Reg.GetQuickSlot(qs.ID)
	dto := quickSlotDTO(*saved)
	return &dto, nil
}

// QuickSlotUpdate 实现工具 quickslot_update（部分更新：名称/模型列表与顺序/
// 槽位开关/单模型开关/展示序号 order/活跃模型 selectedIndex 或 selectedModel）。
func (s *Service) QuickSlotUpdate(id string, patch QuickSlotPatch) (*QuickSlotDTO, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	cur, ok := s.deps.Reg.GetQuickSlot(id)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "quickslot "+id+" not found")
	}
	merged := *cur
	prevSelModel := ""
	if cur.SelectedIndex >= 0 && cur.SelectedIndex < len(cur.Models) {
		prevSelModel = cur.Models[cur.SelectedIndex]
	}
	if patch.Name != nil {
		name := strings.TrimSpace(*patch.Name)
		if name == "" {
			return nil, NewAPIError(ErrCodeValidation, "name cannot be empty")
		}
		if existing, exists := s.deps.Reg.GetQuickSlotByName(name); exists && existing.ID != id {
			return nil, NewAPIError(ErrCodeConflict, fmt.Sprintf("quickslot name %q already used by %s", name, existing.ID))
		}
		merged.Name = name
	}
	if patch.Models != nil {
		merged.Models = normalizeStringList(*patch.Models)
	}
	if patch.Disabled != nil {
		merged.Disabled = *patch.Disabled
	}
	if patch.DisabledModels != nil {
		merged.DisabledModels = normalizeStringList(*patch.DisabledModels)
	}
	if patch.Order != nil {
		merged.Order = *patch.Order
	}
	switch {
	case patch.SelectedIndex != nil:
		merged.SelectedIndex = clampIndex(*patch.SelectedIndex, len(merged.Models))
	case patch.SelectedModel != nil:
		target := strings.TrimSpace(*patch.SelectedModel)
		idx := indexOfModel(merged.Models, target)
		if idx < 0 {
			return nil, NewAPIError(ErrCodeValidation, fmt.Sprintf("selectedModel %q is not in models", target))
		}
		merged.SelectedIndex = idx
	case patch.Models != nil:
		// 仅修改/重排 models 时，尽量跟随原选中模型的新索引，否则钳制进合法范围。
		if prevSelModel != "" {
			if idx := indexOfModel(merged.Models, prevSelModel); idx >= 0 {
				merged.SelectedIndex = idx
			} else {
				merged.SelectedIndex = clampIndex(merged.SelectedIndex, len(merged.Models))
			}
		} else {
			merged.SelectedIndex = clampIndex(merged.SelectedIndex, len(merged.Models))
		}
	}
	if !s.deps.Reg.UpdateQuickSlot(id, merged) {
		return nil, NewAPIError(ErrCodeInternal, "update quickslot failed")
	}
	if err := s.saveConfig(); err != nil {
		return nil, err
	}
	s.logf("quickslot updated: %s", id)
	saved, _ := s.deps.Reg.GetQuickSlot(id)
	dto := quickSlotDTO(*saved)
	return &dto, nil
}

// QuickSlotDelete 实现工具 quickslot_delete。
func (s *Service) QuickSlotDelete(id string) (map[string]any, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	if !s.deps.Reg.DeleteQuickSlot(id) {
		return nil, NewAPIError(ErrCodeNotFound, "quickslot "+id+" not found")
	}
	if err := s.saveConfig(); err != nil {
		return nil, err
	}
	s.logf("quickslot deleted: %s", id)
	return map[string]any{"ok": true, "id": id}, nil
}

// QuickSlotReorder 实现工具 quickslot_reorder：按 ids 顺序重排 QuickSlot 并
// 重新分配连续的 1..N order 序号；未列出的既有槽位按原 order 顺延追加在末尾。
func (s *Service) QuickSlotReorder(ids []string) ([]QuickSlotDTO, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, NewAPIError(ErrCodeValidation, "ids is required and must be non-empty")
	}
	seen := make(map[string]bool, len(ids))
	cleaned := make([]string, 0, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			return nil, NewAPIError(ErrCodeValidation, "ids must not contain empty values")
		}
		if seen[id] {
			return nil, NewAPIError(ErrCodeValidation, "duplicate quickslot id in ids: "+id)
		}
		if !s.deps.Reg.HasQuickSlot(id) {
			return nil, NewAPIError(ErrCodeNotFound, "quickslot "+id+" not found")
		}
		seen[id] = true
		cleaned = append(cleaned, id)
	}
	s.deps.Reg.ReorderQuickSlots(cleaned)
	if err := s.saveConfig(); err != nil {
		return nil, err
	}
	s.logf("quickslots reordered: %v", cleaned)
	return s.QuickSlotList()
}
