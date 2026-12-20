package jethub

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tinylab/tinylab/internal/upstreamerr"
)

// Trae X-Device-Id 15 位数字派生（ref e7621e3，issue #239）与结构化 1005
// 套餐拒绝（ref 0e27657）的回归。

func TestResolveSoloDeviceIDNumericUID(t *testing.T) {
	// 16 位纯数字 uid（本机真实形态之一）⇒ 15 位纯数字。
	cred := &TraeCredential{UID: "5609797625199124", DeviceID: "abcdef0123456789abcdef0123456789"}
	got := resolveSoloDeviceID(cred)
	if len(got) != 15 || !isAllDigits(got) {
		t.Fatalf("15-digit numeric expected, got %q", got)
	}
	// 14 位纯数字 uid（第二种真实长度）亦然。
	cred2 := &TraeCredential{UID: "12345678901234", DeviceID: cred.DeviceID}
	got2 := resolveSoloDeviceID(cred2)
	if len(got2) != 15 || !isAllDigits(got2) {
		t.Fatalf("14-digit uid must also derive 15 digits, got %q", got2)
	}
	// 不同 uid ⇒ 不同设备号（派生稳定且分离）。
	if got == got2 {
		t.Fatal("different uids must derive different device ids")
	}
	// 确定性：同 uid 多次调用逐字相同。
	if resolveSoloDeviceID(cred) != got {
		t.Fatal("derivation must be deterministic")
	}
}

func TestResolveSoloDeviceIDFallback(t *testing.T) {
	hex32 := "abcdef0123456789abcdef0123456789"
	// uid 缺失 ⇒ 回退凭据 device_id（原行为逐字不变，存量凭据免重登）。
	if got := resolveSoloDeviceID(&TraeCredential{DeviceID: hex32}); got != hex32 {
		t.Fatalf("missing uid must fall back: %q", got)
	}
	// uid 非纯数字 ⇒ 回退。
	if got := resolveSoloDeviceID(&TraeCredential{UID: "ZDxY6oEjmoaX", DeviceID: hex32}); got != hex32 {
		t.Fatalf("non-numeric uid must fall back: %q", got)
	}
	// uid 过短（<6 位）⇒ 回退。
	if got := resolveSoloDeviceID(&TraeCredential{UID: "12345", DeviceID: hex32}); got != hex32 {
		t.Fatalf("short uid must fall back: %q", got)
	}
	// uid 数字但 device_id 为空 ⇒ 仍发 15 位数字（不出现空头）。
	got := resolveSoloDeviceID(&TraeCredential{UID: "5609797625199124"})
	if len(got) != 15 || !isAllDigits(got) {
		t.Fatalf("numeric uid must derive even without device_id: %q", got)
	}
	// uid 非数字且 device_id 为空 ⇒ 空串（调用方不发该头，绝不 undefined）。
	if got := resolveSoloDeviceID(&TraeCredential{UID: "abc"}); got != "" {
		t.Fatalf("must not fabricate a device id: %q", got)
	}
}

func TestSoloDeviceIDSameSourceAsCheckin(t *testing.T) {
	// ⚠️ 同源守卫：同一 uid，对话头与签到头的 X-Device-Id 逐字相同
	// （签到侧 = traeSeededDigits(15, uid, "devid")，salt 固定）。
	// 反向验证：给 SOLO 另写一份 salt 不同的派生 ⇒ 本用例变红。
	for _, uid := range []string{"560979762519912454", "12345678901234"} {
		cred := &TraeCredential{UID: uid, DeviceID: "abcdef0123456789abcdef0123456789"}
		solo := traeSOLOHeaders(cred, true, 0)["X-Device-Id"]
		checkin := traeCheckinHeaders(cred, uid)["X-Device-Id"]
		if solo == "" || solo != checkin {
			t.Fatalf("uid %s: solo %q != checkin %q (must be same derivation)", uid, solo, checkin)
		}
		if len(solo) != 15 || !isAllDigits(solo) {
			t.Fatalf("uid %s: device id must be 15 digits: %q", uid, solo)
		}
	}
}

func TestSoloHeadersOmitEmptyDeviceID(t *testing.T) {
	// uid 非数字且 device_id 为空 ⇒ 不发 X-Device-Id（不出现空串/undefined）。
	h := traeSOLOHeaders(&TraeCredential{UID: "abc"}, true, 0)
	if v, ok := h["X-Device-Id"]; ok {
		t.Fatalf("empty device id must omit the header, got %q", v)
	}
}

func TestTraeInterceptResponseStructured1005PlanLimit(t *testing.T) {
	m := &Manager{}
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"structured 1005 no plan keyword", `{"code":1005,"message":"model not in plan"}`, true},
		{"structured 1005 with plan text", `{"code":1005,"message":"plan limit exceeded"}`, true},
		{"string code does not count", `{"code":"1005","message":"x"}`, false},
		{"array does not count", `[{"code":1005}]`, false},
		{"scalar does not count", `1005`, false},
		{"non-JSON does not count (text table may still fire)", `rate limited`, false},
		{"other code does not count", `{"code":4001,"message":"x"}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := traeIsPlanLimitBody(tc.body); got != tc.want {
				t.Fatalf("traeIsPlanLimitBody(%q) = %v, want %v", tc.body, got, tc.want)
			}
		})
	}
	// 端到端：HTTP 403 + {"code":1005}（不带 plan 关键词）⇒ BillingLockError
	// （账号×模型锁 + 换号），而不是落进通用分类把整池误标冷却。
	// 反向验证：去掉 traeIsPlanLimitBody 接线 ⇒ 本断言变红（err 为 nil，正文透传）。
	resp := &http.Response{
		StatusCode: http.StatusForbidden,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(`{"code":1005,"message":"model not in plan"}`)),
	}
	_, _, err := m.traeInterceptResponse(resp, "glm-5.2", true)
	var ble *upstreamerr.BillingLockError
	if !errors.As(err, &ble) {
		t.Fatalf("structured 1005 must produce BillingLockError, got %v", err)
	}
	if !strings.Contains(ble.Reason, "1005") {
		t.Fatalf("reason must mention the plan rejection: %s", ble.Reason)
	}
}

func TestTraeInterceptResponseHTTPQuotaTextStillWorks(t *testing.T) {
	// 既有文案判据不得回退：4008 / exceeded the quota / 1005+plan 仍命中。
	m := &Manager{}
	for _, body := range []string{
		`{"code":4008,"message":"quota"}`,
		`{"message":"exceeded the quota for this plan"}`,
		`{"message":"1005 plan limit"}`,
	} {
		resp := &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(body)),
		}
		_, _, err := m.traeInterceptResponse(resp, "glm-5.2", true)
		var ble *upstreamerr.BillingLockError
		if !errors.As(err, &ble) {
			t.Fatalf("body %q must still hit the quota path, got %v", body, err)
		}
	}
}
