// ocrpanel_test.go covers the issue-10 OCR flow (ocr.go, ocrpanel.go):
// the More menu's OCR Current Page item and the palette command start
// the job, the panel runs Running -> Done through the injectable
// ocrRecognize seam, the Copy action writes the clipboard (and is
// refused without the copy permission), a page change reruns, stale
// results die on the tab, and the right utility panel is shared with
// Find (one slot, one mode).
package app

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"gopdf/internal/ocr"
	"gopdf/internal/pdf"
)

// fakeOCR replaces the ocrRecognize seam for one test: recognizes any
// input as the given text, recording the calls. Restored on cleanup.
func fakeOCR(t *testing.T, text string, err error) *ocrCalls {
	t.Helper()
	calls := &ocrCalls{}
	prev := ocrRecognize
	ocrRecognize = func(png []byte) (string, error) {
		calls.mu.Lock()
		calls.n++
		calls.lastLen = len(png)
		calls.mu.Unlock()
		return text, err
	}
	t.Cleanup(func() { ocrRecognize = prev })
	return calls
}

// ocrCalls records what the fake recognize saw.
type ocrCalls struct {
	mu      sync.Mutex
	n       int
	lastLen int
}

// count snapshots the call count.
func (c *ocrCalls) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// freshOCRState drops the OCR panel's per-tab caches, like
// freshSearchState: tab IDs are numbered per counter and a recycled
// "tab-N" must not inherit an earlier test's text storage.
func freshOCRState(tab *Tab) {
	delete(ocrTexts, tab.ID)
}

// pumpOCR advances frames until the tab's OCR phase leaves Running or
// the deadline passes (the render callback and the recognize goroutine
// land through the frame-drained queue in tests). settling advances the
// Tester's clock past the panel's slide so the panel's controls are on
// screen and clickable.
func pumpOCR(t *testing.T, tt *ui.Tester, tab *Tab, want OCRPhase, d time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tab.OCR.Phase == want {
			tt.Advance(400 * time.Millisecond) // let the panel's slide settle
			tt.Frame()
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return tab.OCR.Phase == want
}

// ocrText returns the OCR text area's committed value (the access
// tree's Value of the "Recognized text" field; the painted glyphs are
// not a Text node, like every text input).
func ocrPanelText(t *testing.T, tt *ui.Tester) string {
	t.Helper()
	a, ok := tt.Access("Recognized text")
	if !ok {
		return ""
	}
	return a.Value
}

// ocrCopyEnabled reports the Copy button's Disabled state.
func ocrCopyEnabled(t *testing.T, tt *ui.Tester) (bool, bool) {
	t.Helper()
	a, ok := tt.Access("Copy OCR text")
	if !ok {
		return false, false
	}
	return !a.Disabled, true
}

// triggerOCR picks the More menu's OCR Current Page item: the chrome's
// document-tool entry point for OCR. The palette command and the
// Cmd/Ctrl+Shift+O shortcut are the other routes (TestOCRRerunOnPageChange,
// TestOCRShortcut); the Tools menu item is covered with the other menus.
func triggerOCR(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if err := tt.Click("More"); err != nil {
		t.Fatalf("More menu missing: %v", err)
	}
	if err := tt.ChooseMenuItem("OCR Current Page"); err != nil {
		t.Fatalf("More > OCR Current Page: %v", err)
	}
}

// TestOCRDPI locks the recognition render geometry: ~200 DPI target,
// lowered so the longest side stays under the Windows-friendly cap, and
// floored at the pdf package's minimum DPI.
func TestOCRDPI(t *testing.T) {
	cases := []struct {
		w, h float64
		want int
		note string
	}{
		{612, 792, 181, "US Letter: 792pt at 200 DPI is 2200px, over the cap"},
		{595, 842, 171, "A4 portrait: same cap arithmetic"},
		{100, 100, 200, "a small page keeps the target"},
		{3370, 2384, 42, "an A0 poster shrinks to the cap"},
		{5000, 100, 36, "a giant strip floors at pdf.MinDPI"},
	}
	for _, c := range cases {
		if got := ocrDPI(c.w, c.h); got != c.want {
			t.Errorf("ocrDPI(%g, %g) = %d, want %d (%s)", c.w, c.h, got, c.want, c.note)
		}
		// The cap itself must hold wherever the floor does not bind (the
		// floored giant strip may exceed it by design; documented in
		// ocr.go).
		dpi := float64(ocrDPI(c.w, c.h))
		if c.want != pdf.MinDPI && max(c.w, c.h)/72*dpi > ocrMaxPixels+1 {
			t.Errorf("ocrDPI(%g, %g) = %v exceeds the %d px cap", c.w, c.h, dpi, ocrMaxPixels)
		}
	}
}

// TestOCRButtonRunsPanel: the More menu's OCR Current Page item opens
// the panel and drives Running -> Done with the seam's text; the header
// names the page; the text area shows the words.
func TestOCRButtonRunsPanel(t *testing.T) {
	s := reproState(t, 3) // real doc: the render pipeline is live
	tab := s.Active()
	freshOCRState(tab)
	calls := fakeOCR(t, "The quick brown fox\njumps over the lazy dog", nil)

	tt := ui.NewTester(s.View, 1200, 700)
	triggerOCR(t, tt)
	if !s.ShowOCRPanel {
		t.Fatal("the OCR menu item did not open the panel")
	}
	if tab.OCR.Phase != OCRRunning {
		t.Fatalf("after trigger: phase %d, want Running", tab.OCR.Phase)
	}
	if !tt.HasText("Recognizing…") {
		t.Fatalf("running state missing; texts %q", tt.Texts())
	}
	if ok := pumpOCR(t, tt, tab, OCRDone, 5*time.Second); !ok {
		t.Fatalf("phase %d after the deadline, want Done", tab.OCR.Phase)
	}
	if calls.count() < 1 {
		t.Fatal("the recognize seam never ran")
	}
	if calls.lastLen == 0 {
		t.Fatal("the seam received an empty PNG")
	}
	if !tt.HasText("OCR text") || !tt.HasText("Page 1") {
		t.Fatalf("panel header missing; texts %q", tt.Texts())
	}
	if got := ocrPanelText(t, tt); !strings.Contains(got, "quick") || !strings.Contains(got, "dog") {
		t.Fatalf("recognized text = %q", got)
	}
	// The result is cached for the session: triggering OCR again on the
	// same page shows the text at once, with no new job behind it.
	n := calls.count()
	triggerOCR(t, tt)
	if tab.OCR.Phase != OCRDone || calls.count() != n {
		t.Fatalf("same-page trigger reran: phase %d calls %d (had %d)", tab.OCR.Phase, calls.count(), n)
	}
	tt.Frame()
	tt.Advance(400 * time.Millisecond)
	tt.Frame()
	if got := ocrPanelText(t, tt); !strings.Contains(got, "lazy") {
		t.Fatalf("cached text vanished: %q", got)
	}

	// Closing and re-opening the panel keeps the text too (the state
	// lives in the tab, not the panel). The mode is set alongside the
	// flag so the direct toggle does not depend on the earlier opener.
	s.ShowOCRPanel = false
	tt.Frame()
	tt.Frame()
	s.RightMode = RightOCR
	s.ShowOCRPanel = true
	tt.Frame()
	tt.Advance(400 * time.Millisecond)
	tt.Frame()
	if calls.count() != n {
		t.Fatalf("re-opening the panel reran OCR (%d calls, had %d)", calls.count(), n)
	}
	if got := ocrPanelText(t, tt); !strings.Contains(got, "lazy") {
		t.Fatalf("cached text vanished after a panel toggle: %q", got)
	}
}

// TestOCRCopyButton: Copy writes the recognized text to the clipboard
// (through the Tester's clipboard) and is refused, with a notice, when
// the document denies the copy permission.
func TestOCRCopyButton(t *testing.T) {
	s := reproState(t, 1)
	tab := s.Active()
	freshOCRState(tab)
	fakeOCR(t, "copy me", nil)

	tt := ui.NewTester(s.View, 1200, 700)
	triggerOCR(t, tt)
	if ok := pumpOCR(t, tt, tab, OCRDone, 5*time.Second); !ok {
		t.Fatalf("phase %d, want Done", tab.OCR.Phase)
	}
	if err := tt.Click("Copy"); err != nil {
		t.Fatalf("Copy click: %v", err)
	}
	if got := tt.Clipboard(); got != "copy me" {
		t.Fatalf("clipboard = %q, want %q", got, "copy me")
	}

	// Denied copy permission: the button is disabled (the access tree
	// says so) and its action never runs, so the restricted text never
	// reaches the clipboard even though the press lands on it.
	tab.Permissions.Copy = false
	tt.Frame()
	if enabled, ok := ocrCopyEnabled(t, tt); !ok || enabled {
		t.Fatalf("Copy enabled without the permission: %v %v", enabled, ok)
	}
	if err := tt.Click("Copy"); err != nil {
		t.Logf("click on the disabled Copy: %v (fine, the action must not run)", err)
	}
	tt.Frame()
	if got := tt.Clipboard(); got != "copy me" {
		t.Fatalf("clipboard changed to %q without the permission", got)
	}
}

// TestOCREmptyAndErrorStates: an empty recognition shows the done-empty
// notice; a failure shows the error and the status-bar notice.
func TestOCREmptyAndErrorStates(t *testing.T) {
	s := reproState(t, 1)
	tab := s.Active()
	freshOCRState(tab)
	fakeOCR(t, "   \n  \n", nil) // all whitespace: done-empty

	tt := ui.NewTester(s.View, 1200, 700)
	triggerOCR(t, tt)
	if ok := pumpOCR(t, tt, tab, OCRDone, 5*time.Second); !ok {
		t.Fatalf("phase %d, want Done", tab.OCR.Phase)
	}
	if !tt.HasText("No text found on this page.") {
		t.Fatalf("done-empty notice missing; texts %q", tt.Texts())
	}
	if tab.OCR.Text != "" {
		t.Fatalf("normalized text = %q, want empty", tab.OCR.Text)
	}

	// A failure: the panel names it, the status bar carries it too.
	fakeOCR(t, "", fmt.Errorf("engine exploded"))
	triggerOCR(t, tt)
	if ok := pumpOCR(t, tt, tab, OCRError, 5*time.Second); !ok {
		t.Fatalf("phase %d, want Error", tab.OCR.Phase)
	}
	if !tt.HasText("engine exploded") {
		t.Fatalf("the panel lost the error; texts %q", tt.Texts())
	}
	if s.StatusNotice == "" || !strings.Contains(s.StatusNotice, "engine exploded") {
		t.Fatalf("status notice = %q, want the OCR failure", s.StatusNotice)
	}
}

// TestOCRRerunOnPageChange: triggering OCR on a different page reruns
// for that page and replaces the text.
func TestOCRRerunOnPageChange(t *testing.T) {
	s := reproState(t, 3)
	tab := s.Active()
	freshOCRState(tab)
	calls := fakeOCR(t, "first page words", nil)

	tt := ui.NewTester(s.View, 1200, 700)
	triggerOCR(t, tt)
	if ok := pumpOCR(t, tt, tab, OCRDone, 5*time.Second); !ok {
		t.Fatalf("phase %d, want Done", tab.OCR.Phase)
	}
	if tab.OCR.Page != 0 || !strings.Contains(ocrPanelText(t, tt), "first page words") {
		t.Fatalf("first run wrong: page %d text %q", tab.OCR.Page, ocrPanelText(t, tt))
	}

	// The palette's command on page 2 reruns for page 2.
	fakeOCR(t, "second page words", nil)
	tab.Navigate(1, 0)
	tt.Frame()
	tt.Key(ui.Cmd, ui.KeyK)
	tt.Frame()
	tt.Type("ocr")
	tt.Key(0, ui.KeyEnter)
	if tab.OCR.Phase != OCRRunning {
		t.Fatalf("palette command did not rerun: phase %d", tab.OCR.Phase)
	}
	if ok := pumpOCR(t, tt, tab, OCRDone, 5*time.Second); !ok {
		t.Fatalf("phase %d, want Done", tab.OCR.Phase)
	}
	if tab.OCR.Page != 1 || !strings.Contains(ocrPanelText(t, tt), "second page words") {
		t.Fatalf("rerun wrong: page %d text %q", tab.OCR.Page, ocrPanelText(t, tt))
	}
	if strings.Contains(ocrPanelText(t, tt), "first page words") {
		t.Fatalf("the old page's text still shows: %q", ocrPanelText(t, tt))
	}
	if calls.count() < 1 {
		t.Fatal("the first recognize never ran")
	}
}

// TestOCRStaleDroppedOnClose: a job whose tab closes mid-flight dies:
// the late reply lands nowhere (no panic, no state write).
func TestOCRStaleDroppedOnClose(t *testing.T) {
	s := reproState(t, 2)
	tab := s.Active()
	freshOCRState(tab)

	// A recognize that answers only after the test closes the tab: the
	// finish hop must find nothing.
	late := make(chan struct{})
	prev := ocrRecognize
	ocrRecognize = func(png []byte) (string, error) {
		<-late
		return "late text", nil
	}
	t.Cleanup(func() { ocrRecognize = prev })

	tt := ui.NewTester(s.View, 1200, 700)
	triggerOCR(t, tt)
	if tab.OCR.Phase != OCRRunning {
		t.Fatalf("phase %d, want Running", tab.OCR.Phase)
	}
	// Close the tab while the job is in flight, then let the reply go.
	s.CloseTab(tab.ID)
	close(late)
	// Pump: the drained closure runs and must be a no-op.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		time.Sleep(10 * time.Millisecond)
	}
	for _, other := range s.Tabs {
		if other.OCR.Phase == OCRDone || other.OCR.Text != "" {
			t.Fatalf("a stale OCR result landed: %+v", other.OCR)
		}
	}
}

// TestOCRLandsInSwitchedAwayTab: a job whose tab the user switched away
// from still lands there (its state is per-tab, not per-active-tab); the
// panel shows it when the tab comes back, straight from the cache.
func TestOCRLandsInSwitchedAwayTab(t *testing.T) {
	s := NewAppState()
	pathA, pathB := genTestPDF(t, 2), genTestPDF(t, 1)
	tabA, err := s.OpenTab(pathA)
	if err != nil {
		t.Fatal(err)
	}
	tabB, err := s.OpenTab(pathB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.CloseTab(tabA.ID); s.CloseTab(tabB.ID) })
	freshOCRState(tabA)
	fakeOCR(t, "background tab text", nil)

	tt := ui.NewTester(s.View, 1200, 700)
	s.StartOCR(tabA) // tabA is background already (tabB is active)
	tt.Frame()
	if tabA.OCR.Phase != OCRRunning {
		t.Fatalf("background tab's job did not start: %d", tabA.OCR.Phase)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && tabA.OCR.Phase == OCRRunning {
		tt.Frame()
		time.Sleep(10 * time.Millisecond)
	}
	if tabA.OCR.Phase != OCRDone || tabA.OCR.Text != "background tab text" {
		t.Fatalf("background tab's result did not land: %+v", tabA.OCR)
	}
}

// TestOCREngineUnavailable: the engine-unavailable failure gets its own
// panel phrasing and status notice.
func TestOCREngineUnavailable(t *testing.T) {
	s := reproState(t, 1)
	tab := s.Active()
	freshOCRState(tab)
	fakeOCR(t, "", ocr.ErrUnsupported)

	tt := ui.NewTester(s.View, 1200, 700)
	triggerOCR(t, tt)
	if ok := pumpOCR(t, tt, tab, OCRError, 5*time.Second); !ok {
		t.Fatalf("phase %d, want Error", tab.OCR.Phase)
	}
	if !tt.HasText("OCR is not available on this system.") {
		t.Fatalf("the unavailable phrasing missing; texts %q", tt.Texts())
	}
	if s.StatusNotice != "OCR is not available on this system" {
		t.Fatalf("status notice = %q", s.StatusNotice)
	}
}

// TestOCRSharedRightPanel: Find and OCR share the right utility panel
// slot (one slot, one mode): opening OCR closes Find, opening Find
// closes OCR, and the close buttons / Escape close the active mode.
func TestOCRSharedRightPanel(t *testing.T) {
	s := reproState(t, 2)
	tab := s.Active()
	freshSearchState(tab)
	freshOCRState(tab)
	buildIndex(t, tab)
	fakeOCR(t, "ocr words here", nil)

	tt := ui.NewTester(s.View, 1200, 700)
	// Ctrl+F opens the search panel first.
	tt.Key(ui.Cmd, ui.KeyF)
	if !s.ShowSearchPanel || !tt.HasText("Search document") {
		t.Fatalf("Ctrl+F did not open the search panel: flag %v texts %q", s.ShowSearchPanel, tt.Texts())
	}
	// OCR takes the slot over: Find closes, OCR renders in its place.
	triggerOCR(t, tt)
	if !s.ShowOCRPanel || s.ShowSearchPanel {
		t.Fatalf("OCR did not take the shared slot: search %v ocr %v", s.ShowSearchPanel, s.ShowOCRPanel)
	}
	if ok := pumpOCR(t, tt, tab, OCRDone, 5*time.Second); !ok {
		t.Fatalf("phase %d, want Done", tab.OCR.Phase)
	}
	if !strings.Contains(ocrPanelText(t, tt), "ocr words here") {
		t.Fatalf("OCR text missing: %q", ocrPanelText(t, tt))
	}
	if tt.HasText("Search document") {
		t.Fatalf("Find still built beside OCR; texts %q", tt.Texts())
	}
	// Ctrl+F opens Find again and closes OCR.
	tt.Key(ui.Cmd, ui.KeyF)
	if !s.ShowSearchPanel || s.ShowOCRPanel {
		t.Fatalf("Ctrl+F did not take the slot back: search %v ocr %v", s.ShowSearchPanel, s.ShowOCRPanel)
	}
	// The Find close button closes the active panel.
	if err := tt.Click("Close search"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if s.ShowSearchPanel {
		t.Fatal("Close search left the panel open")
	}
	// OCR again via the shortcut: the Close OCR button closes it.
	tt.Key(ui.Cmd|ui.Shift, ui.KeyO)
	tt.Frame()
	if !s.ShowOCRPanel {
		t.Fatal("Cmd/Ctrl+Shift+O did not open the OCR panel")
	}
	if err := tt.Click("Close OCR"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	// Mid-glide (halfway through the 200 ms slide-out) the departing panel
	// still renders as itself: the Find panel must never flash in its place
	// as the OCR panel leaves (the RightMode contract, view.go).
	tt.Advance(100 * time.Millisecond)
	tt.Frame()
	if tt.HasText("Search document") || tt.HasText("Close search") {
		t.Fatalf("Find content flashed during the OCR panel's exit glide; texts %q", tt.Texts())
	}
	tt.Advance(400 * time.Millisecond)
	tt.Frame()
	if s.ShowOCRPanel {
		t.Fatal("Close OCR left the panel open")
	}
	if tt.HasText("OCR text") {
		t.Fatalf("OCR panel content stayed after the slide-out; texts %q", tt.Texts())
	}
	// Escape closes the OCR panel too (the shortcut cascade).
	tt.Key(ui.Cmd|ui.Shift, ui.KeyO)
	tt.Frame()
	if !s.ShowOCRPanel {
		t.Fatal("the shortcut did not reopen the OCR panel")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if s.ShowOCRPanel {
		t.Fatal("Escape did not close the OCR panel")
	}
	tt.Frame()
	tt.Frame()
}

// TestOCRShortcut: Cmd/Ctrl+Shift+O starts the job on the active tab.
func TestOCRShortcut(t *testing.T) {
	s := reproState(t, 1)
	tab := s.Active()
	freshOCRState(tab)
	fakeOCR(t, "shortcut text", nil)

	tt := ui.NewTester(s.View, 1200, 700)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyO)
	if !s.ShowOCRPanel || tab.OCR.Phase != OCRRunning {
		t.Fatalf("Cmd/Ctrl+Shift+O did not start OCR: flag %v phase %d", s.ShowOCRPanel, tab.OCR.Phase)
	}
	if ok := pumpOCR(t, tt, tab, OCRDone, 5*time.Second); !ok {
		t.Fatalf("phase %d, want Done", tab.OCR.Phase)
	}
	if !strings.Contains(ocrPanelText(t, tt), "shortcut text") {
		t.Fatalf("shortcut result missing: %q", ocrPanelText(t, tt))
	}
}
