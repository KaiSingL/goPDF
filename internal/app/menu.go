// menu.go builds the native application menu bar shown on macOS, where
// menus live in the system menu bar rather than in the window — the
// integrated title bar of titlebar.go is the Windows convention and
// stays there. The template mirrors the inline menus of titlebar.go
// (same actions, same guards) plus the Mac-standard structure: the app
// menu (About / Services / Hide / Quit — mygo fills the roles), an Edit
// menu of editing roles so ⌘C/⌘V are menu-backed the Mac way, and the
// Window menu role.
//
// main.go installs it with mygo.App.SetMenu, darwin only. Menu
// accelerators share keys with the window shortcuts of shortcuts.go on
// purpose: the native menu performs the key equivalent itself, so the
// key runs once through the menu's Click (the same precedence the old
// Windows menu bar had).
package app

import (
	"github.com/egoist/mygo"
)

// themeMenuItems holds the three Theme checkboxes of the native View
// menu so their checkmarks can follow theme changes made elsewhere
// (palette, inline menus on Windows, the theme cycle). Nil until
// BuildMenu runs.
var themeMenuItems = map[string]*mygo.MenuItem{}

// syncThemeMenu re-checks the native Theme submenu's checkbox for the
// current ThemeMode. ApplyTheme calls it after every theme change;
// before the menu exists (startup on Windows) the map is empty and it
// is a no-op.
func syncThemeMenu() {
	for mode, it := range themeMenuItems {
		it.SetChecked(mode == ThemeMode)
	}
}

// BuildMenu builds the native application menu bar; main calls
// mygo.App.SetMenu with it before Run. The click wrappers hop through
// Update like every other entry point that arrives from outside the
// frame, and the guarded shortcut closures of shortcuts.go are reused
// so menu, inline menus and keyboard shortcuts share one behavior.
func BuildMenu(s *AppState) *mygo.Menu {
	// run mutates the state on the UI thread from a menu click.
	run := func(fn func()) func(*mygo.MenuItem, *mygo.Window) {
		return func(*mygo.MenuItem, *mygo.Window) { Update(fn) }
	}
	// withDoc applies fn to the active open document tab, if any.
	withDoc := func(fn func(t *Tab)) func(*mygo.MenuItem, *mygo.Window) {
		return run(func() {
			if t := activeDoc(s); t != nil {
				fn(t)
			}
		})
	}
	// themeItem is one checkbox of the Theme submenu, the check
	// marking the current ThemeMode (syncThemeMenu keeps it current).
	themeItem := func(label, mode string) *mygo.MenuItem {
		it := &mygo.MenuItem{
			Label:   label,
			Type:    mygo.MenuItemCheckbox,
			Checked: NormalizeThemeMode(ThemeMode) == mode,
			Click:   run(func() { SetThemeMode(mode) }),
		}
		themeMenuItems[mode] = it
		return it
	}

	return mygo.NewMenu([]*mygo.MenuItem{
		// The app menu: About, Services, Hide, Quit. Quit owns ⌘Q here,
		// so the File menu repeats none of it.
		{Role: mygo.RoleAppMenu},
		{Label: "File", Submenu: []*mygo.MenuItem{
			{Label: "Open…", Accelerator: "CmdOrCtrl+O",
				Click: run(OpenFilePicker)},
			{Role: mygo.RoleOpenRecent},
			mygo.Separator(),
			{Label: "New Tab", Accelerator: "CmdOrCtrl+T",
				Click: run(func() { s.NewEmptyTab() })},
			{Label: "Reopen Closed Tab", Accelerator: "CmdOrCtrl+Shift+T",
				Click: run(func() { s.ReopenClosedTab() })},
			{Label: "Close Tab", Accelerator: "CmdOrCtrl+W",
				Click: run(func() { s.CloseActiveTab() })},
			mygo.Separator(),
			{Label: "Save", Accelerator: "CmdOrCtrl+S",
				Click: withDoc(func(t *Tab) { s.saveTab(t) })},
			{Label: "Save As…", Accelerator: "CmdOrCtrl+Shift+S",
				Click: run(func() { s.saveActiveAs() })},
			mygo.Separator(),
			{Label: "Reload Document", Accelerator: "CmdOrCtrl+R",
				Click: withDoc(func(t *Tab) { t.Reload() })},
			{Label: "Print…", Accelerator: "CmdOrCtrl+P", Click: run(PrintActive)},
			{Label: "Document Properties", Accelerator: "CmdOrCtrl+I",
				Click: withDoc(func(*Tab) { s.ShowProperties = true })},
		}},
		// Edit roles for text inputs plus in-document Find commands,
		// mirroring titleEditMenu on Windows.
		{Label: "Edit", Submenu: []*mygo.MenuItem{
			{Role: mygo.RoleUndo},
			{Role: mygo.RoleRedo},
			mygo.Separator(),
			{Role: mygo.RoleCut},
			{Role: mygo.RoleCopy},
			{Role: mygo.RolePaste},
			{Role: mygo.RoleSelectAll},
			mygo.Separator(),
			{Label: "Find…", Accelerator: "CmdOrCtrl+F",
				Click: run(func() { s.openSearchPanel() })},
			{Label: "Find Next", Accelerator: "F3",
				Click: withDoc(func(t *Tab) { s.StepSearch(t, +1) })},
			{Label: "Find Previous", Accelerator: "Shift+F3",
				Click: withDoc(func(t *Tab) { s.StepSearch(t, -1) })},
		}},
		{Label: "View", Submenu: []*mygo.MenuItem{
			{Label: "Zoom In", Accelerator: "CmdOrCtrl+=",
				Click: run(zoomIn(s))},
			{Label: "Zoom Out", Accelerator: "CmdOrCtrl+-",
				Click: run(zoomOut(s))},
			{Label: "Actual Size (100%)", Accelerator: "CmdOrCtrl+0",
				Click: run(zoomReset(s))},
			mygo.Separator(),
			{Label: "Fit Width",
				Click: withDoc(func(t *Tab) { t.SetZoomMode(ZoomFitWidth) })},
			{Label: "Fit Page",
				Click: withDoc(func(t *Tab) { t.SetZoomMode(ZoomFitPage) })},
			mygo.Separator(),
			{Label: "Rotate Clockwise", Accelerator: "CmdOrCtrl+]",
				Click: withDoc(func(t *Tab) { t.RotateBy() })},
			{Label: "Rotate Counterclockwise", Accelerator: "CmdOrCtrl+[",
				Click: withDoc(func(t *Tab) { t.RotateCCW() })},
			mygo.Separator(),
			{Label: "Presentation", Accelerator: "CmdOrCtrl+L",
				Click: run(s.TogglePresenting)},
			{Label: "Toggle Sidebar", Accelerator: "CmdOrCtrl+B",
				Click: run(func() { s.ToggleSidebar() })},
			mygo.Separator(),
			{Label: "Theme", Submenu: []*mygo.MenuItem{
				themeItem("Follow System", "auto"),
				themeItem("Light", "light"),
				themeItem("Dark", "dark"),
			}},
		}},
		{Label: "Go", Submenu: []*mygo.MenuItem{
			{Label: "Previous Page", Accelerator: "PageUp",
				Click: withDoc(func(t *Tab) { t.Navigate(t.CurPage-1, 0) })},
			{Label: "Next Page", Accelerator: "PageDown",
				Click: withDoc(func(t *Tab) { t.Navigate(t.CurPage+1, 0) })},
			{Label: "First Page", Accelerator: "Home",
				Click: withDoc(func(t *Tab) { t.Navigate(0, 0) })},
			{Label: "Last Page", Accelerator: "End",
				Click: withDoc(func(t *Tab) { t.Navigate(t.NumPages-1, 0) })},
			{Label: "Go to Page…", Accelerator: "CmdOrCtrl+G",
				Click: withDoc(func(*Tab) { s.ToggleGoTo() })},
			mygo.Separator(),
			{Label: "Back", Accelerator: "Alt+Left",
				Click: withDoc(func(t *Tab) { t.Back() })},
			{Label: "Forward", Accelerator: "Alt+Right",
				Click: withDoc(func(t *Tab) { t.Forward() })},
		}},
		{Label: "Tools", Submenu: []*mygo.MenuItem{
			{Label: "Highlight", Accelerator: "CmdOrCtrl+Shift+H",
				Click: run(armAnnotTool(s, AnnotToolHighlight))},
			{Label: "Underline", Accelerator: "CmdOrCtrl+Shift+U",
				Click: run(armAnnotTool(s, AnnotToolUnderline))},
			{Label: "Strikeout", Accelerator: "CmdOrCtrl+Shift+K",
				Click: run(armAnnotTool(s, AnnotToolStrikeout))},
			mygo.Separator(),
			{Label: "Sticky Note",
				Click: run(armAnnotTool(s, AnnotToolNote))},
			{Label: "Square",
				Click: run(armAnnotTool(s, AnnotToolSquare))},
			{Label: "Text", Accelerator: "CmdOrCtrl+Shift+X",
				Click: run(armAnnotTool(s, AnnotToolFreeText))},
			mygo.Separator(),
			{Label: "Annotation Bar",
				Click: withDoc(func(t *Tab) { s.ToggleAnnotBar(t) })},
			mygo.Separator(),
			{Label: "OCR Current Page", Accelerator: "CmdOrCtrl+Shift+O",
				Click: withDoc(func(t *Tab) { s.StartOCR(t) })},
			{Label: "Pages", Submenu: []*mygo.MenuItem{
				{Label: "Organize Pages",
					Click: withDoc(func(*Tab) { s.OrganizePages() })},
				mygo.Separator(),
				{Label: "Rotate Page Clockwise",
					Click: withDoc(func(t *Tab) { s.RotateSelectedPages(t, +90) })},
				{Label: "Rotate Page Counterclockwise",
					Click: withDoc(func(t *Tab) { s.RotateSelectedPages(t, -90) })},
				mygo.Separator(),
				{Label: "Insert Blank Page Before",
					Click: withDoc(func(t *Tab) { s.InsertBlankPageBefore(t) })},
				{Label: "Insert Blank Page After",
					Click: withDoc(func(t *Tab) { s.InsertBlankPageAfter(t) })},
				{Label: "Import Pages from PDF…",
					Click: withDoc(func(t *Tab) { s.StartImportPages(t) })},
				{Label: "Extract Pages…",
					Click: withDoc(func(t *Tab) { s.StartExtractPages(t) })},
				mygo.Separator(),
				{Label: "Move Page Up",
					Click: withDoc(func(t *Tab) { s.MoveSelectedPagesUp(t) })},
				{Label: "Move Page Down",
					Click: withDoc(func(t *Tab) { s.MoveSelectedPagesDown(t) })},
				mygo.Separator(),
				{Label: "Delete Page…",
					Click: withDoc(func(t *Tab) { s.RequestDeleteSelectedPages(t) })},
			}},
			mygo.Separator(),
			{Label: "Command Palette…", Accelerator: "CmdOrCtrl+K",
				Click: run(func() { s.ShowPalette = true })},
		}},
		// Minimize/Zoom and the open-windows list (macOS), ahead of Help.
		{Role: mygo.RoleWindowMenu},
		// The Help menu: the in-app updater's check and About.
		{Label: "Help", Submenu: []*mygo.MenuItem{
			{Label: "Check for Updates…", Click: run(CheckForUpdates)},
			{Label: "About GoPDF", Click: run(ShowAbout)},
		}},
	})
}
