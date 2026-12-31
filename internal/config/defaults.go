package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

func boolPtr(v bool) *bool { return &v }

// DefaultServerConfig returns the default server timeout settings.
func DefaultServerConfig() ServerConfig {
	return ServerConfig{
		ReadTimeoutSec:     300,
		WriteTimeoutSec:    300,
		IdleTimeoutSec:     120,
		UpstreamTimeoutSec: 300,
	}
}

// FinalizeServerConfig fills zero-valued fields with their defaults so a
// partial server config (e.g. from a settings PATCH) keeps sane values.
func FinalizeServerConfig(s *ServerConfig) {
	def := DefaultServerConfig()
	if s.ReadTimeoutSec == 0 {
		s.ReadTimeoutSec = def.ReadTimeoutSec
	}
	if s.WriteTimeoutSec == 0 {
		s.WriteTimeoutSec = def.WriteTimeoutSec
	}
	if s.IdleTimeoutSec == 0 {
		s.IdleTimeoutSec = def.IdleTimeoutSec
	}
	if s.UpstreamTimeoutSec == 0 {
		s.UpstreamTimeoutSec = def.UpstreamTimeoutSec
	}
}

// DefaultConfig returns a sane default configuration.
func DefaultConfig() *Config {
	return &Config{
		Port:               20128,
		ConsoleLogMaxLines: 200,
		UsageRingSize:      500,
		Rotation: RotationConfig{
			Strategy:      "fill-first",
			StickyLimit:   3,
			MaxRetries:    5,
			RetryDelaySec: 5,
			BackoffMaxSec: 300,
			StatePersist:  true,
			StatePath:     "state.yaml",
		},
		EnablePlayground: true,
		Trace: TraceConfig{
			Enabled:         false,
			RetainDays:      2,
			MaxDiskMB:       500,
			RedactSensitive: boolPtr(true),
		},
		Providers:  []Provider{},
		Combos:     []Combo{},
		QuickSlots: []QuickSlot{},
		Server:     DefaultServerConfig(),
		Download: DownloadConfig{
			Enabled:             true,
			ConcurrentFragments: 4,
			MaxConcurrent:       3,
		},
		GalleryExclude: GalleryExcludeConfig{
			Enabled: true,
			Scope:   GalleryExcludeScopeTail,
			Count:   DefaultGalleryExcludeCount,
		},
		Pet: DefaultPetConfig(),
	}
}

// DefaultPetSocialConfig returns conservative social loop defaults.
func DefaultPetSocialConfig() PetSocialConfig {
	return PetSocialConfig{
		AutonomousEnabled: false,
		CooldownSec:       DefaultSocialCooldownSec,
		MaxTurns:          DefaultSocialMaxTurns,
		MemoryCompactAt:   DefaultMemoryCompactAt,
	}
}

// DefaultPetConfig returns the default desktop pet visual companion settings.
func DefaultPetConfig() PetConfig {
	vis := true
	enabled := true
	harness := true
	return PetConfig{
		Enabled:   false,
		Visible:   &vis,
		StageMode: PetStageModeGround,
		Social:    DefaultPetSocialConfig(),
		Instances: []PetInstanceConfig{
			{
				ID:             DefaultPetInstanceID,
				PetID:          DefaultBuiltinID,
				Enabled:        &enabled,
				IsPrimary:      true,
				Size:           PetSizeDefault,
				HarnessEnabled: &harness,
			},
		},
		PetID:      DefaultBuiltinID,
		Size:       PetSizeDefault,
		CustomPets: []CustomPet{},
	}
}

func clampPetSize(size int) int {
	if size <= 0 {
		return PetSizeDefault
	}
	if size < PetSizeMin {
		return PetSizeMin
	}
	if size > PetSizeMax {
		return PetSizeMax
	}
	return size
}

func clampUnitFloat(v, fallback float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return fallback
	}
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func sanitizePetInstanceID(raw string, used map[string]bool, idx int) string {
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			b.WriteByte(c)
		}
	}
	id := b.String()
	if len(id) > 64 {
		id = id[:64]
	}
	if id == "" {
		id = "pet-" + strconv.Itoa(idx+1)
	}
	if !used[id] {
		used[id] = true
		return id
	}
	for suffix := 2; ; suffix++ {
		suf := "-" + strconv.Itoa(suffix)
		base := id
		if len(base)+len(suf) > 64 {
			base = base[:64-len(suf)]
		}
		cand := base + suf
		if !used[cand] {
			used[cand] = true
			return cand
		}
	}
}

func capPetInstanceName(raw string) string {
	s := strings.TrimSpace(raw)
	if utf8.RuneCountInString(s) <= MaxPetInstanceNameRunes {
		return s
	}
	return string([]rune(s)[:MaxPetInstanceNameRunes])
}

func normalizeCombatArchetype(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "shoto", "rushdown", "heavy":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return ""
	}
}

// normalizeBuiltinPetID 将空值或已退役的旧内置 ID（builtin-tinylab / builtin-neko）
// 静默迁移到当前默认内置宠 ID（DefaultBuiltinID）。
func normalizeBuiltinPetID(raw string) string {
	pid := strings.TrimSpace(raw)
	switch pid {
	case "", "builtin-tinylab", "builtin-neko":
		return DefaultBuiltinID
	default:
		return pid
	}
}

// FinalizePetConfig normalizes PetConfig fields, smoothly migrates legacy
// single-pet settings into Instances[0], guarantees exactly one primary
// instance, and mirrors the primary instance back to top-level PetID/Model/Size.
func FinalizePetConfig(p *PetConfig) {
	if p == nil {
		return
	}
	if p.Visible == nil {
		vis := true
		p.Visible = &vis
	}
	switch strings.ToLower(strings.TrimSpace(p.StageMode)) {
	case PetStageModeFree2D:
		p.StageMode = PetStageModeFree2D
	default:
		p.StageMode = PetStageModeGround
	}
	if p.Social.CooldownSec == 0 {
		p.Social.CooldownSec = DefaultSocialCooldownSec
	} else if p.Social.CooldownSec < 30 {
		p.Social.CooldownSec = 30
	} else if p.Social.CooldownSec > 3600 {
		p.Social.CooldownSec = 3600
	}
	if p.Social.MaxTurns == 0 {
		p.Social.MaxTurns = DefaultSocialMaxTurns
	} else if p.Social.MaxTurns < 2 {
		p.Social.MaxTurns = 2
	} else if p.Social.MaxTurns > 6 {
		p.Social.MaxTurns = 6
	}
	if p.Social.MemoryCompactAt == 0 {
		p.Social.MemoryCompactAt = DefaultMemoryCompactAt
	} else if p.Social.MemoryCompactAt < 6 {
		p.Social.MemoryCompactAt = 6
	} else if p.Social.MemoryCompactAt > 32 {
		p.Social.MemoryCompactAt = 32
	}

	p.Size = clampPetSize(p.Size)
	p.PetID = normalizeBuiltinPetID(p.PetID)
	p.Model = strings.TrimSpace(p.Model)

	if len(p.Instances) == 0 {
		en := true
		he := true
		p.Instances = []PetInstanceConfig{
			{
				ID:             DefaultPetInstanceID,
				PetID:          p.PetID,
				Enabled:        &en,
				IsPrimary:      true,
				Size:           p.Size,
				Model:          p.Model,
				HarnessEnabled: &he,
			},
		}
	} else {
		if len(p.Instances) > MaxPetInstances {
			p.Instances = p.Instances[:MaxPetInstances]
		}
		usedIDs := make(map[string]bool, len(p.Instances))
		primaryIdx := -1
		for i := range p.Instances {
			inst := &p.Instances[i]
			inst.ID = sanitizePetInstanceID(inst.ID, usedIDs, i)
			inst.PetID = normalizeBuiltinPetID(inst.PetID)
			inst.Name = capPetInstanceName(inst.Name)
			if inst.Enabled == nil {
				en := true
				inst.Enabled = &en
			}
			inst.Size = clampPetSize(inst.Size)
			inst.Model = strings.TrimSpace(inst.Model)
			inst.CombatArchetype = normalizeCombatArchetype(inst.CombatArchetype)
			if inst.Traits != nil {
				inst.Traits.Liveliness = clampUnitFloat(inst.Traits.Liveliness, 0.6)
				inst.Traits.Aggression = clampUnitFloat(inst.Traits.Aggression, 0.4)
				inst.Traits.Sociability = clampUnitFloat(inst.Traits.Sociability, 0.7)
				inst.Traits.Caution = clampUnitFloat(inst.Traits.Caution, 0.5)
			}
			if inst.Position != nil && (math.IsNaN(inst.Position.X) || math.IsInf(inst.Position.X, 0) ||
				math.IsNaN(inst.Position.Y) || math.IsInf(inst.Position.Y, 0)) {
				inst.Position = nil
			}
			if inst.IsPrimary {
				if primaryIdx < 0 {
					primaryIdx = i
				} else {
					inst.IsPrimary = false
				}
			}
		}
		if primaryIdx < 0 {
			primaryIdx = 0
			p.Instances[0].IsPrimary = true
		}
		for i := range p.Instances {
			if p.Instances[i].HarnessEnabled == nil {
				he := i == primaryIdx
				p.Instances[i].HarnessEnabled = &he
			}
		}
	}

	// 将唯一主实例的兼容字段镜像写回顶层，保持旧单 Pet 消费者双向一致。
	for i := range p.Instances {
		if p.Instances[i].IsPrimary {
			p.PetID = p.Instances[i].PetID
			p.Model = p.Instances[i].Model
			p.Size = p.Instances[i].Size
			break
		}
	}
	if p.CustomPets == nil {
		p.CustomPets = []CustomPet{}
	}
}

// SyncPrimaryPetInstance pushes explicitly updated top-level compatibility fields
// (petId / model / size) into the primary instance before FinalizePetConfig mirrors
// them back.
func SyncPrimaryPetInstance(p *PetConfig, setPetID, setModel, setSize bool) {
	if p == nil || (!setPetID && !setModel && !setSize) {
		return
	}
	if len(p.Instances) == 0 {
		FinalizePetConfig(p)
		return
	}
	primaryIdx := 0
	for i := range p.Instances {
		if p.Instances[i].IsPrimary {
			primaryIdx = i
			break
		}
	}
	if setPetID {
		p.Instances[primaryIdx].PetID = normalizeBuiltinPetID(p.PetID)
	}
	if setModel {
		p.Instances[primaryIdx].Model = strings.TrimSpace(p.Model)
	}
	if setSize {
		p.Instances[primaryIdx].Size = clampPetSize(p.Size)
	}
}

// ClonePetInstances deep-copies a slice of PetInstanceConfig so callers never
// alias pointer fields across patches or concurrent snapshots.
func ClonePetInstances(in []PetInstanceConfig) []PetInstanceConfig {
	if in == nil {
		return nil
	}
	out := make([]PetInstanceConfig, len(in))
	for i, inst := range in {
		cp := inst
		if inst.Enabled != nil {
			v := *inst.Enabled
			cp.Enabled = &v
		}
		if inst.Traits != nil {
			tr := *inst.Traits
			cp.Traits = &tr
		}
		if inst.HarnessEnabled != nil {
			h := *inst.HarnessEnabled
			cp.HarnessEnabled = &h
		}
		if inst.Position != nil {
			pos := *inst.Position
			cp.Position = &pos
		}
		out[i] = cp
	}
	return out
}

// FinalizeGalleryExcludeConfig normalizes GalleryExcludeConfig fields so partial
// or hand-edited configs always retain valid scope and positive bounded count.
func FinalizeGalleryExcludeConfig(g *GalleryExcludeConfig) {
	if g == nil {
		return
	}
	scope := strings.ToLower(strings.TrimSpace(g.Scope))
	switch scope {
	case GalleryExcludeScopeAll, GalleryExcludeScopeHead, GalleryExcludeScopeTail:
		g.Scope = scope
	default:
		g.Scope = GalleryExcludeScopeTail
	}
	if g.Count <= 0 {
		g.Count = DefaultGalleryExcludeCount
	} else if g.Count > 100000 {
		g.Count = 100000
	}
}

// FinalizeAssistantConfig normalizes AssistantConfig and its AdvancedMode
// sub-block, clamping timeout ranges and applying safe nil-pointer defaults.
func FinalizeAssistantConfig(a *AssistantConfig) {
	if a == nil {
		return
	}
	adv := &a.AdvancedMode
	shell := strings.ToLower(strings.TrimSpace(adv.Shell))
	switch shell {
	case "powershell", "bash", "auto":
		adv.Shell = shell
	default:
		adv.Shell = "auto"
	}
	if adv.DefaultTimeoutSec <= 0 {
		adv.DefaultTimeoutSec = 120
	} else if adv.DefaultTimeoutSec < 5 {
		adv.DefaultTimeoutSec = 5
	} else if adv.DefaultTimeoutSec > 600 {
		adv.DefaultTimeoutSec = 600
	}
	if adv.MaxTimeoutSec <= 0 {
		adv.MaxTimeoutSec = 600
	} else if adv.MaxTimeoutSec < adv.DefaultTimeoutSec {
		adv.MaxTimeoutSec = adv.DefaultTimeoutSec
	} else if adv.MaxTimeoutSec > 600 {
		adv.MaxTimeoutSec = 600
	}
	if adv.StallTimeoutSec <= 0 {
		adv.StallTimeoutSec = 90
	} else if adv.StallTimeoutSec < 10 {
		adv.StallTimeoutSec = 10
	} else if adv.StallTimeoutSec > 300 {
		adv.StallTimeoutSec = 300
	}
	if adv.AutoApproveReadOnlyShell == nil {
		adv.AutoApproveReadOnlyShell = boolPtr(true)
	}
	if adv.RequireConfirmOnDestructive == nil {
		adv.RequireConfirmOnDestructive = boolPtr(true)
	}
}

// finalizeConfig fills in default values for zero-valued fields and normalizes
// model quota types. raw is the original YAML bytes (used to detect whether
// enablePlayground was explicitly set in the file).
func finalizeConfig(cfg *Config, raw []byte) *Config {
	FinalizeLocalEngines(&cfg.LocalEngines)
	if cfg.Port == 0 {
		cfg.Port = 20128
	}
	// Validate the port after applying the default.
	if err := validatePort(cfg.Port); err != nil {
		fmt.Fprintf(os.Stderr, "[config] error: %v\n", err)
	}
	if cfg.ConsoleLogMaxLines == 0 {
		cfg.ConsoleLogMaxLines = 200
	}
	if cfg.UsageRingSize == 0 {
		cfg.UsageRingSize = 500
	}
	// Default EnablePlayground to true if not explicitly set in config.
	// Existing configs from before this field was added would otherwise
	// get the zero value (false) and silently hide the playground.
	if !bytes.Contains(raw, []byte("enablePlayground")) {
		cfg.EnablePlayground = true
	}
	// StatePersist 默认 true（向后兼容旧 config 无此字段时启用持久化）。
	// 仅当文件里没有出现 state_persist 时才填默认值，避免用户显式写 false 被覆盖。
	if !cfg.Rotation.StatePersist && !bytes.Contains(raw, []byte("state_persist")) {
		cfg.Rotation.StatePersist = true
	}
	if cfg.Rotation.StatePath == "" {
		cfg.Rotation.StatePath = "state.yaml"
	}
	// Fill zero-valued server timeouts with defaults so a partial `server:`
	// block in config.yaml keeps sane values for the unspecified fields.
	FinalizeServerConfig(&cfg.Server)
	for i := range cfg.Providers {
		if cfg.Providers[i].APIType == "anthropic" && cfg.Providers[i].AnthropicVersion == "" {
			cfg.Providers[i].AnthropicVersion = "2023-06-01"
		}
		for j := range cfg.Providers[i].Models {
			if cfg.Providers[i].Models[j].QuotaType == "" {
				cfg.Providers[i].Models[j].QuotaType = "limited"
			}
		}
	}
	validateProviders(cfg)
	// Download defaults. If the `download:` section is entirely absent from the
	// config file (e.g., config created before this feature was added), default
	// Enabled to true. If the section IS present, respect the user's settings
	// (including an explicit enabled: false).
	hasDownloadSection := bytes.Contains(raw, []byte("\ndownload:")) || bytes.HasPrefix(raw, []byte("download:"))
	if !hasDownloadSection {
		cfg.Download.Enabled = true
	}
	if cfg.Download.ConcurrentFragments == 0 {
		cfg.Download.ConcurrentFragments = 4
	}
	if cfg.Download.MaxConcurrent == 0 {
		cfg.Download.MaxConcurrent = 3
	}
	if cfg.Download.DefaultDir == "" {
		// 使用用户主目录下的 "Downloads" 文件夹
		if home, err := os.UserHomeDir(); err == nil {
			cfg.Download.DefaultDir = filepath.Join(home, "Downloads")
		}
	}
	// Security consistency: PasswordEnabled without a stored password is an
	// inconsistent state (e.g., user toggled on without setting a password,
	// or manually edited config.yaml). Normalize to disabled to prevent
	// lockout and the LoginHandler defensive-bypass security hole.
	if cfg.Security.PasswordEnabled && (cfg.Security.PasswordEncrypted == "" || cfg.Security.EncryptionKey == "") {
		fmt.Fprintf(os.Stderr, "[config] warning: passwordEnabled is true but no password is set; disabling password protection\n")
		cfg.Security.PasswordEnabled = false
	}
	if !cfg.Security.PasswordEnabled {
		hasEncryptedKeys := false
		for i := range cfg.Providers {
			for j := range cfg.Providers[i].Keys {
				if strings.HasPrefix(cfg.Providers[i].Keys[j].Key, "enc:") {
					hasEncryptedKeys = true
					break
				}
			}
			if hasEncryptedKeys {
				break
			}
		}
		if hasEncryptedKeys {
			fmt.Fprintf(os.Stderr, "[config] warning: encrypted API keys found but password protection is disabled; these keys cannot be decrypted and will not work\n")
		}
	}

	// Decrypt API keys if password protection is enabled.
	// Encrypted keys are prefixed with "enc:" in the YAML file.
	if cfg.Security.PasswordEnabled && cfg.Security.EncryptionKey != "" {
		for i := range cfg.Providers {
			for j := range cfg.Providers[i].Keys {
				k := &cfg.Providers[i].Keys[j]
				if strings.HasPrefix(k.Key, "enc:") {
					encrypted := strings.TrimPrefix(k.Key, "enc:")
					if decrypted, err := Decrypt(cfg.Security.EncryptionKey, encrypted); err == nil {
						k.Key = decrypted
					} else {
						// 解密失败：记录可审计错误并把 Key 标记不可用。绝不能把 "enc:"
						// 密文当作真实凭证发给上游（rotation 会跳过 IsActive=false 的
						// key）。保留 enc: 原值不覆盖，避免下一次 Save 丢失密文导致
						// 用户在修正密码后无法恢复。
						fmt.Fprintf(os.Stderr, "[config] error: failed to decrypt key %s/%s: %v; marking key inactive\n", cfg.Providers[i].ID, k.ID, err)
						k.IsActive = false
					}
				}
			}
		}
	}
	// Normalize Shortcuts: a nil map becomes an empty map so the JSON API
	// returns {} rather than null, and so callers can safely range over it.
	// User-overridden bindings are persisted as-is; the system preset lives
	// in the frontend and is the fallback for any action ID not present here.
	if cfg.Shortcuts == nil {
		cfg.Shortcuts = ShortcutsConfig{}
	}
	// 若 reviewPresets 为 nil（首次启动），注入内置广告审核预设。
	// 是 nil 而非 len==0 判断：用户清空后存为 []，不应再次注入。
	if cfg.ReviewPresets == nil {
		cfg.ReviewPresets = []ReviewPreset{
			{
				ID:           "builtin-ad",
				Name:         "广告审核",
				SystemPrompt: "You review images and judge whether each image matches the criterion below. The criterion is: the image is an advertisement or promotion page. Treat as a match (match=true) if it contains QR codes, URLs, store/product promotions, coupons/discounts, game downloads, gambling, recruitment, or Chinese marketing text such as '关注公众号', '扫码', '推广', '促销', '下载游戏', '官方微博', '官方QQ群', '加群领取', '长按扫码'. Also treat pure-color or near-pure-color pages (solid white/black separator or blank pages) as a match. Ignore normal story pages. Respond JSON only: {\"match\": true/false, \"reason\": string}.",
				UserPrompt:   "Does this image match the criterion? Return JSON only.",
			},
		}
	}

	// 若 textReview.splitPatterns 为 nil（首次启动或配置无此字段），注入内置章节检测模式。
	// 是 nil 而非 len==0 判断：用户清空后存为 []，不应再次注入。移植自
	// novelhelper/frontend/src/utils/split.ts::DEFAULT_SPLIT_PATTERNS。
	if cfg.TextReview.SplitPatterns == nil {
		cfg.TextReview.SplitPatterns = []SplitPattern{
			{Key: "bare-num", Label: "纯数字行（1 / 001）", Regex: "^(\\d{1,4})$", Builtin: true},
			{Key: "zhang", Label: "第X章（中文/阿拉伯数字）", Regex: "^(第[0-9零一二三四五六七八九十百千万]+章.*)", Builtin: true},
			{Key: "hui", Label: "第X回", Regex: "^(第[0-9零一二三四五六七八九十百千万]+回.*)", Builtin: true},
			{Key: "juan", Label: "第X卷", Regex: "^(第[0-9零一二三四五六七八九十百千万]+卷.*)", Builtin: true},
			{Key: "jie", Label: "第X节", Regex: "^(第[0-9零一二三四五六七八九十百千万]+节.*)", Builtin: true},
			{Key: "x-zhang", Label: "X章（无「第」字）", Regex: "^([0-9零一二三四五六七八九十百千万]+章.*)", Builtin: true},
			{Key: "chapter", Label: "Chapter N（英文）", Regex: "^(chapter\\s+[0-9ivxlc]+.*)", Flags: "i", Builtin: true},
			{Key: "dunhao", Label: "数字+顿号（3、标题）", Regex: "^(\\d{1,4}、.*)", Builtin: true},
			{Key: "maohao", Label: "数字+冒号（001：标题）", Regex: "^(\\d{1,4}[:：].*)", Builtin: true},
			{Key: "custom", Label: "自定义正则", Regex: "", Builtin: true},
		}
	} else if len(cfg.TextReview.SplitPatterns) > 0 {
		// 存量配置回填：旧 config.yaml 只有 9 个内置模式时，按 key 补齐缺失的
		// builtin（如 bare-num），用户自定义 key 与已清空（[]）不受影响。
		// custom 条目恒定位列尾。
		builtinDefaults := []SplitPattern{
			{Key: "bare-num", Label: "纯数字行（1 / 001）", Regex: "^(\\d{1,4})$", Builtin: true},
		}
		have := make(map[string]bool, len(cfg.TextReview.SplitPatterns))
		for _, p := range cfg.TextReview.SplitPatterns {
			have[p.Key] = true
		}
		var missing []SplitPattern
		for _, b := range builtinDefaults {
			if !have[b.Key] {
				missing = append(missing, b)
			}
		}
		if len(missing) > 0 {
			var rest []SplitPattern
			var custom *SplitPattern
			for i := range cfg.TextReview.SplitPatterns {
				if cfg.TextReview.SplitPatterns[i].Key == "custom" {
					c := cfg.TextReview.SplitPatterns[i]
					custom = &c
				} else {
					rest = append(rest, cfg.TextReview.SplitPatterns[i])
				}
			}
			rest = append(rest, missing...)
			if custom != nil {
				rest = append(rest, *custom)
			}
			cfg.TextReview.SplitPatterns = rest
		}
	}
	if cfg.AnySearch.MaxResults == 0 {
		cfg.AnySearch.MaxResults = 5
	}
	// Theme variant defaults.
	if cfg.Theme.DarkVariant == "" {
		cfg.Theme.DarkVariant = "default"
	}
	if cfg.Theme.LightVariant == "" {
		cfg.Theme.LightVariant = "default"
	}
	if cfg.Theme.Style == "" {
		cfg.Theme.Style = "default"
	}
	// Trace defaults. If the `trace:` section is entirely absent from the
	// config file (e.g. config created before this feature was added),
	// default Enabled to false (opt-in) and RetainDays/MaxDiskMB to their
	// defaults. If the section IS present, respect the user's settings
	// (including an explicit enabled: true). Zero-valued RetainDays/MaxDiskMB
	// are filled from defaults so a partial trace block keeps sane values.
	hasTraceSection := bytes.Contains(raw, []byte("\ntrace:")) || bytes.HasPrefix(raw, []byte("trace:"))
	if !hasTraceSection {
		cfg.Trace.Enabled = false
		cfg.Trace.RetainDays = 2
		cfg.Trace.MaxDiskMB = 500
	}
	if cfg.Trace.RetainDays == 0 {
		cfg.Trace.RetainDays = 2
	}
	if cfg.Trace.MaxDiskMB == 0 {
		cfg.Trace.MaxDiskMB = 500
	}
	if cfg.Trace.RedactSensitive == nil {
		cfg.Trace.RedactSensitive = boolPtr(true)
	}
	// Harness 默认值：Port=0（复用主服务，无需求值）；invoke body 8 MiB、
	// 探测/调用并发 8、SSE 流超时 120s（上限 300s）。越界值夹紧到安全区间。
	if cfg.Harness.MaxInvokeBodyMB <= 0 {
		cfg.Harness.MaxInvokeBodyMB = 8
	} else if cfg.Harness.MaxInvokeBodyMB > 64 {
		cfg.Harness.MaxInvokeBodyMB = 64
	}
	if cfg.Harness.MaxConcurrency <= 0 {
		cfg.Harness.MaxConcurrency = 8
	} else if cfg.Harness.MaxConcurrency > 64 {
		cfg.Harness.MaxConcurrency = 64
	}
	if cfg.Harness.StreamTimeoutSec <= 0 {
		cfg.Harness.StreamTimeoutSec = 120
	} else if cfg.Harness.StreamTimeoutSec > 300 {
		cfg.Harness.StreamTimeoutSec = 300
	}
	// harness.token 静态解密（enc: 前缀，与 API key 同链路）。解密失败时
	// 置空令牌——passwordEnabled 场景下 Harness 会 fail-closed，绝不把
	// 密文当作有效令牌比较。
	if cfg.Security.PasswordEnabled && cfg.Security.EncryptionKey != "" &&
		strings.HasPrefix(cfg.Harness.Token, "enc:") {
		if dec, err := Decrypt(cfg.Security.EncryptionKey, strings.TrimPrefix(cfg.Harness.Token, "enc:")); err == nil {
			cfg.Harness.Token = dec
		} else {
			fmt.Fprintf(os.Stderr, "[config] error: failed to decrypt harness token: %v; harness token disabled\n", err)
			cfg.Harness.Token = ""
		}
	}
	// GalleryExclude defaults. If the `galleryExclude:` section is absent from
	// an older config.yaml, default Enabled to true (empty excludehash.txt still
	// short-circuits with zero effect). When present, preserve explicit enabled: false.
	hasGalleryExcludeSection := bytes.Contains(raw, []byte("\ngalleryExclude:")) || bytes.HasPrefix(raw, []byte("galleryExclude:"))
	if !hasGalleryExcludeSection {
		cfg.GalleryExclude.Enabled = true
	}
	FinalizeGalleryExcludeConfig(&cfg.GalleryExclude)
	FinalizePetConfig(&cfg.Pet)
	FinalizeAssistantConfig(&cfg.Assistant)
	return cfg
}
