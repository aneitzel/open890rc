// Package ft8dec cuts the RX audio of the radio into the 15 s FT8 slots and decodes them (github.com/ColonelBlimp/go-ft8,
// GPL-3.0-only: a binary built with it falls under the GPL, see NOTICE of that module).
//
// Feed takes the 20 ms packets (320 samples, 16 kHz, 16 bit little endian) that also go to the browsers. Nothing is stored or
// computed while the decoder is switched off. A slot starts at the wall clock multiples of 15 s (UTC; the Pi must be on NTP), the
// audio of a slot arrives a little late (radio -> network), which shows up as a small constant DT offset.
package ft8dec

import (
	"encoding/binary"
	"log"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/ColonelBlimp/go-ft8/ft8"
)

const (
	slotSeconds  = 15
	slotSamples  = slotSeconds * 16000 // at 16 kHz
	minSamples   = slotSamples - 16000 // a slot with at least 14 s of audio is still decoded (zero padded)
	maxCandidate = 40                  // fewer candidates: faster, about 15 % fewer decodes on a very busy band (measured on a Pi 3B)
	workers      = 3                   // one core stays free for the rest of the server
)

// Line is one decoded message.
type Line struct {
	SNR  int     `json:"snr"`
	DT   float64 `json:"dt"`
	Hz   float64 `json:"hz"`
	Text string  `json:"text"`
	// Call: the sender's call sign (the browser uses it to leave out repeated entries when the list is sorted).
	Call string `json:"call,omitempty"`
	// Country of the sender (DXCC entity from the call sign prefix, cty.dat); empty when unknown.
	Country string `json:"country,omitempty"`
	// Km: distance from the own locator to the sender (square middle, so only to about 100 km) when the own locator is set and the
	// sender's locator is known (from this message or an earlier one); 0 = unknown.
	Km int `json:"km,omitempty"`
	// TX: a message of our own transmitter (not decoded: the list shows it between the received ones) -- ft8tx.go.
	TX bool `json:"tx,omitempty"`
}

// Slot is the result of one 15 s slot.
type Slot struct {
	Time     time.Time // start of the slot, UTC
	Lines    []Line
	DecodeMs int
}

// Decoder collects slots and decodes them one at a time in the background.
type Decoder struct {
	OnSlot func(Slot) // called from the decode goroutine

	mu        sync.Mutex
	enabled   bool
	collect   bool
	lastIdx   int64 // slot index (unix seconds / 15) of the last slot taken or discarded
	curIdx    int64
	slotStart time.Time
	buf       []int16
	busy      bool
	dec       *ft8.Decoder
	locator   string            // own locator for the distances
	grids     map[string]string // last locator heard per call sign (kept while the decoder runs)
	txSlots   map[int64]bool    // slots in which the own transmitter was on: they are not decoded (QuickDecode, finishLocked) -- ft8tx.go
	quick     *ft8.Decoder      // decoder of the early look at the running slot (QuickDecode)
	quickKey  [2]int            // its frequency window
}

func New() *Decoder { return &Decoder{} }

// SetEnabled switches the decoder on or off. Switching on waits for the next slot start.
func (d *Decoder) SetEnabled(on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.enabled == on {
		return
	}
	d.enabled = on
	d.collect = false
	d.buf = nil
	d.lastIdx = time.Now().Unix() / slotSeconds // the slot that runs now is not started in the middle
	if !on {
		d.dec = nil
		d.grids = nil
	}
}

// SetLocator sets the own station locator (4 or 6 characters, "" = no distances).
func (d *Decoder) SetLocator(loc string) {
	d.mu.Lock()
	d.locator = loc
	d.mu.Unlock()
}

// Locator returns the own station locator currently set (for a newly
// connected browser's settings window, see ft8StatePayload in internal/web).
func (d *Decoder) Locator() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.locator
}

// GridOf is the last locator heard from a call sign while the decoder runs ("" when none): the
// log takes it for a contact whose own messages carried no locator (the other station answered
// with a report instead) -- ported from open705 (Nutzer-Wunsch 2026-12-27).
func (d *Decoder) GridOf(call string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.grids[strings.ToUpper(call)]
}

// annotate adds distance and direction to the lines of a slot and remembers the locators for later messages of the same station.
func (d *Decoder) annotate(lines []Line) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.grids == nil || len(d.grids) > 2000 {
		d.grids = map[string]string{}
	}
	for i := range lines {
		call, grid := sender(lines[i].Text)
		if call == "" {
			continue
		}
		lines[i].Call = call
		lines[i].Country = callCountry(call)
		if grid != "" {
			d.grids[call] = grid
		} else {
			grid = d.grids[call]
		}
		if d.locator == "" || grid == "" {
			continue
		}
		if km, _, ok := distance(d.locator, grid); ok {
			lines[i].Km = km
		}
	}
}

func (d *Decoder) Enabled() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.enabled
}

// Feed takes one RX audio packet.
func (d *Decoder) Feed(pcm []byte) {
	d.mu.Lock()
	if !d.enabled {
		d.mu.Unlock()
		return
	}
	now := time.Now().UTC()
	idx := now.Unix() / slotSeconds
	if d.collect && idx != d.curIdx { // the slot is over
		if len(d.buf) >= minSamples {
			d.finishLocked()
		} else {
			d.collect = false
			d.buf = nil
		}
		d.lastIdx = d.curIdx
	}
	if !d.collect {
		if idx == d.lastIdx { // wait for the next slot start
			d.mu.Unlock()
			return
		}
		d.collect = true
		d.curIdx = idx
		d.slotStart = time.Unix(idx*slotSeconds, 0).UTC()
		d.buf = make([]int16, 0, slotSamples)
	}
	for i := 0; i+1 < len(pcm) && len(d.buf) < slotSamples; i += 2 {
		d.buf = append(d.buf, int16(binary.LittleEndian.Uint16(pcm[i:])))
	}
	if len(d.buf) >= slotSamples { // complete: decode at once, the next slot starts at the next boundary
		d.finishLocked()
		d.lastIdx = d.curIdx
	}
	d.mu.Unlock()
}

// finishLocked hands the collected slot to the decode goroutine (or drops it when the last one is still running).
func (d *Decoder) finishLocked() {
	buf, start := d.buf, d.slotStart
	d.collect = false
	d.buf = nil
	if d.txSlots[start.Unix()/slotSeconds] { // the own transmission was in this slot: nothing to hear
		delete(d.txSlots, start.Unix()/slotSeconds)
		return
	}
	if d.busy {
		log.Printf("ft8: slot %s skipped, the previous one is still being decoded", start.Format("15:04:05"))
		return
	}
	d.busy = true
	if d.dec == nil {
		d.dec = ft8.NewDecoderWithOptions(ft8.DecoderOptions{MaxCandidates: maxCandidate, Workers: workers})
	}
	dec := d.dec
	go func() {
		t0 := time.Now()
		msgs := dec.DecodeMessages(resample16to12(buf))
		slot := Slot{Time: start, DecodeMs: int(time.Since(t0) / time.Millisecond)}
		for _, m := range msgs {
			if m.ParseStatus != ft8.ParseStatusParsed {
				continue
			}
			slot.Lines = append(slot.Lines, Line{SNR: m.SNR, DT: math.Round(m.DTSec*10) / 10, Hz: math.Round(m.FreqHz), Text: m.Text})
		}
		d.annotate(slot.Lines)
		d.mu.Lock()
		d.busy = false
		on := d.enabled
		d.mu.Unlock()
		if on && d.OnSlot != nil {
			d.OnSlot(slot)
		}
	}()
}

// resample16to12 converts 16 kHz to 12 kHz (3/4) with a windowed sinc low pass at 5.5 kHz (the radio's audio ends at about 3 kHz,
// the filter only has to keep what lies above 6 kHz from folding back), and pads the slot to the 15 s the decoder expects.
func resample16to12(in []int16) []int16 {
	const half = 16
	const fc = 5500.0 / 16000.0 // cut-off in cycles per input sample
	out := make([]int16, 180000)
	n := len(in) * 3 / 4
	if n > len(out) {
		n = len(out)
	}
	for i := 0; i < n; i++ {
		p := float64(i) * 4 / 3
		j0 := int(math.Floor(p))
		var acc, wsum float64
		for k := j0 - half + 1; k <= j0+half; k++ {
			if k < 0 || k >= len(in) {
				continue
			}
			x := p - float64(k)
			w := 0.42 + 0.5*math.Cos(math.Pi*x/half) + 0.08*math.Cos(2*math.Pi*x/half) // Blackman window
			s := 1.0
			if x != 0 {
				s = math.Sin(2*math.Pi*fc*x) / (2 * math.Pi * fc * x)
			}
			h := 2 * fc * s * w
			acc += float64(in[k]) * h
			wsum += h
		}
		if wsum > 0 {
			acc /= wsum
		}
		out[i] = int16(math.Max(-32768, math.Min(32767, math.Round(acc))))
	}
	return out
}
