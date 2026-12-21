package ocr

import (
	"bytes"
	"image"
	"image/png"
)

// tinyPNG is a small blank PNG: the smallest image every decoder and
// engine accepts (Apple Vision rejects images whose sides are under 3
// pixels, and 1x1 PNGs decode oddly through some paths). Built once at
// init with image/png, so its CRCs are correct by construction.
var tinyPNG = func() []byte {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		panic(err)
	}
	return buf.Bytes()
}()
