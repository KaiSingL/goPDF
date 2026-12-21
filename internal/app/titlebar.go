// titlebar.go renders the title-bar band per platform. On Windows the
// integrated bar draws the app icon, the inline File / View / Go menus
// and the drag region in the band the window controls otherwise share
// (main.go hides the native title bar but keeps the min/max/close
// buttons top-right); the menus replace the native menu bar and the
// keyboard shortcuts stay window-scope in shortcuts.go, so every
// accelerator keeps working without a menu. On macOS there is no title
// band at all: TitleBarHiddenInset (main.go) insets the traffic lights
// over the app's chrome, the menus live in the system menu bar
// (menu.go), and the tab strip itself is the top row — the band and the
// strip are one row (tabs.go's macTabBar).
//
// API notes (verified against mygo v0.6.4 source):
//   - c.TitleBar() is the room the window controls take (zero in windows
//     without a hidden title bar — and headless, so tests build a 32-high
//     bar): pad the row clear of the buttons on the right and let it drag
//     the window (DragWindow; double-click maximizes). Only the innermost
//     pointer target decides: the menu buttons are interactive children,
//     so a press on them opens the menu instead of dragging, while the
//     icon and the empty stretches drag.
//   - Element.Menu makes the element a pop-up menu button; its build runs
//     when the menu opens and again in the frame after a choice, where the
//     item's Chosen reports it (the same idiom as toolbar.go's more menu).
//     Accelerator labels are cosmetic here on purpose: the real bindings
//     are the window shortcuts, and a shown key must not also be claimed
//     by the menu (the native menu bar had to care; a view menu does not).
package app

import (
	"path/filepath"
	"runtime"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// appIcon is the title bar's app icon, decoded by main from
// resources/icon.png before Run (SetAppIcon). Nil — the file is missing
// next to the exe, or not an image — and the bar renders without it.
var appIcon *ui.Bitmap

// SetAppIcon installs the title bar's app icon; main calls it at startup,
// before Run. Optional: without it the bar simply starts with the menus.
func SetAppIcon(bm *ui.Bitmap) { appIcon = bm }

// mergedTabBand gates the macOS chrome: the traffic lights sit in the
// tab strip itself — band and strip are one row (view.go branches on
// this; macTabBar of tabs.go renders it) — instead of a separate title
// band plus strip. A var so tests can pin either layout on any OS.
var mergedTabBand = runtime.GOOS == "darwin"

// inlineTitleBar renders the Windows title bar row: the app icon (when
// set), then the inline menus (File, Edit, View, Go, Tools, Help). The
// row is the drag handle everywhere except over its menu buttons.
func inlineTitleBar(c *ui.Context, s *AppState) {
	th := c.Theme()
	// The row fills the title-bar band and clears the window buttons on
	// the right (bar.Left is the macOS traffic lights' inset). 32 is the
	// height mygo documents for windows that report no band (headless
	// tests, full screen): keep a usable bar there too.
	bar := c.TitleBar()
	// Left inset: bar.Left (macOS traffic lights) or a comfortable edge
	// margin — Windows reports 0 there and the icon would hug the edge.
	ui.Row(c).Height(max(bar.Height, 32)).
		Padding(0, bar.Right, 0, max(bar.Left, 10)).
		Gap(th.Space(2)).AlignItems(ui.Center).DragWindow().
		Children(func() {
			if appIcon != nil {
				ui.Image(c, appIcon).Size(18, 18)
			}
			titleFileMenu(c, s)
			titleEditMenu(c, s)
			titleViewMenu(c, s)
			titleGoMenu(c, s)
			titleToolsMenu(c, s)
			titleHelpMenu(c, s)
		})
}

// titleMenuButton is one flat menu button of the bar: muted label, no look
// until hovered (the chrome icon-button idiom of tabs.go), opening its
// menu on pointer-down — or Enter/Space/Down while focused — and taking
// the focus, so it is reachable by keyboard. Menu pops over the drag row:
// the press lands on the button, not the drag.
func titleMenuButton(c *ui.Context, label string, build func(m *ui.Menu)) {
	th := c.Theme()
	b := ui.ButtonBase(c).Label(label).
		PaddingX(th.Space(2)).Radius(th.Space(1))
	if b.Hovered() {
		b.Background(th.SurfaceHover)
	}
	b.Children(func() {
		ui.Text(c, label).FontSize(12).TextColor(th.TextMuted)
	})
	b.Menu(build)
}

// activeDoc returns the active tab when it holds an open document (not a
// launcher tab), else nil.
func activeDoc(s *AppState) *Tab {
	if t := s.Active(); t != nil && !t.IsEmpty() {
		return t
	}
	return nil
}

// titleFileMenu is the File menu: opening, tabs, saving, reloading,
// printing, properties and quit. Document actions disable honestly when
// no document is open (or when printing is denied).
func titleFileMenu(c *ui.Context, s *AppState) {
	titleMenuButton(c, "File", func(m *ui.Menu) {
		doc := activeDoc(s)
		if m.Item("Open…").Shortcut(ui.Cmd, ui.KeyO).Chosen() {
			OpenFilePicker()
		}
		m.Submenu("Open Recent", func(m *ui.Menu) {
			if len(s.Recents) == 0 {
				m.Item("No Recent Documents").Disabled(true)
				return
			}
			for _, p := range s.Recents {
				path := p
				if m.Item(filepath.Base(path)).Tooltip(path).Chosen() {
					OpenPath(path)
				}
			}
		})
		m.Separator()
		if m.Item("New Tab").Shortcut(ui.Cmd, ui.KeyT).Chosen() {
			s.NewEmptyTab()
		}
		if m.Item("Reopen Closed Tab").Shortcut(ui.Cmd|ui.Shift, ui.KeyT).
			Disabled(len(s.ClosedPaths) == 0).Chosen() {
			s.ReopenClosedTab()
		}
		if m.Item("Close Tab").Shortcut(ui.Cmd, ui.KeyW).
			Disabled(s.Active() == nil).Chosen() {
			s.CloseActiveTab()
		}
		m.Separator()
		if m.Item("Save").Shortcut(ui.Cmd, ui.KeyS).
			Disabled(doc == nil || !doc.Dirty).Chosen() {
			s.saveTab(doc)
		}
		if m.Item("Save As…").Shortcut(ui.Cmd|ui.Shift, ui.KeyS).
			Disabled(doc == nil).Chosen() {
			s.saveActiveAs()
		}
		m.Separator()
		if m.Item("Reload Document").Shortcut(ui.Cmd, ui.KeyR).
			Disabled(doc == nil).Chosen() {
			doc.Reload()
		}
		if m.Item("Print…").Shortcut(ui.Cmd, ui.KeyP).
			Disabled(doc == nil || !doc.CanPrint()).Chosen() {
			PrintActive()
		}
		if m.Item("Document Properties").Shortcut(ui.Cmd, ui.KeyI).
			Disabled(doc == nil).Chosen() {
			s.ShowProperties = true
		}
		m.Separator()
		if m.Item("Quit").Chosen() {
			mygo.App.Quit()
		}
	})
}

// titleEditMenu is the Edit menu: annotation undo/redo, clipboard copy of
// the viewer selection, and in-document search controls.
func titleEditMenu(c *ui.Context, s *AppState) {
	titleMenuButton(c, "Edit", func(m *ui.Menu) {
		doc := activeDoc(s)
		if m.Item("Undo").Shortcut(ui.Cmd, ui.KeyZ).
			Disabled(doc == nil || !doc.CanUndo()).Chosen() {
			s.Undo(doc)
		}
		if m.Item("Redo").Shortcut(ui.Cmd, ui.KeyY).
			Disabled(doc == nil || !doc.CanRedo()).Chosen() {
			s.Redo(doc)
		}
		m.Separator()
		canCopy := doc != nil && doc.SelectionText() != ""
		if m.Item("Copy").Shortcut(ui.Cmd, ui.KeyC).Disabled(!canCopy).Chosen() {
			c.WriteClipboard(doc.SelectionText())
		}
		m.Separator()
		if m.Item("Find…").Shortcut(ui.Cmd, ui.KeyF).Disabled(doc == nil).Chosen() {
			s.openSearchPanel()
		}
		hasHits := doc != nil && len(doc.Search.Hits) > 0
		if m.Item("Find Next").Shortcut(0, ui.KeyF3).Disabled(!hasHits).Chosen() {
			s.StepSearch(doc, +1)
		}
		if m.Item("Find Previous").Shortcut(ui.Shift, ui.KeyF3).Disabled(!hasHits).Chosen() {
			s.StepSearch(doc, -1)
		}
	})
}

// titleViewMenu is the View menu: zoom, fit modes, rotation, presentation,
// sidebar visibility and the Theme submenu (Follow System, Light, Dark).
func titleViewMenu(c *ui.Context, s *AppState) {
	titleMenuButton(c, "View", func(m *ui.Menu) {
		doc := activeDoc(s)
		effZoom := 1.0
		if doc != nil {
			effZoom = pageDipScale(doc, doc.CurPage, doc.Zoom) / dipPerPt
		}
		if m.Item("Zoom In").Shortcut(ui.Cmd, ui.KeyEqual).
			Disabled(doc == nil || effZoom >= MaxZoom-0.005).Chosen() {
			doc.ZoomIn()
		}
		if m.Item("Zoom Out").Shortcut(ui.Cmd, ui.KeyMinus).
			Disabled(doc == nil || effZoom <= MinZoom+0.005).Chosen() {
			doc.ZoomOut()
		}
		if m.Item("Actual Size (100%)").Shortcut(ui.Cmd, ui.Key0).
			Disabled(doc == nil).Chosen() {
			doc.SetZoom(1)
		}
		m.Separator()
		if m.Item("Fit Width").Radio(doc != nil && doc.ZoomMode == ZoomFitWidth).
			Disabled(doc == nil).Chosen() {
			doc.SetZoomMode(ZoomFitWidth)
		}
		if m.Item("Fit Page").Radio(doc != nil && doc.ZoomMode == ZoomFitPage).
			Disabled(doc == nil).Chosen() {
			doc.SetZoomMode(ZoomFitPage)
		}
		m.Separator()
		if m.Item("Rotate Clockwise").Shortcut(ui.Cmd, ui.KeyBracketRight).
			Disabled(doc == nil).Chosen() {
			doc.RotateBy()
		}
		if m.Item("Rotate Counterclockwise").Shortcut(ui.Cmd, ui.KeyBracketLeft).
			Disabled(doc == nil).Chosen() {
			doc.RotateCCW()
		}
		m.Separator()
		if m.Item("Presentation").Shortcut(ui.Cmd, ui.KeyL).
			Disabled(doc == nil).Chosen() {
			s.TogglePresenting()
		}
		if m.Item("Toggle Sidebar").Shortcut(ui.Cmd, ui.KeyB).
			Checked(s.ShowSidebar).Chosen() {
			s.ToggleSidebar()
		}
		m.Separator()
		m.Submenu("Theme", func(m *ui.Menu) {
			themeItem := func(label, mode string) {
				if m.Item(label).Radio(NormalizeThemeMode(ThemeMode) == mode).Chosen() {
					SetThemeMode(mode)
				}
			}
			themeItem("Follow System", "auto")
			themeItem("Light", "light")
			themeItem("Dark", "dark")
		})
	})
}

// titleGoMenu is the Go menu: page navigation, go-to popover, and per-tab
// history back/forward.
func titleGoMenu(c *ui.Context, s *AppState) {
	titleMenuButton(c, "Go", func(m *ui.Menu) {
		doc := activeDoc(s)
		atFirst := doc == nil || doc.CurPage <= 0
		atLast := doc == nil || doc.CurPage >= doc.NumPages-1
		if m.Item("Previous Page").Shortcut(0, ui.KeyPageUp).Disabled(atFirst).Chosen() {
			doc.Navigate(doc.CurPage-1, 0)
		}
		if m.Item("Next Page").Shortcut(0, ui.KeyPageDown).Disabled(atLast).Chosen() {
			doc.Navigate(doc.CurPage+1, 0)
		}
		if m.Item("First Page").Shortcut(0, ui.KeyHome).Disabled(atFirst).Chosen() {
			doc.Navigate(0, 0)
		}
		if m.Item("Last Page").Shortcut(0, ui.KeyEnd).Disabled(atLast).Chosen() {
			doc.Navigate(doc.NumPages-1, 0)
		}
		if m.Item("Go to Page…").Shortcut(ui.Cmd, ui.KeyG).Disabled(doc == nil).Chosen() {
			s.ToggleGoTo()
		}
		m.Separator()
		if m.Item("Back").Shortcut(ui.Alt, ui.KeyLeft).
			Disabled(doc == nil || len(doc.History) == 0).Chosen() {
			doc.Back()
		}
		if m.Item("Forward").Shortcut(ui.Alt, ui.KeyRight).
			Disabled(doc == nil || len(doc.Future) == 0).Chosen() {
			doc.Forward()
		}
	})
}

// titleToolsMenu is the Tools menu: annotation tools, the annotation bar
// toggle, the page/document tools (OCR Current Page), and the Command
// Palette. Document tools stay disabled while no document is open (the
// positive form of activeDoc, which is nil for launcher tabs too).
func titleToolsMenu(c *ui.Context, s *AppState) {
	titleMenuButton(c, "Tools", func(m *ui.Menu) {
		doc := activeDoc(s)
		canAnnot := doc != nil && doc.CanAnnotate()
		toolItem := func(k AnnotToolKind, mods ui.Modifiers, key ui.Key) {
			it := m.Item(annotToolLabel(k)).
				Checked(canAnnot && doc.Annot.Tool == k).
				Disabled(!canAnnot)
			if key != 0 {
				it.Shortcut(mods, key)
			}
			if it.Chosen() {
				s.ToggleAnnotTool(doc, k)
			}
		}
		toolItem(AnnotToolHighlight, ui.Cmd|ui.Shift, ui.KeyH)
		toolItem(AnnotToolUnderline, ui.Cmd|ui.Shift, ui.KeyU)
		toolItem(AnnotToolStrikeout, ui.Cmd|ui.Shift, ui.KeyK)
		m.Separator()
		toolItem(AnnotToolNote, 0, 0)
		toolItem(AnnotToolSquare, 0, 0)
		toolItem(AnnotToolFreeText, ui.Cmd|ui.Shift, ui.KeyX)
		m.Separator()
		if m.Item("Annotation Bar").
			Checked(canAnnot && (s.ShowAnnotBar || doc.Annot.Tool != AnnotToolNone)).
			Disabled(!canAnnot).Chosen() {
			s.ToggleAnnotBar(doc)
		}
		m.Separator()
		if m.Item("OCR Current Page").Shortcut(ui.Cmd|ui.Shift, ui.KeyO).
			Disabled(doc == nil).Chosen() {
			s.StartOCR(doc)
		}
		m.Submenu("Pages", func(m *ui.Menu) {
			buildPagesMenu(m, s, doc)
		})
		m.Separator()
		if m.Item("Command Palette…").Shortcut(ui.Cmd, ui.KeyK).Chosen() {
			s.ShowPalette = true
		}
	})
}

// buildPagesMenu populates the Pages submenu shared by Tools > Pages
// (Windows inline menu) and the toolbar's More > Pages submenu.
func buildPagesMenu(m *ui.Menu, s *AppState, doc *Tab) {
	canEdit := doc != nil && doc.pageEditReady()
	canExtract := doc != nil && doc.CanExtractPages() && !doc.PageEdit.Busy
	if m.Item("Organize Pages").Disabled(doc == nil).Chosen() {
		s.OrganizePages()
	}
	m.Separator()
	if m.Item("Rotate Page Clockwise").Disabled(!canEdit).Chosen() {
		s.RotateSelectedPages(doc, +90)
	}
	if m.Item("Rotate Page Counterclockwise").Disabled(!canEdit).Chosen() {
		s.RotateSelectedPages(doc, -90)
	}
	m.Separator()
	if m.Item("Insert Blank Page Before").Disabled(!canEdit).Chosen() {
		s.InsertBlankPageBefore(doc)
	}
	if m.Item("Insert Blank Page After").Disabled(!canEdit).Chosen() {
		s.InsertBlankPageAfter(doc)
	}
	if m.Item("Import Pages from PDF…").Disabled(!canEdit).Chosen() {
		s.StartImportPages(doc)
	}
	if m.Item("Extract Pages…").Disabled(!canExtract).Chosen() {
		s.StartExtractPages(doc)
	}
	m.Separator()
	if m.Item("Move Page Up").Disabled(doc == nil || !doc.CanMoveSelectedPagesUp()).Chosen() {
		s.MoveSelectedPagesUp(doc)
	}
	if m.Item("Move Page Down").Disabled(doc == nil || !doc.CanMoveSelectedPagesDown()).Chosen() {
		s.MoveSelectedPagesDown(doc)
	}
	m.Separator()
	if m.Item("Delete Page…").Disabled(doc == nil || !doc.CanDeleteSelectedPages()).Chosen() {
		s.RequestDeleteSelectedPages(doc)
	}
}

// titleHelpMenu is the Help menu: the in-app updater's check and the
// About dialog with the running version. Both work with no document.
func titleHelpMenu(c *ui.Context, s *AppState) {
	titleMenuButton(c, "Help", func(m *ui.Menu) {
		if m.Item("Check for Updates…").Chosen() {
			CheckForUpdates()
		}
		if m.Item("About GoPDF").Chosen() {
			ShowAbout()
		}
	})
}
