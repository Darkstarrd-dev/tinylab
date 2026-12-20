// harness_freehub.go — app 层为 internal/harness 提供的 FreeHub 就绪视图
// 实现。桥接 jethub.Manager 的只读查询面。
//
// ⚠️ 就绪查询只读：绝不触发登录/浏览器（浏览器只由用户在 Free Hub 面板
// 明确操作时打开）。
package app

import (
	"strings"

	"github.com/tinylab/tinylab/internal/jethub"
)

// freeHubView 是 harness.FreeHubView 的 app 实现（nil 依赖安全：manager
// 未接线时查询返回未就绪）。
type freeHubView struct {
	jethubMgr *jethub.Manager
}

// newFreeHubView 组装视图；参数可空。
func newFreeHubView(jm *jethub.Manager) *freeHubView {
	if jm == nil {
		return nil
	}
	return &freeHubView{jethubMgr: jm}
}

// jethubProductOf 从桥接 provider ID（jethub-{provider}）提取产品 id；
// 非 jethub- 前缀 ID 按原样返回（桥接 ID 约定之外的容错）。
func jethubProductOf(providerID string) string {
	product := strings.TrimPrefix(providerID, "jethub-")
	if product == "" || product == providerID {
		product = providerID
	}
	return product
}

// JethubEnabled 报告 provider 级启用开关（manager 真相）。harness 枚举路径
// 用它复核注册表里的 jethub- provider，防 SyncKeys 异步 hook 的毫秒级旧数据
// 窗口（禁用后注册表短暂残留）。
func (v *freeHubView) JethubEnabled(providerID string) bool {
	if v.jethubMgr == nil {
		return false
	}
	return v.jethubMgr.IsProviderEnabled(jethubProductOf(providerID))
}

// JethubReady 报告 jethub Provider 可否调用：manager 已接线、provider 已启用、
// 且有至少一个**可路由**账号（SyncKeys 选号池口径——收紧自旧的
// AccountCount > 0：停用/受限/无凭据的账号不算就绪）。只读查询，绝不触发
// 登录/浏览器。
func (v *freeHubView) JethubReady(providerID string) (bool, string) {
	if v.jethubMgr == nil {
		return false, "jet hub is not wired"
	}
	product := jethubProductOf(providerID)
	if !v.jethubMgr.IsProviderEnabled(product) {
		return false, "jet hub provider " + product + " is disabled (enable it in the Free Hub panel)"
	}
	if v.jethubMgr.AccountCount(product) == 0 {
		return false, "jet hub product " + product + " has no accounts (add one in the Free Hub panel)"
	}
	if !v.jethubMgr.HasRoutableAccount(product) {
		return false, "jet hub product " + product + " has no routable account (check credentials / limits)"
	}
	return true, ""
}
