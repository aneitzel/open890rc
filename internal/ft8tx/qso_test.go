package ft8tx

import "testing"

func msg(t *testing.T, q *QSO) string {
	t.Helper()
	m, ok := q.Message()
	if !ok {
		t.Fatalf("nothing to send, state %v", q.St)
	}
	return m
}

// send takes the message, "transmits" it and returns it.
func send(t *testing.T, q *QSO) string {
	m := msg(t, q)
	q.Transmitted()
	return m
}

func TestCallingCQ(t *testing.T) {
	q := New("hb9xyz", "jn47")
	q.CQ()
	if m := send(t, q); m != "CQ HB9XYZ JN47" {
		t.Fatal(m)
	}
	q.OnSlot(1, []Line{{SNR: -3, Hz: 1500, Text: "CQ DL1ABC JO31"}}) // not for us
	if _, ok := q.Message(); !ok || q.St != CallingCQ {
		t.Fatal("must keep calling")
	}
	q.OnSlot(3, []Line{{SNR: -11, Hz: 1480, Text: "HB9XYZ DL1ABC JO31"}})
	if m := send(t, q); m != "DL1ABC HB9XYZ -11" {
		t.Fatal(m)
	}
	q.OnSlot(5, []Line{{SNR: -9, Hz: 1480, Text: "HB9XYZ DL1ABC R-07"}})
	if !q.Complete || q.RptRcvd != "-07" || q.RptSent != "-11" || q.PeerGrid != "JO31" {
		t.Fatalf("%+v", q)
	}
	if len(q.TakeDone()) != 0 {
		t.Fatal("the contact must not count before our RR73 went out")
	}
	if m := send(t, q); m != "DL1ABC HB9XYZ RR73" {
		t.Fatal(m)
	}
	done := q.TakeDone()
	if len(done) != 1 || done[0].Call != "DL1ABC" || done[0].Grid != "JO31" || done[0].RptSent != "-11" || done[0].RptRcvd != "-07" {
		t.Fatalf("log record: %+v", done)
	}
	if len(q.TakeDone()) != 0 {
		t.Fatal("a contact must be taken once")
	}
	q.OnSlot(7, []Line{{Text: "HB9XYZ DL1ABC 73"}})
	// a CQ session goes on with CQ when nobody waits
	if m, ok := q.Message(); !ok || m != "CQ HB9XYZ JN47" || q.St != CallingCQ || q.Notice != "QSO beendet: DL1ABC" || q.NoticeSeq != 1 {
		t.Fatalf("%v %q %q %d", q.St, m, q.Notice, q.NoticeSeq)
	}
}

func TestAnsweringCQ(t *testing.T) {
	q := New("HB9XYZ", "JN47")
	q.Answer("DL1ABC", "JO31", 1500)
	if m := send(t, q); m != "DL1ABC HB9XYZ JN47" {
		t.Fatal(m)
	}
	q.OnSlot(2, []Line{{SNR: -5, Hz: 1500, Text: "HB9XYZ DL1ABC -14"}})
	if m := send(t, q); m != "DL1ABC HB9XYZ R-05" {
		t.Fatal(m)
	}
	q.OnSlot(4, []Line{{SNR: -4, Hz: 1500, Text: "HB9XYZ DL1ABC RR73"}})
	if !q.Complete {
		t.Fatal("not complete")
	}
	if m := send(t, q); m != "DL1ABC HB9XYZ 73" {
		t.Fatal(m)
	}
	if q.Active() {
		t.Fatalf("an answer ends with the contact: %v", q.St)
	}
	if d := q.TakeDone(); len(d) != 1 || d[0].Call != "DL1ABC" {
		t.Fatalf("%+v", d)
	}
}

func TestGiveUp(t *testing.T) {
	q := New("HB9XYZ", "JN47")
	q.Answer("DL1ABC", "", 1500)
	for i := 0; i < 5; i++ {
		if !q.Active() {
			t.Fatalf("ended after %d", i)
		}
		send(t, q)
	}
	if q.Active() || q.Complete {
		t.Fatalf("must give up: %v", q.St)
	}
	q.CQ()
	for i := 0; i < 10; i++ {
		send(t, q)
	}
	if q.Active() {
		t.Fatal("CQ must end after 10 calls")
	}
}

func TestIgnoresOthersAndRepeats(t *testing.T) {
	q := New("HB9XYZ", "JN47")
	q.Answer("DL1ABC", "", 1500)
	send(t, q)
	q.OnSlot(2, []Line{{Text: "HB9XYZ OE1XYZ -10"}}) // somebody else calls us
	if q.St != SentGrid {
		t.Fatal("must not switch to the other station")
	}
	q.OnSlot(2, []Line{{SNR: -2, Text: "HB9XYZ DL1ABC -10"}})
	if q.St != SentRReport {
		t.Fatalf("%v", q.St)
	}
	// the full decode of the same slot comes later: must not be handled a second time
	q.OnSlot(2, []Line{{SNR: -2, Text: "HB9XYZ DL1ABC -10"}})
	if q.tries != 0 || q.St != SentRReport {
		t.Fatal("slot handled twice")
	}
	// the other station repeats its report: nothing changes, our R-report goes out again
	q.OnSlot(4, []Line{{Text: "HB9XYZ DL1ABC -10"}})
	if m, _ := q.Message(); m != "DL1ABC HB9XYZ R-02" {
		t.Fatal(m)
	}
}

func TestReportRange(t *testing.T) {
	if fmtRpt(-40) != "-30" || fmtRpt(5) != "+05" || fmtRpt(0) != "+00" || fmtRpt(40) != "+32" {
		t.Fatal(fmtRpt(-40), fmtRpt(5), fmtRpt(0), fmtRpt(40))
	}
}

// Four stations answer one CQ in the same slot (the case that came up on the air): the strongest is worked first, then the others one after the other
// (the strongest of those still calling), then the CQ goes on.
func TestSeveralCallersStrongestFirst(t *testing.T) {
	q := New("HB9INA", "JN37")
	q.CQ()
	send(t, q)
	q.OnSlot(10, []Line{
		{SNR: -1, Hz: 1500, Text: "HB9INA DL3GBE JN47"},
		{SNR: -8, Hz: 1600, Text: "HB9INA IW4EGP -21"},
		{SNR: 10, Hz: 1916, Text: "HB9INA IK4ZIF JN44"},
		{SNR: -9, Hz: 1773, Text: "HB9INA F4JQM JN36"},
		{SNR: -12, Hz: 2458, Text: "CQ F1NZC JN15"},
	})
	if q.Peer != "IK4ZIF" {
		t.Fatalf("the strongest caller first, got %q", q.Peer)
	}
	if m := send(t, q); m != "IK4ZIF HB9INA +10" {
		t.Fatal(m)
	}
	// while this one goes on the others keep calling
	q.OnSlot(12, []Line{{SNR: -1, Hz: 1500, Text: "HB9INA DL3GBE JN47"}, {SNR: -8, Hz: 1600, Text: "HB9INA IW4EGP -21"}, {SNR: 10, Hz: 1916, Text: "HB9INA IK4ZIF R-05"}})
	send(t, q) // RR73
	q.OnSlot(14, []Line{{SNR: 10, Text: "HB9INA IK4ZIF 73"}, {SNR: -1, Hz: 1500, Text: "HB9INA DL3GBE JN47"}, {SNR: -8, Hz: 1600, Text: "HB9INA IW4EGP -21"}})
	if q.Peer != "DL3GBE" || q.St != SentReport {
		t.Fatalf("next the strongest of the waiting: %q %v", q.Peer, q.St)
	}
	if m := send(t, q); m != "DL3GBE HB9INA -01" {
		t.Fatal(m)
	}
	q.OnSlot(16, []Line{{SNR: -1, Text: "HB9INA DL3GBE R-10"}, {SNR: -8, Hz: 1600, Text: "HB9INA IW4EGP -21"}})
	send(t, q) // RR73
	q.OnSlot(18, []Line{{Text: "HB9INA DL3GBE 73"}, {SNR: -8, Hz: 1600, Text: "HB9INA IW4EGP -21"}})
	if q.Peer != "IW4EGP" || q.St != SentRReport {
		t.Fatalf("the station with the report after that: %q %v", q.Peer, q.St)
	}
	if m := send(t, q); m != "IW4EGP HB9INA R-08" {
		t.Fatal(m)
	}
	q.OnSlot(20, []Line{{SNR: -8, Text: "HB9INA IW4EGP RR73"}})
	send(t, q) // 73
	// F4JQM called once only, long ago: no longer waiting. Back to CQ.
	if m, ok := q.Message(); !ok || q.St != CallingCQ || m != "CQ HB9INA JN37" {
		t.Fatalf("%v %q", q.St, m)
	}
	var calls []string
	for _, c := range q.TakeDone() {
		calls = append(calls, c.Call)
	}
	if len(calls) != 3 || calls[0] != "IK4ZIF" || calls[1] != "DL3GBE" || calls[2] != "IW4EGP" {
		t.Fatalf("log: %v", calls)
	}
}

// A station that waited and then answers nothing is given up after fewer tries; the next one is called.
func TestQueuedStationThatIsGone(t *testing.T) {
	q := New("HB9INA", "JN37")
	q.CQ()
	send(t, q)
	q.OnSlot(10, []Line{{SNR: 5, Hz: 1500, Text: "HB9INA AAA1A JN47"}, {SNR: 0, Hz: 1600, Text: "HB9INA BBB2B JN36"}, {SNR: -5, Hz: 1700, Text: "HB9INA CCC3C JN37"}})
	if q.Peer != "AAA1A" {
		t.Fatal(q.Peer)
	}
	q.OnSlot(12, []Line{{SNR: 0, Hz: 1600, Text: "HB9INA BBB2B JN36"}, {SNR: -5, Hz: 1700, Text: "HB9INA CCC3C JN37"}})
	q.Stop("") // (the operator halts: nothing goes on)
	if q.Active() {
		t.Fatal("halt must end the session")
	}
	// again, this time AAA1A does not complete: after 5 tries BBB2B is called, who is gone after 3
	q = New("HB9INA", "JN37")
	q.CQ()
	send(t, q)
	q.OnSlot(10, []Line{{SNR: 5, Hz: 1500, Text: "HB9INA AAA1A JN47"}, {SNR: 0, Hz: 1600, Text: "HB9INA BBB2B JN36"}, {SNR: -5, Hz: 1700, Text: "HB9INA CCC3C JN37"}})
	for i := 0; i < 5; i++ {
		send(t, q)
		q.OnSlot(int64(12+2*i), []Line{{SNR: 0, Hz: 1600, Text: "HB9INA BBB2B JN36"}, {SNR: -5, Hz: 1700, Text: "HB9INA CCC3C JN37"}})
	}
	if q.Peer != "BBB2B" || q.Notice != "keine Antwort von AAA1A" {
		t.Fatalf("%q %q", q.Peer, q.Notice)
	}
	for i := 0; i < 3; i++ {
		send(t, q)
	}
	if q.Peer != "CCC3C" {
		t.Fatalf("after 3 tries the next one: %q", q.Peer)
	}
}

// The order of the waiting stations is a setting: the strongest first (default) or the one that called first.
func TestCallerOrderSetting(t *testing.T) {
	for _, first := range []bool{false, true} {
		q := New("HB9INA", "JN37")
		q.FirstFirst = first
		q.CQ()
		send(t, q)
		q.OnSlot(10, []Line{{SNR: -1, Hz: 1500, Text: "HB9INA AAA1A JN47"}}) // worked at once
		q.OnSlot(12, []Line{{SNR: -10, Hz: 1600, Text: "HB9INA CCC3C JN37"}, {SNR: -2, Hz: 1500, Text: "HB9INA AAA1A R-05"}})
		send(t, q) // RR73
		q.OnSlot(14, []Line{{SNR: 5, Hz: 1700, Text: "HB9INA BBB2B JN36"}, {SNR: -10, Hz: 1600, Text: "HB9INA CCC3C JN37"}, {Text: "HB9INA AAA1A 73"}})
		want := "BBB2B" // the stronger one, who called later
		if first {
			want = "CCC3C" // called first
		}
		if q.Peer != want {
			t.Fatalf("first=%v: next is %q, want %q", first, q.Peer, want)
		}
	}
}

// The other station says 73 at once after our report (no R-report, no RR73 from us): the contact counts when it ends.
func TestContactCountsWhenTheOtherSays73(t *testing.T) {
	q := New("HB9XYZ", "JN47")
	q.CQ()
	send(t, q)
	q.OnSlot(2, []Line{{SNR: -4, Hz: 1500, Text: "HB9XYZ DL1ABC JO31"}})
	send(t, q)
	q.OnSlot(4, []Line{{Text: "HB9XYZ DL1ABC 73"}})
	if d := q.TakeDone(); len(d) != 1 || d[0].Call != "DL1ABC" {
		t.Fatalf("%+v", d)
	}
}
