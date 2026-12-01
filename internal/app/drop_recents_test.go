// drop_recents_test.go: a dropped PDF opens through OpenPath, the one
// entry point that records the document with the system, so a dropped
// document shows up in the recents again after a restart.
package app

import "testing"

// TestDroppedPDFRecordsRecent: dropping a PDF on the viewer or the
// launcher area must take the same route as every other open (picker,
// gallery card, second-instance handoff): OpenPath, whose closure calls
// addSystemRecent after OpenTab succeeds. The first .pdf wins; non-PDF
// names are skipped.
func TestDroppedPDFRecordsRecent(t *testing.T) {
	s := NewAppState()
	SetState(s) // OpenPath reaches the state through current
	t.Cleanup(func() { current = nil })

	path := genTestPDF(t, 1)
	captured := []string{}
	old := addSystemRecent
	addSystemRecent = func(p string) { captured = append(captured, p) }
	t.Cleanup(func() { addSystemRecent = old })

	openDropped(s, []string{"notes.txt", path, "other.pdf"})

	if len(captured) != 1 || captured[0] != path {
		t.Fatalf("drop did not record the system recent: captured %q", captured)
	}
	if len(s.Tabs) != 1 {
		t.Fatalf("drop opened %d tabs, want 1", len(s.Tabs))
	}
	if len(s.Recents) != 1 || s.Recents[0] != path {
		t.Fatalf("drop did not update the in-session recents: %q", s.Recents)
	}
	t.Cleanup(func() {
		for _, tab := range s.Tabs {
			if tab.Doc != nil {
				tab.Doc.Close()
			}
		}
	})
}
