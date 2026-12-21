// annotate_test.go covers the issue-3 annotation tools (annotate.go)
// and the issue-10 free-text tool: the toolbar group's permission
// gating, the armed-mode flow from tool choice through a finished
// selection to the created annot (verified through the facade's own
// listing), mode exit and selection cleanup, the keyboard bindings, and
// Escape disarming. The free-text flow tests walk both placement shapes
// (the click's default box, the drag's rect) and every cancel path.
package app

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/gen2brain/go-fitz"
	"gopdf/internal/pdf"
)

// waitTabAnnots lists page's annots through the facade until n exist or
// the deadline passes (the creation callback lands through the frame-
// drained worker queue in tests).
func waitTabAnnots(t *testing.T, tt *ui.Tester, tab *Tab, page, n int) []pdf.PageAnnot {
	t.Helper()
	ch := make(chan annotsListReply, 1)
	list := func() []pdf.PageAnnot {
		tab.Doc.AnnotsAsync(page, func(as []pdf.PageAnnot, err error) { ch <- annotsListReply{as, err} })
		select {
		case r := <-ch:
			if r.err != nil {
				t.Fatalf("AnnotsAsync: %v", r.err)
			}
			return r.annots
		case <-time.After(5 * time.Second):
			t.Fatal("AnnotsAsync timed out")
			return nil
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if as := list(); len(as) >= n {
			return as
		}
		tt.Frame()
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected %d annots on page %d, found %d", n, page, len(list()))
	return nil
}

// annotsListReply is the channel shape of waitTabAnnots.
type annotsListReply struct {
	annots []pdf.PageAnnot
	err    error
}

// TestAnnotToolbarGatedOnPermission: the annotation toggle and bar build
// for a permissive document and not for one that denies PermAnnotate.
func TestAnnotToolbarGatedOnPermission(t *testing.T) {
	s := reproState(t, 1)
	tab := s.Active()
	tt := ui.NewTester(toolbarView(s), 1200, 160)

	if err := tt.Click("Annotate"); err != nil {
		t.Fatalf("permissive doc: Annotate toggle missing: %v", err)
	}
	for _, label := range []string{"Highlight", "Underline", "Strikeout"} {
		if err := tt.Click(label); err != nil {
			t.Fatalf("permissive doc: %s button missing: %v", label, err)
		}
	}
	if tab.Annot.Tool != AnnotToolStrikeout {
		t.Fatalf("sequential clicks left tool %d, want Strikeout armed", tab.Annot.Tool)
	}

	tab.Permissions.Annotate = false // the open-time snapshot denies it
	tt.Frame()
	for _, label := range []string{"Annotate", "Highlight", "Underline", "Strikeout"} {
		if err := tt.Click(label); err == nil {
			t.Fatalf("denied doc: %s button still clickable", label)
		}
	}
}

// TestAnnotToolbarToggleArmsAndDisarms: clicking a markup button arms
// it, clicking it again disarms, clicking another switches.
func TestAnnotToolbarToggleArmsAndDisarms(t *testing.T) {
	s := reproState(t, 1)
	tab := s.Active()
	tt := ui.NewTester(toolbarView(s), 1200, 160)

	if err := tt.Click("Annotate"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Highlight"); err != nil {
		t.Fatal(err)
	}
	if tab.Annot.Tool != AnnotToolHighlight {
		t.Fatalf("after Highlight click: tool %d", tab.Annot.Tool)
	}
	if err := tt.Click("Underline"); err != nil {
		t.Fatal(err)
	}
	if tab.Annot.Tool != AnnotToolUnderline {
		t.Fatalf("after Underline click: tool %d", tab.Annot.Tool)
	}
	if err := tt.Click("Underline"); err != nil {
		t.Fatal(err)
	}
	if tab.Annot.Tool != AnnotToolNone {
		t.Fatalf("second Underline click: tool %d, want disarmed", tab.Annot.Tool)
	}
}

// TestMarkupFromSelection: the armed highlight consumes the next
// finished selection; the facade lists exactly one Highlight annot with
// quads over the selection's text, the mode exits and the selection
// clears.
func TestMarkupFromSelection(t *testing.T) {
	s := reproState(t, 3)
	tt := ui.NewTester(s.View, 1200, 800)
	tab := s.Active()

	// Arm through the binding (shortcuts.go), not the toolbar: covers
	// the same path users reach with Cmd/Ctrl+Shift+H.
	tt.Key(ui.Cmd|ui.Shift, ui.KeyH)
	tt.Frame()
	if tab.Annot.Tool != AnnotToolHighlight {
		t.Fatalf("Cmd/Ctrl+Shift+H did not arm the tool: %d", tab.Annot.Tool)
	}

	// Drag around a known word, exactly like TestSelectionDragSelectsText.
	buildIndex(t, tab)
	tab.StartSearch("page-1")
	s.RunSearch(tab)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && len(tab.Search.Hits) == 0 {
		tt.Frame()
		time.Sleep(20 * time.Millisecond)
	}
	if len(tab.Search.Hits) == 0 || len(tab.Search.Hits[0].Rects) == 0 {
		t.Fatal("no exact hit to anchor the drag")
	}
	r := tab.Search.Hits[0].Rects[0]
	k := pageDipScale(tab, 0, tab.Zoom)
	s.StartSelection(tab, 0, float32((r.X0-40)*k), float32((r.Y0-6)*k))
	s.ExtendSelection(tab, 0, float32((r.X1+40)*k), float32((r.Y1+6)*k))
	s.FinishSelection(tab)

	annots := waitTabAnnots(t, tt, tab, 0, 1)
	if len(annots) != 1 {
		t.Fatalf("annots after markup: %d, want 1", len(annots))
	}
	if annots[0].Type.String() != "Highlight" || len(annots[0].Quads) == 0 {
		t.Fatalf("created annot not a quadded highlight: %+v", annots[0])
	}
	if tab.Annot.Tool != AnnotToolNone {
		t.Fatal("the mode did not exit on creation")
	}
	if tab.Sel.Active {
		t.Fatal("the selection did not clear after becoming an annot")
	}
	if s.StatusNotice != "" {
		t.Fatalf("creation surfaced an error: %q", s.StatusNotice)
	}
}

// TestMarkupShortcutGatedOnPermission: Ctrl+Shift+H is a no-op for a
// tab that denies PermAnnotate.
func TestMarkupShortcutGatedOnPermission(t *testing.T) {
	s := reproState(t, 1)
	tab := s.Active()
	tab.Permissions.Annotate = false
	tt := ui.NewTester(s.View, 1200, 800)

	tt.Key(ui.Cmd|ui.Shift, ui.KeyH)
	tt.Frame()
	if tab.Annot.Tool != AnnotToolNone {
		t.Fatalf("binding armed a denied tab: %d", tab.Annot.Tool)
	}
}

// TestEscapeDisarmsAnnotTool: Escape exits the pending mode before it
// ever touches the selection cascade.
func TestEscapeDisarmsAnnotTool(t *testing.T) {
	s := reproState(t, 1)
	tab := s.Active()
	tt := ui.NewTester(s.View, 1200, 800)

	s.ToggleAnnotTool(tab, AnnotToolStrikeout)
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if tab.Annot.Tool != AnnotToolNone {
		t.Fatal("Escape did not disarm the pending tool")
	}
}

// TestNotePlacementFlow: the armed note tool consumes the next page
// click, the editor opens, typed text commits into a sticky-note annot
// anchored near the click, and the mode is gone.
func TestNotePlacementFlow(t *testing.T) {
	s := reproState(t, 3)
	tt := ui.NewTester(s.View, 1200, 800)
	tab := s.Active()
	pumpToPage0(t, tt)

	if err := tt.Click("Annotate"); err != nil {
		t.Fatalf("annotate toggle: %v", err)
	}
	if err := tt.Click("Sticky Note"); err != nil {
		t.Fatalf("note button: %v", err)
	}
	if tab.Annot.Tool != AnnotToolNote {
		t.Fatalf("note tool not armed: %d", tab.Annot.Tool)
	}

	tt.Press(600, 400) // over page 0's middle
	tt.Release(600, 400)
	if !tab.Annot.NoteOpen {
		t.Fatal("the click did not open the note editor")
	}
	if tab.Annot.Tool != AnnotToolNone {
		t.Fatal("the note tool did not exit on placement")
	}

	tt.Type("a note from the test")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if tab.Annot.NoteOpen {
		t.Fatal("Enter did not close the editor")
	}

	annots := waitTabAnnots(t, tt, tab, 0, 1)
	if len(annots) != 1 || annots[0].Type.String() != "Text" {
		t.Fatalf("created annot not a sticky note: %+v", annots)
	}
	if annots[0].Contents != "a note from the test" {
		t.Fatalf("note body: %q", annots[0].Contents)
	}
	// The anchor sits at the click point: within the 40x36 rect's reach.
	r := annots[0].Rect
	if r.X1-r.X0 > 45 || r.Y1-r.Y0 > 41 {
		t.Fatalf("anchor rect %v, want ~40x36pt", r)
	}
	if s.StatusNotice != "" {
		t.Fatalf("creation surfaced an error: %q", s.StatusNotice)
	}
}

// TestNoteEmptyEnterCancels: an empty commit drops the placement with
// nothing created.
func TestNoteEmptyEnterCancels(t *testing.T) {
	s := reproState(t, 1)
	tt := ui.NewTester(s.View, 1200, 800)
	tab := s.Active()
	pumpToPage0(t, tt)

	s.ToggleAnnotTool(tab, AnnotToolNote)
	tt.Press(600, 400)
	tt.Release(600, 400)
	if !tab.Annot.NoteOpen {
		t.Fatal("the click did not open the note editor")
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if tab.Annot.NoteOpen {
		t.Fatal("empty Enter did not cancel")
	}
	if as := waitTabAnnots(t, tt, tab, 0, 0); len(as) != 0 {
		t.Fatalf("empty Enter created an annot: %+v", as)
	}
}

// TestSquareDragFlow: the armed square tool turns a page drag into a
// square annot over the dragged rect; the mode exits on commit.
func TestSquareDragFlow(t *testing.T) {
	s := reproState(t, 3)
	tt := ui.NewTester(s.View, 1200, 800)
	tab := s.Active()
	pumpToPage0(t, tt)

	if err := tt.Click("Annotate"); err != nil {
		t.Fatalf("annotate toggle: %v", err)
	}
	if err := tt.Click("Square"); err != nil {
		t.Fatalf("square button: %v", err)
	}
	tt.Press(600, 400)
	tt.Move(700, 500)
	if !tab.Annot.SquareDrag {
		t.Fatal("press did not start the square drag")
	}
	tt.Release(700, 500)
	if tab.Annot.SquareDrag || tab.Annot.Tool != AnnotToolNone {
		t.Fatalf("release: drag %v tool %d, want committed and disarmed",
			tab.Annot.SquareDrag, tab.Annot.Tool)
	}

	annots := waitTabAnnots(t, tt, tab, 0, 1)
	if len(annots) != 1 || annots[0].Type.String() != "Square" {
		t.Fatalf("created annot not a square: %+v", annots)
	}
	r := annots[0].Rect
	if r.X1-r.X0 < 10 || r.Y1-r.Y0 < 10 {
		t.Fatalf("square rect %v, want a real drag-sized rect", r)
	}
}

// TestSquareClickKeepsTool: a click-sized drag creates nothing and keeps
// the tool armed for a retry.
func TestSquareClickKeepsTool(t *testing.T) {
	s := reproState(t, 1)
	tt := ui.NewTester(s.View, 1200, 800)
	tab := s.Active()
	pumpToPage0(t, tt)

	s.ToggleAnnotTool(tab, AnnotToolSquare)
	tt.Press(600, 400)
	tt.Release(600, 400)
	if tab.Annot.Tool != AnnotToolSquare {
		t.Fatal("a click-sized drag disarmed the square tool")
	}
	if as := waitTabAnnots(t, tt, tab, 0, 0); len(as) != 0 {
		t.Fatalf("a click created a square: %+v", as)
	}
}

// createHighlightOver places a highlight quad band over the page-space
// point through the facade directly (the mutation callback's Reload is
// what the UI flow does; the test mimics it) and returns once the edit
// applied.
func createHighlightOver(t *testing.T, tab *Tab, page int, px, py float64) {
	t.Helper()
	quads := []fitz.Quad{{
		UL: fitz.Point{X: px - 8, Y: py - 4}, UR: fitz.Point{X: px + 52, Y: py - 4},
		LL: fitz.Point{X: px - 8, Y: py + 4}, LR: fitz.Point{X: px + 52, Y: py + 4},
	}}
	done := make(chan error, 1)
	tab.Doc.AddHighlightAsync(page, quads, pdf.RGB{R: 1, G: 0.9, B: 0.3}, 0.5,
		func(id int, err error) { done <- err })
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("create highlight: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("create highlight timed out")
	}
	// The mutation callback's refresh path (annotDone) rides Reload;
	// mimic it so the listing refetches.
	tab.Reload()
}

// TestAnnotOverlayPaintsAndHitTests: after a highlight exists, the
// overlay listing lands, the paint list carries the translucent fill
// shape, and a click on the annot opens the context panel instead of a
// selection.
func TestAnnotOverlayPaintsAndHitTests(t *testing.T) {
	s := reproState(t, 2)
	tt := ui.NewTester(s.View, 1200, 800)
	tab := s.Active()
	pumpToPage0(t, tt)

	// Learn what window point (600, 400) maps to in page space.
	tt.Press(600, 400)
	ax, ay := tab.Sel.Anchor[0], tab.Sel.Anchor[1]
	tt.Release(600, 400) // the click clears the selection

	createHighlightOver(t, tab, 0, ax, ay)

	// Pump until the listing lands (request → worker → hop → next frame).
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tab.Annot.Listed != nil && len(tab.Annot.Listed[0]) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if tab.Annot.Listed == nil || len(tab.Annot.Listed[0]) == 0 {
		t.Fatal("the annot listing never landed")
	}

	paints := annotPaintList(tab, 0, pageDipScale(tab, 0, tab.Zoom))
	if len(paints) == 0 || !paints[0].fill {
		t.Fatalf("paint list for a highlight: %+v", paints)
	}

	// The click on the annot opens the context panel, not a selection.
	tt.Press(600, 400)
	tt.Release(600, 400)
	if !tab.Annot.SelOpen || tab.Annot.SelID != tab.Annot.Listed[0][0].ID {
		t.Fatalf("click on the annot: panel %v id %d", tab.Annot.SelOpen, tab.Annot.SelID)
	}
	if tab.Sel.Active {
		t.Fatal("the annot click started a text selection")
	}
	if !tt.HasText("Highlight") {
		t.Fatalf("context panel lacks the type name; texts %q", tt.Texts())
	}
}

// TestAnnotDeleteFromContextPanel: Delete in the panel (and the Delete
// key) removes the annot; the overlay refreshes to an empty listing.
func TestAnnotDeleteFromContextPanel(t *testing.T) {
	s := reproState(t, 2)
	tt := ui.NewTester(s.View, 1200, 800)
	tab := s.Active()
	pumpToPage0(t, tt)

	tt.Press(600, 400)
	ax, ay := tab.Sel.Anchor[0], tab.Sel.Anchor[1]
	tt.Release(600, 400)
	createHighlightOver(t, tab, 0, ax, ay)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tab.Annot.Listed != nil && len(tab.Annot.Listed[0]) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	id := tab.Annot.Listed[0][0].ID

	// Open the panel by clicking the annot (a click, since it opens at
	// release), then Delete via the KEY (the button path is the same
	// call). The panel must be attached to THAT annot.
	tt.Press(600, 400)
	tt.Release(600, 400)
	if !tab.Annot.SelOpen {
		t.Fatal("context panel did not open")
	}
	if tab.Annot.SelID != id {
		t.Fatalf("context panel annot: %d, want the clicked annot %d", tab.Annot.SelID, id)
	}
	tt.Key(0, ui.KeyDelete)
	tt.Frame()
	if tab.Annot.SelOpen {
		t.Fatal("Delete did not close the panel")
	}

	// The overlay refreshes through the delete callback's Reload.
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if as, ok := tab.Annot.Listed[0]; ok && len(as) == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if as, ok := tab.Annot.Listed[0]; !ok || len(as) != 0 {
		t.Fatalf("listing after delete: present %v annots %+v", ok, as)
	}
	ch := make(chan annotsListReply, 1)
	tab.Doc.AnnotsAsync(0, func(as []pdf.PageAnnot, err error) { ch <- annotsListReply{as, err} })
	if r := <-ch; len(r.annots) != 0 || r.err != nil {
		t.Fatalf("facade listing after delete: %+v err %v", r.annots, r.err)
	}
}

// TestAnnotOverlayGatedWhenDenied: a tab that cannot annotate never
// requests a listing, so the overlay stays entirely off (the rendered
// appearance is all there is).
func TestAnnotOverlayGatedWhenDenied(t *testing.T) {
	s := reproState(t, 1)
	tab := s.Active()
	tab.Permissions.Annotate = false
	tt := ui.NewTester(s.View, 1200, 800)
	for i := 0; i < 5; i++ {
		tt.Frame()
	}
	if tab.Annot.Listed != nil {
		t.Fatalf("denied tab requested a listing: %+v", tab.Annot.Listed)
	}
}

// TestFreeTextClickFlow: the armed text tool consumes the next page
// click, lands the DEFAULT box (top-left at the click point, about
// 220x36pt) and opens the editor; typed text commits into a FreeText
// annot with the contents, and the mode is gone.
func TestFreeTextClickFlow(t *testing.T) {
	s := reproState(t, 3)
	tt := ui.NewTester(s.View, 1200, 800)
	tab := s.Active()
	pumpToPage0(t, tt)

	// Open the contextual annotation bar first so the layout is stable:
	// arming the tool via shortcut must not shift the page under the
	// window coordinates the test learns below.
	if err := tt.Click("Annotate"); err != nil {
		t.Fatalf("annotate toggle: %v", err)
	}

	// Learn the page-space point of the window click (a plain press's
	// selection anchor), the overlay test's trick: the default box's
	// top-left must land exactly there.
	tt.Press(600, 400)
	ax, ay := tab.Sel.Anchor[0], tab.Sel.Anchor[1]
	tt.Release(600, 400)

	tt.Key(ui.Cmd|ui.Shift, ui.KeyX) // the binding, as users reach it
	tt.Frame()
	if tab.Annot.Tool != AnnotToolFreeText {
		t.Fatalf("Cmd/Ctrl+Shift+X did not arm the text tool: %d", tab.Annot.Tool)
	}

	tt.Press(600, 400) // over page 0's middle
	tt.Release(600, 400)
	if !tab.Annot.FreeTextOpen {
		t.Fatal("the click did not open the text editor")
	}
	if tab.Annot.Tool != AnnotToolNone {
		t.Fatal("the text tool did not exit on placement")
	}
	r := tab.Annot.FreeTextRect
	if abs64(r.X0-ax) > 1 || abs64(r.Y0-ay) > 1 {
		t.Fatalf("default box top-left (%v,%v), want the click (%v,%v)",
			r.X0, r.Y0, ax, ay)
	}
	if abs64(r.X1-r.X0-freeTextDefW) > 1 || abs64(r.Y1-r.Y0-freeTextDefH) > 1 {
		t.Fatalf("default box %vx%vpt, want about %vx%v",
			r.X1-r.X0, r.Y1-r.Y0, freeTextDefW, freeTextDefH)
	}

	tt.Type("typed on the page")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if tab.Annot.FreeTextOpen {
		t.Fatal("Enter did not close the editor")
	}

	annots := waitTabAnnots(t, tt, tab, 0, 1)
	if len(annots) != 1 || annots[0].Type.String() != "FreeText" {
		t.Fatalf("created annot not freetext: %+v", annots)
	}
	if annots[0].Contents != "typed on the page" {
		t.Fatalf("freetext body: %q", annots[0].Contents)
	}
	// The committed annot carries the placement's rect verbatim
	// (the facade's listing reports it unchanged).
	er := annots[0].Rect
	if abs64(er.X0-r.X0) > 1 || abs64(er.Y0-r.Y0) > 1 ||
		abs64(er.X1-r.X1) > 1 || abs64(er.Y1-r.Y1) > 1 {
		t.Fatalf("committed rect %v drifted from the placement %v", er, r)
	}
	if s.StatusNotice != "" {
		t.Fatalf("creation surfaced an error: %q", s.StatusNotice)
	}
}

// TestFreeTextDragFlow: the toolbar button arms the tool too, and a real
// drag lands the DRAGGED rect (the press point to the release point),
// not the click's default box.
func TestFreeTextDragFlow(t *testing.T) {
	s := reproState(t, 3)
	tt := ui.NewTester(s.View, 1200, 800)
	tab := s.Active()
	pumpToPage0(t, tt)

	if err := tt.Click("Annotate"); err != nil {
		t.Fatalf("annotate toggle: %v", err)
	}
	// Learn the anchor with the annotation bar already open, so the
	// window click and the box's page point share the same layout.
	tt.Press(600, 400)
	ax, ay := tab.Sel.Anchor[0], tab.Sel.Anchor[1]
	tt.Release(600, 400)

	if err := tt.Click("Text"); err != nil {
		t.Fatalf("text button: %v", err)
	}
	if tab.Annot.Tool != AnnotToolFreeText {
		t.Fatalf("text tool not armed: %d", tab.Annot.Tool)
	}

	tt.Press(600, 400)
	tt.Move(700, 500)
	if !tab.Annot.FreeTextDrag {
		t.Fatal("press did not start the text drag")
	}
	tt.Release(700, 500)
	if tab.Annot.FreeTextDrag || tab.Annot.Tool != AnnotToolNone {
		t.Fatalf("release: drag %v tool %d, want placement and disarmed",
			tab.Annot.FreeTextDrag, tab.Annot.Tool)
	}
	if !tab.Annot.FreeTextOpen {
		t.Fatal("the release did not open the text editor")
	}
	// The 100x100 DIP drag is 75x75pt in page space.
	r := tab.Annot.FreeTextRect
	if abs64(r.X0-ax) > 1 || abs64(r.Y0-ay) > 1 {
		t.Fatalf("dragged box top-left (%v,%v), want the press point (%v,%v)",
			r.X0, r.Y0, ax, ay)
	}
	if abs64(r.X1-r.X0-75) > 1 || abs64(r.Y1-r.Y0-75) > 1 {
		t.Fatalf("dragged box %vx%vpt, want the 75x75pt drag", r.X1-r.X0, r.Y1-r.Y0)
	}

	tt.Type("dragged box text")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	annots := waitTabAnnots(t, tt, tab, 0, 1)
	if len(annots) != 1 || annots[0].Type.String() != "FreeText" {
		t.Fatalf("created annot not freetext: %+v", annots)
	}
	if annots[0].Contents != "dragged box text" {
		t.Fatalf("freetext body: %q", annots[0].Contents)
	}
}

// TestFreeTextOneAxisSwipeLandsDefaultBox: a swipe that moved one axis
// only is the OR rule's click, not the square's AND-rule drag: the
// default box lands at the press point, not a zero-height sliver.
func TestFreeTextOneAxisSwipeLandsDefaultBox(t *testing.T) {
	s := reproState(t, 3)
	tt := ui.NewTester(s.View, 1200, 800)
	tab := s.Active()
	pumpToPage0(t, tt)

	if err := tt.Click("Annotate"); err != nil {
		t.Fatalf("annotate toggle: %v", err)
	}
	tt.Press(600, 400)
	ax, ay := tab.Sel.Anchor[0], tab.Sel.Anchor[1]
	tt.Release(600, 400)

	if err := tt.Click("Text"); err != nil {
		t.Fatalf("text button: %v", err)
	}

	tt.Press(600, 400)
	tt.Move(700, 402) // one axis only: 2 DIPs down is under the 2pt line
	tt.Release(700, 402)
	if !tab.Annot.FreeTextOpen {
		t.Fatal("the swipe did not land a placement")
	}
	r := tab.Annot.FreeTextRect
	if abs64(r.X0-ax) > 1 || abs64(r.Y0-ay) > 1 {
		t.Fatalf("swipe box top-left (%v,%v), want the press point (%v,%v)",
			r.X0, r.Y0, ax, ay)
	}
	if abs64(r.X1-r.X0-freeTextDefW) > 1 || abs64(r.Y1-r.Y0-freeTextDefH) > 1 {
		t.Fatalf("swipe box %vx%vpt, want the default %vx%v",
			r.X1-r.X0, r.Y1-r.Y0, freeTextDefW, freeTextDefH)
	}
}

// TestFreeTextCornerClickLandsWholeBox: a click at the page's far
// corner lands the default box pulled back inside, whole and flush
// with the edges, not the zero-size rect a far-edge clamp alone
// would collapse to.
func TestFreeTextCornerClickLandsWholeBox(t *testing.T) {
	s := reproState(t, 1)
	tt := ui.NewTester(s.View, 1200, 800)
	tab := s.Active()
	pumpToPage0(t, tt)

	w, h := tab.Doc.PageSize(0)
	ox, oy := tab.Doc.PageOrigin(0)
	k := pageDipScale(tab, 0, tab.Zoom)
	// page-local DIPs of the far corner: dipToPagePt divides by k and
	// adds the origin itself, so the target is size*k, not (origin+size)/k.
	cx, cy := float32(w*k), float32(h*k)
	s.StartFreeTextDrag(tab, 0, cx, cy)
	s.CommitFreeTextDrag(tab)

	if !tab.Annot.FreeTextOpen {
		t.Fatal("the corner click did not open the text editor")
	}
	r := tab.Annot.FreeTextRect
	if abs64(r.X1-r.X0-freeTextDefW) > 1 || abs64(r.Y1-r.Y0-freeTextDefH) > 1 {
		t.Fatalf("corner box %vx%vpt, want the whole default %vx%v",
			r.X1-r.X0, r.Y1-r.Y0, freeTextDefW, freeTextDefH)
	}
	if abs64(r.X1-(ox+w)) > 1 || abs64(r.Y1-(oy+h)) > 1 {
		t.Fatalf("corner box far edges (%v,%v), want flush with the page corner (%v,%v)",
			r.X1, r.Y1, ox+w, oy+h)
	}
	if r.X0 < ox-1 || r.Y0 < oy-1 {
		t.Fatalf("corner box left the page: %v", r)
	}
}

// TestFreeTextEmptyEnterCancels: an empty commit drops the placement
// with nothing created.
func TestFreeTextEmptyEnterCancels(t *testing.T) {
	s := reproState(t, 1)
	tt := ui.NewTester(s.View, 1200, 800)
	tab := s.Active()
	pumpToPage0(t, tt)

	s.ToggleAnnotTool(tab, AnnotToolFreeText)
	tt.Press(600, 400)
	tt.Release(600, 400)
	if !tab.Annot.FreeTextOpen {
		t.Fatal("the click did not open the text editor")
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if tab.Annot.FreeTextOpen {
		t.Fatal("empty Enter did not cancel")
	}
	if as := waitTabAnnots(t, tt, tab, 0, 0); len(as) != 0 {
		t.Fatalf("empty Enter created an annot: %+v", as)
	}
}

// TestFreeTextEscapeDismisses: Escape closes the editor's modal (ui.Modal's
// own key handling, the docprops pattern) and the sweep drops the
// placement, half-typed draft and all, with nothing created.
func TestFreeTextEscapeDismisses(t *testing.T) {
	s := reproState(t, 1)
	tt := ui.NewTester(s.View, 1200, 800)
	tab := s.Active()
	pumpToPage0(t, tt)

	s.ToggleAnnotTool(tab, AnnotToolFreeText)
	tt.Press(600, 400)
	tt.Release(600, 400)
	if !tab.Annot.FreeTextOpen {
		t.Fatal("the click did not open the text editor")
	}
	tt.Type("half typed")
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if tab.Annot.FreeTextOpen {
		t.Fatal("Escape did not dismiss the editor")
	}
	if as := waitTabAnnots(t, tt, tab, 0, 0); len(as) != 0 {
		t.Fatalf("Escape created an annot: %+v", as)
	}
}

// TestFreeTextGatedOnPermission: the toolbar button builds and arms for
// a permissive document and not for one that denies PermAnnotate, and
// the Ctrl+Shift+X binding no-ops on a denied tab (armAnnotTool's guard).
func TestFreeTextGatedOnPermission(t *testing.T) {
	s := reproState(t, 1)
	tab := s.Active()
	tt := ui.NewTester(toolbarView(s), 1200, 160)

	if err := tt.Click("Annotate"); err != nil {
		t.Fatalf("permissive doc: Annotate toggle missing: %v", err)
	}
	if err := tt.Click("Text"); err != nil {
		t.Fatalf("permissive doc: Text button missing: %v", err)
	}
	if tab.Annot.Tool != AnnotToolFreeText {
		t.Fatalf("permissive doc: Text click left tool %d", tab.Annot.Tool)
	}

	tab.Permissions.Annotate = false          // the open-time snapshot denies it
	s.ToggleAnnotTool(tab, AnnotToolFreeText) // disarm: the binding test starts from None
	tt.Frame()
	if err := tt.Click("Text"); err == nil {
		t.Fatal("denied doc: Text button still clickable")
	}

	ttKey := ui.NewTester(s.View, 1200, 800)
	ttKey.Key(ui.Cmd|ui.Shift, ui.KeyX)
	ttKey.Frame()
	if tab.Annot.Tool != AnnotToolNone {
		t.Fatalf("binding armed a denied tab: %d", tab.Annot.Tool)
	}
}
