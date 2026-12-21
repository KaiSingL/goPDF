// palette.go is the Ctrl+K command palette: a modal panel over the UI
// (ui.Modal — centered, dimmed backdrop, Escape/click-outside close it,
// verified against the pinned MyGo v0.6.4 source) with a query field and
// a virtualized list of results.
//
// Results merge, in priority order with section headers: Commands, Pages
// (a number jumps, plus next/prev), the active tab's Outline, and the
// recent documents. Matching is a subsequence fuzzy match with a simple
// score. The palette's selection state lives in package vars (the
// components contract passes only c and s), reset whenever the palette
// opens or the query changes.
package app

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"gopdf/internal/pdf"
)

// paletteItem is one row: a header when run is nil, else an entry.
type paletteItem struct {
	section string // header text, also the item's section
	label   string
	detail  string // right-aligned hint ("Page 3", a path)
	run     func() // nil for section headers
}

// The palette's state. palOpenSeen tracks the ShowPalette edge so opening
// starts a fresh query; the rest reset with it or on query changes.
var (
	palOpenSeen bool
	palQuery    string
	palSel      int
	palItems    []paletteItem
	palList     ui.ListState
	// palScrolledSel is the selection already scrolled into view: the
	// list only scrolls for a CHANGED selection, so a wheel notch or a
	// scrollbar drag survives until the selection moves again.
	palScrolledSel = -1
)

// paletteOverlay renders the palette over the UI while s.ShowPalette.
// The root view (B, view.go) calls it after the rest of the layout.
func paletteOverlay(c *ui.Context, s *AppState) {
	if !s.ShowPalette {
		palOpenSeen = false
		return
	}
	if !palOpenSeen { // opened since the last build: start fresh
		palOpenSeen = true
		palQuery, palSel = "", 0
		palScrolledSel = -1      // a fresh open scrolls to the selection once
		palList = ui.ListState{} // drop the scroll of the previous open
		rebuildPalette(s)
	}
	ui.Modal(c, &s.ShowPalette, func() { palettePanel(c, s) })
}

// palettePanel builds the query field and the results of the open palette.
func palettePanel(c *ui.Context, s *AppState) {
	t := c.Theme()

	// Window shortcuts wait behind a modal, so the palette binds its own:
	// Ctrl+K closes, Up/Down/Home/End move the selection.
	c.OnShortcut(ui.Cmd, ui.KeyK, func() { s.ShowPalette = false })
	c.OnShortcut(0, ui.KeyDown, func() { palMove(+1) })
	c.OnShortcut(0, ui.KeyUp, func() { palMove(-1) })
	c.OnShortcut(0, ui.KeyHome, func() { palSel = 0; palSkipHeader(+1) })
	c.OnShortcut(0, ui.KeyEnd, func() { palSel = len(palItems) - 1; palSkipHeader(-1) })

	// The results list carries a FIXED HEIGHT on the list element itself —
	// a scrollable ui.List scrolls only when the element is sized directly
	// (mygo gallery example), not when it Fills/Grows inside a sized parent.
	ui.Column(c).Width(640).Gap(t.Space(2)).Children(func() {
		c.Key("palette-query")
		in := ui.TextInput(c, &palQuery).
			Placeholder("Search commands, pages, outline, recent documents…").AutoFocus()
		in.OnChange(func() { // the query changed: redo the results
			palSel = 0
			rebuildPalette(s)
		})
		if in.Submitted() {
			palRun(s)
		}
		if len(palItems) == 0 {
			ui.Text(c, "No matches").TextColor(t.TextMuted)
			return
		}
		// The virtualized list only builds visible rows: keep the selected
		// row among them as Up/Down and Home/End move it — but only when
		// the selection CHANGED, so user scrolling (wheel, scrollbar)
		// isn't snapped back to the selection every frame.
		if palSel >= 0 && palSel != palScrolledSel {
			palScrolledSel = palSel
			palList.ScrollIntoView(palSel)
		}
		// Fixed height + full width: the height bounds the virtualized
		// scrolling; FillWidth takes the column's remaining width.
		ui.List(c, &palList, len(palItems), func(i int) { palRow(c, s, t, i) }).Height(372).FillWidth()
	})
}

// palRow builds one result row: headers as muted small caps, entries with
// the selected one highlighted; a click runs the entry.
func palRow(c *ui.Context, s *AppState, t *ui.Theme, i int) {
	it := palItems[i]
	if it.run == nil {
		ui.Text(c, strings.ToUpper(it.section)).
			TextColor(t.TextMuted).FontSize(t.FontSize * 0.8).Bold()
		return
	}
	row := ui.Row(c).Fill().Padding(t.Space(2), t.Space(2)).Radius(t.Radius).Gap(t.Space(2))
	if i == palSel {
		row.Background(t.SurfaceHover)
	}
	row.OnClick(func() {
		palSel = i
		palRun(s)
	})
	row.Children(func() {
		ui.Text(c, it.label).Grow(1).SingleLine()
		if it.detail != "" {
			ui.Text(c, it.detail).TextColor(t.TextMuted).SingleLine()
		}
	})
}

// palMove moves the selection by delta, skipping section headers.
func palMove(delta int) {
	palSel += delta
	palSkipHeader(delta)
}

// palSkipHeader steps the selection off a header row, further along delta.
func palSkipHeader(delta int) {
	if !palClampSel() {
		return
	}
	for i := 0; i < len(palItems) && palItems[palSel].run == nil; i++ {
		palSel += delta
		palClampSel()
	}
}

func palClampSel() bool {
	if palSel < 0 {
		palSel = 0
	}
	if palSel >= len(palItems) {
		palSel = len(palItems) - 1
	}
	return palSel >= 0
}

// palRun runs the selected result and closes the palette.
func palRun(s *AppState) {
	if !palClampSel() {
		s.ShowPalette = false
		return
	}
	it := palItems[palSel]
	s.ShowPalette = false
	if it.run != nil {
		it.run()
	}
}

// rebuildPalette fills palItems for the current query. Empty queries list
// the commands and the recents; matching is a fuzzy subsequence match.
// Section headers are only added for sections with entries — orphan
// headers made an unmatched query look like broken results.
func rebuildPalette(s *AppState) {
	q := strings.ToLower(strings.TrimSpace(palQuery))
	palItems = nil // rebuild from scratch: package state survives closes
	match := func(text string) bool {
		_, ok := fuzzyScore(q, text)
		return ok
	}
	addSection := func(name string, entries []paletteItem) {
		if len(entries) == 0 {
			return
		}
		palItems = append(palItems, paletteItem{section: name})
		palItems = append(palItems, entries...)
	}

	// Commands: document actions first (only when a document is open),
	// then file/tab actions, then app preferences and help at the bottom.
	type scoredCmd struct {
		item  paletteItem
		score int
	}
	var scored []scoredCmd
	cmd := func(label, detail string, run func()) {
		if sc, ok := fuzzyScore(q, label); ok {
			scored = append(scored, scoredCmd{
				item:  paletteItem{section: "Commands", label: label, detail: detail, run: run},
				score: sc,
			})
		}
	}

	doc := activeDoc(s)
	if doc != nil {
		cmd("Find in Document", shortcutLabel(ui.Cmd, "F"), func() { s.openSearchPanel() })
		cmd("Go to Page…", shortcutLabel(ui.Cmd, "G"), func() {
			if activeDoc(s) != nil {
				s.ToggleGoTo()
			}
		})
		if doc.Dirty {
			cmd("Save", shortcutLabel(ui.Cmd, "S"), func() {
				if cur := activeDoc(s); cur != nil {
					s.saveTab(cur)
				}
			})
		}
		cmd("Save As…", shortcutLabel(ui.Cmd|ui.Shift, "S"), func() { s.saveActiveAs() })
		if doc.CanPrint() {
			cmd("Print…", shortcutLabel(ui.Cmd, "P"), PrintActive)
		}
		cmd("Zoom In", shortcutLabel(ui.Cmd, "="), zoomIn(s))
		cmd("Zoom Out", shortcutLabel(ui.Cmd, "-"), zoomOut(s))
		cmd("Actual Size (100%)", shortcutLabel(ui.Cmd, "0"), zoomReset(s))
		cmd("Fit Width", "", func() {
			if cur := activeDoc(s); cur != nil {
				cur.SetZoomMode(ZoomFitWidth)
			}
		})
		cmd("Fit Page", "", func() {
			if cur := activeDoc(s); cur != nil {
				cur.SetZoomMode(ZoomFitPage)
			}
		})
		cmd("Rotate Clockwise", shortcutLabel(ui.Cmd, "]"), func() {
			if cur := activeDoc(s); cur != nil {
				cur.RotateBy()
			}
		})
		cmd("Rotate Counterclockwise", shortcutLabel(ui.Cmd, "["), func() {
			if cur := activeDoc(s); cur != nil {
				cur.RotateCCW()
			}
		})
		cmd("Presentation", shortcutLabel(ui.Cmd, "L"), s.TogglePresenting)
		cmd("OCR Current Page", shortcutLabel(ui.Cmd|ui.Shift, "O"), func() {
			if cur := activeDoc(s); cur != nil {
				s.StartOCR(cur)
			}
		})
		cmd("Organize Pages", "", func() { s.OrganizePages() })
		if doc.CanOrganizePages() {
			cmd("Page: Rotate Clockwise", "", func() {
				if cur := activeDoc(s); cur != nil {
					s.RotateSelectedPages(cur, +90)
				}
			})
			cmd("Page: Rotate Counterclockwise", "", func() {
				if cur := activeDoc(s); cur != nil {
					s.RotateSelectedPages(cur, -90)
				}
			})
			cmd("Page: Insert Blank Page After", "", func() {
				if cur := activeDoc(s); cur != nil {
					s.InsertBlankPageAfter(cur)
				}
			})
			cmd("Page: Insert Blank Page Before", "", func() {
				if cur := activeDoc(s); cur != nil {
					s.InsertBlankPageBefore(cur)
				}
			})
			cmd("Page: Import Pages from PDF…", "", func() {
				if cur := activeDoc(s); cur != nil {
					s.StartImportPages(cur)
				}
			})
			if doc.CanMoveSelectedPagesUp() {
				cmd("Page: Move Up", "", func() {
					if cur := activeDoc(s); cur != nil {
						s.MoveSelectedPagesUp(cur)
					}
				})
			}
			if doc.CanMoveSelectedPagesDown() {
				cmd("Page: Move Down", "", func() {
					if cur := activeDoc(s); cur != nil {
						s.MoveSelectedPagesDown(cur)
					}
				})
			}
			if doc.CanDeleteSelectedPages() {
				cmd("Page: Delete…", "", func() {
					if cur := activeDoc(s); cur != nil {
						s.RequestDeleteSelectedPages(cur)
					}
				})
			}
		}
		if doc.CanExtractPages() {
			cmd("Page: Extract Pages…", "", func() {
				if cur := activeDoc(s); cur != nil {
					s.StartExtractPages(cur)
				}
			})
		}
		cmd("Toggle Sidebar", shortcutLabel(ui.Cmd, "B"), func() { s.ToggleSidebar() })
		if doc.CanAnnotate() {
			cmd("Annotation Bar", "", func() {
				if cur := activeDoc(s); cur != nil && cur.CanAnnotate() {
					s.ToggleAnnotBar(cur)
				}
			})
			annotShortcuts := map[AnnotToolKind]string{
				AnnotToolHighlight: shortcutLabel(ui.Cmd|ui.Shift, "H"),
				AnnotToolUnderline: shortcutLabel(ui.Cmd|ui.Shift, "U"),
				AnnotToolStrikeout: shortcutLabel(ui.Cmd|ui.Shift, "K"),
				AnnotToolFreeText:  shortcutLabel(ui.Cmd|ui.Shift, "X"),
			}
			for _, k := range []AnnotToolKind{AnnotToolHighlight, AnnotToolUnderline, AnnotToolStrikeout,
				AnnotToolNote, AnnotToolSquare, AnnotToolFreeText} {
				kind := k
				cmd("Annotate: "+annotToolLabel(kind), annotShortcuts[kind], func() {
					if cur := activeDoc(s); cur != nil && cur.CanAnnotate() {
						s.ToggleAnnotTool(cur, kind)
					}
				})
			}
			if doc.CanUndo() {
				cmd("Undo", shortcutLabel(ui.Cmd, "Z"), func() {
					if cur := activeDoc(s); cur != nil {
						s.Undo(cur)
					}
				})
			}
			if doc.CanRedo() {
				cmd("Redo", shortcutLabel(ui.Cmd, "Y"), func() {
					if cur := activeDoc(s); cur != nil {
						s.Redo(cur)
					}
				})
			}
		}
		cmd("Reload Document", shortcutLabel(ui.Cmd, "R"), func() {
			if cur := activeDoc(s); cur != nil {
				cur.Reload()
			}
		})
		cmd("Document Properties", shortcutLabel(ui.Cmd, "I"), func() {
			if activeDoc(s) != nil {
				s.ShowProperties = true
			}
		})
		if len(doc.History) > 0 {
			cmd("Back", shortcutLabel(ui.Alt, "Left"), func() {
				if cur := activeDoc(s); cur != nil {
					cur.Back()
				}
			})
		}
		if len(doc.Future) > 0 {
			cmd("Forward", shortcutLabel(ui.Alt, "Right"), func() {
				if cur := activeDoc(s); cur != nil {
					cur.Forward()
				}
			})
		}
	}

	// File and tab actions.
	cmd("Open…", shortcutLabel(ui.Cmd, "O"), OpenFilePicker)
	cmd("New Tab", shortcutLabel(ui.Cmd, "T"), func() { s.NewEmptyTab() })
	if len(s.ClosedPaths) > 0 {
		cmd("Reopen Closed Tab", shortcutLabel(ui.Cmd|ui.Shift, "T"), func() { s.ReopenClosedTab() })
	}
	if s.Active() != nil {
		cmd("Close Tab", shortcutLabel(ui.Cmd, "W"), func() { s.CloseActiveTab() })
	}

	// App preferences and help (always reachable, ordered after document actions).
	cmd("Theme: Follow System", "", func() { SetThemeMode("auto") })
	cmd("Theme: Light", "", func() { SetThemeMode("light") })
	cmd("Theme: Dark", "", func() { SetThemeMode("dark") })
	cmd("Check for Updates", "", CheckForUpdates)
	cmd("About GoPDF", "", ShowAbout)

	if q != "" {
		slices.SortStableFunc(scored, func(a, b scoredCmd) int {
			return b.score - a.score
		})
	}
	cmds := make([]paletteItem, len(scored))
	for i, sc := range scored {
		cmds[i] = sc.item
	}
	addSection("Commands", cmds)

	// Pages: a "Page N" jump when the query is a number, and stepping
	// (shown only while a document is open).
	var pages []paletteItem
	if doc != nil {
		if n, err := strconv.Atoi(strings.TrimSpace(q)); err == nil && n >= 1 {
			page := n
			pages = append(pages, paletteItem{section: "Pages", label: "Page " + strconv.Itoa(page),
				detail: "Go to page", run: func() {
					if cur := activeDoc(s); cur != nil {
						cur.Navigate(page-1, 0)
					}
				}})
		}
		if match("Previous Page") {
			pages = append(pages, paletteItem{section: "Pages", label: "Previous Page", detail: "Page Up",
				run: prevPage(s)})
		}
		if match("Next Page") {
			pages = append(pages, paletteItem{section: "Pages", label: "Next Page", detail: "Page Down",
				run: nextPage(s)})
		}
		if match("First Page") {
			pages = append(pages, paletteItem{section: "Pages", label: "First Page", detail: "Home",
				run: firstPage(s)})
		}
		if match("Last Page") {
			pages = append(pages, paletteItem{section: "Pages", label: "Last Page", detail: "End",
				run: lastPage(s)})
		}
	}
	addSection("Pages", pages)

	// Outline of the active document, flattened, page-less entries dropped.
	var outline []paletteItem
	if doc != nil {
		for _, e := range flattenOutline(doc.Outline, 0, maxPaletteOutline) {
			if e.title == "" || !match(e.title) {
				continue
			}
			page := e.page
			outline = append(outline, paletteItem{section: "Outline", label: e.title,
				detail: "Page " + strconv.Itoa(page+1), run: func() {
					if cur := activeDoc(s); cur != nil {
						cur.Navigate(page, 0)
					}
				}})
		}
	}
	addSection("Outline", outline)

	// Recent documents.
	var recents []paletteItem
	for _, p := range s.Recents {
		base := filepath.Base(p)
		if !match(base) && !match(p) {
			continue
		}
		path := p
		recents = append(recents, paletteItem{section: "Recent Documents", label: base, detail: path,
			run: func() { OpenPath(path) }})
	}
	addSection("Recent Documents", recents)

	palSelectFirst()
}

// palSelectFirst puts the selection on the first runnable row: section
// headers are not runnable, and Enter on the fresh selection must do
// something — the old palSel=0 left it on a section header, so Ctrl+K,
// type, Enter just closed the palette. -1 when nothing is runnable (which
// with per-section headers means no items at all).
func palSelectFirst() {
	palSel = -1
	for i, it := range palItems {
		if it.run != nil {
			palSel = i
			return
		}
	}
}

// maxPaletteOutline caps how many outline entries the palette considers.
const maxPaletteOutline = 60

// outlineEntry is a flattened outline row.
type outlineEntry struct {
	title string
	page  int // 0-based
}

// flattenOutline walks the outline tree depth-first, keeping entries with
// a target page, at most max entries.
func flattenOutline(nodes []pdf.OutlineNode, depth, max int) []outlineEntry {
	if depth > 8 || max <= 0 {
		return nil
	}
	var out []outlineEntry
	for _, n := range nodes {
		if n.Page >= 0 {
			out = append(out, outlineEntry{title: n.Title, page: n.Page})
			if len(out) >= max {
				return out
			}
		}
		out = append(out, flattenOutline(n.Children, depth+1, max-len(out))...)
		if len(out) >= max {
			return out[:max]
		}
	}
	return out
}

// fuzzyScore scores text against the query as a case-insensitive
// subsequence match: higher is better; ok reports whether the query is a
// subsequence of the text at all (an empty query matches everything).
func fuzzyScore(q, text string) (score int, ok bool) {
	if q == "" {
		return 0, true
	}
	t := strings.ToLower(text)
	ti, streak := 0, 0
	for _, r := range q {
		found := false
		for ti < len(t) {
			r2, size := utf8.DecodeRuneInString(t[ti:])
			ti += size
			if r2 == r {
				found = true
				streak++
				score += 2 + streak // contiguous runs score higher
				break
			}
			streak = 0
			score--
		}
		if !found {
			return 0, false
		}
	}
	if strings.HasPrefix(t, q) {
		score += 10
	}
	return score, true
}
