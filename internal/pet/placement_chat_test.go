package pet

import "testing"

func TestPickChatCornerBounds_AllFourCornersAndClamp(t *testing.T) {
	dlg := Rect{X: 400, Y: 200, Width: 900, Height: 650}
	petSize := Size{Width: 160, Height: 160}
	workAreas := []Rect{{X: 0, Y: 0, Width: 1920, Height: 1080}}

	cases := []struct {
		r      float64
		corner string
	}{
		{0.05, "top-left"},
		{0.30, "top-right"},
		{0.60, "bottom-left"},
		{0.95, "bottom-right"},
	}
	for _, tc := range cases {
		got, corner := PickChatCornerBounds(dlg, petSize, workAreas, func() float64 { return tc.r })
		if corner != tc.corner {
			t.Fatalf("rng=%.2f: got corner=%q, want %q", tc.r, corner, tc.corner)
		}
		if got.Width != petSize.Width || got.Height != petSize.Height {
			t.Fatalf("corner=%q: unexpected size %+v", corner, got)
		}
		if got.X < 0 || got.Y < 0 || got.X+got.Width > 1920 || got.Y+got.Height > 1080 {
			t.Fatalf("corner=%q: bounds escaped workArea: %+v", corner, got)
		}
	}

	// 验证边缘贴边弹窗严格 clamp 到工作区边界，不跑出屏幕
	edgeDlg := Rect{X: 0, Y: 0, Width: 1920, Height: 1080}
	for _, r := range []float64{0.0, 0.3, 0.6, 0.99} {
		got, corner := PickChatCornerBounds(edgeDlg, petSize, workAreas, func() float64 { return r })
		if got.X < 0 || got.Y < 0 || got.X+got.Width > 1920 || got.Y+got.Height > 1080 {
			t.Fatalf("edge clamp failed for corner=%q: %+v", corner, got)
		}
	}

	// 验证多显示器选择距目标角最近的显示器工作区
	multiAreas := []Rect{
		{X: 0, Y: 0, Width: 1920, Height: 1080},
		{X: 1920, Y: 0, Width: 1920, Height: 1080},
	}
	rightDlg := Rect{X: 2100, Y: 200, Width: 800, Height: 600}
	gotMulti, _ := PickChatCornerBounds(rightDlg, petSize, multiAreas, func() float64 { return 0.9 })
	if gotMulti.X < 1920 || gotMulti.X+gotMulti.Width > 3840 {
		t.Fatalf("expected pet clamped to secondary monitor [1920,3840], got %+v", gotMulti)
	}
}
