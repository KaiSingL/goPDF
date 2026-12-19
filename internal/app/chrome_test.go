// chrome_test.go drives the four chrome modules (tabs, toolbar, sidebar,
// status bar) in ui.NewTester without a window, plus the search panel's
// flow (searchpanel.go: toggle → type → Enter → hits → step → Escape).
// Tabs are built with nil Doc on purpose: every chrome component must be
// nil-safe. Real-PDF flows use genTestPDF (gen_test.go).
package app

import (
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"gopdf/internal/pdf"
)

// chromeTabSeq gives every test tab a unique ID: the chrome modules keep
// per-tab caches keyed by tab ID (searchQueries, thumbLists, …) that live
// for the whole test binary, so tests must not share IDs.
var chromeTabSeq atomic.Uint64

// chromeState builds an AppState with n doc-less tabs of 5 pages.
func chromeState(n int) *AppState {
	s := NewAppState()
	for i := 1; i <= n; i++ {
		k := chromeTabSeq.Add(1)
		s.Tabs = append(s.Tabs, &Tab{
			ID:    fmt.Sprintf("tab-%d", k),
			Path:  fmt.Sprintf("C:\\tmp\\doc%d.pdf", k),
			Title: fmt.Sprintf("doc%d.pdf", i),
			// Doc nil: components must not panic without a document.
			NumPages: 5,
			Zoom:     1.0,
			ZoomMode: ZoomFitWidth,
		})
	}
	if n > 0 {
		s.ActiveTab = 0
	}
	return s
}

// miniPDF is a two-page document with no xref table; MuPDF repairs it on
// open. state.CloseTab calls Doc.Close unconditionally, so the close-path
// test needs tabs whose Doc is real (reported as a state.go contract gap).
const miniPDF = `%PDF-1.4
1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj
2 0 obj << /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 >> endobj
3 0 obj << /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] >> endobj
4 0 obj << /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] >> endobj
trailer << /Root 1 0 R /Size 5 >>
%%EOF`

// chromeDocTabs builds an AppState of n tabs sharing one real document.
// It returns the document path the tabs carry.
func chromeDocTabs(t *testing.T, n int) (*AppState, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tiny.pdf")
	if err := os.WriteFile(path, []byte(miniPDF), 0o644); err != nil {
		t.Fatal(err)
	}
	doc, err := pdf.Open(path)
	if err != nil {
		t.Fatalf("pdf.Open: %v", err)
	}
	t.Cleanup(doc.Close)

	s := NewAppState()
	for i := 1; i <= n; i++ {
		s.Tabs = append(s.Tabs, &Tab{
			ID:       fmt.Sprintf("tab-%d", chromeTabSeq.Add(1)),
			Path:     doc.Path(),
			Title:    fmt.Sprintf("doc%d.pdf", i),
			Doc:      doc, // shared; Close is idempotent
			NumPages: doc.NumPages(),
			Zoom:     1.0,
			ZoomMode: ZoomFitWidth,
		})
	}
	if n > 0 {
		s.ActiveTab = 0
	}
	return s, doc.Path()
}

// tabView shows only the tab strip.
func tabView(s *AppState) func(*ui.Context) {
	return func(c *ui.Context) { tabBar(c, s) }
}

// toolbarView shows only the second bar.
func toolbarView(s *AppState) func(*ui.Context) {
	return func(c *ui.Context) { toolbar(c, s) }
}

func TestTabStripSelectAndClose(t *testing.T) {
	// state.CloseTab closes Doc unconditionally (frozen file), so tabs
	// carrying a real document exercise the close path.
	s, docPath := chromeDocTabs(t, 2)
	tt := ui.NewTester(tabView(s), 800, 200)

	// Clicking a tab selects it.
	if err := tt.Click("doc2.pdf"); err != nil {
		t.Fatal(err)
	}
	if s.ActiveTab != 1 {
		t.Fatalf("ActiveTab = %d, want 1", s.ActiveTab)
	}

	// The close button removes the tab and records its path.
	if err := tt.Click("Close doc2.pdf"); err != nil {
		t.Fatal(err)
	}
	if len(s.Tabs) != 1 || s.Tabs[0].Title != "doc1.pdf" {
		t.Fatalf("tabs after close: %v", s.Tabs)
	}
	if len(s.ClosedPaths) != 1 || s.ClosedPaths[0] != docPath {
		t.Fatalf("ClosedPaths = %v, want [%s]", s.ClosedPaths, docPath)
	}
	if s.ActiveTab != 0 {
		t.Fatalf("ActiveTab = %d, want 0", s.ActiveTab)
	}

	// Closing the last tab empties the strip.
	if err := tt.Click("Close doc1.pdf"); err != nil {
		t.Fatal(err)
	}
	if len(s.Tabs) != 0 || s.ActiveTab != -1 {
		t.Fatalf("after last close: %d tabs, ActiveTab %d", len(s.Tabs), s.ActiveTab)
	}
	if tt.HasText("doc1.pdf") {
		t.Errorf("strip still shows a closed tab")
	}
}

func TestToolbarHistoryAndZoom(t *testing.T) {
	s := reproState(t, 5) // real document: the toolbar builds for doc tabs only
	tab := s.Active()
	tt := ui.NewTester(toolbarView(s), 1200, 120)

	// Back/forward start disabled: clicking is a no-op, not a panic.
	if err := tt.Click("Back"); err != nil {
		t.Fatal(err)
	}
	if tab.CurPage != 0 || len(tab.History) != 0 {
		t.Fatalf("disabled Back changed state: page %d, history %v", tab.CurPage, tab.History)
	}

	// A jump enables Back; it returns to the old page and arms Forward.
	tab.Navigate(3, 0)
	tt.Frame()
	if err := tt.Click("Back"); err != nil {
		t.Fatal(err)
	}
	if tab.CurPage != 0 || len(tab.Future) != 1 {
		t.Fatalf("after Back: page %d, future %v", tab.CurPage, tab.Future)
	}
	if err := tt.Click("Forward"); err != nil {
		t.Fatal(err)
	}
	if tab.CurPage != 3 {
		t.Fatalf("after Forward: page %d, want 3", tab.CurPage)
	}

	// Zoom in steps and switches to custom; the percent button opens the
	// zoom preset/fit menu where Actual Size (100%) resets to 1.0.
	if err := tt.Click("Zoom in"); err != nil {
		t.Fatal(err)
	}
	if tab.ZoomMode != ZoomCustom || tab.Zoom < 1.19 || tab.Zoom > 1.21 {
		t.Fatalf("after Zoom in: mode %d zoom %v", tab.ZoomMode, tab.Zoom)
	}
	if err := tt.Click("120%"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("Actual Size (100%)"); err != nil {
		t.Fatal(err)
	}
	if tab.Zoom != 1.0 {
		t.Fatalf("after reset: zoom %v, want 1", tab.Zoom)
	}
	if err := tt.Click("Zoom out"); err != nil {
		t.Fatal(err)
	}
	if tab.Zoom < 0.82 || tab.Zoom > 0.84 {
		t.Fatalf("after Zoom out: zoom %v", tab.Zoom)
	}

	// Reload left the bar: the icon button is gone, and Reload Document
	// lives in the more menu. It clears the image cache and bumps the
	// generation.
	if err := tt.Click("Reload"); err == nil {
		t.Error("the toolbar still builds a Reload button")
	}
	gen := tab.ReloadGen
	if err := tt.Click("More"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("Reload Document"); err != nil {
		t.Fatal(err)
	}
	if tab.ReloadGen != gen+1 {
		t.Fatalf("ReloadGen = %d, want %d", tab.ReloadGen, gen+1)
	}

	// The fit-mode icon toggle writes ZoomMode directly.
	if err := tt.Click("Fit Page"); err != nil {
		t.Fatal(err)
	}
	if tab.ZoomMode != ZoomFitPage {
		t.Fatalf("ZoomMode = %d, want ZoomFitPage", tab.ZoomMode)
	}
}

func TestToolbarSearchWithoutDoc(t *testing.T) {
	// A launcher tab shows the launcher page, not the toolbar — the same
	// chrome as the initial no-tabs state. No search button, no controls.
	s := chromeState(1) // stub tab, Doc nil: launcher
	tt := ui.NewTester(toolbarView(s), 1000, 120)
	tt.Frame()
	if _, ok := tt.Find("Search"); ok {
		t.Fatalf("launcher tab still builds the toolbar; texts %q", tt.Texts())
	}
	if _, ok := tt.Find("Back"); ok {
		t.Errorf("launcher tab builds history buttons; texts %q", tt.Texts())
	}

	// And the no-tabs state is the same nothing.
	empty := NewAppState()
	tt2 := ui.NewTester(toolbarView(empty), 1000, 120)
	tt2.Frame()
	if _, ok := tt2.Find("Search"); ok {
		t.Errorf("no-tabs state builds a toolbar; texts %q", tt2.Texts())
	}
}

// freshSearchState drops the search panel's per-tab caches for tab: the
// maps in searchpanel.go live for the whole test binary, and tab IDs from
// OpenTab (tabSeq) and chromeState (chromeTabSeq) are numbered by
// different counters, so a recycled "tab-N" must not inherit an earlier
// test's field text or list scroll.
func freshSearchState(tab *Tab) {
	delete(searchQueries, tab.ID)
	delete(searchLists, tab.ID)
	delete(searchScrolled, tab.ID)
}

// panelShell is the search tests' harness view: the shortcuts, the
// toolbar, and a content row holding the search panel exactly as view.go
// composes it (divider, then panel) — without the viewer, whose page
// renders only add worker traffic these assertions don't need.
func panelShell(s *AppState) func(*ui.Context) {
	return func(c *ui.Context) {
		shortcuts(c, s)
		drainPending() // the harness omits s.View's drain; worker-queued
		// search completions must land here too
		ui.Column(c).Fill().Children(func() {
			toolbar(c, s)
			ui.Row(c).Fill().Grow(1).Children(func() {
				if s.ShowSearchPanel && s.Active() != nil {
					ui.Divider(c)
					searchPanel(c, s)
				}
			})
		})
	}
}

// buildIndex waits, synchronized, for the tab's text index: IndexAsync's
// first callback runs on the doc worker goroutine, but later ones run
// inline in the caller — so once built, panel searches complete inside
// the very frame that submits them (deterministic, and race-free under
// -race: the channel receive orders the worker's writes before the test's
// reads).
func buildIndex(t *testing.T, tab *Tab) {
	t.Helper()
	done := make(chan struct{})
	tab.Doc.IndexAsync(func(*pdf.Index, error) { close(done) })
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("index build timed out")
	}
}

func TestSearchPanelFlow(t *testing.T) {
	s := NewAppState()
	tab, err := s.OpenTab(genTestPDF(t, 3)) // pages carry "page-1"…"page-3"
	if err != nil {
		t.Fatalf("open generated pdf: %v", err)
	}
	t.Cleanup(func() { s.CloseTab(tab.ID) })
	freshSearchState(tab)
	buildIndex(t, tab)

	tab.Navigate(2, 0) // away from the first hit, so the jump is visible
	// 1200 keeps the whole toolbar flat (issue 6's undo/redo buttons
	// added ~100px: at 1000 the Search button lives in the toolbar's
	// overflow menu, by ui.Toolbar's own design).
	tt := ui.NewTester(panelShell(s), 1200, 700)

	// Hidden until toggled: no panel, no field, no empty-state hint.
	if tt.HasText("Search document") || tt.HasText("Type and press Enter") {
		t.Fatalf("panel visible before the toggle; texts %q", tt.Texts())
	}

	// The toolbar search icon opens the panel.
	if err := tt.Click("Search"); err != nil {
		t.Fatal(err)
	}
	if !s.ShowSearchPanel || !tt.HasText("Type and press Enter") {
		t.Fatalf("panel did not open: flag %v, texts %q", s.ShowSearchPanel, tt.Texts())
	}

	// Typing must NOT search: the field edits its own storage; the
	// committed query stays empty until Enter.
	if err := tt.Click("Search document"); err != nil {
		t.Fatal(err)
	}
	tt.Type("page-")
	tt.Frame()
	if tab.Search.Query != "" || tab.Search.Running || tab.Search.Hits != nil {
		t.Fatalf("typing auto-ran the search: query %q running %v hits %v",
			tab.Search.Query, tab.Search.Running, tab.Search.Hits)
	}

	// Enter runs the search: fz_search quads complete on the doc worker
	// and land through the frame-drained queue, so pump until Running
	// flips false (the prefetched index keeps this fast).
	tt.Key(0, ui.KeyEnter)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && tab.Search.Running {
		tt.Frame()
		time.Sleep(10 * time.Millisecond)
	}
	if tab.Search.Query != "page-" || tab.Search.Running {
		t.Fatalf("after Enter: query %q running %v", tab.Search.Query, tab.Search.Running)
	}
	tt.Frame()
	if len(tab.Search.Hits) != 3 {
		t.Fatalf("hits = %d, want 3 (one per page)", len(tab.Search.Hits))
	}
	if tab.CurPage != 0 || tab.Search.Current != 0 {
		t.Fatalf("after Enter: page %d current %d, want 0/0", tab.CurPage, tab.Search.Current)
	}
	if !tt.HasText("3 results") || !tt.HasText("1 of 3") {
		t.Errorf("counter row missing; texts %q", tt.Texts())
	}
	for p := 1; p <= 3; p++ {
		if !tt.HasText(fmt.Sprintf("Page %d", p)) {
			t.Errorf("hit row for page %d missing; texts %q", p, tt.Texts())
		}
		if !tt.HasText(fmt.Sprintf("page-%d", p)) { // the snippet text
			t.Errorf("snippet for page %d missing; texts %q", p, tt.Texts())
		}
	}

	// Escape right away clears the query — the field kept focus through
	// the submit — leaving the panel open on its empty state.
	tt.Key(0, ui.KeyEscape)
	if tab.Search.Query != "" || tab.Search.Hits != nil {
		t.Fatalf("Escape did not clear: query %q hits %v", tab.Search.Query, tab.Search.Hits)
	}
	if !s.ShowSearchPanel {
		t.Fatalf("clearing Escape also closed the panel")
	}
	if !tt.HasText("Type and press Enter") {
		t.Errorf("cleared panel lost its empty state; texts %q", tt.Texts())
	}

	// Searching again works from the cleared panel. The clear dropped the
	// field's focus (as after any external edit), so click back in first.
	if err := tt.Click("Search document"); err != nil {
		t.Fatal(err)
	}
	tt.Type("page-")
	tt.Key(0, ui.KeyEnter)
	// The re-searched hits land through the frame-drained queue exactly
	// as the first search's did: pump until Running flips false. (The
	// missing pump here was a latent flake: the assertion raced the doc
	// worker's quads.)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && tab.Search.Running {
		tt.Frame()
		time.Sleep(10 * time.Millisecond)
	}
	if tab.Search.Query != "page-" || tab.Search.Running || len(tab.Search.Hits) != 3 {
		t.Fatalf("re-search failed: query %q running %v hits %d",
			tab.Search.Query, tab.Search.Running, len(tab.Search.Hits))
	}
	if tab.Search.Current != 0 || tab.CurPage != 0 {
		t.Fatalf("after re-search: current %d page %d, want 0/0", tab.Search.Current, tab.CurPage)
	}

	// The steppers walk the hits and navigate the tab.
	if err := tt.Click("Next hit"); err != nil {
		t.Fatal(err)
	}
	if tab.Search.Current != 1 || tab.CurPage != 1 {
		t.Fatalf("after Next: current %d page %d, want 1/1", tab.Search.Current, tab.CurPage)
	}
	if !tt.HasText("2 of 3") {
		t.Errorf("position not updated; texts %q", tt.Texts())
	}
	if err := tt.Click("Previous hit"); err != nil {
		t.Fatal(err)
	}
	if tab.Search.Current != 0 || tab.CurPage != 0 {
		t.Fatalf("after Prev: current %d page %d, want 0/0", tab.Search.Current, tab.CurPage)
	}

	// Clicking a result row selects it and jumps to its page.
	if err := tt.Click("Page 3"); err != nil {
		t.Fatal(err)
	}
	if tab.Search.Current != 2 || tab.CurPage != 2 {
		t.Fatalf("after row click: current %d page %d, want 2/2", tab.Search.Current, tab.CurPage)
	}

	// Focus now sits on the clicked row, so the field does not take this
	// Escape: the window binding closes the panel (shortcuts.go).
	tt.Key(0, ui.KeyEscape)
	if s.ShowSearchPanel || tt.HasText("Search document") {
		t.Fatalf("Escape did not close the panel; texts %q", tt.Texts())
	}

	// The toolbar toggle reopens the panel — with the previous search
	// intact, since the query and hits live in the tab, not the panel —
	// and closes it again.
	if err := tt.Click("Search"); err != nil {
		t.Fatal(err)
	}
	if !s.ShowSearchPanel || !tt.HasText("Search document") || !tt.HasText("3 results") {
		t.Fatalf("panel did not reopen with its results: flag %v, texts %q", s.ShowSearchPanel, tt.Texts())
	}
	if err := tt.Click("Search"); err != nil {
		t.Fatal(err)
	}
	if s.ShowSearchPanel {
		t.Fatalf("second toggle did not close the panel")
	}
	tt.Frame()
	tt.Frame()
}

// TestSearchPanelOnlyAroundOpenDocument pins the View-level gate the
// issue-11 chrome pass introduced: the search panel exists only around
// an open document. Cmd/Ctrl+F with no tabs is a pure no-op (no flag,
// no focus token). A panel left open on a document tab stops building
// (and the flag survives) when the active tab turns into a launcher tab,
// and comes back when a document tab is active again.
func TestSearchPanelOnlyAroundOpenDocument(t *testing.T) {
	// No tabs at all: Ctrl+F changes nothing.
	empty := NewAppState()
	before := SearchFocus
	tt0 := ui.NewTester(empty.View, 1200, 700)
	tt0.Key(ui.Cmd, ui.KeyF)
	if empty.ShowSearchPanel || SearchFocus != before {
		t.Fatalf("Ctrl+F without tabs: panel %v, focus token %q -> %q", empty.ShowSearchPanel, before, SearchFocus)
	}

	s := reproState(t, 1)
	docTab := s.Active()
	freshSearchState(docTab)
	tt := ui.NewTester(s.View, 1200, 700)
	tt.Key(ui.Cmd, ui.KeyF)
	if !s.ShowSearchPanel || !tt.HasText("Search document") {
		t.Fatalf("Ctrl+F with a document did not open search: flag %v texts %q", s.ShowSearchPanel, tt.Texts())
	}

	// A launcher tab becomes active: the panel leaves the frame; the
	// flag stays for when the document tab returns.
	s.NewEmptyTab()
	tt.Frame()
	tt.Frame()
	if !s.ShowSearchPanel {
		t.Fatal("switching to a launcher tab cleared the panel flag")
	}
	if tt.HasText("Search document") || tt.HasText("Close search") {
		t.Fatalf("search panel still built on a launcher tab; texts %q", tt.Texts())
	}

	// Back to the document tab: the panel is there again, flag intact.
	s.SelectTabBy(docTab.ID)
	tt.Frame()
	tt.Frame()
	if !tt.HasText("Search document") {
		t.Fatalf("search panel did not return with its document tab; texts %q", tt.Texts())
	}
}

func TestSearchPanelWithoutDoc(t *testing.T) {
	s := chromeState(1)
	tab := s.Tabs[0]
	freshSearchState(tab)
	tt := ui.NewTester(panelShell(s), 1000, 700)

	// Open the panel (no toolbar button on a launcher tab: the flag goes
	// up directly, as the searchpanel visibility contract allows), type,
	// Enter: without a document the search settles immediately (nothing
	// to index) and no hit steps anywhere.
	s.ShowSearchPanel = true
	tt.Frame()
	if err := tt.Click("Search document"); err != nil {
		t.Fatal(err)
	}
	tt.Type("doc")
	tt.Key(0, ui.KeyEnter)
	if tab.Search.Query != "doc" {
		t.Fatalf("Query = %q, want %q", tab.Search.Query, "doc")
	}
	if tab.Search.Running {
		t.Errorf("search still Running without a document")
	}
	if !tt.HasText("No results") || !tt.HasText("0 results") {
		t.Errorf("zero-hit search missing its placeholders; texts %q", tt.Texts())
	}

	// Enter with the same query and no hits neither steps nor panics.
	tt.Key(0, ui.KeyEnter)
	if tab.CurPage != 0 {
		t.Errorf("CurPage = %d, want 0", tab.CurPage)
	}

	// FocusBind: a request token stored in SearchFocus (as Ctrl+F would)
	// focuses the panel's field, which then types. (The input's text
	// itself is painted, not a Text node, so it never shows in Texts() —
	// assert on the committed query instead.)
	SearchFocus = "search-test-1"
	tt.Frame()
	tt.Type("x")
	tt.Key(0, ui.KeyEnter)
	if tab.Search.Query != "docx" {
		t.Errorf("Query = %q, want %q (field did not take focus)", tab.Search.Query, "docx")
	}
	SearchFocus = ""

	// Escape with text in the field clears it; a second Escape (empty
	// field) closes the panel.
	tt.Key(0, ui.KeyEscape)
	if tab.Search.Query != "" {
		t.Errorf("Query = %q after the clearing Escape", tab.Search.Query)
	}
	if !s.ShowSearchPanel {
		t.Errorf("clearing Escape closed the panel")
	}
	tt.Key(0, ui.KeyEscape)
	if s.ShowSearchPanel {
		t.Errorf("second Escape did not close the panel")
	}
	tt.Frame()
	tt.Frame()
}

func TestSearchPanelInViewAndShortcut(t *testing.T) {
	s := NewAppState()
	s.ShowSidebar = false
	tab, err := s.OpenTab(genTestPDF(t, 1))
	if err != nil {
		t.Fatalf("open generated pdf: %v", err)
	}
	t.Cleanup(func() { s.CloseTab(tab.ID) })
	freshSearchState(tab)
	buildIndex(t, tab)

	tt := ui.NewTester(s.View, 900, 640) // the real root view
	tt.Frame()
	if tt.HasText("Search document") {
		t.Fatalf("panel visible before Cmd/Ctrl+F; texts %q", tt.Texts())
	}

	// Ctrl+F opens the panel AND focuses its field with a fresh token, so
	// typing lands without a click.
	tt.Key(ui.Cmd, ui.KeyF)
	if !s.ShowSearchPanel || !tt.HasText("Type and press Enter") {
		t.Fatalf("Cmd/Ctrl+F did not open the panel: flag %v, texts %q", s.ShowSearchPanel, tt.Texts())
	}
	tt.Type("page-")
	tt.Key(0, ui.KeyEnter)
	if tab.Search.Query != "page-" || len(tab.Search.Hits) != 1 {
		t.Fatalf("focused-field search failed: query %q hits %d", tab.Search.Query, len(tab.Search.Hits))
	}
	if tab.CurPage != 0 {
		t.Errorf("CurPage = %d, want 0", tab.CurPage)
	}

	// The focused field takes the first Escape (clears); the next one
	// goes to the window binding and closes the panel.
	tt.Key(0, ui.KeyEscape)
	if tab.Search.Query != "" {
		t.Errorf("Query = %q after the clearing Escape", tab.Search.Query)
	}
	tt.Key(0, ui.KeyEscape)
	if s.ShowSearchPanel || tt.HasText("Search document") {
		t.Errorf("Escape did not close the panel; texts %q", tt.Texts())
	}
	tt.Frame()
	tt.Frame()
}

func TestSidebarThumbnailsAndOutline(t *testing.T) {
	s := chromeState(1)
	tab := s.Tabs[0]
	tab.Outline = []pdf.OutlineNode{
		{Title: "Chapter 1", Page: 1, Children: []pdf.OutlineNode{
			{Title: "Section 1.1", Page: 2},
		}},
		{Title: "Dead link", Page: -1},
	}
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Row(c).Fill().Children(func() { sidebar(c, s) })
	}, 700, 900)

	// Thumbnails: every page shows as a row; clicking one navigates.
	for p := 1; p <= 5; p++ {
		if !tt.HasText(fmt.Sprintf("Page %d", p)) {
			t.Fatalf("thumbnail row %d missing; texts %q", p, tt.Texts())
		}
	}
	if err := tt.Click("Page 3"); err != nil {
		t.Fatal(err)
	}
	if tab.CurPage != 2 {
		t.Fatalf("CurPage = %d, want 2", tab.CurPage)
	}

	// The segmented switch flips the panel.
	if err := tt.Click("Outline"); err != nil {
		t.Fatal(err)
	}
	if s.SidebarTab != SidebarOutline {
		t.Fatalf("SidebarTab = %d, want SidebarOutline", s.SidebarTab)
	}
	if tt.HasText("No outline") {
		t.Errorf("outline present but the panel says No outline")
	}

	// Clicking an entry navigates; -1 pages are dead.
	if err := tt.Click("Chapter 1"); err != nil {
		t.Fatal(err)
	}
	if tab.CurPage != 1 {
		t.Fatalf("CurPage = %d, want 1", tab.CurPage)
	}
	if err := tt.Click("Dead link"); err != nil {
		t.Fatal(err)
	}
	if tab.CurPage != 1 {
		t.Fatalf("dead outline link navigated to %d", tab.CurPage)
	}

	// A tab without an outline shows the muted placeholder.
	if err := tt.Click("Thumbnails"); err != nil {
		t.Fatal(err)
	}
	s.Tabs[0].Outline = nil
	tt.Frame()
	if err := tt.Click("Outline"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("No outline") {
		t.Errorf("missing \"No outline\" placeholder; texts %q", tt.Texts())
	}
}

func TestOutlineCollapseExpandAll(t *testing.T) {
	s := chromeState(1)
	tab := s.Tabs[0]
	// Two levels below the fold: "Subsection 1.1.1" sits inside a branch
	// that has never been built when the panel opens, so revealing it is
	// what proves expand-all walks the whole tree, not just the entries
	// that happen to exist already.
	tab.Outline = []pdf.OutlineNode{
		{Title: "Chapter 1", Page: 1, Children: []pdf.OutlineNode{
			{Title: "Section 1.1", Page: 2, Children: []pdf.OutlineNode{
				{Title: "Subsection 1.1.1", Page: 3},
			}},
		}},
	}
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Row(c).Fill().Children(func() { sidebar(c, s) })
	}, 700, 900)

	if err := tt.Click("Outline"); err != nil {
		t.Fatal(err)
	}
	// Fresh panel: every branch folded.
	if tt.HasText("Section 1.1") {
		t.Errorf("outline starts expanded; texts %q", tt.Texts())
	}

	// Expand all reveals every level in one pass.
	if err := tt.Click("Expand all"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("Section 1.1") || !tt.HasText("Subsection 1.1.1") {
		t.Errorf("expand all missed deep levels; texts %q", tt.Texts())
	}

	// Entries stay live after folding.
	if err := tt.Click("Subsection 1.1.1"); err != nil {
		t.Fatal(err)
	}
	if tab.CurPage != 3 {
		t.Fatalf("CurPage = %d, want 3", tab.CurPage)
	}

	// Collapse all folds everything but keeps the top level.
	if err := tt.Click("Collapse all"); err != nil {
		t.Fatal(err)
	}
	if tt.HasText("Section 1.1") || tt.HasText("Subsection 1.1.1") {
		t.Errorf("collapse all left entries visible; texts %q", tt.Texts())
	}
	if !tt.HasText("Chapter 1") {
		t.Errorf("collapse all removed the top level; texts %q", tt.Texts())
	}
}

func TestSidebarWithoutDoc(t *testing.T) {
	s := chromeState(1)
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Row(c).Fill().Children(func() { sidebar(c, s) })
	}, 700, 600)
	if !tt.HasText("Page 1") || !tt.HasText("Page 5") {
		t.Fatalf("placeholder rows missing; texts %q", tt.Texts())
	}
	// Clicking a placeholder row navigates within the (unrendered) doc.
	if err := tt.Click("Page 2"); err != nil {
		t.Fatal(err)
	}
	if s.Tabs[0].CurPage != 1 {
		t.Fatalf("CurPage = %d, want 1", s.Tabs[0].CurPage)
	}
}

// TestGoToRow: the toolbar's page indicator opens the go-to field — a
// popover anchored under the indicator — a number navigates and closes
// it, garbage resets without navigating, out-of-range clamps, and Esc
// (in the field) closes.
func TestGoToRow(t *testing.T) {
	s := reproState(t, 5)
	tab := s.Active()
	tt := ui.NewTester(s.View, 900, 600)
	pumpToPage0(t, tt)

	// The status bar carries no page text any more; the indicator does.
	if tt.HasText("Page 1 of 5") {
		t.Fatalf("status bar still shows the page text; texts %q", tt.Texts())
	}
	if err := tt.Click("Go to page"); err != nil { // the toolbar indicator
		t.Fatal(err)
	}
	tt.Frame()
	if !s.ShowGoTo || !tt.HasText("of 5") {
		t.Fatalf("go-to field did not open; texts %q", tt.Texts())
	}

	// A valid number navigates (1-based) and closes the field.
	tt.Type("3")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if tab.CurPage != 2 {
		t.Fatalf("CurPage = %d, want 2", tab.CurPage)
	}
	if s.ShowGoTo {
		t.Fatal("Enter did not close the go-to field")
	}

	// Garbage resets without navigating (the field stays for a retry).
	if err := tt.Click("Go to page"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Type("zz")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if tab.CurPage != 2 {
		t.Fatalf("garbage input navigated to %d", tab.CurPage)
	}
	if !s.ShowGoTo {
		t.Fatal("garbage closed the field; it should stay for a retry")
	}

	// Out-of-range numbers clamp.
	tt.Type("99")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if tab.CurPage != 4 {
		t.Fatalf("CurPage = %d, want 4 (clamped)", tab.CurPage)
	}

	// Esc in the field closes it.
	if err := tt.Click("Go to page"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if s.ShowGoTo {
		t.Fatal("Esc did not close the go-to field")
	}

	// A press on another control closes it too (PressedOutside).
	if err := tt.Click("Go to page"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Zoom in"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if s.ShowGoTo {
		t.Fatal("a press elsewhere did not close the go-to field")
	}
}

// TestStatusBarChrome: what the slimmed bottom bar still carries — the
// fit-mode · zoom readout and the theme slider's three segments. The
// slider's click behavior lives in theme_ui_test.go.
func TestStatusBarChrome(t *testing.T) {
	s := chromeState(1)
	tt := ui.NewTester(func(c *ui.Context) { statusBar(c, s) }, 700, 80)

	if !tt.HasText("Fit Width · 100%") {
		t.Fatalf("fit/zoom readout missing; texts %q", tt.Texts())
	}
	for _, seg := range []string{"Theme: follow system", "Theme: light", "Theme: dark"} {
		if _, ok := tt.Find(seg); !ok {
			t.Errorf("theme slider segment %q missing", seg)
		}
	}
	if tt.HasText("Page 1 of 5") {
		t.Errorf("page text still in the status bar; texts %q", tt.Texts())
	}
}

func TestChromeEmptyState(t *testing.T) {
	s := chromeState(0)
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() {
			tabBar(c, s)
			toolbar(c, s)
			if s.ShowSidebar {
				sidebar(c, s)
			}
			statusBar(c, s)
		})
	}, 900, 600)

	if !tt.HasText("GoPDF") {
		t.Errorf("empty status bar missing the app name; texts %q", tt.Texts())
	}
	if !tt.HasText("No document open") {
		t.Errorf("empty sidebar missing its placeholder; texts %q", tt.Texts())
	}
}
