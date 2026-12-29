package version

import "testing"

func TestCheckWorkerCompatibility(t *testing.T) {
	cases := []struct {
		name           string
		server         string
		min            string
		worker         string
		wantStatus     string
		wantCompatible bool
	}{
		{"same version", "0.3.0", "0.3.0", "0.3.0", StatusOK, true},
		{"newer patch worker", "0.3.0", "0.3.0", "0.3.1", StatusOK, true},
		{"outdated within supported range", "0.3.1", "0.3.0", "0.3.0", StatusOutdated, true},
		{"below minimum prerelease", "0.3.0", "0.3.0", "0.3.0-rc.1", StatusUnsupported, false},
		{"outdated prerelease", "0.3.1", "0.3.0-rc.0", "0.3.0-rc.1", StatusOutdated, true},
		{"below minimum", "0.3.0", "0.3.0", "0.2.9", StatusUnsupported, false},
		{"below configured floor", "0.4.0", "0.3.2", "0.3.1", StatusUnsupported, false},
		{"0.x minor line mismatch", "0.3.0", "0.3.0", "0.4.0", StatusUnsupported, false},
		{"0.x server newer minor line", "0.4.0", "0.3.0", "0.3.9", StatusUnsupported, false},
		{"0.3.0 compatible with 0.3.1 server", "0.3.1", "0.3.0", "0.3.0", StatusOutdated, true},
		{"0.3.1 worker compatible with 0.3.0 server", "0.3.0", "0.3.0", "0.3.1", StatusOK, true},
		{"1.x minor compatible", "1.2.0", "1.0.0", "1.1.0", StatusOutdated, true},
		{"major mismatch", "1.0.0", "0.9.0", "2.0.0", StatusUnsupported, false},
		{"invalid worker version", "0.3.0", "0.3.0", "test", StatusUnsupported, false},
		{"missing worker version", "0.3.0", "0.3.0", "", StatusUnsupported, false},
		{"v prefix accepted", "v0.3.1", "v0.3.0", "v0.3.0", StatusOutdated, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Check(tc.server, tc.min, tc.worker)
			if got.Status != tc.wantStatus || got.Compatible != tc.wantCompatible {
				t.Fatalf("Check(%q,%q,%q) = %+v, want status=%s compatible=%v", tc.server, tc.min, tc.worker, got, tc.wantStatus, tc.wantCompatible)
			}
			if got.Status != StatusOK && got.Warning == "" {
				t.Fatalf("non-ok status %s must carry a warning", got.Status)
			}
		})
	}
}

func TestParseAndCompareSemver(t *testing.T) {
	valid := []string{"0.3.0", "v0.3.0", "1.2.3-rc.1", "1.2.3+build.5", "1.2.3-alpha.1+meta"}
	for _, raw := range valid {
		if !Valid(raw) {
			t.Errorf("Valid(%q) = false", raw)
		}
	}
	invalid := []string{"", "0.3", "0.3.x", "01.2.3", "1.2.3-", "1.2.3-?", "dev"}
	for _, raw := range invalid {
		if Valid(raw) {
			t.Errorf("Valid(%q) = true", raw)
		}
	}
	ordered := []string{"0.3.0-alpha", "0.3.0-alpha.1", "0.3.0-alpha.beta", "0.3.0-beta", "0.3.0-beta.2", "0.3.0-beta.11", "0.3.0-rc.1", "0.3.0", "0.3.1", "0.10.0", "1.0.0"}
	for i := 0; i < len(ordered)-1; i++ {
		a, _ := Parse(ordered[i])
		b, _ := Parse(ordered[i+1])
		if Compare(a, b) >= 0 {
			t.Errorf("Compare(%s,%s) = %d, want < 0", ordered[i], ordered[i+1], Compare(a, b))
		}
	}
}
