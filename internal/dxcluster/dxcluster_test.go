package dxcluster

import (
	"bufio"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"
)

func TestParseSpot(t *testing.T) {
	cases := []struct {
		name    string
		line    string
		wantOK  bool
		wantHz  int
		wantDX  string
		wantSp  string
		wantCom string
	}{
		{
			name:    "classic spot",
			line:    "DX de JA1XYZ:     14074.0  W1ABC        FT8 -10dB                    1234Z",
			wantOK:  true,
			wantHz:  14074000,
			wantDX:  "W1ABC",
			wantSp:  "JA1XYZ",
			wantCom: "FT8 -10dB",
		},
		{
			name:    "spotter with node suffix",
			line:    "DX de OH2ABC-#:    7074.0  DL1XYZ       CQ FT8                       0530Z",
			wantOK:  true,
			wantHz:  7074000,
			wantDX:  "DL1XYZ",
			wantSp:  "OH2ABC",
			wantCom: "CQ FT8",
		},
		{
			name:    "no decimal point",
			line:    "DX de SM0XYZ:    21300  VK2XYZ       CW 599                       1522Z",
			wantOK:  true,
			wantHz:  21300000,
			wantDX:  "VK2XYZ",
			wantSp:  "SM0XYZ",
			wantCom: "CW 599",
		},
		{
			name:    "missing comment",
			line:    "DX de SPOT:      14074.0  W1ABC                                    1234Z",
			wantOK:  true,
			wantHz:  14074000,
			wantDX:  "W1ABC",
			wantSp:  "SPOT",
			wantCom: "",
		},
		{
			// Regression test: a real line captured live from dxcluster.net, trailing BEL
			// characters (0x07) and all -- these made every single real spot fail to parse
			// until this was found and fixed (spotLine used to be anchored with "$", and
			// regexp's \s does not match \a). ParseSpot itself must tolerate this even
			// without readLoop's own trim, as defense in depth.
			name:    "real line with trailing BEL characters",
			line:    "DX de JP1DJV:     1824.9  ZS1C         cq                             2125Z\a\a",
			wantOK:  true,
			wantHz:  1824900,
			wantDX:  "ZS1C",
			wantSp:  "JP1DJV",
			wantCom: "cq",
		},
		{
			name:    "lowercase calls",
			line:    "DX de ja1xyz:     14074.0  w1abc        ft8                          1234Z",
			wantOK:  true,
			wantHz:  14074000,
			wantDX:  "w1abc",
			wantSp:  "ja1xyz",
			wantCom: "ft8",
		},
		{
			name:    "portable suffix",
			line:    "DX de W1ABC/P:    14074.0  DL1XYZ/MM     FT8                         1234Z",
			wantOK:  true,
			wantHz:  14074000,
			wantDX:  "DL1XYZ/MM",
			wantSp:  "W1ABC/P",
			wantCom: "FT8",
		},
		{name: "banner line", line: "DX de SYSOP: Welcome to the DX Cluster", wantOK: false},
		{name: "wwv line", line: "WWV de W1AW <1234Z> :    SFI=120, A=5, K=2", wantOK: false},
		{name: "empty line", line: "", wantOK: false},
		{name: "login prompt", line: "Please enter your call:", wantOK: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spot, ok := ParseSpot(tc.line)
			if ok != tc.wantOK {
				t.Fatalf("ParseSpot(%q) ok = %v, want %v", tc.line, ok, tc.wantOK)
			}
			if !tc.wantOK {
				return
			}
			if spot.FreqHz != tc.wantHz {
				t.Errorf("FreqHz = %d, want %d", spot.FreqHz, tc.wantHz)
			}
			if spot.DXCall != tc.wantDX {
				t.Errorf("DXCall = %q, want %q", spot.DXCall, tc.wantDX)
			}
			if spot.Spotter != tc.wantSp {
				t.Errorf("Spotter = %q, want %q", spot.Spotter, tc.wantSp)
			}
			if spot.Comment != tc.wantCom {
				t.Errorf("Comment = %q, want %q", spot.Comment, tc.wantCom)
			}
			if spot.ReceivedAt.IsZero() {
				t.Error("ReceivedAt not set")
			}
		})
	}
}

// fakeCluster listens on 127.0.0.1:0, sends a login prompt, waits for a
// callsign line, optionally asks for a password, then streams the given
// spot lines a few milliseconds apart (simulating a live feed) to whichever
// client connects. It stands in for dxcluster.net, which this environment
// cannot reach.
type fakeCluster struct {
	ln          net.Listener
	askPassword bool
	spotLines   []string
	gotCall     chan string
	gotPassword chan string
}

func newFakeCluster(t *testing.T, askPassword bool, spotLines []string) *fakeCluster {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fc := &fakeCluster{ln: ln, askPassword: askPassword, spotLines: spotLines, gotCall: make(chan string, 1), gotPassword: make(chan string, 1)}
	go fc.serve(t)
	t.Cleanup(func() { ln.Close() })
	return fc
}

func (fc *fakeCluster) addr() string {
	return fc.ln.Addr().String()
}

func (fc *fakeCluster) serve(t *testing.T) {
	conn, err := fc.ln.Accept()
	if err != nil {
		return
	}
	defer conn.Close()
	fmt.Fprintf(conn, "Welcome to the DX Cluster\r\nPlease enter your call:\r\n")
	r := bufio.NewReader(conn)
	call, err := r.ReadString('\n')
	if err != nil {
		return
	}
	fc.gotCall <- trimCRLF(call)
	if fc.askPassword {
		fmt.Fprintf(conn, "Please enter your password:\r\n")
		pass, err := r.ReadString('\n')
		if err != nil {
			return
		}
		fc.gotPassword <- trimCRLF(pass)
	}
	fmt.Fprintf(conn, "Hi, logged in.\r\n")
	for _, line := range fc.spotLines {
		time.Sleep(5 * time.Millisecond)
		fmt.Fprintf(conn, "%s\r\n", line)
	}
}

func trimCRLF(s string) string {
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == '\r') {
		s = s[:len(s)-1]
	}
	return s
}

func TestDialLoginAndSpots(t *testing.T) {
	spotLines := []string{
		"DX de JA1XYZ:     14074.0  W1ABC        FT8 -10dB                    1234Z",
		"DX de OH2ABC-#:    7074.0  DL1XYZ       CQ FT8                       0530Z",
	}
	fc := newFakeCluster(t, true, spotLines)
	host, port, err := net.SplitHostPort(fc.addr())
	if err != nil {
		t.Fatal(err)
	}
	portN := 0
	fmt.Sscanf(port, "%d", &portN)

	var mu sync.Mutex
	var got []Spot
	closed := make(chan struct{})
	conn, err := Dial(Client{Host: host, Port: portN, Callsign: "MYCALL", Password: "secret"}, func(s Spot) {
		mu.Lock()
		got = append(got, s)
		mu.Unlock()
	}, func() { close(closed) })
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	select {
	case call := <-fc.gotCall:
		if call != "MYCALL" {
			t.Errorf("server received callsign %q, want MYCALL", call)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server never received a callsign")
	}
	select {
	case pass := <-fc.gotPassword:
		if pass != "secret" {
			t.Errorf("server received password %q, want secret", pass)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server never received a password")
	}

	deadline := time.After(2 * time.Second)
	for {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n >= 2 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("got %d spots, want 2", n)
		case <-time.After(10 * time.Millisecond):
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if got[0].DXCall != "W1ABC" || got[1].DXCall != "DL1XYZ" {
		t.Fatalf("unexpected spots: %+v", got)
	}

	conn.Close()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("onClose was never called")
	}
}

func TestDialNoPasswordPrompt(t *testing.T) {
	fc := newFakeCluster(t, false, []string{"DX de SPOT:      14074.0  W1ABC                                    1234Z"})
	host, port, _ := net.SplitHostPort(fc.addr())
	portN := 0
	fmt.Sscanf(port, "%d", &portN)

	got := make(chan Spot, 1)
	conn, err := Dial(Client{Host: host, Port: portN, Callsign: "MYCALL"}, func(s Spot) { got <- s }, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	select {
	case <-fc.gotCall:
	case <-time.After(2 * time.Second):
		t.Fatal("server never received a callsign")
	}
	select {
	case s := <-got:
		if s.DXCall != "W1ABC" {
			t.Fatalf("unexpected spot: %+v", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("never received the spot")
	}
}

// TestDialNoNewlineLoginPrompt is a regression test for a real, confirmed bug:
// dxcluster.net's actual "login:" prompt has NO trailing newline (it waits
// for the reply on the same line) -- a line-based reader never sees that as
// a complete line, so the callsign was never sent and the server eventually
// dropped the idle connection after about 60s. newFakeCluster's own prompts
// are newline-terminated (fmt.Fprintf(..., "...\r\n")), so the other tests
// above never exercised this. This one writes the prompt byte-for-byte with
// no trailing newline, like the real server does.
func TestDialNoNewlineLoginPrompt(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	gotCall := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		fmt.Fprintf(conn, "This is a cluster node.\r\nPlease treat this as your own.\r\nlogin: ") // deliberately no trailing \n
		r := bufio.NewReader(conn)
		call, err := r.ReadString('\n')
		if err != nil {
			return
		}
		gotCall <- trimCRLF(call)
		fmt.Fprintf(conn, "Hi, logged in.\r\nDX de SPOT:      14074.0  W1ABC                                    1234Z\r\n")
	}()

	host, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	portN := 0
	fmt.Sscanf(port, "%d", &portN)

	got := make(chan Spot, 1)
	conn, err := Dial(Client{Host: host, Port: portN, Callsign: "MYCALL"}, func(s Spot) { got <- s }, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	select {
	case call := <-gotCall:
		if call != "MYCALL" {
			t.Errorf("server received callsign %q, want MYCALL", call)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server never received a callsign -- the no-newline prompt was not detected")
	}
	select {
	case s := <-got:
		if s.DXCall != "W1ABC" {
			t.Fatalf("unexpected spot: %+v", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("never received the spot after logging in")
	}
}
