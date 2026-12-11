// actual_size_test.go: the Actual Size command is the one-click way back
// to a known view: custom zoom at 100%, whatever fit mode or zoom level
// the tab was in (stepping with ZoomIn and ZoomOut never lands on 1.0).
package app

import "testing"

// TestActualSizeRestoresCustom100: zoom to 200% in a fit mode, run the
// command, and the tab shows Custom zoom at exactly 1.0.
func TestActualSizeRestoresCustom100(t *testing.T) {
	s := reproState(t, 2)
	tab := s.Active()

	// A fit-mode zoom the command must leave behind: FitZoom with a wide
	// viewport (well past the cap that used to confuse this) and a step
	// further, so the start is not accidentally 1.0.
	tab.SetZoomMode(ZoomFitWidth)
	tab.ZoomIn()
	if tab.ZoomMode == ZoomCustom && tab.Zoom == 1.0 {
		t.Fatalf("precondition: start view is already actual size (%v, %v)", tab.ZoomMode, tab.Zoom)
	}

	zoomReset(s)() // the helpers return the closure the menus invoke

	if tab.ZoomMode != ZoomCustom {
		t.Fatalf("after Actual Size: mode %v, want ZoomCustom", tab.ZoomMode)
	}
	if tab.Zoom != 1.0 {
		t.Fatalf("after Actual Size: zoom %v, want 1.0", tab.Zoom)
	}
}
