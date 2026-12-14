// update.go is the in-app updater (Help ▸ Check for Updates, the
// palette's command): mygo.Updater compares the running version with the
// newest published GitHub release (mygo.json's updates config, stamped
// into the exe at build time) and, on the user's click, downloads the
// signed archive, swaps the files in place and relaunches. Updates are
// enabled only in packaged builds: a development build's check reports
// that in the dialog instead of erroring.
//
// Threading: Check and Install run on worker goroutines; every landing
// hops through updateFromWorker (components.go) with an Invalidate to
// wake the next frame, the thumbs.go worker pattern. The dialog itself
// is the ui.Modal overlay pattern (docprops.go), built while updateOpen;
// aboutOpen drives the small About dialog the Help menu opens.
package app

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// checkForUpdates, installUpdate and relaunchApp are seams (the
// SettingsPath pattern): the real mygo calls in production, replaced by
// tests so the dialog's states run headless.
var (
	checkForUpdates = func(ctx context.Context) (*mygo.Update, error) {
		return mygo.Updater.Check(ctx)
	}
	installUpdate = func(u *mygo.Update, progress func(downloaded, total int64)) error {
		return u.Install(context.Background(), progress)
	}
	relaunchApp = func() { mygo.App.Relaunch() }
)

// updatePhase is where the update dialog is in its flow.
type updatePhase int

const (
	updIdle        updatePhase = iota // nothing started, or a finished flow
	updChecking                       // the check runs
	updAvailable                      // an offer waits for the user's click
	updDownloading                    // progress ticks arrive
	updInstalling                     // files swapped, relaunch imminent
	updUpToDate                       // no newer release
	updDisabled                       // development build
	updFailed                         // the check or install errored
)

// failKind says whether a failure happened while checking for updates
// or installing one: the headline names the phase.
type failKind int

const (
	failCheck failKind = iota
	failInstall
)

// friendlyUpdateError turns a check or install failure into a headline
// the user can act on; the raw error stays as a muted detail line.
// mygo wraps its errors with fmt.Errorf, so the useful markers (HTTP
// status codes, network failures, its own sentinels) sit deep in the
// chain: walk the chain once and match the joined text.
func friendlyUpdateError(kind failKind, err error) (headline, detail string) {
	msg := ""
	for e := err; e != nil; e = errors.Unwrap(e) {
		msg += e.Error() + "\n"
	}
	switch {
	case strings.Contains(msg, "404"), strings.Contains(msg, "no release is published"):
		headline = "No update is published for this channel yet. If a new version just came out, give it a minute and check again."
	case strings.Contains(msg, "403"), strings.Contains(msg, "rate limit"):
		headline = "GitHub is not answering right now. Try again in a few minutes."
	case strings.Contains(msg, "timeout"), strings.Contains(msg, "no such host"),
		strings.Contains(msg, "connection refused"), strings.Contains(msg, "dial "),
		strings.Contains(msg, "unreachable"), strings.Contains(msg, "EOF"),
		strings.Contains(msg, "broken pipe"):
		headline = "Couldn't reach GitHub. Check your internet connection and try again."
	case strings.Contains(msg, "signature"), strings.Contains(msg, "not signed"),
		strings.Contains(msg, "cannot verify"):
		headline = "The update didn't pass verification and was not installed."
	default:
		if kind == failInstall {
			headline = "Installing the update failed."
		} else {
			headline = "The update check failed."
		}
	}
	return headline, err.Error()
}

// updateState is the dialog's model: written on the UI thread and by
// workers through the mutex, read as a snapshot by the panel.
type updateState struct {
	mu       sync.Mutex
	phase    updatePhase
	offer    *mygo.Update // non-nil while an offer or install is live
	progress float64      // 0..1 while Downloading
	headline string       // the failed phase's friendly headline
	err      string       // the raw error, shown muted
}

var (
	upd        updateState
	updateOpen bool // the update modal's open flag (UI thread only)
	aboutOpen  bool // the About modal's open flag (UI thread only)
)

// CheckForUpdates opens the update dialog and starts a check on a
// worker. Reopening while a check or install runs re-shows the dialog
// instead of stacking a second one.
func CheckForUpdates() {
	updateOpen = true
	upd.setPhase(updChecking)
	if window != nil {
		window.Invalidate() // a frame for the dialog while the check runs
	}
	go func() {
		u, err := checkForUpdates(context.Background())
		updateFromWorker(func() { upd.applyCheck(u, err) })
		if window != nil {
			window.Invalidate()
		}
	}()
}

// ShowAbout opens the About dialog.
func ShowAbout() {
	aboutOpen = true
	if window != nil {
		window.Invalidate()
	}
}

// setPhase writes the phase (caller holds no lock).
func (u *updateState) setPhase(p updatePhase) {
	u.mu.Lock()
	u.phase = p
	u.mu.Unlock()
}

// applyCheck lands on the UI thread with the check's result.
func (u *updateState) applyCheck(offer *mygo.Update, err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	switch {
	case err == nil && offer != nil:
		u.phase, u.offer, u.progress, u.err = updAvailable, offer, 0, ""
	case err == nil:
		u.phase = updUpToDate
	case errors.Is(err, mygo.ErrUpdatesDisabled):
		u.phase = updDisabled
	default:
		u.phase = updFailed
		u.headline, u.err = friendlyUpdateError(failCheck, err)
	}
}

// setFailed records a failed check or install (UI thread): the headline
// speaks for the user, the raw error stays as the muted detail.
func (u *updateState) setFailed(kind failKind, err error) {
	u.mu.Lock()
	u.phase = updFailed
	u.headline, u.err = friendlyUpdateError(kind, err)
	u.mu.Unlock()
}

// InstallUpdate starts the download of the offered update on a worker.
// The dialog may be dismissed meanwhile: the install continues, and a
// success without the dialog shows a status notice instead of
// relaunching, since an update out of a closed dialog must not
// surprise.
func InstallUpdate() {
	upd.mu.Lock()
	offer := upd.offer
	upd.phase = updDownloading
	upd.progress = 0
	upd.mu.Unlock()
	go func() {
		err := installUpdate(offer, func(downloaded, total int64) {
			if total <= 0 {
				return
			}
			p := float64(downloaded) / float64(total)
			upd.mu.Lock()
			// A hop costs a frame: tick at most every percent.
			if p < 1 && p-upd.progress < 0.01 {
				upd.mu.Unlock()
				return
			}
			upd.progress = p
			upd.mu.Unlock()
			if window != nil {
				window.Invalidate()
			}
		})
		updateFromWorker(func() {
			if err != nil {
				upd.setFailed(failInstall, err)
			} else if updateOpen {
				upd.setPhase(updInstalling) // relaunch is imminent
				relaunchApp()
			} else {
				// The dialog was closed under the download: no surprise
				// restart, a notice instead (the notice is model state,
				// safe to write here on the UI thread).
				upd.setPhase(updIdle)
				if current != nil {
					current.StatusNotice = "Update installed. Restart GoPDF to apply it."
				}
			}
			if window != nil {
				window.Invalidate()
			}
		})
	}()
}

// updateView is the panel's snapshot of the state.
type updateView struct {
	phase    updatePhase
	version  string
	notes    string
	progress float64
	headline string
	err      string
}

func (u *updateState) view() updateView {
	u.mu.Lock()
	defer u.mu.Unlock()
	v := updateView{phase: u.phase, progress: u.progress, headline: u.headline, err: u.err}
	if u.offer != nil {
		v.version, v.notes = u.offer.Version, u.offer.Notes
	}
	return v
}

// updateOverlay renders the update dialog while updateOpen.
func updateOverlay(c *ui.Context, s *AppState) {
	if !updateOpen {
		return
	}
	ui.Modal(c, &updateOpen, func() { updatePanel(c, s) })
}

// updatePanel builds the dialog for the current phase. Every phase ends
// in a right-aligned action row, so the dialog always has a way out.
func updatePanel(c *ui.Context, s *AppState) {
	th := c.Theme()
	v := upd.view()
	closeRow := func() {
		ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
			if ui.PrimaryButton(c, "Close").Clicked() {
				updateOpen = false
			}
		})
	}
	ui.Column(c).Width(420).Gap(th.Space(2)).Children(func() {
		switch v.phase {
		case updChecking:
			ui.Row(c).Gap(th.Space(2)).Children(func() {
				ui.Spinner(c)
				ui.Text(c, "Checking for updates…")
			})
		case updUpToDate:
			ui.Text(c, "You are up to date.").Bold()
			ui.Textf(c, "GoPDF %s", mygo.App.Version()).TextColor(th.TextMuted)
			closeRow()
		case updAvailable:
			ui.Textf(c, "GoPDF %s is available", v.version).Bold()
			if v.notes != "" {
				ui.Text(c, clipNotes(v.notes)).TextColor(th.TextMuted)
			}
			ui.Row(c).FillWidth().Justify(ui.End).Gap(th.Space(2)).Children(func() {
				if ui.Button(c, "Later").Clicked() {
					updateOpen = false
				}
				if ui.PrimaryButton(c, "Download & Install").Clicked() {
					InstallUpdate()
				}
			})
		case updDownloading:
			ui.Textf(c, "Downloading GoPDF %s…", v.version).Bold()
			ui.Progress(c, v.progress)
			ui.Textf(c, "%.0f%%", v.progress*100).TextColor(th.TextMuted)
			ui.Text(c, "You can close this and keep reading; the update continues.").
				TextColor(th.TextMuted)
		case updInstalling:
			ui.Row(c).Gap(th.Space(2)).Children(func() {
				ui.Spinner(c)
				ui.Text(c, "Installing… GoPDF restarts when done.")
			})
		case updDisabled:
			ui.Text(c, "Updates are not enabled in development builds.").Bold()
			closeRow()
		case updFailed:
			ui.Text(c, v.headline).Bold()
			if v.err != "" {
				ui.Text(c, v.err).TextColor(th.TextMuted)
			}
			ui.Row(c).FillWidth().Justify(ui.End).Gap(th.Space(2)).Children(func() {
				if ui.Button(c, "Try Again").Clicked() {
					CheckForUpdates() // back to Checking in this dialog
				}
				if ui.PrimaryButton(c, "Close").Clicked() {
					updateOpen = false
				}
			})
		default: // updIdle: a finished flow left the dialog open
			closeRow()
		}
	})
}

// clipNotes trims long release notes to a paragraph or so: the full
// notes live on the release page.
func clipNotes(notes string) string {
	notes = strings.TrimSpace(notes)
	if len(notes) <= 600 {
		return notes
	}
	if i := strings.LastIndex(notes[:600], "\n"); i > 200 {
		return notes[:i] + "…"
	}
	return notes[:600] + "…"
}

// aboutOverlay renders the About dialog while aboutOpen.
func aboutOverlay(c *ui.Context, s *AppState) {
	if !aboutOpen {
		return
	}
	ui.Modal(c, &aboutOpen, func() {
		th := c.Theme()
		ui.Column(c).Width(360).Gap(th.Space(2)).Children(func() {
			ui.Text(c, "GoPDF").Bold().FontSize(th.FontSize * 1.3)
			ui.Textf(c, "Version %s", mygo.App.Version()).TextColor(th.TextMuted)
			ui.Text(c, "Updates from github.com/KaiSingL/goPDF").TextColor(th.TextMuted)
			ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
				if ui.PrimaryButton(c, "Close").Clicked() {
					aboutOpen = false
				}
			})
		})
	})
}
