package web

import (
	"encoding/json"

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

// setFT8 switches the decoder on/off; a change starts a fresh history (it
// belongs to one run of the decoder, same as open705's own setFT8).
func (s *Server) setFT8(on bool) {
	if s.ft8 == nil {
		return
	}
	if s.ft8.Enabled() != on {
		s.ft8Mu.Lock()
		s.ft8Hist = nil
		s.ft8Mu.Unlock()
	}
	s.ft8.SetEnabled(on)
}

// FT8Feed hands one RX audio packet (raw little-endian 16-bit PCM, the same
// format broadcast to browsers, see internal/audio.Receiver) to the FT8
// decoder — a no-op while it's switched off (ft8dec.Decoder.Feed checks
// that itself).
func (s *Server) FT8Feed(pcm []byte) {
	if s.ft8 != nil {
		s.ft8.Feed(pcm)
	}
}

// ft8SlotJSON is the wire shape of one decoded slot, shared by pushFT8 (one
// slot, broadcast live) and ft8HistoryPayload (every slot decoded so far, for
// a browser that joins later).
type ft8SlotJSON struct {
	Time  string        `json:"time"`
	Ms    int           `json:"ms"`
	Lines []ft8dec.Line `json:"lines"`
}

func ft8SlotPayload(sl ft8dec.Slot) ft8SlotJSON {
	lines := sl.Lines
	if lines == nil {
		lines = []ft8dec.Line{} // an empty slot still marshals as [] , not null -- the browser shows "0 decoded" either way
	}
	return ft8SlotJSON{Time: sl.Time.Format("15:04:05"), Ms: sl.DecodeMs, Lines: lines}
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

// ft8StatePayload reports whether the decoder is on, for a newly connected client.
func (s *Server) ft8StatePayload() []byte {
	b, _ := json.Marshal(map[string]any{"type": "ft8State", "enabled": s.ft8Enabled()})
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
