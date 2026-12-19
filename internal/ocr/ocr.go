// Package ocr wraps the operating system's native OCR engine for the
// reader's "OCR current page" action (issue 10): the pixels of the page
// render are sent to Windows.Media.Ocr on Windows (pure-Go WinRT
// syscalls through github.com/zn-chen/sysocr) and to Apple Vision on
// macOS (cgo). No installs, no network, no model downloads.
//
// The package must stay free of mygo imports so it can be tested
// headlessly, exactly like internal/pdf. internal/app never imports
// sysocr directly; it goes through this surface:
//
//	RecognizePNG(png []byte) (string, error)   // one call, one image
//	Available() error                          // probe the engine
//	ErrUnsupported                             // OS without a backend
//
// The wrapper exists so the app layer sees one small API, the stub
// platform is testable, and the dependency can be swapped (the WinRT
// direct-call escape hatch) without touching any UI file.
//
// Windows OCR quirks the callers must respect:
//
//   - OcrEngine.MaxImageDimension caps the accepted image (4096 on the
//     engines checked at hand; the app clamps the render to 2000 px on
//     its longest side before calling: ocrDPI/ocrMaxPixels in
//     internal/app/ocr.go).
//   - The engine list follows the user profile's OCR language packs; a
//     machine without any pack yields TryCreateFromUserProfileLanguages
//     failing, which RecognizePNG reports as ErrUnsupported so the UI
//     can say "OCR is not available on this system" and tests can skip.
package ocr

import "errors"

// ErrUnsupported is the unavailable engine: the OS has no backend build
// (ocr_other.go), or Windows has no OCR language pack installed. UI and
// tests check it with errors.Is.
var ErrUnsupported = errors.New("ocr: engine not available on this system")

// RecognizePNG recognizes the text of a PNG-encoded image and returns it
// as plain text, one line per recognized text line. Empty input returns
// an error without calling the engine. An engine failure the caller can
// show comes back as a non-nil error; ErrUnsupported is the one the UI
// and tests key on.
func RecognizePNG(png []byte) (string, error) {
	return recognize(png)
}
