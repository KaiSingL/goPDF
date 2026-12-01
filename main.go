// Command gopdf is the GoPDF app shell: lifecycle, single instance, the
// main window with its integrated title bar (app icon, inline menus and
// drag region — internal/app/titlebar.go), and everything that arrives
// from outside the app — file-association double-clicks, the jump list and
// recent documents (through App.OnOpenFile), a PDF on the command line, a
// second launch's arguments, and files dropped on the window.
//
// All of those funnel into app.OpenPath, which opens a tab and records
// the document with the system; the window itself is the contract view of
// internal/app (state.View), created in WhenReady.
package main

import (
	_ "embed"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"gopdf/internal/app"
)

// iconPNG is the app icon the title bar shows, embedded so it loads from
// any working directory (same source file mygo embeds as the exe icon).
//
//go:embed resources/icon.png
var iconPNG []byte

func main() {
	// Memory discipline, before anything allocates: collect at 1.6× the
	// live heap instead of 2× (transient render buffers are tens of MB),
	// and keep a soft ceiling well above the caches' combined budgets so
	// multi-tab growth meets extra GC instead of unbounded RSS. The limit
	// is soft: exceeding it costs GC cycles, never a crash.
	debug.SetGCPercent(60)
	debug.SetMemoryLimit(512 << 20)

	state := app.NewAppState()

	// Persisted settings and theme, before the window: mygo documents
	// Theme.SetSource as callable before App.Run (Run applies it).
	if f, err := app.LoadSettings(); err != nil {
		if !os.IsNotExist(err) {
			log.Printf("gopdf: load settings: %v (using defaults)", err)
		}
	} else {
		state.Settings = f.Merged()
		state.Recents = f.RecentPaths()
		app.ThemeMode = app.NormalizeThemeMode(f.ThemeMode)
	}
	app.SetState(state)
	app.ApplyThemeAtStartup()

	// macOS: menus in the system menu bar (menu.go), after the theme is
	// settled so the Theme submenu's checkboxes build with the current
	// mode. Windows keeps the inline menus of the integrated title bar —
	// the Windows convention, and the reason the native menu was dropped
	// there (a menu item without a role takes its key before the view
	// sees it, which fought the window shortcuts).
	if runtime.GOOS == "darwin" {
		mygo.App.SetMenu(app.BuildMenu(state))
	}

	// The title bar's app icon (internal/app/titlebar.go), decoded before
	// Run: DecodeBitmap needs no running app. The PNG is EMBEDDED in the
	// binary — a path relative to the working directory would miss when
	// the OS launches the exe from elsewhere (a file-association
	// double-click starts it with the PDF's folder as CWD).
	if bm, err := ui.DecodeBitmap(iconPNG); err == nil {
		app.SetAppIcon(bm)
	}

	// Single instance: in a later launch this returns false after handing
	// the command line to the first instance, which must then exit.
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}

	// The window, created in WhenReady; OnSecondInstance below focuses it.
	var win *mygo.Window

	// A second launch: open the PDFs among its arguments (relative to its
	// working directory) and bring the first instance to the front. Files
	// among the args also arrive through OnOpenFile; OpenTab dedupes.
	mygo.App.OnSecondInstance(func(args []string, workingDir string) {
		for _, a := range args {
			if !app.LooksLikePDF(a) {
				continue
			}
			p := a
			if !filepath.IsAbs(p) {
				p = filepath.Join(workingDir, p)
			}
			app.OpenPath(p)
		}
		if win != nil {
			win.Focus()
		}
	})

	// File-association double-clicks, jump-list and Open Recent choices,
	// and the PDFs on this launch's command line all arrive here.
	mygo.App.OnOpenFile(func(path string) { app.OpenPath(path) })

	// Persist the settings (and the theme mode) when a quit starts.
	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
		f := app.SettingsFile{Settings: state.Settings, ThemeMode: app.ThemeMode, Recents: state.Recents}
		if err := app.SaveSettings(f); err != nil {
			log.Printf("gopdf: save settings: %v", err)
		}
	})

	mygo.App.WhenReady(func() {
		// Hidden native title bar on both platforms: the view draws the
		// whole window and the native window controls stay over the band
		// internal/app's title bar leaves clear. macOS additionally
		// insets the traffic lights (TitleBarHiddenInset, top-left over
		// the centered document title); Windows keeps min/max/close
		// top-right over the band the inline title bar draws — its menus
		// replace the native menu bar, whose accelerators survive as
		// window shortcuts.
		// 40 is the Windows band (icon + inline menus); on macOS the
		// band is the merged strip row and slimmer.
		titleBarStyle := mygo.TitleBarHidden
		titleBarHeight := 40
		if runtime.GOOS == "darwin" {
			titleBarStyle = mygo.TitleBarHiddenInset
			titleBarHeight = app.MacTabBandHeight
		}
		win = mygo.NewWindow(mygo.WindowOptions{
			Title:          "GoPDF",
			Width:          1200,
			Height:         800,
			MinWidth:       800,
			MinHeight:      600,
			TitleBarStyle:  titleBarStyle,
			TitleBarHeight: titleBarHeight,
			// Restores where the user left the window.
			StateKey: "main",
			// The window shows the interface MyGo draws, not a web page.
			Content: ui.View(state.View),
		})
		// Before anything else can hop to the UI thread.
		app.SetWindow(win)

		// Drop a PDF on the window to open it.
		win.OnFileDrop(func(e *mygo.FileDropEvent) {
			for _, p := range e.Paths {
				if app.LooksLikePDF(p) {
					app.OpenPath(p)
				}
			}
		})

		// Documents from earlier runs, newest first, feed the palette's
		// Recent Documents section and the title bar's File ▸ Open
		// Recent submenu (s.Recents).
		app.Update(func() {
			app.SeedRecents(state, mygo.App.RecentDocuments())
		})

		// GPU scroll-bleed reproduction harness (internal/app/
		// scrolltest.go): GOPDF_SCROLLTEST=<dir> runs a scripted jump
		// sequence over a generated document and saves window captures
		// per step, then quits. Debug-only; never set in normal use.
		// Automated runs keep their settings in a scratch file, and
		// mygo's user data (recent documents, window state) in the
		// scratch directory, so they never rewrite the user's window
		// size or recents.
		// GOPDF_DEBUG_VIEWER=1 enables just the overlay/ring/hotkey for
		// manual reproduction.
		if dir := os.Getenv("GOPDF_SCROLLTEST"); dir != "" {
			os.Setenv("GOPDF_SETTINGS", filepath.Join(dir, "probe-settings.json"))
			// OpenPath records probe opens with mygo too; point mygo's
			// user data at the scratch dir so the user's real
			// recent-documents.json stays untouched (mygo caches the
			// paths per process, nothing read before Run).
			mygo.App.SetPath(mygo.PathUserData, dir)
			app.DebugScrollCapture(dir)
		} else if os.Getenv("GOPDF_DEBUG_VIEWER") != "" {
			app.EnableViewerDebug()
		}
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
