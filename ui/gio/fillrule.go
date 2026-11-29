package gio

import (
	"bytes"
	"image"
	"image/draw"
	"math"
	"reflect"
	"regexp"

	"github.com/srwiley/oksvg"
	"github.com/srwiley/rasterx"
	"golang.org/x/image/math/fixed"
)

// fillRules matches fill-rule declarations, as attributes or in CSS. oksvg
// ignores fill-rule, so they're rewritten by markFillRules as
// stroke-leadlinecap, a property of oksvg's own that SVGs don't use but that
// oksvg inherits the way SVG inherits fill-rule.
var fillRules = regexp.MustCompile(`(?i)\bfill-rule(\s*=\s*["']\s*|\s*:\s*)(evenodd|nonzero)\b`)

// evenOddMarker and nonZeroMarker are the lead line caps that stand in for
// each fill rule while oksvg parses.
var evenOddMarker, nonZeroMarker = rasterx.QuadraticCap, rasterx.CubicCap

func markFillRules(data []byte) []byte {
	return fillRules.ReplaceAllFunc(data, func(m []byte) []byte {
		sub := fillRules.FindSubmatch(m)
		marker := "cubic"
		if bytes.EqualFold(sub[2], []byte("evenodd")) {
			marker = "quadratic"
		}
		return append(append([]byte("stroke-leadlinecap"), sub[1]...), marker...)
	})
}

// applyFillRules turns the markers left by markFillRules back into fill rules.
func applyFillRules(icon *oksvg.SvgIcon) {
	evenOdd := reflect.ValueOf(evenOddMarker).Pointer()
	nonZero := reflect.ValueOf(nonZeroMarker).Pointer()
	for i := range icon.SVGPaths {
		p := &icon.SVGPaths[i]
		if p.LeadLineCap == nil {
			continue
		}
		switch reflect.ValueOf(p.LeadLineCap).Pointer() {
		case evenOdd:
			p.UseNonZeroWinding = false
			p.LeadLineCap = nil
		case nonZero:
			p.LeadLineCap = nil
		}
	}
}

// fillScanner is a rasterx.ScannerGV that can also fill with the even-odd
// rule, which ScannerGV ignores. Even-odd fills accumulate signed coverage the
// way golang.org/x/image/vector does, then fold the winding number so that
// odd windings are filled and even ones aren't.
type fillScanner struct {
	*rasterx.ScannerGV
	evenOdd       bool
	width, height int32
	area          []float32
	penX, penY    float32
}

func newFillScanner(width, height int, dest draw.Image) *fillScanner {
	return &fillScanner{ScannerGV: rasterx.NewScannerGV(width, height, dest, dest.Bounds())}
}

func (s *fillScanner) SetBounds(width, height int) {
	s.ScannerGV.SetBounds(width, height)
	s.width, s.height = int32(width), int32(height)
	s.area = make([]float32, width*height)
}

func (s *fillScanner) Clear() {
	s.ScannerGV.Clear()
	clear(s.area)
}

func (s *fillScanner) SetWinding(useNonZeroWinding bool) {
	s.evenOdd = !useNonZeroWinding
}

func (s *fillScanner) Start(a fixed.Point26_6) {
	s.ScannerGV.Start(a)
	s.penX, s.penY = float32(a.X)/64, float32(a.Y)/64
}

func (s *fillScanner) Line(b fixed.Point26_6) {
	s.ScannerGV.Line(b)
	if s.evenOdd {
		s.lineTo(float32(b.X)/64, float32(b.Y)/64)
	}
}

func (s *fillScanner) Draw() {
	if !s.evenOdd {
		s.ScannerGV.Draw()
		return
	}
	mask := image.NewAlpha(image.Rect(0, 0, int(s.width), int(s.height)))
	var acc float32
	for i, v := range s.area {
		acc += v
		a := float64(acc)
		a -= 2 * math.Floor(a/2)
		if a > 1 {
			a = 2 - a
		}
		mask.Pix[i] = uint8(255.99998 * a)
	}
	b := s.Dest.Bounds()
	draw.DrawMask(s.Dest, b, s.Source, s.Offset, mask, b.Min, draw.Over)
}

// lineTo adds the signed area a line from the pen to (bx, by) covers to each
// pixel, as golang.org/x/image/vector's floating point rasteriser does.
func (s *fillScanner) lineTo(bx, by float32) {
	ax, ay := s.penX, s.penY
	s.penX, s.penY = bx, by
	dir := float32(1)
	if ay > by {
		dir, ax, ay, bx, by = -1, bx, by, ax, ay
	}
	if by-ay <= 0.000001 {
		return
	}
	dxdy := (bx - ax) / (by - ay)

	x := ax
	y := int32(math.Floor(float64(ay)))
	yMax := min(int32(math.Ceil(float64(by))), s.height)
	width := s.width
	add := func(buf []float32, i int32, v float32) {
		j := uint(max(min(i, width), 0))
		if j < uint(len(buf)) {
			buf[j] += v
		}
	}

	for ; y < yMax; y++ {
		dy := min(float32(y+1), by) - max(float32(y), ay)
		xNext := x + float32(dy*dxdy)
		if y < 0 {
			x = xNext
			continue
		}
		buf := s.area[y*width:]
		d := float32(dy * dir)
		x0, x1 := x, xNext
		if x > xNext {
			x0, x1 = x1, x0
		}
		x0i := int32(math.Floor(float64(x0)))
		x0Floor := float32(x0i)
		x1i := int32(math.Ceil(float64(x1)))
		x1Ceil := float32(x1i)

		if x1i <= x0i+1 {
			xmf := float32(0.5*(x+xNext)) - x0Floor
			add(buf, x0i, d-float32(d*xmf))
			add(buf, x0i+1, float32(d*xmf))
		} else {
			inv := 1 / (x1 - x0)
			x0f := x0 - x0Floor
			oneMinusX0f := 1 - x0f
			a0 := float32(0.5 * inv * oneMinusX0f * oneMinusX0f)
			x1f := x1 - x1Ceil + 1
			am := float32(0.5 * inv * x1f * x1f)

			add(buf, x0i, float32(d*a0))
			if x1i == x0i+2 {
				add(buf, x0i+1, float32(d*(1-a0-am)))
			} else {
				a1 := float32(inv * (1.5 - x0f))
				add(buf, x0i+1, float32(d*(a1-a0)))
				dTimesInv := float32(d * inv)
				for xi := x0i + 2; xi < x1i-1; xi++ {
					add(buf, xi, dTimesInv)
				}
				add(buf, x1i-1, float32(d*(1-(a1+float32(inv*float32(x1i-x0i-3)))-am)))
			}
			add(buf, x1i, float32(d*am))
		}
		x = xNext
	}
}
