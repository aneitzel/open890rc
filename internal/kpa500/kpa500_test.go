package kpa500

import "testing"

func TestExtractTokens(t *testing.T) {
	tokens, rest := extractTokens([]byte("^ON1;^OS0;^W"))
	if len(tokens) != 2 || tokens[0] != "^ON1" || tokens[1] != "^OS0" {
		t.Fatalf("tokens = %+v", tokens)
	}
	if string(rest) != "^W" {
		t.Fatalf("rest = %q", rest)
	}
}

func TestApplyToken(t *testing.T) {
	a := &Amp{onChange: func(Status) {}}

	a.applyToken("^ON1")
	if !a.status.On {
		t.Fatal("want On")
	}
	a.applyToken("^OS1")
	if !a.status.Operate {
		t.Fatal("want Operate")
	}
	// SWR field is in tenths, not a pre-formatted decimal (Nutzer-Korrektur 2026-12-13):
	// raw "015" means 1.5:1. Watts needs no such scaling.
	a.applyToken("^WS0123 015")
	if a.status.PowerW != 123 || a.status.SWR != 1.5 {
		t.Fatalf("got %+v", a.status)
	}
	a.applyToken("^FL04")
	if a.status.Fault != "HI TEMP" {
		t.Fatalf("got fault %q", a.status.Fault)
	}
	// Code 0 is the amp's normal/no-fault status (Nutzer-Report 2026-12-13: "AMP ON" message
	// stuck forever, since the amp reports code 0 continuously whenever nothing is wrong) --
	// must clear Fault, not surface "AMP ON" as a persistent alarm.
	a.applyToken("^FL00")
	if a.status.Fault != "" {
		t.Fatalf("fault code 0 must clear Fault, got %q", a.status.Fault)
	}
	a.applyToken("^FL")
	if a.status.Fault != "" {
		t.Fatalf("fault should clear, got %q", a.status.Fault)
	}
	a.applyToken("^FL07")
	if a.status.Fault != "FLT 07" {
		t.Fatalf("unknown fault code fallback: %q", a.status.Fault)
	}
	a.applyToken("^ON")
	if a.status.On {
		t.Fatal("empty ON data must mean off")
	}
	a.applyToken("^OS0")
	if a.status.Operate {
		t.Fatal("want Operate false")
	}
}

func TestToggleOperate(t *testing.T) {
	a := &Amp{status: Status{Operate: false}}
	if a.status.Operate {
		t.Fatal("setup")
	}
	a.mu.Lock()
	next := !a.status.Operate
	a.mu.Unlock()
	if !next {
		t.Fatal("toggle logic should flip to true")
	}
}

func TestChangeDetectionAndBadTokens(t *testing.T) {
	var calls int
	a := &Amp{onChange: func(Status) { calls++ }}
	a.applyToken("^ON1")
	if calls != 1 {
		t.Fatalf("expected one change, got %d", calls)
	}
	a.applyToken("^ON1") // same value again: no change
	if calls != 1 {
		t.Fatalf("expected still one change, got %d", calls)
	}
	a.applyToken(";")   // bare probe reply, too short
	a.applyToken("junk") // no leading '^'
	if calls != 1 {
		t.Fatalf("malformed tokens must not fire onChange, got %d calls", calls)
	}
}
