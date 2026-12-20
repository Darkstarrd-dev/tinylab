package jethub

// LobsterAI 目录解析形状 fixture 单测（ref lobsterai-adapter.ts
// readLobsteraiModelArray / parseLobsteraiModels）。
//
// 信封判据：code 必须为 0；data 为单层数组或双层 data.data（两种真机实测
// 形状，必须都认）。旧实现找 data.models/list/items（投机形状）且缺双层与
// code 判定——反向验证：把 lobsteraiExtractModelArray 改回旧实现，
// 「双层」「code 非零」「code 缺失」「投机形状不认」用例必变红。

import "testing"

func TestLobsteraiExtractModelArrayShapes(t *testing.T) {
	cases := []struct {
		name  string
		body  string
		wantN int
	}{
		{"单层 data 数组", `{"code":0,"message":"success","data":[{"modelId":"m-1","modelName":"M1"}]}`, 1},
		{"双层 data.data", `{"code":0,"msg":"OK","data":{"data":[{"modelId":"m-2"}]}}`, 1},
		{"code 非零", `{"code":401,"data":[{"modelId":"m-3"}]}`, 0},
		{"code 缺失", `{"data":[{"modelId":"m-4"}]}`, 0},
		{"code 字符串零", `{"code":"0","data":[{"modelId":"m-5"}]}`, 1},
		{"data 非数组非对象", `{"code":0,"data":null}`, 0},
		{"data 对象无 data 键", `{"code":0,"data":{"models":[{"modelId":"m-6"}]}}`, 0},
		{"顶层数组不认", `[{"modelId":"m-7"}]`, 0},
		{"顶层 models 投机形状不认", `{"code":0,"models":[{"modelId":"m-8"}]}`, 0},
		{"非 JSON", `not json`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseLobsteraiModels([]byte(tc.body))
			if len(got) != tc.wantN {
				t.Fatalf("parseLobsteraiModels = %d 条 (%+v), want %d", len(got), got, tc.wantN)
			}
		})
	}
}

func TestLobsteraiParseModelsIdAndName(t *testing.T) {
	// id 取 modelId 字段（非 key）；name 缺省回退 id；重复 id 保留首条。
	body := `{"code":0,"data":[
		{"modelId":"gpt-5.6-sol","modelName":"GPT-5.6-Sol"},
		{"modelName":"no-id-field"},
		{"modelId":"dup","modelName":"First"},
		{"modelId":"dup","modelName":"Second"}
	]}`
	got := parseLobsteraiModels([]byte(body))
	if len(got) != 2 {
		t.Fatalf("got %d entries (%+v), want 2", len(got), got)
	}
	if got[0].ID != "gpt-5.6-sol" || got[0].Name != "GPT-5.6-Sol" {
		t.Fatalf("entry0 = %+v", got[0])
	}
	if got[1].ID != "dup" || got[1].Name != "First" {
		t.Fatalf("entry1 = %+v, want first-seen dup", got[1])
	}
}
