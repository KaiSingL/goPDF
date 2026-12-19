//go:build darwin

package ocr

import (
	"fmt"
	"sync"

	"github.com/zn-chen/sysocr"
)

// Available reports whether the OS OCR engine can run: a one-shot
// probe's memoized answer, an Apple Vision recognize of a 1x1 PNG
// through the real engine. It fails only when the Vision framework is
// unusable, which is not a darwin condition in practice, so the result
// is remembered.
func Available() (err error) {
	probeOnce.Do(func() { _, err = recognize(tinyPNG) })
	return err
}

// probeOnce runs the availability probe exactly once.
var probeOnce sync.Once

// recognize runs Apple Vision OCR (sysocr's darwin backend) over the
// PNG bytes. A zero-length image is rejected up front; an engine failure
// comes back wrapped with where it came from.
func recognize(png []byte) (string, error) {
	if len(png) == 0 {
		return "", fmt.Errorf("ocr: empty image")
	}
	res, err := sysocr.Recognize(sysocr.Options{Input: sysocr.Input{Data: png}})
	if err != nil {
		return "", fmt.Errorf("ocr: %w", err)
	}
	return res.Text, nil
}
