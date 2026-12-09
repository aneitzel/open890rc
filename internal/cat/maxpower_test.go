package cat

import "testing"

func TestMaxPowerLimiter(t *testing.T) {
	if EncodeMaxPowerLimiter(true) != "LP21" || EncodeMaxPowerLimiter(false) != "LP20" {
		t.Fatal("encode")
	}
	for msg, want := range map[string]bool{"LP21": true, "LP20": false} {
		got, err := ParseMaxPowerLimiter(msg)
		if err != nil || got != want {
			t.Fatalf("%s: %v %v", msg, got, err)
		}
	}
	for _, bad := range []string{"LP2", "LP22", "LP10", "EQT01", ""} {
		if _, err := ParseMaxPowerLimiter(bad); err == nil {
			t.Fatalf("%q should not parse", bad)
		}
	}
}
