package gio

import (
	"encoding/hex"
	"fmt"
	"image/color"
	"strings"
)

// ParseColor parses a hex colour in the form #RRGGBB, which is fully opaque,
// or #RRGGBBAA. The leading # is optional and the digits may be in either
// case.
func ParseColor(s string) (color.NRGBA, error) {
	digits := strings.TrimPrefix(s, "#")
	if len(digits) != 6 && len(digits) != 8 {
		return color.NRGBA{}, fmt.Errorf("colour %q must be #RRGGBB or #RRGGBBAA", s)
	}
	b, err := hex.DecodeString(digits)
	if err != nil {
		return color.NRGBA{}, fmt.Errorf("colour %q is not valid hex: %w", s, err)
	}
	c := color.NRGBA{R: b[0], G: b[1], B: b[2], A: 0xff}
	if len(b) == 4 {
		c.A = b[3]
	}
	return c, nil
}

// RGB returns the fully opaque colour for a 0xRRGGBB literal.
func RGB(v uint32) color.NRGBA {
	return color.NRGBA{R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v), A: 0xff}
}

// WithAlpha returns c with its alpha replaced by alpha.
func WithAlpha(c color.NRGBA, alpha uint8) color.NRGBA {
	c.A = alpha
	return c
}
