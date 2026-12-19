package ocr

import (
	"testing"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
)

// newTestFace parses TTF font bytes into a font.Face at the given pixel
// size (the generator path only; never shipped in the binary).
func newTestFace(ttf []byte, size int) (font.Face, error) {
	f, err := opentype.Parse(ttf)
	if err != nil {
		return nil, err
	}
	return opentype.NewFace(f, &opentype.FaceOptions{
		Size:    float64(size),
		DPI:     72, // size is pixels: no DPI inflation at the drawer
		Hinting: font.HintingNone,
	})
}

// TestFaceFixtureSmoke keeps the fixture generator honest: the face
// measures a nonzero advance for a wide letter.
func TestFaceFixtureSmoke(t *testing.T) {
	face, err := newTestFace(goregular.TTF, 32)
	if err != nil {
		t.Fatal(err)
	}
	defer face.Close()
	adv, ok := face.GlyphAdvance('W')
	if !ok || adv <= 0 {
		t.Fatalf("GlyphAdvance('W') = %v, %v; want a positive advance", adv, ok)
	}
}
