package web

import (
	"encoding/json"
	"strings"
	"time"

	"open890rc/internal/cat"
	"open890rc/internal/dxcluster"
	"open890rc/internal/ft8dec"
)

// DX cluster spot feed (Nutzer-Wunsch 2026-12-04): one shared connection to
// a DX cluster (dxcluster.net), server-wide like the radio/PA connections,
// broadcast to every browser over the normal /ws (same mechanism as chat and
// the FT8 decoder's slots -- no dedicated hub needed, this is low-frequency
// structured JSON, not a binary/high-rate stream). Kept in memory only (the
// last dxKeep entries or dxBacklogMaxAge, whichever is less -- unlike chat,
// losing the backlog on a restart is fine, spot data is inherently
// transient), sent to every new client on connect.
const (
	dxKeep          = 300
	dxBacklogMaxAge = time.Hour
)

type dxSpotEntry struct {
	Seq     uint64 `json:"seq"`
	FreqHz  int    `json:"freqHz"`
	DXCall  string `json:"dxCall"`
	Spotter string `json:"spotter"`
	Comment string `json:"comment"`
	Mode    string `json:"mode"` // best-effort, inferred from Comment; "" if no keyword matched
	Band    string `json:"band"` // cat.BandForFrequency(FreqHz)
	T       int64  `json:"t"`    // unix milliseconds, when this server received it
	Km      int    `json:"km,omitempty"` // distance from the own FT8 locator (same setting, same ft8dec.DistanceToCall as the FT8 window's own "km" column) to the DX call's DXCC country reference point; 0/omitted when the own locator is unset or the call's country is unknown. Frozen at push time -- a later change to the own locator does not retroactively recompute spots already in the backlog.
	Country string `json:"country,omitempty"` // ft8dec.CallCountry(DXCall), same cty.dat lookup as the FT8 window's own "Land" column; "" if unknown
}

// dxModeKeywords: checked in order, first (case-insensitive) substring match
// in the spot's comment wins. More specific tokens first so e.g. "PSK31"
// is not swallowed by a hypothetical later bare "PSK" rule running first.
var dxModeKeywords = []string{"FT8", "FT4", "JS8", "RTTY", "PSK31", "PSK63", "PSK", "SSTV", "CW", "USB", "LSB", "SSB", "AM", "FM"}

// dxInferMode guesses the mode from a spot's free-text comment (the DX
// cluster protocol has no structured mode field) -- "?" if no keyword
// matched, which still has its own "unknown" entry in the browser's Mode
// filter rather than being hidden.
func dxInferMode(comment string) string {
	upper := strings.ToUpper(comment)
	for _, kw := range dxModeKeywords {
		if strings.Contains(upper, kw) {
			return kw
		}
	}
	return "?"
}

func dxSpotPayload(sp dxcluster.Spot, seq uint64, ownLocator string) dxSpotEntry {
	e := dxSpotEntry{
		Seq:     seq,
		FreqHz:  sp.FreqHz,
		DXCall:  sp.DXCall,
		Spotter: sp.Spotter,
		Comment: sp.Comment,
		Mode:    dxInferMode(sp.Comment),
		Band:    cat.BandForFrequency(sp.FreqHz),
		T:       sp.ReceivedAt.UnixMilli(),
		Country: ft8dec.CallCountry(sp.DXCall),
	}
	if ownLocator != "" {
		if km, ok := ft8dec.DistanceToCall(ownLocator, sp.DXCall); ok {
			e.Km = km
		}
	}
	return e
}

// dxSpotEnabled reports whether the admin has switched the whole feature off
// server-wide -- unlike chat this has no such switch yet (the DX tab's
// connect/disconnect already covers "nobody wants this"), kept as a function
// so a future on/off toggle slots in the same way chat's did.
func dxSpotEnabled() bool { return true }

// PushDXSpot records a spot and broadcasts it to every connected browser.
// Called from the cluster connection manager in cmd/open890rc/main.go, once
// per parsed spot line.
func (s *Server) PushDXSpot(sp dxcluster.Spot) {
	if !dxSpotEnabled() {
		return
	}
	s.dxMu.Lock()
	s.dxSeq++
	e := dxSpotPayload(sp, s.dxSeq, s.ft8.Locator())
	s.dxLog = append(s.dxLog, e)
	cutoff := time.Now().Add(-dxBacklogMaxAge).UnixMilli()
	for len(s.dxLog) > 0 && s.dxLog[0].T < cutoff {
		s.dxLog = s.dxLog[1:]
	}
	if len(s.dxLog) > dxKeep {
		s.dxLog = s.dxLog[len(s.dxLog)-dxKeep:]
	}
	s.dxMu.Unlock()
	payload, err := json.Marshal(struct {
		Type string `json:"type"`
		dxSpotEntry
	}{"dxSpot", e})
	if err != nil {
		return
	}
	s.hub.Broadcast(payload)
}

// dxSpotHistoryPayload hands a newly connected client the spots received so
// far (same idea as chatHistoryPayload/ft8HistoryPayload).
func (s *Server) dxSpotHistoryPayload() []byte {
	s.dxMu.Lock()
	list := append([]dxSpotEntry{}, s.dxLog...)
	s.dxMu.Unlock()
	b, _ := json.Marshal(map[string]any{"type": "dxSpotHistory", "list": list})
	return b
}

// SetDXClusterState records the shared connection's current state (not
// per-browser -- there is exactly one DX cluster login for the whole
// server, like the one shared KNS/SPE/RF2K-S connection) and broadcasts it
// to every connected browser's Server Settings DX tab. Called from the
// connection manager in cmd/open890rc/main.go on every connect attempt,
// success, failure, disconnect, and auto-connect flag change.
func (s *Server) SetDXClusterState(connected bool, host string, port int, callsign string, auto bool, errMsg string) {
	s.dxConnMu.Lock()
	s.dxConnected, s.dxHost, s.dxPort, s.dxCallsign, s.dxAuto, s.dxLastErr = connected, host, port, callsign, auto, errMsg
	s.dxConnMu.Unlock()
	s.hub.Broadcast(s.dxClusterStatePayload())
}

// dxClusterStatePayload is SetDXClusterState's last recorded state, for a
// newly connected client's Server Settings DX tab (same idea as
// ft8StatePayload) and for the broadcast above.
func (s *Server) dxClusterStatePayload() []byte {
	s.dxConnMu.Lock()
	defer s.dxConnMu.Unlock()
	b, _ := json.Marshal(map[string]any{
		"type":      "dxClusterState",
		"connected": s.dxConnected,
		"host":      s.dxHost,
		"port":      s.dxPort,
		"callsign":  s.dxCallsign,
		"auto":      s.dxAuto,
		"error":     s.dxLastErr,
	})
	return b
}
