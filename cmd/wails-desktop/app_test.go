package main

import (
	"path/filepath"
	"testing"

	"github.com/wailsapp/wails/v2/pkg/options"
)

func TestApplicationStatusReportsCurrentVersion(t *testing.T) {
	app := newApp(filepath.Join(t.TempDir(), "wails-ui.json"))
	if status := app.Status(); status.Version != appVersion {
		t.Fatalf("app version=%q", status.Version)
	}
}

func TestCloseBehaviorDefaultsToBackgroundAndPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wails-ui.json")
	app := newApp(path)
	if status := app.Status(); status.CloseBehavior != closeBehaviorBackground {
		t.Fatalf("default close behavior=%q", status.CloseBehavior)
	}
	if err := app.SetCloseBehavior(closeBehaviorExit); err != nil {
		t.Fatal(err)
	}
	if status := newApp(path).Status(); status.CloseBehavior != closeBehaviorExit {
		t.Fatalf("persisted close behavior=%q", status.CloseBehavior)
	}
}

func TestCloseBehaviorRejectsInvalidValue(t *testing.T) {
	app := newApp(filepath.Join(t.TempDir(), "wails-ui.json"))
	if err := app.SetCloseBehavior("minimise"); err == nil {
		t.Fatal("invalid close behavior was accepted")
	}
}

func TestExitCloseBehaviorDoesNotPreventWindowClose(t *testing.T) {
	app := newApp(filepath.Join(t.TempDir(), "wails-ui.json"))
	if err := app.SetCloseBehavior(closeBehaviorExit); err != nil {
		t.Fatal(err)
	}
	if app.beforeClose(nil) {
		t.Fatal("exit close behavior prevented window close")
	}
}

func TestWailsOptionsPreventDuplicateDesktopInstances(t *testing.T) {
	app := newApp(filepath.Join(t.TempDir(), "wails-ui.json"))
	wailsOptions := newWailsOptions(app)
	if wailsOptions.SingleInstanceLock == nil || wailsOptions.SingleInstanceLock.UniqueId == "" {
		t.Fatal("single instance lock is not configured")
	}
	if wailsOptions.SingleInstanceLock.OnSecondInstanceLaunch == nil {
		t.Fatal("second instance does not restore the existing window")
	}
	wailsOptions.SingleInstanceLock.OnSecondInstanceLaunch(options.SecondInstanceData{})
}
