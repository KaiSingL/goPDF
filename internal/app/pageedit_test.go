// pageedit_test.go exercises Issue 14's PDF page organization UI end to end
// through ui.NewTester against real MuPDF documents and reopen oracles:
// range parsing, thumbnail selection (single/Shift/Cmd/Escape), sidebar
// action strip, right-click context menu, destructive delete confirmation,
// import modal, extract export, page reorder, full cache/search/OCR/undo
// invalidation, permission gating, stale-callback safety on tab close, and
// cross-surface menu/palette parity.
package app

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/gen2brain/go-fitz"
	"gopdf/internal/pdf"
)

// waitPageEdit pumps Tester frames until cond returns true or times out.
func waitPageEdit(t *testing.T, tt *ui.Tester, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	tt.Frame()
	if !cond() {
		t.Fatalf("timed out waiting for %s", what)
	}
}

// reopenPageTexts opens path independently with pdf.Open, builds its text
// index, and returns page count, page sizes, and extracted text per page.
func reopenPageTexts(t *testing.T, path string) (int, [][2]float64, []string) {
	t.Helper()
	d, err := pdf.Open(path)
	if err != nil {
		t.Fatalf("reopen %s: %v", path, err)
	}
	t.Cleanup(d.Close)
	n := d.NumPages()
	sizes := make([][2]float64, n)
	for i := 0; i < n; i++ {
		w, h := d.PageSize(i)
		sizes[i] = [2]float64{w, h}
	}
	type ixReply struct {
		ix  *pdf.Index
		err error
	}
	ch := make(chan ixReply, 1)
	d.IndexAsync(func(ix *pdf.Index, err error) { ch <- ixReply{ix, err} })
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("reopen index: %v", r.err)
		}
		texts := make([]string, n)
		for i := 0; i < n; i++ {
			texts[i] = strings.TrimSpace(r.ix.PageText(i))
		}
		return n, sizes, texts
	case <-time.After(10 * time.Second):
		t.Fatal("reopen index timed out")
		return 0, nil, nil
	}
}

func TestParsePageRanges(t *testing.T) {
	cases := []struct {
		spec string
		max  int
		want []int
		err  bool
	}{
		{"", 5, nil, false},
		{"   ", 5, nil, false},
		{"all", 5, nil, false},
		{"ALL", 5, nil, false},
		{"3", 5, []int{2}, false},
		{"1, 3, 5", 5, []int{0, 2, 4}, false},
		{"2-4", 5, []int{1, 2, 3}, false},
		{"4, 1-2, 5-5", 5, []int{3, 0, 1, 4}, false},
		{"0", 5, nil, true},
		{"6", 5, nil, true},
		{"4-2", 5, nil, true},
		{"2-6", 5, nil, true},
		{"abc", 5, nil, true},
		{"1,,2", 5, nil, true},
	}
	for _, tc := range cases {
		got, err := parsePageRanges(tc.spec, tc.max)
		if tc.err {
			if err == nil {
				t.Errorf("parsePageRanges(%q, %d) = %v, want error", tc.spec, tc.max, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("parsePageRanges(%q, %d) unexpected error: %v", tc.spec, tc.max, err)
			continue
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("parsePageRanges(%q, %d) = %v, want %v", tc.spec, tc.max, got, tc.want)
		}
	}
}

func TestThumbnailSelectionSingleShiftCmdAndEscape(t *testing.T) {
	s := reproState(t, 5)
	tab := s.Active()
	tt := ui.NewTester(s.View, 1200, 800)
	tt.Frame()

	// Plain click selects page 2 (0-based 1).
	if err := tt.Click("Page 2"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tab.CurPage != 1 || !slices.Equal(tab.SelectedPages(), []int{1}) || tab.HasMultiPageSelection() {
		t.Fatalf("after plain click Page 2: cur=%d sel=%v multi=%v",
			tab.CurPage, tab.SelectedPages(), tab.HasMultiPageSelection())
	}

	// Shift+click Page 4 selects contiguous range [1, 2, 3].
	if err := tt.ClickWith(ui.Shift, "Page 4"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !slices.Equal(tab.SelectedPages(), []int{1, 2, 3}) || !tab.HasMultiPageSelection() {
		t.Fatalf("after Shift+click Page 4: sel=%v multi=%v",
			tab.SelectedPages(), tab.HasMultiPageSelection())
	}
	if !tt.HasText("3 pages selected") {
		t.Fatalf("missing multi-selection bar; texts %q", tt.Texts())
	}

	// Cmd/Ctrl+click Page 2 toggles it out of the selection -> [2, 3].
	if err := tt.ClickWith(ui.Cmd, "Page 2"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !slices.Equal(tab.SelectedPages(), []int{2, 3}) {
		t.Fatalf("after Cmd+click Page 2: sel=%v, want [2 3]", tab.SelectedPages())
	}

	// Escape clears multi-selection cleanly.
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if tab.HasMultiPageSelection() {
		t.Fatalf("Escape did not clear multi-selection: %v", tab.PageSel.Selected)
	}
}

func TestPageRotateViaSidebarAndReopenOracle(t *testing.T) {
	s := reproState(t, 3)
	tab := s.Active()
	tt := ui.NewTester(s.View, 1200, 800)
	tt.Frame()

	if err := tt.Click("Page 2"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()

	// Rotate page 2 clockwise via sidebar action strip.
	if err := tt.Click("Rotate page clockwise"); err != nil {
		t.Fatal(err)
	}
	waitPageEdit(t, tt, "rotate page 2 CW", func() bool {
		return tab.Dirty && !tab.PageEdit.Busy
	})

	// Document page 1 swapped to landscape 792x612; view rotation stayed 0.
	if tab.Rotate != 0 {
		t.Fatalf("page rotate altered view Tab.Rotate to %d", tab.Rotate)
	}
	if w, h := tab.Doc.PageSize(1); w != 792 || h != 612 {
		t.Fatalf("page 1 size after CW rotate = %gx%g, want 792x612", w, h)
	}
	if w, h := tab.Doc.PageSize(0); w != 612 || h != 792 {
		t.Fatalf("page 0 unexpectedly changed size: %gx%g", w, h)
	}

	// Save As to temp dir and verify via reopen oracle.
	out := filepath.Join(t.TempDir(), "rotated.pdf")
	s.saveTabAs(tab, out)
	waitPageEdit(t, tt, "save rotated", func() bool { return !tab.Dirty })

	n, sizes, texts := reopenPageTexts(t, out)
	if n != 3 {
		t.Fatalf("reopened pages = %d, want 3", n)
	}
	if sizes[1] != [2]float64{792, 612} {
		t.Fatalf("reopened page 1 size = %v, want [792 612]", sizes[1])
	}
	if !strings.Contains(texts[1], "page-2") {
		t.Fatalf("reopened page 1 text = %q, want page-2", texts[1])
	}

	// Rotate counterclockwise restores 612x792.
	if err := tt.Click("Rotate page counterclockwise"); err != nil {
		t.Fatal(err)
	}
	waitPageEdit(t, tt, "rotate page 2 CCW", func() bool {
		return tab.Dirty && !tab.PageEdit.Busy
	})
	if w, h := tab.Doc.PageSize(1); w != 612 || h != 792 {
		t.Fatalf("page 1 size after CCW rotate = %gx%g, want 612x792", w, h)
	}
}

func TestPageInsertBlankBeforeAndAfter(t *testing.T) {
	s := reproState(t, 2)
	tab := s.Active()
	tt := ui.NewTester(s.View, 1200, 800)
	tt.Frame()

	// Insert blank page after page 1 via sidebar button.
	if err := tt.Click("Insert blank page"); err != nil {
		t.Fatal(err)
	}
	waitPageEdit(t, tt, "insert blank after", func() bool {
		return tab.NumPages == 3 && !tab.PageEdit.Busy
	})
	if tab.CurPage != 1 || !tab.Dirty {
		t.Fatalf("after insert blank after: cur=%d dirty=%v", tab.CurPage, tab.Dirty)
	}

	// Right-click Page 1 and choose Insert Blank Page Before.
	if err := tt.RightClick("Page 1"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("Insert Blank Page Before"); err != nil {
		t.Fatal(err)
	}
	waitPageEdit(t, tt, "insert blank before", func() bool {
		return tab.NumPages == 4 && !tab.PageEdit.Busy
	})
	if tab.CurPage != 0 {
		t.Fatalf("after insert blank before page 1: cur=%d, want 0", tab.CurPage)
	}

	out := filepath.Join(t.TempDir(), "with-blanks.pdf")
	s.saveTabAs(tab, out)
	waitPageEdit(t, tt, "save with blanks", func() bool { return !tab.Dirty })

	n, sizes, texts := reopenPageTexts(t, out)
	if n != 4 {
		t.Fatalf("reopened pages = %d, want 4", n)
	}
	if texts[0] != "" || !strings.Contains(texts[1], "page-1") || texts[2] != "" || !strings.Contains(texts[3], "page-2") {
		t.Fatalf("reopened texts = %q, want ['', 'page-1', '', 'page-2']", texts)
	}
	if sizes[0] != [2]float64{612, 792} {
		t.Fatalf("blank page size = %v, want Letter 612x792", sizes[0])
	}
}

func TestPageDeleteWithConfirmCancelAndLastPageGuard(t *testing.T) {
	s := reproState(t, 3)
	tab := s.Active()
	tt := ui.NewTester(s.View, 1200, 800)
	tt.Frame()

	// Select pages 2 and 3.
	if err := tt.Click("Page 2"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ClickWith(ui.Shift, "Page 3"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()

	// Click Delete -> confirmation dialog appears; Cancel keeps pages intact.
	if err := tt.Click("Delete page"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !s.ShowDeletePagesConfirm || !tt.HasText("Delete 2 selected pages (2, 3)?") {
		t.Fatalf("delete confirm dialog missing; show=%v texts=%q", s.ShowDeletePagesConfirm, tt.Texts())
	}
	if err := tt.Click("Cancel"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if s.ShowDeletePagesConfirm || tab.NumPages != 3 || tab.Dirty {
		t.Fatalf("Cancel mutated state: show=%v pages=%d dirty=%v",
			s.ShowDeletePagesConfirm, tab.NumPages, tab.Dirty)
	}

	// Click Delete again -> confirm with destructive Delete button.
	if err := tt.Click("Delete page"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Delete"); err != nil {
		t.Fatal(err)
	}
	waitPageEdit(t, tt, "delete pages 2 and 3", func() bool {
		return tab.NumPages == 1 && !tab.PageEdit.Busy
	})
	if tab.CurPage != 0 || !tab.Dirty {
		t.Fatalf("after delete: cur=%d dirty=%v", tab.CurPage, tab.Dirty)
	}

	// Cannot delete the last remaining page.
	if tab.CanDeleteSelectedPages() {
		t.Fatal("CanDeleteSelectedPages returned true on 1-page document")
	}
	s.RequestDeleteSelectedPages(tab)
	if s.ShowDeletePagesConfirm {
		t.Fatal("RequestDeleteSelectedPages opened confirm on 1-page document")
	}

	out := filepath.Join(t.TempDir(), "after-delete.pdf")
	s.saveTabAs(tab, out)
	waitPageEdit(t, tt, "save after delete", func() bool { return !tab.Dirty })
	n, _, texts := reopenPageTexts(t, out)
	if n != 1 || !strings.Contains(texts[0], "page-1") {
		t.Fatalf("reopened after delete: n=%d texts=%q", n, texts)
	}
}

func TestPageImportModalRangeAndPosition(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "source.pdf")
	if err := os.WriteFile(srcPath, minimalPDF([]string{"src-1", "src-2", "src-3"}), 0o644); err != nil {
		t.Fatal(err)
	}

	s := reproState(t, 2)
	tab := s.Active()
	tt := ui.NewTester(s.View, 1200, 800)
	tt.Frame()

	// Open the Import Pages modal through the headless-testable seam.
	if err := s.OpenImportDialog(tab, srcPath); err != nil {
		t.Fatalf("OpenImportDialog: %v", err)
	}
	tt.Frame()
	if !s.ShowImportPages || !tt.HasText("source.pdf (3 pages)") {
		t.Fatalf("import modal missing source summary; show=%v texts=%q", s.ShowImportPages, tt.Texts())
	}

	// Invalid range shows inline error and keeps modal open.
	s.ImportDialog.RangeText = "99"
	tt.Frame()
	if err := tt.Click("Import"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !s.ShowImportPages || s.ImportDialog.Error == "" {
		t.Fatalf("invalid range did not report error: show=%v err=%q", s.ShowImportPages, s.ImportDialog.Error)
	}

	// Valid range "3, 1" inserted Before page 1 -> [src-3, src-1, page-1, page-2].
	s.ImportDialog.RangeText = "3, 1"
	tt.Frame()
	if err := tt.Click("Before page 1"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Import"); err != nil {
		t.Fatal(err)
	}
	waitPageEdit(t, tt, "import pages", func() bool {
		return tab.NumPages == 4 && !tab.PageEdit.Busy
	})
	if s.ShowImportPages || tab.CurPage != 0 || !slices.Equal(tab.SelectedPages(), []int{0, 1}) {
		t.Fatalf("after import: modal=%v cur=%d sel=%v", s.ShowImportPages, tab.CurPage, tab.SelectedPages())
	}

	out := filepath.Join(dir, "imported.pdf")
	s.saveTabAs(tab, out)
	waitPageEdit(t, tt, "save imported", func() bool { return !tab.Dirty })
	n, _, texts := reopenPageTexts(t, out)
	want := []string{"src-3", "src-1", "page-1", "page-2"}
	if n != len(want) {
		t.Fatalf("reopened imported pages = %d, want %d", n, len(want))
	}
	for i, w := range want {
		if !strings.Contains(texts[i], w) {
			t.Errorf("imported page %d = %q, want %q", i, texts[i], w)
		}
	}
}

func TestPageExtractToNewPDFDoesNotDirty(t *testing.T) {
	s := reproState(t, 3)
	tab := s.Active()
	tt := ui.NewTester(s.View, 1200, 800)
	tt.Frame()

	out := filepath.Join(t.TempDir(), "subset.pdf")
	s.ExtractPagesTo(tab, []int{2, 0}, out)
	waitPageEdit(t, tt, "extract notice", func() bool {
		return strings.Contains(s.StatusNotice, "Extracted 2 pages to subset.pdf")
	})
	if tab.Dirty {
		t.Fatal("extracting pages marked the source document dirty")
	}

	n, _, texts := reopenPageTexts(t, out)
	if n != 2 || !strings.Contains(texts[0], "page-3") || !strings.Contains(texts[1], "page-1") {
		t.Fatalf("reopened extracted file: n=%d texts=%q", n, texts)
	}
}

func TestPageMoveUpAndDownViaContextMenu(t *testing.T) {
	s := reproState(t, 3)
	tab := s.Active()
	tt := ui.NewTester(s.View, 1200, 800)
	tt.Frame()

	// Right-click Page 3 and move it up -> [page-1, page-3, page-2].
	if err := tt.RightClick("Page 3"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("Move Page Up"); err != nil {
		t.Fatal(err)
	}
	waitPageEdit(t, tt, "move page 3 up", func() bool {
		return tab.Dirty && !tab.PageEdit.Busy && tab.CurPage == 1
	})

	out := filepath.Join(t.TempDir(), "moved.pdf")
	s.saveTabAs(tab, out)
	waitPageEdit(t, tt, "save moved", func() bool { return !tab.Dirty })
	_, _, texts := reopenPageTexts(t, out)
	if !strings.Contains(texts[0], "page-1") || !strings.Contains(texts[1], "page-3") || !strings.Contains(texts[2], "page-2") {
		t.Fatalf("after Move Up: texts=%q, want [page-1 page-3 page-2]", texts)
	}

	// Move it back down via sidebar button -> [page-1, page-2, page-3].
	if err := tt.Click("Move page down"); err != nil {
		t.Fatal(err)
	}
	waitPageEdit(t, tt, "move page down", func() bool {
		return tab.Dirty && !tab.PageEdit.Busy && tab.CurPage == 2
	})
	out2 := filepath.Join(t.TempDir(), "moved-back.pdf")
	s.saveTabAs(tab, out2)
	waitPageEdit(t, tt, "save moved back", func() bool { return !tab.Dirty })
	_, _, texts2 := reopenPageTexts(t, out2)
	if !strings.Contains(texts2[0], "page-1") || !strings.Contains(texts2[1], "page-2") || !strings.Contains(texts2[2], "page-3") {
		t.Fatalf("after Move Down: texts=%q, want [page-1 page-2 page-3]", texts2)
	}
}

func TestPageEditInvalidatesCachesSearchOCRAndAnnotUndo(t *testing.T) {
	s := reproState(t, 2)
	tab := s.Active()
	tt := ui.NewTester(s.View, 1200, 800)
	tt.Frame()

	// Seed every per-tab state that must invalidate on structural page edit.
	tab.Annot.Undo = []undoEntry{{op: opAdded, page: 0, id: 10}}
	tab.Annot.Redo = []undoEntry{{op: opDeleted, page: 1, id: 11}}
	tab.Sel.Active = true
	tab.Sel.Text = "stale selection"
	tab.OCR = OCRState{Phase: OCRDone, Page: 0, Text: "old ocr text", gen: 3}
	s.ShowSearchPanel = true
	runSearch(s, tab, "page-2")
	waitPageEdit(t, tt, "initial search", func() bool {
		return !tab.Search.Running && len(tab.Search.Hits) == 1 && tab.Search.Hits[0].Page == 1
	})
	// Navigate back to page 0 and plant a sentinel history entry so we can
	// verify pre-edit history is cleared (re-search itself legitimately
	// records a fresh jump to the updated hit).
	tab.Navigate(0, 0)
	tab.History = []HistoryEntry{{Page: 1, OffsetY: 777}}
	tab.Future = []HistoryEntry{{Page: 0, OffsetY: 888}}
	genBefore := tab.ReloadGen

	// Insert a blank page after page 0: old "page-2" shifts from page 1 to page 2!
	s.InsertBlankPageAfter(tab)
	waitPageEdit(t, tt, "insert blank and re-search", func() bool {
		return tab.NumPages == 3 && !tab.PageEdit.Busy &&
			!tab.Search.Running && len(tab.Search.Hits) == 1 && tab.Search.Hits[0].Page == 2
	})

	if len(tab.Annot.Undo) != 0 || len(tab.Annot.Redo) != 0 {
		t.Errorf("annot undo/redo not cleared: undo=%d redo=%d", len(tab.Annot.Undo), len(tab.Annot.Redo))
	}
	if tab.Sel.Active {
		t.Error("text selection not cleared on page edit")
	}
	if tab.OCR.Phase != OCREmpty || tab.OCR.gen <= 3 {
		t.Errorf("OCR state not invalidated: %+v", tab.OCR)
	}
	for _, h := range tab.History {
		if h.OffsetY == 777 {
			t.Errorf("stale pre-edit history entry survived: %+v", tab.History)
		}
	}
	if len(tab.Future) != 0 {
		t.Errorf("navigation future not cleared: %+v", tab.Future)
	}
	if tab.ReloadGen <= genBefore {
		t.Errorf("ReloadGen did not bump: %d <= %d", tab.ReloadGen, genBefore)
	}

	// With search panel closed, a structural edit clears History completely
	// and drops the committed search query so stale "No results" never lingers.
	s.ShowSearchPanel = false
	tab.History = []HistoryEntry{{Page: 0, OffsetY: 999}}
	s.InsertBlankPageAfter(tab)
	waitPageEdit(t, tt, "second insert without search panel", func() bool {
		return tab.NumPages == 4 && !tab.PageEdit.Busy
	})
	if len(tab.History) != 0 || tab.Search.Query != "" {
		t.Errorf("with search closed: history=%+v query=%q", tab.History, tab.Search.Query)
	}
}

func TestPageEditPermissionGating(t *testing.T) {
	s := reproState(t, 2)
	tab := s.Active()
	tt := ui.NewTester(s.View, 1200, 800)

	// Deny Edit and Assemble while keeping Copy: page edits blocked, extract allowed.
	tab.Permissions.Edit = false
	tab.Permissions.Assemble = false
	tt.Frame()

	if tab.CanOrganizePages() {
		t.Fatal("CanOrganizePages should be false when Edit and Assemble are denied")
	}
	if !tab.CanExtractPages() {
		t.Fatal("CanExtractPages should remain true when Copy is allowed")
	}
	s.RotateSelectedPages(tab, +90)
	s.InsertBlankPageAfter(tab)
	s.RequestDeleteSelectedPages(tab)
	if tab.PageEdit.Busy || s.ShowDeletePagesConfirm {
		t.Fatal("denied tab started a page edit")
	}

	// Deny everything -> sidebar edit strip hides, toolbar Save hides, status shows Read-only.
	tab.Permissions.Copy = false
	tab.Permissions.Annotate = false
	tt.Frame()
	if _, ok := tt.Find("Rotate page clockwise"); ok {
		t.Fatal("sidebar page-edit strip stayed visible on read-only doc")
	}
	if _, ok := tt.Find("Save"); ok {
		t.Fatal("toolbar Save button stayed visible on read-only doc")
	}
	if !tt.HasText("Read-only") {
		t.Fatalf("status bar missing Read-only on read-only doc; texts %q", tt.Texts())
	}
}

func TestPageEditStaleCallbackAfterTabClose(t *testing.T) {
	s := reproState(t, 3)
	tab := s.Active()
	tt := ui.NewTester(s.View, 1200, 800)
	tt.Frame()

	// Kick off a page edit and close the tab immediately mid-flight.
	s.RotateSelectedPages(tab, +90)
	s.CloseTab(tab.ID)
	s.StatusNotice = ""

	// Pump frames while the background worker drains; must not panic or
	// write a stale StatusNotice.
	for i := 0; i < 15; i++ {
		tt.Frame()
		time.Sleep(15 * time.Millisecond)
	}
	if s.StatusNotice != "" {
		t.Fatalf("stale callback wrote StatusNotice %q after tab close", s.StatusNotice)
	}
}

func TestPageEditPaletteAndMenusParity(t *testing.T) {
	s := reproState(t, 3)
	tab := s.Active()

	// Palette exposes Page: commands for an editable doc.
	palQuery = ""
	rebuildPalette(s)
	var labels []string
	for _, it := range palItems {
		if it.run != nil {
			labels = append(labels, it.label)
		}
	}
	for _, want := range []string{
		"Organize Pages",
		"Page: Rotate Clockwise",
		"Page: Rotate Counterclockwise",
		"Page: Insert Blank Page After",
		"Page: Insert Blank Page Before",
		"Page: Import Pages from PDF…",
		"Page: Extract Pages…",
		"Page: Move Down",
		"Page: Delete…",
	} {
		if !slices.Contains(labels, want) {
			t.Errorf("palette missing %q", want)
		}
	}

	// Denied Edit+Assemble hides mutating Page: commands from palette.
	tab.Permissions.Edit = false
	tab.Permissions.Assemble = false
	rebuildPalette(s)
	labels = nil
	for _, it := range palItems {
		if it.run != nil {
			labels = append(labels, it.label)
		}
	}
	for _, forbidden := range []string{
		"Page: Rotate Clockwise",
		"Page: Insert Blank Page After",
		"Page: Delete…",
	} {
		if slices.Contains(labels, forbidden) {
			t.Errorf("palette exposed %q when page editing is denied", forbidden)
		}
	}
	if !slices.Contains(labels, "Page: Extract Pages…") {
		t.Error("palette hid Extract Pages when Copy is still allowed")
	}

	// Restore permissions and verify Windows Tools > Pages submenu parity
	// with macOS BuildMenu.
	tab.Permissions.Edit = true
	tab.Permissions.Assemble = true
	tt := ui.NewTester(titleView(s), 1000, 48)
	tt.SetTitleBar(winButtons)
	if err := tt.Click("Tools"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("Pages", "Organize Pages"); err != nil {
		t.Fatalf("Tools > Pages > Organize Pages failed: %v", err)
	}

	mac := BuildMenu(s)
	var macPages []string
	for _, it := range mac.Items() {
		if it.Label == "Tools" {
			for _, sub := range it.Submenu {
				if sub.Label == "Pages" {
					for _, p := range sub.Submenu {
						if p.Label != "" {
							macPages = append(macPages, p.Label)
						}
					}
				}
			}
		}
	}
	wantMac := []string{
		"Organize Pages",
		"Rotate Page Clockwise",
		"Rotate Page Counterclockwise",
		"Insert Blank Page Before",
		"Insert Blank Page After",
		"Import Pages from PDF…",
		"Extract Pages…",
		"Move Page Up",
		"Move Page Down",
		"Delete Page…",
	}
	if !slices.Equal(macPages, wantMac) {
		t.Fatalf("macOS Tools > Pages = %q, want %q", macPages, wantMac)
	}
}

func TestAnnotMutationsBlockedWhilePageEditBusy(t *testing.T) {
	s := reproState(t, 2)
	tab := s.Active()
	tt := ui.NewTester(s.View, 1200, 800)
	tt.Frame()

	// Seed a real sticky note first so deleteSelectedAnnot has a live target.
	idCh := make(chan int, 1)
	tab.Doc.AddTextAsync(0, fitz.Rect{X0: 50, Y0: 50, X1: 80, Y1: 80}, "keep me", func(id int, err error) {
		if err != nil {
			t.Errorf("seed note: %v", err)
		}
		idCh <- id
	})
	noteID := <-idCh

	// Simulate an in-flight structural page edit.
	tab.PageEdit.Busy = true

	// 1. commitNote must refuse while PageEdit.Busy is set.
	tab.Annot.NoteOpen = true
	tab.Annot.NotePage = 0
	tab.Annot.NoteDraft = "blocked note"
	s.commitNote(tab)

	// 2. CommitSquareDrag must clear the drag flag without queueing a square.
	tab.Annot.SquareDrag = true
	tab.Annot.SquarePage = 0
	tab.Annot.SquareAnchor = [2]float64{50, 50}
	tab.Annot.SquareCur = [2]float64{150, 150}
	s.CommitSquareDrag(tab)
	if tab.Annot.SquareDrag {
		t.Fatal("CommitSquareDrag left SquareDrag stuck true while Busy")
	}

	// 3. commitFreeText must refuse while Busy.
	tab.Annot.FreeTextOpen = true
	tab.Annot.FreeTextPage = 0
	tab.Annot.FreeTextRect = fitz.Rect{X0: 50, Y0: 50, X1: 200, Y1: 90}
	tab.Annot.FreeTextDraft = "blocked freetext"
	s.commitFreeText(tab)

	// 4. deleteSelectedAnnot must refuse while Busy.
	tab.Annot.SelOpen = true
	tab.Annot.SelID = noteID
	tab.Annot.SelPage = 0
	tab.Annot.SelType = "Sticky Note"
	tab.Annot.SelText = "keep me"
	s.deleteSelectedAnnot(tab)

	// 5. maybeCreateMarkup must refuse while Busy.
	tab.Annot.Tool = AnnotToolHighlight
	tab.Sel = SelectionState{
		Active:   true,
		Page:     0,
		resolved: true,
		Quads:    []pdf.HitRect{{X0: 72, Y0: 60, X1: 180, Y1: 80}},
	}
	s.maybeCreateMarkup(tab)

	if tab.Annot.mutating || len(tab.Annot.Undo) != 0 || tab.Dirty {
		t.Fatalf("annot mutation slipped through while PageEdit.Busy: mutating=%v undo=%d dirty=%v",
			tab.Annot.mutating, len(tab.Annot.Undo), tab.Dirty)
	}

	// Pump frames and confirm only the seeded note exists on page 0.
	for i := 0; i < 5; i++ {
		tt.Frame()
		time.Sleep(15 * time.Millisecond)
	}
	ch := make(chan []pdf.PageAnnot, 1)
	tab.Doc.AnnotsAsync(0, func(as []pdf.PageAnnot, err error) {
		if err != nil {
			t.Errorf("AnnotsAsync: %v", err)
		}
		ch <- as
	})
	if as := <-ch; len(as) != 1 || as[0].ID != noteID {
		t.Fatalf("annots after blocked mutations = %+v, want only seeded note %d", as, noteID)
	}

	// Verify pageEditDone sweeps SelID/SelPage/drafts on completion.
	s.pageEditDone(tab, "rotate page", false, nil)(nil)
	tt.Frame()
	if tab.Annot.SelOpen || tab.Annot.SelID != 0 || tab.Annot.SelType != "" ||
		tab.Annot.NoteOpen || tab.Annot.NoteDraft != "" ||
		tab.Annot.FreeTextOpen || tab.Annot.FreeTextDraft != "" {
		t.Fatalf("pageEditDone left stale annot overlay fields: %+v", tab.Annot)
	}
}

func TestPageEditBackgroundTabDoesNotClobberActiveOrStrandSearch(t *testing.T) {
	dir := t.TempDir()
	pathA := filepath.Join(dir, "a.pdf")
	pathB := filepath.Join(dir, "b.pdf")
	if err := os.WriteFile(pathA, minimalPDF([]string{"alpha-1", "alpha-2"}), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pathB, minimalPDF([]string{"beta-1", "beta-2"}), 0o644); err != nil {
		t.Fatal(err)
	}
	s := NewAppState()
	tabA, err := s.OpenTab(pathA)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.CloseTab(tabA.ID) })
	tabB, err := s.OpenTab(pathB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.CloseTab(tabB.ID) })

	tt := ui.NewTester(s.View, 1200, 800)
	s.SelectTabBy(tabA.ID)
	s.ShowSearchPanel = true
	runSearch(s, tabA, "alpha-2")
	waitPageEdit(t, tt, "initial search on tab A", func() bool {
		return !tabA.Search.Running && len(tabA.Search.Hits) == 1
	})

	// Start page edit on tab A, immediately switch to tab B, and set B's
	// GoTo and StatusNotice.
	s.RotateSelectedPages(tabA, +90)
	s.SelectTabBy(tabB.ID)
	s.ShowGoTo = true
	s.StatusNotice = "tab B notice"

	waitPageEdit(t, tt, "background rotate on tab A", func() bool {
		return tabA.Dirty && !tabA.PageEdit.Busy
	})

	if !s.ShowGoTo {
		t.Error("background tab completion closed active tab's GoTo popover")
	}
	if s.StatusNotice != "tab B notice" {
		t.Errorf("background tab completion overwrote StatusNotice: got %q", s.StatusNotice)
	}
	if tabA.Search.Running {
		t.Error("background tab left Search.Running stuck true")
	}
	if len(tabA.Search.Hits) != 0 {
		t.Errorf("background tab kept stale search hits: %+v", tabA.Search.Hits)
	}
}

func TestExtractPickerHopBlockedWhilePageEditBusy(t *testing.T) {
	s := reproState(t, 3)
	tab := s.Active()
	tt := ui.NewTester(s.View, 1200, 800)
	tt.Frame()

	outPath := filepath.Join(t.TempDir(), "should-not-exist.pdf")
	release := make(chan struct{})
	origPick := pickExtractDest
	pickExtractDest = func(string) (string, error) {
		<-release
		return outPath, nil
	}
	t.Cleanup(func() { pickExtractDest = origPick })

	s.StartExtractPages(tab)
	tab.PageEdit.Busy = true
	close(release)

	waitPageEdit(t, tt, "busy extract notice", func() bool {
		return strings.Contains(s.StatusNotice, "wait for the current page edit to finish")
	})
	if _, err := os.Stat(outPath); !os.IsNotExist(err) {
		t.Fatalf("extract wrote %s while PageEdit.Busy was true", outPath)
	}
}

func TestPageImportDefaultAfterAndAtEndPositions(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "imp.pdf")
	if err := os.WriteFile(srcPath, minimalPDF([]string{"imp-1", "imp-2"}), 0o644); err != nil {
		t.Fatal(err)
	}

	s := reproState(t, 3)
	tab := s.Active()
	tt := ui.NewTester(s.View, 1200, 800)
	tab.Navigate(1, 0) // page 2 (0-based 1)
	tt.Frame()

	// Default position is "After page 2" with blank range (= all pages).
	if err := s.OpenImportDialog(tab, srcPath); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if s.ImportDialog.Position != ImportAfter {
		t.Fatalf("default import position = %v, want ImportAfter", s.ImportDialog.Position)
	}
	if err := tt.Click("Import"); err != nil {
		t.Fatal(err)
	}
	waitPageEdit(t, tt, "import default after page 2", func() bool {
		return tab.NumPages == 5 && !tab.PageEdit.Busy
	})

	// Second import using "At end" with range "2".
	if err := s.OpenImportDialog(tab, srcPath); err != nil {
		t.Fatal(err)
	}
	s.ImportDialog.RangeText = "2"
	tt.Frame()
	if err := tt.Click("At end"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Import"); err != nil {
		t.Fatal(err)
	}
	waitPageEdit(t, tt, "import at end", func() bool {
		return tab.NumPages == 6 && !tab.PageEdit.Busy
	})

	out := filepath.Join(dir, "imported-positions.pdf")
	s.saveTabAs(tab, out)
	waitPageEdit(t, tt, "save imported positions", func() bool { return !tab.Dirty })
	n, _, texts := reopenPageTexts(t, out)
	want := []string{"page-1", "page-2", "imp-1", "imp-2", "page-3", "imp-2"}
	if n != len(want) {
		t.Fatalf("reopened pages = %d, want %d", n, len(want))
	}
	for i, w := range want {
		if !strings.Contains(texts[i], w) {
			t.Errorf("page %d = %q, want %q", i, texts[i], w)
		}
	}
}

func TestEncryptedDocPopulatesEditAndAssemblePermissions(t *testing.T) {
	dir := t.TempDir()
	plainPath := filepath.Join(dir, "plain.pdf")
	if err := os.WriteFile(plainPath, minimalPDF([]string{"secret"}), 0o644); err != nil {
		t.Fatal(err)
	}

	writeEnc := func(name string, perms int) string {
		f, err := fitz.New(plainPath)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		out := filepath.Join(dir, name)
		if err := f.Save(out, fitz.SaveOptions{
			Encryption:    fitz.EncryptAES_256,
			Permissions:   perms,
			UserPassword:  "user",
			OwnerPassword: "owner",
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}

	const permPrint = 1 << 2
	const permAssemble = 1 << 10
	encAsm := writeEnc("asm.pdf", permAssemble)
	encPrint := writeEnc("print.pdf", permPrint)

	s := NewAppState()
	tAsm, err := s.OpenTabWithPassword(encAsm, "user")
	if err != nil {
		t.Fatalf("open assemble-only: %v", err)
	}
	t.Cleanup(func() { s.CloseTab(tAsm.ID) })
	if !tAsm.Permissions.Assemble || tAsm.Permissions.Annotate || !tAsm.CanOrganizePages() || !tAsm.CanEditDocument() {
		t.Fatalf("assemble-only perms = %+v", tAsm.Permissions)
	}

	tPrint, err := s.OpenTabWithPassword(encPrint, "user")
	if err != nil {
		t.Fatalf("open print-only user: %v", err)
	}
	t.Cleanup(func() { s.CloseTab(tPrint.ID) })
	if tPrint.Permissions.Edit || tPrint.Permissions.Assemble || tPrint.CanOrganizePages() || tPrint.CanEditDocument() {
		t.Fatalf("print-only user perms = %+v", tPrint.Permissions)
	}
	s.CloseTab(tPrint.ID)

	tOwner, err := s.OpenTabWithPassword(encPrint, "owner")
	if err != nil {
		t.Fatalf("open print-only owner: %v", err)
	}
	t.Cleanup(func() { s.CloseTab(tOwner.ID) })
	if !tOwner.Permissions.Edit || !tOwner.Permissions.Assemble || !tOwner.CanOrganizePages() {
		t.Fatalf("owner perms = %+v, want Edit and Assemble true", tOwner.Permissions)
	}
}

func TestPageEditResyncFailedBranch(t *testing.T) {
	s := reproState(t, 2)
	tab := s.Active()
	tt := ui.NewTester(s.View, 1200, 800)
	tt.Frame()

	genBefore := tab.ReloadGen
	tab.PageEdit.Busy = true
	s.pageEditDone(tab, "reorder pages", true, nil)(fmt.Errorf("%w: injected resync fail", pdf.ErrResyncFailed))
	tt.Frame()

	if tab.PageEdit.Busy {
		t.Fatal("ErrResyncFailed left PageEdit.Busy true")
	}
	if !tab.Dirty {
		t.Fatal("ErrResyncFailed did not mark tab Dirty")
	}
	if tab.ReloadGen <= genBefore {
		t.Fatalf("ErrResyncFailed did not reload caches: %d <= %d", tab.ReloadGen, genBefore)
	}
	if !strings.Contains(s.StatusNotice, "save and reopen") {
		t.Fatalf("ErrResyncFailed notice = %q, want warning to save and reopen", s.StatusNotice)
	}
}
