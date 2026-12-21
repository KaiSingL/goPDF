// pageedit.go owns PDF page-organization state, selection, actions,
// cache/index invalidation, native file-picker seams, and the delete /
// import dialogs (issue 14).
//
// # Threading and single-flight contract
//
//   - All methods on AppState and Tab run on the UI thread; facade
//     callbacks hop back through updateFromWorker and verify tab liveness
//     (tabByID + Doc pointer identity) before mutating any state.
//   - Tab.PageEdit.Busy enforces single-flight serialization so two
//     structural mutations cannot interleave, and also holds annotation
//     Undo/Redo off while a page mutation is mid-flight.
//   - Every successful structural page edit marks Tab.Dirty, refreshes
//     NumPages and Outline from the resynced Doc, invalidates page/thumb
//     caches (Reload + clearTabThumbState + resetViewerPage), drops the
//     stale search index/hits (re-running active open search), clears
//     text selection and OCR cache, clears annotation Undo/Redo stacks
//     (stale page indices or pre-rotation coordinates must never replay),
//     and clears navigation history on page-index shifts.
//   - Native file pickers run off-thread through replaceable package vars
//     (pickImportPDF, pickExtractDest); tests drive OpenImportDialog,
//     ImportPagesFrom, and ExtractPagesTo directly without OS dialogs.
package app

import (
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/gen2brain/go-fitz"
	"gopdf/internal/pdf"
)

// PageSelState tracks selected pages in the Thumbnails sidebar (0-based).
// Plain data only (state.go threading rules). When Selected is empty,
// page commands implicitly target Tab.CurPage.
type PageSelState struct {
	Selected  map[int]bool
	Anchor    int
	HasAnchor bool
}

// PageEditState tracks in-flight page-organization work on one tab.
type PageEditState struct {
	Busy bool
}

// ImportPosition selects where imported pages are inserted relative to the
// current page selection.
type ImportPosition int

const (
	ImportAfter  ImportPosition = iota // after the last selected page
	ImportBefore                       // before the first selected page
	ImportEnd                          // at the end of the document
)

// ImportDialogState holds the state of the Import Pages modal (UI thread).
type ImportDialogState struct {
	TabID     string
	SrcPath   string
	SrcCount  int
	RangeText string
	Position  ImportPosition
	Error     string
}

// Dialog seams: replaced by tests so headless runs never block on native
// OS file dialogs.
var (
	pickImportPDF = func() (string, error) {
		if window == nil {
			return "", nil
		}
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Title:   "Import Pages from PDF",
			Filters: []mygo.FileFilter{{Name: "PDF Documents", Extensions: []string{"pdf"}}},
		})
		if err != nil || len(paths) == 0 {
			return "", err
		}
		return paths[0], nil
	}

	pickExtractDest = func(defaultPath string) (string, error) {
		if window == nil {
			return "", nil
		}
		return mygo.Dialog.Save(mygo.SaveDialogOptions{
			Title:       "Extract Pages As",
			DefaultPath: defaultPath,
			Filters:     []mygo.FileFilter{{Name: "PDF Documents", Extensions: []string{"pdf"}}},
		})
	}
)

// ---- Page selection model -----------------------------------------------

// SelectedPages returns the sorted 0-based page indices targeted by page
// commands. When no explicit multi-selection is active, returns [CurPage].
func (t *Tab) SelectedPages() []int {
	if t == nil || t.NumPages <= 0 {
		return nil
	}
	if len(t.PageSel.Selected) == 0 {
		return []int{clampInt(t.CurPage, 0, t.NumPages-1)}
	}
	out := make([]int, 0, len(t.PageSel.Selected))
	for p := range t.PageSel.Selected {
		if p >= 0 && p < t.NumPages {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return []int{clampInt(t.CurPage, 0, t.NumPages-1)}
	}
	slices.Sort(out)
	return out
}

// HasMultiPageSelection reports whether 2 or more pages are explicitly
// selected in the sidebar.
func (t *Tab) HasMultiPageSelection() bool {
	return t != nil && len(t.PageSel.Selected) > 1
}

// IsPageSelected reports whether page p is part of the current selection.
func (t *Tab) IsPageSelected(p int) bool {
	if t == nil || p < 0 || p >= t.NumPages {
		return false
	}
	if len(t.PageSel.Selected) == 0 {
		return p == t.CurPage
	}
	return t.PageSel.Selected[p]
}

// ClearPageSelection clears explicit multi-selection so commands target
// CurPage again.
func (t *Tab) ClearPageSelection() {
	if t == nil {
		return
	}
	t.PageSel.Selected = nil
	t.PageSel.HasAnchor = false
}

// setPageSelection replaces the explicit selection with pages (0-based).
// A 0- or 1-page set clears explicit multi-selection to stay calm; a 2+
// page set stores them in Selected with Anchor at the first page.
func (t *Tab) setPageSelection(pages []int) {
	if t == nil {
		return
	}
	if len(pages) <= 1 {
		t.PageSel.Selected = nil
		if len(pages) == 1 {
			t.PageSel.Anchor = clampInt(pages[0], 0, max(0, t.NumPages-1))
			t.PageSel.HasAnchor = true
		} else {
			t.PageSel.HasAnchor = false
		}
		return
	}
	m := make(map[int]bool, len(pages))
	for _, p := range pages {
		if p >= 0 && p < t.NumPages {
			m[p] = true
		}
	}
	if len(m) <= 1 {
		t.PageSel.Selected = nil
		return
	}
	t.PageSel.Selected = m
	t.PageSel.Anchor = pages[0]
	t.PageSel.HasAnchor = true
}

// ClickThumbnail applies standard desktop selection semantics to page p:
//   - plain click: single-select p and navigate there
//   - Shift+click: select inclusive range from anchor (or CurPage) to p
//   - Cmd/Ctrl+click: toggle p in multi-selection (seeding with CurPage
//     first when no explicit multi-selection exists yet)
func (t *Tab) ClickThumbnail(p int, mods ui.Modifiers) {
	if t == nil || p < 0 || p >= t.NumPages {
		return
	}
	shift := mods&ui.Shift != 0
	toggle := mods&(ui.Cmd|ui.Ctrl) != 0
	switch {
	case shift:
		anchor := t.CurPage
		if t.PageSel.HasAnchor {
			anchor = clampInt(t.PageSel.Anchor, 0, t.NumPages-1)
		} else {
			t.PageSel.Anchor = anchor
			t.PageSel.HasAnchor = true
		}
		lo, hi := min(anchor, p), max(anchor, p)
		m := make(map[int]bool, hi-lo+1)
		for i := lo; i <= hi; i++ {
			m[i] = true
		}
		if len(m) <= 1 {
			t.PageSel.Selected = nil
		} else {
			t.PageSel.Selected = m
		}
		t.Navigate(p, 0)
	case toggle:
		if len(t.PageSel.Selected) == 0 {
			if p == t.CurPage {
				t.PageSel.Anchor = p
				t.PageSel.HasAnchor = true
				return
			}
			t.PageSel.Selected = map[int]bool{t.CurPage: true, p: true}
			t.PageSel.Anchor = p
			t.PageSel.HasAnchor = true
			t.Navigate(p, 0)
			return
		}
		if t.PageSel.Selected[p] {
			delete(t.PageSel.Selected, p)
			if len(t.PageSel.Selected) == 1 {
				for only := range t.PageSel.Selected {
					t.CurPage = only
				}
				t.PageSel.Selected = nil
			}
		} else {
			t.PageSel.Selected[p] = true
			t.Navigate(p, 0)
		}
		t.PageSel.Anchor = p
		t.PageSel.HasAnchor = true
	default:
		t.PageSel.Selected = nil
		t.PageSel.Anchor = p
		t.PageSel.HasAnchor = true
		t.Navigate(p, 0)
	}
}

// EnsureContextPage prepares selection for a right-click on thumbnail p:
// if p is already part of a multi-selection, keep the multi-selection;
// otherwise target p alone and navigate to it.
func (t *Tab) EnsureContextPage(p int) {
	if t == nil || p < 0 || p >= t.NumPages {
		return
	}
	if len(t.PageSel.Selected) > 1 && t.PageSel.Selected[p] {
		return
	}
	t.PageSel.Selected = nil
	t.PageSel.Anchor = p
	t.PageSel.HasAnchor = true
	t.Navigate(p, 0)
}

// ---- Guards & predicates ------------------------------------------------

func (t *Tab) pageEditReady() bool {
	return t != nil && t.Doc != nil && t.NumPages > 0 &&
		t.CanOrganizePages() && !t.PageEdit.Busy && !t.Annot.mutating
}

// CanDeleteSelectedPages reports whether the current selection can be
// deleted (at least one page must remain in the document).
func (t *Tab) CanDeleteSelectedPages() bool {
	if !t.pageEditReady() || t.NumPages <= 1 {
		return false
	}
	sel := t.SelectedPages()
	return len(sel) > 0 && len(sel) < t.NumPages
}

// CanMoveSelectedPagesUp reports whether moving the current selection up
// would change page order.
func (t *Tab) CanMoveSelectedPagesUp() bool {
	if !t.pageEditReady() || t.NumPages <= 1 {
		return false
	}
	sel := t.SelectedPages()
	if len(sel) == 0 || len(sel) >= t.NumPages {
		return false
	}
	target := max(0, sel[0]-1)
	return !pdf.IsNoopMove(t.NumPages, sel, target)
}

// CanMoveSelectedPagesDown reports whether moving the current selection
// down would change page order.
func (t *Tab) CanMoveSelectedPagesDown() bool {
	if !t.pageEditReady() || t.NumPages <= 1 {
		return false
	}
	sel := t.SelectedPages()
	if len(sel) == 0 || len(sel) >= t.NumPages {
		return false
	}
	target := min(t.NumPages, sel[len(sel)-1]+2)
	return !pdf.IsNoopMove(t.NumPages, sel, target)
}

// ---- Page organization actions ------------------------------------------

// OrganizePages reveals the left sidebar on the Thumbnails tab so page
// organization controls are immediately visible.
func (s *AppState) OrganizePages() {
	if activeDoc(s) == nil {
		return
	}
	s.SetSidebarTab(SidebarThumbnails)
}

// RotateSelectedPages rotates the selected pages (or CurPage) by delta
// degrees clockwise (+90 or -90) inside the PDF document itself.
func (s *AppState) RotateSelectedPages(t *Tab, delta int) {
	if !t.pageEditReady() || delta%90 != 0 || delta%360 == 0 {
		return
	}
	sel := t.SelectedPages()
	if len(sel) == 0 {
		return
	}
	t.PageEdit.Busy = true
	t.Doc.RotatePagesByAsync(sel, delta, s.pageEditDone(t, "rotate page", false, func(cur *Tab) {
		cur.setPageSelection(sel)
	}))
}

// InsertBlankPageBefore inserts a blank page matching the first selected
// page's size immediately before it, and selects the new page.
func (s *AppState) InsertBlankPageBefore(t *Tab) {
	if !t.pageEditReady() {
		return
	}
	sel := t.SelectedPages()
	ref := t.CurPage
	if len(sel) > 0 {
		ref = sel[0]
	}
	s.insertBlankAt(t, ref-1, ref)
}

// InsertBlankPageAfter inserts a blank page matching the last selected
// page's size immediately after it, and selects the new page.
func (s *AppState) InsertBlankPageAfter(t *Tab) {
	if !t.pageEditReady() {
		return
	}
	sel := t.SelectedPages()
	ref := t.CurPage
	if len(sel) > 0 {
		ref = sel[len(sel)-1]
	}
	s.insertBlankAt(t, ref, ref)
}

func (s *AppState) insertBlankAt(t *Tab, after, refPage int) {
	w, h := t.Doc.PageSize(refPage)
	if w <= 0 || h <= 0 {
		w, h = 612, 792
	}
	newIdx := after + 1
	t.PageEdit.Busy = true
	t.Doc.InsertBlankPageAsync(after, [2]float64{w, h}, s.pageEditDone(t, "insert blank page", true, func(cur *Tab) {
		cur.CurPage = newIdx
		cur.setPageSelection([]int{newIdx})
	}))
}

// RequestDeleteSelectedPages opens the destructive confirmation alert for
// deleting the currently selected pages.
func (s *AppState) RequestDeleteSelectedPages(t *Tab) {
	if !t.CanDeleteSelectedPages() {
		return
	}
	sel := t.SelectedPages()
	s.DeleteConfirmTabID = t.ID
	s.DeleteConfirmPages = append([]int(nil), sel...)
	s.ShowDeletePagesConfirm = true
}

// DeletePagesNow deletes pages from t without showing a dialog (called by
// the confirmation alert's destructive Delete button, and directly in
// headless tests that exercise the mutation itself).
func (s *AppState) DeletePagesNow(t *Tab, pages []int) {
	if !t.pageEditReady() || len(pages) == 0 || len(pages) >= t.NumPages {
		return
	}
	sorted := append([]int(nil), pages...)
	slices.Sort(sorted)
	firstDeleted := sorted[0]
	t.PageEdit.Busy = true
	t.Doc.DeletePagesAsync(sorted, s.pageEditDone(t, "delete pages", true, func(cur *Tab) {
		cur.ClearPageSelection()
		cur.CurPage = clampInt(firstDeleted, 0, max(0, cur.NumPages-1))
	}))
}

// MoveSelectedPagesUp moves the selected page(s) one slot toward the front
// of the document, preserving their selection so repeated clicks walk them
// smoothly.
func (s *AppState) MoveSelectedPagesUp(t *Tab) {
	if !t.CanMoveSelectedPagesUp() {
		return
	}
	sel := t.SelectedPages()
	target := max(0, sel[0]-1)
	s.movePagesTo(t, sel, target)
}

// MoveSelectedPagesDown moves the selected page(s) one slot toward the end
// of the document, preserving their selection.
func (s *AppState) MoveSelectedPagesDown(t *Tab) {
	if !t.CanMoveSelectedPagesDown() {
		return
	}
	sel := t.SelectedPages()
	target := min(t.NumPages, sel[len(sel)-1]+2)
	s.movePagesTo(t, sel, target)
}

func (s *AppState) movePagesTo(t *Tab, sel []int, insertBefore int) {
	if pdf.IsNoopMove(t.NumPages, sel, insertBefore) {
		return
	}
	beforeCount := 0
	for _, p := range sel {
		if p < insertBefore {
			beforeCount++
		}
	}
	newStart := insertBefore - beforeCount
	newSel := make([]int, len(sel))
	for i := range sel {
		newSel[i] = newStart + i
	}
	t.PageEdit.Busy = true
	t.Doc.MovePagesAsync(sel, insertBefore, s.pageEditDone(t, "reorder pages", true, func(cur *Tab) {
		cur.CurPage = newStart
		cur.setPageSelection(newSel)
	}))
}

// StartImportPages opens the native PDF picker off the UI thread, inspects
// the chosen source file's page count, and opens the Import Pages modal.
func (s *AppState) StartImportPages(t *Tab) {
	if !t.pageEditReady() {
		return
	}
	tabID := t.ID
	go func() {
		srcPath, err := pickImportPDF()
		if err != nil {
			log.Printf("gopdf: import picker: %v", err)
			return
		}
		if srcPath == "" {
			return // canceled
		}
		count, ierr := pdf.InspectPageCount(srcPath)
		updateFromWorker(func() {
			cur := s.tabByID(tabID)
			if cur == nil || !cur.pageEditReady() {
				return
			}
			s.openImportDialogWithCount(cur, srcPath, count, ierr)
		})
	}()
}

// OpenImportDialog inspects srcPath and opens the Import Pages modal for
// tab t. Exposed for headless tests that bypass the native file picker.
func (s *AppState) OpenImportDialog(t *Tab, srcPath string) error {
	if !t.pageEditReady() {
		return fmt.Errorf("tab cannot import pages")
	}
	count, err := pdf.InspectPageCount(srcPath)
	s.openImportDialogWithCount(t, srcPath, count, err)
	return err
}

func (s *AppState) openImportDialogWithCount(t *Tab, srcPath string, count int, err error) {
	if err != nil {
		if errors.Is(err, pdf.ErrNeedsPassword) {
			s.StatusNotice = fmt.Sprintf("%s: cannot import from a password-protected PDF", filepath.Base(srcPath))
		} else {
			s.StatusNotice = fmt.Sprintf("%s: cannot inspect PDF: %v", filepath.Base(srcPath), err)
		}
		return
	}
	if count <= 0 {
		s.StatusNotice = fmt.Sprintf("%s: source PDF has no pages", filepath.Base(srcPath))
		return
	}
	s.ImportDialog = ImportDialogState{
		TabID:     t.ID,
		SrcPath:   srcPath,
		SrcCount:  count,
		RangeText: "",
		Position:  ImportAfter,
		Error:     "",
	}
	s.ShowImportPages = true
}

// ImportPagesFrom grafts srcPages (0-based; nil imports all pages) from
// srcPath into t after page index after (-1 inserts at the front).
func (s *AppState) ImportPagesFrom(t *Tab, srcPath string, srcPages []int, after int) {
	if !t.pageEditReady() {
		return
	}
	beforeCount := t.NumPages
	insertAt := after + 1
	t.PageEdit.Busy = true
	t.Doc.GraftPagesAsync(srcPath, srcPages, after, s.pageEditDone(t, "import pages", true, func(cur *Tab) {
		added := cur.NumPages - beforeCount
		if added <= 0 {
			return
		}
		sel := make([]int, added)
		for i := 0; i < added; i++ {
			sel[i] = insertAt + i
		}
		cur.CurPage = insertAt
		cur.setPageSelection(sel)
	}))
}

// StartExtractPages opens the native Save dialog off the UI thread and
// extracts the selected pages (or CurPage) into a new PDF.
func (s *AppState) StartExtractPages(t *Tab) {
	if t == nil || t.Doc == nil || t.NumPages <= 0 || !t.CanExtractPages() || t.PageEdit.Busy {
		return
	}
	pages := t.SelectedPages()
	if len(pages) == 0 {
		return
	}
	tabID := t.ID
	suggest := defaultExtractPath(t.Path, pages)
	go func() {
		outPath, err := pickExtractDest(suggest)
		if err != nil {
			log.Printf("gopdf: extract picker: %v", err)
			return
		}
		if outPath == "" {
			return // canceled
		}
		updateFromWorker(func() {
			cur := s.tabByID(tabID)
			if cur == nil || cur.Doc == nil {
				return
			}
			if cur.PageEdit.Busy {
				s.StatusNotice = fmt.Sprintf("%s: wait for the current page edit to finish before extracting", filepath.Base(cur.Path))
				return
			}
			s.ExtractPagesTo(cur, pages, outPath)
		})
	}()
}

// ExtractPagesTo writes pages (0-based) of t into a new PDF at outPath.
// Does not mutate t or set Tab.Dirty. Exposed for headless tests.
func (s *AppState) ExtractPagesTo(t *Tab, pages []int, outPath string) {
	if t == nil || t.Doc == nil || !t.CanExtractPages() || len(pages) == 0 {
		return
	}
	if t.PageEdit.Busy {
		s.StatusNotice = fmt.Sprintf("%s: wait for the current page edit to finish before extracting", filepath.Base(t.Path))
		return
	}
	tabID, doc, count := t.ID, t.Doc, len(pages)
	t.Doc.ExtractPagesAsync(pages, outPath, fitz.SaveOptions{}, func(err error) {
		updateFromWorker(func() {
			cur := s.tabByID(tabID)
			if cur == nil || cur.Doc != doc {
				return
			}
			if err != nil {
				s.StatusNotice = fmt.Sprintf("%s: extract pages: %v", filepath.Base(cur.Path), err)
				return
			}
			noun := "pages"
			if count == 1 {
				noun = "page"
			}
			s.StatusNotice = fmt.Sprintf("Extracted %d %s to %s", count, noun, filepath.Base(outPath))
			if window != nil {
				window.Invalidate()
			}
		})
	})
}

func defaultExtractPath(srcPath string, pages []int) string {
	dir := filepath.Dir(srcPath)
	ext := filepath.Ext(srcPath)
	base := strings.TrimSuffix(filepath.Base(srcPath), ext)
	if ext == "" {
		ext = ".pdf"
	}
	if len(pages) == 1 {
		return filepath.Join(dir, fmt.Sprintf("%s-page-%d%s", base, pages[0]+1, ext))
	}
	return filepath.Join(dir, fmt.Sprintf("%s-pages%s", base, ext))
}

// ---- Shared completion & cache invalidation -----------------------------

// pageEditDone returns the worker callback for a page-structure mutation.
// On success it refreshes NumPages and Outline, clears stale caches/index/
// selection/OCR/annot-undo (and history when indices shifted), marks Dirty,
// and triggers a fresh render.
func (s *AppState) pageEditDone(t *Tab, what string, clearHistory bool, onSuccess func(cur *Tab)) func(err error) {
	tabID, doc := t.ID, t.Doc
	return func(err error) {
		updateFromWorker(func() {
			cur := s.tabByID(tabID)
			if cur == nil || cur.Doc != doc {
				return // stale: tab closed mid-operation
			}
			cur.PageEdit.Busy = false
			if err != nil {
				if errors.Is(err, pdf.ErrResyncFailed) {
					cur.NumPages = cur.Doc.NumPages()
					cur.Outline = cur.Doc.Outline()
					cur.CurPage = clampInt(cur.CurPage, 0, max(0, cur.NumPages-1))
					cur.Dirty = true
					cur.Reload()
					clearTabThumbState(cur.ID)
					resetViewerPage(cur.ID)
					s.StatusNotice = fmt.Sprintf("%s: %s applied, but page state could not refresh; save and reopen",
						filepath.Base(cur.Path), what)
				} else {
					s.StatusNotice = fmt.Sprintf("%s: %s: %v", filepath.Base(cur.Path), what, err)
				}
				return
			}

			isActive := s.Active() == cur
			cur.NumPages = cur.Doc.NumPages()
			cur.Outline = cur.Doc.Outline()
			if onSuccess != nil {
				onSuccess(cur)
			}
			cur.CurPage = clampInt(cur.CurPage, 0, max(0, cur.NumPages-1))
			cur.Dirty = true
			if isActive {
				s.StatusNotice = ""
				s.ShowGoTo = false
			}

			// Clear annotation undo/redo and transient overlays: page
			// index shifts or /Rotate changes invalidate stored page
			// numbers and page-space coordinates.
			cur.Annot.Undo = nil
			cur.Annot.Redo = nil
			cur.Annot.SelOpen = false
			cur.Annot.SelID = 0
			cur.Annot.SelPage = 0
			cur.Annot.SelType = ""
			cur.Annot.SelText = ""
			cur.Annot.NoteOpen = false
			cur.Annot.NoteDraft = ""
			cur.Annot.FreeTextOpen = false
			cur.Annot.FreeTextDraft = ""
			cur.Annot.SquareDrag = false
			cur.Annot.FreeTextDrag = false

			// Drop text selection and page-keyed OCR state (bumping gen
			// invalidates any OCR job still in flight).
			cur.ClearSelection()
			cur.OCR = OCRState{gen: cur.OCR.gen + 1}

			// Drop stale text index and search hits; only re-run search
			// when this tab is still active and Find is open, so a
			// background tab never strands Search.Running=true behind
			// RunSearch's active-tab check.
			cur.SetIndex(nil)
			cur.Search.Hits = nil
			cur.Search.Current = -1
			cur.Search.Running = false
			if isActive && s.ShowSearchPanel && cur.Search.Query != "" {
				s.RunSearch(cur)
			} else {
				cur.Search.Query = ""
				if q := searchQueries[cur.ID]; q != nil {
					*q = ""
				}
			}

			if clearHistory {
				cur.History = nil
				cur.Future = nil
			}

			// Invalidate rendered page bitmaps, thumbnails, and viewer
			// scroll alignment so the new structure paints immediately.
			cur.Reload()
			clearTabThumbState(cur.ID)
			resetViewerPage(cur.ID)
			if window != nil {
				window.Invalidate()
			}
		})
	}
}

// ---- Page-range parser --------------------------------------------------

// parsePageRanges parses a 1-based page specification like "1-3, 5, 7-8"
// against a document of maxPages pages, returning 0-based page indices.
// An empty string or "all" (case-insensitive) returns (nil, nil) meaning
// all pages.
func parsePageRanges(spec string, maxPages int) ([]int, error) {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" || strings.EqualFold(trimmed, "all") {
		return nil, nil
	}
	if maxPages <= 0 {
		return nil, fmt.Errorf("source document has no pages")
	}
	parts := strings.Split(trimmed, ",")
	var out []int
	for _, raw := range parts {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			return nil, fmt.Errorf("empty entry in page range")
		}
		if aStr, bStr, isRange := strings.Cut(tok, "-"); isRange {
			a, errA := strconv.Atoi(strings.TrimSpace(aStr))
			b, errB := strconv.Atoi(strings.TrimSpace(bStr))
			if errA != nil || errB != nil || a < 1 || b < 1 {
				return nil, fmt.Errorf("invalid page range %q", tok)
			}
			if a > b {
				return nil, fmt.Errorf("range %q is backwards (start must not exceed end)", tok)
			}
			if b > maxPages {
				return nil, fmt.Errorf("page %d exceeds source page count (%d)", b, maxPages)
			}
			for p := a; p <= b; p++ {
				out = append(out, p-1)
			}
			continue
		}
		p, err := strconv.Atoi(tok)
		if err != nil || p < 1 {
			return nil, fmt.Errorf("invalid page number %q", tok)
		}
		if p > maxPages {
			return nil, fmt.Errorf("page %d exceeds source page count (%d)", p, maxPages)
		}
		out = append(out, p-1)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("specify at least one page")
	}
	return out, nil
}

// formatPageList summarizes 0-based page indices as 1-based text, e.g.
// "2, 4, 5" (capped for very large selections).
func formatPageList(pages []int) string {
	if len(pages) == 0 {
		return ""
	}
	const maxShown = 6
	n := min(len(pages), maxShown)
	parts := make([]string, n)
	for i := 0; i < n; i++ {
		parts[i] = strconv.Itoa(pages[i] + 1)
	}
	if len(pages) > maxShown {
		return strings.Join(parts, ", ") + fmt.Sprintf(", and %d more", len(pages)-maxShown)
	}
	return strings.Join(parts, ", ")
}

// ---- Overlays -----------------------------------------------------------

// deletePagesConfirmOverlay shows a destructive confirmation alert before
// removing pages. Cancel is the default button; Delete is marked
// Destructive so Enter cannot accidentally delete pages.
func deletePagesConfirmOverlay(c *ui.Context, s *AppState) {
	if !s.ShowDeletePagesConfirm {
		return
	}
	tab := s.tabByID(s.DeleteConfirmTabID)
	if tab == nil || !tab.pageEditReady() || len(s.DeleteConfirmPages) == 0 || len(s.DeleteConfirmPages) >= tab.NumPages {
		s.ShowDeletePagesConfirm = false
		s.DeleteConfirmPages = nil
		return
	}
	var title string
	if len(s.DeleteConfirmPages) == 1 {
		title = fmt.Sprintf("Delete page %d?", s.DeleteConfirmPages[0]+1)
	} else {
		title = fmt.Sprintf("Delete %d selected pages (%s)?",
			len(s.DeleteConfirmPages), formatPageList(s.DeleteConfirmPages))
	}
	body := "This removes the selected page(s) from the document and clears annotation undo history. You can still close without saving to discard changes."
	switch ui.AlertDialogWith(c, &s.ShowDeletePagesConfirm, title, body,
		ui.AlertButton{Label: "Cancel"},
		ui.AlertButton{Label: "Delete", Destructive: true},
	) {
	case 1:
		pages := append([]int(nil), s.DeleteConfirmPages...)
		s.DeleteConfirmPages = nil
		s.DeletePagesNow(tab, pages)
	case 0, ui.AlertDismissed:
		s.DeleteConfirmPages = nil
	}
}

// importPagesOverlay renders the Import Pages modal when s.ShowImportPages
// is true: shows the source filename and page count, a page-range input,
// and insertion-position choices.
func importPagesOverlay(c *ui.Context, s *AppState) {
	if !s.ShowImportPages {
		return
	}
	tab := s.tabByID(s.ImportDialog.TabID)
	if tab == nil || !tab.pageEditReady() {
		s.ShowImportPages = false
		return
	}
	ui.Modal(c, &s.ShowImportPages, func() { importPagesPanel(c, s, tab) })
}

func importPagesPanel(c *ui.Context, s *AppState, tab *Tab) {
	th := c.Theme()
	dlg := &s.ImportDialog
	sel := tab.SelectedPages()
	firstSel, lastSel := tab.CurPage, tab.CurPage
	if len(sel) > 0 {
		firstSel, lastSel = sel[0], sel[len(sel)-1]
	}

	commit := func() {
		pages, err := parsePageRanges(dlg.RangeText, dlg.SrcCount)
		if err != nil {
			dlg.Error = err.Error()
			return
		}
		var after int
		switch dlg.Position {
		case ImportBefore:
			after = firstSel - 1
		case ImportEnd:
			after = tab.NumPages - 1
		default:
			after = lastSel
		}
		srcPath := dlg.SrcPath
		s.ShowImportPages = false
		dlg.Error = ""
		s.ImportPagesFrom(tab, srcPath, pages, after)
	}

	pageNoun := "pages"
	if dlg.SrcCount == 1 {
		pageNoun = "page"
	}

	ui.Column(c).Width(420).Gap(th.Space(2)).Children(func() {
		ui.Text(c, "Import Pages").Bold().FontSize(th.FontSize * 1.15)
		ui.Textf(c, "%s (%d %s)", filepath.Base(dlg.SrcPath), dlg.SrcCount, pageNoun).
			TextColor(th.TextMuted).FontSize(12).SingleLine()
		ui.Divider(c)

		ui.Column(c).FillWidth().Gap(th.Space(1)).Children(func() {
			ui.Text(c, "Pages to import").FontSize(12).TextColor(th.TextMuted)
			c.Key("import-pages-range")
			in := ui.TextInput(c, &dlg.RangeText).
				Label("Pages to import").
				Placeholder(fmt.Sprintf("All (1-%d), or e.g. 1-3, 5", dlg.SrcCount)).
				AutoFocus()
			in.OnChange(func() { dlg.Error = "" })
			if in.Submitted() {
				commit()
			}
			if dlg.Error != "" {
				ui.Text(c, dlg.Error).FontSize(12).TextColor(th.Danger)
			}
		})

		ui.Column(c).FillWidth().Gap(th.Space(1)).Children(func() {
			ui.Text(c, "Insert position").FontSize(12).TextColor(th.TextMuted)
			ui.Row(c).FillWidth().Gap(th.Space(1)).Children(func() {
				posBtn := func(pos ImportPosition, label string) {
					b := ui.Button(c, label).Grow(1)
					if dlg.Position == pos {
						b.Background(accentTint(th)).TextColor(accentTintText(th))
					}
					b.OnClick(func() { dlg.Position = pos })
				}
				posBtn(ImportAfter, fmt.Sprintf("After page %d", lastSel+1))
				posBtn(ImportBefore, fmt.Sprintf("Before page %d", firstSel+1))
				posBtn(ImportEnd, "At end")
			})
		})

		ui.Row(c).FillWidth().Justify(ui.End).Gap(th.Space(1.5)).Children(func() {
			if ui.Button(c, "Cancel").Clicked() {
				s.ShowImportPages = false
				dlg.Error = ""
			}
			if ui.PrimaryButton(c, "Import").Clicked() {
				commit()
			}
		})
	})
}
