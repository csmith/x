package gio

import (
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRasteriseSVG_ScalesStrokeWidths(t *testing.T) {
	// Vertical lines a fifth of the viewBox wide, the second drawn under a
	// group scaled by 4.
	for _, file := range []string{"stroke.svg", "stroke-scaled.svg"} {
		for _, size := range []int{20, 50, 100, 400} {
			img := rasteriseFile(t, file, size)
			assert.InDelta(t, float64(size)/5, inkRun(img, size/2), 1, "%s at %d", file, size)
		}
	}
}

func TestRasteriseSVG_ScalesDashes(t *testing.T) {
	// Two lines dashed 10 on, 10 off, sharing their dash pattern from a group.
	img := rasteriseFile(t, "dashes.svg", 200)
	assert.InDelta(t, 20, inkRun(img, 50), 1)
	assert.InDelta(t, 20, inkRun(img, 150), 1)
}

func TestRasteriseSVG_RoundsRectsWithOneRadius(t *testing.T) {
	for _, file := range []string{"rect-rx.svg", "rect-ry.svg", "rect-rxry.svg"} {
		img := rasteriseFile(t, file, 100)
		assert.Zero(t, alpha(img, 2, 2), file)
		assert.Zero(t, alpha(img, 97, 97), file)
		assert.NotZero(t, alpha(img, 50, 2), file)
		assert.NotZero(t, alpha(img, 50, 50), file)
	}
}

func TestRasteriseSVG_FitsViewBox(t *testing.T) {
	tests := []struct {
		file    string
		inked   []image.Point
		uninked []image.Point
	}{
		{
			"offset-viewbox.svg",
			[]image.Point{
				{1, 1},
				{48, 48},
			},
			[]image.Point{
				{52, 52},
				{98, 98},
			},
		},
		{
			"wide-viewbox.svg",
			[]image.Point{
				{1, 26},
				{98, 73},
			},
			[]image.Point{
				{50, 23},
				{50, 76},
			},
		},
		{
			"width-height.svg",
			[]image.Point{
				{1, 1},
				{48, 48},
			},
			[]image.Point{
				{52, 52},
				{98, 98},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			img := rasteriseFile(t, tt.file, 100)
			for _, p := range tt.inked {
				assert.NotZero(t, alpha(img, p.X, p.Y), p)
			}
			for _, p := range tt.uninked {
				assert.Zero(t, alpha(img, p.X, p.Y), p)
			}
		})
	}
}

func TestRasteriseSVG_Errors(t *testing.T) {
	for _, svg := range []string{
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><path d="M0 0`,
		`<svg xmlns="http://www.w3.org/2000/svg"><rect width="5" height="5"/></svg>`,
	} {
		_, err := RasteriseSVG(strings.NewReader(svg), 16)
		assert.Error(t, err, svg)
	}
}

var testIconFiles = os.DirFS("testdata")

func TestIcon_Tinted(t *testing.T) {
	icons := NewIcons(testIconFiles, "icons")
	col := color.NRGBA{R: 0x20, G: 0x80, B: 0xc0, A: 0xff}

	for _, name := range []string{"tintable", "lowercase"} {
		img := icons.Icon(name).Tinted(24, col)

		assert.Equal(t, image.Rect(0, 0, 24, 24), img.Bounds(), name)
		assert.Equal(t, color.RGBA{R: 0x20, G: 0x80, B: 0xc0, A: 0xff}, img.At(12, 12), name)
		assert.Zero(t, alpha(img, 2, 2), name)
	}
}

func TestIcon_UntintedCurrentColorIsBlack(t *testing.T) {
	icons := NewIcons(testIconFiles, "icons")
	for _, name := range []string{"tintable", "lowercase"} {
		img := icons.Icon(name).Image(24)

		assert.Equal(t, color.RGBA{A: 0xff}, img.At(12, 12), name)
		assert.Zero(t, alpha(img, 2, 2), name)
	}
}

func TestIcon_NegativeSizeIsEmpty(t *testing.T) {
	icons := NewIcons(testIconFiles, "icons")
	assert.True(t, icons.Icon("tintable").Image(-4).Bounds().Empty())
	assert.True(t, icons.Icon("missing").Tinted(-4, color.NRGBA{A: 0xff}).Bounds().Empty())
	img, err := RasteriseSVG(strings.NewReader(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"/>`), -4)
	require.NoError(t, err)
	assert.True(t, img.Bounds().Empty())
}

func TestIcon_ImageKeepsOwnColours(t *testing.T) {
	img := NewIcons(testIconFiles, "icons").Icon("coloured").Image(24)

	assert.Equal(t, color.RGBA{R: 0xff, A: 0xff}, img.At(12, 12))
	assert.Zero(t, alpha(img, 2, 2))
}

func TestIcon_MissingOrBrokenIsASolidSquare(t *testing.T) {
	icons := NewIcons(testIconFiles, "icons")
	icons.Fallback = color.NRGBA{R: 1, G: 2, B: 3, A: 255}
	tint := color.NRGBA{R: 4, G: 5, B: 6, A: 255}

	for _, name := range []string{"missing", "broken"} {
		assert.Equal(t, solidSquare(16, icons.Fallback), icons.Icon(name).Image(16), name)
		assert.Equal(t, solidSquare(16, tint), icons.Icon(name).Tinted(16, tint), name)
	}
}

func TestIcon_Cache(t *testing.T) {
	icons := NewIcons(testIconFiles, "icons")
	tint := color.NRGBA{R: 1, G: 2, B: 3, A: 255}
	icon := icons.Icon("tintable")

	var wg sync.WaitGroup
	drawn := make([]image.Image, 8)
	for i := range drawn {
		wg.Go(func() { drawn[i] = icon.Tinted(16, tint) })
	}
	wg.Wait()

	for _, img := range drawn[1:] {
		assert.Same(t, drawn[0].(*image.RGBA), img.(*image.RGBA))
	}
	assert.NotSame(t, drawn[0].(*image.RGBA), icon.Image(16).(*image.RGBA))
	assert.NotSame(t, drawn[0].(*image.RGBA), icon.Tinted(17, tint).(*image.RGBA))
	assert.NotSame(t, drawn[0].(*image.RGBA), icon.Tinted(16, color.NRGBA{A: 255}).(*image.RGBA))
}

func rasteriseFile(t *testing.T, file string, size int) image.Image {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", file))
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	img, err := RasteriseSVG(f, size)
	require.NoError(t, err)
	require.Equal(t, image.Rect(0, 0, size, size), img.Bounds())
	return img
}

// inkRun measures the first run of ink along row y, counting partly covered
// pixels by their coverage.
func inkRun(img image.Image, y int) float64 {
	var run float64
	started := false
	for x := range img.Bounds().Dx() {
		a := float64(alpha(img, x, y)) / 0xffff
		if a == 0 && started {
			break
		}
		started = started || a > 0
		run += a
	}
	return run
}

func alpha(img image.Image, x, y int) uint16 {
	return color.NRGBA64Model.Convert(img.At(x, y)).(color.NRGBA64).A
}

func TestRasteriseSVG_FillRule(t *testing.T) {
	// A square with a smaller square inside it, both drawn the same way round,
	// so only the even-odd rule cuts the inner one out.
	const square = `M2 2h20v20h-20z M8 8h8v8h-8z`
	tests := []struct {
		name  string
		svg   string
		holed bool
	}{
		{
			"default",
			`<path d="` + square + `"/>`,
			false,
		},
		{
			"attribute",
			`<path fill-rule="evenodd" d="` + square + `"/>`,
			true,
		},
		{
			"style",
			`<path style="fill: red; fill-rule: evenodd" d="` + square + `"/>`,
			true,
		},
		{
			"group",
			`<g fill-rule="evenodd"><path d="` + square + `"/></g>`,
			true,
		},
		{
			"nonzero",
			`<path fill-rule="nonzero" d="` + square + `"/>`,
			false,
		},
		{
			"nonzero in evenodd group",
			`<g fill-rule="evenodd"><path fill-rule="nonzero" d="` + square + `"/></g>`,
			false,
		},
		{
			"after evenodd sibling",
			`<path fill-rule="evenodd" d="M0 0h1v1h-1z"/><path d="` + square + `"/>`,
			false,
		},
	}
	for _, tt := range tests {
		img, err := RasteriseSVG(
			strings.NewReader(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">`+tt.svg+`</svg>`),
			24,
		)
		require.NoError(t, err, tt.name)
		assert.Equal(t, uint16(0xffff), alpha(img, 4, 4), tt.name)
		if tt.holed {
			assert.Zero(t, alpha(img, 12, 12), tt.name)
		} else {
			assert.Equal(t, uint16(0xffff), alpha(img, 12, 12), tt.name)
		}
	}

	img, err := RasteriseSVG(
		strings.NewReader(
			`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill-rule="evenodd"><path d="`+square+
				`"/></svg>`,
		),
		48,
	)
	require.NoError(t, err)
	assert.Equal(t, uint16(0xffff), alpha(img, 8, 8))
	assert.Zero(t, alpha(img, 24, 24))
	assert.Zero(t, alpha(img, 0, 0))
}
