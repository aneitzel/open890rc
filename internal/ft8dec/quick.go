package ft8dec

import (
	"math"

	"github.com/ColonelBlimp/go-ft8/ft8"
)

// MarkTX tells the decoder that the own transmitter is on in the slot with this index (unix seconds / 15): that slot is not decoded.
func (d *Decoder) MarkTX(idx int64) {
	d.mu.Lock()
	if d.txSlots == nil {
		d.txSlots = map[int64]bool{}
	}
	d.txSlots[idx] = true
	for k := range d.txSlots { // old marks go (a slot that never ended in the decoder)
		if k < idx-4 {
			delete(d.txSlots, k)
		}
	}
	d.mu.Unlock()
}

// QuickDecode looks at what has been collected of the slot that runs now, only within spanHz around centerHz: the answer of a QSO partner
// whose frequency is known. The signal of a slot is over about 13.2 s after its start, long before the full decode of the slot (which
// starts at its end and takes seconds on a Pi) could answer in time for the next own slot. Returns the slot index and the messages
// (none when the decoder is off, nothing is collected, or the slot is one the own transmitter was in).
func (d *Decoder) QuickDecode(centerHz, spanHz float64) (int64, []Line) {
	d.mu.Lock()
	if !d.enabled || !d.collect || len(d.buf) < 13*16000 || d.txSlots[d.curIdx] {
		d.mu.Unlock()
		return 0, nil
	}
	buf := append([]int16(nil), d.buf...)
	idx := d.curIdx
	lo, hi := int(math.Max(100, centerHz-spanHz)), int(math.Min(3200, centerHz+spanHz))
	if d.quick == nil || d.quickKey != [2]int{lo, hi} {
		d.quick = ft8.NewDecoderWithOptions(ft8.DecoderOptions{MaxCandidates: 12, Workers: 2, MinFreqHz: lo, MaxFreqHz: hi})
		d.quickKey = [2]int{lo, hi}
	}
	dec := d.quick
	d.mu.Unlock()
	var lines []Line
	for _, m := range dec.DecodeMessages(resample16to12(buf)) {
		if m.ParseStatus != ft8.ParseStatusParsed {
			continue
		}
		lines = append(lines, Line{SNR: m.SNR, DT: math.Round(m.DTSec*10) / 10, Hz: math.Round(m.FreqHz), Text: m.Text})
	}
	d.annotate(lines)
	return idx, lines
}
