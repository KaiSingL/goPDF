// Package pdf wraps go-fitz (MuPDF) for the GoPDF reader: opening documents,
// rendering pages to *image.RGBA at a target DPI with rotation, outlines,
// page geometry, and an async text index for search.
//
// The package must stay free of MyGo imports so it can be tested headlessly.
//
// # Threading model
//
// MuPDF requires each goroutine to use its own Document and forbids racing
// with Close. Every Doc therefore owns exactly one background goroutine that
// holds the *fitz.Document for its whole life. Open does the cheap
// synchronous setup (page count, sizes, outline, metadata); everything that
// can be slow (rendering, text extraction) runs as a task on that goroutine.
//
// RenderAsync and IndexAsync deliver results through callbacks that run on
// the worker goroutine — never the UI thread. Callers hop to the UI thread
// themselves (mygo Window.Update). Callbacks may stop firing after Close, or
// when the doc was closed before the task ran: the UI must treat them as
// best-effort and re-check tab liveness inside the callback.
//
// The editing facade (edit.go) queues annotations, page organization and
// saves onto the same worker; its freshness contract (which callbacks
// guarantee post-edit geometry and pixels) is documented there.
//
// Encrypted documents: Open refuses a password-protected file with an
// error wrapping fitz.ErrNeedsPassword; OpenWithPassword (password.go)
// authenticates instead, and the permission snapshot (Permissions,
// CanAnnotate, ...) is captured at open, before the worker exists.
//
// # Coordinate systems
//
// Page sizes and TextSpan coordinates are in PDF points (1/72 inch), origin
// at the top-left of the page, y growing down. A rendered image at DPI d is
// scaled by d/72, so a span's pixel rectangle on a render is
// (X*d/72, Y*d/72, W*d/72, H*d/72). Rotation is NOT applied to PageSize or
// spans; the viewer swaps width/height and transforms overlay rectangles for
// 90/270 rotation itself.
package pdf

import (
	"fmt"
	"image"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/gen2brain/go-fitz"
)

// Kind distinguishes render requests so the UI can route results.
type Kind int

const (
	KindPage  Kind = iota // full page render at the viewer's DPI
	KindThumb             // small thumbnail render (sidebar), typically 72 DPI
)

// OutlineNode is one entry of the document's table of contents tree.
type OutlineNode struct {
	Title    string
	Page     int // 0-based page to jump to; -1 when the entry has no target
	Children []OutlineNode
}

// TextSpan is a positioned run of text on a page, in points (see package
// comment). Spans roughly correspond to source lines of text.
type TextSpan struct {
	Page int
	X, Y float64 // top-left of the span
	W, H float64 // width and height
	Text string
}

// SearchHit is one match: the page, every span the match covers, and —
// when it comes from MuPDF's own search — the exact hit rectangle in
// page space (points, against the box origin, as spans are).
type SearchHit struct {
	Page  int
	Spans []TextSpan
	Rects []HitRect // exact fz_search geometry; nil for text-only hits
}

// CacheKey identifies a rendered page image.
type CacheKey struct {
	Page   int
	DPI    int
	Rotate int
}

// Key returns the cache key for a render request.
func (r RenderReq) Key() CacheKey { return CacheKey{r.Page, r.DPI, r.Rotate} }

// RenderReq describes one asynchronous render.
type RenderReq struct {
	Page   int
	DPI    int
	Rotate int // 0 | 90 | 180 | 270
	Kind   Kind
}

// DPI limits: 25% zoom of a 72dpi-equivalent view up to 400% on a retina
// screen. Values outside are clamped.
const (
	MinDPI = 36
	MaxDPI = 600
	// ThumbDPI is the sidebar thumbnail resolution (spec §13 default).
	// Thumbs show at 120 DIP height — ≤240px on a 2× display — so 48 DPI
	// (528px on a letter page) stays oversampled on any screen: bytes drop
	// 2.25× with nothing visible lost.
	ThumbDPI = 48
)

// Every MuPDF context (one per open document, plus transient ones) bounds
// its resource store — decoded fonts, images — by MaxStore bytes of C-heap
// the Go runtime cannot see or collect. The upstream default is 256MB per
// context; 64MB keeps re-decode cost negligible for real documents while
// bounding the invisible heap a tab session can sit on. Must run before
// the first fitz.New, which package init guarantees.
func init() { fitz.MaxStore = 64 << 20 }

// Errors returned by the package.
var (
	ErrClosed    = fmt.Errorf("pdf: document closed")
	ErrBadPage   = fmt.Errorf("pdf: page out of range")
	ErrBadDPI    = fmt.Errorf("pdf: dpi out of range")
	ErrBadRotate = fmt.Errorf("pdf: rotation must be 0, 90, 180 or 270")
)

var docSeq atomic.Uint64

// Doc is one open document. Create with Open. All methods are safe from any
// goroutine; slow work happens on the doc's worker (see package comment).
type Doc struct {
	path    string
	id      string
	pages   int
	meta    map[string]string
	sizes   [][2]float64 // raw page size in points, per page
	origins [][2]float64 // Bound().Min per page: a CropBox not starting at
	// 0,0 carries every page-space coordinate with this offset
	toc []OutlineNode
	// rotations tracks each page's known absolute PDF /Rotate (0/90/180/270),
	// or -1 when not yet probed from MuPDF. Kept in sync with page mutations
	// under stMu so relative rotations only probe a page's initial /Rotate once.
	rotations []int

	// perms records the granted permissions by Permission rune value
	// (the fork's codes are ASCII: 'p', 'c', 'e', ... all below 128).
	// A bitwise mask will NOT do: the rune values overlap in bits, so
	// "is 'c' granted" cannot be answered from an OR of codes. Written
	// once before the worker starts, never re-read from the document,
	// so callers on any goroutine get a cheap stable snapshot.
	perms [128]bool

	// stMu guards the five derived-state fields above. Open writes them
	// once before the worker starts; the edit facade (edit.go) rewrites
	// them on the worker after page-structure mutations; any goroutine
	// reads them through pageCount/PageSize/PageOrigin/Outline/
	// Permissions. (perms is written at open and never rewritten: saves
	// do not change the live document's crypt state.)
	stMu sync.RWMutex

	fit *fitz.Document            // set by Open, read by Close after <-d.done
	hi  chan func(*fitz.Document) // page renders: latency-sensitive
	lo  chan func(*fitz.Document) // thumbnails, index builds

	// loopGid is the worker goroutine's identity, captured at loop start
	// so nested facade calls (synchronous Save from inside a callback)
	// can run inline instead of queueing behind themselves. 0 until set:
	// the store happens inside the worker with no happens-before edge to
	// the other goroutines' reads, so it rides an atomic.
	loopGid atomic.Uint64

	closed atomic.Bool
	done   chan struct{}

	closeOnce sync.Once // guards the stop sequence; Close is idempotent

	ixMu  sync.Mutex
	index *Index // built at most once by IndexAsync
}

// Open opens the file at path and returns a Doc ready for rendering.
// Password-protected files return an error wrapping fitz.ErrNeedsPassword;
// open those with OpenWithPassword (password.go), which the v2 password
// prompt flow drives.
func Open(path string) (*Doc, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	fit, err := fitz.New(abs)
	if err != nil {
		// fitz.New hands the Document back TOGETHER with
		// ErrNeedsPassword (it must be authenticated before use): close
		// it or its MuPDF context leaks. v1 dropped it on the floor.
		if fit != nil {
			fit.Close()
		}
		return nil, fmt.Errorf("pdf: open %s: %w", abs, err)
	}
	return newDoc(fit, abs)
}

// newDoc finishes every successful open: it builds the Doc, derives the
// cached geometry and the permission snapshot on the caller's goroutine
// (the one that owns the fitz document at this point), then hands the
// document to the worker via the go statement's happens-before edge.
// Open and OpenWithPassword share it so the two paths cannot drift.
func newDoc(fit *fitz.Document, abs string) (*Doc, error) {
	d := &Doc{
		path: abs,
		id:   fmt.Sprintf("doc-%d", docSeq.Add(1)),
		meta: trimMeta(fit.Metadata()),
		hi:   make(chan func(*fitz.Document), 64),
		lo:   make(chan func(*fitz.Document), 128),
		done: make(chan struct{}),
	}
	pages, sizes, origins, toc, err := deriveGeometry(fit)
	if err != nil {
		fit.Close()
		return nil, err
	}
	d.pages, d.sizes, d.origins, d.toc = pages, sizes, origins, toc
	d.rotations = makeUnknownRotations(pages)
	d.perms = snapshotPermissions(fit)

	// CJK glyph fallback (issue 5): the bundled MuPDF ships without CJK
	// fonts, so PDFs whose CJK fonts are not embedded render mojibake
	// through MuPDF's hail-mary substitute font. Arm the context with an
	// OS CJK font when one exists — PDFs only, best-effort: every failure
	// path leaves rendering exactly as before, and the font loads lazily
	// so documents that never ask for it pay nothing. Before the go
	// statement: the install happens-before the worker's first use.
	armCJKFallback(fit, d.meta["format"])

	// Hand the fitz document to the worker by passing it as an argument: the
	// `go` statement is the happens-before edge. (A handover task queued on
	// the channel is NOT safe: Close sets closed before queueing the stop
	// sentinel, so the worker's stale-work drop could swallow the handover
	// and leave d.fit nil — found by TestOpenBasics.)
	d.fit = fit
	go d.loop(fit)
	return d, nil
}

// deriveGeometry walks the live document and rebuilds every piece of
// derived state Doc caches: page count, per-page sizes and box origins, and
// the outline tree. Open runs it once before the worker exists; the edit
// facade re-runs it on the worker after each successful page-structure
// mutation (insert, rotate, delete, graft), so both callers share one code
// path and can never drift apart.
func deriveGeometry(fit *fitz.Document) (pages int, sizes, origins [][2]float64, toc []OutlineNode, err error) {
	pages = fit.NumPage()
	sizes = make([][2]float64, pages)
	origins = make([][2]float64, pages)
	for i := 0; i < pages; i++ {
		b, err := fit.Bound(i)
		if err != nil {
			return 0, nil, nil, nil, fmt.Errorf("pdf: page %d bounds: %w", i, err)
		}
		sizes[i] = [2]float64{float64(b.Dx()), float64(b.Dy())}
		origins[i] = [2]float64{float64(b.Min.X), float64(b.Min.Y)}
	}
	return pages, sizes, origins, outlineTree(fit), nil // empty outline is not an error (fitz quirk)
}

// armCJKFallback installs the OS CJK fallback font into a fresh document's
// context: format must be a PDF (the bundled MuPDF's missing-CJK-font
// failure mode is a PDF font-loading path), and an OS candidate must exist
// (a plain file stat inside the fork). All failure is silent — without the
// font, rendering is exactly what it has always been. (Issue 5.)
func armCJKFallback(fit *fitz.Document, format string) {
	if !strings.HasPrefix(format, "PDF") {
		return
	}
	if path, ok := fitz.CJKFallbackFontPath(); ok {
		fit.InstallCJKFallback(path)
	}
}

// loop is the Doc's worker goroutine: the only goroutine that uses fit.
// Tasks queued after Close are dropped; nil is the stop sentinel. Page
// renders (the hi lane) run before thumbnails and index work (lo): a page
// the user jumped to must not queue behind a wall of sidebar thumbnails.
func (d *Doc) loop(fit *fitz.Document) {
	defer close(d.done)
	d.loopGid.Store(currentGid())
	for {
		var task func(*fitz.Document)
		select {
		case task = <-d.hi: // a page render is waiting: it goes first
		default:
			select {
			case task = <-d.hi:
			case task = <-d.lo:
			}
		}
		if task == nil {
			// Stop must be checked first: Close sets closed BEFORE queueing
			// nil, so a closed check in front would swallow the sentinel and
			// deadlock Close (found by TestOpenBasics).
			return
		}
		if d.closed.Load() {
			continue // drop stale work, keep draining
		}
		task(fit)
	}
}

// HitRect is one exact search-hit rectangle in page space (PDF points,
// top-left origin), from MuPDF's own search — unlike TextSpan rectangles,
// whose widths the HTML text extraction only estimates.
type HitRect struct{ X0, Y0, X1, Y1 float64 }

// SelectionResult is the exact geometry and text of one selection.
type SelectionResult struct {
	Quads []HitRect // exact fz_highlight_selection quads, page space
	Text  string    // fz_copy_selection text of the same range
}

// SelectionAsync computes the exact selection between two page-space
// points on the hi lane (drag feedback is latency-sensitive) and calls
// fn on the worker goroutine. The fork caches each page's structured
// text, so only the first selection on a page pays the extraction.
func (d *Doc) SelectionAsync(page int, x0, y0, x1, y1 float64, fn func(SelectionResult, error)) {
	if d.closed.Load() || fn == nil {
		return
	}
	if page < 0 || page >= d.pageCount() {
		go fn(SelectionResult{}, ErrBadPage)
		return
	}
	d.hi <- func(f *fitz.Document) {
		if d.closed.Load() {
			return
		}
		quads, text, err := f.SelectionQuads(page, x0, y0, x1, y1)
		if err != nil {
			fn(SelectionResult{}, err)
			return
		}
		res := SelectionResult{Text: text, Quads: make([]HitRect, len(quads))}
		for i, q := range quads {
			res.Quads[i] = HitRect{X0: q.X0, Y0: q.Y0, X1: q.X1, Y1: q.Y1}
		}
		fn(res, nil)
	}
}

// SearchQuadsAsync returns the exact hit rectangles of needle on one page
// through MuPDF's fz_search (case-insensitive, up to 64 per page) on the
// doc worker; fn runs on that goroutine. Used for painting highlights.
func (d *Doc) SearchQuadsAsync(page int, needle string, fn func([]HitRect, error)) {
	if d.closed.Load() || fn == nil {
		return
	}
	if page < 0 || page >= d.pageCount() || needle == "" {
		if fn != nil {
			go fn(nil, ErrBadPage)
		}
		return
	}
	d.hi <- func(f *fitz.Document) { // interactive: ahead of thumbnails
		if d.closed.Load() {
			return
		}
		quads, err := f.SearchPage(page, needle)
		if err != nil {
			fn(nil, err)
			return
		}
		out := make([]HitRect, len(quads))
		for i, q := range quads {
			out[i] = HitRect{X0: q.X0, Y0: q.Y0, X1: q.X1, Y1: q.Y1}
		}
		fn(out, nil)
	}
}

// Path returns the absolute path the document was opened from.
func (d *Doc) Path() string { return d.path }

// ID returns a unique id for this open instance (a path can be open twice).
func (d *Doc) ID() string { return d.id }

// pageCount snapshots the cached page count. The edit facade rewrites it on
// the worker after page mutations, so plain field reads from other
// goroutines would race; everything internal goes through here.
func (d *Doc) pageCount() int {
	d.stMu.RLock()
	defer d.stMu.RUnlock()
	return d.pages
}

// NumPages returns the number of pages.
func (d *Doc) NumPages() int { return d.pageCount() }

// Meta returns document metadata (format, title, author, ...). Values are
// trimmed of the NUL padding go-fitz's fixed-buffer lookup leaves in place;
// absent fields are "".
func (d *Doc) Meta() map[string]string { return d.meta }

// trimMeta cuts each metadata value at its first NUL. go-fitz v1.28.2's
// Metadata converts a fixed 256-byte C buffer with string(buf) without
// locating the terminator, so every value arrives NUL-padded (verified
// empirically; see cache/pdf test suite).
func trimMeta(m map[string]string) map[string]string {
	for k, v := range m {
		if i := strings.IndexByte(v, 0); i >= 0 {
			m[k] = v[:i]
		}
	}
	return m
}

// PageSize returns the raw page size in points, before any viewer rotation.
// For 90/270 rotation the caller swaps the values.
func (d *Doc) PageSize(page int) (w, h float64) {
	d.stMu.RLock()
	defer d.stMu.RUnlock()
	if page < 0 || page >= d.pages {
		if len(d.sizes) == 0 {
			return 612, 792 // US Letter fallback
		}
		page = 0
	}
	return d.sizes[page][0], d.sizes[page][1]
}

// PageOrigin returns the page's Bound().Min in points: fitz reports
// page-space coordinates (text spans, search quads) against the box
// origin, so mapping them onto a 0,0-anchored view subtracts this. It is
// 0,0 for ordinary pages and the CropBox offset for cropped ones.
func (d *Doc) PageOrigin(page int) (x, y float64) {
	d.stMu.RLock()
	defer d.stMu.RUnlock()
	if page < 0 || page >= d.pages {
		if len(d.origins) == 0 {
			return 0, 0
		}
		page = 0
	}
	return d.origins[page][0], d.origins[page][1]
}

// Outline returns the table of contents tree; empty when the file has none.
func (d *Doc) Outline() []OutlineNode {
	d.stMu.RLock()
	defer d.stMu.RUnlock()
	return d.toc
}

// outlineTree converts fitz's flat leveled ToC into a tree. fitz returns
// ErrLoadOutline for documents that simply have no outline — not an error.
func outlineTree(fit *fitz.Document) []OutlineNode {
	flat, err := fit.ToC()
	if err != nil || len(flat) == 0 {
		return nil
	}
	var roots []OutlineNode
	// Simple stack walk (levels start at 1 and may skip).
	type frame struct {
		node  *OutlineNode
		level int
	}
	var frames []frame
	for _, e := range flat {
		n := OutlineNode{Title: e.Title, Page: e.Page}
		for len(frames) > 0 && e.Level <= frames[len(frames)-1].level {
			frames = frames[:len(frames)-1]
		}
		if len(frames) == 0 {
			roots = append(roots, n)
			frames = append(frames, frame{&roots[len(roots)-1], e.Level})
		} else {
			p := frames[len(frames)-1].node
			p.Children = append(p.Children, n)
			frames = append(frames, frame{&p.Children[len(p.Children)-1], e.Level})
		}
	}
	return roots
}

// RenderAsync renders one page and calls fn on the worker goroutine with the
// result. DPI is clamped to [MinDPI, MaxDPI] and rounded; rotate must be
// 0/90/180/270. The returned image is a fresh 0-origin RGBA owned by the
// caller. After Close the callback may never run.
func (d *Doc) RenderAsync(req RenderReq, fn func(*image.RGBA, error)) {
	if d.closed.Load() {
		return
	}
	dpi := req.DPI
	if dpi < MinDPI {
		dpi = MinDPI
	}
	if dpi > MaxDPI {
		dpi = MaxDPI
	}
	req.DPI = dpi
	switch req.Rotate {
	case 0, 90, 180, 270:
	default:
		req.Rotate = 0
	}
	if req.Page < 0 || req.Page >= d.pageCount() {
		if fn != nil {
			go fn(nil, ErrBadPage)
		}
		return
	}
	// Page renders take the priority lane: they are what the user is
	// looking at (far jumps must not queue behind sidebar thumbnails).
	lane := d.lo
	if req.Kind == KindPage {
		lane = d.hi
	}
	lane <- func(f *fitz.Document) {
		if d.closed.Load() || fn == nil {
			return
		}
		img, err := f.ImageDPI(req.Page, float64(req.DPI))
		if err != nil {
			fn(nil, err)
			return
		}
		img = normalizeRGBA(img)
		if req.Rotate != 0 {
			img = rotateRGBA(img, req.Rotate)
		}
		fn(img, nil)
	}
}

// RenderThumb renders page 0 of the file at path at ThumbDPI, opening and
// closing a document just for that one page. Unlike Open it never walks
// the page tree (one Bound per page), the outline or the metadata, so the
// launcher's on-demand thumbnails of recent documents cost a single page
// load each instead of a full document load. The image is a fresh
// 0-origin RGBA owned by the caller.
func RenderThumb(path string) (*image.RGBA, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	fit, err := fitz.New(abs)
	if err != nil {
		return nil, fmt.Errorf("pdf: open %s: %w", abs, err)
	}
	defer fit.Close()

	// Same CJK fallback policy as Open: launcher thumbnails of CJK PDFs
	// must not be the only place still painting mojibake.
	armCJKFallback(fit, fit.Metadata()["format"])

	img, err := fit.ImageDPI(0, ThumbDPI)
	if err != nil {
		return nil, fmt.Errorf("pdf: thumb %s: %w", abs, err)
	}
	return normalizeRGBA(img), nil
}

// IndexAsync builds (once) the searchable text index of the whole document
// and calls fn on the worker goroutine. Later calls reuse the built index
// and call fn synchronously from the calling goroutine when it is ready;
// before that they are ignored (the first callback still fires).
func (d *Doc) IndexAsync(fn func(*Index, error)) {
	d.ixMu.Lock()
	if d.index != nil {
		ix := d.index
		d.ixMu.Unlock()
		if fn != nil {
			fn(ix, nil)
		}
		return
	}
	d.ixMu.Unlock()
	if d.closed.Load() {
		return
	}
	d.lo <- func(f *fitz.Document) {
		d.ixMu.Lock()
		if d.index != nil || d.closed.Load() {
			ix := d.index
			d.ixMu.Unlock()
			if fn != nil && ix != nil {
				fn(ix, nil)
			}
			return
		}
		n := d.pageCount()
		ix := &Index{pages: n}
		ix.Spans = make([][]TextSpan, n)
		ix.Text = make([]string, n)
		var err error
		for p := 0; p < n; p++ {
			html, e := f.HTML(p, false)
			if e != nil {
				err = e
				break
			}
			ix.Spans[p] = extractSpans(html, p)
			if t, e := f.Text(p); e == nil {
				ix.Text[p] = t
			}
		}
		d.index = ix
		d.ixMu.Unlock()
		if fn != nil {
			fn(ix, err)
		}
	}
}

// Close stops the worker and releases the MuPDF document. Pending callbacks
// may be dropped. Close is idempotent and waits for the worker to finish;
// concurrent and repeated calls block until the first Close completed.
func (d *Doc) Close() {
	// The whole stop sequence must be inside the Once: a second Close must
	// not repeat _ = d.fit.Close() — that drops the MuPDF document twice and
	// crashes in cgo (found by TestCloseIdempotent).
	d.closeOnce.Do(func() {
		d.closed.Store(true)
		d.hi <- nil
		<-d.done
		_ = d.fit.Close()
	})
}

// normalizeRGBA copies a possibly non-zero-origin fitz render into a fresh
// 0-origin image (MuPDF can emit negative origins for cropped pages).
func normalizeRGBA(img *image.RGBA) *image.RGBA {
	if img == nil {
		return nil
	}
	r := img.Rect
	if r.Min == (image.Point{}) {
		return img
	}
	out := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	for y := 0; y < r.Dy(); y++ {
		so := img.PixOffset(r.Min.X, r.Min.Y+y)
		do := out.PixOffset(0, y)
		copy(out.Pix[do:do+r.Dx()*4], img.Pix[so:so+r.Dx()*4])
	}
	return out
}

// rotateRGBA returns img rotated by 90/180/270 degrees clockwise, lossless.
// rot must already be validated.
func rotateRGBA(img *image.RGBA, rot int) *image.RGBA {
	if img == nil {
		return nil
	}
	w, h := img.Rect.Dx(), img.Rect.Dy()
	var out *image.RGBA
	switch rot {
	case 90:
		out = image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				so := img.PixOffset(x, y)
				do := out.PixOffset(h-1-y, x)
				copy(out.Pix[do:do+4], img.Pix[so:so+4])
			}
		}
	case 180:
		out = image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				so := img.PixOffset(x, y)
				do := out.PixOffset(w-1-x, h-1-y)
				copy(out.Pix[do:do+4], img.Pix[so:so+4])
			}
		}
	case 270:
		out = image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				so := img.PixOffset(x, y)
				do := out.PixOffset(y, w-1-x)
				copy(out.Pix[do:do+4], img.Pix[so:so+4])
			}
		}
	default:
		return img
	}
	return out
}
