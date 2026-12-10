package cat

import "testing"

func TestBandForFrequency(t *testing.T) {
	cases := []struct {
		hz   int
		want string
	}{
		{1_900_000, "1.8"},
		{3_700_000, "3.5"},
		{5_354_000, "60m"},
		{7_100_000, "7"},
		{50_100_000, "50"},
		{70_000_000, "4m"},
		{70_500_000, "4m"},
		{4_500_000, "GEN"},  // between 80m and 60m
		{60_000_000, "GEN"}, // between 6m and 4m
		{100_000_000, "GEN"},
	}
	for _, c := range cases {
		if got := BandForFrequency(c.hz); got != c.want {
			t.Errorf("BandForFrequency(%d) = %q, want %q", c.hz, got, c.want)
		}
	}
}

// 60m/4m have no BU band-stacking register on the TS-890 (unlike the real
// bands in bandNames) -- EncodeBand must keep rejecting them, since the
// client only ever jumps to a fixed frequency for these two, never sends
// "setBand".
func TestEncodeBandRejects60mAnd4m(t *testing.T) {
	for _, band := range []string{"60m", "4m"} {
		if _, err := EncodeBand(VFOA, band); err == nil {
			t.Errorf("EncodeBand(VFOA, %q) succeeded, want an error (no BU register for this band)", band)
		}
	}
}
