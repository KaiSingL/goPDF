// ocrpanel.go renders the right-side OCR text panel (issue 10): the
// header ("OCR text", the page, the Copy button, and the close button),
// the state line, and the recognized text in a read-only, selectable,
// wrapping TextArea that scrolls. It shares the right utility panel slot
// with Find (searchpanel.go): one slot, one mode. StartOCR closes Find
// and openSearchPanel clears OCR (view.go, shortcuts.go), so the slot's
// content is always the active mode. The header mirrors searchpanel.go's:
// the same width (300 DIPs), bold title, and × Close button.
//
// States (Tab.OCR.Phase):
//
//	OCREmpty   idle hint: "Open a page and choose OCR to read its text."
//	OCRRunning "Recognizing…" and the Copy button disabled
//	OCRDone    the text (or "No text found on this page." when empty)
//	OCRError   the failure text plus the status-bar notice
//
// The text survives the session per tab: re-opening the panel for a page
// already recognized is instant (StartOCR only reruns when the page
// changed or the user asks again).
//
// API notes (verified against mygo v0.11.1 source):
//   - ui.TextArea(c, &text).ReadOnly(true) shows selectable, copyable,
//     focusable text without a caret; it wraps and scrolls by itself.
//   - The panel keeps the OCR text in a package-level per-tab edit
//     string (ocrTexts, keyed by tab ID, like searchQueries): the area
//     edits storage that outlives the build pass, and every build syncs
//     that storage to the tab's committed text (the source of truth)
//     before the area constructs.
package app

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"gopdf/internal/ocr"
)

// ocrPanelWidth is the OCR panel's width in DIPs (the search panel's).
const ocrPanelWidth = searchPanelWidth

// ocrTexts holds the OCR text area's edit string per tab, keyed by tab
// ID (the storage the TextArea edits; like searchQueries). The tab's
// OCRState.Text is the source of truth: the panel syncs the storage to
// it before the area builds whenever the two differ (the area is
// read-only, so no user edit can be clobbered). Pruned lazily for
// closed tabs and dropped by teardownTabState.
var ocrTexts = map[string]*string{}

// ocrTextFor returns the tab's OCR text storage, seeded from the tab's
// committed state on first use.
func ocrTextFor(t *Tab) *string {
	if p := ocrTexts[t.ID]; p != nil {
		return p
	}
	s := t.OCR.Text
	ocrTexts[t.ID] = &s
	return &s
}

// ocrPanel builds the panel: the header row (title, page, Copy), the
// state line, and the text area.
func ocrPanel(c *ui.Context, s *AppState) {
	t := s.Active()
	if t == nil {
		return
	}
	th := c.Theme()
	if len(ocrTexts) > 64 { // prune lazily, like the search panel's maps
		pruneByTabID(ocrTexts, s)
	}
	ui.Column(c).Width(ocrPanelWidth).FillHeight().
		Padding(th.Space(2)).Gap(th.Space(2)).Children(func() {
		ocrHeader(c, s, t)
		ocrStatus(c, t)
		ocrTextArea(c, t)
	})
}

// ocrHeader is the panel's top row, in the search panel header's shape:
// the bold title, the page the text is for, the Copy button, and the ×
// Close button. The page shows only once a run exists (the idle state
// has no page to name).
func ocrHeader(c *ui.Context, s *AppState, t *Tab) {
	th := c.Theme()
	ui.Row(c).AlignItems(ui.Center).Gap(th.Space(1.5)).FillWidth().Children(func() {
		ui.Text(c, "OCR text").Bold().FontSize(13).Grow(1)
		if t.OCR.Phase != OCREmpty {
			ui.Textf(c, "Page %d", t.OCR.Page+1).TextColor(th.TextMuted).FontSize(12)
		}

		copyBtn := ui.Button(c, "Copy").Label("Copy OCR text").
			Tooltip("Copy the recognized text").
			Disabled(t.OCR.Phase != OCRDone || t.OCR.Text == "" || !t.CanCopy())
		copyBtn.OnClick(func() {
			if text := t.OCR.Text; t.CanCopy() && text != "" {
				c.WriteClipboard(text)
				s.StatusNotice = "OCR text copied"
			} else if !t.CanCopy() {
				s.StatusNotice = "Copying is not allowed for this document"
			}
		})

		closeBtn := ui.ButtonBase(c).Label("Close OCR").Tooltip("Close (Esc)").
			Size(th.Space(5), th.Space(5)).Radius(th.Space(1)).
			AlignItems(ui.Center).Justify(ui.Center).Cursor(ui.CursorPointer)
		if closeBtn.Hovered() {
			closeBtn.Background(th.SurfaceHover)
		}
		closeBtn.Children(func() {
			ui.Icon(c, chromeIcons.close).FontSize(12).TextColor(th.TextMuted)
		})
		closeBtn.OnClick(func() { s.ShowOCRPanel = false })
	})
}

// ocrStatus is the one-line state under the header: the idle hint, the
// running notice, the empty-result notice, or the error.
func ocrStatus(c *ui.Context, t *Tab) {
	th := c.Theme()
	var msg string
	switch t.OCR.Phase {
	case OCRRunning:
		msg = "Recognizing…"
	case OCRError:
		if strings.Contains(t.OCR.Err, ocr.ErrUnsupported.Error()) {
			msg = "OCR is not available on this system."
		} else {
			msg = t.OCR.Err
		}
	case OCRDone:
		if t.OCR.Text == "" {
			msg = "No text found on this page."
		}
	default:
		msg = "Open a page and choose OCR to read its text."
	}
	if msg != "" {
		ui.Text(c, msg).TextColor(th.TextMuted).FontSize(13)
	}
}

// ocrTextArea is the recognized text: a read-only, wrapping, scrolling
// text area (selectable text; the Copy button is the other copy path).
// Built only with a result to show; the states without text are the
// status line's.
func ocrTextArea(c *ui.Context, t *Tab) {
	if t.OCR.Phase != OCRDone || t.OCR.Text == "" {
		return
	}
	text := ocrTextFor(t)
	// The state is the source of truth and the area is read-only: sync
	// the storage to it whenever they differ (once per result).
	if *text != t.OCR.Text {
		*text = t.OCR.Text
	}
	ui.TextArea(c, text).ReadOnly(true).Fill().FillWidth().Label("Recognized text")
}

// ocrUnavailable reports whether the last OCR failure was the engine
// being unavailable (the status line's special phrasing).
func ocrUnavailable(t *Tab) bool {
	return t.OCR.Phase == OCRError && strings.Contains(t.OCR.Err, ocr.ErrUnsupported.Error())
}

// ocrFailureNotice is the status-bar notice an OCR failure leaves: the
// panel names the cause, the bar keeps it visible after the panel
// closes (SetState's StatusNotice pattern; a success clears it).
func ocrFailureNotice(t *Tab) string {
	if t.OCR.Phase != OCRError {
		return ""
	}
	if ocrUnavailable(t) {
		return "OCR is not available on this system"
	}
	return fmt.Sprintf("OCR failed: %s", t.OCR.Err)
}
