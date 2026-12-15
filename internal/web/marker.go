package web

import (
	"encoding/json"
	"sync"
)

// Frequency marker list (FM1-FM4, Nutzer-Wunsch 2026-12-14): up to 50 frequencies the
// TS-890 itself stores and recalls (cat/marker.go has the wire format). Unlike the DX
// cluster spot feed this is small, radio-owned, and has no aging/backlog of its own --
// it's just whatever the radio currently reports, refreshed on demand (see refreshMarkers
// in main.go) and broadcast to every browser the same way the DX cluster state is.
type MarkerEntry struct {
	Num    int `json:"num"`    // 1-50, list position (not shown on the radio itself)
	FreqHz int `json:"freqHz"`
}

type markerState struct {
	mu   sync.Mutex
	list []MarkerEntry
}

// SetMarkers replaces the whole remembered list (a fresh FM2+FM3xN readout) and
// broadcasts it.
func (s *Server) SetMarkers(list []MarkerEntry) {
	s.markers.mu.Lock()
	s.markers.list = list
	s.markers.mu.Unlock()
	s.hub.Broadcast(s.markerPayload(list))
}

func (s *Server) markerPayload(list []MarkerEntry) []byte {
	if list == nil {
		list = []MarkerEntry{}
	}
	payload, _ := json.Marshal(map[string]any{"type": "markers", "list": list})
	return payload
}

// markersPayload is the last broadcast list, for a client that connects later.
func (s *Server) markersPayload() []byte {
	s.markers.mu.Lock()
	defer s.markers.mu.Unlock()
	return s.markerPayload(s.markers.list)
}
