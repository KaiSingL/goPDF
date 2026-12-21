// shortcuts.go owns the app-wide keyboard bindings and the open-file
// plumbing shared by the shell: window shortcuts (Ctrl+O/W/T/F/K…, zoom,
// page turns), the system open dialog, and OpenPath, which everything
// that opens a document goes through (dialog, drag & drop, file
// association double-click, second instance, Open Recent, palette).
//
// The bindings are declared with c.OnShortcut in the window's root scope
// (the root view calls shortcuts(c, s) first — see components.go), which
// makes them fire wherever the focus is, unless a focused element takes
// the key first (verified against ui.Context.Shortcut in the pinned
// MyGo v0.6.4 source). On Windows the menu bar takes the keys of its
// non-role items before the view sees them, so an accelerator that is
// both a menu item and a binding here runs exactly once.
package app

import (
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"gopdf/internal/pdf"
	gopdfprint "gopdf/internal/print"
)

// current is the app state, installed by main at startup so the argument-
// less contract functions (openFilePicker) and menu handlers can reach it.
// Nil before main runs and in the view tests of the other modules.
var current *AppState

// SetState installs the app state; main calls it once, before Run.
func SetState(s *AppState) { current = s }

// searchFocusSeq numbers SearchFocus requests so every one is a fresh,
// unique token (the search panel's field FocusBinds to it; equal values
// would not re-trigger focus).
var searchFocusSeq atomic.Uint64

// modKey is the display form of the primary shortcut modifier for
// tooltips and other user-facing strings: ⌘ on macOS, Ctrl elsewhere —
// the human-readable twin of ui.Cmd, the actual modifier bound below.
// MyGo ships no display-name helper (verified against the pinned v0.6.4
// source), so the label lives here.
var modKey = func() string {
	if runtime.GOOS == "darwin" {
		return "⌘"
	}
	return "Ctrl"
}()

// shortcutLabel formats a modifier+key chord for tooltips, palette
// details and launcher hints: ⌘S / ⌘⇧H / ⌥← on macOS, Ctrl+S /
// Ctrl+Shift+H / Alt+Left on Windows and Linux.
func shortcutLabel(mods ui.Modifiers, key string) string {
	if runtime.GOOS == "darwin" {
		var b strings.Builder
		if mods&ui.Ctrl != 0 && ui.Cmd != ui.Ctrl {
			b.WriteString("⌃")
		}
		if mods&ui.Alt != 0 {
			b.WriteString("⌥")
		}
		if mods&ui.Shift != 0 {
			b.WriteString("⇧")
		}
		if mods&ui.Cmd != 0 {
			b.WriteString("⌘")
		}
		b.WriteString(key)
		return b.String()
	}
	var parts []string
	if mods&ui.Cmd != 0 || mods&ui.Ctrl != 0 {
		parts = append(parts, "Ctrl")
	}
	if mods&ui.Alt != 0 {
		parts = append(parts, "Alt")
	}
	if mods&ui.Shift != 0 {
		parts = append(parts, "Shift")
	}
	parts = append(parts, key)
	return strings.Join(parts, "+")
}

// openSearchPanel opens the right-side search panel and focuses its input
// when a document tab is active.
func (s *AppState) openSearchPanel() {
	if t := s.Active(); t == nil || t.IsEmpty() {
		return
	}
	s.ShowOCRPanel = false  // one right panel, one mode (view.go)
	s.RightMode = RightFind // the slot's content, sticky through the exit glide
	s.ShowSearchPanel = true
	SearchFocus = fmt.Sprintf("search-%d", searchFocusSeq.Add(1))
}

// shortcuts declares the window-scope keyboard bindings (spec §5). The
// primary modifier is ui.Cmd: Command on macOS, Ctrl elsewhere (per its
// definition in the pinned source), so one declaration serves both.
func shortcuts(c *ui.Context, s *AppState) {
	c.OnShortcut(ui.Cmd, ui.KeyO, openFilePicker)
	c.OnShortcut(ui.Cmd, ui.KeyT, func() { s.NewEmptyTab() })
	c.OnShortcut(ui.Cmd|ui.Shift, ui.KeyT, func() { s.ReopenClosedTab() })
	c.OnShortcut(ui.Cmd, ui.KeyW, func() { s.CloseActiveTab() })
	c.OnShortcut(ui.Cmd, ui.KeyP, PrintActive)
	c.OnShortcut(ui.Cmd, ui.KeyR, func() {
		if t := s.Active(); t != nil && !t.IsEmpty() {
			t.Reload()
		}
	})
	c.OnShortcut(ui.Cmd, ui.KeyI, func() {
		if t := s.Active(); t != nil && !t.IsEmpty() {
			s.ShowProperties = !s.ShowProperties
		}
	})
	c.OnShortcut(ui.Cmd, ui.KeyB, func() { s.ToggleSidebar() })
	c.OnShortcut(ui.Cmd, ui.KeyG, func() {
		if t := s.Active(); t != nil && !t.IsEmpty() {
			s.ToggleGoTo()
		}
	})

	// Presentation (present.go): Cmd/Ctrl+L enters on the active document
	// or leaves if already presenting. In the slide view, presentView's
	// own shortcut set replaces this one, so the same chord exits.
	c.OnShortcut(ui.Cmd, ui.KeyL, s.TogglePresenting)

	// Cmd/Ctrl+F opens the search panel AND stores a fresh focus token,
	// which the panel's field (searchpanel.go) FocusBinds to: the panel
	// opens already focused, so typing starts immediately.
	c.OnShortcut(ui.Cmd, ui.KeyF, func() { s.openSearchPanel() })

	// OCR (issue 10): Cmd/Ctrl+Shift+O recognizes the active tab's current
	// page and shows the text in the right panel (clearing Find). No-ops
	// on a launcher tab (StartOCR checks Doc/NumPages).
	c.OnShortcut(ui.Cmd|ui.Shift, ui.KeyO, func() {
		if t := s.Active(); t != nil {
			s.StartOCR(t)
		}
	})

	// Zoom: Cmd/Ctrl+= / + in, Cmd/Ctrl+- out, Cmd/Ctrl+0 reset.
	c.OnShortcut(ui.Cmd, ui.KeyEqual, zoomIn(s))
	c.OnShortcut(ui.Cmd|ui.Shift, ui.KeyEqual, zoomIn(s))
	c.OnShortcut(ui.Cmd, ui.KeyMinus, zoomOut(s))
	c.OnShortcut(ui.Cmd, ui.Key0, zoomReset(s))

	// Rotation: Cmd/Ctrl+] clockwise, Cmd/Ctrl+[ counterclockwise.
	c.OnShortcut(ui.Cmd, ui.KeyBracketRight, func() {
		if t := s.Active(); t != nil && !t.IsEmpty() {
			t.RotateBy()
		}
	})
	c.OnShortcut(ui.Cmd, ui.KeyBracketLeft, func() {
		if t := s.Active(); t != nil && !t.IsEmpty() {
			t.RotateCCW()
		}
	})

	// Text selection (selection.go): Ctrl+C copies the viewer selection.
	// A focused text input takes Ctrl+C first for its own copy — this is
	// the window-scope fallback, as with the arrows.
	c.OnShortcut(ui.Cmd, ui.KeyC, func() {
		if t := s.Active(); t != nil {
			if text := t.SelectionText(); text != "" {
				c.WriteClipboard(text)
			}
		}
	})

	// Debug mode (debugviewer.go): Ctrl+Shift+D dumps the event ring and
	// a window capture — press it at the moment a rendering bug shows.
	if debugOn {
		c.OnShortcut(ui.Cmd|ui.Shift, ui.KeyD, func() { DebugDumpViewer() })
	}

	// Page turns, jumps, and history back/forward. Left/Right turn pages
	// too: focused text inputs take the arrows first for the caret and
	// focused tree items to open/close, so these fire when the reader
	// itself has the keyboard. Alt+Left / Alt+Right walk per-tab history
	// (matching Go > Back / Forward).
	c.OnShortcut(0, ui.KeyPageDown, nextPage(s))
	c.OnShortcut(0, ui.KeyPageUp, prevPage(s))
	c.OnShortcut(0, ui.KeyRight, nextPage(s))
	c.OnShortcut(0, ui.KeyLeft, prevPage(s))
	c.OnShortcut(0, ui.KeyHome, firstPage(s))
	c.OnShortcut(0, ui.KeyEnd, lastPage(s))
	c.OnShortcut(ui.Alt, ui.KeyLeft, func() {
		if t := s.Active(); t != nil && !t.IsEmpty() {
			t.Back()
		}
	})
	c.OnShortcut(ui.Alt, ui.KeyRight, func() {
		if t := s.Active(); t != nil && !t.IsEmpty() {
			t.Forward()
		}
	})

	// Command palette and in-document search stepping.
	c.OnShortcut(ui.Cmd, ui.KeyK, func() { s.ShowPalette = !s.ShowPalette })
	c.OnShortcut(0, ui.KeyF3, func() { s.StepSearch(s.Active(), +1) })
	c.OnShortcut(ui.Shift, ui.KeyF3, func() { s.StepSearch(s.Active(), -1) })

	// Annotation tools (annotate.go, issue 3): Cmd/Ctrl+Shift+H/U/K arm a
	// markup mode the next finished text selection consumes. All three
	// are clear of every other binding (checked against this file and
	// the menus: Cmd/Ctrl+K alone is the palette); they no-op for tabs
	// that deny PermAnnotate.
	c.OnShortcut(ui.Cmd|ui.Shift, ui.KeyH, armAnnotTool(s, AnnotToolHighlight))
	c.OnShortcut(ui.Cmd|ui.Shift, ui.KeyU, armAnnotTool(s, AnnotToolUnderline))
	c.OnShortcut(ui.Cmd|ui.Shift, ui.KeyK, armAnnotTool(s, AnnotToolStrikeout))

	// The free-text tool (annotate.go, issue 12) takes Cmd/Ctrl+Shift+X. T
	// would be the natural letter for a Text tool, but ui.Cmd IS ui.Ctrl
	// on Windows (the pinned mygo source defines Cmd as Ctrl everywhere
	// but macOS), and Cmd/Ctrl+Shift+T is ReopenClosedTab above: the chord
	// would collide on the platform the app ships on. X is clear of every
	// other binding in this file and of the menus, and like the markup
	// chords it no-ops for tabs that deny PermAnnotate.
	c.OnShortcut(ui.Cmd|ui.Shift, ui.KeyX, armAnnotTool(s, AnnotToolFreeText))

	// Saving (save.go): Cmd/Ctrl+S same-path, Cmd/Ctrl+Shift+S Save-As
	// through the native picker.
	c.OnShortcut(ui.Cmd, ui.KeyS, func() {
		if t := s.Active(); t != nil {
			s.saveTab(t)
		}
	})
	c.OnShortcut(ui.Cmd|ui.Shift, ui.KeyS, func() { s.saveActiveAs() })

	// Undo/redo (undo.go, issue 6): annotation edits only — the entry
	// points no-op without the annotate permission, a drainable stack or
	// while a mutation is mid-flight. Cmd/Ctrl+Shift+Z is the second redo
	// chord beside Cmd/Ctrl+Y; a modal's own key scope (note editor,
	// palette, annot panel) takes the keys first, so typing there never
	// edits the document.
	c.OnShortcut(ui.Cmd, ui.KeyZ, func() { s.Undo(s.Active()) })
	c.OnShortcut(ui.Cmd, ui.KeyY, func() { s.Redo(s.Active()) })
	c.OnShortcut(ui.Cmd|ui.Shift, ui.KeyZ, func() { s.Redo(s.Active()) })

	// Escape closes the palette, else the right panel (search, then OCR),
	// else the go-to row, else disarms a pending annotation tool (and any of its
	// in-flight gestures), else clears a text selection (one binding: a
	// duplicate would shadow whichever registered first). While the
	// palette's modal shows, window shortcuts wait and the modal closes
	// on Escape by itself; this takes the frame where the flag flipped
	// but the modal is not built yet. (When the panel's focused field
	// takes Escape itself - to clear the query, or to close on an empty
	// field - this binding does not fire: a focused element takes the
	// key first.)
	c.OnShortcut(0, ui.KeyEscape, func() {
		switch {
		case s.ShowPalette:
			s.ShowPalette = false
		case s.ShowSearchPanel:
			s.ShowSearchPanel = false
		case s.ShowOCRPanel:
			s.ShowOCRPanel = false
		case s.ShowGoTo:
			s.ShowGoTo = false
		default:
			t := s.Active()
			switch {
			case t != nil && t.Annot.Tool != AnnotToolNone:
				t.Annot.Tool = AnnotToolNone
				t.Annot.SquareDrag = false   // cancels a drag mid-gesture too
				t.Annot.FreeTextDrag = false // the text tool's, same rule
			case t != nil && t.Sel.Active:
				t.ClearSelection()
			case t != nil && t.HasMultiPageSelection():
				t.ClearPageSelection()
			}
		}
	})
}

// armAnnotTool toggles the pending annotation tool on the active tab
// when the tab's document permits annotating.
func armAnnotTool(s *AppState, k AnnotToolKind) func() {
	return func() {
		t := s.Active()
		if t == nil || t.Doc == nil || !t.CanAnnotate() {
			return
		}
		s.ToggleAnnotTool(t, k)
	}
}

func zoomIn(s *AppState) func() {
	return func() {
		if t := s.Active(); t != nil {
			t.ZoomIn()
		}
	}
}

func zoomOut(s *AppState) func() {
	return func() {
		if t := s.Active(); t != nil {
			t.ZoomOut()
		}
	}
}

// zoomReset restores actual size: custom zoom at 100%, the one-click
// way back from any fit mode or zoom level (stepping with ZoomIn/Out
// never lands exactly on 1.0).
func zoomReset(s *AppState) func() {
	return func() {
		if t := s.Active(); t != nil {
			t.SetZoom(1)
		}
	}
}

func nextPage(s *AppState) func() {
	return func() {
		if t := s.Active(); t != nil {
			t.Navigate(t.CurPage+1, 0)
		}
	}
}

func prevPage(s *AppState) func() {
	return func() {
		if t := s.Active(); t != nil {
			t.Navigate(t.CurPage-1, 0)
		}
	}
}

func firstPage(s *AppState) func() {
	return func() {
		if t := s.Active(); t != nil {
			t.Navigate(0, 0)
		}
	}
}

func lastPage(s *AppState) func() {
	return func() {
		if t := s.Active(); t != nil && t.NumPages > 0 {
			t.Navigate(t.NumPages-1, 0)
		}
	}
}

// OpenPath opens a document in a tab and records it with the system
// (Windows jump list) — the one entry point for "user opened this file".
// Safe from any goroutine and from main-thread callbacks that arrive
// before the window exists: the state change hops through Window.Update
// once the window is set, and runs inline before that (main thread).
// An encrypted document arms the password prompt instead of failing:
// the error still comes back (it wraps pdf.ErrNeedsPassword), but it is
// the prompt's to finish, not a log line.
func OpenPath(path string) {
	update(func() {
		if current == nil {
			return
		}
		if _, err := current.OpenTab(path); err != nil {
			if errors.Is(err, pdf.ErrNeedsPassword) {
				return // the password prompt is up (password.go)
			}
			log.Printf("gopdf: open %s: %v", path, err)
			return
		}
		addSystemRecent(path)
	})
}

// addSystemRecent mirrors an opened path into the system's recent
// documents (jump list). Every successful open route funnels here:
// OpenPath and the password prompt's unlock. AddRecentDocument panics
// on the main thread before App.Run, which the window != nil check
// rules out. A var so tests can capture the call without a window or
// a running app.
var addSystemRecent = func(path string) {
	if window == nil {
		return
	}
	if err := mygo.App.AddRecentDocument(path); err != nil {
		log.Printf("gopdf: recent %s: %v", path, err)
	}
}

// OpenFilePicker shows the system open dialog; exported for the File menu.
func OpenFilePicker() { openFilePicker() }

// PrintActive prints the active tab's document: the dialog blocks, so it
// runs off the UI thread (internal/print guards reentry itself). No tab
// or a launcher tab is a no-op. A failure the old path only logged —
// invisible in a GUI app — now opens an alert naming the cause.
func PrintActive() {
	update(func() {
		if current == nil {
			return
		}
		t := current.Active()
		if t == nil || t.Doc == nil || !t.CanPrint() {
			return
		}
		doc, name := t.Doc, t.Title
		go func() {
			if _, err := gopdfprint.Print(doc, name); err != nil {
				log.Printf("gopdf: print: %v", err)
				update(func() {
					if current != nil {
						current.PrintError = err.Error()
						current.ShowPrintError = true
					}
				})
			}
		}()
	})
}

// openFilePicker shows the native open dialog (PDF filter, per spec v1)
// and opens what the user chose. Dialog.Open blocks until dismissed, so
// it runs off the UI thread; the results come back through OpenPath's
// Window.Update hop.
func openFilePicker() {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Title:   "Open PDF",
			Filters: []mygo.FileFilter{{Name: "PDF Documents", Extensions: []string{"pdf"}}},
		})
		if err != nil {
			log.Printf("gopdf: open dialog: %v", err)
			return
		}
		for _, p := range paths {
			OpenPath(p)
		}
	}()
}

// LooksLikePDF reports whether path has the PDF extension (case-insensitive).
func LooksLikePDF(path string) bool {
	return strings.EqualFold(filepath.Ext(path), ".pdf")
}
