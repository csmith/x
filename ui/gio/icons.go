package gio

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"io"
	"io/fs"
	"math"
	"path"
	"reflect"
	"regexp"
	"sync"

	"github.com/srwiley/oksvg"
	"github.com/srwiley/rasterx"
)

// Icons is a set of SVG icons, one "<name>.svg" file each in a directory of a
// filesystem, usually an embedded one. Images are rasterised on first use and
// cached by name, size and tint. Icons is safe for use by several goroutines.
type Icons struct {
	fsys fs.FS
	dir  string

	// Fallback is the colour of the square drawn in place of an untinted icon
	// that's missing or can't be read. Tinted icons use their tint instead.
	// It must be set before the set is first used.
	Fallback color.NRGBA

	mu    sync.Mutex
	cache map[iconKey]image.Image
}

type iconKey struct {
	name   string
	size   int
	tinted bool
	tint   color.NRGBA
}

// NewIcons returns the set of icons in dir of fsys. Its Fallback is a muted
// slate grey.
func NewIcons(fsys fs.FS, dir string) *Icons {
	return &Icons{
		fsys:     fsys,
		dir:      dir,
		Fallback: color.NRGBA{R: 80, G: 80, B: 100, A: 255},
		cache:    map[iconKey]image.Image{},
	}
}

// Icon is one icon of a set. The zero Icon is no icon at all, and mustn't be
// drawn.
type Icon struct {
	set  *Icons
	name string
}

// Icon returns the icon called name. It's not read until it's drawn.
func (s *Icons) Icon(name string) Icon {
	return Icon{set: s, name: name}
}

// Image returns the icon as a size by size pixel image in its own colours,
// with currentColor drawn as black. An icon missing from its set, or that can't be read, is a solid square of
// the set's Fallback colour, so the bug is visible.
func (i Icon) Image(size int) image.Image {
	return i.set.image(iconKey{name: i.name, size: size})
}

// Tinted is like Image, but replaces "currentColor" in the SVG with col, so
// icons drawn with stroke or fill="currentColor" take on col. The alpha of
// col is ignored when drawing the icon. A missing or unreadable icon is a
// solid square of col.
func (i Icon) Tinted(size int, col color.NRGBA) image.Image {
	return i.set.image(iconKey{name: i.name, size: size, tinted: true, tint: col})
}

func (s *Icons) image(key iconKey) image.Image {
	key.size = max(key.size, 0)
	s.mu.Lock()
	defer s.mu.Unlock()
	if img, ok := s.cache[key]; ok {
		return img
	}

	img, err := s.rasterise(key)
	if err != nil {
		fallback := s.Fallback
		if key.tinted {
			fallback = key.tint
		}
		img = solidSquare(key.size, fallback)
	}
	s.cache[key] = img
	return img
}

// currentColor matches the currentColor keyword, which CSS treats as case
// insensitive and oksvg doesn't understand.
var currentColor = regexp.MustCompile(`(?i)currentcolor`)

func (s *Icons) rasterise(key iconKey) (image.Image, error) {
	data, err := fs.ReadFile(s.fsys, path.Join(s.dir, key.name+".svg"))
	if err != nil {
		return nil, err
	}
	if key.tinted {
		data = currentColor.ReplaceAllLiteral(
			data,
			fmt.Appendf(nil, "#%02x%02x%02x", key.tint.R, key.tint.G, key.tint.B),
		)
	}
	return rasterise(data, key.size)
}

func solidSquare(size int, col color.NRGBA) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: col}, image.Point{}, draw.Src)
	return img
}

// RasteriseSVG reads an SVG from r and draws it as a size by size pixel image.
// The SVG's viewBox, or its width and height if it has none, is scaled to fit
// and centred, keeping its aspect ratio. currentColor is drawn as black. A
// size below zero is taken as zero.
//
// Drawing is done with oksvg and rasterx, which cover most of what icons use:
// paths, basic shapes, groups, transforms, solid colours, linear and radial
// gradients, opacity, dashes, caps and joins, and simple CSS classes. Some of
// their faults are worked around: stroke widths and dashes are scaled with the
// drawing, a rect with only one of rx or ry uses it for both, scale() with
// one argument scales both axes, and fill-rule is honoured. These still come
// out wrong:
//   - clip-path and mask are ignored, so clipped content is drawn in full, and
//     a clipPath outside defs is drawn as ordinary content
//   - display="none" and visibility are ignored, so hidden content is drawn
//   - filters, such as blurs and drop shadows, are ignored
//   - text, images, patterns and markers aren't drawn
//   - a symbol's content is drawn where it's defined, and use only works for
//     elements in defs
//   - percentages and units such as em aren't understood, so shapes sized
//     with them are lost, and mm, cm and pt are taken as px
//   - preserveAspectRatio is ignored, as if it were the default
//   - opacity on a group applies to each element separately, so overlaps
//     within the group show through
//   - under a transform that scales x and y differently, or skews, strokes
//     have one width all round, from the transform's average scale
//   - gradients with gradientUnits="userSpaceOnUse" aren't scaled with the
//     drawing, so they're only right at the viewBox's own size
//   - a stroke with no stroke-width is 2 wide, not 1, and stroke-linejoin
//     defaults to bevel, not miter
func RasteriseSVG(r io.Reader, size int) (image.Image, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return rasterise(data, size)
}

func rasterise(data []byte, size int) (image.Image, error) {
	size = max(size, 0)
	data = currentColor.ReplaceAllLiteral(data, []byte("#000000"))
	data = singleScales.ReplaceAll(roundRects(data), []byte("scale($1 $1)"))
	icon, err := oksvg.ReadIconStream(bytes.NewReader(markFillRules(data)))
	if err != nil {
		return nil, err
	}
	applyFillRules(icon)
	vb := icon.ViewBox
	if vb.W <= 0 || vb.H <= 0 {
		return nil, errors.New("svg has no size")
	}

	scale := min(float64(size)/vb.W, float64(size)/vb.H)
	t := rasterx.Identity.
		Translate((float64(size)-vb.W*scale)/2, (float64(size)-vb.H*scale)/2).
		Scale(scale, scale).
		Translate(-vb.X, -vb.Y)
	for i := range icon.SVGPaths {
		scaleStroke(&icon.SVGPaths[i], t)
	}
	icon.Transform = t

	img := image.NewRGBA(image.Rect(0, 0, size, size))
	icon.Draw(rasterx.NewDasher(size, size, newFillScanner(size, size, img)), 1)
	return img, nil
}

// scaleStroke scales p's stroke from its user space to pixels. oksvg strokes
// a path after transforming it, with the stroke width unscaled.
func scaleStroke(p *oksvg.SvgPath, t rasterx.Matrix2D) {
	m := t.Mult(pathTransform(p))
	s := math.Sqrt(math.Abs(m.A*m.D - m.B*m.C))
	p.LineWidth *= s
	p.DashOffset *= s
	if p.Dash != nil {
		// Paths can share a Dash slice, so scale a copy.
		dash := make([]float64, len(p.Dash))
		for i, d := range p.Dash {
			dash[i] = d * s
		}
		p.Dash = dash
	}
}

// pathTransform returns the transform from p's own user space to the SVG's,
// which oksvg keeps unexported. If oksvg no longer keeps it where expected,
// the identity is returned, and strokes are only scaled to fit the viewBox.
func pathTransform(p *oksvg.SvgPath) rasterx.Matrix2D {
	v := reflect.ValueOf(p.PathStyle).FieldByName("mAdder")
	if !v.IsValid() {
		return rasterx.Identity
	}
	v = v.FieldByName("M")
	if !v.IsValid() || v.Type() != reflect.TypeFor[rasterx.Matrix2D]() {
		return rasterx.Identity
	}
	return rasterx.Matrix2D{
		A: v.Field(0).Float(),
		B: v.Field(1).Float(),
		C: v.Field(2).Float(),
		D: v.Field(3).Float(),
		E: v.Field(4).Float(),
		F: v.Field(5).Float(),
	}
}

// singleScales matches scale() transforms with one argument, which oksvg reads
// as scaling y by zero.
var singleScales = regexp.MustCompile(`scale\(\s*([-+.eE0-9]+)\s*\)`)

// roundRects gives each rect with only one of rx and ry the other too, as SVG
// specifies; oksvg leaves the other at zero, which squares the corners. The
// SVG is returned unchanged if it can't be parsed, including when it's not
// UTF-8, as offsets into it would be wrong.
func roundRects(data []byte) []byte {
	d := xml.NewDecoder(bytes.NewReader(data))
	var out []byte
	last := 0
	for {
		start := int(d.InputOffset())
		tok, err := d.RawToken()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return data
			}
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "rect" {
			continue
		}
		var rx, ry *string
		for _, a := range se.Attr {
			switch a.Name.Local {
			case "rx":
				rx = &a.Value
			case "ry":
				ry = &a.Value
			}
		}
		var missing string
		var radius *string
		switch {
		case rx != nil && ry == nil:
			missing, radius = "ry", rx
		case ry != nil && rx == nil:
			missing, radius = "rx", ry
		default:
			continue
		}

		nameEnd := start + len("<") + len(se.Name.Local)
		if se.Name.Space != "" {
			nameEnd += len(se.Name.Space) + len(":")
		}
		var attr bytes.Buffer
		attr.WriteString(" " + missing + `="`)
		_ = xml.EscapeText(&attr, []byte(*radius))
		attr.WriteString(`"`)
		out = append(out, data[last:nameEnd]...)
		out = append(out, attr.Bytes()...)
		last = nameEnd
	}
	if out == nil {
		return data
	}
	return append(out, data[last:]...)
}
