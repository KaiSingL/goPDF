//go:build windows

package ocr

import (
	"fmt"
	"sync"

	"github.com/zn-chen/sysocr"
)

// Windows: Windows.Media.Ocr through sysocr's pure-Go WinRT backend.
// The engine follows the user profile's OCR language packs
// (TryCreateFromUserProfileLanguages); a machine with no pack installed
// cannot create an engine, which the backend reports as an ordinary
// error. The probe below recognizes that word and maps it to
// ErrUnsupported so the UI and tests can key on it.

// engineErrs are the backend's phrasings of "no usable engine":
// TryCreateFromUserProfileLanguages returning nil, and the runtime not
// being initializable at all (OCR blocked on the machine). Matched by
// substring, in English, since the backend's messages are its own
// literals (verified against sysocr v0.0.0-20250703073544-c0653c6812f7
// source).
const engineMissing = "no supported language available"

// availMu guards availErr, the memoized probe result.
var (
	availMu   sync.Mutex
	availErr  error
	availDone bool
)

// probe recognizes a 4x4 PNG once through the real engine and records
// whether the machine can OCR at all.
func probe() error {
	availMu.Lock()
	defer availMu.Unlock()
	if availDone {
		return availErr
	}
	availDone = true
	_, availErr = recognize(tinyPNG)
	return availErr
}

// recognize runs Windows.Media.Ocr over the PNG bytes. A zero-length
// image is rejected up front; a missing OCR language pack is mapped to
// ErrUnsupported; every other failure comes back wrapped.
func recognize(png []byte) (string, error) {
	if len(png) == 0 {
		return "", fmt.Errorf("ocr: empty image")
	}
	res, err := sysocr.Recognize(sysocr.Options{Input: sysocr.Input{Data: png}})
	if err != nil {
		if containsFold(err.Error(), engineMissing) {
			return "", ErrUnsupported
		}
		return "", fmt.Errorf("ocr: %w", err)
	}
	return res.Text, nil
}

// containsFold reports whether s contains sub, ASCII-case-insensitively.
func containsFold(s, sub string) bool {
	if len(sub) == 0 {
		return true
	}
	if len(sub) > len(s) {
		return false
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if equalFold(s[i:i+len(sub)], sub) {
			return true
		}
	}
	return false
}

// equalFold reports whether a and b are equal, ASCII-case-insensitively.
func equalFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if 'A' <= ca && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if 'A' <= cb && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

// Available reports whether the OS OCR engine can run: the probe's
// memoized answer (the one-time 1x1 PNG recognize).
func Available() error { return probe() }
