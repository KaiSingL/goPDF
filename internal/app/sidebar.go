// sidebar.go renders the left panel content (spec §4: "Left sidebar 280px
// collapsible: Toggle between Thumbnails / Outline"). view.go decides
// whether the sidebar shows at all; this file always builds the panel for
// the active tab. One of the four chrome modules (Agent C).
//
// API notes (verified against mygo v0.6.4 source):
//   - ui.List(c, state, n) + .ItemKey + .Rows is the virtualized list: row
//     callbacks run only for visible rows, which is what makes the lazy
//     thumbnail requests cheap. The ListState must persist per tab (scroll
//     position), so it lives in a package map keyed by tab ID.
//   - ui.Tree + ui.TreeItem(label, open *bool, children) is the outline
//     tree; OnClick on the item reports choosing it after the build pass.
//     Open/closed state lives in a package map keyed by tab and node path.
//   - ui.NewBitmap(img) converts an *image.RGBA once; Bitmap.Update swaps
//     pixels in place on the UI thread (both called here only from the
//     view, never from the render worker).
//   - RenderAsync callbacks run on the pdf.Doc worker goroutine: they only
//     touch the thread-safe pdf.PageCache and hop to the UI thread via
//     update, re-checking tab liveness there (state.go threading rules).
package app

import (
	"fmt"
	"image"
	"slices"
	"strings"
	"sync"

	"github.com/egoist/mygo/ui"
	"gopdf/internal/pdf"
)

// Thumbnail panel geometry (DIPs).
const (
	thumbRowHeight = 148
	thumbHeight    = 120
	thumbMaxWidth  = 168
)

// Per-tab chrome state, kept out of AppState (which stores plain data only:
// state.go forbids ui values there). Every map is touched on the UI thread
// only (view builds) and pruned lazily for closed tabs.
var (
	thumbLists      = map[string]*ui.ListState{}  // tab → thumbnail list scroll state
	thumbGens       = map[string]int{}            // tab → ReloadGen the requested set was built for
	thumbsRequested = map[string]map[int]bool{}   // tab → pages with a render in flight
	thumbLastPage   = map[string]int{}            // tab → last CurPage scrolled into view
	thumbBitmaps    = map[thumbKey]*thumbBitmap{} // (tab, page) → ui bitmap
	thumbOrder      []thumbKey                    // bitmap eviction order, oldest first
	outlineOpen     = map[string]*bool{}          // "tabID|path" → expanded

	// thumbBudget bounds the thumbnail bitmaps by pixel bytes (incl. the
	// +⅓ mygo mipmap levels a minified thumb always carries), not entry
	// count: the old 200-entry cap let a scrolled-through document pin
	// hundreds of MB of thumbnails past the PageCache's byte budget. A
	// var so tests can shrink it; thumbBytes tracks the total, UI thread
	// only.
	thumbBudget = int64(32 << 20)
	thumbBytes  int64
)

type thumbKey struct {
	tabID string
	page  int
}

// thumbBitmap pairs a ui.Bitmap with the image it was built from and the
// bitmap's byte cost, so a re-render can Update it in place instead of
// allocating a new Bitmap ("Create it once: converting an image is not
// free") and eviction can keep the byte total truthful.
type thumbBitmap struct {
	bmp  *ui.Bitmap
	img  *image.RGBA
	size int64
}

// sidebar renders the panel: a Thumbnails/Outline switch, then the panel
// of the active tab. Doc-less tabs show placeholders and never panic.
func sidebar(c *ui.Context, s *AppState) {
	th := c.Theme()
	pruneChromeState(s)
	ui.Column(c).Width(SidebarWidth).FillHeight().Gap(th.Space(1.5)).
		Padding(th.Space(1.5), th.Space(1.5), 0, th.Space(1.5)).Children(func() {
		sidebarSwitch(c, s)
		t := s.Active()
		if t == nil {
			ui.Text(c, "No document open").TextColor(th.TextMuted).FontSize(13)
			return
		}
		if s.SidebarTab == SidebarOutline {
			outlinePanel(c, t)
			return
		}
		thumbsPanel(c, s, t)
	})
}

// sidebarSwitch is the Thumbnails/Outline choice as two equal-width
// segments. ui.Segmented sizes its segments to their labels (a growing gap
// trails the last one), so it is rebuilt here from two buttons that each
// Grow(1) inside a shared track — same look (surface, border, radius,
// active tint), but splitting the panel width evenly between the two.
// The buttons MUST be built inside track.Children: constructors nest into
// their parent only inside that callback, otherwise they land in the
// enclosing column (stacking one per row).
func sidebarSwitch(c *ui.Context, s *AppState) {
	th := c.Theme()
	track := ui.Row(c).AlignItems(ui.Stretch).Gap(th.Space(0.5)).
		Padding(th.Space(0.5)).Radius(th.Radius).Background(th.Surface).
		Border(1, th.Border).FillWidth()
	track.Label("Sidebar panel")
	track.Children(func() {
		for i, label := range [...]string{"Thumbnails", "Outline"} {
			seg := ui.Button(c, label).Grow(1)
			if int(s.SidebarTab) == i {
				seg.Background(accentTint(th)).TextColor(accentTintText(th))
			}
			seg.OnClick(func() { s.SetSidebarTab(SidebarTab(i)) })
		}
	})
}

// ---- Thumbnails ---------------------------------------------------------

// thumbsPanel is the virtualized thumbnail list of pages 0..NumPages-1,
// topped by a compact page-organization action strip when document
// permissions allow organizing or extracting pages.
func thumbsPanel(c *ui.Context, s *AppState, t *Tab) {
	if t.NumPages <= 0 {
		ui.Text(c, "No pages").FontSize(13)
		return
	}
	if t.Doc != nil && (t.CanOrganizePages() || t.CanExtractPages()) {
		thumbsActionBar(c, s, t)
	}
	if t.HasMultiPageSelection() {
		thumbsSelectionBar(c, t)
	}
	lst := thumbLists[t.ID]
	if lst == nil {
		lst = &ui.ListState{}
		thumbLists[t.ID] = lst
	}
	thumbMu.Lock()
	genChanged := thumbGens[t.ID] != t.ReloadGen
	thumbMu.Unlock()
	if genChanged {
		clearTabThumbBitmaps(t.ID)
	}
	// Follow the viewer's current page: scroll there once per change.
	if thumbLastPage[t.ID] != t.CurPage {
		thumbLastPage[t.ID] = t.CurPage
		lst.ScrollIntoView(t.CurPage)
	}
	ui.List(c, lst, t.NumPages).
		ItemKey(func(i int) any { return i }). // row identity = page number
		Fill().
		Rows(func(r ui.ListRow) { thumbRow(c, s, t, r.Index) })
}

// thumbsActionBar renders the compact page-organization icon row above the
// thumbnail list (8 icon buttons fitting cleanly inside SidebarWidth).
func thumbsActionBar(c *ui.Context, s *AppState, t *Tab) {
	th := c.Theme()
	canEdit := t.pageEditReady()
	canExtract := t.CanExtractPages() && !t.PageEdit.Busy
	iconBtn := func(label, tip string, svg *ui.SVG, disabled, danger bool, fn func()) {
		b := ui.ButtonBase(c).Label(label).Tooltip(tip).
			Size(28, 28).Radius(th.Space(1)).
			AlignItems(ui.Center).Justify(ui.Center).
			Disabled(disabled)
		if !disabled {
			b.Cursor(ui.CursorPointer)
			if b.Hovered() {
				b.Background(th.SurfaceHover)
			}
		}
		b.Children(func() {
			ic := ui.Icon(c, svg).FontSize(14)
			switch {
			case disabled:
				ic.TextColor(th.TextMuted.Alpha(0.4))
			case danger && b.Hovered():
				ic.TextColor(th.Danger)
			default:
				ic.TextColor(th.TextMuted)
			}
		})
		b.OnClick(fn)
	}

	ui.Row(c).FillWidth().Gap(th.Space(1)).AlignItems(ui.Center).
		Justify(ui.SpaceBetween).Children(func() {
		iconBtn("Rotate page counterclockwise", "Rotate page counterclockwise",
			chromeIcons.rotateCCW, !canEdit, false, func() { s.RotateSelectedPages(t, -90) })
		iconBtn("Rotate page clockwise", "Rotate page clockwise",
			chromeIcons.rotateCW, !canEdit, false, func() { s.RotateSelectedPages(t, +90) })
		iconBtn("Move page up", "Move selected page(s) up",
			chromeIcons.chevUp, !t.CanMoveSelectedPagesUp(), false, func() { s.MoveSelectedPagesUp(t) })
		iconBtn("Move page down", "Move selected page(s) down",
			chromeIcons.chevDown, !t.CanMoveSelectedPagesDown(), false, func() { s.MoveSelectedPagesDown(t) })
		iconBtn("Insert blank page", "Insert blank page after selection",
			chromeIcons.filePlus, !canEdit, false, func() { s.InsertBlankPageAfter(t) })
		iconBtn("Import pages", "Import pages from PDF…",
			chromeIcons.fileInput, !canEdit, false, func() { s.StartImportPages(t) })
		iconBtn("Extract pages", "Extract selected pages to PDF…",
			chromeIcons.fileOutput, !canExtract, false, func() { s.StartExtractPages(t) })
		iconBtn("Delete page", "Delete selected page(s)",
			chromeIcons.trash, !t.CanDeleteSelectedPages(), true, func() { s.RequestDeleteSelectedPages(t) })
	})
}

// thumbsSelectionBar shows the active multi-page selection count and a
// one-click Clear button.
func thumbsSelectionBar(c *ui.Context, t *Tab) {
	th := c.Theme()
	n := len(t.PageSel.Selected)
	ui.Row(c).FillWidth().AlignItems(ui.Center).
		Padding(th.Space(0.5), th.Space(1.5)).
		Background(accentTintSoft(th)).Radius(th.Space(1)).Children(func() {
		ui.Textf(c, "%d pages selected", n).FontSize(11).
			TextColor(accentTintText(th)).Grow(1)
		clearBtn := ui.ButtonBase(c).Label("Clear page selection").
			Tooltip("Clear selection (Esc)").
			Padding(th.Space(0.25), th.Space(1)).Radius(th.Space(0.75)).
			Cursor(ui.CursorPointer)
		if clearBtn.Hovered() {
			clearBtn.Background(th.SurfaceHover)
		}
		clearBtn.Children(func() {
			ui.Text(c, "Clear").FontSize(11).TextColor(accentTintText(th))
		})
		clearBtn.OnClick(func() { t.ClearPageSelection() })
	})
}

// thumbRow is one page: a small page surface (aspect from PageSizePt) with
// its page number below it, the current page ringed in the accent color,
// multi-selected pages tinted, and a right-click context menu for page
// operations. The image comes from Tab.Cache; a miss kicks off one render
// only for rows the list actually builds, i.e. visible ones.
func thumbRow(c *ui.Context, s *AppState, t *Tab, p int) {
	th := c.Theme()
	key := pdf.CacheKey{Page: p, DPI: pdf.ThumbDPI, Rotate: 0}
	var img *image.RGBA
	if t.Cache != nil {
		img = t.Cache.Get(key)
	}
	if img == nil {
		requestThumb(s, t, p, key)
	}

	w, h := thumbSize(t, p)
	selected := t.IsPageSelected(p)
	multi := t.HasMultiPageSelection()

	row := ui.ButtonBase(c).
		Height(thumbRowHeight).Grow(1).
		Cursor(ui.CursorPointer)
	row.Label(fmt.Sprintf("Page %d", p+1))
	switch {
	case p == t.CurPage:
		row.Border(2, th.Accent).Radius(th.Space(1))
		if multi && selected {
			row.Background(accentTintSoft(th))
		}
	case selected:
		row.Border(1.5, th.Accent.Alpha(0.75)).Background(accentTintSoft(th)).Radius(th.Space(1))
	}
	// ButtonBase is a ROW (same layout trap as the launcher's recent
	// cards): its direct children would sit side by side. One Column child
	// stacks the surface and the page number vertically instead; FillWidth
	// lets the column center its children across the row.
	row.Children(func() {
		ui.Column(c).FillWidth().AlignItems(ui.Center).Gap(th.Space(1)).
			Children(func() {
				// The frame is a DrawOver stroke on the surface: DrawOver
				// paints after children, so nothing the surface holds can
				// cover it (a CSS-style Border+Padding inset was overpainted
				// on the right and bottom edges by the filling image). The
				// stroke also frames the empty placeholder while no render
				// has arrived.
				surface := ui.Box(c).Size(w, h).Radius(th.Space(0.5)).
					Background(th.Surface)
				surface.DrawOver(func(p *ui.Painter, r ui.Rect) {
					p.Stroke(r, th.TextMuted.Alpha(0.40), th.Space(0.5), 1)
				})
				if img != nil {
					surface.Children(func() {
						ui.Image(c, thumbBitmapFor(t, p, img)).Size(w, h).
							Fit(ui.FillBox).Radius(th.Space(0.5))
					})
				}
				num := ui.Textf(c, "%d", p+1).FontSize(11)
				switch {
				case p == t.CurPage:
				case selected:
					num.TextColor(accentTintText(th))
				default:
					num.TextColor(th.TextMuted)
				}
			})
	})
	if row.Clicked() {
		t.ClickThumbnail(p, row.ClickModifiers())
	}
	if t.Doc != nil {
		row.ContextMenu(func(m *ui.Menu) {
			thumbContextMenu(m, s, t, p)
		})
	}
}

// thumbContextMenu builds the right-click menu on thumbnail p. If p is
// already inside a multi-selection, actions apply to that selection;
// otherwise they target p alone.
func thumbContextMenu(m *ui.Menu, s *AppState, t *Tab, p int) {
	canEdit := t.pageEditReady()
	canExtract := t.CanExtractPages() && !t.PageEdit.Busy
	target := []int{p}
	if t.HasMultiPageSelection() && t.IsPageSelected(p) {
		target = t.SelectedPages()
	}
	n := len(target)
	canDelete := canEdit && t.NumPages > 1 && n > 0 && n < t.NumPages
	canUp := canEdit && t.NumPages > 1 && n < t.NumPages && !pdf.IsNoopMove(t.NumPages, target, max(0, target[0]-1))
	canDown := canEdit && t.NumPages > 1 && n < t.NumPages && !pdf.IsNoopMove(t.NumPages, target, min(t.NumPages, target[n-1]+2))

	prep := func() { t.EnsureContextPage(p) }

	if m.Item("Rotate Page Clockwise").Disabled(!canEdit).Chosen() {
		prep()
		s.RotateSelectedPages(t, +90)
	}
	if m.Item("Rotate Page Counterclockwise").Disabled(!canEdit).Chosen() {
		prep()
		s.RotateSelectedPages(t, -90)
	}
	m.Separator()
	if m.Item("Insert Blank Page Before").Disabled(!canEdit).Chosen() {
		prep()
		s.InsertBlankPageBefore(t)
	}
	if m.Item("Insert Blank Page After").Disabled(!canEdit).Chosen() {
		prep()
		s.InsertBlankPageAfter(t)
	}
	if m.Item("Import Pages from PDF…").Disabled(!canEdit).Chosen() {
		prep()
		s.StartImportPages(t)
	}
	extractLabel := "Extract Page…"
	if n > 1 {
		extractLabel = fmt.Sprintf("Extract %d Pages…", n)
	}
	if m.Item(extractLabel).Disabled(!canExtract).Chosen() {
		prep()
		s.StartExtractPages(t)
	}
	m.Separator()
	moveUpLabel, moveDownLabel := "Move Page Up", "Move Page Down"
	if n > 1 {
		moveUpLabel, moveDownLabel = "Move Pages Up", "Move Pages Down"
	}
	if m.Item(moveUpLabel).Disabled(!canUp).Chosen() {
		prep()
		s.MoveSelectedPagesUp(t)
	}
	if m.Item(moveDownLabel).Disabled(!canDown).Chosen() {
		prep()
		s.MoveSelectedPagesDown(t)
	}
	m.Separator()
	deleteLabel := "Delete Page…"
	if n > 1 {
		deleteLabel = fmt.Sprintf("Delete %d Pages…", n)
	}
	if m.Item(deleteLabel).Disabled(!canDelete).Chosen() {
		prep()
		s.RequestDeleteSelectedPages(t)
	}
}

// thumbSize returns the on-screen size of page p from its rotated page
// size, capped to the panel. Without a document it assumes US Letter.
func thumbSize(t *Tab, p int) (w, h float32) {
	pw, ph := 612.0, 792.0
	if t.Doc != nil {
		pw, ph = t.PageSizePt(p)
	}
	if pw <= 0 || ph <= 0 {
		pw, ph = 612, 792
	}
	h = thumbHeight
	w = float32(pw / ph * float64(h))
	if w > thumbMaxWidth {
		w = thumbMaxWidth
		h = w * float32(ph/pw)
	}
	return w, h
}

// thumbMu guards thumbsRequested and thumbGens: builds mark pages in
// flight on the UI thread and the worker completion clears the mark, so
// the two can overlap.
var thumbMu sync.Mutex

// requestThumb asks the doc worker for one thumbnail, at most once per
// (tab, page) IN FLIGHT. The mark clears when the render completes — not
// permanently — because the shared PageCache is an LRU: search jumps fill
// it with full-page renders, evicted thumbnails must be re-requestable or
// they stay blank forever.
func requestThumb(s *AppState, t *Tab, p int, key pdf.CacheKey) {
	if t.Doc == nil || t.Cache == nil {
		return
	}
	thumbMu.Lock()
	if thumbGens[t.ID] != t.ReloadGen {
		thumbsRequested[t.ID] = map[int]bool{} // Reload cleared the cache
		thumbGens[t.ID] = t.ReloadGen
	}
	req := thumbsRequested[t.ID]
	if req == nil {
		req = map[int]bool{}
		thumbsRequested[t.ID] = req
	}
	if req[p] {
		thumbMu.Unlock()
		return // already in flight
	}
	req[p] = true
	thumbMu.Unlock()

	doc, cache := t.Doc, t.Cache
	doc.RenderAsync(pdf.RenderReq{Page: p, DPI: pdf.ThumbDPI, Rotate: 0, Kind: pdf.KindThumb},
		func(img *image.RGBA, err error) {
			thumbMu.Lock()
			if m := thumbsRequested[t.ID]; m != nil {
				delete(m, p) // done: may be requested again after an eviction
			}
			thumbMu.Unlock()
			if err != nil || img == nil {
				return
			}
			// Worker goroutine: touch only thread-safe things. The cache
			// store plus a redraw request is the whole job — no AppState
			// reads here (update() runs inline in tests, which would race
			// the UI thread; the next build finds the cached image, and in
			// production Invalidate is the documented goroutine-safe redraw
			// ask — the same pattern the viewer's completions use).
			cache.Put(key, img)
			if window != nil {
				window.Invalidate()
			}
		})
}

// thumbBitmapFor returns the ui.Bitmap of a rendered thumbnail, creating
// or updating it on the UI thread. The cache is byte-bounded (thumbBudget;
// a few dozen letter thumbs) and evicts oldest-first; full-resolution
// images live in pdf.PageCache, not here.
func thumbBitmapFor(t *Tab, p int, img *image.RGBA) *ui.Bitmap {
	k := thumbKey{t.ID, p}
	if e := thumbBitmaps[k]; e != nil {
		if e.img != img { // re-rendered (reload, …): swap the pixels in place
			e.bmp.Update(img)
			e.img = img
		}
		return e.bmp
	}
	// Thumbs always draw minified, so mygo's halving levels (¼ + 1/16 + …)
	// materialize: charge 4/3 of the base pixels.
	b := img.Bounds()
	e := &thumbBitmap{
		bmp:  ui.NewBitmap(img),
		img:  img,
		size: int64(b.Dx()) * int64(b.Dy()) * 4 * 4 / 3,
	}
	thumbBytes += e.size
	thumbBitmaps[k] = e
	thumbOrder = append(thumbOrder, k)
	for thumbBytes > thumbBudget && len(thumbOrder) > 1 {
		thumbDrop(thumbOrder[0]) // never the newest: it may be on screen
	}
	return e.bmp
}

// thumbDrop removes one cached thumbnail bitmap, keeping thumbBytes in
// step. UI thread only.
func thumbDrop(k thumbKey) {
	e, ok := thumbBitmaps[k]
	if !ok {
		return
	}
	thumbBytes -= e.size
	delete(thumbBitmaps, k)
	if i := slices.Index(thumbOrder, k); i >= 0 {
		thumbOrder = slices.Delete(thumbOrder, i, i+1)
	}
}

// clearTabThumbBitmaps drops every cached thumbnail bitmap for tabID,
// keeping thumbBytes exact. Called after ReloadGen bumps or structural
// page edits where page indices or aspect ratios changed. UI thread only.
func clearTabThumbBitmaps(tabID string) {
	for k := range thumbBitmaps {
		if k.tabID == tabID {
			thumbDrop(k)
		}
	}
}

// clearTabThumbState resets cached thumbnail bitmaps, last-scrolled page,
// and expanded outline branches for tabID after a structural page edit.
// UI thread only.
func clearTabThumbState(tabID string) {
	clearTabThumbBitmaps(tabID)
	delete(thumbLastPage, tabID)
	prefix := tabID + "|"
	for k := range outlineOpen {
		if strings.HasPrefix(k, prefix) {
			delete(outlineOpen, k)
		}
	}
}

// ---- Outline ------------------------------------------------------------

// outlinePanel renders t.Outline as a tree; -1 pages are muted and dead.
// The section the reader is currently in is highlighted. A small tool row
// above the tree folds or opens every branch at once — only shown when the
// outline has branches at all (a flat list has nothing to fold).
func outlinePanel(c *ui.Context, t *Tab) {
	th := c.Theme()
	if len(t.Outline) == 0 {
		ui.Box(c).Padding(th.Space(2)).Children(func() {
			ui.Text(c, "No outline").TextColor(th.TextMuted).FontSize(13)
		})
		return
	}
	current := currentOutlinePath(t)
	if outlineBranchy(t.Outline) {
		tools := ui.Row(c).Gap(th.Space(0.5)).FillWidth()
		tools.Children(func() {
			fold := ui.Button(c, "Collapse all").FontSize(12).Grow(1)
			fold.TextColor(th.TextMuted)
			fold.OnClick(func() { setOutlineAll(t, false) })
			unfold := ui.Button(c, "Expand all").FontSize(12).Grow(1)
			unfold.TextColor(th.TextMuted)
			unfold.OnClick(func() { setOutlineAll(t, true) })
		})
	}
	ui.Scroll(c).Fill().Children(func() {
		ui.Tree(c, func() { walkOutline(c, t, t.Outline, "o", current) })
	})
}

// setOutlineAll opens or folds every branch of the tab's outline. It must
// walk the WHOLE tree: outlineOpen entries are created lazily as branches
// are built, so nodes inside a never-opened section have no entry yet —
// flipping only the existing ones would leave those folded. The next build
// reads the pointers and renders the new state in one pass.
func setOutlineAll(t *Tab, open bool) {
	var walk func(nodes []pdf.OutlineNode, path string)
	walk = func(nodes []pdf.OutlineNode, path string) {
		for i, n := range nodes {
			p := fmt.Sprintf("%s/%d", path, i)
			if len(n.Children) > 0 {
				key := t.ID + "|" + p
				b := outlineOpen[key]
				if b == nil {
					b = new(bool)
					outlineOpen[key] = b
				}
				*b = open
				walk(n.Children, p)
			}
		}
	}
	walk(t.Outline, "o")
}

// outlineBranchy reports whether any outline node has children — a flat
// outline has nothing to fold, so the tool row stays hidden.
func outlineBranchy(nodes []pdf.OutlineNode) bool {
	for i := range nodes {
		if len(nodes[i].Children) > 0 || outlineBranchy(nodes[i].Children) {
			return true
		}
	}
	return false
}

// currentOutlinePath returns the path of the outline entry the reader is
// currently in: the last entry in document order whose target page is at or
// before CurPage. Entries with no page target (-1) never become current.
func currentOutlinePath(t *Tab) string {
	current := ""
	var walk func(nodes []pdf.OutlineNode, path string)
	walk = func(nodes []pdf.OutlineNode, path string) {
		for i, n := range nodes {
			p := fmt.Sprintf("%s/%d", path, i)
			if n.Page >= 0 && n.Page <= t.CurPage {
				current = p
			}
			walk(n.Children, p)
		}
	}
	walk(t.Outline, "o")
	return current
}

// walkOutline builds one level of the tree. path identifies each node
// stably across builds for its open/closed state; the node matching
// current (the reader's section) is highlighted in the accent color.
func walkOutline(c *ui.Context, t *Tab, nodes []pdf.OutlineNode, path, current string) {
	th := c.Theme()
	for i, n := range nodes {
		p := fmt.Sprintf("%s/%d", path, i)
		label := n.Title
		if label == "" {
			label = "(untitled)"
		}
		var open *bool
		if len(n.Children) > 0 {
			key := t.ID + "|" + p
			open = outlineOpen[key]
			if open == nil {
				open = new(bool)
				outlineOpen[key] = open
			}
		}
		it := ui.TreeItem(c.Key(p), label, open, func() {
			walkOutline(c, t, n.Children, p, current)
		})
		switch {
		case p == current: // where the reader is: accent, tinted row
			it.TextColor(accentTintText(th)).Background(accentTintSoft(th))
		case n.Page < 0: // no target: grayed, not navigable
			it.TextColor(th.TextMuted)
			continue
		}
		page := n.Page
		it.OnClick(func() { t.Navigate(page, 0) })
	}
}

// ---- bookkeeping --------------------------------------------------------

// pruneChromeState drops per-tab chrome state of closed tabs, lazily (the
// maps are small; the sweep runs only once they grow).
func pruneChromeState(s *AppState) {
	if len(thumbBitmaps) > 400 {
		live := tabIDSet(s)
		for k := range thumbBitmaps {
			if !live[k.tabID] {
				thumbDrop(k) // keeps thumbBytes in step
			}
		}
	}
	if len(thumbLists) > 64 {
		pruneByTabID(thumbLists, s)
		thumbMu.Lock()
		pruneByTabID(thumbsRequested, s)
		pruneByTabID(thumbGens, s)
		thumbMu.Unlock()
		pruneByTabID(thumbLastPage, s)
		pruneByTabScoped(outlineOpen, s)
	}
}

// tabIDSet returns the ids of the open tabs.
func tabIDSet(s *AppState) map[string]bool {
	out := make(map[string]bool, len(s.Tabs))
	for _, t := range s.Tabs {
		out[t.ID] = true
	}
	return out
}

// pruneByTabID deletes map entries keyed by a bare tab ID of closed tabs.
func pruneByTabID[T any](m map[string]T, s *AppState) {
	live := tabIDSet(s)
	for id := range m {
		if !live[id] {
			delete(m, id)
		}
	}
}

// pruneByTabScoped deletes map entries keyed "tabID|…" of closed tabs.
func pruneByTabScoped[T any](m map[string]T, s *AppState) {
	live := tabIDSet(s)
	for id := range m {
		tab, _, ok := strings.Cut(id, "|")
		if !ok || !live[tab] {
			delete(m, id)
		}
	}
}
