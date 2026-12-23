package ft8tx

import (
	"math"
	"testing"

	"github.com/ColonelBlimp/go-ft8/ft8"
)

// The audio that Synthesize makes must be decoded by the FT8 decoder of the receiving side (here: the decoder of this program).
func TestSynthesizeRoundTrip(t *testing.T) {
	for _, text := range []string{"CQ HB9XYZ JN47", "DL1ABC HB9XYZ -07", "HB9XYZ DL1ABC R+05", "DL1ABC HB9XYZ RR73", "HB9XYZ DL1ABC 73"} {
		tones, canon, err := Tones(text)
		if err != nil {
			t.Fatalf("%q: %v", text, err)
		}
		const rate = 12000
		audio := Synthesize(tones, 1234, rate, 0.5)
		if want := int(Seconds * rate); math.Abs(float64(len(audio)-want)) > 100 {
			t.Errorf("length %d, want about %d", len(audio), want)
		}
		slot := make([]int16, 15*rate)
		copy(slot[rate/2:], audio) // starts 0.5 s into the slot
		// a little noise, so that the decoder does not meet a perfectly clean signal
		for i := range slot {
			slot[i] += int16(300 * math.Sin(float64(i)*1.7) * math.Cos(float64(i)*0.37))
		}
		msgs := ft8.NewDecoderWithOptions(ft8.DecoderOptions{}).DecodeMessages(slot)
		found := false
		for _, m := range msgs {
			if m.Text == canon {
				found = true
				if math.Abs(m.FreqHz-1234) > 3 {
					t.Errorf("%q decoded at %.1f Hz, sent at 1234", text, m.FreqHz)
				}
			}
		}
		if !found {
			t.Errorf("%q not decoded (got %d messages: %v)", text, len(msgs), msgs)
		}
	}
}
