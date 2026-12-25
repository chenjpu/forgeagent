package settings

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizePermissionsPreservesOrderAndValidates(t *testing.T) {
	in := []PermissionRule{
		{Action: " * ", Resource: " * ", Effect: " DENY "},
		{Action: "read", Resource: "*", Effect: "Allow"},
	}
	out, err := NormalizePermissions(in)
	if err != nil {
		t.Fatalf("NormalizePermissions: %v", err)
	}
	if len(out) != 2 || out[0].Effect != "deny" || out[1].Effect != "allow" || out[1].Action != "read" {
		t.Fatalf("unexpected rules: %+v", out)
	}
	if empty, err := NormalizePermissions(nil); err != nil || empty != nil {
		t.Fatalf("empty rules = %+v, %v", empty, err)
	}
	for name, bad := range map[string][]PermissionRule{
		"ask effect":     {{Action: "shell", Resource: "*", Effect: "ask"}},
		"unknown effect": {{Action: "shell", Resource: "*", Effect: "maybe"}},
		"missing action": {{Resource: "*", Effect: "allow"}},
		"missing res":    {{Action: "read", Effect: "allow"}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NormalizePermissions(bad); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestValidateWorkdir(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "repo")
	for _, ok := range []string{"", "repo", "team/repo", "repo-one", abs} {
		if err := ValidateWorkdir(ok); err != nil {
			t.Errorf("ValidateWorkdir(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{".", "..", "../escape", "a/../../escape"} {
		if err := ValidateWorkdir(bad); err == nil {
			t.Errorf("ValidateWorkdir(%q) accepted traversal", bad)
		}
	}
	if err := ValidateWorkdir("bad\x00name"); err == nil || !strings.Contains(err.Error(), "NUL") {
		t.Errorf("NUL byte check = %v", err)
	}
}
