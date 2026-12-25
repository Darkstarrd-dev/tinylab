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
