//go:build !darwin && !windows

package ocr

// probe never runs on a platform without a backend.
func probe() error { return ErrUnsupported }

// recognize is the stub: this build has no OS OCR backend.
func recognize([]byte) (string, error) { return "", ErrUnsupported }

// Available reports whether the OS OCR engine can run: never on a
// platform without a backend build.
func Available() error { return ErrUnsupported }
