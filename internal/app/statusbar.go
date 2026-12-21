// statusbar.go renders the bottom bar: live status / notices / active-tool
// guidance on the left, the fit-mode + zoom (+ rotation) readout in the
// center for open documents, and the three-mode theme slider on the right
// (available in every state, including empty and launcher tabs).
package app

import (
	"fmt"
	"time"

	"github.com/egoist/mygo/ui"
)

// statusNoticeRow renders s.StatusNotice with a subtle dismiss button so
// transient errors and save notices do not linger indefinitely.
func statusNoticeRow(c *ui.Context, th *ui.Theme, s *AppState) {
	ui.Text(c, s.StatusNotice).TextColor(th.TextMuted).FontSize(12).SingleLine()
	dismiss := ui.ButtonBase(c).Label("Dismiss notice").Tooltip("Dismiss notice").
		Size(th.Space(4), th.Space(4)).Radius(th.Space(2)).
		AlignItems(ui.Center).Justify(ui.Center).Cursor(ui.CursorPointer)
	if dismiss.Hovered() {
		dismiss.Background(th.SurfaceHover)
	}
	dismiss.Children(func() {
		ui.Icon(c, chromeIcons.close).FontSize(10).TextColor(th.TextMuted)
	})
	dismiss.OnClick(func() { s.StatusNotice = "" })
}

// statusBar renders the bottom bar. Empty and launcher tabs show the app
// name, any notice, and the theme switch; document tabs show truthful live
// state (armed tool hint, notice, unsaved changes, or read-only), the
// fit/zoom/rotation readout, and the theme switch.
func statusBar(c *ui.Context, s *AppState) {
	th := c.Theme()
	t := s.Active()
	hasDoc := t != nil && !(t.IsEmpty() && t.NumPages == 0)

	ui.Row(c).Height(36).PaddingY(th.Space(1)).
		PaddingX(th.Space(2)).Gap(th.Space(2)).AlignItems(ui.Center).Children(func() {
		if !hasDoc {
			ui.Text(c, "GoPDF").TextColor(th.TextMuted).FontSize(12)
			if s.StatusNotice != "" {
				statusNoticeRow(c, th, s)
			}
			ui.Spacer(c)
			themeSwitch(c)
			return
		}

		if debugOn { // debugviewer.go: the frame counter, for capture correlation
			ui.Textf(c, "f%d", debugFrame.Load()).FontSize(11).TextColor(th.TextMuted)
		}

		switch {
		case t.CanAnnotate() && t.Annot.Tool != AnnotToolNone:
			ui.Text(c, t.Annot.Tool.Hint()).TextColor(accentTintText(th)).
				FontSize(12).SingleLine()
		case s.StatusNotice != "":
			statusNoticeRow(c, th, s)
		case t.Dirty:
			ui.Text(c, "Unsaved changes").TextColor(accentTintText(th)).
				FontSize(12).SingleLine()
		case t.Doc != nil && !t.CanEditDocument():
			ui.Text(c, "Read-only").TextColor(th.TextMuted).
				FontSize(12).SingleLine()
		}

		ui.Spacer(c)
		readout := fmt.Sprintf("%s · %s", fitModeLabel(t.ZoomMode), t.ZoomPercent())
		if t.Rotate != 0 {
			readout += fmt.Sprintf(" · %d°", t.Rotate)
		}
		ui.Text(c, readout).FontSize(12).TextColor(th.TextMuted)

		ui.Spacer(c)
		themeSwitch(c)
	})
}

// themeSwitchSeg is one segment of the theme switch.
type themeSwitchSeg struct {
	label string
	mode  string
	icon  *ui.SVG
}

// themeSegments lists the modes in slider order: follow system, light,
// dark.
var themeSegments = []themeSwitchSeg{
	{"Theme: follow system", "auto", chromeIcons.monitor},
	{"Theme: light", "light", chromeIcons.sun},
	{"Theme: dark", "dark", chromeIcons.moon},
}

// themeSwitch is the three-mode theme slider: a pill of three icon
// segments; a click picks that mode (SetThemeMode — the cycle is gone,
// every mode is one visible click away), and the knob glides to it. The
// knob paints in Draw — before the icon children, so it slides UNDER
// them — at the Animate value's segment offset.
func themeSwitch(c *ui.Context) {
	th := c.Theme()
	const seg = 32.0 // one segment's width in DIPs (the knob's too)

	cur := 0
	mode := NormalizeThemeMode(ThemeMode)
	for i, m := range themeSegments {
		if m.mode == mode {
			cur = i
		}
	}

	e := ui.Box(c).Width(seg * float32(len(themeSegments))).Height(24).
		Radius(12).Background(th.SurfaceHover).Clip()
	at := e.Animate("knob", float32(cur), 160*time.Millisecond)
	e.Draw(func(p *ui.Painter, r ui.Rect) {
		// The knob: a full segment slice of the pill, surface-colored
		// with a soft shadow — mygo's own switch knob idiom (widgets.go).
		kr := ui.Rect{X: r.X + at*seg, Y: r.Y, W: seg, H: r.H}
		p.Shadow(kr, 12, 0, 1, 3, 0, ui.RGBA(0, 0, 0, 0.25))
		p.Fill(kr, th.Surface, 12)
	})
	e.Children(func() {
		ui.Row(c).Fill().Children(func() {
			for _, m := range themeSegments {
				b := ui.ButtonBase(c).Label(m.label).Tooltip(m.label).
					Grow(1).Cursor(ui.CursorPointer)
				chosen := m.mode == mode
				b.Children(func() {
					icon := ui.Icon(c, m.icon).FontSize(14)
					if !chosen {
						icon.TextColor(th.TextMuted)
					}
				})
				// The click captures mode for the closure.
				mode := m.mode
				b.OnClick(func() { SetThemeMode(mode) })
			}
		})
	})
}

// themeModeIcon returns the current MODE's icon (not the resolved
// theme's): monitor for auto — follow system —, sun for light, moon for
// dark. theme_ui_test.go asserts the mapping, since the Tester can
// neither read icons nor tooltips.
func themeModeIcon() *ui.SVG {
	switch NormalizeThemeMode(ThemeMode) {
	case "dark":
		return chromeIcons.moon
	case "light":
		return chromeIcons.sun
	default:
		return chromeIcons.monitor
	}
}

// fitModeLabel names the zoom mode for the status bar.
func fitModeLabel(m ZoomMode) string {
	switch m {
	case ZoomFitPage:
		return "Fit Page"
	case ZoomCustom:
		return "Custom"
	default:
		return "Fit Width"
	}
}
