package gio

import (
	"image"
	"math"
	"testing"

	"gioui.org/f32"
	"gioui.org/io/event"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"github.com/stretchr/testify/assert"
)

// modalFixture lays out a modal over a window-sized target that takes presses
// and scrolls, as a list beneath a dialog would, with a target inside the
// panel standing in for one of its buttons.
type modalFixture struct {
	router input.Router
	modal  Modal
	under  byte
	button byte
	// got holds the events each target has received, by tag.
	got map[event.Tag][]pointer.Event
	// closed leaves the modal out, so only the target beneath is laid out.
	closed bool
	// enclosing lays the modal out within the target beneath, rather than
	// over it, so the target is the modal's ancestor.
	enclosing bool
	// stacked lays the modal out as a Stacked child of a layout.Stack, which
	// zeroes its minimum constraint.
	stacked bool
}

var (
	modalWindow = image.Pt(400, 300)
	modalPanel  = image.Pt(100, 50)
)

var (
	modalOnScrim  = image.Pt(10, 10)
	modalOnButton = image.Pt(200, 140)
	modalOnPanel  = image.Pt(200, 170)
)

// start lays out a first frame, which declares the targets' filters for the
// events queued after it.
func (f *modalFixture) start() {
	f.frame()
	f.events(&f.under)
	f.events(&f.button)
}

// frame lays out a frame and reports whether the modal saw a press outside
// its panel since the last one.
func (f *modalFixture) frame() bool {
	ops := new(op.Ops)
	gtx := layout.Context{
		Ops:         ops,
		Source:      f.router.Source(),
		Constraints: layout.Exact(modalWindow),
	}
	outside := f.modal.PressedOutside(gtx)
	// Like any widget, the targets declare their filters every frame, or Gio
	// drops them.
	for _, tag := range []event.Tag{&f.under, &f.button} {
		f.poll(tag)
	}

	area := clip.Rect{Max: modalWindow}.Push(ops)
	event.Op(ops, &f.under)
	if !f.enclosing {
		area.Pop()
	}

	panel := func(gtx layout.Context) layout.Dimensions {
		// The button covers the panel's top half, leaving the rest of the
		// panel as dead space without a target of its own.
		defer clip.Rect{Max: image.Pt(modalPanel.X, modalPanel.Y/2)}.Push(gtx.Ops).Pop()
		event.Op(gtx.Ops, &f.button)
		return layout.Dimensions{Size: modalPanel}
	}
	switch {
	case f.closed:
	case f.stacked:
		layout.Stack{}.
			Layout(gtx,
				layout.Stacked(
					func(gtx layout.Context) layout.Dimensions {
						return f.modal.Layout(gtx, panel)
					},
				),
			)
	default:
		f.modal.Layout(gtx, panel)
	}
	if f.enclosing {
		area.Pop()
	}
	f.router.Frame(ops)
	return outside
}

// poll adds the events tag has received to f.got, leaving out the cancel Gio
// sends a target the first time it's polled.
func (f *modalFixture) poll(tag event.Tag) {
	if f.got == nil {
		f.got = map[event.Tag][]pointer.Event{}
	}
	unbounded := pointer.ScrollRange{Min: math.MinInt32, Max: math.MaxInt32}
	filter := pointer.Filter{Target: tag, Kinds: pointer.Press | pointer.Scroll, ScrollX: unbounded, ScrollY: unbounded}
	for {
		ev, ok := f.router.Event(filter)
		if !ok {
			return
		}
		if e, ok := ev.(pointer.Event); ok && e.Kind != pointer.Cancel {
			f.got[tag] = append(f.got[tag], e)
		}
	}
}

// events returns the events tag has received since the last call, after
// polling for those not yet read.
func (f *modalFixture) events(tag event.Tag) []pointer.Event {
	f.poll(tag)
	evs := f.got[tag]
	delete(f.got, tag)
	return evs
}

func (f *modalFixture) press(pos image.Point) {
	p := f32.Pt(float32(pos.X), float32(pos.Y))
	f.router.Queue(
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: p},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: p},
	)
}

func (f *modalFixture) scroll(pos image.Point) {
	f.router.Queue(
		pointer.Event{
			Kind:     pointer.Scroll,
			Source:   pointer.Mouse,
			Position: f32.Pt(float32(pos.X), float32(pos.Y)),
			Scroll:   f32.Pt(0, 10),
		},
	)
}

// hitsButton reports whether a press at pos reaches the panel's button, and
// whether the modal reports it as outside.
func (f *modalFixture) hitsButton(pos image.Point) (button, outside bool) {
	f.press(pos)
	outside = f.frame()
	return len(f.events(&f.button)) > 0, outside
}

func TestModal_pressOutsideIsReported(t *testing.T) {
	f := &modalFixture{}
	f.start()
	f.press(modalOnScrim)
	assert.True(t, f.frame())
	assert.False(t, f.frame(), "a press is reported once")
}

func TestModal_pressOnPanelIsNotReported(t *testing.T) {
	for name, pos := range map[string]image.Point{"button": modalOnButton, "dead space": modalOnPanel} {
		t.Run(
			name,
			func(t *testing.T) {
				f := &modalFixture{}
				f.start()
				f.press(pos)
				assert.False(t, f.frame())
			},
		)
	}
}

func TestModal_pressOnButtonReachesIt(t *testing.T) {
	f := &modalFixture{}
	f.start()
	button, _ := f.hitsButton(modalOnButton)
	assert.True(t, button)
}

func TestModal_nothingReachesBeneath(t *testing.T) {
	for name, pos := range map[string]image.Point{
		"scrim":      modalOnScrim,
		"button":     modalOnButton,
		"dead space": modalOnPanel,
	} {
		t.Run(
			name,
			func(t *testing.T) {
				closed := &modalFixture{closed: true}
				closed.start()
				closed.press(pos)
				closed.scroll(pos)
				closed.frame()
				assert.Len(t, closed.events(&closed.under), 2, "without the modal, the target beneath gets both")

				f := &modalFixture{}
				f.start()
				f.press(pos)
				f.scroll(pos)
				f.frame()
				assert.Empty(t, f.events(&f.under))
			},
		)
	}
}

func TestModal_scrollDoesNotReachEnclosingTarget(t *testing.T) {
	f := &modalFixture{enclosing: true}
	f.start()
	f.scroll(modalOnScrim)
	f.frame()
	assert.Empty(t, f.events(&f.under))
}

func TestModal_pressBeforeLayoutIsDropped(t *testing.T) {
	f := &modalFixture{}
	f.start()
	f.press(modalOnScrim)
	gtx := layout.Context{Ops: new(op.Ops), Source: f.router.Source(), Constraints: layout.Exact(modalWindow)}
	f.modal.Layout(gtx, layout.Spacer{}.Layout)
	assert.False(t, f.modal.PressedOutside(gtx))
}

func TestModal_centresPanel(t *testing.T) {
	for name, stacked := range map[string]bool{"exact": false, "stacked": true} {
		t.Run(
			name,
			func(t *testing.T) {
				f := &modalFixture{stacked: stacked}
				f.start()
				// The panel's top-left corner is at (150, 125).
				button, outside := f.hitsButton(image.Pt(150, 125))
				assert.True(t, button)
				assert.False(t, outside)
				button, outside = f.hitsButton(image.Pt(149, 125))
				assert.False(t, button)
				assert.True(t, outside)
				button, outside = f.hitsButton(image.Pt(150, 124))
				assert.False(t, button)
				assert.True(t, outside)
			},
		)
	}
}

func TestModal_placesPanel(t *testing.T) {
	f := &modalFixture{}
	f.modal.Place = func(gtx layout.Context, panel image.Point) image.Point {
		return image.Pt((gtx.Constraints.Max.X-panel.X)/2, 20)
	}
	f.start()
	button, outside := f.hitsButton(image.Pt(150, 20))
	assert.True(t, button)
	assert.False(t, outside)
	button, outside = f.hitsButton(image.Pt(150, 19))
	assert.False(t, button)
	assert.True(t, outside)
	// Where the centred panel would have been is outside.
	_, outside = f.hitsButton(modalOnPanel)
	assert.True(t, outside)
}
