// Package app holds the reader's state and its MyGo native-UI views.
//
// # Threading rules (see also the mygo-maintenance skill)
//
//   - AppState and everything reachable from it is mutated on the UI thread
//     only: from the view (event queries) or from inside Window.Update.
//   - pdf.Doc callbacks arrive on a worker goroutine. They must only store
//     results into AppState from inside Window.Update, after re-checking
//     that the tab still exists and is still the intended target.
//   - Never store ui.Element values in AppState: elements expire between
//     build passes. Store plain data (and ui.Handle values in view files).
package app

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"

	"gopdf/internal/pdf"
)

// ZoomMode selects how Tab.Zoom is interpreted.
type ZoomMode int

const (
	ZoomFitWidth ZoomMode = iota // zoom so the page fills the viewport width
	ZoomFitPage                  // zoom so the whole page is visible
	ZoomCustom                   // use Tab.Zoom literally
)

// SidebarTab selects the sidebar panel.
type SidebarTab int

const (
	SidebarThumbnails SidebarTab = iota
	SidebarOutline
)

// Zoom limits per spec §5 (25%–400%) and the multiplier per zoom step.
const (
	MinZoom  = 0.25
	MaxZoom  = 4.0
	ZoomStep = 1.2
)

// SidebarWidth is the sidebar width in DIPs (spec §4: 280px).
const SidebarWidth = 280.0

// Page-image budgets. defaultCacheBytes is a tab's starting budget — room
// for the visible pages and their neighbors at ordinary zoom. A settled
// render larger than half the budget raises it adaptively (viewer.go, up
// to maxCacheBytes), so scrolling at extreme zoom keeps every page it
// showed cached exactly as before.
const (
	defaultCacheBytes int64 = 128 << 20
	maxCacheBytes     int64 = 256 << 20
)

// SearchState is the in-document search state of one tab.
type SearchState struct {
	Query   string
	Running bool // index build or search in flight
	Hits    []pdf.SearchHit
	Current int // index into Hits; -1 when no hit selected
}

// OCRPhase is where one tab's OCR job stands (ocrpanel.go, issue 10).
type OCRPhase int

const (
	OCREmpty   OCRPhase = iota // nothing recognized yet (the idle state)
	OCRRunning                 // a recognition job is in flight
	OCRDone                    // recognized; Text holds the page's text
	OCRError                   // recognition failed; Err holds why
)

// OCRState is the OCR state of one tab (ocrpanel.go): the page whose
// text the panel shows, the session-cached recognition text, and the
// generation counter that drops results from jobs the tab left behind
// (a newer run, the tab closed). Plain data only (state.go threading
// rules); the recognize call itself runs on a plain goroutine, never the
// doc worker (sysocr does not touch the fitz document).
type OCRState struct {
	Phase OCRPhase
	Page  int    // the page the text belongs to (0-based)
	Text  string // the recognized text of Page; kept for the session
	Err   string // the failure the panel shows (OCRError)

	gen uint64 // job generation: stale replies die on it
}

// SelectionState is the text-selection state of one tab (selection.go;
// UI thread only — pointer events and the worker hop land there). The
// drag geometry is page space (points, WITH the box origin, unrotated),
// so a selection survives zoom, rotation and scrolling; the painted
// geometry is the exact MuPDF quads the worker returned.
type SelectionState struct {
	Active   bool // a selection exists (drag in progress or finished)
	Dragging bool // the button is still down
	Page     int
	Anchor   [2]float64 // press point, page space
	Cur      [2]float64 // current drag point, page space (clamped)

	Quads    []pdf.HitRect // exact fz_highlight_selection quads
	Text     string        // fz_copy_selection text of the same range
	resolved bool          // the worker answered the latest request
	gen      uint64        // request generation: stale replies die on it
}

// HistoryEntry is one back/forward navigation stop.
type HistoryEntry struct {
	Page    int
	OffsetY float64 // viewer scroll offset when the entry was recorded
}

// TabPermissions snapshots what the tab's document allows, taken once at
// open from the pdf.Doc permission snapshot (pdf/password.go) so it
// survives even after the doc closed.
type TabPermissions struct {
	Annotate bool
	Print    bool
	Copy     bool
	Edit     bool
	Assemble bool
}

// Tab is one open document in a tab (spec §6).
type Tab struct {
	ID       string
	Path     string
	Title    string
	Doc      *pdf.Doc
	NumPages int
	CurPage  int
	Zoom     float64 // last computed zoom factor; the source of truth for ZoomCustom
	ZoomMode ZoomMode
	Rotate   int // 0 | 90 | 180 | 270

	// Permissions is the open-time snapshot of what the document allows
	// (all true for unencrypted files).
	Permissions TabPermissions

	History []HistoryEntry // back stack (oldest first)
	Future  []HistoryEntry // forward stack

	Search   SearchState
	Sel      SelectionState
	Annot    AnnotState    // annotation tools (annotate.go); UI thread only
	OCR      OCRState      // the OCR panel (ocrpanel.go, issue 10)
	PageSel  PageSelState  // thumbnail page selection (pageedit.go, issue 14)
	PageEdit PageEditState // single-flight page-edit guard (pageedit.go, issue 14)
	Outline  []pdf.OutlineNode

	// Cache holds rendered page images; thread-safe (see pdf.PageCache).
	Cache *pdf.PageCache

	// ReloadGen increments on Reload; the viewer re-renders when it changes.
	ReloadGen int

	// Dirty reports unsaved edits (an annotation was added or deleted
	// since the last successful save). The tab label shows a bullet for
	// it (save.go); plain reads never set it.
	Dirty bool

	// Presenting is set while the tab's document fills the window one
	// page at a time (present.go, issue 4). Only the active tab can
	// carry it: entering requires the active tab, and every change of
	// the active tab ends presentation first.
	Presenting bool

	// presentRestore holds the reader view (zoom mode, zoom, scroll
	// offset) as it was when presentation started, put back on exit.
	// Presentation never writes the reader's zoom or scroll, so the
	// restore is exact by construction; the copy is the contract.
	presentRestore *presentRestore

	index *pdf.Index // set on the UI thread by SetIndex after IndexAsync
}

// SetIndex stores the built text index (UI thread only).
func (t *Tab) SetIndex(ix *pdf.Index) { t.index = ix }

// Index returns the built text index, or nil while unbuilt.
func (t *Tab) Index() *pdf.Index { return t.index }

// PageSizePt returns the rotated page size in points.
func (t *Tab) PageSizePt(page int) (w, h float64) {
	w, h = t.Doc.PageSize(page)
	if t.Rotate == 90 || t.Rotate == 270 {
		w, h = h, w
	}
	return w, h
}

// RightMode selects which panel occupies the right utility slot (view.go):
// Find and OCR share one slot, one mode, and each opener sets the mode it
// opens (openSearchPanel → RightFind, StartOCR → RightOCR). Close paths
// only clear the Show* flags, never the mode, so a panel closing mid-glide
// keeps rendering itself through its slide-out instead of flashing the
// other panel's content as it leaves.
type RightMode int

const (
	RightFind RightMode = iota // the Find search panel (searchpanel.go)
	RightOCR                   // the OCR text panel (ocrpanel.go, issue 10)
)

// AppState is the whole reader UI state (spec §6).
type AppState struct {
	Tabs        []*Tab
	ActiveTab   int // index into Tabs; -1 when no tabs
	SidebarTab  SidebarTab
	ShowSidebar bool
	ShowPalette bool // Ctrl+K command palette overlay

	// RightMode is the right utility slot's mode (Find or OCR). Openers
	// set it; close paths leave it alone, so the departing panel glides
	// out as itself (see the RightMode declaration above).
	RightMode RightMode

	// ShowSearchPanel toggles the right-side in-document search results
	// panel (Ctrl+F, the toolbar's search icon); searchpanel.go builds it.
	ShowSearchPanel bool

	// ShowOCRPanel toggles the right-side OCR text panel (Tools ▸ OCR
	// Current Page, the toolbar More menu, the palette command,
	// Cmd/Ctrl+Shift+O); ocrpanel.go builds it. It shares the right
	// utility slot with Find (RightMode: one slot, one mode).
	ShowOCRPanel bool

	// ShowProperties toggles the Document Properties dialog (File ▸
	// Document Properties); docprops.go builds it.
	ShowProperties bool

	// ShowPrintError carries a printing failure to an alert (the dialog
	// runs on a worker goroutine; errors it logs are invisible in a GUI
	// app, and "nothing happened" is the worst possible error report).
	ShowPrintError bool
	PrintError     string

	// Password prompt (password.go): the open that waits for one.
	// ShowPasswordPrompt toggles the modal overlay, PendingPasswordPath
	// is the absolute path it will open when unlocked, PasswordAttempts
	// counts wrong entries (three close the prompt) and PasswordError
	// is the inline error line under the field. PendingPasswordPath is
	// the flag's shadow: any dismissal path that clears the flag leaves
	// it set for one build, which the overlay's sweep converts into a
	// dropped pending open.
	ShowPasswordPrompt  bool
	PendingPasswordPath string
	PasswordAttempts    int
	PasswordError       string

	// StatusNotice is a transient message the status bar shows (the
	// password flow's failure notice); cleared by the next successful
	// open or a fresh prompt.
	StatusNotice string

	// ShowGoTo toggles the "Go to page" row under the toolbar (the
	// toolbar's page indicator opens it); gotoRow builds it.
	ShowGoTo bool

	// ShowAnnotBar toggles the contextual annotation bar below the main
	// toolbar (toolbar.go). Arming any annotation tool also opens it so
	// the active tool, guidance hint and Undo/Redo stay visible.
	ShowAnnotBar bool

	// Page-editing overlays (pageedit.go, issue 14): destructive delete
	// confirmation alert and the Import Pages modal. Both clear in
	// StartPresenting (present.go) so they cannot linger under slides.
	ShowDeletePagesConfirm bool
	DeleteConfirmTabID     string
	DeleteConfirmPages     []int
	ShowImportPages        bool
	ImportDialog           ImportDialogState

	// PresentFullscreen records that ENTERING presentation mode put the
	// window full screen, so EXIT takes it back out (present.go). That
	// flag is the whole saved window state: mygo v0.6.4's
	// Window.SetFullScreen saves and restores the window placement
	// itself, verified in the pinned source.
	PresentFullscreen bool

	ClosedPaths []string // recently closed tab paths, newest first
	Recents     []string // recent document paths, newest first

	Settings Settings
}

// Settings are the persisted user preferences (spec §5 v1.0).
type Settings struct {
	DefaultZoomMode   ZoomMode
	DefaultZoom       float64 // for ZoomCustom
	StartWithSidebar  bool
	DefaultSidebarTab SidebarTab
	FollowSystemTheme bool
}

var tabSeq atomic.Uint64

// NewAppState returns the state with defaults applied.
func NewAppState() *AppState {
	return &AppState{
		ActiveTab:   -1,
		ShowSidebar: true,
		Settings: Settings{
			// Documents open at actual size (spec §4); Fit Width and
			// Fit Page stay one toolbar click away.
			DefaultZoomMode:   ZoomCustom,
			DefaultZoom:       1.0,
			StartWithSidebar:  true,
			FollowSystemTheme: true,
		},
	}
}

// Active returns the active tab, or nil.
func (s *AppState) Active() *Tab {
	if s.ActiveTab < 0 || s.ActiveTab >= len(s.Tabs) {
		return nil
	}
	return s.Tabs[s.ActiveTab]
}

// OpenTab opens path in a new tab and activates it. If the path is already
// open its tab is activated and returned instead. Password-protected files
// arm the password prompt (password.go) instead of failing outright; the
// returned error still wraps pdf.ErrNeedsPassword so callers can tell the
// prompt case from a real failure. The caller is responsible for triggering
// the first page render and for UI invalidation.
func (s *AppState) OpenTab(path string) (*Tab, error) {
	return s.openTab(path, "")
}

// OpenTabWithPassword opens path in a new tab, authenticating encrypted
// documents with password (pdf.OpenWithPassword); the rest of the flow is
// OpenTab's. The password prompt's Unlock action calls this.
func (s *AppState) OpenTabWithPassword(path, password string) (*Tab, error) {
	return s.openTab(path, password)
}

// openTab is the one open path both OpenTab and OpenTabWithPassword go
// through: dedupe, open (with or without a password), launcher-tab
// cleanup and the tab build, including the permissions snapshot issue
// 3's tools will read.
func (s *AppState) openTab(path, password string) (*Tab, error) {
	for _, t := range s.Tabs {
		if strings.EqualFold(t.Path, mustAbs(path)) {
			s.SelectTabBy(t.ID)
			// Reopening an already-open file is a successful open: it
			// clears the last failure notice the way a fresh open does.
			s.StatusNotice = ""
			return t, nil
		}
	}
	var (
		doc *pdf.Doc
		err error
	)
	if password == "" {
		doc, err = pdf.Open(path)
	} else {
		doc, err = pdf.OpenWithPassword(path, password)
	}
	if err != nil {
		if password == "" && errors.Is(err, pdf.ErrNeedsPassword) {
			s.armPasswordPrompt(mustAbs(path)) // the prompt continues this open
		}
		return nil, err
	}
	// A real document replaces leftover launcher tabs ("+ then opened a
	// file" should not strand New Tab pages, as browsers' new-tab pages).
	live := s.Tabs[:0]
	for _, existing := range s.Tabs {
		if existing.IsEmpty() && existing.ID != "" {
			continue
		}
		live = append(live, existing)
	}
	s.Tabs = live
	title := filepath.Base(doc.Path())
	if e := doc.Meta()["title"]; e != "" {
		title = e
	}
	t := &Tab{
		ID:       fmt.Sprintf("tab-%d", tabSeq.Add(1)),
		Path:     doc.Path(),
		Title:    title,
		Doc:      doc,
		NumPages: doc.NumPages(),
		CurPage:  0,
		Zoom:     1.0,
		ZoomMode: s.Settings.DefaultZoomMode,
		Rotate:   0,
		Outline:  doc.Outline(),
		Cache:    pdf.NewPageCache(defaultCacheBytes),

		// Snapshot what the document allows before anything can close
		// it; all five are true for unencrypted files.
		Permissions: TabPermissions{
			Annotate: doc.CanAnnotate(),
			Print:    doc.CanPrint(),
			Copy:     doc.CanCopy(),
			Edit:     doc.CanEdit(),
			Assemble: doc.CanAssemble(),
		},
	}
	if s.Settings.DefaultZoomMode == ZoomCustom {
		t.Zoom = clampZoom(s.Settings.DefaultZoom)
	}
	s.Tabs = append(s.Tabs, t)
	// Activate through the guarded setter: it ends presentation when a
	// presenting tab is active, which the direct write would skip (an
	// external open while presenting — OnFileDrop, OnOpenFile,
	// OnSecondInstance — reaches exactly here on the UI thread).
	s.SelectTabBy(t.ID)
	s.StatusNotice = "" // a fresh open clears the last failure notice
	s.addRecent(t.Path)
	return t, nil
}

// SelectTab activates the tab at index i.
func (s *AppState) SelectTab(i int) {
	if i >= 0 && i < len(s.Tabs) {
		if i != s.ActiveTab {
			s.endPresentation() // presentation follows the active tab (present.go)
		}
		s.ActiveTab = i
	}
}

// SelectTabBy activates the tab with the given id.
func (s *AppState) SelectTabBy(id string) {
	for i, t := range s.Tabs {
		if t.ID == id {
			if i != s.ActiveTab {
				s.endPresentation() // presentation follows the active tab
			}
			s.ActiveTab = i
			return
		}
	}
}

// NewEmptyTab appends and activates a launcher tab: no document, the
// viewer shows the drop hint with an Open button (the "+" in the tab bar,
// spec §4 updated). Opening a real document closes leftover empty tabs.
func (s *AppState) NewEmptyTab() *Tab {
	t := &Tab{
		ID:       fmt.Sprintf("tab-%d", tabSeq.Add(1)),
		Title:    "New Tab",
		Zoom:     1.0,
		ZoomMode: s.Settings.DefaultZoomMode,
	}
	s.Tabs = append(s.Tabs, t)
	s.ActiveTab = len(s.Tabs) - 1
	return t
}

// IsEmpty reports a launcher tab: no document behind it.
func (t *Tab) IsEmpty() bool { return t != nil && t.Doc == nil }

// CanAnnotate reports whether the tab's document permits annotations
// (the open-time snapshot; false for launcher tabs). Issue 3's
// annotation tools check this instead of pdf.Doc so a closed tab's
// answer stays stable.
func (t *Tab) CanAnnotate() bool { return t.Permissions.Annotate }

// CanPrint reports whether the tab's document permits printing.
func (t *Tab) CanPrint() bool { return t.Permissions.Print }

// CanCopy reports whether the tab's document permits text extraction.
func (t *Tab) CanCopy() bool { return t.Permissions.Copy }

// CanOrganizePages reports whether the tab's document permits page
// organization (rotate, insert, delete, import, reorder): granted when
// either PermAssemble or PermEdit holds (ISO 32000-1 Table 22).
func (t *Tab) CanOrganizePages() bool {
	return t != nil && (t.Permissions.Assemble || t.Permissions.Edit)
}

// CanExtractPages reports whether the tab's document permits extracting
// pages to a new PDF (requires copy, assemble, or edit permission).
func (t *Tab) CanExtractPages() bool {
	return t != nil && (t.Permissions.Copy || t.Permissions.Assemble || t.Permissions.Edit)
}

// CanEditDocument reports whether the tab permits any in-place document
// edit (annotations or page organization) that would require saving.
func (t *Tab) CanEditDocument() bool {
	return t != nil && (t.CanAnnotate() || t.CanOrganizePages())
}

// CloseTab removes a tab by id, releases its document, and records its path
// for reopen-closed-tab. Returns the tab that should be active afterwards.
func (s *AppState) CloseTab(id string) {
	idx := -1
	for i, t := range s.Tabs {
		if t.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return
	}
	t := s.Tabs[idx]
	// Closing ANY tab while it presents (closing a non-active tab cannot
	// happen while its peer presents, since the chrome is not built) ends
	// presentation and hands the window back, else the slide view would
	// address a closed document's state.
	if t.Presenting {
		s.endPresentation()
	}
	// A dirty tab closes WITHOUT saving: tabs.go has no confirm/cancel
	// pattern to reuse, so the choice is a visible status notice over a
	// silent loss or a new modal (save.go documents the choice).
	if t.Dirty && t.Doc != nil {
		s.StatusNotice = fmt.Sprintf("%s: closed with unsaved edits",
			filepath.Base(t.Path))
	}
	s.Tabs = append(s.Tabs[:idx], s.Tabs[idx+1:]...)
	if t.Doc != nil { // Doc-less tabs (failed open, tests) close without a panic
		t.Doc.Close()
	}
	// Drop the tab's per-tab UI caches now (viewer bitmaps, sidebar
	// thumbnails, outline state) — releasing the doc alone leaves those
	// pixel buffers reachable. Lives in components.go so this file stays
	// mygo-free.
	teardownTabState(t.ID)
	// Any tab close frees a whole document and its caches; hand the freed
	// pages back to the OS promptly (debounced, background).
	notifyRelease()
	s.ClosedPaths = append([]string{t.Path}, s.ClosedPaths...)
	if len(s.ClosedPaths) > 16 {
		s.ClosedPaths = s.ClosedPaths[:16]
	}
	switch {
	case len(s.Tabs) == 0:
		s.ActiveTab = -1
		// The caches above (and the doc's renders) freed a lot at once;
		// notifyRelease has already asked for the OS hand-back.
	case idx < s.ActiveTab:
		s.ActiveTab--
	case idx == s.ActiveTab:
		if s.ActiveTab >= len(s.Tabs) {
			s.ActiveTab = len(s.Tabs) - 1
		}
	}
}

// CloseActiveTab closes the active tab, if any.
func (s *AppState) CloseActiveTab() {
	if t := s.Active(); t != nil {
		s.CloseTab(t.ID)
	}
}

// ReopenClosedTab reopens the most recently closed tab, if any. The entry
// is consumed only on success: an encrypted doc arms the password prompt
// instead (handled = true), so a cancel cannot strand the Ctrl+Shift+T
// entry and the actual open happens later through the prompt's own path.
func (s *AppState) ReopenClosedTab() bool {
	if len(s.ClosedPaths) == 0 {
		return false
	}
	path := s.ClosedPaths[0]
	_, err := s.OpenTab(path)
	if err == nil {
		s.ClosedPaths = s.ClosedPaths[1:]
		return true
	}
	if errors.Is(err, pdf.ErrNeedsPassword) {
		// The prompt is armed; the unlock itself re-opens the tab, so the
		// entry stays until the user decides (successful open pops next
		// attempt; cancel keeps it).
		return true
	}
	s.ClosedPaths = s.ClosedPaths[1:] // hard failure: drop the entry
	return false
}

// ToggleSidebar shows or hides the sidebar.
func (s *AppState) ToggleSidebar() { s.ShowSidebar = !s.ShowSidebar }

// SetSidebarTab switches the sidebar panel and shows the sidebar.
func (s *AppState) SetSidebarTab(tab SidebarTab) {
	s.SidebarTab = tab
	s.ShowSidebar = true
}

// addRecent records an opened path, most recent first, deduplicated.
func (s *AppState) addRecent(path string) {
	out := make([]string, 0, len(s.Recents)+1)
	out = append(out, path)
	for _, p := range s.Recents {
		if !strings.EqualFold(p, path) {
			out = append(out, p)
		}
	}
	if len(out) > 16 {
		out = out[:16]
	}
	s.Recents = out
}

// Navigate moves the tab to page (clamped) recording history from offsetY.
func (t *Tab) Navigate(page int, offsetY float64) {
	page = clampInt(page, 0, t.NumPages-1)
	if page == t.CurPage {
		return
	}
	t.pushHistory(HistoryEntry{Page: t.CurPage, OffsetY: offsetY})
	t.CurPage = page
}

// pushHistory records where we were and clears the forward stack.
func (t *Tab) pushHistory(e HistoryEntry) {
	if n := len(t.History); n > 0 && t.History[n-1].Page == e.Page {
		t.History[n-1] = e // update offset only
		return
	}
	t.History = append(t.History, e)
	if len(t.History) > 100 {
		t.History = t.History[len(t.History)-100:]
	}
	t.Future = nil
}

// Back pops the back stack; returns the entry and whether one existed.
func (t *Tab) Back() (HistoryEntry, bool) {
	if len(t.History) == 0 {
		return HistoryEntry{}, false
	}
	n := len(t.History)
	e := t.History[n-1]
	t.History = t.History[:n-1]
	t.Future = append(t.Future, HistoryEntry{Page: t.CurPage})
	t.CurPage = clampInt(e.Page, 0, t.NumPages-1)
	return e, true
}

// Forward pops the forward stack; returns the entry and whether one existed.
func (t *Tab) Forward() (HistoryEntry, bool) {
	if len(t.Future) == 0 {
		return HistoryEntry{}, false
	}
	n := len(t.Future)
	e := t.Future[n-1]
	t.Future = t.Future[:n-1]
	t.History = append(t.History, HistoryEntry{Page: t.CurPage})
	t.CurPage = clampInt(e.Page, 0, t.NumPages-1)
	return e, true
}

// SetZoom sets a custom zoom factor, clamped to [MinZoom, MaxZoom].
func (t *Tab) SetZoom(z float64) {
	t.ZoomMode = ZoomCustom
	t.Zoom = clampZoom(z)
}

// SetZoomMode switches fit mode.
func (t *Tab) SetZoomMode(m ZoomMode) { t.ZoomMode = m }

// ZoomIn and ZoomOut step the zoom by ZoomStep (switching to custom).
func (t *Tab) ZoomIn()  { t.SetZoom(t.Zoom * ZoomStep) }
func (t *Tab) ZoomOut() { t.SetZoom(t.Zoom / ZoomStep) }

// ZoomPercent returns the zoom for display, e.g. "125%": the scale the
// current page is actually DRAWN at (pageDipScale, the one pt→DIP
// mapping), which in the fit modes is the factor FitZoom resolved.
func (t *Tab) ZoomPercent() string {
	z := t.Zoom
	if t.Doc != nil {
		z = pageDipScale(t, t.CurPage, t.Zoom) / dipPerPt
	}
	return fmt.Sprintf("%.0f%%", z*100)
}

// RotateBy rotates the view 90° clockwise.
func (t *Tab) RotateBy() {
	t.Rotate = (t.Rotate + 90) % 360
}

// RotateCCW rotates the view 90° counterclockwise.
func (t *Tab) RotateCCW() {
	t.Rotate = (t.Rotate + 270) % 360
}

// SetCurrentPage updates the current page WITHOUT recording history — the
// viewer calls this as scrolling reveals new pages. Jumps (outline,
// thumbnails, page input, palette, search) use Navigate instead.
func (t *Tab) SetCurrentPage(p int) {
	t.CurPage = clampInt(p, 0, t.NumPages-1)
}

// Reload invalidates the tab's rendered images; the viewer re-renders the
// visible pages when ReloadGen changes. The annot overlay's listing
// dies with it: a reload may change the annot set on disk, and every
// mutation's refresh path rides this same bump.
func (t *Tab) Reload() {
	if t.Cache != nil {
		t.Cache.Clear()
	}
	t.ReloadGen++
	t.Annot.Listed = nil
	notifyRelease()
}

// RunSearch executes the tab's current query. The text index is a fast
// PREFILTER of candidate pages; MuPDF's own fz_search then enumerates the
// hits — each quad IS a hit, so the highlight geometry cannot drift from
// the hit list the way two parallel matchers could (hyphenation,
// ligatures and case folding differ between them). Quads for every
// candidate page arrive on the doc worker — callbacks serialize there,
// so the accumulator needs no lock — and the finished hit list lands on
// the UI thread in one update. Call from the UI thread after StartSearch.
func (s *AppState) RunSearch(t *Tab) {
	if t == nil || t.Doc == nil {
		if t != nil {
			t.Search.Running = false // nothing to search; don't spin forever
		}
		return
	}
	q := t.Search.Query
	t.Search.Running = q != ""
	if q == "" {
		t.Search.Hits = nil
		t.Search.Current = -1
		return
	}
	t.Doc.IndexAsync(func(ix *pdf.Index, err error) {
		finish := func(hits []pdf.SearchHit) {
			updateFromWorker(func() { // worker-side: hop, never inline
				cur := s.Active()
				if cur == nil || cur.ID != t.ID || cur.Search.Query != q {
					return // stale: tab closed or query changed
				}
				cur.SetIndex(ix)
				cur.Search.Hits = hits
				cur.Search.Running = false
				cur.Search.Current = -1
				if page, _, ok := cur.GotoHit(1); ok { // land on the first hit
					cur.Navigate(page, 0)
				}
			})
		}
		if err != nil {
			finish(nil)
			return
		}

		// Candidate pages from the extracted text, deduplicated in order.
		var pages []int
		seen := map[int]bool{}
		for _, h := range ix.Search(q) {
			if !seen[h.Page] {
				seen[h.Page] = true
				pages = append(pages, h.Page)
			}
		}
		if len(pages) == 0 {
			finish(nil)
			return
		}

		// Exact hits per candidate page, accumulated on the worker.
		quads := map[int][]pdf.HitRect{}
		pending := len(pages)
		for _, p := range pages {
			t.Doc.SearchQuadsAsync(p, q, func(rects []pdf.HitRect, qerr error) {
				if qerr == nil && len(rects) > 0 {
					quads[p] = rects
				}
				pending--
				if pending > 0 {
					return
				}
				// Last page in: assemble one hit per quad, in reading
				// order, with the covering spans for snippets.
				var hits []pdf.SearchHit
				for _, page := range pages {
					for _, r := range quads[page] {
						hits = append(hits, pdf.SearchHit{
							Page:  page,
							Rects: []pdf.HitRect{r},
							Spans: spansOverlapping(ix, page, r),
						})
					}
				}
				finish(hits)
			})
		}
	})
}

// spansOverlapping returns the page's text spans whose rectangles
// intersect r (both in absolute page space) — the snippet source for a hit.
func spansOverlapping(ix *pdf.Index, page int, r pdf.HitRect) []pdf.TextSpan {
	var out []pdf.TextSpan
	for _, sp := range ix.PageSpans(page) {
		if sp.X < r.X1 && sp.X+sp.W > r.X0 && sp.Y < r.Y1 && sp.Y+sp.H > r.Y0 {
			out = append(out, sp)
		}
	}
	return out
}

// StepSearch moves to the next (+1) or previous (-1) hit and navigates the
// tab to it. Call from the UI thread.
func (s *AppState) StepSearch(t *Tab, delta int) {
	if t == nil {
		return
	}
	if page, _, ok := t.GotoHit(delta); ok {
		t.Navigate(page, 0)
	}
}

// FitZoom computes the zoom factor for the current page and fit mode,
// given the viewport size in DIPs (width, height) available for pages.
// Returns 1.0 for custom mode.
func (t *Tab) FitZoom(viewW, viewH float64) float64 {
	if t.ZoomMode == ZoomCustom || t.Doc == nil {
		return clampZoom(t.Zoom)
	}
	pw, ph := t.PageSizePt(t.CurPage)
	if pw <= 0 || ph <= 0 || viewW <= 0 || viewH <= 0 {
		return clampZoom(t.Zoom)
	}
	// DIPs per point: a page shown at 100% occupies 96/72 DIPs per point.
	const dipPerPt = 96.0 / 72.0
	z := 1.0
	switch t.ZoomMode {
	case ZoomFitPage:
		z = min(viewW/(pw*dipPerPt), viewH/(ph*dipPerPt))
	case ZoomFitWidth:
		z = viewW / (pw * dipPerPt)
	}
	t.Zoom = clampZoom(z)
	return t.Zoom
}

// StartSearch resets search state for a new query (hits cleared, current
// -1). The caller kicks the index build and the actual search.
func (t *Tab) StartSearch(q string) {
	t.Search.Query = q
	t.Search.Running = q != ""
	t.Search.Current = -1
	t.Search.Hits = nil
}

// GotoHit moves the current hit by delta (±1) wrapping around the results
// and returns the hit's page and whether to navigate. ok=false when there
// are no hits.
func (t *Tab) GotoHit(delta int) (page int, hit pdf.SearchHit, ok bool) {
	n := len(t.Search.Hits)
	if n == 0 {
		return 0, pdf.SearchHit{}, false
	}
	if t.Search.Current < 0 {
		if delta < 0 {
			t.Search.Current = n - 1
		} else {
			t.Search.Current = 0
		}
	} else {
		t.Search.Current = ((t.Search.Current+delta)%n + n) % n
	}
	h := t.Search.Hits[t.Search.Current]
	return h.Page, h, true
}

func clampZoom(z float64) float64 { return max(MinZoom, min(MaxZoom, z)) }

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func mustAbs(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	return abs
}
