package jethub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// CodeArts 签到确认严谨判据（ref 38387b4）的回归：确认失败及异常业务码
// 不得报签到成功。

// codeartsClaimMock 返回一个覆盖 statistics/plugin + delivery + claim +
// confirm 四端点的 mock；claimBody/confirmBody 为 nil 时用默认成功形态。
func codeartsClaimMock(t *testing.T, claimStatus int, claimBody string, confirmStatus int, confirmBody string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "statistics/plugin"):
			w.Write([]byte(`{"package":{"is_credit_package":true},"metrics":[{"name":"usageTotalPackageCredit","package_credit_remain":1000}]}`))
		case strings.Contains(r.URL.Path, "/v1/ops/delivery"):
			w.Write([]byte(`{"code":0,"data":{"items":[{"campaignId":1,"type":"USER_LOGIN","claimable":true,"status":"ENTRY","benefitAmount":1000}]}}`))
		case strings.Contains(r.URL.Path, "/v1/ops/claim"):
			if claimStatus != 0 {
				w.WriteHeader(claimStatus)
			}
			if claimBody != "" {
				w.Write([]byte(claimBody))
			}
		case strings.Contains(r.URL.Path, "/v1/ops/confirm"):
			if confirmStatus != 0 {
				w.WriteHeader(confirmStatus)
			}
			if confirmBody != "" {
				w.Write([]byte(confirmBody))
			}
		default:
			w.WriteHeader(404)
		}
	}))
}

func TestClaimCodeArtsStrictEnvelope(t *testing.T) {
	cases := []struct {
		name          string
		claimStatus   int
		claimBody     string
		confirmStatus int
		confirmBody   string
		wantKind      string
		wantContains  string
	}{
		{
			name: "confirm HTTP 503 不得报 claimed", claimStatus: 200,
			claimBody: `{"code":0,"data":{"id":"b1","benefitAmount":1000}}`,
			wantKind: "failed", wantContains: "确认",
		},
		{
			name: "confirm 业务码失败", claimStatus: 200,
			claimBody:     `{"code":0,"data":{"id":"b1","benefitAmount":1000}}`,
			confirmStatus: 200, confirmBody: `{"code":40002,"message":"权益确认失败","data":null}`,
			wantKind: "failed", wantContains: "权益确认失败",
		},
		{
			name: "confirm 字符串业务码失败", claimStatus: 200,
			claimBody:     `{"code":0,"data":{"id":"b1","benefitAmount":1000}}`,
			confirmStatus: 200, confirmBody: `{"code":"40002","message":"权益确认失败","data":null}`,
			wantKind: "failed", wantContains: "权益确认失败",
		},
		{
			name: "confirm 缺少业务码", claimStatus: 200,
			claimBody:     `{"code":0,"data":{"id":"b1","benefitAmount":1000}}`,
			confirmStatus: 200, confirmBody: `{}`,
			wantKind: "failed", wantContains: "code",
		},
		{
			name: "confirm 成功（data 对象）", claimStatus: 200,
			claimBody:     `{"code":0,"data":{"id":"b1","benefitAmount":1000}}`,
			confirmStatus: 200, confirmBody: `{"code":0,"data":{}}`,
			wantKind: "claimed",
		},
		{
			name: "claim 缺少 code 不得退化成功", claimStatus: 200,
			claimBody: `{"data":{"id":"b1","benefitAmount":1000}}`,
			wantKind:  "failed", wantContains: "code",
		},
		{
			name: "claim 非法 code", claimStatus: 200,
			claimBody: `{"code":"abc","data":{"id":"b1"}}`,
			wantKind:  "failed", wantContains: "无效",
		},
		{
			name: "claim code=0 但缺 data", claimStatus: 200,
			claimBody: `{"code":0}`,
			wantKind:  "failed", wantContains: "data",
		},
		{
			name: "字符串成功码照常解包", claimStatus: 200,
			claimBody: `{"code":"0","data":{"id":null,"benefitAmount":1000}}`,
			wantKind:  "claimed",
		},
		{
			name: "字符串幂等码照常判已领", claimStatus: 200,
			claimBody: `{"code":"40001","message":"已领取"}`,
			wantKind:  "already-claimed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newAugmentTestManager(t)
			srv := codeartsClaimMock(t, tc.claimStatus, tc.claimBody, tc.confirmStatus, tc.confirmBody)
			defer srv.Close()
			setSnapBase(srv.URL)
			acc, _ := m.FindAccount(firstCodeArtsAccount(t, m))
			outcome, err := m.ClaimCodeArtsDaily(context.Background(), acc.ID)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if outcome.Kind != tc.wantKind {
				t.Fatalf("kind = %q, want %q (%+v)", outcome.Kind, tc.wantKind, outcome)
			}
			if tc.wantContains != "" && !strings.Contains(outcome.Message, tc.wantContains) {
				t.Fatalf("message %q must contain %q", outcome.Message, tc.wantContains)
			}
			// 失败/已领不得携带领取收益（上游 not.toHaveProperty('credit') 同款）。
			if tc.wantKind != "claimed" && outcome.Credit != 0 {
				t.Fatalf("non-claimed outcome must carry no credit: %+v", outcome)
			}
		})
	}
}

func TestCodeartsCheckEnvelopeStrictness(t *testing.T) {
	// 合法形态。
	if _, data, msg, ok := codeartsCheckEnvelope(map[string]any{"code": float64(0), "data": map[string]any{}}); !ok || data == nil || msg != "" {
		t.Fatalf("valid envelope: %v %v", data, msg)
	}
	// 数字字符串成功码。
	if _, _, _, ok := codeartsCheckEnvelope(map[string]any{"code": "0", "data": map[string]any{}}); !ok {
		t.Fatal(`string code "0" must pass`)
	}
	// 非法 code 形态。
	for _, doc := range []map[string]any{
		{},                                        // 缺 code
		{"code": nil},                             // nil code
		{"code": "abc", "data": map[string]any{}}, // 非数字字符串
		{"code": true, "data": map[string]any{}},  // 布尔
		{"code": float64(1.5), "data": map[string]any{}}, // 非整数
	} {
		if _, _, _, ok := codeartsCheckEnvelope(doc); ok {
			t.Fatalf("must reject: %v", doc)
		}
	}
	// code=0 但 data 非对象。
	if _, _, msg, ok := codeartsCheckEnvelope(map[string]any{"code": float64(0), "data": "x"}); ok || !strings.Contains(msg, "data") {
		t.Fatalf("non-object data must fail: %v %s", ok, msg)
	}
	// nil 文档。
	if _, _, _, ok := codeartsCheckEnvelope(nil); ok {
		t.Fatal("nil doc must fail")
	}
}
