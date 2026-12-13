// Package kpa500 talks to an Elecraft KPA-500 HF power amplifier over its
// serial accessory port. Protocol details are taken from the
// github.com/n1kdo/KPA500-remote project (kpa500.py/kdevice.py/
// serialport.py), which implements this ASCII command set to remote-control
// the amp but does not cite it as Elecraft's own official programmer's
// reference, nor state whether it was reverse-engineered. NOT verified by
// us against real hardware.
//
// Wire format: ASCII, "^" + 2-letter code + optional data + ";", e.g.
// "^BN05;" to set the band, "^ON;" as a bare query. The amp answers the
// same shape, "^XX<data>;" (e.g. "^ON1;" = powered on). There is no CR/LF
// terminator, only the ";".
//
// Serial settings per that project: 38400 baud, 8 data bits, no parity, 1
// stop bit, no flow control.
package kpa500

import (
	"bytes"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.bug.st/serial"
)

// DefaultBaud is the baud rate n1kdo/KPA500-remote uses for this amp.
const DefaultBaud = 38400

const (
	pollInterval = 200 * time.Millisecond
	// An amp that is switched off, or unplugged, never answers a query, so
	// "on" means "a response arrived recently" — same approach as the SPE
	// Expert backend (internal/spe).
	aliveTimeout = 3 * time.Second
)

// BandNames are the KPA500's own band indices (used by SetBand), in order.
var BandNames = []string{"160m", "80m", "60m", "40m", "30m", "20m", "17m", "15m", "12m", "10m", "6m"}

// Status is the subset of the amp's state the UI uses.
type Status struct {
	On      bool    // amp is powered and answering
	Operate bool    // true = OPERATE, false = STANDBY
	PowerW  float64 // output power in watts, from the "^WS;" query
	SWR     float64 // SWR, from the same query
	Fault   string  // decoded fault text, "" if none
}

// Fault code table from n1kdo/KPA500-remote's kpa500.py fault_texts; codes
// not listed there (the gaps 1/3/5/7/10) have no known text. Code 0 ("AMP ON" in that
// source) is the amp's normal/no-fault status, not an actual fault -- deliberately left
// out of this table (Nutzer-Report 2026-12-13: "AMP ON" message stuck forever on screen,
// since the amp reports code 0 continuously whenever nothing is wrong) and handled
// explicitly as Fault = "" in applyToken below instead of being surfaced as a persistent
// alarm.
var faultTexts = map[int]string{
	2:  "HI CURR",
	4:  "HI TEMP",
	6:  "PWRIN HI",
	8:  "60V HIGH",
	9:  "REFL HI",
	11: "PA DISS",
	12: "POUT HI",
	13: "60V FAIL",
	14: "270V ERR",
	15: "GAIN ERR",
}

// Amp is an open serial connection to the amplifier.
type Amp struct {
	port     serial.Port
	onChange func(Status)

	wmu sync.Mutex // serializes writes (poll ticker vs. browser command)

	mu       sync.Mutex
	status   Status
	lastSeen time.Time

	paused atomic.Bool // status polling switched off (radio off): the amp then counts as silent

	done chan struct{}
	once sync.Once
}

// Open opens the serial port and starts polling. onChange is called whenever
// the visible status changes (including the amp going silent).
func Open(path string, baud int, onChange func(Status)) (*Amp, error) {
	p, err := serial.Open(path, &serial.Mode{
		BaudRate: baud,
		DataBits: 8,
		Parity:   serial.NoParity,
		StopBits: serial.OneStopBit,
	})
	if err != nil {
		return nil, err
	}
	a := &Amp{port: p, onChange: onChange, done: make(chan struct{})}
	go a.readLoop()
	go a.pollLoop()
	return a, nil
}

// Close stops polling and releases the port.
func (a *Amp) Close() {
	a.once.Do(func() {
		close(a.done)
		a.port.Close()
	})
}

func (a *Amp) writeRaw(b []byte) error {
	a.wmu.Lock()
	defer a.wmu.Unlock()
	_, err := a.port.Write(b)
	return err
}

func (a *Amp) sendCmd(s string) error { return a.writeRaw([]byte(s)) }

// PowerOn wakes a switched-off amp. Per n1kdo/KPA500-remote this is a bare
// "P" byte, not a "^"-framed command — unlike the SPE Expert backend, no
// serial control-line (DTR/RTS) pulsing is involved.
func (a *Amp) PowerOn() error { return a.writeRaw([]byte("P")) }

// PowerOff switches the amp off.
func (a *Amp) PowerOff() error { return a.sendCmd("^ON0;") }

// SetOperate switches explicitly to OPERATE (true) or STANDBY (false).
func (a *Amp) SetOperate(on bool) error {
	if on {
		return a.sendCmd("^OS1;^OS;")
	}
	return a.sendCmd("^OS0;^OS;")
}

// ToggleOperate switches between STANDBY and OPERATE based on the last known
// state — the protocol has no single hardware toggle command (unlike the SPE
// Expert's), so this reads the cached status and sends the explicit opposite.
func (a *Amp) ToggleOperate() error {
	a.mu.Lock()
	next := !a.status.Operate
	a.mu.Unlock()
	return a.SetOperate(next)
}

// ClearFault clears the amp's latched fault state.
func (a *Amp) ClearFault() error { return a.sendCmd("^FLC;^FL;") }

// SetBand sets the amp's band (0=160m .. 10=6m, see BandNames). The KPA500
// normally tracks its band from the radio's own band-data interface; this is
// only for the rare case that needs to override it by hand.
func (a *Amp) SetBand(n int) error {
	if n < 0 || n >= len(BandNames) {
		return fmt.Errorf("kpa500: invalid band index %d", n)
	}
	return a.sendCmd(fmt.Sprintf("^BN%02d;", n))
}

// SetPaused switches the status polling off (true) or on again. While paused
// the amp is not asked anything and, after the usual silence timeout, is
// reported as off.
func (a *Amp) SetPaused(p bool) { a.paused.Store(p) }

// queries cycled by pollLoop, one per tick.
var queries = []string{"^ON;", "^OS;", "^WS;", "^FL;"}

func (a *Amp) pollLoop() {
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	i := 0
	for {
		select {
		case <-a.done:
			return
		case <-t.C:
			if a.paused.Load() {
				a.checkAlive()
				continue
			}
			if err := a.sendCmd(queries[i%len(queries)]); err != nil {
				select {
				case <-a.done:
				default:
					log.Printf("kpa500: status request failed: %v", err)
				}
			}
			i++
			a.checkAlive()
		}
	}
}

// checkAlive marks the amp as off once it has been silent too long.
func (a *Amp) checkAlive() {
	a.mu.Lock()
	changed := false
	if a.status.On && time.Since(a.lastSeen) > aliveTimeout {
		a.status = Status{}
		changed = true
	}
	st := a.status
	a.mu.Unlock()
	if changed {
		a.onChange(st)
	}
}

func (a *Amp) readLoop() {
	var buf []byte
	chunk := make([]byte, 256)
	for {
		n, err := a.port.Read(chunk)
		if err != nil {
			select {
			case <-a.done:
			default:
				log.Printf("kpa500: serial read failed: %v", err)
			}
			return
		}
		if n == 0 {
			continue
		}
		buf = append(buf, chunk[:n]...)
		var tokens []string
		tokens, buf = extractTokens(buf)
		for _, tok := range tokens {
			a.applyToken(tok)
		}
	}
}

// extractTokens splits buf on ";" and returns the complete tokens found
// (without the ";") plus whatever remainder didn't yet end in one.
func extractTokens(buf []byte) (tokens []string, rest []byte) {
	for {
		i := bytes.IndexByte(buf, ';')
		if i < 0 {
			return tokens, buf
		}
		tokens = append(tokens, string(buf[:i]))
		buf = buf[i+1:]
	}
}

// applyToken updates the cached status from one "^XXdata" response token
// (the leading "^" and trailing ";" already stripped) and fires onChange if
// anything visible changed.
func (a *Amp) applyToken(tok string) {
	if len(tok) < 3 || tok[0] != '^' {
		return // not a response (e.g. a bare ";" presence probe reply)
	}
	code := tok[1:3]
	data := strings.TrimSpace(tok[3:])

	a.mu.Lock()
	before := a.status
	switch code {
	case "ON":
		a.status.On = data == "1"
	case "OS":
		a.status.Operate = data == "1"
	case "WS":
		// "<watts> <swr>", space-separated, leading zeros stripped by the amp. Watts is a
		// plain 0-999 integer, no scaling needed -- but SWR is in tenths (Nutzer-Korrektur
		// 2026-12-13: raw "15" means 1.5:1, not literally 15:1), unlike watts.
		fields := strings.Fields(data)
		if len(fields) == 2 {
			if w, err := strconv.ParseFloat(fields[0], 64); err == nil {
				a.status.PowerW = w
			}
			if s, err := strconv.ParseFloat(fields[1], 64); err == nil {
				a.status.SWR = s / 10
			}
		}
	case "FL":
		if data == "" {
			a.status.Fault = ""
		} else if n, err := strconv.Atoi(data); err == nil {
			if n == 0 {
				a.status.Fault = "" // normal/no-fault status, not an actual fault -- see faultTexts' own comment
			} else if text, ok := faultTexts[n]; ok {
				a.status.Fault = text
			} else {
				a.status.Fault = fmt.Sprintf("FLT %02d", n)
			}
		}
	default:
		a.mu.Unlock()
		return // ^VI/^TM/^BN/^SP/^RVM/^SN etc. — not used by us (yet)
	}
	a.lastSeen = time.Now()
	changed := a.status != before
	st := a.status
	a.mu.Unlock()
	if changed {
		a.onChange(st)
	}
}
