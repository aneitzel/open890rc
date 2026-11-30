package ft8dec

import (
	"math"
	"testing"
)

// A 1 kHz tone at 16 kHz stays a 1 kHz tone of the same level at 12 kHz; a tone above 6 kHz must not fold back into the band.
func TestResample16to12(t *testing.T) {
	tone := func(hz float64) []int16 {
		in := make([]int16, 16000)
		for i := range in {
			in[i] = int16(10000 * math.Sin(2*math.Pi*hz*float64(i)/16000))
		}
		return in
	}
	rms := func(b []int16) float64 {
		var s float64
		for _, v := range b[2000:9000] { // away from both edges
			s += float64(v) * float64(v)
		}
		return math.Sqrt(s / 7000)
	}
	out := resample16to12(tone(1000))
	if len(out) != 180000 {
		t.Fatalf("length %d, want 180000", len(out))
	}
	if r := rms(out); math.Abs(r-10000/math.Sqrt2) > 150 {
		t.Errorf("1 kHz level %.0f, want about 7071", r)
	}
	for i := 3000; i < 3010; i++ { // phase check: the output follows sin(2*pi*1000*i/12000)
		want := 10000 * math.Sin(2*math.Pi*1000*float64(i)/12000)
		if math.Abs(float64(out[i])-want) > 300 {
			t.Fatalf("sample %d = %d, want about %.0f", i, out[i], want)
		}
	}
	if r := rms(resample16to12(tone(7000))); r > 300 { // 7 kHz would fold to 5 kHz at 12 kHz
		t.Errorf("7 kHz folded back with level %.0f, want almost nothing", r)
	}
}

func TestFeedOffDoesNothing(t *testing.T) {
	d := New()
	d.Feed(make([]byte, 640))
	if d.collect || d.buf != nil {
		t.Fatal("a switched-off decoder must not collect audio")
	}
	d.SetEnabled(true)
	if !d.Enabled() {
		t.Fatal("not enabled")
	}
}
