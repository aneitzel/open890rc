package web

import (
	"encoding/json"
	"testing"
	"time"

	"open890rc/internal/dxcluster"
	"open890rc/internal/hub"
	"open890rc/internal/state"
)

func TestDXInferMode(t *testing.T) {
	cases := []struct{ comment, want string }{
		{"FT8 -10dB", "FT8"},
		{"CQ FT8", "FT8"},
		{"cw 599", "CW"},
		{"PSK31 BPSK", "PSK31"},
		{"calling CQ", "?"},
		{"", "?"},
	}
	for _, tc := range cases {
		if got := dxInferMode(tc.comment); got != tc.want {
			t.Errorf("dxInferMode(%q) = %q, want %q", tc.comment, got, tc.want)
		}
	}
}

func TestPushDXSpotBroadcastsAndKeepsHistory(t *testing.T) {
	h := hub.New()
	srv := New(h, state.New(), Controls{}, AudioHubs{}, TXAudio{}, hub.New())
	ch := h.Subscribe()
	defer h.Unsubscribe(ch)

	srv.PushDXSpot(dxcluster.Spot{FreqHz: 14_074_000, DXCall: "W1ABC", Spotter: "JA1XYZ", Comment: "FT8", ReceivedAt: time.Now()})

	select {
	case raw := <-ch:
		var msg struct {
			Type   string `json:"type"`
			Seq    uint64 `json:"seq"`
			FreqHz int    `json:"freqHz"`
			DXCall string `json:"dxCall"`
			Mode   string `json:"mode"`
			Band   string `json:"band"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			t.Fatal(err)
		}
		if msg.Type != "dxSpot" || msg.FreqHz != 14_074_000 || msg.DXCall != "W1ABC" || msg.Mode != "FT8" {
			t.Fatalf("unexpected broadcast: %+v", msg)
		}
		if msg.Band != "14" {
			t.Errorf("Band = %q, want 14", msg.Band)
		}
	case <-time.After(time.Second):
		t.Fatal("no broadcast received")
	}

	if len(srv.dxLog) != 1 {
		t.Fatalf("dxLog has %d entries, want 1", len(srv.dxLog))
	}

	hist := srv.dxSpotHistoryPayload()
	var parsed struct {
		Type string        `json:"type"`
		List []dxSpotEntry `json:"list"`
	}
	if err := json.Unmarshal(hist, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Type != "dxSpotHistory" || len(parsed.List) != 1 || parsed.List[0].DXCall != "W1ABC" {
		t.Fatalf("history payload = %+v", parsed)
	}
}

func TestDXSpotBacklogTrimsByCount(t *testing.T) {
	srv := New(hub.New(), state.New(), Controls{}, AudioHubs{}, TXAudio{}, hub.New())
	for i := 0; i < dxKeep+10; i++ {
		srv.PushDXSpot(dxcluster.Spot{FreqHz: 14_074_000, DXCall: "W1ABC", ReceivedAt: time.Now()})
	}
	if len(srv.dxLog) != dxKeep {
		t.Fatalf("dxLog has %d entries, want %d", len(srv.dxLog), dxKeep)
	}
}

func TestSetDXClusterStateBroadcastsAndIsServedToNewClients(t *testing.T) {
	h := hub.New()
	srv := New(h, state.New(), Controls{}, AudioHubs{}, TXAudio{}, hub.New())
	ch := h.Subscribe()
	defer h.Unsubscribe(ch)

	srv.SetDXClusterState(true, "dxcluster.net", 7300, "MYCALL", true, "")

	select {
	case raw := <-ch:
		var msg struct {
			Type      string `json:"type"`
			Connected bool   `json:"connected"`
			Host      string `json:"host"`
			Callsign  string `json:"callsign"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			t.Fatal(err)
		}
		if msg.Type != "dxClusterState" || !msg.Connected || msg.Host != "dxcluster.net" || msg.Callsign != "MYCALL" {
			t.Fatalf("unexpected broadcast: %+v", msg)
		}
	case <-time.After(time.Second):
		t.Fatal("no broadcast received")
	}

	// A client that connects later gets the same state via dxClusterStatePayload.
	payload := srv.dxClusterStatePayload()
	var msg struct {
		Connected bool `json:"connected"`
	}
	if err := json.Unmarshal(payload, &msg); err != nil {
		t.Fatal(err)
	}
	if !msg.Connected {
		t.Fatal("dxClusterStatePayload did not reflect the last SetDXClusterState call")
	}
}
