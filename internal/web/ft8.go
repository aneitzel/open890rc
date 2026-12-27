package web

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"

	"open890rc/internal/cat"
	"open890rc/internal/ft8dec"
)

// ft8Keep: the browser's list holds the last 300 rows (one note per slot
// plus its lines); the server keeps the same amount of slots, for a browser
// that joins after the decoder is already running (same budget as open705's
// own ft8MaxRows).
const ft8Keep = 300

// ft8Enabled reports whether the FT8 decoder is currently switched on.
func (s *Server) ft8Enabled() bool {
	return s.ft8 != nil && s.ft8.Enabled()
}

// ft8Bands: the FT8 dial frequencies (USB, WSJT-X defaults), with the range
// of the amateur band each one stands for -- ported from open705's own
// ft8Bands/ft8Dial/SetFT8Mode/RestoreFT8Mode (Rig.SetFT8Mode there), trimmed
// to the bands the TS-890 actually covers (HF + 6 m, no VHF/UHF).
var ft8Bands = []struct{ lo, hi, dial int }{
	{1_800_000, 2_000_000, 1_840_000},
	{3_500_000, 4_000_000, 3_573_000},
	{5_250_000, 5_450_000, 5_357_000},
	{7_000_000, 7_300_000, 7_074_000},
	{10_100_000, 10_150_000, 10_136_000},
	{14_000_000, 14_350_000, 14_074_000},
	{18_068_000, 18_168_000, 18_100_000},
	{21_000_000, 21_450_000, 21_074_000},
	{24_890_000, 24_990_000, 24_915_000},
	{28_000_000, 29_700_000, 28_074_000},
	{50_000_000, 54_000_000, 50_313_000},
}

// ft8Dial returns the FT8 dial frequency of the amateur band hz lies in
// (false outside those bands, e.g. a broadcast or out-of-band frequency --
// left alone, same as open705's own ft8Dial).
func ft8Dial(hz int) (int, bool) {
	for _, b := range ft8Bands {
		if hz >= b.lo && hz <= b.hi {
			return b.dial, true
		}
	}
	return 0, false
}

// ft8SavedState is the radio state SetFT8 remembers before switching into
// USB-D, for ft8RestoreRadioMode to put back.
type ft8SavedState struct {
	hz   int
	mode string
}

// setFT8 switches the decoder on/off and, going with it, the radio: on,
// USB-D at the FT8 dial frequency of the current band (Nutzer-Wunsch,
// 2026-11-30, ported from open705's SetFT8Mode); off, back to whatever
// frequency/mode it was on before (RestoreFT8Mode) -- unlike open705, there
// is no separate "DATA" bit to set here, the TS-890's own OM command already
// has USB-D as its own distinct mode code (cat.EncodeMode). A change starts
// a fresh decode history too (it belongs to one run of the decoder, same as
// open705's own setFT8).
func (s *Server) setFT8(on bool) {
	if s.ft8 == nil || s.ft8.Enabled() == on {
		return
	}
	if on {
		s.ft8Mu.Lock()
		s.ft8Hist = nil
		s.ft8Mu.Unlock()
		s.ft8ApplyRadioMode()
	} else {
		s.ft8RestoreRadioMode()
	}
	s.ft8.SetEnabled(on)
}

// ft8ApplyRadioMode saves the current frequency/mode (unless already in
// USB-D -- pressing the FT8 button again keeps the first saved state, same
// as open705) and tunes to USB-D at the current band's FT8 dial frequency.
func (s *Server) ft8ApplyRadioMode() {
	if s.controls.SetFrequency == nil || s.controls.SetMode == nil || s.state == nil {
		return
	}
	snap := s.state.Snapshot()
	hz := snap.VFOAHz
	if s.state.ActiveVFO() == cat.VFOB {
		hz = snap.VFOBHz
	}
	s.ft8Mu.Lock()
	if s.ft8Saved == nil && snap.Mode != "" && snap.Mode != "USB-D" {
		s.ft8Saved = &ft8SavedState{hz: hz, mode: snap.Mode}
	}
	s.ft8Mu.Unlock()
	if dial, ok := ft8Dial(hz); ok && dial != hz {
		if err := s.controls.SetFrequency(dial); err != nil {
			log.Printf("web: ft8: setting frequency: %v", err)
		}
	}
	if err := s.controls.SetMode("USB-D"); err != nil {
		log.Printf("web: ft8: setting mode: %v", err)
	}
}

// ft8RestoreRadioMode puts frequency and mode back to what they were before
// the FT8 button (nothing if there is nothing saved, e.g. the radio was
// already in USB-D when it was pressed).
func (s *Server) ft8RestoreRadioMode() {
	s.ft8Mu.Lock()
	p := s.ft8Saved
	s.ft8Saved = nil
	s.ft8Mu.Unlock()
	if p == nil {
		return
	}
	if p.hz > 0 && s.controls.SetFrequency != nil {
		if err := s.controls.SetFrequency(p.hz); err != nil {
			log.Printf("web: ft8: restoring frequency: %v", err)
		}
	}
	if p.mode != "" && s.controls.SetMode != nil {
		if err := s.controls.SetMode(p.mode); err != nil {
			log.Printf("web: ft8: restoring mode: %v", err)
		}
	}
}

// SetFT8LocatorStore wires persistence for the own-station locator (its own
// section of open890rc-config.json, see cmd/open890rc/main.go) -- same load-
// once/save-on-change pattern as SetChatStore in chat.go. load's second
// return is false when nothing was saved yet (the locator just stays "").
func (s *Server) SetFT8LocatorStore(load func() (string, bool), save func(string) error) {
	if loc, ok := load(); ok && s.ft8 != nil {
		s.ft8.SetLocator(loc)
	}
	s.ft8LocatorSave = save
}

// handleFT8Cty: POST replaces the FT8 decoder's country lookup (cty.dat) for
// as long as this process keeps running, with the raw body of an uploaded
// file in the same format (see ft8dec.ReloadCountryData's own comment on why
// this can never be a permanent/on-disk replacement). Admin only (see the
// route), same reasoning as the user-management/chat-enabled endpoints: a
// global change every browser's decode output depends on.
func (s *Server) handleFT8Cty(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20)) // cty.dat itself is about 100 KB; 8 MB is generous headroom
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Datei konnte nicht gelesen werden: " + err.Error()})
		return
	}
	n, err := ft8dec.ReloadCountryData(string(body))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("Datei sieht nicht wie eine cty.dat aus: %v", err)})
		return
	}
	// Survives a restart (Nutzer-Wunsch, 2026-11-30): written to disk next to
	// the other open890rc-*.json/pem files (cmd/open890rc/main.go wires the
	// actual path via SetFT8CtyStore), loaded back at the next startup
	// instead of the embedded default. A write failure doesn't undo the
	// reload the browser just saw succeed -- it's logged and reported back,
	// but the new table stays in effect for this run either way.
	if s.ft8CtySave != nil {
		if err := s.ft8CtySave(body); err != nil {
			log.Printf("web: saving uploaded FT8 country DB: %v", err)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "entries": n, "warning": "In Kraft, aber nicht gespeichert: " + err.Error()})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "entries": n})
}

// SetFT8CtyStore wires persistence for an uploaded country DB (its own file
// next to open890rc-config.json etc., see cmd/open890rc/main.go) -- same
// load-once/save-on-change pattern as SetChatStore/SetFT8LocatorStore. Called
// once at startup, before the server starts handling requests, so the first
// FT8Feed/decode already sees whatever was uploaded last time.
func (s *Server) SetFT8CtyStore(load func() ([]byte, bool), save func([]byte) error) {
	if data, ok := load(); ok {
		if _, err := ft8dec.ReloadCountryData(string(data)); err != nil {
			log.Printf("web: loading saved FT8 country DB: %v", err)
		}
	}
	s.ft8CtySave = save
}

// SetFT8CtyStatus wires a cheap way to ask "is this the embedded default cty.dat, or a custom
// one, and since when" without re-reading its (up to 8 MB) contents -- the FT8 settings window
// shows this next to "cty.dat aktualisieren" (Nutzer-Wunsch 2026-12-24: "Hinter Länder DB soll
// noch der Stand stehen", then "Build-Datum der mitgelieferten cty.dat" for the default case).
// cmd/open890rc/main.go answers it via os.Stat on the same file SetFT8CtyStore reads/writes
// (whose mtime is set by the write itself, no separate timestamp needs to be persisted) when a
// custom cty.dat is in effect, else ft8dec.EmbeddedCtyDate.
func (s *Server) SetFT8CtyStatus(fn func() (custom bool, date string)) {
	s.ft8CtyStatus = fn
}

// FT8Feed hands one RX audio packet (raw little-endian 16-bit PCM, the same
// format broadcast to browsers, see internal/audio.Receiver) to the FT8
// decoder — a no-op while it's switched off (ft8dec.Decoder.Feed checks
// that itself).
func (s *Server) FT8Feed(pcm []byte) {
	if s.ft8 != nil {
		s.ft8.Feed(pcm)
	}
	s.ft8WfFeed(pcm)
}

// ft8SlotJSON is the wire shape of one decoded slot, shared by pushFT8 (one
// slot, broadcast live) and ft8HistoryPayload (every slot decoded so far, for
// a browser that joins later).
type ft8SlotJSON struct {
	Time  string        `json:"time"`
	Ms    int           `json:"ms"`
	Lines []ft8dec.Line `json:"lines"`
	// Slot: unix seconds / 15 of this slot -- added for ft8tx.go's "double
	// click a CQ line to answer it" (window.hamrcFt8Reply), which needs to
	// tell the server which kind of slot (even/odd) the CQ was heard in.
	Slot int64 `json:"slot"`
}

func ft8SlotPayload(sl ft8dec.Slot) ft8SlotJSON {
	lines := sl.Lines
	if lines == nil {
		lines = []ft8dec.Line{} // an empty slot still marshals as [] , not null -- the browser shows "0 decoded" either way
	}
	return ft8SlotJSON{Time: sl.Time.Format("15:04:05"), Ms: sl.DecodeMs, Lines: lines, Slot: sl.Time.Unix() / ft8SlotSecs}
}

// pushFT8 sends the decoded messages of one FT8 slot (also an empty one: the
// display then shows that the slot was heard) and remembers it for browsers
// that join later. Called from the decoder's own goroutine (ft8dec.Decoder's
// OnSlot, wired in New).
func (s *Server) pushFT8(sl ft8dec.Slot) {
	s.ft8Mu.Lock()
	s.ft8Hist = append(s.ft8Hist, sl)
	if len(s.ft8Hist) > ft8Keep {
		s.ft8Hist = s.ft8Hist[len(s.ft8Hist)-ft8Keep:]
	}
	s.ft8Mu.Unlock()
	payload, err := json.Marshal(struct {
		Type string `json:"type"`
		ft8SlotJSON
	}{"ft8", ft8SlotPayload(sl)})
	if err != nil {
		return
	}
	s.hub.Broadcast(payload)
}

// ft8StatePayload reports whether the decoder is on and the configured
// locator, for a newly connected client's settings window.
func (s *Server) ft8StatePayload() []byte {
	locator := ""
	if s.ft8 != nil {
		locator = s.ft8.Locator()
	}
	b, _ := json.Marshal(map[string]any{"type": "ft8State", "enabled": s.ft8Enabled(), "locator": locator})
	return b
}

// ft8HistoryPayload hands a newly connected client whatever slots were
// decoded since the decoder was last switched on, so it doesn't start empty
// (same idea as chatHistoryPayload).
func (s *Server) ft8HistoryPayload() []byte {
	s.ft8Mu.Lock()
	hist := append([]ft8dec.Slot(nil), s.ft8Hist...)
	s.ft8Mu.Unlock()
	slots := make([]ft8SlotJSON, len(hist))
	for i, sl := range hist {
		slots[i] = ft8SlotPayload(sl)
	}
	b, _ := json.Marshal(struct {
		Type  string        `json:"type"`
		Slots []ft8SlotJSON `json:"slots"`
	}{"ft8History", slots})
	return b
}
