package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const firewallCacheTTL = 30 * time.Second

func (d *Desktop) firewallStatusHandler(w http.ResponseWriter, r *http.Request) {
	writeLocalJSON(w, http.StatusOK, d.firewallSnapshot(r.Context(), true))
}

func (d *Desktop) firewallRepairHandler(w http.ResponseWriter, r *http.Request) {
	if !decodeLocalJSON(w, r, &struct{}{}) {
		return
	}
	if !isAdministrator() {
		writeLocalError(w, http.StatusForbidden, "修复 Windows 防火墙需要管理员权限")
		return
	}
	report, err := d.runFirewall(r.Context(), true)
	if err != nil {
		writeLocalError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeLocalJSON(w, http.StatusOK, report)
}

func (d *Desktop) firewallSnapshot(ctx context.Context, force bool) FirewallReport {
	d.mu.Lock()
	if !force && !d.firewallCheckedAt.IsZero() && time.Since(d.firewallCheckedAt) < firewallCacheTTL {
		cached := d.firewall
		d.mu.Unlock()
		return cached
	}
	d.mu.Unlock()
	report, err := d.runFirewall(ctx, false)
	if err != nil {
		report.Error = err.Error()
		report.NeedsRepair = true
	}
	return report
}

func (d *Desktop) runFirewall(parent context.Context, repair bool) (FirewallReport, error) {
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()
	d.mu.Lock()
	executableDir := ""
	if executable, err := os.Executable(); err == nil {
		executableDir = filepath.Dir(executable)
	}
	clientPath := d.resolveClientPathLocked(executableDir)
	runner := d.firewallRunner
	d.mu.Unlock()
	if clientPath == "" {
		return FirewallReport{}, errors.New("找不到 client.exe，无法检查防火墙规则")
	}
	if runner == nil {
		return FirewallReport{}, errors.New("防火墙检查程序未初始化")
	}
	report, err := runner(ctx, clientPath, repair)
	if err == nil && repair && report.NeedsRepair {
		err = errors.New("防火墙规则写入后仍未通过验证")
	}
	d.mu.Lock()
	d.firewall = report
	d.firewallCheckedAt = time.Now()
	d.mu.Unlock()
	return report, err
}
