// gen_test.go builds the recognition test's fixture PNG once (committed
// under testdata/): two lines of plain black text on white, rendered with
// golang.org/x/image/font/gofont/goregular, the shape the OS engines
// read most reliably. The generator runs with -update to (re)write the
// file; tests read the committed bytes so CI never depends on the font
// drawer.
package ocr

import (
	"flag"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/math/fixed"
)

// fixturePath is the committed fixture's path.
const fixturePath = "testdata/sample.png"

// fixtureUpdate rewrites the fixture when -update is passed.
var fixtureUpdate = flag.Bool("update", false, "rewrite the OCR fixture PNG")

// drawFixture renders the fixture text at 32px on a white 640x160 image.
func drawFixture(t *testing.T) *image.RGBA {
	t.Helper()
	const size = 32
	face, err := newTestFace(goregular.TTF, size)
	if err != nil {
		t.Fatalf("parse goregular: %v", err)
	}
	defer face.Close()
	img := image.NewRGBA(image.Rect(0, 0, 640, 160))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	d := &font.Drawer{Dst: img, Src: image.NewUniform(color.Black), Face: face}
	d.Dot = fixed.P(24, 56)
	for _, line := range []string{"The quick brown fox", "jumps over the lazy dog"} {
		d.DrawString(line)
		d.Dot.Y += fixed.I(size + 14)
		d.Dot.X = fixed.I(24)
	}
	return img
}

// TestFixturePNG regenerates (with -update) or validates the fixture:
// the file exists and decodes as a PNG of the drawn size.
func TestFixturePNG(t *testing.T) {
	if *fixtureUpdate {
		if err := os.MkdirAll(filepath.Dir(fixturePath), 0o755); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(fixturePath)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, drawFixture(t)); err != nil {
			t.Fatal(err)
		}
		return
	}
	f, err := os.Open(fixturePath)
	if err != nil {
		t.Skipf("fixture not present (run go test ./internal/ocr/ -update): %v", err)
	}
	defer f.Close()
	cfg, err := png.DecodeConfig(f)
	if err != nil {
		t.Fatalf("fixture is not a PNG: %v", err)
	}
	if cfg.Width != 640 || cfg.Height != 160 {
		t.Fatalf("fixture size = %dx%d, want 640x160 (regenerate with -update)", cfg.Width, cfg.Height)
	}
}
