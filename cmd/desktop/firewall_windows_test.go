//go:build windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlatformFirewallValidatesExactProgramRule(t *testing.T) {
	program := filepath.Join(t.TempDir(), "client.exe")
	if err := os.WriteFile(program, []byte("test"), 0o600); err != nil {
		t.Fatal(err)
	}
	previous := runFirewallPowerShell
	defer func() { runFirewallPowerShell = previous }()
	runFirewallPowerShell = func(_ context.Context, script, gotProgram string) ([]byte, error) {
		if gotProgram != program {
			t.Fatalf("program=%q want=%q", gotProgram, program)
		}
		if strings.Contains(script, "New-NetFirewallRule") {
			t.Fatal("check unexpectedly mutated firewall rules")
		}
		return []byte(`{"supported":true,"firewall_enabled":true,"rule_present":false,"needs_repair":true}`), nil
	}
	report, err := platformFirewall(context.Background(), program, false)
	if err != nil {
		t.Fatal(err)
	}
	if !report.NeedsRepair || report.RulePresent || report.Program != program || report.RuleName != virtualLANFirewallRule {
		t.Fatalf("unexpected report: %+v", report)
	}
}

func TestPlatformFirewallRepairIsScopedToOwnedRule(t *testing.T) {
	program := filepath.Join(t.TempDir(), "client.exe")
	if err := os.WriteFile(program, []byte("test"), 0o600); err != nil {
		t.Fatal(err)
	}
	previous := runFirewallPowerShell
	defer func() { runFirewallPowerShell = previous }()
	runFirewallPowerShell = func(_ context.Context, script, _ string) ([]byte, error) {
		for _, required := range []string{"Virtual LAN Encrypted Network", "-Program $program", "-Protocol UDP", "-Direction Inbound"} {
			if !strings.Contains(script, required) {
				t.Fatalf("repair script missing %q", required)
			}
		}
		if strings.Contains(script, "Reset") || strings.Contains(script, "Set-NetFirewallProfile") {
			t.Fatal("repair script contains a global firewall mutation")
		}
		return []byte(`{"supported":true,"firewall_enabled":true,"rule_present":true,"needs_repair":false}`), nil
	}
	report, err := platformFirewall(context.Background(), program, true)
	if err != nil || !report.RulePresent || report.NeedsRepair {
		t.Fatalf("report=%+v err=%v", report, err)
	}
}

func TestPlatformFirewallRejectsOtherExecutable(t *testing.T) {
	program := filepath.Join(t.TempDir(), "not-client.exe")
	if err := os.WriteFile(program, []byte("test"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := platformFirewall(context.Background(), program, false); err == nil {
		t.Fatal("accepted a non-client executable")
	}
}

func TestUpdateInstallerRequiresValidAuthenticode(t *testing.T) {
	installer := filepath.Join(t.TempDir(), "Virtual-LAN-1.2.0-setup.exe")
	if err := os.WriteFile(installer, []byte("test"), 0o600); err != nil {
		t.Fatal(err)
	}
	previous := runUpdateSignaturePowerShell
	defer func() { runUpdateSignaturePowerShell = previous }()
	runUpdateSignaturePowerShell = func(_ context.Context, got string) ([]byte, error) {
		if got != installer {
			t.Fatalf("installer=%q want=%q", got, installer)
		}
		return []byte(`{"status":"NotSigned","subject":""}`), nil
	}
	if err := verifyUpdateInstaller(context.Background(), installer); err == nil {
		t.Fatal("accepted an unsigned update")
	}
	runUpdateSignaturePowerShell = func(context.Context, string) ([]byte, error) {
		return []byte(`{"status":"Valid","subject":"CN=Virtual LAN Release"}`), nil
	}
	if err := verifyUpdateInstaller(context.Background(), installer); err != nil {
		t.Fatalf("rejected valid update: %v", err)
	}
}
