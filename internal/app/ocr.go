// ocr.go drives the OCR jobs (issue 10): StartOCR renders the active
// tab's current page through the doc worker, PNG-encodes and recognizes
// it off the UI thread, and hops the result back into the tab's
// OCRState through updateFromWorker, re-checking tab liveness and job
// generation there (the worker-callback convention; see
// requestSelection and RunSearch for the same shape).
//
// Threading: the render runs on the doc's worker (RenderAsync); the PNG
// encode and the sysocr call run on a plain goroutine (they never touch
// the fitz document, so they must NOT queue onto the doc worker); the
// state write lands on the UI thread. The UI never imports sysocr
// directly: it goes through internal/ocr, and tests swap the
// ocrRecognize seam (a package-level var holding ocr.RecognizePNG).
package app

import (
	"bytes"
	"image"
	"image/png"
	"strings"

	"gopdf/internal/ocr"
	"gopdf/internal/pdf"
)

// ocrRecognize is the recognize seam: internal/ocr's function in
// production, swapped by tests to drive the panel deterministically
// (and to keep the UI tests off the real engine).
var ocrRecognize = ocr.RecognizePNG

// OCR recognition geometry. The DPI targets ~200 pixels per inch of
// page, enough for the engines' small text without paying for a print
// render; ocrMaxPixels caps the longest side (Windows OCR rejects
// images above OcrEngine.MaxImageDimension, and a giant RGBA costs
// memory), shrinking the DPI when the page is unusually large. A page so
// gigantic that even pdf.MinDPI would exceed the cap keeps the floor
// anyway (RenderAsync clamps to it too): the odd degenerate strip is
// better recognized oversized than not at all.
const (
	ocrTargetDPI = 200
	ocrMaxPixels = 2000
)

// ocrDPI returns the render DPI for page: the target, lowered when the
// page's longest side at that resolution would exceed the pixel cap.
func ocrDPI(pageW, pageHPt float64) int {
	dpi := float64(ocrTargetDPI)
	longest := max(pageW, pageHPt)
	if longest > 0 {
		if px := longest / 72.0 * dpi; px > ocrMaxPixels {
			dpi = ocrMaxPixels * 72.0 / longest
		}
	}
	if dpi < float64(pdf.MinDPI) {
		dpi = float64(pdf.MinDPI)
	}
	return int(dpi)
}

// StartOCR begins recognizing the tab's current page. A cached result
// for the same page shows instantly: the state keeps the last page's
// text for the session, and only a different page, an empty result or
// an error runs again. The panel state goes Running for that page (a
// fresh generation kills any job still in flight). Call from the UI
// thread: the Tools menu, the toolbar More menu, the palette command,
// Cmd/Ctrl+Shift+O.
func (s *AppState) StartOCR(t *Tab) {
	if t == nil || t.Doc == nil || t.NumPages == 0 {
		return // nothing to recognize (launcher tab): silent no-op, like Ctrl+F
	}
	page := t.CurPage
	s.ShowOCRPanel = true
	s.ShowSearchPanel = false // one right panel, one mode (view.go)
	s.RightMode = RightOCR    // the slot's content, sticky through the exit glide
	if t.OCR.Phase == OCRDone && t.OCR.Page == page && t.OCR.Text != "" {
		// The session cache: the last recognized text of this page shows
		// now. An empty result is not cached (clicking again retries:
		// "no text" may have been a hiccup, and a rerun is cheap).
		return
	}
	t.OCR = OCRState{
		Phase: OCRRunning,
		Page:  page,
		gen:   t.OCR.gen + 1,
	}
	gen, tabID := t.OCR.gen, t.ID

	// The render itself goes through the doc worker (the one
	// *fitz.Document-per-goroutine rule); everything after it (the PNG
	// encode and sysocr) runs on a plain goroutine, off the UI thread.
	pw, ph := t.Doc.PageSize(page)
	// ocrDPI looks only at the longest side, which the page's view
	// rotation does not change; RenderAsync gets the rotation itself.
	t.Doc.RenderAsync(pdf.RenderReq{
		Page:   page,
		DPI:    ocrDPI(pw, ph),
		Rotate: t.Rotate,
		Kind:   pdf.KindPage,
	}, func(img *image.RGBA, err error) { // doc worker goroutine
		if err != nil || img == nil {
			s.finishOCR(tabID, gen, "", err)
			return
		}
		// Encode off the UI thread; the render worker must not stall
		// behind PNG compression, and neither must a frame build.
		go func() {
			var buf bytes.Buffer
			if err := png.Encode(&buf, img); err != nil {
				s.finishOCR(tabID, gen, "", err)
				return
			}
			text, err := ocrRecognize(buf.Bytes())
			s.finishOCR(tabID, gen, text, err)
		}()
	})
}

// finishOCR lands one job's outcome in the tab it belongs to. Runs from
// the doc worker or the recognize goroutine: the hop through
// updateFromWorker is the only state write (worker-side: hop, never
// inline), and the re-checks after it drop the stale. The tab is looked
// up by ID, not through Active: a job whose tab the user switched away
// from still belongs to that tab, and its result must land there (the
// panel shows it when the tab comes back, straight from the cache).
func (s *AppState) finishOCR(tabID string, gen uint64, text string, err error) {
	updateFromWorker(func() { // worker-side: hop, never inline
		var cur *Tab
		for _, t := range s.Tabs {
			if t.ID == tabID {
				cur = t
				break
			}
		}
		if cur == nil || cur.OCR.gen != gen {
			return // stale: tab closed, or a newer job superseded this one
		}
		switch {
		case err == nil:
			// Normalize: no trailing whitespace, and an all-blank body
			// counts as an empty result (the panel's done-empty state).
			cur.OCR.Phase = OCRDone
			cur.OCR.Text = normalizeOCRText(text)
			s.StatusNotice = "" // a success clears the last failure notice
		default:
			cur.OCR.Phase = OCRError
			cur.OCR.Err = err.Error()
			// The status bar carries the failure too (the password
			// flow's notice pattern): the panel names the cause, the
			// bar keeps it visible after the panel closes.
			s.StatusNotice = ocrFailureNotice(cur)
		}
	})
}

// normalizeOCRText trims the surrounding whitespace of an OCR result and
// collapses runs of blank lines, so the panel shows what the engine read
// without the padding its bounding boxes sometimes add. An all-blank
// body normalizes to "" (the panel's done-empty state).
func normalizeOCRText(text string) string {
	lines := splitLines(text)
	out := make([]string, 0, len(lines))
	blank := 0
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			blank++
			if blank > 1 || len(out) == 0 {
				continue // one blank line between paragraphs is enough
			}
		} else {
			blank = 0
		}
		out = append(out, ln)
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return joinLines(out)
}

// splitLines splits text on the line ends the OCR engines emit (\n, \r\n).
func splitLines(text string) []string {
	return strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
}

// joinLines joins lines back with single newlines.
func joinLines(lines []string) string { return strings.Join(lines, "\n") }
