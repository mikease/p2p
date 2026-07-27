package main

import (
	"testing"

	"github.com/wailsapp/wails/v2/pkg/options"
)

func TestApplicationStatusReportsCurrentVersion(t *testing.T) {
	app := newApp()
	if status := app.Status(); status.Version != appVersion {
		t.Fatalf("app version=%q", status.Version)
	}
}

func TestWindowCloseAlwaysExits(t *testing.T) {
	app := newApp()
	if app.beforeClose(nil) {
		t.Fatal("window close was prevented")
	}
}

func TestWailsOptionsPreventDuplicateDesktopInstances(t *testing.T) {
	app := newApp()
	wailsOptions := newWailsOptions(app)
	if wailsOptions.SingleInstanceLock == nil || wailsOptions.SingleInstanceLock.UniqueId == "" {
		t.Fatal("single instance lock is not configured")
	}
	if wailsOptions.SingleInstanceLock.OnSecondInstanceLaunch == nil {
		t.Fatal("second instance does not restore the existing window")
	}
	wailsOptions.SingleInstanceLock.OnSecondInstanceLaunch(options.SecondInstanceData{})
}
