package settings

import "testing"

func TestNormalizeProjectRouting(t *testing.T) {
	primary, standbys, err := NormalizeProjectRouting("  worker-1 ", []string{"worker-2", " worker-2 ", ""})
	if err != nil || primary != "worker-1" || len(standbys) != 1 || standbys[0] != "worker-2" {
		t.Fatalf("NormalizeProjectRouting = %q %v err=%v", primary, standbys, err)
	}
	if _, _, err := NormalizeProjectRouting("worker-1", []string{"worker-1"}); err == nil {
		t.Fatal("primary listed as standby should fail")
	}
	if _, _, err := NormalizeProjectRouting("", []string{"worker-2"}); err == nil {
		t.Fatal("standby list without primary should fail")
	}
	if p, s, err := NormalizeProjectRouting("", nil); err != nil || p != "" || len(s) != 0 {
		t.Fatalf("legacy auto routing = %q %v err=%v", p, s, err)
	}
}
