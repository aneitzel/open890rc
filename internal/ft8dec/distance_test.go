package ft8dec

import "testing"

func TestDistance(t *testing.T) {
	// JN47 (47.5 N 9 E) to JO31 (51.5 N 7 E): 4 degrees north (445 km) and 2 degrees west (144 km at that latitude): 468 km, 343 degrees
	km, brg, ok := distance("JN47", "JO31")
	if !ok || km < 465 || km > 471 || brg < 341 || brg > 345 {
		t.Errorf("JN47 -> JO31: %d km %d deg ok=%v", km, brg, ok)
	}
	// a locator to itself: 0 km; 6 characters are accepted
	if km, _, ok := distance("JN47ab", "JN47ab"); !ok || km != 0 {
		t.Errorf("same place: %d km ok=%v", km, ok)
	}
	// Antipodes (1 E 0.5 N and 179 W 0.5 S): half the circumference, about 20015 km
	if km, _, _ := distance("JJ00", "AI09"); km < 19900 || km > 20100 {
		t.Errorf("far apart: %d km", km)
	}
	if _, _, ok := distance("ZZ99", "JN47"); ok {
		t.Error("an invalid locator was accepted")
	}
}

func TestSender(t *testing.T) {
	for _, c := range []struct{ text, call, grid string }{
		{"CQ DL1ABC JO31", "DL1ABC", "JO31"},
		{"CQ DX K1ABC FN42", "K1ABC", "FN42"},
		{"K1ABC W9XYZ EN52", "W9XYZ", "EN52"},
		{"K1ABC W9XYZ -07", "W9XYZ", ""},
		{"K1ABC W9XYZ RR73", "W9XYZ", ""}, // RR73 is no locator
		{"CQ DL1ABC", "DL1ABC", ""},       // a CQ without a locator at all (Nutzer-Report 2026-12-28, HB10GBT) still ends in the call
		{"CQ DX HB10GBT", "HB10GBT", ""},  // same with a DX/region word in between, also no locator
	} {
		call, grid := sender(c.text)
		if call != c.call || grid != c.grid {
			t.Errorf("%q: got %q %q, want %q %q", c.text, call, grid, c.call, c.grid)
		}
	}
}

func TestAnnotateRemembersLocators(t *testing.T) {
	d := New()
	d.SetLocator("JN47")
	lines := []Line{{Text: "CQ DL1ABC JO31"}, {Text: "K1XYZ DL1ABC -10"}, {Text: "K1XYZ DL9ZZZ -10"}}
	d.annotate(lines)
	if lines[0].Km == 0 || lines[1].Km != lines[0].Km {
		t.Errorf("the later report of DL1ABC must get the remembered locator: %+v", lines)
	}
	if lines[0].Call != "DL1ABC" || lines[1].Call != "DL1ABC" || lines[2].Call != "DL9ZZZ" {
		t.Errorf("the sender's call must be set: %+v", lines)
	}
	if lines[2].Km != 0 {
		t.Errorf("a station without a known locator must not get a distance: %+v", lines[2])
	}
	d.SetLocator("")
	l2 := []Line{{Text: "CQ DL1ABC JO31"}}
	d.annotate(l2)
	if l2[0].Km != 0 {
		t.Error("no distance without an own locator")
	}
}
