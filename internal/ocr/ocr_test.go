package ocr

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// TestRecognizePNGFixture recognizes the committed fixture PNG with the
// real OS engine and asserts the recognized text contains the drawn
// words. Skips when the engine is unavailable: a Windows CI runner
// without OCR language packs, or a platform without a backend build.
func TestRecognizePNGFixture(t *testing.T) {
	if err := Available(); err != nil {
		t.Skipf("OCR engine unavailable: %v", err)
	}
	png, err := os.ReadFile("testdata/sample.png")
	if err != nil {
		t.Skipf("fixture not present: %v", err)
	}
	// The WinRT backend occasionally fails a call with the bare HRESULT
	// 0x80070001 ("Incorrect function.") on a cold CI runner (observed
	// once on windows-latest); retry once so one transient engine hiccup
	// does not fail the run.
	text, err := RecognizePNG(png)
	if err != nil {
		time.Sleep(250 * time.Millisecond)
		text, err = RecognizePNG(png)
	}
	if err != nil {
		t.Fatalf("RecognizePNG: %v", err)
	}
	low := strings.ToLower(text)
	for _, word := range []string{"the", "quick", "brown", "fox", "jumps", "over", "lazy", "dog"} {
		if !strings.Contains(low, word) {
			t.Errorf("recognized text missing %q: %q", word, text)
		}
	}
}

// TestRecognizePNGEmptyInput: zero bytes are rejected before the engine
// is ever called, on every platform.
func TestRecognizePNGEmptyInput(t *testing.T) {
	if _, err := RecognizePNG(nil); err == nil {
		t.Fatal("empty input recognized without error")
	} else if !strings.Contains(err.Error(), "empty") {
		t.Fatalf("empty input error = %v, want it to name the empty image", err)
	}
}

// TestRecognizePNGGarbageInput: bytes that are not an image report an
// error (not a panic, not empty success). A working engine rejects the
// decode; an unavailable one returns ErrUnsupported; both are failures
// the UI can show, so either is acceptable here, but NOT success.
func TestRecognizePNGGarbageInput(t *testing.T) {
	text, err := RecognizePNG([]byte("not a png at all"))
	if err == nil {
		t.Fatalf("garbage input recognized as %q", text)
	}
	if errors.Is(err, ErrUnsupported) {
		return // unavailable engine: fine, that IS an error
	}
}

// TestErrUnsupportedExists pins the sentinel so the app layer can always
// errors.Is it, even on the platform with a working engine.
func TestErrUnsupportedExists(t *testing.T) {
	if ErrUnsupported == nil {
		t.Fatal("ErrUnsupported is nil")
	}
}
