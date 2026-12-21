package pdf

// Editing facade over the go-fitz fork's PDF-layer bindings (pdf_edit.go):
// annotations, page organization and saving, exposed as the same kind of
// thin async calls as RenderAsync. The app never calls fitz directly for
// editing; every operation below runs as a task on the Doc's worker
// goroutine, so edits, renders, selections and searches are totally ordered
// by the single worker and the one-Document-per-goroutine rule keeps
// holding with no fitz-side locking by callers.
//
// # Freshness contract
//
// Mutating calls queue on the hi lane: user edits are rare but awaited, and
// must not sit behind a wall of thumbnails or an index build (lo lane).
// Lane priority never breaks ordering, only urgency: the worker runs one
// task at a time. A render queued before an edit may still deliver
// pre-edit pixels (queue order); that is the app's cue to re-render, not a
// bug. Callbacks are best-effort exactly like RenderAsync's: dropped after
// Close, or when the doc closed before the task ran.
//
// Every mutating callback fires only after the mutation itself AND the
// derived-state re-sync finished. Therefore, once AddHighlightAsync,
// AddTextAsync, AddFreeTextAsync, AddSquareAsync, CreateAnnotAsync,
// DeleteAnnotAsync, InsertBlankPageAsync, RotatePageAsync, DeletePageAsync
// or GraftPageAsync reports nil error:
//
//   - NumPages, PageSize, PageOrigin and Outline return post-edit values
//     (annotation calls skip the re-sync: they change no page geometry).
//     This covers EVERY annotation call (AddHighlightAsync,
//     AddUnderlineAsync, AddStrikeoutAsync, AddTextAsync, AddFreeTextAsync,
//     AddSquareAsync, CreateAnnotAsync) — annotation creators share one
//     lane and callback shape.
//   - Any AnnotsAsync, RenderAsync, SelectionAsync or SearchQuadsAsync
//     issued after that callback observes the edited document. Doc keeps
//     no bitmap cache; RenderAsync always rasterizes live worker state.
//   - Calls issued before the mutation callback fired observe old or new
//     state in queue order; a render whose page index vanished mid-flight
//     gets the MuPDF page error through its callback, never a panic.
//   - All callers validate positions against the CACHED page count on their
//     own goroutine (check-then-act): when a structure mutation is in
//     flight, AnnotsAsync or DeleteAnnotAsync may reject a page about to
//     exist (ErrBadPage); the reverse window degrades to a fork error
//     callback. Neither case panics, matching RenderAsync's shape.
//
// The failure halves are worth spelling out: a mutation that applied but
// whose derived-state re-sync failed reports ErrResyncFailed, NOT a plain
// error: the edit IS in the live document, so a blind retry duplicates it
// (InsertBlankPage/Graft would add again; delete/rotate/delete-annot
// retries fail loudly at the fork instead). A SaveAsync callback MUST be
// awaited before Close: Close prefers the hi lane's sentinel and drops the
// queued lo task, so an unawaited async save is silently lost — the
// synchronous Save makes completion observable whatever the Close ordering
// (it also runs inline when called from inside a callback, where plain
// wait-on-self would deadlock the worker). (Cataloging: callbacks run on
// the worker; queueing MORE than the buffer's 64 hi tasks from inside one
// callback deadlocks the worker — queue bounded batches or hop to another
// goroutine.)
//
// Save mechanics: a successful save guarantees the bytes at the target
// hold the current in-memory state. Same-path FULL saves: sibling temp +
// rename on POSIX (durable — the previous good bytes stay until the new
// ones are complete; the doc keeps its open inode as its lazy-read
// source), demoted to incremental on Windows (MuPDF 1.28 removes the
// target before writing, and remove() of a file the doc holds open is a
// sharing violation there; incremental appends coexist with it). An
// incremental save appends an update section that MuPDF reconciles
// against the doc's open-time bytes; the fork rejects incremental saves
// on any path other than Path().
//
// Page-bitmap caches are the app's concern (PageCache lives outside Doc):
// the app drops its own entries for the affected pages when a mutation
// callback fires. The text index Doc does own is dropped by the re-sync;
// IndexAsync rebuilds it on the next call.
//
// Errors pass through from the fork unwrapped: fitz.ErrNeedsPassword and
// fitz.ErrNotPDF keep their meaning, and a DeleteAnnotAsync whose ID is
// gone surfaces fitz.ErrStaleRef. Page numbers are 0-based; rects and
// quads are page space in PDF points, top-left origin, the same space
// SearchQuadsAsync and SelectionAsync use.

import (
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"

	"github.com/gen2brain/go-fitz"
)

// Errors returned by the editing facade.
var (
	// ErrBadQuads: markup annotations draw their geometry from quad
	// points; an empty slice would create an invisible annot.
	ErrBadQuads = fmt.Errorf("pdf: markup annotation needs at least one quad")
	// ErrBadSize: a blank page needs positive, finite dimensions.
	ErrBadSize = fmt.Errorf("pdf: bad page size")
	// ErrBadParam: an annotation color component or opacity is outside
	// 0..1, or NaN. MuPDF writes the raw value into /C//CA and most
	// viewers clamp, so a rejected call beats a PDF that renders
	// differently in every reader.
	ErrBadParam = fmt.Errorf("pdf: annot color/opacity out of range")
	// ErrResyncFailed is reported when a structural mutation APPLIED but
	// the derived state (page count/sizes/origins/outline) could not be
	// re-derived: the edit is live, retrying it would duplicate it (see
	// the retry table in the freshness contract above), and some reads
	// (PageSize, NumPages, Outline) may return stale values until the
	// doc is closed and reopened.
	ErrResyncFailed = fmt.Errorf("pdf: edit applied but page state resync failed")
	// ErrEmptyPages is returned when a multi-page operation receives no
	// page indices.
	ErrEmptyPages = fmt.Errorf("pdf: no pages specified")
	// ErrDeleteAllPages is returned when a delete would remove every page
	// in the document (a zero-page PDF is invalid).
	ErrDeleteAllPages = fmt.Errorf("pdf: cannot delete all pages")
	// ErrExtractSamePath is returned when ExtractPagesAsync targets the
	// file this document was opened from.
	ErrExtractSamePath = fmt.Errorf("pdf: cannot extract pages over the open file")
	// ErrNoopMove is returned when MovePagesAsync would leave the document's
	// page order unchanged, so callers do not mark the document dirty or
	// clear undo history for a no-op.
	ErrNoopMove = fmt.Errorf("pdf: move leaves page order unchanged")
)

// moveDeletePageHook indirection lets tests inject a partial delete failure
// after MovePagesAsync's graft step to verify resync and ErrResyncFailed.
var moveDeletePageHook = func(f *fitz.Document, idx int) error {
	return f.DeletePage(idx)
}

const unknownRotation = -1

func makeUnknownRotations(n int) []int {
	r := make([]int, n)
	for i := range r {
		r[i] = unknownRotation
	}
	return r
}

// InspectPageCount opens path just long enough to read its page count and
// closes it immediately, without walking page bounds or outlines. Used by
// import flows to show the source document's page count before grafting.
// Encrypted documents return an error wrapping ErrNeedsPassword.
func InspectPageCount(path string) (int, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return 0, err
	}
	fit, err := fitz.New(abs)
	if err != nil {
		if fit != nil {
			fit.Close()
		}
		if errors.Is(err, fitz.ErrNeedsPassword) {
			return 0, fmt.Errorf("pdf: inspect %s: %w", abs, ErrNeedsPassword)
		}
		return 0, fmt.Errorf("pdf: inspect %s: %w", abs, err)
	}
	n := fit.NumPage()
	fit.Close()
	return n, nil
}

// RGB is one annotation color. Components run 0..1, the scale PDF color
// operators and MuPDF's pdf_set_annot_color speak natively.
type RGB struct{ R, G, B float64 }

// PageAnnot is one annotation as the app consumes it. ID is the PDF object
// number DeleteAnnotAsync takes: stable while the document stays open, not
// across reopens (a save may renumber objects).
type PageAnnot struct {
	ID   int
	Type fitz.AnnotType
	Rect fitz.Rect // page space, points, top-left origin
	// Quads carries the markup geometry (highlight, underline, squiggly,
	// strikeout); empty for other types.
	Quads []fitz.Quad
	// Contents is the annotation's text (a note's body, a markup's alt
	// text): the fork's /Contents verbatim, empty when absent.
	Contents string
	// Author is the /T entry, empty when absent.
	Author string
	// Color is the stroke color, most often RGB (3 components 0..1);
	// nil when the annot carries none.
	Color []float64
	// Opacity is /CA, 0..1; 1 when absent.
	Opacity float64
}

// RestoreEdit builds the CreateAnnotAsync edit that re-creates this
// annotation verbatim: the inverse half of DeleteAnnotAsync an undo
// stack needs. The shape mirrors how the typed creators write each kind
// — markup geometry through quads (a rect write would be rejected by
// MuPDF), rect-based kinds through the rect — with color and opacity
// forwarded only where they were present (nil Color means absent, and
// opacity 1 is the absent default, so neither writes a value the
// original never carried). Types whose geometry AnnotEdit cannot
// express (ink paths, stamps) restore as their rect and colors alone:
// a documented degradation, they are not creatable through this facade
// any other way either.
func (a PageAnnot) RestoreEdit() fitz.AnnotEdit {
	var e fitz.AnnotEdit
	if len(a.Quads) > 0 {
		e.QuadPoints = a.Quads
	} else if a.Rect != (fitz.Rect{}) {
		r := a.Rect
		e.Rect = &r
	}
	if a.Color != nil {
		e.Color = a.Color
	}
	if a.Opacity != 1 {
		o := a.Opacity
		e.Opacity = &o
	}
	if a.Contents != "" {
		e.Contents, e.SetContents = a.Contents, true
	}
	if a.Author != "" {
		e.Author, e.SetAuthor = a.Author, true
	}
	return e
}

// AnnotsAsync lists one page's annotations on the hi lane (overlay painting
// and context menus are interactive) and calls fn on the worker goroutine.
// Form widgets are not listed; the facade does not expose them.
func (d *Doc) AnnotsAsync(page int, fn func([]PageAnnot, error)) {
	if d.closed.Load() || fn == nil {
		return
	}
	if page < 0 || page >= d.pageCount() {
		go fn(nil, ErrBadPage)
		return
	}
	d.hi <- func(f *fitz.Document) {
		if d.closed.Load() {
			return
		}
		annots, err := f.Annots(page)
		if err != nil {
			fn(nil, err)
			return
		}
		out := make([]PageAnnot, len(annots))
		for i, a := range annots {
			out[i] = PageAnnot{
				ID: int(a.ID), Type: a.Type, Rect: a.Rect, Quads: a.QuadPoints,
				Contents: a.Contents, Author: a.Author,
				Color: a.Color, Opacity: a.Opacity,
			}
		}
		fn(out, nil)
	}
}

// addAnnot queues one CreateAnnot round and delivers the new annotation's
// ID. Rect-based callers pass the position through e.Rect: the fork
// creates the annot first and positions it in the property-edit step (its
// own oracle tests use that sequence); markup callers (highlight) set
// quads instead, where a rect write would be rejected by MuPDF.
func (d *Doc) addAnnot(page int, t fitz.AnnotType, e fitz.AnnotEdit, fn func(id int, err error)) {
	if d.closed.Load() || fn == nil {
		return
	}
	if page < 0 || page >= d.pageCount() {
		go fn(0, ErrBadPage)
		return
	}
	d.hi <- func(f *fitz.Document) {
		if d.closed.Load() {
			return
		}
		id, err := f.CreateAnnot(page, t, fitz.Rect{}, e)
		fn(int(id), err)
	}
}

// badStyle reports color components or opacity outside 0..1 (NaN fails
// both comparisons). Only the kinds that carry /C or /CA are checked.
func badStyle(color RGB, opacity float64) bool {
	for _, c := range []float64{color.R, color.G, color.B, opacity} {
		if !(c >= 0 && c <= 1) {
			return true
		}
	}
	return false
}

// badEditStyle is badStyle over an AnnotEdit's optional halves: nil slices
// and pointers mean absent, so only the present values are checked.
func badEditStyle(e fitz.AnnotEdit) bool {
	for _, c := range e.Color {
		if !(c >= 0 && c <= 1) {
			return true
		}
	}
	return e.Opacity != nil && !(*e.Opacity >= 0 && *e.Opacity <= 1)
}

// AddHighlightAsync highlights text over quads (page space, points,
// top-left origin, fz_quad corner order) with color and opacity (0..1).
// Markup annots derive their rect from the quads; none is stored.
func (d *Doc) AddHighlightAsync(page int, quads []fitz.Quad, color RGB, opacity float64, fn func(id int, err error)) {
	if d.closed.Load() || fn == nil {
		return
	}
	if len(quads) == 0 {
		go fn(0, ErrBadQuads)
		return
	}
	if badStyle(color, opacity) {
		go fn(0, ErrBadParam)
		return
	}
	d.addAnnot(page, fitz.AnnotHighlight, fitz.AnnotEdit{
		QuadPoints: quads,
		Color:      []float64{color.R, color.G, color.B},
		Opacity:    &opacity,
	}, fn)
}

// AddUnderlineAsync and AddStrikeoutAsync are PURE ADDITIONS the issue-3
// annotation UI clearly needs: MuPDF creates each markup subtype through
// its own pdf_annot type, and the facade until now wrapped only the
// highlight one. Everything else mirrors AddHighlightAsync deliberately
// (same validation, same lane, same callback shape) so the diff stays
// purely additive; see the tests in edit_facade_markup_test.go.
func (d *Doc) AddUnderlineAsync(page int, quads []fitz.Quad, color RGB, opacity float64, fn func(id int, err error)) {
	d.addMarkupAsync(fitz.AnnotUnderline, page, quads, color, opacity, fn)
}

// AddStrikeoutAsync strikes text through over quads; see
// AddUnderlineAsync for why this addition exists.
func (d *Doc) AddStrikeoutAsync(page int, quads []fitz.Quad, color RGB, opacity float64, fn func(id int, err error)) {
	d.addMarkupAsync(fitz.AnnotStrikeOut, page, quads, color, opacity, fn)
}

// addMarkupAsync is the shared body of the three markup creators: same
// checks and the same AnnotEdit shape as AddHighlightAsync (quads carry
// the geometry; a rect write would be rejected by MuPDF for markup
// annots).
func (d *Doc) addMarkupAsync(t fitz.AnnotType, page int, quads []fitz.Quad, color RGB, opacity float64, fn func(id int, err error)) {
	if d.closed.Load() || fn == nil {
		return
	}
	if len(quads) == 0 {
		go fn(0, ErrBadQuads)
		return
	}
	if badStyle(color, opacity) {
		go fn(0, ErrBadParam)
		return
	}
	d.addAnnot(page, t, fitz.AnnotEdit{
		QuadPoints: quads,
		Color:      []float64{color.R, color.G, color.B},
		Opacity:    &opacity,
	}, fn)
}

// CreateAnnotAsync is the generic creator the typed Add*Async calls wrap:
// it creates one annotation of type t on page from e (nil pointers and
// slices mean absent) and delivers the new annotation's ID. User gestures
// keep going through the typed creators; this one serves exact
// restoration, where an undo stack re-creates a snapshot verbatim,
// subtypes the typed creators do not cover included (squiggly). Markup
// types need at least one quad (ErrBadQuads); color components and
// opacity must lie in 0..1 (ErrBadParam).
func (d *Doc) CreateAnnotAsync(page int, t fitz.AnnotType, e fitz.AnnotEdit, fn func(id int, err error)) {
	if d.closed.Load() || fn == nil {
		return
	}
	switch t {
	case fitz.AnnotHighlight, fitz.AnnotUnderline, fitz.AnnotSquiggly, fitz.AnnotStrikeOut:
		if len(e.QuadPoints) == 0 {
			go fn(0, ErrBadQuads)
			return
		}
	}
	if badEditStyle(e) {
		go fn(0, ErrBadParam)
		return
	}
	d.addAnnot(page, t, e, fn)
}

// AddTextAsync adds a sticky note anchored at rect (an icon-sized spot in
// page space) with note as its body. The text lives in the annotation's
// contents, not on the page.
func (d *Doc) AddTextAsync(page int, rect fitz.Rect, note string, fn func(id int, err error)) {
	d.addAnnot(page, fitz.AnnotText, fitz.AnnotEdit{
		Rect: &rect, Contents: note, SetContents: true,
	}, fn)
}

// AddFreeTextAsync adds a FreeText annotation: text drawn on the page
// inside rect (page space, points).
func (d *Doc) AddFreeTextAsync(page int, rect fitz.Rect, text string, fn func(id int, err error)) {
	d.addAnnot(page, fitz.AnnotFreeText, fitz.AnnotEdit{
		Rect: &rect, Contents: text, SetContents: true,
	}, fn)
}

// AddSquareAsync adds a rectangle annotation stroked with color and
// opacity (0..1). No fill: the fork's edit layer has no interior-color
// setter, and adding one would mean patching the fork, which this facade
// must not do.
func (d *Doc) AddSquareAsync(page int, rect fitz.Rect, color RGB, opacity float64, fn func(id int, err error)) {
	if d.closed.Load() || fn == nil {
		return
	}
	if badStyle(color, opacity) {
		go fn(0, ErrBadParam)
		return
	}
	d.addAnnot(page, fitz.AnnotSquare, fitz.AnnotEdit{
		Rect: &rect, Color: []float64{color.R, color.G, color.B}, Opacity: &opacity,
	}, fn)
}

// DeleteAnnotAsync removes the annotation with the given ID from page. A
// stale ID (already deleted, or held from an earlier save) surfaces the
// fork's fitz.ErrStaleRef unchanged.
func (d *Doc) DeleteAnnotAsync(page, id int, fn func(err error)) {
	if d.closed.Load() || fn == nil {
		return
	}
	if page < 0 || page >= d.pageCount() {
		go fn(ErrBadPage)
		return
	}
	d.hi <- func(f *fitz.Document) {
		if d.closed.Load() {
			return
		}
		fn(f.DeleteAnnot(page, int64(id)))
	}
}

// mutatePages runs one page-structure mutation and, when it succeeds,
// re-derives the cached state through the same code path Open uses (page
// count, sizes, origins, outline) and drops the text index built for the
// old page set. fn fires only after both steps, which is what pins the
// freshness contract above. A re-sync failure after a successful mutation
// reports ErrResyncFailed (wrapped closest to the cause): the edit IS in
// the live document and blind retries would duplicate it, while parts of
// the cached state may be stale until close/reopen.
func (d *Doc) mutatePages(mutate func(f *fitz.Document) error, fn func(err error)) {
	if d.closed.Load() || fn == nil {
		return
	}
	d.hi <- func(f *fitz.Document) {
		if d.closed.Load() {
			return
		}
		if err := mutate(f); err != nil {
			fn(err)
			return
		}
		if err := d.resyncPages(f); err != nil {
			fn(fmt.Errorf("%w: %v", ErrResyncFailed, err))
			return
		}
		fn(nil)
	}
}

// resyncPages is the worker-side half of mutatePages; see there.
func (d *Doc) resyncPages(f *fitz.Document) error {
	pages, sizes, origins, toc, err := deriveGeometry(f)
	if err != nil {
		return err
	}
	d.stMu.Lock()
	d.pages, d.sizes, d.origins, d.toc = pages, sizes, origins, toc
	if len(d.rotations) != pages {
		d.rotations = makeUnknownRotations(pages)
	}
	d.stMu.Unlock()
	// The old index maps text to dead page numbers after any structure
	// change; forcing a rebuild is cheaper than wrong search results.
	d.ixMu.Lock()
	d.index = nil
	d.ixMu.Unlock()
	return nil
}

// InsertBlankPageAsync inserts a blank page of size {w,h} points after
// page index after: -1 inserts at the front, NumPages()-1 appends.
func (d *Doc) InsertBlankPageAsync(after int, size [2]float64, fn func(err error)) {
	if d.closed.Load() || fn == nil {
		return
	}
	w, h := size[0], size[1]
	// NaN fails both comparisons; +Inf would build an absurd MediaBox and
	// only blow up later inside MuPDF, so reject it here with a clear error.
	if !(w > 0 && h > 0) || math.IsInf(w, 0) || math.IsInf(h, 0) {
		go fn(ErrBadSize)
		return
	}
	if after < -1 || after >= d.pageCount() {
		go fn(ErrBadPage)
		return
	}
	d.mutatePages(func(f *fitz.Document) error {
		if err := f.InsertBlankPage(after+1, w, h); err != nil {
			return err
		}
		d.spliceRotations(after+1, []int{0})
		return nil
	}, fn)
}

// RotatePageAsync sets page's rotation to deg, an absolute value of 0, 90,
// 180 or 270 (0 un-rotates; 90-degree steps only). Absolute, not relative:
// that is what the fork and mutool write, and the only sane shape for a UI
// control that reads the current value before deciding the next. Bound
// swaps at 90/270, so the re-sync updates that page's PageSize.
func (d *Doc) RotatePageAsync(page, deg int, fn func(err error)) {
	if d.closed.Load() || fn == nil {
		return
	}
	switch deg {
	case 0, 90, 180, 270:
	default:
		go fn(ErrBadRotate)
		return
	}
	if page < 0 || page >= d.pageCount() {
		go fn(ErrBadPage)
		return
	}
	d.mutatePages(func(f *fitz.Document) error {
		if err := f.SetPageRotation(page, deg); err != nil {
			return err
		}
		d.setRotation(page, deg)
		return nil
	}, fn)
}

// RotatePagesByAsync rotates each page in pages by delta degrees clockwise
// (delta must be a non-zero multiple of 90 mod 360, e.g. +90, -90, 180;
// 0 and multiples of 360 are rejected with ErrBadRotate so a no-op never
// marks a document dirty). Because go-fitz exposes only SetPageRotation
// (absolute), each page's initial /Rotate is probed once on first relative
// rotation via a low-DPI render comparison against /Rotate 0, then cached
// for subsequent turns. All pages rotate in one worker task followed by a
// single resync.
func (d *Doc) RotatePagesByAsync(pages []int, delta int, fn func(err error)) {
	if d.closed.Load() || fn == nil {
		return
	}
	if delta%90 != 0 || delta%360 == 0 {
		go fn(ErrBadRotate)
		return
	}
	unique, err := uniqueSortedPages(pages, d.pageCount())
	if err != nil {
		go fn(err)
		return
	}
	step := ((delta % 360) + 360) % 360
	d.mutatePages(func(f *fitz.Document) error {
		mutated := false
		for _, p := range unique {
			cur := d.rotationOf(p)
			probedZero := false
			if cur < 0 {
				var perr error
				cur, probedZero, perr = detectPageRotation(f, p)
				if perr != nil {
					if mutated || probedZero {
						_ = d.resyncPages(f)
						return fmt.Errorf("%w: detect page %d rotation: %v", ErrResyncFailed, p, perr)
					}
					return perr
				}
			}
			next := (cur + step) % 360
			if err := f.SetPageRotation(p, next); err != nil {
				if probedZero {
					// Restore the detected original rotation so a failed
					// write does not leave the page silently un-rotated.
					_ = f.SetPageRotation(p, cur)
				}
				if mutated {
					_ = d.resyncPages(f)
					return fmt.Errorf("%w: rotate page %d: %v", ErrResyncFailed, p, err)
				}
				return err
			}
			d.setRotation(p, next)
			mutated = true
		}
		return nil
	}, fn)
}

// DeletePageAsync removes the page at index page.
func (d *Doc) DeletePageAsync(page int, fn func(err error)) {
	if d.closed.Load() || fn == nil {
		return
	}
	if page < 0 || page >= d.pageCount() {
		go fn(ErrBadPage)
		return
	}
	d.mutatePages(func(f *fitz.Document) error {
		if err := f.DeletePage(page); err != nil {
			return err
		}
		d.dropRotations([]int{page})
		return nil
	}, fn)
}

// DeletePagesAsync removes all listed pages in a single worker task.
// Deleting every page in the document is rejected with ErrDeleteAllPages.
func (d *Doc) DeletePagesAsync(pages []int, fn func(err error)) {
	if d.closed.Load() || fn == nil {
		return
	}
	n := d.pageCount()
	unique, err := uniqueSortedPages(pages, n)
	if err != nil {
		go fn(err)
		return
	}
	if len(unique) >= n {
		go fn(ErrDeleteAllPages)
		return
	}
	d.mutatePages(func(f *fitz.Document) error {
		// Delete descending so earlier indices stay valid. Use DeletePage
		// per index (MuPDF's pdf_delete_page_range is half-open [start,end),
		// not inclusive).
		deleted := false
		for i := len(unique) - 1; i >= 0; i-- {
			if err := f.DeletePage(unique[i]); err != nil {
				if deleted {
					d.resetRotations(f.NumPage())
					_ = d.resyncPages(f)
					return fmt.Errorf("%w: partial delete: %v", ErrResyncFailed, err)
				}
				return err
			}
			deleted = true
		}
		d.dropRotations(unique)
		return nil
	}, fn)
}

// GraftPageAsync appends one page of a foreign PDF: srcPage (0-based) of
// the file at srcPath is grafted in after page index after of this
// document (-1 for the front). The fork opens the source inside this
// document's MuPDF context on the worker goroutine, the one-context trick
// cross-document grafting needs; the source may be open in another Doc at
// the same time, since that Doc owns a different document object.
func (d *Doc) GraftPageAsync(srcPath string, srcPage, after int, fn func(err error)) {
	if d.closed.Load() || fn == nil {
		return
	}
	// The upper bound of srcPage is checked by the fork against the live
	// source file; here only the sign is knowable without touching the
	// filesystem from the caller's goroutine.
	if srcPage < 0 || after < -1 || after >= d.pageCount() {
		go fn(ErrBadPage)
		return
	}
	d.GraftPagesAsync(srcPath, []int{srcPage}, after, fn)
}

// GraftPagesAsync grafts srcPages (0-based; nil imports all pages) from
// srcPath into this document after index after (-1 inserts at the front).
func (d *Doc) GraftPagesAsync(srcPath string, srcPages []int, after int, fn func(err error)) {
	if d.closed.Load() || fn == nil {
		return
	}
	if after < -1 || after >= d.pageCount() {
		go fn(ErrBadPage)
		return
	}
	var copied []int
	if srcPages != nil {
		if len(srcPages) == 0 {
			go fn(ErrEmptyPages)
			return
		}
		copied = make([]int, len(srcPages))
		for i, sp := range srcPages {
			if sp < 0 {
				go fn(ErrBadPage)
				return
			}
			copied[i] = sp
		}
	}
	d.mutatePages(func(f *fitz.Document) error {
		before := f.NumPage()
		if err := f.AppendPagesFromFile(srcPath, copied, after+1); err != nil {
			return err
		}
		added := f.NumPage() - before
		if added > 0 {
			d.spliceRotations(after+1, makeUnknownRotations(added))
		}
		return nil
	}, fn)
}

// ExtractPagesAsync copies the listed 0-based pages into a new PDF at
// outPath (atomic sibling temp + rename). Mutates nothing in memory and
// queues on the lo lane like SaveAsync. Targeting Path() is rejected with
// ErrExtractSamePath.
func (d *Doc) ExtractPagesAsync(pages []int, outPath string, opts fitz.SaveOptions, fn func(err error)) {
	if d.closed.Load() || fn == nil {
		return
	}
	if len(pages) == 0 {
		go fn(ErrEmptyPages)
		return
	}
	n := d.pageCount()
	copied := make([]int, len(pages))
	for i, p := range pages {
		if p < 0 || p >= n {
			go fn(ErrBadPage)
			return
		}
		copied[i] = p
	}
	d.lo <- func(f *fitz.Document) {
		if d.closed.Load() {
			return
		}
		absOut, err := filepath.Abs(outPath)
		if err != nil {
			fn(err)
			return
		}
		if absOpen, oerr := filepath.Abs(d.path); oerr == nil && absOut == absOpen {
			fn(ErrExtractSamePath)
			return
		}
		tmp, err := os.CreateTemp(filepath.Dir(absOut), ".gopdf-extract-*.pdf")
		if err != nil {
			fn(fmt.Errorf("fitz: extract: %w", err))
			return
		}
		tmpName := tmp.Name()
		tmp.Close()
		os.Remove(tmpName)
		if err := f.ExtractPagesToFile(copied, tmpName, opts); err != nil {
			os.Remove(tmpName)
			fn(err)
			return
		}
		if err := os.Rename(tmpName, absOut); err != nil {
			os.Remove(tmpName)
			fn(fmt.Errorf("fitz: extract: replace %s: %w", absOut, err))
			return
		}
		fn(nil)
	}
}

// MovePagesAsync reorders the document by moving the unique pages in pages
// (preserving their relative order) so they sit contiguously before index
// insertBefore (in pre-move 0..NumPages coordinates). Implemented wrap-only
// over the fork: extracts only the moved pages to a temporary PDF, grafts
// them at insertBefore, then deletes their original slots descending so the
// document never drops to zero pages and untouched pages stay intact.
func (d *Doc) MovePagesAsync(pages []int, insertBefore int, fn func(err error)) {
	if d.closed.Load() || fn == nil {
		return
	}
	n := d.pageCount()
	unique, err := uniqueSortedPages(pages, n)
	if err != nil {
		go fn(err)
		return
	}
	if insertBefore < 0 || insertBefore > n {
		go fn(ErrBadPage)
		return
	}
	perm := movePermutation(n, unique, insertBefore)
	if isIdentity(perm) {
		go fn(ErrNoopMove)
		return
	}
	d.mutatePages(func(f *fitz.Document) error {
		tmp, err := os.CreateTemp("", "gopdf-move-*.pdf")
		if err != nil {
			return fmt.Errorf("pdf: move pages temp: %w", err)
		}
		tmpName := tmp.Name()
		tmp.Close()
		os.Remove(tmpName)
		defer os.Remove(tmpName)

		if err := f.ExtractPagesToFile(unique, tmpName, fitz.SaveOptions{}); err != nil {
			return err
		}
		if err := f.AppendPagesFromFile(tmpName, nil, insertBefore); err != nil {
			return err
		}
		k := len(unique)
		for i := k - 1; i >= 0; i-- {
			orig := unique[i]
			delIdx := orig
			if orig >= insertBefore {
				delIdx += k
			}
			if err := moveDeletePageHook(f, delIdx); err != nil {
				// Graft already mutated the live document: resync cached
				// page state to match the live doc and surface ErrResyncFailed
				// so callers reload caches and warn the user.
				d.resetRotations(f.NumPage())
				_ = d.resyncPages(f)
				return fmt.Errorf("%w: delete after move graft: %v", ErrResyncFailed, err)
			}
		}
		d.permuteRotations(perm)
		return nil
	}, fn)
}

// IsNoopMove reports whether moving pages to before insertBefore in an
// n-page document would leave the page order unchanged (or is invalid).
// Shared by the app's Move Up/Down enablement and MovePagesAsync so the
// UI and core cannot drift apart.
func IsNoopMove(n int, pages []int, insertBefore int) bool {
	if n <= 0 || insertBefore < 0 || insertBefore > n {
		return true
	}
	unique, err := uniqueSortedPages(pages, n)
	if err != nil {
		return true
	}
	return isIdentity(movePermutation(n, unique, insertBefore))
}

// uniqueSortedPages validates every index against [0, n) and returns them
// sorted ascending with duplicates removed.
func uniqueSortedPages(pages []int, n int) ([]int, error) {
	if len(pages) == 0 {
		return nil, ErrEmptyPages
	}
	out := make([]int, len(pages))
	for i, p := range pages {
		if p < 0 || p >= n {
			return nil, ErrBadPage
		}
		out[i] = p
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// movePermutation returns the resulting page-index permutation after moving
// sorted unique pages to before insertBefore (0..n).
func movePermutation(n int, unique []int, insertBefore int) []int {
	inMoved := make([]bool, n)
	for _, p := range unique {
		inMoved[p] = true
	}
	perm := make([]int, 0, n)
	for i := 0; i < insertBefore; i++ {
		if !inMoved[i] {
			perm = append(perm, i)
		}
	}
	perm = append(perm, unique...)
	for i := insertBefore; i < n; i++ {
		if !inMoved[i] {
			perm = append(perm, i)
		}
	}
	return perm
}

func isIdentity(perm []int) bool {
	for i, v := range perm {
		if i != v {
			return false
		}
	}
	return true
}

func (d *Doc) rotationOf(page int) int {
	d.stMu.RLock()
	defer d.stMu.RUnlock()
	if page < 0 || page >= len(d.rotations) {
		return unknownRotation
	}
	return d.rotations[page]
}

func (d *Doc) setRotation(page, deg int) {
	d.stMu.Lock()
	defer d.stMu.Unlock()
	if page >= 0 && page < len(d.rotations) {
		d.rotations[page] = deg
	}
}

func (d *Doc) spliceRotations(at int, inserted []int) {
	d.stMu.Lock()
	defer d.stMu.Unlock()
	if at < 0 {
		at = 0
	}
	if at > len(d.rotations) {
		at = len(d.rotations)
	}
	out := make([]int, 0, len(d.rotations)+len(inserted))
	out = append(out, d.rotations[:at]...)
	out = append(out, inserted...)
	out = append(out, d.rotations[at:]...)
	d.rotations = out
}

func (d *Doc) dropRotations(uniqueAsc []int) {
	d.stMu.Lock()
	defer d.stMu.Unlock()
	drop := make(map[int]bool, len(uniqueAsc))
	for _, p := range uniqueAsc {
		drop[p] = true
	}
	out := d.rotations[:0]
	for i, r := range d.rotations {
		if !drop[i] {
			out = append(out, r)
		}
	}
	d.rotations = out
}

func (d *Doc) permuteRotations(perm []int) {
	d.stMu.Lock()
	defer d.stMu.Unlock()
	if len(d.rotations) != len(perm) {
		d.rotations = makeUnknownRotations(len(perm))
		return
	}
	out := make([]int, len(perm))
	for i, old := range perm {
		out[i] = d.rotations[old]
	}
	d.rotations = out
}

func (d *Doc) resetRotations(n int) {
	d.stMu.Lock()
	d.rotations = makeUnknownRotations(n)
	d.stMu.Unlock()
}

// detectPageRotation determines a page's current PDF /Rotate (0/90/180/270)
// without a fork getter by rendering the page at low DPI before and after
// setting /Rotate 0, then picking the clockwise rotation of the /Rotate-0
// image whose dimensions and pixels match the original render. probedZero
// reports whether /Rotate 0 was already written to the live page before any
// error. Called on the worker right before writing the new rotation, at most
// once per page.
func detectPageRotation(f *fitz.Document, page int) (rot int, probedZero bool, err error) {
	const probeDPI = 18.0
	orig, err := f.ImageDPI(page, probeDPI)
	if err != nil {
		return 0, false, err
	}
	orig = normalizeRGBA(orig)

	if err := f.SetPageRotation(page, 0); err != nil {
		return 0, false, err
	}
	probedZero = true
	at0, err := f.ImageDPI(page, probeDPI)
	if err != nil {
		return 0, true, err
	}
	at0 = normalizeRGBA(at0)

	ow, oh := orig.Rect.Dx(), orig.Rect.Dy()
	bestRot := 0
	bestScore := math.MaxFloat64
	found := false
	for _, r := range []int{0, 90, 180, 270} {
		cand := rotateRGBA(at0, r)
		cw, ch := cand.Rect.Dx(), cand.Rect.Dy()
		if absInt(ow-cw) > 1 || absInt(oh-ch) > 1 {
			continue
		}
		score := meanAbsDiffRGB(orig, cand)
		if !found || score < bestScore {
			found = true
			bestScore = score
			bestRot = r
		}
	}
	return bestRot, true, nil
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// meanAbsDiffRGB returns the average per-channel RGB absolute difference
// over the overlapping region of two 0-origin RGBA images.
func meanAbsDiffRGB(a, b *image.RGBA) float64 {
	w := min(a.Rect.Dx(), b.Rect.Dx())
	h := min(a.Rect.Dy(), b.Rect.Dy())
	if w <= 0 || h <= 0 {
		return math.MaxFloat64
	}
	var sum int64
	for y := 0; y < h; y++ {
		ao := y * a.Stride
		bo := y * b.Stride
		for x := 0; x < w; x++ {
			ap := ao + x*4
			bp := bo + x*4
			sum += int64(absInt(int(a.Pix[ap+0]) - int(b.Pix[bp+0])))
			sum += int64(absInt(int(a.Pix[ap+1]) - int(b.Pix[bp+1])))
			sum += int64(absInt(int(a.Pix[ap+2]) - int(b.Pix[bp+2])))
		}
	}
	return float64(sum) / float64(w*h*3)
}

// SaveAsync writes the document on the worker. The mechanics split by
// target (see savePath): a full save to a FOREIGN path is atomic through
// the fork's own sibling-temp+rename dance; a full save to Path() on
// POSIX gets the same dance from the facade (the previous good file
// survives a failed save; the doc keeps its open inode for lazy reads)
// while on Windows it demotes to an incremental save, because MuPDF
// 1.28's in-place writer removes the path first — and remove() of a file
// the document holds open is a sharing violation there. An incremental
// save (opts.Incremental) must target Path() (the fork rejects anything
// else) and appends an update section that MuPDF reconciles against the
// doc's open-time bytes on the way in, so edits from earlier in the
// session survive even a sideways save history.
//
// Saving mutates nothing in memory, so renders may legitimately overtake a
// queued save on the hi lane (they show the same state either way) and no
// re-sync runs; that is why Save queues on lo: a slow full save must not
// freeze page turns. Everything queued before the save is in the file;
// hi tasks that overtake a still-queued save also end up in it, which is
// harmless (the file is written from the same in-memory state).
//
// The callback is a promise the app MUST honor: Close drops queued lo
// tasks (its sentinel rides the hi lane, which always wins), so a save
// that is still queued when Close runs is silently lost and fn never
// fires — data loss, unlike a dropped render. Quit-time saving goes
// through the synchronous Save instead.
func (d *Doc) SaveAsync(path string, opts fitz.SaveOptions, fn func(err error)) {
	if d.closed.Load() || fn == nil {
		return
	}
	d.lo <- func(f *fitz.Document) {
		if d.closed.Load() {
			return
		}
		fn(d.savePath(f, path, opts))
	}
}

// savePath routes one save by target and platform (worker-only; see
// SaveAsync's comment). Errors from unresolvable paths pass through to the
// fork, which fails them at its own open/write.
func (d *Doc) savePath(f *fitz.Document, path string, opts fitz.SaveOptions) error {
	absOpen, oerr := filepath.Abs(d.path)
	var absTarget string
	var aerr error
	if oerr == nil {
		absTarget, aerr = filepath.Abs(path)
	}
	if oerr != nil || aerr != nil || absTarget != absOpen {
		// A foreign target takes the fork's own atomic temp+rename dance;
		// unresolvable paths error inside the fork. Incremental saves are
		// rejected by the fork everywhere but Path().
		return f.Save(path, opts)
	}
	if opts.Incremental {
		// Appended update section; reconciliation against the doc's
		// open-time bytes makes any earlier sideways save irrelevant.
		// Windows-safe: fz fopen("rb+") coexists with the doc's read
		// stream.
		return f.Save(path, opts)
	}
	if runtime.GOOS == "windows" {
		// MuPDF 1.28's full-save writer removes the target BEFORE writing,
		// and remove() of a file the doc holds open is a sharing violation
		// on Windows: the primary save flow would always fail. Demote to
		// an incremental save instead: it appends reconciled updates and
		// is the same platform the fork's own incremental path serves.
		// Two exception shapes on this branch (both loud, not silent):
		// compaction requests are stripped (MuPDF refuses incremental
		// writes with garbage collection), and a same-path save that wants
		// to CHANGE encryption has no incremental analogue — Save-As is
		// the supported route for that on Windows.
		fullOpts := opts
		fullOpts.Incremental = true
		fullOpts.Garbage = 0
		if fullOpts.Encryption != fitz.EncryptKeep {
			// EncryptKeep is "keep the doc's existing encryption", every
			// other value wants to set NEW encryption: incremental saves
			// reject that, so the honest answer is an explicit error.
			return fmt.Errorf("pdf: encryption-change same-path saves need Save-As on Windows")
		}
		return f.Save(path, fullOpts)
	}
	// POSIX same-path full save: sibling temp + rename. Strictly more
	// durable than MuPDF's own in-place write (which unlinks the live
	// file BEFORE writing: a mid-write failure strands the previous good
	// bytes), and the rename leaves the doc's open inode untouched, so
	// lazy reads never lose their bytes and no anchor bookkeeping is
	// needed.
	return d.saveRenamedOver(f, absTarget, opts)
}

// saveRenamedOver saves to a sibling temp file of absTarget and renames it
// over absTarget atomically (the fork's dance for a foreign target, applied
// from the facade where MuPDF would remove+recreate the live file).
func (d *Doc) saveRenamedOver(f *fitz.Document, absTarget string, opts fitz.SaveOptions) error {
	tmp, err := os.CreateTemp(filepath.Dir(absTarget), ".gopdf-save-*.pdf")
	if err != nil {
		return fmt.Errorf("fitz: save: %w", err)
	}
	tmpName := tmp.Name()
	tmp.Close()
	os.Remove(tmpName) // MuPDF creates the file itself
	err = f.Save(tmpName, opts)
	if err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, absTarget); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("fitz: save: replace %s: %w", absTarget, err)
	}
	return nil
}

// Save writes the document synchronously: it queues on the same lo lane as
// SaveAsync (everything about path handling applies equally) and blocks the
// CALLING goroutine until the save completes — or the doc closes, which
// returns ErrClosed rather than hanging. Quit-time "save before leaving"
// flows use this: waiting on the error beats losing the file. UI code must
// not call it from the UI thread (use SaveAsync elsewhere). Calling it from
// inside a facade callback is safe but pointless — callbacks run on the
// worker, so Save detects that and saves inline instead of waiting on
// itself (a plain enqueue-and-wait would deadlock the worker with one
// call).
func (d *Doc) Save(path string, opts fitz.SaveOptions) error {
	if d.closed.Load() {
		return ErrClosed
	}
	if g := d.loopGid.Load(); g != 0 && g == currentGid() {
		// On the worker (a callback context): the queued task would
		// only run when this goroutine returns to the loop, so run it
		// here against the same document.
		return d.savePath(d.fit, path, opts)
	}
	e := make(chan error, 1)
	task := func(f *fitz.Document) {
		e <- d.savePath(f, path, opts)
	}
	select {
	case d.lo <- task:
	case <-d.done:
		// Close landed (or landed first): the task was dropped by the
		// stop sentinel; saving is unreachable.
		return ErrClosed
	}
	select {
	case err := <-e:
		return err
	case <-d.done:
		// The save raced a concurrent Close. If the worker ran the
		// task, the error is still queued; if Close dropped the task,
		// `e` can receive nothing more (only the worker sends). Drain
		// once so a completed save is never misreported as ErrClosed.
		select {
		case err := <-e:
			return err
		default:
			return ErrClosed
		}
	}
}

// currentGid returns a stable identity for the calling goroutine by parsing
// its own stack header (goroutine IDs increase monotonically; two live
// goroutines never share one). The facade only compares it against the
// worker's id to detect callback contexts — never to renumber anything.
func currentGid() uint64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	// "goroutine 123 [running]:" — the id sits after the space.
	line := buf[:n]
	for i := len("goroutine "); i < len(line); i++ {
		if line[i] == ' ' {
			id, err := strconv.ParseUint(string(line[len("goroutine "):i]), 10, 64)
			if err == nil {
				return id
			}
			break
		}
	}
	return 0
}
