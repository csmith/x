package gio

import (
	"image/color"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseColor(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  color.NRGBA
	}{
		{
			"RGB",
			"#1e1e2e",
			color.NRGBA{R: 0x1e, G: 0x1e, B: 0x2e, A: 0xff},
		},
		{
			"RGBA",
			"#1e1e2ef0",
			color.NRGBA{R: 0x1e, G: 0x1e, B: 0x2e, A: 0xf0},
		},
		{
			"uppercase",
			"#CDD6F4",
			color.NRGBA{R: 0xcd, G: 0xd6, B: 0xf4, A: 0xff},
		},
		{
			"no hash",
			"6496e6c8",
			color.NRGBA{R: 0x64, G: 0x96, B: 0xe6, A: 0xc8},
		},
		{
			"transparent",
			"#00000000",
			color.NRGBA{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseColor(tt.input)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestParseColor_Invalid(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{"empty", ""},
		{"hash only", "#"},
		{"short form", "#fff"},
		{"too long", "#1e1e2ef0aa"},
		{"seven digits", "#1e1e2ef"},
		{"non-hex", "#1e1e2g"},
		{"sign", "+1e1e2e"},
		{"0x prefix", "0x1e1e2e"},
		{"whitespace", " #1e1e2e"},
		{"double hash", "##1e1e2e"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseColor(tt.input)
			assert.Error(t, err)
		})
	}
}

func TestRGB(t *testing.T) {
	assert.Equal(t, color.NRGBA{R: 0x89, G: 0xb4, B: 0xfa, A: 0xff}, RGB(0x89b4fa))
	assert.Equal(t, color.NRGBA{A: 0xff}, RGB(0))
	assert.Equal(t, color.NRGBA{R: 0x12, G: 0x34, B: 0x56, A: 0xff}, RGB(0xff123456))
}

func TestWithAlpha(t *testing.T) {
	c := color.NRGBA{R: 1, G: 2, B: 3, A: 0xff}
	assert.Equal(t, color.NRGBA{R: 1, G: 2, B: 3, A: 0x22}, WithAlpha(c, 0x22))
}
