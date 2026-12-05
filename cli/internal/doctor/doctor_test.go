package doctor

import (
	"os"
	"testing"
)

func writeFile(path, content string, perm os.FileMode) error {
	return os.WriteFile(path, []byte(content), perm)
}

func TestRunReturnsChecksAndConsistentExitCode(t *testing.T) {
	rep := Run("/var/lib/ngpfi/reticulum")
	if len(rep.Checks) == 0 {
		t.Fatal("doctor returned no checks")
	}
	for _, c := range rep.Checks {
		if c.Name == "" || c.Detail == "" {
			t.Errorf("check with empty name/detail: %+v", c)
		}
		switch c.Severity {
		case Pass, Warn, Fail, Info:
		default:
			t.Errorf("unknown severity %q on %s", c.Severity, c.Name)
		}
	}
	want := 0
	switch {
	case rep.Failures > 0:
		want = 3
	case rep.Warnings > 0:
		want = 4
	}
	if got := rep.ExitCode(); got != want {
		t.Errorf("ExitCode() = %d, want %d (failures=%d warnings=%d)", got, want, rep.Failures, rep.Warnings)
	}
	// The check set must cover the four required areas.
	areas := map[string]bool{}
	for _, c := range rep.Checks {
		areas[c.Name] = true
	}
	for _, need := range []string{"hardware.memory", "hardware.disk", "network.interfaces", "radios.present", "power.supply", "security.firewall", "security.default-credentials"} {
		if !areas[need] {
			t.Errorf("doctor is missing required check %q", need)
		}
	}
}

func TestIdentityPermsFlagged(t *testing.T) {
	// Create a world-readable identity file and confirm doctor fails it.
	f := t.TempDir() + "/identity"
	if err := writeFile(f, "fake-identity", 0o644); err != nil {
		t.Fatal(err)
	}
	rep := Run(f)
	found := false
	for _, c := range rep.Checks {
		if c.Name == "security.identity-perms" {
			found = true
			if c.Severity != Fail {
				t.Errorf("world-readable identity should Fail, got %s: %s", c.Severity, c.Detail)
			}
		}
	}
	if !found {
		t.Error("identity-perms check missing")
	}
	// 0600 identity must pass.
	f2 := t.TempDir() + "/identity2"
	if err := writeFile(f2, "fake-identity", 0o600); err != nil {
		t.Fatal(err)
	}
	rep2 := Run(f2)
	for _, c := range rep2.Checks {
		if c.Name == "security.identity-perms" && c.Severity != Pass {
			t.Errorf("0600 identity should Pass, got %s: %s", c.Severity, c.Detail)
		}
	}
}
