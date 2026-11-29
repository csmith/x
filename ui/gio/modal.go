package gio

import (
	"image"
	"image/color"
	"math"

	"gioui.org/io/event"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
)

// Modal lays a panel over the window above a scrim, a dimmed area that takes
// every press and wheel scroll beside the panel, so nothing beneath the modal
// receives them. Presses on the scrim are reported, so the caller can dismiss
// the panel or ignore them. The panel draws its own frame: Modal only places
// it. The zero value draws a transparent scrim and centres the panel.
type Modal struct {
	// Scrim is the colour painted over the window beneath the panel.
	Scrim color.NRGBA
	// Place returns where the panel's top-left corner goes, given its size.
	// gtx.Constraints.Max is the window's size. If nil, the panel is centred.
	Place func(gtx layout.Context, panel image.Point) image.Point

	// panel is the tag for presses on the panel. It's never read: it's there
	// so presses on the panel stop at it rather than reaching the scrim. It
	// isn't zero-sized, as pointers to zero-sized fields can be equal.
	panel byte
}

// PressedOutside reports whether a press landed on the scrim, outside the
// panel, since the last call. Layout drops any press that's pending, so call
// PressedOutside before it each frame.
func (m *Modal) PressedOutside(gtx layout.Context) bool {
	unbounded := pointer.ScrollRange{Min: math.MinInt32, Max: math.MaxInt32}
	pressed := false
	for {
		ev, ok := gtx.Event(
			pointer.Filter{
				Target: m,
				Kinds:  pointer.Press | pointer.Scroll,
				// The scrim's handler alone keeps scrolls from what's
				// beneath it, whatever its filter: Gio's hit testing stops
				// there. But a scroll the scrim doesn't take all of goes on
				// to the handlers the modal is laid out within, so it takes
				// every scroll in full.
				ScrollX: unbounded,
				ScrollY: unbounded,
			},
		)
		if !ok {
			return pressed
		}
		if e, ok := ev.(pointer.Event); ok && e.Kind == pointer.Press {
			pressed = true
		}
	}
}

// Layout paints the scrim over gtx.Constraints.Max, the window, and lays out
// panel over it. The panel gets the window as its maximum size and no minimum,
// and only the size it reports is treated as the panel: presses beyond it are
// outside. Layout must be called every frame the modal is shown, since Gio
// routes each press against the filters declared in the frame before it.
//
// Lay the modal out over the rest of the window, as in a layout.Stack, not
// within another widget's clip area: Gio gives a press to every handler whose
// area encloses the one it hits, so those widgets would still receive presses.
func (m *Modal) Layout(gtx layout.Context, panel layout.Widget) layout.Dimensions {
	m.PressedOutside(gtx)

	// The window is Max, not Min: as a Stacked child of a layout.Stack, the
	// modal gets Min zeroed, which is also why layout.Center would put the
	// panel in the top-left corner, as it centres within Min.
	size := gtx.Constraints.Max
	paint.FillShape(gtx.Ops, m.Scrim, clip.Rect{Max: size}.Op())
	// A clip area alone doesn't stop Gio's hit testing: it's the handler
	// registered in it that keeps events from what's beneath. The scrim's
	// area is popped before the panel is laid out, so the panel is its
	// sibling, not its child. Parents receive their children's events, so
	// otherwise presses on the panel would reach the scrim as well.
	area := clip.Rect{Max: size}.Push(gtx.Ops)
	event.Op(gtx.Ops, m)
	area.Pop()

	pgtx := gtx
	pgtx.Constraints = layout.Constraints{Max: size}
	macro := op.Record(gtx.Ops)
	dims := panel(pgtx)
	call := macro.Stop()

	var at image.Point
	if m.Place != nil {
		at = m.Place(pgtx, dims.Size)
	} else {
		at = size.Sub(dims.Size).Div(2)
	}
	defer op.Offset(at).Push(gtx.Ops).Pop()
	defer clip.Rect{Max: dims.Size}.Push(gtx.Ops).Pop()
	event.Op(gtx.Ops, &m.panel)
	call.Add(gtx.Ops)
	return layout.Dimensions{Size: size}
}
