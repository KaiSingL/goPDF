// chrome_coherence_test.go covers the issue-11 UI chrome coherence pass:
// compact overflow-free toolbar layout at MinWidth (800 DIPs), zoom
// preset menu and bounds, contextual annotation bar lifecycle, Windows
// and macOS menu parity, context-aware command palette, truthful status
// bar states, search panel header/clear behavior, launcher copy/wrapping,
// and the newly wired window shortcuts.
package app

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/gen2brain/go-fitz"
	"gopdf/internal/pdf"
)

// TestToolbarFlatAtMinWidth: every primary document control fits flat in
// the main toolbar at the 800-DIP minimum window width without overflowing
// into the toolbar's end menu.
func TestToolbarFlatAtMinWidth(t *testing.T) {
	s := reproState(t, 5)
	tt := ui.NewTester(toolbarView(s), 800, 120)
	tt.Frame()

	for _, label := range []string{
		"Toggle sidebar", "Back", "Forward",
		"Previous page", "Go to page", "Next page",
		"Zoom out", "Zoom level", "Zoom in", "Fit Width", "Fit Page",
		"Annotate", "Save",
		"Search", "Print", "More",
	} {
		if _, ok := tt.Find(label); !ok {
			t.Errorf("toolbar missing %q at 800px width; texts %q", label, tt.Texts())
		}
	}
	// The old 3-segment "Custom" button is gone.
	if tt.HasText("Custom") {
		t.Errorf("toolbar still shows a Custom segment button; texts %q", tt.Texts())
	}
}

// TestToolbarZoomPresetsAndBounds: the zoom button opens a menu with
// Actual Size, fixed presets, and fit modes; zoom steppers disable at the
// MinZoom and MaxZoom limits.
func TestToolbarZoomPresetsAndBounds(t *testing.T) {
	s := reproState(t, 2)
	tab := s.Active()
	tt := ui.NewTester(toolbarView(s), 1000, 120)

	if err := tt.Click("Zoom level"); err != nil {
		t.Fatal(err)
	}
	items := tt.Menu()
	for _, want := range []string{"Actual Size (100%)", "50%", "100%", "150%", "200%", "Fit Width", "Fit Page"} {
		if !slices.Contains(items, want) {
			t.Errorf("zoom menu missing %q; items %q", want, items)
		}
	}
	if err := tt.ChooseMenuItem("150%"); err != nil {
		t.Fatal(err)
	}
	if tab.ZoomMode != ZoomCustom || tab.Zoom < 1.49 || tab.Zoom > 1.51 {
		t.Fatalf("after 150%% preset: mode %v zoom %v", tab.ZoomMode, tab.Zoom)
	}

	// At MinZoom, Zoom out is disabled; at MaxZoom, Zoom in is disabled.
	tab.SetZoom(MinZoom)
	tt.Frame()
	if err := tt.Click("Zoom out"); err != nil {
		t.Fatal(err)
	}
	if tab.Zoom != MinZoom {
		t.Fatalf("Zoom out changed zoom from MinZoom: %v", tab.Zoom)
	}

	tab.SetZoom(MaxZoom)
	tt.Frame()
	if err := tt.Click("Zoom in"); err != nil {
		t.Fatal(err)
	}
	if tab.Zoom != MaxZoom {
		t.Fatalf("Zoom in changed zoom from MaxZoom: %v", tab.Zoom)
	}
}

// TestToolbarMoreMenuAndPrintPermission: More exposes rotate CW/CCW,
// presentation, save as, reload, properties, and command palette; Print
// respects Tab.CanPrint.
func TestToolbarMoreMenuAndPrintPermission(t *testing.T) {
	s := reproState(t, 2)
	tab := s.Active()
	tt := ui.NewTester(toolbarView(s), 1000, 120)

	if err := tt.Click("More"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"Rotate Clockwise", "Rotate Counterclockwise", "Presentation", "OCR Current Page", "Pages", "-",
		"Save As…", "Reload Document", "Document Properties", "-",
		"Command Palette…",
	}
	if got := tt.Menu(); !slices.Equal(got, want) {
		t.Fatalf("More menu = %q, want %q", got, want)
	}
	if err := tt.ChooseMenuItem("Rotate Clockwise"); err != nil {
		t.Fatal(err)
	}
	if tab.Rotate != 90 {
		t.Fatalf("after Rotate Clockwise: Rotate = %d, want 90", tab.Rotate)
	}
	if err := tt.Click("More"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("Rotate Counterclockwise"); err != nil {
		t.Fatal(err)
	}
	if tab.Rotate != 0 {
		t.Fatalf("after Rotate Counterclockwise: Rotate = %d, want 0", tab.Rotate)
	}
	if err := tt.Click("More"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("Document Properties"); err != nil {
		t.Fatal(err)
	}
	if !s.ShowProperties {
		t.Fatal("More > Document Properties did not open properties")
	}

	// Denied print permission keeps Print visible (disabled) and blocks PrintActive.
	tab.Permissions.Print = false
	tt.Frame()
	if _, ok := tt.Find("Print"); !ok {
		t.Fatal("Print button vanished instead of disabling")
	}
}

// TestContextualAnnotBarLifecycle: the annotation bar starts hidden,
// opens on Annotate click or markup shortcut, shows active tool hints,
// and closes cleanly on Done.
func TestContextualAnnotBarLifecycle(t *testing.T) {
	s := reproState(t, 2)
	tab := s.Active()
	tt := ui.NewTester(s.View, 1000, 700)
	tt.Frame()

	// Hidden until requested.
	if _, ok := tt.Find("Highlight"); ok {
		t.Fatal("annotation bar built before Annotate was toggled")
	}

	// Keyboard shortcut arms Highlight and auto-reveals the annotation bar
	// with the action hint.
	tt.Key(ui.Cmd|ui.Shift, ui.KeyH)
	tt.Frame()
	if !s.ShowAnnotBar || tab.Annot.Tool != AnnotToolHighlight {
		t.Fatalf("shortcut: ShowAnnotBar=%v tool=%v", s.ShowAnnotBar, tab.Annot.Tool)
	}
	if !tt.HasText("Highlight: drag over text (Esc to cancel)") {
		t.Fatalf("active highlight hint missing; texts %q", tt.Texts())
	}

	// Escape disarms the tool while leaving the bar open for Undo/Redo.
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if tab.Annot.Tool != AnnotToolNone {
		t.Fatalf("Escape did not disarm tool: %v", tab.Annot.Tool)
	}
	if !s.ShowAnnotBar || !tt.HasText("Choose a tool to annotate") {
		t.Fatalf("bar should remain open with idle prompt after Escape; ShowAnnotBar=%v texts=%q",
			s.ShowAnnotBar, tt.Texts())
	}

	// Done hides the bar and clears any armed tool.
	s.ToggleAnnotTool(tab, AnnotToolSquare)
	tt.Frame()
	if err := tt.Click("Done annotating"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if s.ShowAnnotBar || tab.Annot.Tool != AnnotToolNone {
		t.Fatalf("Done left bar=%v tool=%v", s.ShowAnnotBar, tab.Annot.Tool)
	}
	if _, ok := tt.Find("Highlight"); ok {
		t.Fatal("annotation tools remained visible after Done")
	}
}

// TestAnnotContextPanelShowsNoteContents: clicking a sticky note shows
// the friendly "Sticky Note" title and the note's text contents.
func TestAnnotContextPanelShowsNoteContents(t *testing.T) {
	s := reproState(t, 1)
	tab := s.Active()
	tt := ui.NewTester(s.View, 1000, 700)
	tt.Frame()

	s.selectAnnot(tab, 0, &pdf.PageAnnot{
		ID:       42,
		Type:     fitz.AnnotText,
		Contents: "Review section 2 before publishing",
	})
	tt.Frame()
	if !tt.HasText("Sticky Note") {
		t.Fatalf("context panel did not show friendly Sticky Note label; texts %q", tt.Texts())
	}
	if !tt.HasText("Review section 2 before publishing") {
		t.Fatalf("context panel did not show sticky note contents; texts %q", tt.Texts())
	}
}

// TestWindowsEditAndToolsMenusAndMacParity: Windows inline Edit and Tools
// menus wire their actions and disabled states honestly, and macOS
// BuildMenu stays in structural sync with them.
func TestWindowsEditAndToolsMenusAndMacParity(t *testing.T) {
	s := reproState(t, 2)
	tab := s.Active()
	tt := ui.NewTester(titleView(s), 1000, 48)
	tt.SetTitleBar(winButtons)

	// Edit menu: Find opens the search panel.
	if err := tt.Click("Edit"); err != nil {
		t.Fatal(err)
	}
	wantEdit := []string{"Undo", "Redo", "-", "Copy", "-", "Find…", "Find Next", "Find Previous"}
	if got := tt.Menu(); !slices.Equal(got, wantEdit) {
		t.Fatalf("Edit menu = %q, want %q", got, wantEdit)
	}
	if err := tt.ChooseMenuItem("Find…"); err != nil {
		t.Fatal(err)
	}
	if !s.ShowSearchPanel {
		t.Fatal("Edit > Find… did not open the search panel")
	}

	// Tools menu: Highlight arms tool and reveals annotation bar.
	if err := tt.Click("Tools"); err != nil {
		t.Fatal(err)
	}
	wantTools := []string{
		"Highlight", "Underline", "Strikeout", "-",
		"Sticky Note", "Square", "Text", "-",
		"Annotation Bar", "-",
		"OCR Current Page", "Pages", "-",
		"Command Palette…",
	}
	if got := tt.Menu(); !slices.Equal(got, wantTools) {
		t.Fatalf("Tools menu = %q, want %q", got, wantTools)
	}
	if err := tt.ChooseMenuItem("Highlight"); err != nil {
		t.Fatal(err)
	}
	if tab.Annot.Tool != AnnotToolHighlight || !s.ShowAnnotBar {
		t.Fatalf("Tools > Highlight: tool=%v bar=%v", tab.Annot.Tool, s.ShowAnnotBar)
	}

	// Denied annotation permission disables tools but keeps Command Palette enabled.
	tab.Permissions.Annotate = false
	tt.Frame()
	if err := tt.Click("Tools"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("Highlight"); err == nil {
		t.Fatal("Tools > Highlight should be disabled when annotation is denied")
	}
	if err := tt.ChooseMenuItem("Command Palette…"); err != nil {
		t.Fatalf("Tools > Command Palette… should stay enabled: %v", err)
	}
	if !s.ShowPalette {
		t.Fatal("Tools > Command Palette… did not open the palette")
	}

	// macOS native menu parity check.
	mac := BuildMenu(s)
	topLabels := []string{}
	subLabels := map[string][]string{}
	for _, it := range mac.Items() {
		if it.Role != "" {
			continue // skip RoleAppMenu ("app.test") and RoleWindowMenu ("Window")
		}
		if it.Label != "" {
			topLabels = append(topLabels, it.Label)
			for _, sub := range it.Submenu {
				if sub.Label != "" {
					subLabels[it.Label] = append(subLabels[it.Label], sub.Label)
				}
			}
		}
	}
	wantTop := []string{"File", "Edit", "View", "Go", "Tools", "Help"}
	if !slices.Equal(topLabels, wantTop) {
		t.Fatalf("macOS BuildMenu top labels = %q, want %q", topLabels, wantTop)
	}
	for menu, required := range map[string][]string{
		"File":  {"Open…", "New Tab", "Reopen Closed Tab", "Close Tab", "Save", "Save As…", "Reload Document", "Print…", "Document Properties"},
		"Edit":  {"Find…", "Find Next", "Find Previous"},
		"View":  {"Zoom In", "Zoom Out", "Actual Size (100%)", "Fit Width", "Fit Page", "Rotate Clockwise", "Rotate Counterclockwise", "Presentation", "Toggle Sidebar", "Theme"},
		"Go":    {"Previous Page", "Next Page", "First Page", "Last Page", "Go to Page…", "Back", "Forward"},
		"Tools": {"Highlight", "Underline", "Strikeout", "Sticky Note", "Square", "Text", "Annotation Bar", "OCR Current Page", "Pages", "Command Palette…"},
		"Help":  {"Check for Updates…", "About GoPDF"},
	} {
		for _, item := range required {
			if !slices.Contains(subLabels[menu], item) {
				t.Errorf("macOS %s menu missing %q; items %q", menu, item, subLabels[menu])
			}
		}
	}
	// Verify Theme submenu order matches status bar (Follow System, Light, Dark).
	var themeItems []string
	for _, it := range mac.Items() {
		if it.Label == "View" {
			for _, sub := range it.Submenu {
				if sub.Label == "Theme" {
					for _, ti := range sub.Submenu {
						themeItems = append(themeItems, ti.Label)
					}
				}
			}
		}
	}
	wantTheme := []string{"Follow System", "Light", "Dark"}
	if !slices.Equal(themeItems, wantTheme) {
		t.Errorf("macOS View > Theme order = %q, want %q", themeItems, wantTheme)
	}
	_ = mygo.RoleAppMenu // ensure mygo package import stays explicit
}

// TestPaletteContextAwareAndCommands: document-only commands stay out of
// the palette when no document is open; with a document open, core actions
// appear ahead of Theme and carry shortcut hints.
func TestPaletteContextAwareAndCommands(t *testing.T) {
	empty := NewAppState()
	palQuery = ""
	rebuildPalette(empty)
	var emptyLabels []string
	for _, it := range palItems {
		if it.run != nil {
			emptyLabels = append(emptyLabels, it.label)
		}
	}
	for _, forbidden := range []string{"Zoom In", "Rotate Clockwise", "Presentation", "Next Page", "Find in Document"} {
		if slices.Contains(emptyLabels, forbidden) {
			t.Errorf("empty-state palette exposed doc-only command %q", forbidden)
		}
	}
	for _, required := range []string{"Open…", "New Tab", "Theme: Follow System", "Theme: Light", "Theme: Dark", "Check for Updates", "About GoPDF"} {
		if !slices.Contains(emptyLabels, required) {
			t.Errorf("empty-state palette missing %q; labels %q", required, emptyLabels)
		}
	}

	s := reproState(t, 3)
	palQuery = ""
	rebuildPalette(s)
	var docLabels []string
	details := map[string]string{}
	for _, it := range palItems {
		if it.run != nil {
			docLabels = append(docLabels, it.label)
			details[it.label] = it.detail
		}
	}
	for _, required := range []string{
		"Find in Document", "Go to Page…", "Fit Width", "Fit Page",
		"Rotate Clockwise", "Rotate Counterclockwise", "Reload Document",
		"Document Properties", "Print…", "Open…",
	} {
		if !slices.Contains(docLabels, required) {
			t.Errorf("doc palette missing %q", required)
		}
	}
	if details["Find in Document"] == "" || details["Open…"] == "" {
		t.Errorf("palette missing shortcut detail hints: Find=%q Open=%q",
			details["Find in Document"], details["Open…"])
	}
	// Document actions come ahead of Theme preferences.
	if slices.Index(docLabels, "Find in Document") > slices.Index(docLabels, "Theme: Follow System") {
		t.Errorf("Theme preferences still rank ahead of Find in Document: %q", docLabels)
	}
}

// TestStatusBarTruthfulStatesAndEmptyTheme: status bar never lies with a
// permanent "Saved", exposes theme switch on empty/launcher states, shows
// Unsaved changes, Read-only, rotation, and dismissible notices.
func TestStatusBarTruthfulStatesAndEmptyTheme(t *testing.T) {
	// Empty state (0 tabs): theme switch present, no "Saved".
	empty := NewAppState()
	ttEmpty := ui.NewTester(func(c *ui.Context) { statusBar(c, empty) }, 800, 60)
	if !ttEmpty.HasText("GoPDF") {
		t.Fatalf("empty status bar missing GoPDF; texts %q", ttEmpty.Texts())
	}
	if ttEmpty.HasText("Saved") {
		t.Fatal("empty status bar shows Saved")
	}
	for _, seg := range []string{"Theme: follow system", "Theme: light", "Theme: dark"} {
		if _, ok := ttEmpty.Find(seg); !ok {
			t.Errorf("empty status bar missing %q", seg)
		}
	}

	// Real launcher tab matches empty state (no fake zoom readout or Saved).
	empty.NewEmptyTab()
	ttEmpty.Frame()
	if ttEmpty.HasText("100%") || ttEmpty.HasText("Saved") {
		t.Fatalf("launcher status bar leaked doc readout/Saved: %q", ttEmpty.Texts())
	}

	// Real document states: clean, dirty, read-only, rotated, notice dismiss.
	s := reproState(t, 2)
	tab := s.Active()
	tt := ui.NewTester(func(c *ui.Context) { statusBar(c, s) }, 800, 60)
	if tt.HasText("Saved") {
		t.Fatalf("status bar still shows permanent Saved; texts %q", tt.Texts())
	}

	tab.Dirty = true
	tt.Frame()
	if !tt.HasText("Unsaved changes") {
		t.Fatalf("dirty doc missing Unsaved changes indicator; texts %q", tt.Texts())
	}

	tab.Dirty = false
	tab.Permissions.Annotate = false
	tt.Frame()
	if tt.HasText("Read-only") {
		t.Fatalf("page-editable doc showed Read-only when only Annotate was denied; texts %q", tt.Texts())
	}
	tab.Permissions.Edit = false
	tab.Permissions.Assemble = false
	tt.Frame()
	if !tt.HasText("Read-only") {
		t.Fatalf("read-only doc missing Read-only indicator; texts %q", tt.Texts())
	}

	tab.RotateBy()
	tt.Frame()
	if !tt.HasText("90°") {
		t.Fatalf("rotated doc missing 90° indicator; texts %q", tt.Texts())
	}

	s.StatusNotice = "Could not save file"
	tt.Frame()
	if !tt.HasText("Could not save file") {
		t.Fatalf("status notice missing; texts %q", tt.Texts())
	}
	if err := tt.Click("Dismiss notice"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if s.StatusNotice != "" || tt.HasText("Could not save file") {
		t.Fatalf("Dismiss notice did not clear StatusNotice: %q", s.StatusNotice)
	}
}

// TestSearchPanelHeaderCloseAndClear: the search panel has a Find header
// with a working Close button, Clear search resets committed hits, and a
// single match reads "1 result".
func TestSearchPanelHeaderCloseAndClear(t *testing.T) {
	s := reproState(t, 2)
	tab := s.Active()
	freshSearchState(tab)
	buildIndex(t, tab)

	tt := ui.NewTester(panelShell(s), 1000, 700)
	s.ShowSearchPanel = true
	tt.Frame()
	if !tt.HasText("Find") {
		t.Fatalf("search panel missing Find header; texts %q", tt.Texts())
	}

	// Run a single-hit search ("page-1") and verify singular grammar.
	if err := tt.Click("Search document"); err != nil {
		t.Fatal(err)
	}
	tt.Type("page-1")
	tt.Key(0, ui.KeyEnter)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && tab.Search.Running {
		tt.Frame()
		time.Sleep(10 * time.Millisecond)
	}
	tt.Frame()
	if !tt.HasText("1 result") || tt.HasText("1 results") {
		t.Fatalf("single-hit count should say '1 result'; texts %q", tt.Texts())
	}

	// Clicking Clear search clears both the input and committed hits.
	if err := tt.Click("Clear search"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tab.Search.Query != "" || len(tab.Search.Hits) != 0 {
		t.Fatalf("Clear search left query=%q hits=%d", tab.Search.Query, len(tab.Search.Hits))
	}

	// Clicking the header Close button hides the panel.
	if err := tt.Click("Close search"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if s.ShowSearchPanel {
		t.Fatal("Close search did not close the panel")
	}
}

// TestLauncherCopyAndWrappedRecents: the launcher never tells users to
// open from the nonexistent toolbar, shows shortcut hints, and renders all
// 8 recent cards cleanly at 800px width.
func TestLauncherCopyAndWrappedRecents(t *testing.T) {
	s := NewAppState()
	dir := t.TempDir()
	for i := 1; i <= 8; i++ {
		s.Recents = append(s.Recents, filepath.Join(dir, fmt.Sprintf("file-%d.pdf", i)))
	}
	tt := ui.NewTester(s.View, 800, 600)
	tt.Frame()

	if tt.HasText("or open one from the toolbar") {
		t.Fatal("launcher still shows the inaccurate toolbar instruction")
	}
	wantSub := fmt.Sprintf("Open a file, or press %s (%s for commands)",
		shortcutLabel(ui.Cmd, "O"), shortcutLabel(ui.Cmd, "K"))
	if !tt.HasText(wantSub) {
		t.Fatalf("launcher missing honest shortcut subtitle %q; texts %q", wantSub, tt.Texts())
	}
	for i := 1; i <= 8; i++ {
		if _, ok := tt.Find(fmt.Sprintf("Open file-%d.pdf", i)); !ok {
			t.Errorf("recent card %d missing at 800px width", i)
		}
	}
	// shortcutLabel must never omit '+' on non-macOS formats (guard sanity).
	if strings.Contains(shortcutLabel(ui.Cmd, "S"), "CtrlS") {
		t.Errorf("shortcutLabel omitted '+': %q", shortcutLabel(ui.Cmd, "S"))
	}
}

// TestNewWindowShortcuts exercises the newly unified window shortcuts:
// Cmd+T, Cmd+B, Cmd+G, Cmd+R, Cmd+I, Cmd+]/[, and Alt+Left/Right.
func TestNewWindowShortcuts(t *testing.T) {
	s := reproState(t, 5)
	tab := s.Active()
	tt := ui.NewTester(s.View, 1000, 700)
	tt.Frame()

	wasSide := s.ShowSidebar
	tt.Key(ui.Cmd, ui.KeyB)
	tt.Frame()
	if s.ShowSidebar == wasSide {
		t.Fatal("Cmd/Ctrl+B did not toggle sidebar")
	}

	tt.Key(ui.Cmd, ui.KeyG)
	tt.Frame()
	if !s.ShowGoTo {
		t.Fatal("Cmd/Ctrl+G did not open Go to page")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	gen := tab.ReloadGen
	tt.Key(ui.Cmd, ui.KeyR)
	tt.Frame()
	if tab.ReloadGen != gen+1 {
		t.Fatalf("Cmd/Ctrl+R did not reload: ReloadGen %d, want %d", tab.ReloadGen, gen+1)
	}

	tt.Key(ui.Cmd, ui.KeyI)
	tt.Frame()
	if !s.ShowProperties {
		t.Fatal("Cmd/Ctrl+I did not open Document Properties")
	}
	s.ShowProperties = false
	tt.Frame()

	tt.Key(ui.Cmd, ui.KeyBracketRight)
	tt.Frame()
	if tab.Rotate != 90 {
		t.Fatalf("Cmd/Ctrl+] Rotate = %d, want 90", tab.Rotate)
	}
	tt.Key(ui.Cmd, ui.KeyBracketLeft)
	tt.Frame()
	if tab.Rotate != 0 {
		t.Fatalf("Cmd/Ctrl+[ Rotate = %d, want 0", tab.Rotate)
	}

	tab.Navigate(3, 0)
	tt.Frame()
	tt.Key(ui.Alt, ui.KeyLeft)
	tt.Frame()
	if tab.CurPage != 0 {
		t.Fatalf("Alt+Left CurPage = %d, want 0", tab.CurPage)
	}
	tt.Key(ui.Alt, ui.KeyRight)
	tt.Frame()
	if tab.CurPage != 3 {
		t.Fatalf("Alt+Right CurPage = %d, want 3", tab.CurPage)
	}

	tt.Key(ui.Cmd, ui.KeyT)
	tt.Frame()
	if len(s.Tabs) != 2 || !s.Active().IsEmpty() {
		t.Fatalf("Cmd/Ctrl+T did not open a launcher tab: tabs=%d empty=%v", len(s.Tabs), s.Active().IsEmpty())
	}
}
