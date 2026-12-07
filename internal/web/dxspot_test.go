package web

import (
	"encoding/json"
	"testing"
	"time"

	"open890rc/internal/dxcluster"
	"open890rc/internal/hub"
	"open890rc/internal/state"
)

func TestDXInferModeFromFreq(t *testing.T) {
	cases := []struct {
		hz   int
		want string
	}{
		{7150000, "LSB"}, // Nutzer-Beispiel: 7150 kHz = LSB
		{7030000, "CW"},  // Nutzer-Beispiel: 7030 kHz = CW
		{7050000, "DATA"},
		{7074000, "FT8"}, // sits inside the 40m DATA segment but the FT8 calling-freq check wins
		{14074000, "FT8"},
		{14200000, "USB"}, // above 10 MHz: USB
		{14010000, "CW"},
		{10136000, "FT8"}, // 30m, a WARC (no-phone) band
		{10105000, "CW"},
		{5370000, "USB"}, // 60m: USB despite being below 10 MHz, the one standard exception
		{500000, ""}, // below every known segment (e.g. far outside any ham band)
	}
	for _, c := range cases {
		if got := dxInferModeFromFreq(c.hz); got != c.want {
			t.Errorf("dxInferModeFromFreq(%d) = %q, want %q", c.hz, got, c.want)
		}
	}
}

func TestDXBandForFrequency(t *testing.T) {
	cases := []struct {
		hz   int
		want string
	}{
		{136000, "2200m"},
		{475000, "630m"},
		{1900000, "160m"},
		{3700000, "80m"},
		{5350000, "60m"},
		{7100000, "40m"},
		{10125000, "30m"},
		{14074000, "20m"},
		{18100000, "17m"},
		{21074000, "15m"},
		{24915000, "12m"},
		{28074000, "10m"},
		{50313000, "6m"},
		{70150000, "4m"},
		{27000000, "GEN"}, // 11m CB, not an amateur band
		{1000, "GEN"},
	}
	for _, tc := range cases {
		if got := dxBandForFrequency(tc.hz); got != tc.want {
			t.Errorf("dxBandForFrequency(%d) = %q, want %q", tc.hz, got, tc.want)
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
			Band   string `json:"band"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			t.Fatal(err)
		}
		if msg.Type != "dxSpot" || msg.FreqHz != 14_074_000 || msg.DXCall != "W1ABC" {
			t.Fatalf("unexpected broadcast: %+v", msg)
		}
		if msg.Band != "20m" {
			t.Errorf("Band = %q, want 20m", msg.Band)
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
