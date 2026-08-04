package main

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"time"

	"virtual-lan/internal/autoupdate"
)

var (
	desktopVersion        = "1.2.0"
	updateManifestURL     = "https://github.com/mikease/p2p/releases/latest/download/update-manifest.json"
	updatePublicKeyBase64 = "tIERV1k71B/h6kcFOo15NxmkdsVhETMy7b/4Ek0eEOE="
)

func (d *Desktop) initializeUpdater() {
	client, err := autoupdate.New(desktopVersion, updateManifestURL, updatePublicKeyBase64)
	if err != nil {
		d.updateStatus = autoupdate.Status{Enabled: false, CurrentVersion: desktopVersion, Error: err.Error()}
		return
	}
	d.updater = client
	d.updateStatus = autoupdate.Status{Enabled: true, CurrentVersion: desktopVersion}
}

func (d *Desktop) autoUpdateLoop(ctx context.Context) {
	if d.updater == nil {
		return
	}
	if !waitForContext(ctx, 15*time.Second) {
		return
	}
	_, _ = d.checkAndPrepareUpdate(ctx)
	ticker := time.NewTicker(6 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = d.checkAndPrepareUpdate(ctx)
		}
	}
}

func (d *Desktop) updateStatusHandler(w http.ResponseWriter, _ *http.Request) {
	writeLocalJSON(w, http.StatusOK, d.updateSnapshot())
}

func (d *Desktop) updateCheckHandler(w http.ResponseWriter, r *http.Request) {
	if !decodeLocalJSON(w, r, &struct{}{}) {
		return
	}
	if d.updater == nil {
		writeLocalError(w, http.StatusServiceUnavailable, d.updateSnapshot().Error)
		return
	}
	status, err := d.checkAndPrepareUpdate(r.Context())
	if err != nil {
		writeLocalError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeLocalJSON(w, http.StatusOK, status)
}

func (d *Desktop) updateInstallHandler(w http.ResponseWriter, r *http.Request) {
	if !decodeLocalJSON(w, r, &struct{}{}) {
		return
	}
	d.updateMu.Lock()
	defer d.updateMu.Unlock()
	status := d.updateSnapshot()
	if !status.Available || !status.Downloaded || status.InstallerPath == "" {
		writeLocalError(w, http.StatusConflict, "没有已验证且可安装的更新")
		return
	}
	if err := verifyUpdateInstaller(r.Context(), status.InstallerPath); err != nil {
		writeLocalError(w, http.StatusConflict, "安装包数字签名验证失败: "+err.Error())
		return
	}
	if err := launchUpdateInstaller(status.InstallerPath); err != nil {
		writeLocalError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeLocalJSON(w, http.StatusOK, map[string]any{"launched": true, "version": status.AvailableVersion})
}

func (d *Desktop) checkAndPrepareUpdate(ctx context.Context) (autoupdate.Status, error) {
	d.updateMu.Lock()
	defer d.updateMu.Unlock()
	if d.updater == nil {
		status := d.updateSnapshot()
		return status, errors.New(status.Error)
	}
	checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	manifest, status, err := d.updater.Check(checkCtx)
	cancel()
	if err != nil {
		d.setUpdateStatus(status, autoupdate.Manifest{})
		return status, err
	}
	if !status.Available {
		d.setUpdateStatus(status, manifest)
		return status, nil
	}
	downloadCtx, cancelDownload := context.WithTimeout(ctx, 5*time.Minute)
	installerPath, err := d.updater.Download(downloadCtx, manifest, filepath.Join(d.configDir, "updates"))
	cancelDownload()
	if err == nil {
		err = verifyUpdateInstaller(ctx, installerPath)
	}
	if err != nil {
		status.Error = err.Error()
		d.setUpdateStatus(status, manifest)
		return status, err
	}
	status.Downloaded = true
	status.InstallerPath = installerPath
	status.Error = ""
	d.setUpdateStatus(status, manifest)
	return status, nil
}

func (d *Desktop) setUpdateStatus(status autoupdate.Status, manifest autoupdate.Manifest) {
	d.mu.Lock()
	d.updateStatus = status
	d.updateManifest = manifest
	d.mu.Unlock()
}

func (d *Desktop) updateSnapshot() autoupdate.Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.updateStatus
}

func waitForContext(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
