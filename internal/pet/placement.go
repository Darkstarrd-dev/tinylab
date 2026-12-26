package pet

import "math"

// WindowBobPx is the top margin reserved above the sprite so its vertical bob
// never clips against the top edge of the borderless pet window.
const WindowBobPx = 4

const (
	defaultMarginRight  = 64
	defaultMarginBottom = 16
)

// Point is an integer screen coordinate.
type Point struct {
	X int
	Y int
}

// Size is a width/height extent in pixels.
type Size struct {
	Width  int
	Height int
}

// Rect is a screen work-area or window rectangle.
type Rect struct {
	X      int
	Y      int
	Width  int
	Height int
}

// halfWidth uses floor division so an odd-width pet never drifts a pixel on drag.
func halfWidth(width int) int {
	return width / 2
}

// DefaultWindowAnchor places the pet's bottom-center feet near the bottom-right
// corner of the primary display work area.
func DefaultWindowAnchor(primaryWorkArea Rect, winSize Size) Point {
	return Point{
		X: primaryWorkArea.X + primaryWorkArea.Width - defaultMarginRight - halfWidth(winSize.Width),
		Y: primaryWorkArea.Y + primaryWorkArea.Height - defaultMarginBottom,
	}
}

func distanceToArea(pt Point, area Rect) float64 {
	dx := 0
	if pt.X < area.X {
		dx = area.X - pt.X
	} else if maxX := area.X + area.Width - 1; pt.X > maxX {
		dx = pt.X - maxX
	}
	dy := 0
	if pt.Y < area.Y {
		dy = area.Y - pt.Y
	} else if maxY := area.Y + area.Height - 1; pt.Y > maxY {
		dy = pt.Y - maxY
	}
	return math.Hypot(float64(dx), float64(dy))
}

func clampInt(val, start, room int) int {
	if room < 0 {
		room = 0
	}
	if val < start {
		return start
	}
	if maxV := start + room; val > maxV {
		return maxV
	}
	return val
}

// WindowBounds computes the clamped whole-window rectangle on the monitor
// nearest to the pet's feet (anchor.X, anchor.Y-1), ensuring an unplugged
// display or resize never strands the pet off-screen.
func WindowBounds(anchor Point, winSize Size, workAreas []Rect) Rect {
	x := anchor.X - halfWidth(winSize.Width)
	y := anchor.Y - winSize.Height
	if len(workAreas) == 0 {
		return Rect{X: x, Y: y, Width: winSize.Width, Height: winSize.Height}
	}
	feet := Point{X: anchor.X, Y: anchor.Y - 1}
	nearest := workAreas[0]
	bestDist := distanceToArea(feet, nearest)
	for _, area := range workAreas[1:] {
		if d := distanceToArea(feet, area); d < bestDist {
			bestDist = d
			nearest = area
		}
	}
	return Rect{
		X:      clampInt(x, nearest.X, nearest.Width-winSize.Width),
		Y:      clampInt(y, nearest.Y, nearest.Height-winSize.Height),
		Width:  winSize.Width,
		Height: winSize.Height,
	}
}

// WindowAnchorOf derives the bottom-center foot anchor from a window rectangle.
func WindowAnchorOf(bounds Rect) Point {
	return Point{
		X: bounds.X + halfWidth(bounds.Width),
		Y: bounds.Y + bounds.Height,
	}
}

// ChatCornerNames lists the four dialog corners supported for random pet docking.
var ChatCornerNames = []string{"top-left", "top-right", "bottom-left", "bottom-right"}

// PickChatCornerBounds selects one of the four corners of dialogRect using rng
// (defaults to index 0 when nil), places the pet window lightly overlapping the
// chosen corner without blocking the dialog header/footer action areas, and
// clamps the resulting window rectangle inside the nearest work area.
func PickChatCornerBounds(dialogRect Rect, petSize Size, workAreas []Rect, rng func() float64) (Rect, string) {
	if petSize.Width < 1 {
		petSize.Width = 1
	}
	if petSize.Height < 1 {
		petSize.Height = 1
	}
	idx := 0
	if rng != nil {
		v := rng()
		if v < 0 {
			v = 0
		} else if v >= 1 {
			v = 0.999999
		}
		idx = int(math.Floor(v * float64(len(ChatCornerNames))))
		if idx >= len(ChatCornerNames) {
			idx = len(ChatCornerNames) - 1
		}
	}
	corner := ChatCornerNames[idx]

	// 让宠物轻搭弹窗外角（约 3/4 位于外侧、1/4 贴角边缘），兼顾视觉灵动与不遮挡关闭/发送按钮。
	insetX := petSize.Width / 4
	insetY := petSize.Height / 4
	var x, y int
	switch corner {
	case "top-left":
		x = dialogRect.X - petSize.Width + insetX
		y = dialogRect.Y - petSize.Height + insetY
	case "top-right":
		x = dialogRect.X + dialogRect.Width - insetX
		y = dialogRect.Y - petSize.Height + insetY
	case "bottom-left":
		x = dialogRect.X - petSize.Width + insetX
		y = dialogRect.Y + dialogRect.Height - insetY
	default: // "bottom-right"
		x = dialogRect.X + dialogRect.Width - insetX
		y = dialogRect.Y + dialogRect.Height - insetY
	}

	raw := Rect{X: x, Y: y, Width: petSize.Width, Height: petSize.Height}
	if len(workAreas) == 0 {
		return raw, corner
	}

	// 选择距宠物中心最近的显示器工作区进行防出屏 clamp。
	center := Point{X: x + halfWidth(petSize.Width), Y: y + petSize.Height/2}
	nearest := workAreas[0]
	bestDist := distanceToArea(center, nearest)
	for _, area := range workAreas[1:] {
		if d := distanceToArea(center, area); d < bestDist {
			bestDist = d
			nearest = area
		}
	}
	return Rect{
		X:      clampInt(x, nearest.X, nearest.Width-petSize.Width),
		Y:      clampInt(y, nearest.Y, nearest.Height-petSize.Height),
		Width:  petSize.Width,
		Height: petSize.Height,
	}, corner
}
