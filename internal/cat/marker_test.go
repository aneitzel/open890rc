package cat

import "testing"

func TestEncodeMarkerRegister(t *testing.T) {
	got, err := EncodeMarkerRegister(14074000)
	if err != nil {
		t.Fatal(err)
	}
	if want := "FM100014074000"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if _, err := EncodeMarkerRegister(-1); err == nil {
		t.Error("expected error for negative frequency")
	}
}

func TestParseMarkerCount(t *testing.T) {
	n, err := ParseMarkerCount("FM203")
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("got %d, want 3", n)
	}
	if _, err := ParseMarkerCount("FM2"); err == nil {
		t.Error("expected error for short message")
	}
}

func TestEncodeMarkerReadQuery(t *testing.T) {
	got, err := EncodeMarkerReadQuery(1)
	if err != nil {
		t.Fatal(err)
	}
	if want := "FM301"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if _, err := EncodeMarkerReadQuery(51); err == nil {
		t.Error("expected error for out-of-range list number")
	}
}

func TestParseMarkerRead(t *testing.T) {
	listNum, hz, err := ParseMarkerRead("FM30200014074000")
	if err != nil {
		t.Fatal(err)
	}
	if listNum != 2 || hz != 14074000 {
		t.Errorf("got (%d, %d), want (2, 14074000)", listNum, hz)
	}
	if _, _, err := ParseMarkerRead("FM3xx"); err == nil {
		t.Error("expected error for malformed message")
	}
}

func TestEncodeMarkerDelete(t *testing.T) {
	if got, want := EncodeMarkerDeleteAll(), "FM4"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	got, err := EncodeMarkerDeleteByNumber(5)
	if err != nil {
		t.Fatal(err)
	}
	if want := "FM405"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if _, err := EncodeMarkerDeleteByNumber(0); err == nil {
		t.Error("expected error for out-of-range list number")
	}
}
