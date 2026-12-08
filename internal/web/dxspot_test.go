package web

import (
	"encoding/json"
	"sync"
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

// TestDXSpotPersistence mirrors chat_test.go's TestChatPersistence: a burst
// of spots shares one delayed write, a flush with nothing changed writes
// nothing again, a pending change is written at shutdown, and a restart
// restores the backlog with numbering intact (Nutzer-Wunsch 2026-12-08).
func TestDXSpotPersistence(t *testing.T) {
	old := dxSaveDelay
	dxSaveDelay = 50 * time.Millisecond
	t.Cleanup(func() { dxSaveDelay = old })

	var stored []byte
	var saves int
	var mu sync.Mutex
	load := func() ([]byte, bool) { mu.Lock(); defer mu.Unlock(); return stored, stored != nil }
	save := func(b []byte) error {
		mu.Lock()
		defer mu.Unlock()
		stored = append([]byte(nil), b...)
		saves++
		return nil
	}

	srv := New(hub.New(), state.New(), Controls{}, AudioHubs{}, TXAudio{}, hub.New())
	srv.SetDXSpotStore(load, save)
	srv.PushDXSpot(dxcluster.Spot{FreqHz: 14_074_000, DXCall: "W1AAA", ReceivedAt: time.Now()})
	srv.PushDXSpot(dxcluster.Spot{FreqHz: 14_074_000, DXCall: "W1BBB", ReceivedAt: time.Now()})
	srv.PushDXSpot(dxcluster.Spot{FreqHz: 14_074_000, DXCall: "W1CCC", ReceivedAt: time.Now()})
	time.Sleep(10 * time.Millisecond)
	mu.Lock()
	if saves != 0 {
		mu.Unlock()
		t.Fatal("written before the delay is over")
	}
	mu.Unlock()
	time.Sleep(150 * time.Millisecond)
	mu.Lock()
	if saves != 1 {
		mu.Unlock()
		t.Fatalf("%d writes for a burst of changes, want 1", saves)
	}
	mu.Unlock()
	srv.DXSpotFlush() // nothing changed since: no write
	mu.Lock()
	if saves != 1 {
		mu.Unlock()
		t.Fatalf("flush without a change wrote again (%d)", saves)
	}
	mu.Unlock()

	// a change right before shutdown is written by the flush, not lost
	srv.PushDXSpot(dxcluster.Spot{FreqHz: 14_074_000, DXCall: "W1DDD", ReceivedAt: time.Now()})
	srv.DXSpotFlush()
	mu.Lock()
	if saves != 2 {
		mu.Unlock()
		t.Fatalf("flush did not write the pending change (%d)", saves)
	}
	mu.Unlock()

	// a new server (restart) gets the backlog back and numbering goes on
	srv2 := New(hub.New(), state.New(), Controls{}, AudioHubs{}, TXAudio{}, hub.New())
	srv2.SetDXSpotStore(load, save)
	if len(srv2.dxLog) != 4 || srv2.dxLog[0].DXCall != "W1AAA" || srv2.dxLog[3].DXCall != "W1DDD" {
		t.Fatalf("restored backlog: %+v", srv2.dxLog)
	}
	srv2.PushDXSpot(dxcluster.Spot{FreqHz: 14_074_000, DXCall: "W1EEE", ReceivedAt: time.Now()})
	if srv2.dxLog[4].Seq != 5 {
		t.Fatalf("numbering did not continue after restart: seq %d, want 5", srv2.dxLog[4].Seq)
	}
}

// TestDXSpotStoreDropsStaleOnLoad checks the "nur wenn innerhalb der
// definierten Lifetime" half of the same request: a spot already older than
// dxBacklogMaxAge BY THE TIME the server loads it (not by the time it was
// saved) must not resurface, as if the server was down for longer than that.
func TestDXSpotStoreDropsStaleOnLoad(t *testing.T) {
	fresh := dxSpotEntry{Seq: 1, DXCall: "W1FRESH", T: time.Now().Add(-10 * time.Minute).UnixMilli()}
	stale := dxSpotEntry{Seq: 2, DXCall: "W1STALE", T: time.Now().Add(-2 * time.Hour).UnixMilli()}
	data, err := json.Marshal(dxSpotSaved{Seq: 2, Log: []dxSpotEntry{fresh, stale}})
	if err != nil {
		t.Fatal(err)
	}
	load := func() ([]byte, bool) { return data, true }

	srv := New(hub.New(), state.New(), Controls{}, AudioHubs{}, TXAudio{}, hub.New())
	srv.SetDXSpotStore(load, func([]byte) error { return nil })
	if len(srv.dxLog) != 1 || srv.dxLog[0].DXCall != "W1FRESH" {
		t.Fatalf("stale entry survived loading: %+v", srv.dxLog)
	}
	// the stale entry's seq must still count against future numbering, even
	// though it was dropped, so a spot received right after never reuses it.
	srv.PushDXSpot(dxcluster.Spot{FreqHz: 14_074_000, DXCall: "W1NEW", ReceivedAt: time.Now()})
	if srv.dxLog[1].Seq != 3 {
		t.Fatalf("numbering did not account for the dropped stale entry: seq %d, want 3", srv.dxLog[1].Seq)
	}
}
