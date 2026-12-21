// toolbar.go renders the document toolbar in calm, logical groups plus a
// contextual annotation bar when annotating:
//
//	Main bar:
//	  [sidebar] | [back ← | forward → | prev ‹ | n / N | next ›] |
//	  [zoom - | 100% ▾ | zoom + | fit width | fit page] <spacer>
//	  [annotate | save] | [search | print | more]
//
//	Contextual annotation bar (when ShowAnnotBar is active and permitted):
//	  [highlight | underline | strikeout] | [note | square] |
//	  [undo | redo] <spacer> [active-tool hint] [Done]
//
// Keeping the 7 annotation/undo controls in a dedicated second row keeps
// the main reading bar compact (~670 DIPs) so every primary control stays
// flat even at the 800-DIP minimum window width. The page indicator opens
// the anchored "Go to page" popover (gotoField, below).
package app

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/egoist/mygo/ui"
)

// zoomPresets are the fixed zoom stops offered by the toolbar's zoom menu.
var zoomPresets = []float64{0.50, 0.75, 1.00, 1.25, 1.50, 2.00, 3.00}

// toolbarToggleStyle highlights an active/toggled toolbar button using the
// app's accessible accent tint and foreground color.
func toolbarToggleStyle(b ui.Element, th *ui.Theme, active bool) {
	if active {
		b.Background(accentTint(th)).TextColor(accentTintText(th))
	}
}

// toolbar renders the document toolbar (and, when open, the contextual
// annotation bar underneath it) for the active document tab and returns
// the page indicator (the go-to popover anchors to it). Launcher tabs
// (no document) render nothing, matching the initial no-tabs state.
func toolbar(c *ui.Context, s *AppState) ui.Element {
	t := s.Active()
	if t == nil || t.IsEmpty() {
		return ui.Element{}
	}
	th := c.Theme()
	var indicator ui.Element // returned: the go-to popover anchors to it

	ui.Column(c).FillWidth().Children(func() {
		ui.Toolbar(c, func() {
			// Group 1: sidebar toggle (spatially aligned over the left sidebar).
			panel := ui.Button(c, "").Label("Toggle sidebar").
				Tooltip("Toggle sidebar (" + shortcutLabel(ui.Cmd, "B") + ")")
			toolbarToggleStyle(panel, th, s.ShowSidebar)
			panel.Children(func() { ui.Icon(c, chromeIcons.panel).FontSize(16) })
			panel.OnClick(func() { s.ToggleSidebar() })

			ui.Divider(c)

			// Group 2: document navigation (history arrows + page turns + go-to).
			back := ui.Button(c, "").Label("Back").
				Tooltip("Back (" + shortcutLabel(ui.Alt, "Left") + ")").
				Disabled(len(t.History) == 0)
			back.Children(func() { ui.Icon(c, chromeIcons.back).FontSize(16) })
			back.OnClick(func() { t.Back() })

			fwd := ui.Button(c, "").Label("Forward").
				Tooltip("Forward (" + shortcutLabel(ui.Alt, "Right") + ")").
				Disabled(len(t.Future) == 0)
			fwd.Children(func() { ui.Icon(c, chromeIcons.forward).FontSize(16) })
			fwd.OnClick(func() { t.Forward() })

			prev := ui.Button(c, "").Label("Previous page").
				Tooltip("Previous page (Page Up)").
				Disabled(t.CurPage <= 0)
			prev.Children(func() { ui.Icon(c, chromeIcons.chevLeft).FontSize(16) })
			prev.OnClick(prevPage(s))

			indicator = ui.Button(c, fmt.Sprintf("%d / %d", t.CurPage+1, t.NumPages)).
				Label("Go to page").
				Tooltip("Go to page (" + shortcutLabel(ui.Cmd, "G") + ")")
			toolbarToggleStyle(indicator, th, s.ShowGoTo)
			indicator.OnClick(func() { s.ToggleGoTo() })

			next := ui.Button(c, "").Label("Next page").
				Tooltip("Next page (Page Down)").
				Disabled(t.CurPage >= t.NumPages-1)
			next.Children(func() { ui.Icon(c, chromeIcons.chevRight).FontSize(16) })
			next.OnClick(nextPage(s))

			ui.Divider(c)

			// Group 3: view scale (zoom steppers, preset/fit menu, and direct
			// one-click Fit Width / Fit Page toggles).
			effZoom := t.Zoom
			if t.Doc != nil {
				effZoom = pageDipScale(t, t.CurPage, t.Zoom) / dipPerPt
			}

			zout := ui.Button(c, "").Label("Zoom out").
				Tooltip("Zoom out (" + shortcutLabel(ui.Cmd, "-") + ")").
				Disabled(effZoom <= MinZoom+0.005)
			zout.Children(func() { ui.Icon(c, chromeIcons.minus).FontSize(16) })
			zout.OnClick(t.ZoomOut)

			zoomBtn := ui.Button(c, "").Label("Zoom level").
				Tooltip("Zoom presets and fit modes")
			zoomBtn.Children(func() {
				ui.Text(c, t.ZoomPercent()).FontSize(12)
				ui.Icon(c, chromeIcons.chevDown).FontSize(12)
			})
			zoomBtn.Menu(func(m *ui.Menu) {
				if m.Item("Actual Size (100%)").Shortcut(ui.Cmd, ui.Key0).Chosen() {
					t.SetZoom(1)
				}
				m.Separator()
				for _, p := range zoomPresets {
					label := fmt.Sprintf("%.0f%%", p*100)
					chosen := t.ZoomMode == ZoomCustom && math.Abs(effZoom-p) < 0.015
					if m.Item(label).Radio(chosen).Chosen() {
						t.SetZoom(p)
					}
				}
				m.Separator()
				if m.Item("Fit Width").Radio(t.ZoomMode == ZoomFitWidth).Chosen() {
					t.SetZoomMode(ZoomFitWidth)
				}
				if m.Item("Fit Page").Radio(t.ZoomMode == ZoomFitPage).Chosen() {
					t.SetZoomMode(ZoomFitPage)
				}
			})

			zin := ui.Button(c, "").Label("Zoom in").
				Tooltip("Zoom in (" + shortcutLabel(ui.Cmd, "=") + ")").
				Disabled(effZoom >= MaxZoom-0.005)
			zin.Children(func() { ui.Icon(c, chromeIcons.plus).FontSize(16) })
			zin.OnClick(t.ZoomIn)

			fitW := ui.Button(c, "").Label("Fit Width").Tooltip("Fit width")
			toolbarToggleStyle(fitW, th, t.ZoomMode == ZoomFitWidth)
			fitW.Children(func() { ui.Icon(c, chromeIcons.fitWidth).FontSize(16) })
			fitW.OnClick(func() { t.SetZoomMode(ZoomFitWidth) })

			fitP := ui.Button(c, "").Label("Fit Page").Tooltip("Fit page")
			toolbarToggleStyle(fitP, th, t.ZoomMode == ZoomFitPage)
			fitP.Children(func() { ui.Icon(c, chromeIcons.fitPage).FontSize(16) })
			fitP.OnClick(func() { t.SetZoomMode(ZoomFitPage) })

			ui.Spacer(c)

			// Group 4: annotation toggle and save (permission-gated).
			// Annotate requires PermAnnotate; Save shows whenever either
			// annotations or page organization is allowed.
			if t.CanEditDocument() {
				if t.CanAnnotate() {
					annot := ui.Button(c, "").Label("Annotate").
						Tooltip("Annotation tools")
					toolbarToggleStyle(annot, th, s.ShowAnnotBar || t.Annot.Tool != AnnotToolNone)
					annot.Children(func() { ui.Icon(c, chromeIcons.highlighter).FontSize(16) })
					annot.OnClick(func() { s.ToggleAnnotBar(t) })
				}

				save := ui.Button(c, "").Label("Save").
					Tooltip("Save (" + shortcutLabel(ui.Cmd, "S") + ")").
					Disabled(!t.Dirty)
				toolbarToggleStyle(save, th, t.Dirty)
				save.Children(func() { ui.Icon(c, chromeIcons.save).FontSize(16) })
				save.OnClick(func() { s.saveTab(t) })

				ui.Divider(c)
			}

			// Group 5: document actions (search, print, secondary actions menu).
			search := ui.Button(c, "").Label("Search").
				Tooltip("Find (" + shortcutLabel(ui.Cmd, "F") + ")")
			toolbarToggleStyle(search, th, s.ShowSearchPanel)
			search.Children(func() { ui.Icon(c, chromeIcons.search).FontSize(16) })
			search.OnClick(func() {
				if s.ShowSearchPanel {
					s.ShowSearchPanel = false
				} else {
					s.openSearchPanel()
				}
			})

			printTip := "Print (" + shortcutLabel(ui.Cmd, "P") + ")"
			if !t.CanPrint() {
				printTip = "Printing disabled by document"
			}
			printBtn := ui.Button(c, "").Label("Print").Tooltip(printTip).
				Disabled(!t.CanPrint())
			printBtn.Children(func() { ui.Icon(c, chromeIcons.printer).FontSize(16) })
			printBtn.OnClick(PrintActive)

			more := ui.Button(c, "").Label("More").Tooltip("More actions")
			more.Children(func() { ui.Icon(c, chromeIcons.more).FontSize(18) })
			more.Menu(func(m *ui.Menu) {
				if m.Item("Rotate Clockwise").Shortcut(ui.Cmd, ui.KeyBracketRight).Chosen() {
					t.RotateBy()
				}
				if m.Item("Rotate Counterclockwise").Shortcut(ui.Cmd, ui.KeyBracketLeft).Chosen() {
					t.RotateCCW()
				}
				if m.Item("Presentation").Shortcut(ui.Cmd, ui.KeyL).Chosen() {
					s.TogglePresenting()
				}
				if m.Item("OCR Current Page").Shortcut(ui.Cmd|ui.Shift, ui.KeyO).Chosen() {
					s.StartOCR(t)
				}
				m.Submenu("Pages", func(m *ui.Menu) {
					buildPagesMenu(m, s, t)
				})
				m.Separator()
				if m.Item("Save As…").Shortcut(ui.Cmd|ui.Shift, ui.KeyS).Chosen() {
					s.saveActiveAs()
				}
				if m.Item("Reload Document").Shortcut(ui.Cmd, ui.KeyR).Chosen() {
					t.Reload()
				}
				if m.Item("Document Properties").Shortcut(ui.Cmd, ui.KeyI).Chosen() {
					s.ShowProperties = true
				}
				m.Separator()
				if m.Item("Command Palette…").Shortcut(ui.Cmd, ui.KeyK).Chosen() {
					s.ShowPalette = true
				}
			})
		}).Label("Document")

		// Contextual annotation bar: shown when the user toggles Annotate
		// or arms an annotation tool via shortcut/menu/palette.
		if t.CanAnnotate() && (s.ShowAnnotBar || t.Annot.Tool != AnnotToolNone) {
			ui.Divider(c)
			annotBar(c, s, t)
		}
	})
	return indicator
}

// annotBar renders the contextual annotation sub-bar below the main
// toolbar: markup tools, placement tools, undo/redo, active guidance hint,
// and a Done button to dismiss the bar cleanly.
func annotBar(c *ui.Context, s *AppState, t *Tab) {
	th := c.Theme()
	ui.Toolbar(c, func() {
		annotToolButton(c, s, t, AnnotToolHighlight,
			"Highlight ("+shortcutLabel(ui.Cmd|ui.Shift, "H")+"), then drag over text", chromeIcons.highlighter)
		annotToolButton(c, s, t, AnnotToolUnderline,
			"Underline ("+shortcutLabel(ui.Cmd|ui.Shift, "U")+"), then drag over text", chromeIcons.underline)
		annotToolButton(c, s, t, AnnotToolStrikeout,
			"Strikeout ("+shortcutLabel(ui.Cmd|ui.Shift, "K")+"), then drag over text", chromeIcons.strikeout)
		ui.Divider(c)
		annotToolButton(c, s, t, AnnotToolNote,
			"Sticky Note: click a page to place it", chromeIcons.note)
		annotToolButton(c, s, t, AnnotToolSquare,
			"Square: drag on a page to draw", chromeIcons.square)
		annotToolButton(c, s, t, AnnotToolFreeText,
			"Text ("+shortcutLabel(ui.Cmd|ui.Shift, "X")+"): click or drag on a page", chromeIcons.text)
		ui.Divider(c)
		undo := ui.Button(c, "").Label("Undo").
			Tooltip("Undo (" + shortcutLabel(ui.Cmd, "Z") + ")").
			Disabled(!t.CanUndo())
		undo.Children(func() { ui.Icon(c, chromeIcons.undo).FontSize(16) })
		undo.OnClick(func() { s.Undo(t) })

		redo := ui.Button(c, "").Label("Redo").
			Tooltip("Redo (" + shortcutLabel(ui.Cmd, "Y") + ")").
			Disabled(!t.CanRedo())
		redo.Children(func() { ui.Icon(c, chromeIcons.redo).FontSize(16) })
		redo.OnClick(func() { s.Redo(t) })

		ui.Spacer(c)

		hint := t.Annot.Tool.Hint()
		if hint == "" {
			hint = "Choose a tool to annotate"
		}
		hintText := ui.Text(c, hint).FontSize(12).SingleLine()
		if t.Annot.Tool != AnnotToolNone {
			hintText.TextColor(accentTintText(th))
		} else {
			hintText.TextColor(th.TextMuted)
		}

		done := ui.Button(c, "Done").Label("Done annotating").Tooltip("Hide annotation bar")
		done.OnClick(func() {
			s.ShowAnnotBar = false
			t.Annot.Tool = AnnotToolNone
			t.Annot.SquareDrag = false
			t.Annot.FreeTextDrag = false
		})
	}).Label("Annotations")
}

// goToFocusSeq numbers GoTo focus requests so every open is a fresh,
// unique token (mirrors searchFocusSeq: FocusBind needs a new value to
// re-focus an already-built field).
var goToFocusSeq atomic.Uint64

// ToggleGoTo opens or closes the go-to field, refreshing the focus token
// on open so the field is ready to type in.
func (s *AppState) ToggleGoTo() {
	s.ShowGoTo = !s.ShowGoTo
	if s.ShowGoTo {
		GoToFocus = fmt.Sprintf("goto-%d", goToFocusSeq.Add(1))
	}
}

// pageEdits holds one go-to string per tab (pruned lazily).
var pageEdits = map[string]*string{}

// pageEditFor returns the tab's go-to string, starting empty so the
// placeholder shows the committed page.
func pageEditFor(t *Tab) *string {
	if e := pageEdits[t.ID]; e != nil {
		return e
	}
	e := new(string)
	pageEdits[t.ID] = e
	return e
}

// gotoField is the "Go to page" popover: a small bordered panel floating
// under the toolbar's page indicator — ui.Overlay + AttachTo, mygo's
// popover idiom, so it follows the indicator and flips aside where it
// would overflow the window. Enter goes to the typed page and closes the
// panel; a press anywhere else closes it (PressedOutside, which counts a
// press on the indicator itself as inside, so the toggle stays clean);
// Escape in the field closes it too. View builds it after the toolbar,
// in the same frame as the indicator.
func gotoField(c *ui.Context, s *AppState, indicator ui.Element) {
	t := s.Active()
	if t == nil || !s.ShowGoTo || indicator == (ui.Element{}) {
		return
	}
	th := c.Theme()
	edit := pageEditFor(t)
	ui.Overlay(c, func() {
		panel := ui.Column(c).Width(200).Padding(th.Space(1.5)).
			Gap(th.Space(1)).
			Background(th.Surface).Border(1, th.Border).Radius(th.Space(1)).
			Shadow(0, 8, 24, 0, ui.RGBA(0, 0, 0, 0.25)).
			AttachTo(indicator, ui.AnchorBottomLeft, ui.AnchorTopLeft)
		panel.Children(func() {
			ui.Text(c, "Go to page").FontSize(12).TextColor(th.TextMuted)
			in := ui.TextInput(c, edit).
				Label("Go to page").
				Placeholder(fmt.Sprintf("%d", t.CurPage+1)).
				FontSize(12)
			in.FocusBind(&GoToFocus, GoToFocus) // opening the panel focuses it
			if in.Submitted() {
				n, err := strconv.Atoi(strings.TrimSpace(*edit))
				*edit = "" // reset in every case; the placeholder shows the page
				if err == nil {
					t.Navigate(n-1, 0)
					s.ShowGoTo = false // it went: close the panel
				}
			}
			if in.Shortcut(0, ui.KeyEscape) {
				s.ShowGoTo = false
			}
			ui.Textf(c, "of %d", t.NumPages).FontSize(12).TextColor(th.TextMuted)
		})
		if panel.PressedOutside() {
			s.ShowGoTo = false
		}
	})
}
