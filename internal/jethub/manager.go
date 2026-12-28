package jethub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/fsutil"
)

// ProviderMeta describes one jethub provider (static metadata only — no
// account state). It feeds the Free Hub UI provider list and the bridge's
// product registry.
type ProviderMeta struct {
	// ID is the short provider name (e.g. "codearts"). It is also the
	// credential/account namespace key.
	ID string `json:"id"`
	// DisplayName is the human readable name shown in the UI.
	DisplayName string `json:"displayName"`
	// Description is a one-line capability summary.
	Description string `json:"description,omitempty"`
	// HasCredits reports whether the provider supports credit claim (签到).
	HasCredits bool `json:"hasCredits"`
	// HasBalance reports whether the provider exposes a credit balance query.
	HasBalance bool `json:"hasBalance"`
	// LoginModes lists the login flows this provider supports ("url" / "sms" / "qr").
	LoginModes []string `json:"loginModes,omitempty"`
}

// defaultProviders is the provider registry (P1 listed 11; R1/R2/R6 added
// opencode, zcode, officeace). P2/P3 fill in per-provider behavior; the
// metadata list is stable.
var defaultProviders = []ProviderMeta{
	{ID: "codearts", DisplayName: "CodeArts Agent", Description: "华为云 CodeArts", HasCredits: true, HasBalance: true, LoginModes: []string{"url"}},
	{ID: "buddy", DisplayName: "CodeBuddy", Description: "腾讯 CodeBuddy（中国版）", HasCredits: true, HasBalance: true, LoginModes: []string{"url"}},
	{ID: "workbuddy", DisplayName: "WorkBuddy", Description: "腾讯 WorkBuddy（国际版）", HasCredits: true, HasBalance: true, LoginModes: []string{"url"}},
	{ID: "lobsterai", DisplayName: "LobsterAI", Description: "有道 LobsterAI", HasCredits: true, HasBalance: true, LoginModes: []string{"url"}},
	{ID: "qoder", DisplayName: "Qoder (国际版)", Description: "阿里系 Qoder（国际版）", HasCredits: true, HasBalance: true, LoginModes: []string{"url"}},
	{ID: "qodercn", DisplayName: "Qoder", Description: "阿里系 Qoder（中国版）", HasCredits: true, HasBalance: true, LoginModes: []string{"url"}},
	// ⚠️ HasBalance 必须与「余额实现 + `/balance` 路由」同步 —— 它是前端
	// 渲染额度行与「刷新积分」按钮的**唯一**门控（`provider.hasBalance`）。
	// 漏登记不会报错，只会让该渠道**永远不显示额度数字**（用户可见损失，
	// 且从后端看不出任何异常）。`TestProviderBalanceCapabilitiesMatchImplementation`
	// 守住本表与实现不漂移。
	{ID: "trae", DisplayName: "TRAE", Description: "字节跳动 TRAE", HasCredits: true, HasBalance: true, LoginModes: []string{"url"}},
	// Cline 只有余额、**没有签到**（后端无签到接口；`HasCredits` 必须保持 false，
	// 否则面板会渲染一个必然失败的「一键领取积分」）。
	{ID: "cline", DisplayName: "Cline", Description: "Cline API", HasBalance: true, LoginModes: []string{"url"}},
	{ID: "loomy", DisplayName: "Loomy", Description: "讯飞 Loomy", HasCredits: true, HasBalance: true, LoginModes: []string{"url"}},
	// raccoon 的「领取」是**一次性登录奖励**（`onboardingTasks` 语义），不是每日
	// 签到 —— 后端无签到端点，服务端按日自动发放每日积分。
	{ID: "raccoon", DisplayName: "Raccoon", Description: "商汤小浣熊", HasCredits: true, HasBalance: true, LoginModes: []string{"url", "qr"}},
	{ID: "minimax", DisplayName: "MiniMax Code", Description: "MiniMax 中国版（Anthropic 协议族）", HasCredits: true, HasBalance: true, LoginModes: []string{"url"}},
	{ID: "minimaxintl", DisplayName: "MiniMax Code (国际版)", Description: "MiniMax 国际版（Anthropic 协议族）", HasCredits: true, HasBalance: true, LoginModes: []string{"url"}},
	// R1-7: OpenCode Zen — the first non-browser login (pasted API key) plus a
	// zero-key anonymous channel (`public`, free models only).
	//
	// ⚠️ 它的「余额」不是远端数字：Zen 没有公开的余额 API（实测 15 条候选路径
	// 全 404）。本端如实展示**真正测得到的东西** —— 通道当前是否可用、是否处于
	// 限额冷却，数据全部来自本地状态、零网络请求（OpencodeChannelBalance）。
	{ID: "opencode", DisplayName: "OpenCode Zen", Description: "OpenCode Zen（匿名免费 + API Key）", HasBalance: true, LoginModes: []string{"apikey"}},
	// R2: ZCode (智谱 z.ai 免费额度通道) — Anthropic Messages 协议 + 官方
	// CLI 设备授权登录；额度按 token 计（billing/balance 的桶）。
	{ID: "zcode", DisplayName: "ZCode", Description: "智谱 z.ai（Anthropic 协议族；CLI 设备授权）", HasCredits: true, HasBalance: true, LoginModes: []string{"url"}},
	// R13: DevEco Code（华为 DevEco Studio 内置免费通道）。无每日签到动作
	// （内置积分按日自动发放）⇒ HasCredits=false；余额 = 积分查询（配额窗口
	// 回退）。登录 = 浏览器 OAuth（纯 HTTP 本地回环回调，无 CDP 依赖）。
	{ID: "deveco", DisplayName: "DevEco Code", Description: "华为 DevEco Code（内置免费通道）", HasBalance: true, LoginModes: []string{"url"}},
	// R13: QuWork — 标准 OpenAI 网关 + 网页登录（CDP 捕获 llm_token）。
	// 无每日签到、无刷新（llm_token refreshable: false）。
	{ID: "qurwork", DisplayName: "QuWork", Description: "QuWork（OpenAI 兼容网关）", HasBalance: true, LoginModes: []string{"url"}},
	// R6: OfficeAce（华为 ModelArts MaaS 云直连）— cloud-direct OAuth +
	// 匿名 code 轮询；额度按 token 计（V11 签名的 /v1/subscription）。
	{ID: "officeace", DisplayName: "OfficeAce", Description: "华为 ModelArts MaaS（云直连）", HasCredits: true, HasBalance: true, LoginModes: []string{"url"}},
	// R6: Accio（阿里 Accio Work）— 标准 OAuth2 + PKCE 公开客户端；token 走
	// body（头上放 Bearer 恒 200+流内 402）；额度只读（credit 计，无签到）。
	{ID: "accio", DisplayName: "Accio (阿里)", Description: "阿里 Accio Work（阿里云 AI 门户）", HasCredits: false, HasBalance: true, LoginModes: []string{"url"}},
	// R7-2: ModelScope 魔搭社区 — API Key 凭据，OpenAI 兼容推理端点，魔粒余额端点。
	{ID: "modelscope", DisplayName: "ModelScope (魔搭)", Description: "阿里达摩院魔搭社区（API Key 凭据，支持中国/国际站）", HasCredits: true, HasBalance: true, LoginModes: []string{"apikey"}},
	// R7-3: AutoClaw (智谱清言桌面端) — 手机号短信登录，动态 MD5 签名，积分钱包余额，每日签到。
	{ID: "autoclaw", DisplayName: "AutoClaw (智谱)", Description: "智谱清言桌面端（手机号短信登录）", HasCredits: true, HasBalance: true, LoginModes: []string{"sms"}},
	// R12: AutoClaw 国际版 — Z.ai OAuth 回调登录（固定白名单端口 + Connection: close），共用推理与钱包协议。
	{ID: "autoclawintl", DisplayName: "AutoClaw (国际版)", Description: "智谱清言国际版（Z.ai OAuth 登录）", HasCredits: true, HasBalance: true, LoginModes: []string{"url"}},
	// R10: Codely（Unity 团结引擎）— 自有设备码轮询登录；推理先换发 sk- CLI key
	// 再做 HMAC 签名。额度以积分计（usage/summary），每日签到走 points/check-in。
	{ID: "codely", DisplayName: "Codely (Unity)", Description: "Unity 团结引擎（设备码登录 + HMAC 签名推理）", HasCredits: true, HasBalance: true, LoginModes: []string{"url"}},
	// R12: Qiniu（七牛云 AI）— 长期静态 API Key，OpenAI 兼容推理 + 免鉴权远端目录（无余额/签到端点）。
	{ID: "qiniu", DisplayName: "Qiniu (七牛云)", Description: "七牛云 AI 大模型推理（静态 API Key）", HasCredits: false, HasBalance: false, LoginModes: []string{"apikey"}},
	// R12: BaiZhiCloud（百智云）— Anthropic Messages 推理 + 控制台 Cookie 积分钱包 & 每日 Cap PoW 签到。
	{ID: "baizhi", DisplayName: "百智云", Description: "百智云大模型商店（Anthropic 协议；浏览器捕获或 API Key）", HasCredits: true, HasBalance: true, LoginModes: []string{"browser", "apikey"}},
	// R12: MonkeyCode（国内/国际站）— Anthropic Messages + HMAC-SHA256 Prompt 签名；Cookie 查钱包与每日 Cap PoW 签到。
	{ID: "monkeycode", DisplayName: "MonkeyCode", Description: "MonkeyCode 中国版（Anthropic 协议 + Prompt 签名）", HasCredits: true, HasBalance: true, LoginModes: []string{"browser", "apikey"}},
	{ID: "monkeycodeintl", DisplayName: "MonkeyCode (国际版)", Description: "MonkeyCode 国际版（Anthropic 协议 + Prompt 签名）", HasCredits: true, HasBalance: true, LoginModes: []string{"browser", "apikey"}},
	// R12: Magicrew（超级麦吉 / MagiCrew 国际版）— OpenAI 兼容 + 2h 网关密钥串行续期 + 多包到期余额 + 每日登录积分。
	{ID: "magicrew", DisplayName: "超级麦吉", Description: "超级麦吉中国版（letsmagic.cn；每日 +200 积分 + 新人任务）", HasCredits: true, HasBalance: true, LoginModes: []string{"browser", "apikey"}},
	{ID: "magicrewintl", DisplayName: "MagiCrew (国际版)", Description: "MagiCrew 国际版（magicrew.ai；每日 +50 积分）", HasCredits: true, HasBalance: true, LoginModes: []string{"browser", "apikey"}},
	// R14: QwenWork（千问办公双站：中国站 / 国际站）— PKCE 浏览器登录 + T1→T2 会话桥 + 钱包余额（无每日签到）。
	{ID: "qwenwork", DisplayName: "千问办公", Description: "千问办公中国站（qwenwork.cn；PKCE 登录 + OpenAI/Anthropic 双协议）", HasCredits: false, HasBalance: true, LoginModes: []string{"url"}},
	{ID: "qwenworkintl", DisplayName: "QwenWork (国际版)", Description: "千问办公国际站（qwenwork.ai；PKCE 登录 + OpenAI/Anthropic 双协议）", HasCredits: false, HasBalance: true, LoginModes: []string{"url"}},
	// R14: 腾讯 Marvis（应用宝 AI 助手）— 纯 Go qimei36 + uskey 现签 + 11 模型静态目录 + 令牌钱包余额（无每日签到）。
	{ID: "marvis", DisplayName: "腾讯 Marvis", Description: "腾讯应用宝 AI 助手（纯 Go uskey/qimei36 现签 + 令牌钱包）", HasCredits: false, HasBalance: true, LoginModes: []string{"url"}},
}

// Providers returns the static provider metadata list (a copy).
func Providers() []ProviderMeta {
	out := make([]ProviderMeta, len(defaultProviders))
	copy(out, defaultProviders)
	return out
}

// ProviderExists reports whether the given provider id is known.
func ProviderExists(id string) bool {
	for _, p := range defaultProviders {
		if p.ID == id {
			return true
		}
	}
	return false
}

// accountEntry mirrors the original plugin's ProviderAccountEntry (§1.5 backup
// compatibility): id/provider/nickname/enabled/credentialRef/createdAt plus the
// runtime display fields (expiresAt/refreshable/modelRateLimits).
type accountEntry struct {
	ID            string `json:"id"`
	Provider      string `json:"provider"`
	Nickname      string `json:"nickname"`
	Enabled       bool   `json:"enabled"`
	CredentialRef string `json:"credentialRef"`
	CreatedAt     int64  `json:"createdAt"`
	ExpiresAt     int64  `json:"expiresAt,omitempty"`
	Refreshable   bool   `json:"refreshable"`
	// ModelRateLimits maps model id → reset timestamp (ms since epoch).
	// 0/absent = not rate limited.
	ModelRateLimits map[string]int64 `json:"modelRateLimits,omitempty"`
	// OpencodeFingerprintGeneration is the opencode fingerprint generation
	// (ref ProviderAccountEntry.opencodeFingerprintGeneration).
	//
	// 只存**整数代次**而不是指纹本体：project id 由 `(identity, 代次)` 唯一决定，
	// 用户点「轮换指纹」时 +1 即可整体换一份新的 project id。
	OpencodeFingerprintGeneration int `json:"opencodeFingerprintGeneration,omitempty"`
	// OpencodeProxy is the account's egress proxy (ref
	// ProviderAccountEntry.opencodeProxy)，已接入 per-key transport（§3.10）。
	OpencodeProxy string `json:"opencodeProxy,omitempty"`
	// 以下 6 个字段对齐上游 ProviderAccountEntry（src/types.ts:52-241），确保
	// 备份导入/导出双向无损透传，同时支持封禁态展示与渠道级账号代理。
	PolicyBlockedAtMs           int64  `json:"policyBlockedAtMs,omitempty"`
	PolicyBlockedMessage        string `json:"policyBlockedMessage,omitempty"`
	TraeCheckinDeviceGeneration int    `json:"traeCheckinDeviceGeneration,omitempty"`
	GeminiProxy                 string `json:"geminiProxy,omitempty"`
	QoderProxy                  string `json:"qoderProxy,omitempty"`
	MinimaxIntlProxy            string `json:"minimaxIntlProxy,omitempty"`
}

// accountsFile is the persisted shape of accounts.json: account index +
// model blacklist + prefix mapping + permanent-credit locks. It intentionally
// mirrors the original JetHubConfig semantics (§1.5) so backup import/export
// stays compatible.
type accountsFile struct {
	Accounts       []accountEntry             `json:"accounts"`
	DisabledModels map[string]map[string]bool `json:"disabledModels,omitempty"`
	// Prefixes maps provider id → user-defined call prefix ("" = not bridged).
	Prefixes map[string]string `json:"prefixes,omitempty"`
	// PermanentLocks marks providers whose selection should only consume
	// soon-expiring credits (原版「锁定永久积分」provider 级开关；备份里的
	// permanentLocks 表)。Only true values are meaningful.
	PermanentLocks map[string]bool `json:"permanentLocks,omitempty"`
	// ProxyEnabled marks providers whose login/credits/inference outbound
	// calls route through the global upstream proxy (per-provider Use Proxy
	// toggle; absent = direct).
	ProxyEnabled map[string]bool `json:"proxyEnabled,omitempty"`
	// EnabledProviders 是 provider 级启用开关（feat/freehub-adjust B）：
	// 缺失 = 默认关闭；显式 false 是用户手动关闭（一次性迁移绝不顶开）。
	// 开启的 provider 由 SyncKeys 桥接；关闭的从注册表移除（前缀保留，
	// 重新开启自动恢复）。
	EnabledProviders map[string]bool `json:"enabledProviders,omitempty"`
	// EnabledModels 是模型级启用开关（feat/freehub-adjust D）：provider →
	// 模型 id → bool，缺失 = 默认关闭。它是**单一**模型开关——取代旧
	// DisabledModels 黑名单（该字段仅为备份兼容保留，SyncKeys 不再消费）。
	EnabledModels map[string]map[string]bool `json:"enabledModels,omitempty"`
	// EnabledMigrated 是 B+D 启用态一次性迁移的标记（Bridge.MigrateEnableState）：
	// 首次运行后开关状态完全由上面两张表管理，迁移不再重复运行。
	EnabledMigrated bool `json:"enabledMigrated,omitempty"`
	// ClaimSnapshots 是账号 → 最近一次真领到（kind=claimed 且领后余额查询
	// 成功）的快照（harness claim/credit 轮，见 claim_snapshot.go）。
	// **不进 BackupPayload**：导入丢快照是已接受的运行时状态代价。
	ClaimSnapshots map[string]ClaimSnapshot `json:"claimSnapshots,omitempty"`
}

// Account is the public view of one account entry.
type Account struct {
	ID              string           `json:"id"`
	Provider        string           `json:"provider"`
	Nickname        string           `json:"nickname"`
	Enabled         bool             `json:"enabled"`
	CredentialRef   string           `json:"credentialRef"`
	CreatedAt       int64            `json:"createdAt"`
	ExpiresAt       int64            `json:"expiresAt,omitempty"`
	Refreshable     bool             `json:"refreshable"`
	ModelRateLimits map[string]int64 `json:"modelRateLimits,omitempty"`
	HasCredential   bool             `json:"hasCredential"`
	// RotationOrder 是**生效的选号优先级**（0 起，越小越先被选中），由池内顺序
	// 算出，**不持久化**（顺序本身就是真相）。
	//
	// ⚠️ 它不等于池内下标：桥接时匿名通道恒殿后（见 Bridge.SyncKeys），故面板上
	// 的序号必须用这个字段，而不是列表下标 —— 否则用户看到的序号与实际的选号
	// 次序不一致（拖到第一位却仍最后一个被选中，正是最难排查的那类误解）。
	RotationOrder int `json:"rotationOrder"`

	// OpencodeFingerprintGeneration / OpencodeProxy are the per-account opencode
	// dimensions (ref ProviderAccountEntry 的同名字段)：指纹代次可轮换，出口代理已接线。
	OpencodeFingerprintGeneration int    `json:"opencodeFingerprintGeneration,omitempty"`
	OpencodeProxy                 string `json:"opencodeProxy,omitempty"`
	PolicyBlockedAtMs             int64  `json:"policyBlockedAtMs,omitempty"`
	PolicyBlockedMessage          string `json:"policyBlockedMessage,omitempty"`
	TraeCheckinDeviceGeneration   int    `json:"traeCheckinDeviceGeneration,omitempty"`
	GeminiProxy                   string `json:"geminiProxy,omitempty"`
	QoderProxy                    string `json:"qoderProxy,omitempty"`
	MinimaxIntlProxy              string `json:"minimaxIntlProxy,omitempty"`
	// Anonymous marks the provider's anonymous channel (opencode 的 `public`).
	// 面板据此打「匿名」标签并解释「额度按出口 IP 计」。
	//
	// ⚠️ 它由**凭据内容**判定（昵称可被用户改，改了不该改变它是匿名通道这个事实），
	// 与 ref 的 `opencode-anon-` id 前缀判据等价 —— 本端的账号 id 是
	// `{provider}-{8hex}`，不带 anon 段，故前缀判据在这里**永远不命中**。
	Anonymous bool `json:"anonymous,omitempty"`
	// AccountName / Phone 是从**凭据**现读出来的展示值（ref
	// ProviderAccountStatus.accountName / phone）：账号池条目不存它们（凭据可能在
	// 别处被更新），故属于「状态」而非「存储」。
	//
	// ⚠️ 取不到就不设字段（宁可不显示，也不猜）：zcode 的手机号由 17 位 user_id
	// 的前 11 位派生（上游从不下发手机号字段），前缀不像手机号时手机号为空。
	AccountName string `json:"accountName,omitempty"`
	Phone       string `json:"phone,omitempty"`

	// anonymous marks the provider's anonymous channel (opencode 的 `public`).
	// Unexported: it only feeds RotationOrder's computation and must never be
	// serialized (凭据内容不是对外契约的一部分).
	anonymous bool
}

// Manager owns the jethub account/credential storage and the provider bridge.
// It is safe for concurrent use.
type Manager struct {
	mu sync.RWMutex

	dir string
	// key is the jethub-owned AES key for credentials.json (always present;
	// created on first use under {dir}/key). NOT cfg.Security.EncryptionKey —
	// that one belongs to password protection and can be cleared/rotated.
	key string
	// legacyKey is the config-provided key, used ONLY to migrate credentials
	// written by an older build that encrypted with it (may be "").
	legacyKey string

	accounts accountsFile
	// credentials maps provider → accountID → credential JSON value.
	// Stored encrypted at rest; the in-memory form is the decrypted map.
	credentials map[string]map[string]json.RawMessage

	// augmenters holds per-provider RequestAugmenter implementations (P2/P3
	// adapters register here; Augment dispatches by provider).
	augmenters map[string]RequestAugmenterFunc
	// inferURLs holds per-provider FULL inference endpoints declared by the
	// product table (Product.InferURL). Customize returns them verbatim —
	// without this, `urlutil.BuildUpstreamURL(BaseURL, 进站路径)` produces the
	// wrong path for every product whose BaseURL is a host root (the raccoon
	// 405 / minimax 404 defect family).
	inferURLs map[string]string
	// onAccountCredentialed fires after a credential write so the app can
	// re-sync bridged keys (wired to Bridge.SyncKeys).
	onAccountCredentialed func(provider string)
	// browserOpener opens a login URL in the browser/session chosen for this
	// request (wired by internal/app to Manager.OpenLoginURL). nil (unit tests)
	// = no browser is launched at all.
	browserOpener func(url string, opt OpenOptions)
	// loginOpen is the remembered browser/session selection — the +新建账号
	// dialog pre-selects it. Persisted in {dir}/login-open.json (its own file:
	// a backup import must not reset a local UI preference).
	loginOpen OpenOptions

	// codeartsRefreshLocks serializes credential renewals per credentialRef
	// (ref cf5edab): concurrent refreshes would consume the same refresh_token
	// and Huawei STS invalidates the old one on success, so a concurrent loser
	// reads a spurious invalid_grant.
	codeartsRefreshLocks sync.Map

	// officeaceRefreshLocks is the officeace twin of codeartsRefreshLocks:
	// the STS refresh_token is ONE-TIME (successful exchange invalidates it),
	// so renewals must be serialized per credentialRef with a re-read inside
	// the lock (officeace_refresh.go, ref officeace-auth.ts §2 铁律).
	officeaceRefreshLocks sync.Map

	// accioRefreshLocks is the accio twin of the two maps above: the refresh
	// endpoint ROTATES the refresh_token (successful renewal invalidates the
	// old one), so concurrent refreshes of the same credentialRef would race
	// "1 success N invalid_grant" — serialize per ref with a re-read inside
	// the lock (accio_refresh.go).
	accioRefreshLocks sync.Map

	// refreshLocks 为全渠道通用的 per-(provider, credentialRef) 续期串行锁，
	// 防止并发刷新消费同一枚一次性 refresh_token。
	refreshLocks sync.Map

	// sharedClients lazily-built outbound clients (direct + proxy-routed).
	sharedClients jethubClients
	// proxyURL is the global upstream proxy for jethub outbound calls (wired
	// from config by the app; nil = direct). Immutable once set.
	proxyURL *url.URL
	// keyProxyMu guards keyProxyClients: per-account egress proxy clients, built
	// on first use (see httpClientForAccount). 空 map = 没有任何账号设过自己的
	// 出口，此时出站走 provider 级开关（与加这个能力之前完全一致）。
	keyProxyMu      sync.Mutex
	keyProxyClients map[string]*http.Client

	logger Logger
}

// Logger is the logging surface the manager needs (structurally satisfied by
// *console.Logger).
type Logger interface {
	Info(format string, args ...any)
	Warn(format string, args ...any)
	Error(format string, args ...any)
	// Debug — feat/freehub-adjust R2：低频诊断日志（如无凭据目录回落）。
	// console.Logger 已具备；实现此接口的测试 fake 须同步补齐。
	Debug(format string, args ...any)
}

// NewManager creates a Manager rooted at dir (resolved by
// config.ResolveJetHubDir). Missing directories/files are created lazily on
// first save; a fresh manager starts with an empty state.
//
// ⚠️ Credential encryption key (real defect): the key used to be
// cfg.Security.EncryptionKey, whose lifecycle belongs to **password
// protection** — disabling that feature clears it, and setting a password
// rotates it. Every user without password protection (the default) therefore
// could never store a credential: the first successful login ended with
// "jethub: no encryption key available for credentials storage". The manager
// now owns its key in {dir}/key (0600, same AES-256-GCM primitive);
// legacyKey (the config key, possibly "") is only used to migrate credentials
// that an older build encrypted with it.
func NewManager(dir, legacyKey string, logger Logger) (*Manager, error) {
	m := &Manager{
		dir:         dir,
		legacyKey:   legacyKey,
		logger:      logger,
		credentials: map[string]map[string]json.RawMessage{},
		augmenters:  map[string]RequestAugmenterFunc{},
		accounts: accountsFile{
			DisabledModels: map[string]map[string]bool{},
			Prefixes:       map[string]string{},
		},
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("jethub: create dir: %w", err)
	}
	key, err := m.loadOrCreateKey()
	if err != nil {
		return nil, err
	}
	m.key = key
	if err := m.loadAccounts(); err != nil {
		return nil, err
	}
	if err := m.loadCredentials(); err != nil {
		return nil, err
	}
	if m.accounts.PermanentLocks == nil {
		m.accounts.PermanentLocks = map[string]bool{}
	}
	if m.accounts.ProxyEnabled == nil {
		m.accounts.ProxyEnabled = map[string]bool{}
	}
	if m.accounts.EnabledProviders == nil {
		m.accounts.EnabledProviders = map[string]bool{}
	}
	if m.accounts.EnabledModels == nil {
		m.accounts.EnabledModels = map[string]map[string]bool{}
	}
	if m.accounts.ClaimSnapshots == nil {
		m.accounts.ClaimSnapshots = map[string]ClaimSnapshot{}
	}
	// Cosmetic preference: a missing/corrupt file degrades to the legacy
	// default browser rather than failing startup.
	if err := m.loadLoginOpenPrefs(); err != nil && logger != nil {
		logger.Warn("[jethub] %v", err)
	}
	return m, nil
}

// keyPath is the jethub-owned credential encryption key file.
func (m *Manager) keyPath() string { return filepath.Join(m.dir, "key") }

// loadOrCreateKey reads {dir}/key, generating and persisting one on first use.
// The file is created 0600 (workspace-local secret; never travels in backups).
func (m *Manager) loadOrCreateKey() (string, error) {
	if data, err := os.ReadFile(m.keyPath()); err == nil {
		if key := strings.TrimSpace(string(data)); key != "" {
			return key, nil
		}
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("jethub: read key: %w", err)
	}
	key, err := config.GenerateKey()
	if err != nil {
		return "", fmt.Errorf("jethub: generate credential key: %w", err)
	}
	if err := fsutil.AtomicWrite(m.keyPath(), []byte(key), 0600); err != nil {
		return "", fmt.Errorf("jethub: write key: %w", err)
	}
	return key, nil
}

func (m *Manager) accountsPath() string { return filepath.Join(m.dir, "accounts.json") }
func (m *Manager) credentialsPath() string {
	return filepath.Join(m.dir, "credentials.json")
}

func (m *Manager) loadAccounts() error {
	data, err := os.ReadFile(m.accountsPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("jethub: read accounts: %w", err)
	}
	var af accountsFile
	if err := json.Unmarshal(data, &af); err != nil {
		return fmt.Errorf("jethub: parse accounts: %w", err)
	}
	if af.DisabledModels == nil {
		af.DisabledModels = map[string]map[string]bool{}
	}
	if af.Prefixes == nil {
		af.Prefixes = map[string]string{}
	}
	if af.PermanentLocks == nil {
		af.PermanentLocks = map[string]bool{}
	}
	if af.ProxyEnabled == nil {
		af.ProxyEnabled = map[string]bool{}
	}
	m.accounts = af
	return nil
}

func (m *Manager) loadCredentials() error {
	data, err := os.ReadFile(m.credentialsPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("jethub: read credentials: %w", err)
	}
	// Envelope: {"enc": "<base64 AES-GCM of the inner JSON>"} — identical
	// primitive to config.Security password encryption.
	var env struct {
		Enc string `json:"enc"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return fmt.Errorf("jethub: parse credentials envelope: %w", err)
	}
	if env.Enc == "" {
		return nil
	}
	plain, err := config.Decrypt(m.key, env.Enc)
	migrated := false
	if err != nil && m.legacyKey != "" {
		// Older builds encrypted with cfg.Security.EncryptionKey. If that key
		// still decrypts the file, adopt the data and re-encrypt under the
		// jethub-owned key (one-way migration; a later password change can no
		// longer orphan the credentials).
		if legacyPlain, legacyErr := config.Decrypt(m.legacyKey, env.Enc); legacyErr == nil {
			plain, err = legacyPlain, nil
			migrated = true
		}
	}
	if err != nil {
		return fmt.Errorf("jethub: decrypt credentials: %w", err)
	}
	var creds map[string]map[string]json.RawMessage
	if err := json.Unmarshal([]byte(plain), &creds); err != nil {
		return fmt.Errorf("jethub: parse credentials: %w", err)
	}
	m.credentials = creds
	if migrated {
		if m.logger != nil {
			m.logger.Info("[jethub] 凭据已从 config 加密密钥迁移到 Free Hub 自持密钥")
		}
		if err := m.saveCredentialsLocked(); err != nil {
			return fmt.Errorf("jethub: migrate credentials: %w", err)
		}
	}
	return nil
}

func (m *Manager) saveAccountsLocked() error {
	data, err := json.MarshalIndent(&m.accounts, "", "  ")
	if err != nil {
		return err
	}
	if err := fsutil.AtomicWrite(m.accountsPath(), data, 0600); err != nil {
		return fmt.Errorf("jethub: write accounts: %w", err)
	}
	return nil
}

func (m *Manager) saveCredentialsLocked() error {
	plain, err := json.Marshal(m.credentials)
	if err != nil {
		return err
	}
	if m.key == "" {
		// Unreachable since the key is self-provisioned at construction
		// (NewManager → loadOrCreateKey); kept as a defensive guard.
		return fmt.Errorf("jethub: no encryption key available for credentials storage")
	}
	enc, err := config.Encrypt(m.key, string(plain))
	if err != nil {
		return fmt.Errorf("jethub: encrypt credentials: %w", err)
	}
	data, err := json.MarshalIndent(map[string]string{"enc": enc}, "", "  ")
	if err != nil {
		return err
	}
	if err := fsutil.AtomicWrite(m.credentialsPath(), data, 0600); err != nil {
		return fmt.Errorf("jethub: write credentials: %w", err)
	}
	return nil
}

// Accounts lists accounts of one provider (HasCredential filled in).
//
// ⚠️ **返回顺序 = 池内顺序 = 选号优先级**（用户拖拽排序的结果）。面板按这个
// 顺序渲染卡片，桥接按同一个顺序分配 `Priority` —— 顺序是唯一真相，不存在第二份
// 「排序表」。
func (m *Manager) Accounts(provider string) []Account {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []Account
	for _, a := range m.accounts.Accounts {
		if a.Provider != provider {
			continue
		}
		// ⚠️ 用 toAccount() 而不是手写字段列表：手写会随字段增加而**静默漏拷**
		// （真实踩过：新增 per-account 出口代理后这里没跟着加，于是面板显示已设置、
		// 桥接的 key 上却是空的 —— 看起来生效、实际没生效）。
		acc := a.toAccount()
		_, acc.HasCredential = m.credentials[provider][a.CredentialRef]
		acc.anonymous = m.isAnonymousAccountLocked(provider, a.CredentialRef)
		acc.Anonymous = acc.anonymous
		acc.AccountName, acc.Phone = m.credentialDisplayLocked(provider, a.CredentialRef)
		out = append(out, acc)
	}
	return withRotationOrder(out)
}

// isAnonymousAccountLocked reports whether the credential behind ref is the
// provider product's anonymous channel key (opencode: the literal `public`).
// Must be called with m.mu held.
func (m *Manager) isAnonymousAccountLocked(provider, ref string) bool {
	anon := anonymousKeyFor(provider)
	if anon == "" {
		return false
	}
	raw, ok := m.credentials[provider][ref]
	if !ok || len(raw) == 0 {
		return false
	}
	var cred struct {
		APIKey string `json:"api_key"`
	}
	if err := jsonUnmarshal(raw, &cred); err != nil {
		return false
	}
	return cred.APIKey == anon
}

// credentialDisplayLocked derives the display-only values a card can show from
// the credential itself (accountName / masked phone). Must be called with m.mu
// held. Returns ("", "") when the provider has nothing extra to show.
//
// ⚠️ 刻意**只做 zcode**：其余渠道的凭据里没有比 `nickname` 更好的展示值
// （登录时已经写了可读标签），凭空多读一份凭据只会多一条无用分支。
func (m *Manager) credentialDisplayLocked(provider, ref string) (accountName, phone string) {
	if provider != "zcode" {
		return "", ""
	}
	raw, ok := m.credentials[provider][ref]
	if !ok || len(raw) == 0 {
		return "", ""
	}
	var cred ZcodeCredential
	if err := jsonUnmarshal(raw, &cred); err != nil {
		return "", ""
	}
	// AccountLabel 优先（登录时写的可读标签），其次 AccountName。
	return firstNonEmpty(cred.AccountLabel, cred.AccountName), cred.Phone
}

// anonymousKeyFor returns the provider's anonymous-channel key literal, or ""
// when the provider has no anonymous channel (the product registry owns the
// value; this is the one place the account layer needs it).
func anonymousKeyFor(provider string) string {
	if provider == "opencode" {
		return opencodeAnonymousKey
	}
	return ""
}

// withRotationOrder fills RotationOrder for a provider's account list: keyed
// accounts take 0..n-1 in pool order, anonymous ones follow (100+) — the same
// rule Bridge.SyncKeys applies to the rotation keys, so the number shown on the
// card is the number the selector actually uses.
func withRotationOrder(accounts []Account) []Account {
	if len(accounts) == 0 {
		return accounts
	}
	order := 0
	anonOrder := anonymousKeyPriorityBase
	for i := range accounts {
		if accounts[i].anonymous {
			accounts[i].RotationOrder = anonOrder
			anonOrder++
			continue
		}
		accounts[i].RotationOrder = order
		order++
	}
	return accounts
}

// ReorderAccounts rewrites the pool order of one provider's accounts to match
// ids. The order **is** the rotation priority (桥接时按位置分配 Priority），故这
// 是「拖拽调整选号顺序」的唯一写入口。
//
// ⚠️ 严格校验集合相等：ids 必须**恰好**是该 provider 的全部账号（不重不漏）。
// 宽松处理（只搬给定的那几个、其余追加在后）会让一次不完整的拖拽把用户排好的
// 顺序**部分**打乱，且无法察觉 —— 宁可明确报错。
func (m *Manager) ReorderAccounts(provider string, ids []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	current := map[string]*accountEntry{}
	count := 0
	for i := range m.accounts.Accounts {
		if m.accounts.Accounts[i].Provider != provider {
			continue
		}
		current[m.accounts.Accounts[i].ID] = &m.accounts.Accounts[i]
		count++
	}
	if count == 0 {
		return fmt.Errorf("jethub: provider %q 没有账号", provider)
	}
	if len(ids) != count {
		return fmt.Errorf("jethub: 顺序表必须包含全部 %d 个账号（收到 %d 个）", count, len(ids))
	}
	seen := map[string]bool{}
	reordered := make([]accountEntry, 0, len(ids))
	for _, id := range ids {
		entry, ok := current[id]
		if !ok {
			return fmt.Errorf("jethub: 账号 %q 不属于 %s", id, provider)
		}
		if seen[id] {
			return fmt.Errorf("jethub: 顺序表里有重复的账号 %q", id)
		}
		seen[id] = true
		reordered = append(reordered, *entry)
	}
	// 保持其它 provider 的相对位置：把它们插回原来的槽位上。
	out := make([]accountEntry, 0, len(m.accounts.Accounts))
	next := 0
	for _, existing := range m.accounts.Accounts {
		if existing.Provider != provider {
			out = append(out, existing)
			continue
		}
		out = append(out, reordered[next])
		next++
	}
	m.accounts.Accounts = out
	return m.saveAccountsLocked()
}

// AddAccount appends a new account entry (login flows call this after
// generating the id/credentialRef pair).
func (m *Manager) AddAccount(a Account) error {
	// 账号集变化 ⇒ 仅使该渠道的余额合计失效（锁序：balanceMu 不得在 m.mu 内获取）。
	InvalidateBalanceSummary(a.Provider)
	// 账号登录 ⇒ 硬失效该渠道远端目录（兑现注册表「账号登录/变动」语义）：
	// 新账号的目录应彻底取代旧目录；随后的 SetCredential hook（SyncKeys）
	// 因此会回源重建桥接模型表。锁序同 InvalidateBalanceSummary（目录缓存锁
	// 不得在 m.mu 内获取）。⚠️ 不接 SetCredential：token 例行轮换也走那里，
	// 硬失效会让 keep-on-failure（R13 软刷新设计）每 30 分钟被清空一次。
	InvalidateCatalogCache(a.Provider)
	m.mu.Lock()
	defer m.mu.Unlock()
	// Idempotent guard: duplicate ids are rejected.
	for _, existing := range m.accounts.Accounts {
		if existing.ID == a.ID {
			return fmt.Errorf("jethub: account %s already exists", a.ID)
		}
	}
	m.accounts.Accounts = append(m.accounts.Accounts, accountEntryFromAccount(a))
	return m.saveAccountsLocked()
}

// FindAccount locates one account by id (any provider).
func (m *Manager) FindAccount(id string) (Account, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, a := range m.accounts.Accounts {
		if a.ID == id {
			return a.toAccount(), true
		}
	}
	return Account{}, false
}

// AccountCount returns the number of accounts registered for a provider.
func (m *Manager) AccountCount(provider string) int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	n := 0
	for _, a := range m.accounts.Accounts {
		if a.Provider == provider {
			n++
		}
	}
	return n
}

// EnabledAccountCount returns the number of enabled accounts with a
// credential present for a provider (the bridge Keys source).
func (m *Manager) EnabledAccountCount(provider string) int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	n := 0
	for _, a := range m.accounts.Accounts {
		if a.Provider != provider || !a.Enabled {
			continue
		}
		if _, ok := m.credentials[provider][a.CredentialRef]; ok {
			n++
		}
	}
	return n
}

// ErrNotFound is returned when an account id does not resolve.
var ErrNotFound = fmt.Errorf("jethub: account not found")

// UpdateAccount patches nickname/enabled/expiresAt/refreshable of an account.
func (m *Manager) UpdateAccount(id string, patch func(*Account)) error {
	var provider string
	m.mu.Lock()
	for i := range m.accounts.Accounts {
		if m.accounts.Accounts[i].ID != id {
			continue
		}
		provider = m.accounts.Accounts[i].Provider
		a := m.accounts.Accounts[i].toAccount()
		wasEnabled := a.Enabled
		patch(&a)
		m.accounts.Accounts[i] = accountEntryFromAccount(a)
		err := m.saveAccountsLocked()
		enabledChanged := a.Enabled != wasEnabled
		m.mu.Unlock()
		if err == nil && provider != "" {
			InvalidateBalanceSummary(provider)
			// 启用/停用切换 = 账号集变化 ⇒ 硬失效目录；nickname/refreshable
			// 补丁（周期刷新路径高频调用）不触发，避免重取风暴。
			if enabledChanged {
				InvalidateCatalogCache(provider)
			}
		}
		return err
	}
	m.mu.Unlock()
	return ErrNotFound
}

// DeleteAccount removes an account entry and its credential. The account's
// dedicated browser profile (Session == "isolated" logins) is dropped on a
// best-effort basis afterwards — never while holding the state lock, and never
// by killing a browser (a running one keeps its files locked; the directory is
// left behind in that case, which is harmless).
func (m *Manager) DeleteAccount(id string) error {
	profileDir := m.IsolatedProfileDir(id)
	if err := m.deleteAccountEntry(id); err != nil {
		return err
	}
	go m.cleanupIsolatedProfile(profileDir)
	return nil
}

// deleteAccountEntry is the locked half of DeleteAccount.
func (m *Manager) deleteAccountEntry(id string) error {
	m.mu.Lock()
	for i, a := range m.accounts.Accounts {
		if a.ID != id {
			continue
		}
		provider := a.Provider
		if perProvider, ok := m.credentials[a.Provider]; ok {
			delete(perProvider, a.CredentialRef)
		}
		m.accounts.Accounts = append(m.accounts.Accounts[:i], m.accounts.Accounts[i+1:]...)
		err := m.saveAccountsLocked()
		m.mu.Unlock()
		if err == nil && provider != "" {
			InvalidateBalanceSummary(provider)
			// 账号删除 = 账号集变化 ⇒ 硬失效目录（目录凭据源可能已消失）。
			InvalidateCatalogCache(provider)
		}
		return err
	}
	m.mu.Unlock()
	return ErrNotFound
}

// SetCredential stores the credential JSON for an account ref and refreshes
// the account's expiresAt/refreshable display fields.
func (m *Manager) SetCredential(provider, credentialRef string, credentialJSON []byte, expiresAt int64, refreshable bool) error {
	// 新凭据 = 该账号第一次「查得到余额」⇒ 仅使该渠道合计失效（锁序同 AddAccount）。
	InvalidateBalanceSummary(provider)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.credentials[provider] == nil {
		m.credentials[provider] = map[string]json.RawMessage{}
	}
	m.credentials[provider][credentialRef] = json.RawMessage(credentialJSON)
	for i := range m.accounts.Accounts {
		if m.accounts.Accounts[i].Provider == provider && m.accounts.Accounts[i].CredentialRef == credentialRef {
			m.accounts.Accounts[i].ExpiresAt = expiresAt
			m.accounts.Accounts[i].Refreshable = refreshable
		}
	}
	if err := m.saveCredentialsLocked(); err != nil {
		return err
	}
	if err := m.saveAccountsLocked(); err != nil {
		return err
	}
	// Fire the credential hook outside the storage path concern: the app
	// wires it to Bridge.SyncKeys so bridged keys pick up the new token.
	if m.onAccountCredentialed != nil {
		go m.onAccountCredentialed(provider)
	}
	return nil
}

// Credential resolves the stored credential JSON for one account.
func (m *Manager) Credential(provider, credentialRef string) (json.RawMessage, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.credentials[provider][credentialRef]
	return v, ok
}

// Prefix returns the configured call prefix for a provider ("" = none).
func (m *Manager) Prefix(provider string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.accounts.Prefixes[provider]
}

// IsProviderEnabled 报告 provider 级启用开关（feat/freehub-adjust B）：
// 缺失 = 默认关闭。关闭的 provider 由 SyncKeys 移出注册表（前缀保留）；
// 重新开启后自动重建桥接。
func (m *Manager) IsProviderEnabled(provider string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.accounts.EnabledProviders[provider]
}

// SetProviderEnabled 切换 provider 级启用开关并落盘。⚠️ 两个方向都写**显式值**
// （关闭存 false 而非删 key）：一次性迁移把「key 缺失」视为未配置过、可能
// grandfather 置开，而显式 false 是用户的决定，绝不顶开。落盘后触发凭据
// hook（与 SetCredential 同路径 → Bridge.SyncKeys），门控即时生效。
func (m *Manager) SetProviderEnabled(provider string, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.accounts.EnabledProviders == nil {
		m.accounts.EnabledProviders = map[string]bool{}
	}
	m.accounts.EnabledProviders[provider] = enabled
	if err := m.saveAccountsLocked(); err != nil {
		return err
	}
	if m.onAccountCredentialed != nil {
		go m.onAccountCredentialed(provider)
	}
	return nil
}

// HasRoutableAccount 报告 provider 是否有至少一个能进入 SyncKeys 选号池的账号
// （Enabled && 未被 policy-block && 未被永久积分锁挡 && 有凭据 && 能取出
// 非空 token）——最严格的「真能路由」口径。迁移（B）与 harness JethubReady
// 用它，避免「有账号但一个都路由不了」被当成就绪。
func (m *Manager) HasRoutableAccount(provider string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.hasRoutableAccountLocked(provider)
}

// hasRoutableAccountLocked 是 HasRoutableAccount 的持锁版本。调用方必须持有
// m.mu；永久积分锁状态内联读取（IsBlockedByPermanentLock 会取同一把锁，
// 持锁时不可调用）。判据与 Bridge.SyncKeys 选号池逐条对齐。
func (m *Manager) hasRoutableAccountLocked(provider string) bool {
	permLocked := m.accounts.PermanentLocks[provider]
	for _, a := range m.accounts.Accounts {
		if a.Provider != provider || !a.Enabled || a.PolicyBlockedAtMs > 0 {
			continue
		}
		if permLocked {
			tempCreditMu.RLock()
			snap, ok := tempCreditState[a.ID]
			tempCreditMu.RUnlock()
			if ok && snap.Known && !snap.HasTemporary {
				continue
			}
		}
		cred, ok := m.credentials[provider][a.CredentialRef]
		if !ok {
			continue
		}
		if token, err := accessTokenOf(provider, cred); err == nil && token != "" {
			return true
		}
	}
	return false
}

// IsModelEnabled 报告单个模型的启用开关（feat/freehub-adjust D；缺失 = 关闭）。
func (m *Manager) IsModelEnabled(provider, modelID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.accounts.EnabledModels[provider][modelID]
}

// SetModelEnabled 切换单个模型的启用开关（单一开关，决策 4——取代旧
// DisabledModels 黑名单）并落盘。⚠️ 两个方向都写**显式值**（关闭存 false
// 而非删条目）：per-provider map 的存在性是迁移标记，删掉最后一条会让
// 一次性迁移把该 provider 的模型重新种子回来。
func (m *Manager) SetModelEnabled(provider, modelID string, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	per := m.accounts.EnabledModels[provider]
	if per == nil {
		per = map[string]bool{}
	}
	per[modelID] = enabled
	m.accounts.EnabledModels[provider] = per
	return m.saveAccountsLocked()
}

// SetModelsEnabled 一次写入批量切换多个模型的开关（批量管理），落盘一次。
func (m *Manager) SetModelsEnabled(provider string, modelIDs []string, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(modelIDs) == 0 {
		return nil
	}
	per := m.accounts.EnabledModels[provider]
	if per == nil {
		per = map[string]bool{}
	}
	changed := false
	for _, id := range modelIDs {
		if id == "" || per[id] == enabled {
			continue
		}
		per[id] = enabled
		changed = true
	}
	m.accounts.EnabledModels[provider] = per
	if !changed {
		return nil
	}
	return m.saveAccountsLocked()
}

// EnabledModelsFor 返回 provider 的**开启**快照（模型 id → true）。
func (m *Manager) EnabledModelsFor(provider string) map[string]bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := map[string]bool{}
	for id, v := range m.accounts.EnabledModels[provider] {
		if v {
			out[id] = true
		}
	}
	return out
}

// SetModelDisabled adds/removes one model on the provider blacklist.
func (m *Manager) SetModelDisabled(provider, modelID string, disabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	perProvider := m.accounts.DisabledModels[provider]
	if perProvider == nil {
		perProvider = map[string]bool{}
	}
	if disabled {
		perProvider[modelID] = true
	} else {
		delete(perProvider, modelID)
	}
	if len(perProvider) == 0 {
		delete(m.accounts.DisabledModels, provider)
	} else {
		m.accounts.DisabledModels[provider] = perProvider
	}
	return m.saveAccountsLocked()
}

// DisabledModels returns the blacklist snapshot for a provider (model id → true).
func (m *Manager) DisabledModels(provider string) map[string]bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := map[string]bool{}
	for id, v := range m.accounts.DisabledModels[provider] {
		if v {
			out[id] = true
		}
	}
	return out
}

// UpdateModelRateLimit records a per-account/per-model rate-limit reset time.
//
// ⚠️ 已有**更长（或等长）**的标记时直接返回、不改写：限流是**滚动窗口**，同一次
// 限流会在多个路径上被重复上报（proxy 的 429 分支 + BillingLockError 分支），
// 每次都写会把解禁时刻往后推、并做一次无意义的原子写盘。语义与 ref
// account-pool.ts 的 `updateModelRateLimit`（「已有更长的限流标记」跳过）一致。
//
// ⚠️ 调用方是 proxy 的限流锁观察者（见 rotation.Selector.SetRateLimitObserver），
// 对**非 Free Hub** 的 key 会拿到 ErrNotFound —— 那是正常路径，调用方忽略即可。
func (m *Manager) UpdateModelRateLimit(accountID, modelID string, resetAtMs int64) error {
	if modelID == "" {
		// 空模型名会落下一个脏键（ref account-pool.ts:51 记的同型坑）。
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.accounts.Accounts {
		if m.accounts.Accounts[i].ID != accountID {
			continue
		}
		if existing, ok := m.accounts.Accounts[i].ModelRateLimits[modelID]; ok && existing >= resetAtMs {
			return nil
		}
		if m.accounts.Accounts[i].ModelRateLimits == nil {
			m.accounts.Accounts[i].ModelRateLimits = map[string]int64{}
		}
		m.accounts.Accounts[i].ModelRateLimits[modelID] = resetAtMs
		return m.saveAccountsLocked()
	}
	return ErrNotFound
}

// ClearAccountModelRateLimit removes one rate-limit marker from an account.
func (m *Manager) ClearAccountModelRateLimit(accountID, modelID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.accounts.Accounts {
		if m.accounts.Accounts[i].ID != accountID {
			continue
		}
		if m.accounts.Accounts[i].ModelRateLimits == nil {
			return nil
		}
		delete(m.accounts.Accounts[i].ModelRateLimits, modelID)
		return m.saveAccountsLocked()
	}
	return ErrNotFound
}

// ClearModelRateLimits removes every rate-limit marker of a provider's
// accounts (accountID "" = all accounts), skipping internal bookkeeping keys
// (isBookkeepingRateLimitKey). Returns the number of cleared markers.
func (m *Manager) ClearModelRateLimits(provider, accountID string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cleared := 0
	for i := range m.accounts.Accounts {
		e := &m.accounts.Accounts[i]
		if e.Provider != provider {
			continue
		}
		if accountID != "" && e.ID != accountID {
			continue
		}
		if len(e.ModelRateLimits) == 0 {
			continue
		}
		for modelID := range e.ModelRateLimits {
			if !isBookkeepingRateLimitKey(modelID) {
				delete(e.ModelRateLimits, modelID)
				cleared++
			}
		}
		if len(e.ModelRateLimits) == 0 {
			e.ModelRateLimits = nil
		}
	}
	if cleared == 0 {
		return 0, nil
	}
	return cleared, m.saveAccountsLocked()
}

// PermanentLocked reports whether a provider's permanent-credit lock is on
// (原版「锁定永久积分」开关，仅 {loomy, buddy, workbuddy} 暴露该能力).
func (m *Manager) PermanentLocked(provider string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.accounts.PermanentLocks[provider] == true
}

// PermanentLocksSnapshot returns a sanitized copy of the lock table (only
// true entries — matching the original's sanitizePermanentLocks backup form).
func (m *Manager) PermanentLocksSnapshot() map[string]bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := map[string]bool{}
	for p, v := range m.accounts.PermanentLocks {
		if v {
			out[p] = true
		}
	}
	return out
}

// SetPermanentLocked toggles a provider's permanent-credit lock and persists it.
func (m *Manager) SetPermanentLocked(provider string, locked bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if locked {
		m.accounts.PermanentLocks[provider] = true
	} else {
		delete(m.accounts.PermanentLocks, provider)
	}
	return m.saveAccountsLocked()
}

// ClearDisabledModels resets a provider's model blacklist (原版「恢复默认」：
// 所有模型重新显示并回到桥接供应商的模型列表).
func (m *Manager) ClearDisabledModels(provider string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.accounts.DisabledModels[provider]; !ok {
		return nil
	}
	delete(m.accounts.DisabledModels, provider)
	return m.saveAccountsLocked()
}

// SetModelsDisabled applies the blacklist flag to many models in one write
// (batch delete/restore) and persists once.
func (m *Manager) SetModelsDisabled(provider string, modelIDs []string, disabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(modelIDs) == 0 {
		return nil
	}
	perProvider := m.accounts.DisabledModels[provider]
	if perProvider == nil {
		perProvider = map[string]bool{}
	}
	changed := false
	for _, id := range modelIDs {
		if id == "" {
			continue
		}
		if disabled {
			if !perProvider[id] {
				perProvider[id] = true
				changed = true
			}
		} else if perProvider[id] {
			delete(perProvider, id)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	if len(perProvider) == 0 {
		delete(m.accounts.DisabledModels, provider)
	} else {
		m.accounts.DisabledModels[provider] = perProvider
	}
	return m.saveAccountsLocked()
}

// toAccount / accountEntryFromAccount convert between the storage and public
// shapes (kept as methods to make field additions explicit).
func (e accountEntry) toAccount() Account {
	return Account{
		ID: e.ID, Provider: e.Provider, Nickname: e.Nickname,
		Enabled: e.Enabled, CredentialRef: e.CredentialRef,
		CreatedAt: e.CreatedAt, ExpiresAt: e.ExpiresAt,
		Refreshable: e.Refreshable, ModelRateLimits: e.ModelRateLimits,
		OpencodeFingerprintGeneration: e.OpencodeFingerprintGeneration,
		OpencodeProxy:                 e.OpencodeProxy,
		PolicyBlockedAtMs:             e.PolicyBlockedAtMs,
		PolicyBlockedMessage:          e.PolicyBlockedMessage,
		TraeCheckinDeviceGeneration:   e.TraeCheckinDeviceGeneration,
		GeminiProxy:                   e.GeminiProxy,
		QoderProxy:                    e.QoderProxy,
		MinimaxIntlProxy:              e.MinimaxIntlProxy,
	}
}

func accountEntryFromAccount(a Account) accountEntry {
	return accountEntry{
		ID: a.ID, Provider: a.Provider, Nickname: a.Nickname,
		Enabled: a.Enabled, CredentialRef: a.CredentialRef,
		CreatedAt: a.CreatedAt, ExpiresAt: a.ExpiresAt,
		Refreshable: a.Refreshable, ModelRateLimits: a.ModelRateLimits,
		OpencodeFingerprintGeneration: a.OpencodeFingerprintGeneration,
		OpencodeProxy:                 a.OpencodeProxy,
		PolicyBlockedAtMs:             a.PolicyBlockedAtMs,
		PolicyBlockedMessage:          a.PolicyBlockedMessage,
		TraeCheckinDeviceGeneration:   a.TraeCheckinDeviceGeneration,
		GeminiProxy:                   a.GeminiProxy,
		QoderProxy:                    a.QoderProxy,
		MinimaxIntlProxy:              a.MinimaxIntlProxy,
	}
}
