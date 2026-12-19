// components.go is the seam between the four UI modules. Each function here
// is a stub that its owner replaces with a real implementation in the file
// named next to it; when you implement one, DELETE its stub here.
//
// Composition (owner B, view.go):
//
//	(s *AppState) View(c *ui.Context)
//	  └─ tabBar      (C, tabs.go)      browser-style tab strip
//	  └─ toolbar     (C, toolbar.go)   nav / search / zoom controls
//	  └─ sidebar     (C, sidebar.go)   thumbnails + outline (left, 280 DIPs)
//	  └─ viewer      (B, viewer.go)    the scrollable page area
//	  └─ statusBar   (C, statusbar.go) page X/Y, fit, zoom, theme toggle
//	  └─ paletteOverlay (D, palette.go) Ctrl+K overlay when s.ShowPalette
//
// Cross-module rules that keep the modules independent:
//
//   - Components talk to each other only through AppState actions and by
//     reading state, never by calling each other directly.
//   - The viewer follows Tab.CurPage / Tab.ReloadGen / Tab.ZoomMode changes
//     between builds (it keeps last-seen values keyed by tab id) — so the
//     sidebar, outline, toolbar and palette simply mutate state via
//     Navigate/SetZoom/etc. and the viewer reacts.
//   - When you implement a stub, delete exactly that stub from this file.
package app

import (
	"math"
	"strings"
	"sync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// window is the main window, set by main.go (D) immediately after creation.
var window *mygo.Window

// accentTint is the background of active chrome surfaces (active tab, the
// active Thumbnails/Outline segment): the same alpha all but disappears
// on the dark theme, so it gets more opacity there.
func accentTint(th *ui.Theme) ui.Color {
	if th.Dark {
		return th.Accent.Alpha(0.45)
	}
	return th.Accent.Alpha(0.15)
}

// accentTintSoft is the subtler variant (outline's current-section row).
func accentTintSoft(th *ui.Theme) ui.Color {
	if th.Dark {
		return th.Accent.Alpha(0.32)
	}
	return th.Accent.Alpha(0.10)
}

// minTextContrast is the WCAG AA ratio for the small text on the tinted
// chrome surfaces (12 DIP tab titles and the like).
const minTextContrast = 4.5

// relativeLuminance is a color's WCAG 2.x relative luminance: the
// sRGB channels linearized and weighted as the eye sees them.
func relativeLuminance(c ui.Color) float64 {
	ch := func(v uint8) float64 {
		s := float64(v) / 255
		if s <= 0.03928 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*ch(c.R) + 0.7152*ch(c.G) + 0.0722*ch(c.B)
}

// textOn reports the WCAG contrast ratio of text against an opaque fill.
func textOn(text, fill ui.Color) float64 {
	lt, lf := relativeLuminance(text), relativeLuminance(fill)
	hi, lo := max(lt, lf), min(lt, lf)
	return (hi + 0.05) / (lo + 0.05)
}

// accentTintText is the text (and icons) drawn on accent-tinted chrome
// surfaces (active tab, the active Thumbnails/Outline segment, the
// outline's current row, the current search hit). The raw accent does
// not always read on the tint it sits on: in dark mode it shares the
// fill's hue and luminance (there it is the theme's plain text on the
// tint, the fill alone marking the selection), in light mode a lighter
// system accent falls short of AA on the pale tint, so the accent walks
// toward the theme's text color just far enough to meet AA, keeping the
// accent hue wherever it already reads.
func accentTintText(th *ui.Theme) ui.Color {
	if th.Dark {
		return th.Text
	}
	// Both tint strengths: the spans of a search snippet also sit on
	// plain background (non-current hits), and the stronger tint is the
	// harder case in light mode, so passing both covers plain too.
	readable := func(c ui.Color) bool {
		return textOn(c, accentTint(th).Over(th.Surface)) >= minTextContrast &&
			textOn(c, accentTintSoft(th).Over(th.Surface)) >= minTextContrast
	}
	if readable(th.Accent) {
		return th.Accent
	}
	for t := float32(0.1); t < 1; t += 0.1 {
		c := th.Accent.Mix(th.Text, t)
		if readable(c) {
			return c
		}
	}
	return th.Text
}

// SetWindow installs the main window; main.go calls it right after creating
// the window so background goroutines can hop to the UI thread via update.
func SetWindow(w *mygo.Window) { window = w }

// SearchFocus is the focus request channel for the search panel's field:
// shortcuts set it to a non-empty token (e.g. "search-<n>", unique per
// request) and the field FocusBinds to it, taking focus on the next
// build. See the mygo-maintenance skill's FocusBind pattern.
var SearchFocus string

// GoToFocus is the focus request channel for the go-to row's field
// (toolbar.go): ToggleGoTo fills it with a fresh token so the row opens
// ready to type, the same pattern as SearchFocus above.
var GoToFocus string

// update runs fn on the UI thread. Safe from any goroutine. Before the
// window exists (unit tests) fn runs inline on the calling goroutine —
// ONLY for callers already on the main thread; workers must use
// updateFromWorker instead.
func update(fn func()) {
	if window != nil {
		window.Update(fn)
		return
	}
	fn()
}

var (
	pendMu  sync.Mutex
	pending []func()
)

// updateFromWorker runs fn on the UI thread from a WORKER goroutine.
// With a window it is Window.Update (the real hop). In tests — no
// window, update() would run inline ON THE WORKER and race the main
// thread's frame builds — fn is queued and the next build runs it at its
// top (drainPending), so pumping frames flushes it.
func updateFromWorker(fn func()) {
	if window != nil {
		window.Update(fn)
		return
	}
	pendMu.Lock()
	pending = append(pending, fn)
	pendMu.Unlock()
}

// drainPending runs queued updateFromWorker closures; the root view calls
// it first thing every build.
func drainPending() {
	pendMu.Lock()
	fns := pending
	pending = nil
	pendMu.Unlock()
	for _, f := range fns {
		f()
	}
}

// Update is the exported variant of update for package main.
func Update(fn func()) { update(fn) }

// teardownTabState releases every per-tab UI cache of a closed tab:
//
//   - viewer.go: bmpCache (page bitmaps, byte-budgeted at bmpBudget —
//     each entry pins a full page render's pixels, because ui.Bitmap
//     zero-copies the RGBA), inflight, viewerStates and viewerGen (all
//     viewerMu-guarded; bmpClearTab and inflightClearTab expect the
//     caller to hold it).
//   - sidebar.go: thumbBitmaps/thumbOrder (thumbnail bitmaps,
//     byte-budgeted at thumbBudget; UI-thread-only), thumbLists and
//     thumbLastPage (UI-thread-only), thumbsRequested and thumbGens
//     (thumbMu-guarded, shared with the doc workers) and outlineOpen
//     ("tabID|path" keys).
//   - searchpanel.go: searchQueries, searchLists and searchScrolled
//     (UI-thread-only; small, but dropped here rather than waiting for the
//     panel's lazy pruning).
//   - ocrpanel.go: ocrTexts (the OCR text area's storage; UI-thread-only).
//
// Without this, closing a tab releases the fitz doc but the bitmaps stay
// reachable and RAM plateaus at the sum of the caches. Call from the UI
// thread (AppState.CloseTab is one).
func teardownTabState(tabID string) {
	viewerMu.Lock()
	if st := viewerStates[tabID]; st != nil && st.timer != nil {
		st.timer.Stop() // don't leave a zoom debounce firing for a dead tab
	}
	delete(viewerStates, tabID)
	delete(viewerGen, tabID)
	bmpClearTab(tabID)
	inflightClearTab(tabID)
	viewerMu.Unlock()

	delete(thumbLists, tabID)
	delete(thumbLastPage, tabID)
	delete(searchQueries, tabID)
	delete(searchLists, tabID)
	delete(searchScrolled, tabID)
	delete(ocrTexts, tabID)
	thumbMu.Lock()
	delete(thumbsRequested, tabID)
	delete(thumbGens, tabID)
	thumbMu.Unlock()
	for k := range thumbBitmaps {
		if k.tabID == tabID {
			thumbDrop(k) // keeps thumbBytes in step
		}
	}
	prefix := tabID + "|"
	for k := range outlineOpen {
		if strings.HasPrefix(k, prefix) {
			delete(outlineOpen, k)
		}
	}
}

// ---- C, tabs.go / toolbar.go / sidebar.go / statusbar.go ---------------
// Implemented in tabs.go (tab strip), toolbar.go (nav / search / zoom
// controls), sidebar.go (thumbnails + outline) and statusbar.go (page X/Y,
// fit, zoom, theme toggle) by Agent C.
