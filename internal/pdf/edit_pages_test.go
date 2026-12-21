package pdf

// edit_pages_test.go covers the page-organization facade additions
// (issue 14): CanEdit/CanAssemble, InspectPageCount, RotatePagesByAsync
// (including initial /Rotate detection for pre-rotated pages),
// DeletePagesAsync (and ErrDeleteAllPages), GraftPagesAsync (multi-page
// and all-pages), ExtractPagesAsync (atomic + same-path guard), and
// MovePagesAsync (targeted move preserving text, rotation and annots).

import (
	"errors"
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gen2brain/go-fitz"
)

const (
	permsModifyOnly   = 1 << 3
	permsAssembleOnly = 1 << 10
)

func TestPermissionsEditAndAssemble(t *testing.T) {
	plain, encPrint := writeEncryptedPair(t, []string{textContent("locked")}, nil, "u", "o", permsPrintOnly)

	// Unencrypted doc grants both.
	p, err := Open(plain)
	if err != nil {
		t.Fatalf("open plain: %v", err)
	}
	defer p.Close()
	if !p.CanEdit() || !p.CanAssemble() {
		t.Fatalf("plain doc: CanEdit=%v CanAssemble=%v, want both true", p.CanEdit(), p.CanAssemble())
	}

	// Print-only doc denies both for user, grants both for owner.
	u, err := OpenWithPassword(encPrint, "u")
	if err != nil {
		t.Fatalf("open print-only user: %v", err)
	}
	defer u.Close()
	if u.CanEdit() || u.CanAssemble() {
		t.Fatalf("print-only user: CanEdit=%v CanAssemble=%v, want both false", u.CanEdit(), u.CanAssemble())
	}
	o, err := OpenWithPassword(encPrint, "o")
	if err != nil {
		t.Fatalf("open print-only owner: %v", err)
	}
	defer o.Close()
	if !o.CanEdit() || !o.CanAssemble() {
		t.Fatalf("print-only owner: CanEdit=%v CanAssemble=%v, want both true", o.CanEdit(), o.CanAssemble())
	}

	// Assemble-only grants CanAssemble; Modify-only grants CanEdit.
	_, encAsm := writeEncryptedPair(t, []string{textContent("asm")}, nil, "u", "o", permsAssembleOnly)
	asm, err := OpenWithPassword(encAsm, "u")
	if err != nil {
		t.Fatalf("open assemble-only: %v", err)
	}
	defer asm.Close()
	if !asm.CanAssemble() {
		t.Error("assemble-only user: CanAssemble=false, want true")
	}
	if asm.CanAnnotate() {
		t.Error("assemble-only user: CanAnnotate=true, want false")
	}

	_, encMod := writeEncryptedPair(t, []string{textContent("mod")}, nil, "u", "o", permsModifyOnly)
	mod, err := OpenWithPassword(encMod, "u")
	if err != nil {
		t.Fatalf("open modify-only: %v", err)
	}
	defer mod.Close()
	if !mod.CanEdit() {
		t.Error("modify-only user: CanEdit=false, want true")
	}
}

func TestInspectPageCount(t *testing.T) {
	path := writeTestPDF(t, genPDFBytes([]string{
		textContent("p1"), textContent("p2"), textContent("p3"),
	}, nil, nil))
	n, err := InspectPageCount(path)
	if err != nil {
		t.Fatalf("InspectPageCount: %v", err)
	}
	if n != 3 {
		t.Fatalf("InspectPageCount = %d, want 3", n)
	}

	_, enc := writeEncryptedPair(t, []string{textContent("secret")}, nil, "u", "o", permsAll)
	if _, err := InspectPageCount(enc); !errors.Is(err, ErrNeedsPassword) {
		t.Fatalf("InspectPageCount(encrypted): err=%v, want ErrNeedsPassword", err)
	}

	if _, err := InspectPageCount(filepath.Join(t.TempDir(), "missing.pdf")); err == nil {
		t.Fatal("InspectPageCount(missing): expected error")
	}
}

// cornerMarkContent draws a filled red square in the top-left corner of a
// 612x792 page (PDF user space y grows up, so top-left is x=[20..120],
// y=[672..772]) plus distinguishing text.
func cornerMarkContent(label string) string {
	return "1 0 0 rg 20 672 100 100 re f 0 0 0 rg " + textContent(label)
}

// redCorner reports which corner of img contains the red square: "TL", "TR",
// "BR", "BL" (or "" if none).
func redCorner(img *image.RGBA) string {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	isRed := func(x, y int) bool {
		c := img.RGBAAt(b.Min.X+x, b.Min.Y+y)
		return c.R > 200 && c.G < 80 && c.B < 80
	}
	m := 40 // well inside the 100pt square at 72 DPI (offset 20..120)
	switch {
	case isRed(m, m):
		return "TL"
	case isRed(w-1-m, m):
		return "TR"
	case isRed(w-1-m, h-1-m):
		return "BR"
	case isRed(m, h-1-m):
		return "BL"
	default:
		return ""
	}
}

func TestRotatePagesByDetectsInitialRotation(t *testing.T) {
	// Build a 4-page PDF whose pages start at /Rotate 0, 90, 180, 270.
	dir := t.TempDir()
	rawPath := filepath.Join(dir, "pre.pdf")
	if err := os.WriteFile(rawPath, genPDFBytes([]string{
		cornerMarkContent("r0"),
		cornerMarkContent("r90"),
		cornerMarkContent("r180"),
		cornerMarkContent("r270"),
	}, nil, nil), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := fitz.New(rawPath)
	if err != nil {
		t.Fatal(err)
	}
	for i, rot := range []int{0, 90, 180, 270} {
		if err := f.SetPageRotation(i, rot); err != nil {
			f.Close()
			t.Fatalf("seed rotate %d: %v", rot, err)
		}
	}
	seedPath := filepath.Join(dir, "seeded.pdf")
	if err := f.Save(seedPath, fitz.SaveOptions{}); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	// Reopen fresh through pdf.Open (all rotations start unknown = -1).
	d := openTestDoc(t, seedPath)

	// Rotate all 4 pages by +90 clockwise: 0->90 (TR), 90->180 (BR),
	// 180->270 (BL), 270->0 (TL).
	ch := make(chan error, 1)
	d.RotatePagesByAsync([]int{0, 1, 2, 3}, +90, func(err error) { ch <- err })
	waitErr(t, ch, "rotate all +90")

	out := filepath.Join(dir, "rotated.pdf")
	if err := d.Save(out, fitz.SaveOptions{}); err != nil {
		t.Fatalf("save rotated: %v", err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	g := openGen(t, raw)
	wantCorners := []string{"TR", "BR", "BL", "TL"}
	wantSizes := [][2]int{{792, 612}, {612, 792}, {792, 612}, {612, 792}}
	for p := 0; p < 4; p++ {
		img, err := g.ImageDPI(p, 72)
		if err != nil {
			t.Fatalf("render page %d: %v", p, err)
		}
		if got := redCorner(img); got != wantCorners[p] {
			t.Errorf("page %d after +90: corner=%q, want %q (size %dx%d)",
				p, got, wantCorners[p], img.Rect.Dx(), img.Rect.Dy())
		}
		b, err := g.Bound(p)
		if err != nil {
			t.Fatal(err)
		}
		if b.Dx() != wantSizes[p][0] || b.Dy() != wantSizes[p][1] {
			t.Errorf("page %d bound=%dx%d, want %dx%d", p, b.Dx(), b.Dy(), wantSizes[p][0], wantSizes[p][1])
		}
	}

	// Rotate page 0 back counterclockwise (-90): 90->0 (TL), cached path.
	ch2 := make(chan error, 1)
	d.RotatePagesByAsync([]int{0}, -90, func(err error) { ch2 <- err })
	waitErr(t, ch2, "rotate page 0 -90")
	if w, h := d.PageSize(0); w != 612 || h != 792 {
		t.Fatalf("page 0 after -90: %gx%g, want 612x792", w, h)
	}

	// Validation errors (including 0 / 360 no-op deltas).
	for _, bad := range []int{45, 0, 360, -360} {
		eCh := make(chan error, 1)
		d.RotatePagesByAsync([]int{0}, bad, func(err error) { eCh <- err })
		if err := recvErr(t, eCh, "bad delta"); err != ErrBadRotate {
			t.Fatalf("delta %d: %v, want ErrBadRotate", bad, err)
		}
	}
	eCh2 := make(chan error, 1)
	d.RotatePagesByAsync(nil, 90, func(err error) { eCh2 <- err })
	if err := recvErr(t, eCh2, "empty pages"); err != ErrEmptyPages {
		t.Fatalf("empty pages: %v, want ErrEmptyPages", err)
	}
}

func TestRotateBlankPreRotatedPage(t *testing.T) {
	// A blank non-square page (612x792) pre-rotated to /Rotate 90 has
	// 792x612 bounds; detectPageRotation must disambiguate its aspect
	// ratio against /Rotate 0 and rotate +90 into 612x792 (/Rotate 180).
	dir := t.TempDir()
	rawPath := filepath.Join(dir, "blank.pdf")
	if err := os.WriteFile(rawPath, genPDFBytes([]string{""}, nil, nil), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := fitz.New(rawPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.SetPageRotation(0, 90); err != nil {
		f.Close()
		t.Fatal(err)
	}
	seedPath := filepath.Join(dir, "blank90.pdf")
	if err := f.Save(seedPath, fitz.SaveOptions{}); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	d := openTestDoc(t, seedPath)
	if w, h := d.PageSize(0); w != 792 || h != 612 {
		t.Fatalf("initial blank pre-rotated page size = %gx%g, want 792x612", w, h)
	}
	ch := make(chan error, 1)
	d.RotatePagesByAsync([]int{0}, +90, func(err error) { ch <- err })
	waitErr(t, ch, "rotate blank pre-rotated +90")
	if w, h := d.PageSize(0); w != 612 || h != 792 {
		t.Fatalf("blank pre-rotated page size after +90 = %gx%g, want 612x792", w, h)
	}
}

func TestDeletePagesMultiAndGuard(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "five.pdf")
	if err := os.WriteFile(path, genPDFBytes([]string{
		textContent("P1"), textContent("P2"), textContent("P3"),
		textContent("P4"), textContent("P5"),
	}, nil, nil), 0o644); err != nil {
		t.Fatal(err)
	}
	d := openTestDoc(t, path)

	// Deleting all pages is rejected and leaves the doc intact.
	chAll := make(chan error, 1)
	d.DeletePagesAsync([]int{0, 1, 2, 3, 4}, func(err error) { chAll <- err })
	if err := recvErr(t, chAll, "delete all"); !errors.Is(err, ErrDeleteAllPages) {
		t.Fatalf("delete all: %v, want ErrDeleteAllPages", err)
	}
	if d.NumPages() != 5 {
		t.Fatalf("NumPages after rejected delete-all = %d, want 5", d.NumPages())
	}

	// Delete contiguous (1,2) + non-contiguous (4) in one call, with duplicate.
	ch := make(chan error, 1)
	d.DeletePagesAsync([]int{4, 1, 2, 1}, func(err error) { ch <- err })
	waitErr(t, ch, "delete multi")
	if d.NumPages() != 2 {
		t.Fatalf("NumPages after delete = %d, want 2", d.NumPages())
	}

	out := filepath.Join(dir, "after-del.pdf")
	if err := d.Save(out, fitz.SaveOptions{}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	g := openGen(t, raw)
	if g.NumPage() != 2 {
		t.Fatalf("reopened NumPage = %d, want 2", g.NumPage())
	}
	if got := pageText(t, g, 0); !strings.Contains(got, "P1") {
		t.Errorf("page 0 = %q, want P1", got)
	}
	if got := pageText(t, g, 1); !strings.Contains(got, "P4") {
		t.Errorf("page 1 = %q, want P4", got)
	}
}

func TestGraftPagesMultiAndAll(t *testing.T) {
	dir := t.TempDir()
	dstPath := filepath.Join(dir, "dst.pdf")
	srcPath := filepath.Join(dir, "src.pdf")
	if err := os.WriteFile(dstPath, genPDFBytes([]string{
		textContent("D1"), textContent("D2"),
	}, nil, nil), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcPath, genPDFBytes([]string{
		textContent("S1"), textContent("S2"), textContent("S3"),
	}, nil, nil), 0o644); err != nil {
		t.Fatal(err)
	}
	d := openTestDoc(t, dstPath)

	// Import all pages (nil) after page 0: D1, S1, S2, S3, D2.
	ch := make(chan error, 1)
	d.GraftPagesAsync(srcPath, nil, 0, func(err error) { ch <- err })
	waitErr(t, ch, "graft all")
	if d.NumPages() != 5 {
		t.Fatalf("NumPages after graft all = %d, want 5", d.NumPages())
	}

	// Import specific pages [2, 0] at front (after=-1): S3, S1, D1, S1, S2, S3, D2.
	ch2 := make(chan error, 1)
	d.GraftPagesAsync(srcPath, []int{2, 0}, -1, func(err error) { ch2 <- err })
	waitErr(t, ch2, "graft subset at front")
	if d.NumPages() != 7 {
		t.Fatalf("NumPages after graft subset = %d, want 7", d.NumPages())
	}

	out := filepath.Join(dir, "grafted.pdf")
	if err := d.Save(out, fitz.SaveOptions{}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	g := openGen(t, raw)
	want := []string{"S3", "S1", "D1", "S1", "S2", "S3", "D2"}
	if g.NumPage() != len(want) {
		t.Fatalf("reopened NumPage = %d, want %d", g.NumPage(), len(want))
	}
	for i, w := range want {
		if got := pageText(t, g, i); !strings.Contains(got, w) {
			t.Errorf("page %d = %q, want %q", i, got, w)
		}
	}
}

func TestExtractPagesAndSamePathGuard(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "src.pdf")
	if err := os.WriteFile(path, genPDFBytes([]string{
		textContent("E1"), textContent("E2"), textContent("E3"),
	}, nil, nil), 0o644); err != nil {
		t.Fatal(err)
	}
	d := openTestDoc(t, path)

	// Reject extracting over the open file itself.
	chSame := make(chan error, 1)
	d.ExtractPagesAsync([]int{0}, path, fitz.SaveOptions{}, func(err error) { chSame <- err })
	if err := recvErr(t, chSame, "extract same path"); !errors.Is(err, ErrExtractSamePath) {
		t.Fatalf("extract same path: %v, want ErrExtractSamePath", err)
	}

	// Extract pages [2, 0] to a new PDF.
	out := filepath.Join(dir, "extracted.pdf")
	ch := make(chan error, 1)
	d.ExtractPagesAsync([]int{2, 0}, out, fitz.SaveOptions{}, func(err error) { ch <- err })
	waitErr(t, ch, "extract pages")

	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	g := openGen(t, raw)
	if g.NumPage() != 2 {
		t.Fatalf("extracted NumPage = %d, want 2", g.NumPage())
	}
	if got := pageText(t, g, 0); !strings.Contains(got, "E3") {
		t.Errorf("extracted page 0 = %q, want E3", got)
	}
	if got := pageText(t, g, 1); !strings.Contains(got, "E1") {
		t.Errorf("extracted page 1 = %q, want E1", got)
	}
	if d.NumPages() != 3 {
		t.Fatalf("source doc modified by extract: NumPages=%d", d.NumPages())
	}
}

func TestMovePagesUpDownMultiAndAnnotPreserved(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "order.pdf")
	if err := os.WriteFile(path, genPDFBytes([]string{
		textContent("one"), textContent("two"), textContent("three"),
		textContent("four"), textContent("five"),
	}, nil, nil), 0o644); err != nil {
		t.Fatal(err)
	}
	d := openTestDoc(t, path)

	// Rotate page 1 ("two") to 90 and attach a sticky note to page 3 ("four").
	rCh := make(chan error, 1)
	d.RotatePageAsync(1, 90, func(err error) { rCh <- err })
	waitErr(t, rCh, "rotate two")

	nCh := make(chan idReply, 1)
	d.AddTextAsync(3, fitz.Rect{X0: 100, Y0: 100, X1: 120, Y1: 120}, "stay with four", func(id int, err error) {
		nCh <- idReply{id, err}
	})
	waitID(t, nCh, "add note on four")

	// Move page 3 ("four") up before page 1 ("two"):
	// [one, four, two, three, five].
	mCh := make(chan error, 1)
	d.MovePagesAsync([]int{3}, 1, func(err error) { mCh <- err })
	waitErr(t, mCh, "move four up")

	// Move non-contiguous [0, 2] ("one", "two") to the end (insertBefore=5):
	// [four, three, five, one, two].
	mCh2 := make(chan error, 1)
	d.MovePagesAsync([]int{0, 2}, 5, func(err error) { mCh2 <- err })
	waitErr(t, mCh2, "move one+two to end")

	// No-op move (already at front) returns ErrNoopMove instead of dirtying.
	mCh3 := make(chan error, 1)
	d.MovePagesAsync([]int{0}, 0, func(err error) { mCh3 <- err })
	if err := recvErr(t, mCh3, "noop move"); !errors.Is(err, ErrNoopMove) {
		t.Fatalf("noop move: %v, want ErrNoopMove", err)
	}

	// Verify rotated page "two" (now at index 4) still has 792x612 bounds.
	if w, h := d.PageSize(4); w != 792 || h != 612 {
		t.Fatalf("moved rotated page 4 size = %gx%g, want 792x612", w, h)
	}

	// Reopen oracle: save, reopen, verify text order, rotation, and note.
	out := filepath.Join(dir, "reordered.pdf")
	if err := d.Save(out, fitz.SaveOptions{}); err != nil {
		t.Fatalf("save reordered: %v", err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	g := openGen(t, raw)
	want := []string{"four", "three", "five", "one", "two"}
	if g.NumPage() != len(want) {
		t.Fatalf("reopened NumPage = %d, want %d", g.NumPage(), len(want))
	}
	for i, w := range want {
		if got := pageText(t, g, i); !strings.Contains(got, w) {
			t.Errorf("reopened page %d = %q, want %q", i, got, w)
		}
	}
	b4, err := g.Bound(4)
	if err != nil {
		t.Fatal(err)
	}
	if b4.Dx() != 792 || b4.Dy() != 612 {
		t.Errorf("reopened page 4 (two) bound = %dx%d, want 792x612", b4.Dx(), b4.Dy())
	}
	as, err := g.Annots(0)
	if err != nil {
		t.Fatalf("reopened page 0 annots: %v", err)
	}
	if len(as) != 1 || as[0].Contents != "stay with four" {
		t.Errorf("reopened page 0 (four) annots = %+v, want note 'stay with four'", as)
	}
}

func TestIsNoopMoveMatchesMovePagesAsync(t *testing.T) {
	// Verify IsNoopMove agrees with MovePagesAsync across a matrix of
	// contiguous, non-contiguous, boundary, and full-selection moves.
	cases := []struct {
		pages        []int
		insertBefore int
		wantNoop     bool
	}{
		{[]int{0}, 0, true},
		{[]int{0}, 1, true},
		{[]int{0}, 2, false},
		{[]int{3}, 4, true},
		{[]int{3}, 3, true},
		{[]int{3}, 2, false},
		{[]int{1, 2}, 1, true},
		{[]int{1, 2}, 3, true},
		{[]int{1, 2}, 0, false},
		{[]int{1, 2}, 4, false},
		{[]int{0, 2}, 0, false}, // compacts to [0, 2, 1, 3]
		{[]int{0, 2}, 4, false}, // moves to [1, 3, 0, 2]
		{[]int{0, 1, 2, 3}, 0, true},
		{[]int{0, 1, 2, 3}, 4, true},
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "four.pdf")
	if err := os.WriteFile(path, genPDFBytes([]string{
		textContent("A"), textContent("B"), textContent("C"), textContent("D"),
	}, nil, nil), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		if got := IsNoopMove(4, tc.pages, tc.insertBefore); got != tc.wantNoop {
			t.Errorf("IsNoopMove(4, %v, %d) = %v, want %v", tc.pages, tc.insertBefore, got, tc.wantNoop)
		}
		d := openTestDoc(t, path)
		ch := make(chan error, 1)
		d.MovePagesAsync(tc.pages, tc.insertBefore, func(err error) { ch <- err })
		err := recvErr(t, ch, "move matrix")
		if tc.wantNoop {
			if !errors.Is(err, ErrNoopMove) {
				t.Errorf("MovePagesAsync(%v, %d) err=%v, want ErrNoopMove", tc.pages, tc.insertBefore, err)
			}
		} else {
			if err != nil {
				t.Errorf("MovePagesAsync(%v, %d) unexpected err=%v", tc.pages, tc.insertBefore, err)
			}
		}
		d.Close()
	}
}

func TestMovePagesPartialDeleteResyncsAndReportsErrResyncFailed(t *testing.T) {
	// If DeletePage fails after AppendPagesFromFile already grafted the
	// moved page, MovePagesAsync must resync Doc's cached page count to
	// match the live document and return ErrResyncFailed so callers reload.
	dir := t.TempDir()
	path := filepath.Join(dir, "three.pdf")
	if err := os.WriteFile(path, genPDFBytes([]string{
		textContent("P1"), textContent("P2"), textContent("P3"),
	}, nil, nil), 0o644); err != nil {
		t.Fatal(err)
	}
	d := openTestDoc(t, path)

	origHook := moveDeletePageHook
	moveDeletePageHook = func(*fitz.Document, int) error {
		return errors.New("injected delete failure")
	}
	t.Cleanup(func() { moveDeletePageHook = origHook })

	ch := make(chan error, 1)
	d.MovePagesAsync([]int{2}, 0, func(err error) { ch <- err })
	err := recvErr(t, ch, "move partial failure")
	if !errors.Is(err, ErrResyncFailed) {
		t.Fatalf("partial move failure err = %v, want ErrResyncFailed", err)
	}
	// Graft succeeded before delete failed, so live doc has 4 pages and
	// cached NumPages must match 4 (not stale 3).
	if d.NumPages() != 4 {
		t.Fatalf("cached NumPages after partial move failure = %d, want 4", d.NumPages())
	}
}
