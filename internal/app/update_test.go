// update_test.go: the update dialog's states run headless through the
// check, install and relaunch seams (the SettingsPath pattern): no
// network, no packaged build, no real relaunch.
package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// updateSeams swaps the updater's seams for fakes and restores them, and
// resets the dialog's state between tests.
func updateSeams(t *testing.T, check func() (*mygo.Update, error), install func() error) *bool {
	t.Helper()
	relaunched := false
	oldCheck, oldInstall, oldRelaunch := checkForUpdates, installUpdate, relaunchApp
	checkForUpdates = func(context.Context) (*mygo.Update, error) { return check() }
	installUpdate = func(*mygo.Update, func(downloaded, total int64)) error { return install() }
	relaunchApp = func() { relaunched = true }
	t.Cleanup(func() {
		checkForUpdates, installUpdate, relaunchApp = oldCheck, oldInstall, oldRelaunch
		upd = updateState{}
		updateOpen = false
	})
	return &relaunched
}

// showUpdateDialog opens the dialog and pumps frames until want shows.
func showUpdateDialog(t *testing.T, tt *ui.Tester, want string) {
	t.Helper()
	CheckForUpdates()
	if !pumpFrames(tt, func() bool { return tt.HasText(want) }, 5*time.Second) {
		t.Fatalf("update dialog never showed %q: texts %q, phase %v", want, tt.Texts(), upd.view().phase)
	}
}

func TestUpdateDialogUpToDate(t *testing.T) {
	s := NewAppState()
	SetState(s)
	t.Cleanup(func() { current = nil })
	tt := ui.NewTester(s.View, 800, 600)
	updateSeams(t, func() (*mygo.Update, error) { return nil, nil }, nil)

	showUpdateDialog(t, tt, "You are up to date.")
	if upd.view().phase != updUpToDate {
		t.Fatalf("phase %v, want updUpToDate", upd.view().phase)
	}
	if err := tt.Click("Close"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if updateOpen {
		t.Error("Close left the update dialog open")
	}
}

func TestUpdateDialogDisabled(t *testing.T) {
	s := NewAppState()
	SetState(s)
	t.Cleanup(func() { current = nil })
	tt := ui.NewTester(s.View, 800, 600)
	updateSeams(t, func() (*mygo.Update, error) { return nil, mygo.ErrUpdatesDisabled }, nil)

	showUpdateDialog(t, tt, "Updates are not enabled in development builds.")
}

func TestUpdateOfferAndInstall(t *testing.T) {
	s := NewAppState()
	SetState(s)
	t.Cleanup(func() { current = nil })
	tt := ui.NewTester(s.View, 800, 600)
	installed := false
	relaunched := updateSeams(t,
		func() (*mygo.Update, error) { return &mygo.Update{Version: "0.3.0", Notes: "Fixes."}, nil },
		func() error { installed = true; return nil })

	showUpdateDialog(t, tt, "GoPDF 0.3.0 is available")
	if upd.view().phase != updAvailable {
		t.Fatalf("phase %v, want updAvailable", upd.view().phase)
	}
	if err := tt.Click("Download & Install"); err != nil {
		t.Fatal(err)
	}
	if !pumpFrames(tt, func() bool { return *relaunched }, 5*time.Second) {
		t.Fatalf("install never relaunched: phase %v, installed %v", upd.view().phase, installed)
	}
	if !installed {
		t.Error("relaunched without installing")
	}
	if upd.view().phase != updInstalling {
		t.Fatalf("phase %v, want updInstalling", upd.view().phase)
	}
}

func TestUpdateInstallFailure(t *testing.T) {
	s := NewAppState()
	SetState(s)
	t.Cleanup(func() { current = nil })
	tt := ui.NewTester(s.View, 800, 600)
	updateSeams(t,
		func() (*mygo.Update, error) { return &mygo.Update{Version: "0.3.0"}, nil },
		func() error { return errors.New("disk full") })

	showUpdateDialog(t, tt, "GoPDF 0.3.0 is available")
	if err := tt.Click("Download & Install"); err != nil {
		t.Fatal(err)
	}
	if !pumpFrames(tt, func() bool { return tt.HasText("Installing the update failed.") }, 5*time.Second) {
		t.Fatalf("failure never showed: texts %q", tt.Texts())
	}
	if !tt.HasText("disk full") {
		t.Errorf("failure detail missing: texts %q", tt.Texts())
	}
}

// TestUpdateCheckFailureFriendly: a 404 from the feed reads as a
// headline the user can act on, with the raw error as the muted detail,
// and Try Again reruns the check in the same dialog.
func TestUpdateCheckFailureFriendly(t *testing.T) {
	s := NewAppState()
	SetState(s)
	t.Cleanup(func() { current = nil })
	tt := ui.NewTester(s.View, 800, 600)
	checks := 0
	updateSeams(t,
		func() (*mygo.Update, error) {
			checks++
			return nil, errors.New("mygo: checking for updates: GET https://github.com/KaiSingL/goPDF/releases/download/v0.2.2/update-windows-amd64.json: 404 Not Found")
		},
		nil)

	showUpdateDialog(t, tt, "No update is published for this channel yet.")
	if !tt.HasText("404 Not Found") {
		t.Errorf("raw detail missing: texts %q", tt.Texts())
	}
	if checks != 1 {
		t.Fatalf("checks %d after the first dialog", checks)
	}
	if err := tt.Click("Try Again"); err != nil {
		t.Fatal(err)
	}
	// The re-check fails again (the fake is deterministic): the dialog
	// must stay open on the same headline, with the check having run.
	if !pumpFrames(tt, func() bool { return checks >= 2 && upd.view().phase == updFailed }, 5*time.Second) {
		t.Fatalf("Try Again never re-ran the check: checks %d, phase %v", checks, upd.view().phase)
	}
	if !updateOpen {
		t.Error("Try Again closed the dialog")
	}
}

// TestUpdateInstallContinuesWhenClosed: dismissing the dialog during a
// download does not cancel the install, and the completion shows a
// status notice instead of relaunching, since a restart out of a closed
// dialog would surprise.
func TestUpdateInstallContinuesWhenClosed(t *testing.T) {
	s := NewAppState()
	SetState(s)
	t.Cleanup(func() { current = nil })
	tt := ui.NewTester(s.View, 800, 600)
	gate := make(chan struct{})
	runInstall := func() error { <-gate; return nil }
	relaunched := updateSeams(t,
		func() (*mygo.Update, error) { return &mygo.Update{Version: "0.3.0"}, nil },
		func() error { return runInstall() })

	showUpdateDialog(t, tt, "GoPDF 0.3.0 is available")
	if err := tt.Click("Download & Install"); err != nil {
		t.Fatal(err)
	}
	if !pumpFrames(tt, func() bool { return upd.view().phase == updDownloading }, 5*time.Second) {
		t.Fatalf("phase %v, want updDownloading", upd.view().phase)
	}

	// The user dismisses the dialog mid-download (Modal's dismissal
	// writes the flag; a click outside would). The fake install is
	// parked on gate until now, so it finishes after the dismissal.
	updateOpen = false
	close(gate)
	if !pumpFrames(tt, func() bool {
		return current != nil && current.StatusNotice != ""
	}, 5*time.Second) {
		t.Fatalf("no install notice: phase %v, notice %q", upd.view().phase, s.StatusNotice)
	}
	if *relaunched {
		t.Error("relaunched out of a closed dialog")
	}
	if upd.view().phase != updIdle {
		t.Fatalf("phase %v, want updIdle", upd.view().phase)
	}
}
