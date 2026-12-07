package web

import (
	"encoding/json"
	"time"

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
	Seq            uint64 `json:"seq"`
	FreqHz         int    `json:"freqHz"`
	DXCall         string `json:"dxCall"`
	Spotter        string `json:"spotter"`
	Comment        string `json:"comment"`
	Band           string `json:"band"` // dxBandForFrequency(FreqHz) -- NOT cat.BandForFrequency, see that function's own comment
	T              int64  `json:"t"`    // unix milliseconds, when this server received it
	Km             int    `json:"km,omitempty"` // distance from the own FT8 locator (same setting, same ft8dec.DistanceToCall as the FT8 window's own "km" column) to the DX call's DXCC country reference point; 0/omitted when the own locator is unset or the call's country is unknown. Frozen at push time -- a later change to the own locator does not retroactively recompute spots already in the backlog. Not shown as its own table column any more (Nutzer-Wunsch 2026-12-06, the new "Land" column replaced it) but still computed/sent, cheap and may be wanted again later.
	Country        string `json:"country,omitempty"`        // ft8dec.CallCountry(DXCall), same cty.dat lookup as the FT8 window's own "Land" column; "" if unknown
	SpotterCountry string `json:"spotterCountry,omitempty"` // ft8dec.CallCountry(Spotter) -- the spotting station's own DXCC country, a separate "Land" column from Country above (Nutzer-Wunsch 2026-12-06: deliberately two distinct Land columns, one per callsign)
	Continent      string `json:"continent,omitempty"`      // ft8dec.CallContinent(DXCall), cty.dat's own continent code (EU/NA/SA/AS/OC/AF/AN) for the DX call -- not the spotter's, see app.js's continent filter (Nutzer-Wunsch 2026-12-07)
	Mode           string `json:"mode,omitempty"`           // dxInferModeFromFreq(FreqHz) -- band-plan-derived guess (CW/DATA/LSB/USB/FT8), see dxmode.go's own comment for the IARU-region caveat; replaces the removed free-text comment guess
}

// dxBands: the full amateur allocation 137 kHz-70 MHz, independent of
// cat.BandForFrequency (that one is explicitly scoped to the TS-890's own
// current-band label and only covers 1.8-50 MHz -- deliberately not reused
// here, a DX cluster spot can be on any band the operator's station covers,
// not just the ones the radio itself can tune to band-edges of). Anything
// outside these ranges gets "GEN", same catch-all name cat.BandForFrequency
// uses, for a consistent look between the two unrelated band fields this
// project has. Mirrored by hand in app.js's DX_BANDS for the filter
// checkboxes (same "small, rarely touched list" precedent as DX_MODES).
var dxBands = []struct {
	name          string
	lowHz, highHz int
}{
	{"2200m", 135700, 137800},
	{"630m", 472000, 479000},
	{"160m", 1800000, 2000000},
	{"80m", 3500000, 4000000},
	{"60m", 5330500, 5406400},
	{"40m", 7000000, 7300000},
	{"30m", 10100000, 10150000},
	{"20m", 14000000, 14350000},
	{"17m", 18068000, 18168000},
	{"15m", 21000000, 21450000},
	{"12m", 24890000, 24990000},
	{"10m", 28000000, 29700000},
	{"6m", 50000000, 54000000},
	{"4m", 70000000, 70500000},
}

// dxBandForFrequency returns the amateur band name containing hz, or "GEN" if
// none match (see dxBands' own comment for why this is a separate table from
// cat.BandForFrequency).
func dxBandForFrequency(hz int) string {
	for _, b := range dxBands {
		if hz >= b.lowHz && hz <= b.highHz {
			return b.name
		}
	}
	return "GEN"
}

func dxSpotPayload(sp dxcluster.Spot, seq uint64, ownLocator string) dxSpotEntry {
	e := dxSpotEntry{
		Seq:            seq,
		FreqHz:         sp.FreqHz,
		DXCall:         sp.DXCall,
		Spotter:        sp.Spotter,
		Comment:        sp.Comment,
		Band:           dxBandForFrequency(sp.FreqHz),
		T:              sp.ReceivedAt.UnixMilli(),
		Country:        ft8dec.CallCountry(sp.DXCall),
		SpotterCountry: ft8dec.CallCountry(sp.Spotter),
		Continent:      ft8dec.CallContinent(sp.DXCall),
		Mode:           dxInferModeFromFreq(sp.FreqHz),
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
