// harness_freehub.go — app 层为 internal/harness 提供的 FreeHub 就绪/视图
// 实现。桥接 jethub.Manager/Bridge 与 webhub.Manager/Bridge 的只读查询面。
//
// ⚠️ 缺陷 24 约束（2026-10-03 用户要求）：WebhubReady 只做惰性状态报告
// （ResolveSite 不启动浏览器、不打开标签页），绝不因"看一下就绪状态"
// 就把 Chrome 拉起来。浏览器实例只由用户点击"打开站点"触发。
package app

import (
	"strings"

	"github.com/tinylab/tinylab/internal/harness"
	"github.com/tinylab/tinylab/internal/jethub"
	"github.com/tinylab/tinylab/internal/webhub"
)

// freeHubView 是 harness.FreeHubView 的 app 实现（nil 依赖安全：任一
// manager 未接线时对应查询返回未就绪）。
type freeHubView struct {
	jethubMgr *jethub.Manager
	webhubMgr *webhub.Manager
}

// newFreeHubView 组装视图；全部参数可空。
func newFreeHubView(jm *jethub.Manager, wm *webhub.Manager) *freeHubView {
	if jm == nil && wm == nil {
		return nil
	}
	return &freeHubView{jethubMgr: jm, webhubMgr: wm}
}

// JethubReady 报告 jethub Provider 可否调用：manager 已接线且该产品有
// 至少一个账号。只读查询，绝不触发登录/浏览器。
func (v *freeHubView) JethubReady(providerID string) (bool, string) {
	if v.jethubMgr == nil {
		return false, "jet hub is not wired"
	}
	product := strings.TrimPrefix(providerID, "jethub-")
	if product == "" || product == providerID {
		// 非 jethub- 前缀 ID：尝试按原样查询（桥接 ID 约定之外的容错）。
		product = providerID
	}
	if v.jethubMgr.AccountCount(product) == 0 {
		return false, "jet hub product " + product + " has no accounts (add one in the Free Hub panel)"
	}
	return true, ""
}

// WebhubReady 报告 webhub Provider 的浏览器会话是否就绪。只读：
// ResolveSite 复用缓存会话/扫描已开标签页，绝不启动浏览器或打开新标签。
func (v *freeHubView) WebhubReady(providerID string) (bool, string) {
	if v.webhubMgr == nil {
		return false, "web hub is not wired"
	}
	site, ok := webhub.SiteFromProviderID(providerID)
	if !ok {
		return false, "not a web hub provider: " + providerID
	}
	connected, attached, _ := v.webhubMgr.ResolveSite(site)
	if connected && attached {
		return true, ""
	}
	if connected {
		return false, "web hub browser is running but the site tab is not attached (open " + site + " in the Web Hub panel)"
	}
	return false, "web hub browser session not ready for site " + site + " (open the site in the Web Hub panel first)"
}

// FreeHubSnapshot 返回 webhub 站点的只读快照（jethub 条目由 Service 从
// 注册表合并，就绪状态走 JethubReady 逐 Provider 查询）。
func (v *freeHubView) FreeHubSnapshot() []harness.FreeHubInfo {
	var out []harness.FreeHubInfo
	if v.webhubMgr != nil {
		for site, prefix := range v.webhubMgr.Prefixes() {
			if prefix == "" {
				continue
			}
			info := harness.FreeHubInfo{
				ProviderID: webhub.ProviderID(site),
				Kind:       "webhub",
				Name:       site + " (Web Hub)",
				Prefix:     prefix,
				SiteDomain: site,
				Bridged:    true,
			}
			connected, attached, _ := v.webhubMgr.ResolveSite(site)
			info.Connected = connected && attached
			info.Ready = info.Connected
			if !info.Ready {
				info.Reason = "browser session not ready"
			}
			info.Models = v.webhubMgr.ModelIDs(site)
			out = append(out, info)
		}
	}
	return out
}
