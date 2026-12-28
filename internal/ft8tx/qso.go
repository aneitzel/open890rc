package ft8tx

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Line is one decoded message of the slot the other station transmitted in.
type Line struct {
	SNR  int
	Hz   float64
	Text string
}

// State of a QSO: what was sent last and what is waited for.
type State int

const (
	Idle        State = iota
	CallingCQ         // CQ is repeated until somebody calls
	SentGrid          // answered a CQ ("PEER ME GRID"), waits for the report
	SentReport        // the caller sent a report ("PEER ME -07"), waits for the report with R
	SentRReport       // the answering station sent "PEER ME R-07", waits for RR73 / RRR / 73
	SentRR73          // RR73 sent, waits for the 73
	Sent73            // the last 73 goes out, then it is over
	Finished
)

func (s State) String() string {
	return [...]string{"bereit", "CQ", "Anruf", "Rapport gesendet", "Rapport R gesendet", "RR73 gesendet", "73 gesendet", "beendet"}[s]
}

// Contact is a finished QSO (both reports exchanged): what the log needs.
type Contact struct {
	Call, Grid, RptSent, RptRcvd string
	Hz                           float64
}

type caller struct {
	call, grid, rpt string // grid or report: what the station sent with its call
	snr             int
	hz              float64
	slot            int64 // the last slot it called in
	first           int64 // the first slot it called in
}

// callerFresh: a station that called us counts as still waiting for this many slots (it repeats every other slot).
const callerFresh = 6

// QSO is the sequence of contacts of one session (standard messages only): the machine knows what to send in the own slot next (Message), takes the
// decoded messages of the other station's slot (OnSlot) and is told when a transmission is over (Transmitted).
//
// Calling CQ:    CQ ME GRID   -> PEER ME GRID -> ME-side: PEER ME -07 -> PEER: ME PEER R-12 -> PEER ME RR73 -> ME PEER 73
// Answering CQ:  PEER ME GRID -> PEER: ME PEER -07 -> PEER ME R-12 -> PEER: ME PEER RR73 -> PEER ME 73
//
// A CQ session goes on after a contact: several stations often answer one CQ at once. The strongest one is worked first, the others that still
// call are remembered (callers) and worked one after the other; when nobody is waiting the CQ is called again until CQMax calls went unanswered.
type QSO struct {
	My, Grid string
	MaxTries int // the same message is sent at most so many times without an answer
	CQMax    int // CQ calls without a call from somebody
	// FirstFirst: of the stations that wait, the one that called first comes first (default: the strongest signal first). Stations that call in the
	// same slot are told apart by the signal in any case.
	FirstFirst bool

	St        State
	Peer      string
	PeerGrid  string
	PeerHz    float64 // audio frequency of the last message of the other station
	RptSent   string  // report we sent ("-07"), RptRcvd the one we got
	RptRcvd   string
	Complete  bool   // both reports of the running (or last) contact are exchanged
	Reason    string // why the session ended
	Notice    string // the result of the last contact ("QSO beendet: DL3GBE", "keine Antwort von IW4EGP"), also while the session goes on
	NoticeSeq int    // counts the notices (the browser shows each one once)

	next      string
	tries     int
	tryLimit  int
	cqLeft    int
	lastSlot  int64
	curSlot   int64
	cqSession bool
	callers   map[string]caller
	completed bool // the running contact is in done already
	done      []Contact
}

var (
	gridRe   = regexp.MustCompile(`^[A-R]{2}[0-9]{2}([A-X]{2})?$`)
	reportRe = regexp.MustCompile(`^[-+][0-9]{2}$`)
)

// New makes a machine for the station my (call sign) at grid.
func New(my, grid string) *QSO {
	return &QSO{My: strings.ToUpper(my), Grid: strings.ToUpper(grid), MaxTries: 5, CQMax: 10}
}

// CQ starts calling CQ.
func (q *QSO) CQ() {
	q.reset()
	q.cqSession = true
	q.callers = map[string]caller{}
	q.cqLeft = q.CQMax
	q.callCQ()
}

func (q *QSO) callCQ() {
	q.St = CallingCQ
	q.Peer, q.PeerGrid, q.PeerHz, q.RptSent, q.RptRcvd = "", "", 0, "", ""
	q.Complete, q.completed = false, false
	q.tries = 0
	q.next = "CQ " + q.My + " " + q.Grid
}

// Answer starts a contact with a station that called CQ (peerGrid may be empty).
func (q *QSO) Answer(peer, peerGrid string, hz float64) {
	q.reset()
	q.St = SentGrid
	q.tryLimit = q.MaxTries
	q.Peer, q.PeerGrid, q.PeerHz = strings.ToUpper(peer), peerGrid, hz
	q.next = q.Peer + " " + q.My + " " + q.Grid
}

func (q *QSO) reset() {
	*q = QSO{My: q.My, Grid: q.Grid, MaxTries: q.MaxTries, CQMax: q.CQMax, FirstFirst: q.FirstFirst}
}

// Stop ends the session (the operator's halt): nothing goes on after it.
func (q *QSO) Stop(reason string) { q.finish(reason) }

func (q *QSO) finish(reason string) {
	if q.St != Finished {
		q.St = Finished
		q.Reason = reason
	}
	q.next = ""
}

// TakeDone returns the contacts that were completed since the last call (for the log).
func (q *QSO) TakeDone() []Contact {
	d := q.done
	q.done = nil
	return d
}

// markComplete: both reports are exchanged. The contact is only counted (log, "QSO erfolgreich") when the last message of our side has gone out
// (RR73 or 73), so the other station has got our confirmation too: logContact does that.
func (q *QSO) markComplete() { q.Complete = true }

func (q *QSO) logContact() {
	if !q.Complete || q.completed {
		return
	}
	q.completed = true
	q.done = append(q.done, Contact{Call: q.Peer, Grid: q.PeerGrid, RptSent: q.RptSent, RptRcvd: q.RptRcvd, Hz: q.PeerHz})
}

// endContact: the contact with the peer is over (finished, or given up). A CQ session works the next caller or calls CQ again; an answer ends.
func (q *QSO) endContact(reason string) {
	q.logContact() // (a contact that ended without a last message of ours: the other station sent its 73 first)
	peer := q.Peer
	q.Notice = reason
	if peer != "" && !strings.Contains(reason, peer) {
		q.Notice += ": " + peer
	}
	q.NoticeSeq++
	if !q.cqSession {
		q.finish(reason)
		return
	}
	if c, ok := q.pickCaller(); ok {
		q.startWith(c, true)
		return
	}
	if q.cqLeft > 0 {
		q.callCQ()
		return
	}
	q.finish(reason)
}

// before: is caller a to be worked before b (by the setting: the strongest, or the one that called first; the other criterion decides a tie)?
func (q *QSO) before(a, b caller) bool {
	if q.FirstFirst && a.first != b.first {
		return a.first < b.first
	}
	if a.snr != b.snr {
		return a.snr > b.snr
	}
	return a.first < b.first
}

// pickCaller takes the next one of the stations that still call.
func (q *QSO) pickCaller() (caller, bool) {
	var best caller
	found := false
	for call, c := range q.callers {
		if c.slot < q.curSlot-callerFresh {
			delete(q.callers, call) // it has stopped calling
			continue
		}
		if !found || q.before(c, best) {
			best, found = c, true
		}
	}
	if found {
		delete(q.callers, best.call)
	}
	return best, found
}

// startWith begins the contact with a station that answered the CQ.
func (q *QSO) startWith(c caller, queued bool) {
	q.Peer, q.PeerGrid, q.PeerHz = c.call, c.grid, c.hz
	q.RptSent, q.RptRcvd = fmtRpt(c.snr), ""
	q.Complete, q.completed = false, false
	q.tries = 0
	q.tryLimit = q.MaxTries
	if queued { // a station that waited its turn: it may have gone, do not wait for it long
		q.tryLimit = min(q.MaxTries, 3)
	}
	q.cqLeft = q.CQMax // somebody answered: the count of CQ calls without an answer starts again
	if c.grid != "" {
		q.St, q.next = SentReport, c.call+" "+q.My+" "+q.RptSent
	} else { // the station left the grid out and sent a report
		q.RptRcvd = c.rpt
		q.St, q.next = SentRReport, c.call+" "+q.My+" R"+q.RptSent
	}
}

// CQLeft is the number of CQ calls that may still go unanswered; Tries how often the message of the running state went out.
func (q *QSO) CQLeft() int { return q.cqLeft }
func (q *QSO) Tries() int  { return q.tries }

// TryLimit is how often the message of the running state may go out without an answer (a station that waited its turn gets fewer tries).
func (q *QSO) TryLimit() int {
	if q.tryLimit > 0 {
		return q.tryLimit
	}
	return q.MaxTries
}

// Active reports whether there is something to send or to wait for.
func (q *QSO) Active() bool { return q.St != Idle && q.St != Finished }

// Message is what to send in the next own slot.
func (q *QSO) Message() (string, bool) { return q.next, q.next != "" && q.Active() }

func fmtRpt(snr int) string {
	if snr < -30 {
		snr = -30
	}
	if snr > 32 {
		snr = 32
	}
	return fmt.Sprintf("%+03d", snr)
}

// Transmitted tells the machine that Message went out completely.
func (q *QSO) Transmitted() {
	if !q.Active() {
		return
	}
	q.tries++
	if q.St == SentRR73 || q.St == Sent73 { // the confirmation went out: the contact counts now
		q.logContact()
	}
	switch q.St {
	case CallingCQ:
		q.cqLeft--
		if q.cqLeft <= 0 {
			q.finish("keine Antwort auf CQ")
		}
	case Sent73:
		q.endContact("QSO beendet")
	case SentRR73:
		if q.tries >= 2 { // the contact is complete: the other station may have missed the RR73 once, not more
			q.endContact("QSO beendet")
		}
	default:
		limit := q.tryLimit
		if limit == 0 {
			limit = q.MaxTries
		}
		if q.tries >= limit {
			q.endContact("keine Antwort von " + q.Peer)
		}
	}
}

// OnSlot takes the decoded messages of one slot of the other station (idx = unix seconds / 15 of that slot). Every slot counts once: the early
// and the full decode of the same slot both come here.
func (q *QSO) OnSlot(idx int64, lines []Line) {
	if !q.Active() || idx <= q.lastSlot {
		return
	}
	if idx > q.curSlot {
		q.curSlot = idx
	}
	if q.St == CallingCQ {
		// several stations may answer at once: the strongest one is worked, the others wait in line
		var cands []caller
		for _, l := range lines {
			if c, ok := q.asCaller(l, idx); ok {
				cands = append(cands, c)
			}
		}
		if len(cands) == 0 {
			return
		}
		sort.SliceStable(cands, func(i, j int) bool { return q.before(cands[i], cands[j]) })
		for _, c := range cands[1:] {
			q.queue(c)
		}
		q.lastSlot = idx
		q.startWith(cands[0], false)
		return
	}
	if q.cqSession { // the others that call while this contact goes on (first: the contact may end with this very slot and look for the next one)
		for _, l := range lines {
			if c, ok := q.asCaller(l, idx); ok && c.call != q.Peer {
				q.queue(c)
			}
		}
	}
	handled := false
	for _, l := range lines {
		if q.take(l) {
			handled = true
			break
		}
	}
	if handled {
		q.lastSlot = idx
	}
}

func (q *QSO) queue(c caller) {
	if old, ok := q.callers[c.call]; ok {
		c.first = old.first // the same station again: it keeps its place in the line
	}
	q.callers[c.call] = c
}

// asCaller reads a message as the call of a station to us: "ME FROM GRID" or "ME FROM -07".
func (q *QSO) asCaller(l Line, idx int64) (caller, bool) {
	f := strings.Fields(strings.ToUpper(l.Text))
	if len(f) < 3 || f[0] != q.My || f[1] == q.My {
		return caller{}, false
	}
	switch {
	case gridRe.MatchString(f[2]):
		return caller{call: f[1], grid: f[2], snr: l.SNR, hz: l.Hz, slot: idx, first: idx}, true
	case reportRe.MatchString(f[2]):
		return caller{call: f[1], rpt: f[2], snr: l.SNR, hz: l.Hz, slot: idx, first: idx}, true
	}
	return caller{}, false
}

// take handles one message addressed to us from the station of the running contact; it reports whether it was one the sequence was waiting for.
func (q *QSO) take(l Line) bool {
	f := strings.Fields(strings.ToUpper(l.Text))
	if len(f) < 3 || f[0] != q.My {
		return false
	}
	from, pay := f[1], f[2]
	if from != q.Peer {
		return false
	}
	isRpt := reportRe.MatchString(pay)
	isR := len(pay) == 4 && pay[0] == 'R' && reportRe.MatchString(pay[1:])
	switch q.St {
	case SentGrid:
		switch {
		case isRpt:
			q.PeerHz = l.Hz
			q.RptRcvd, q.RptSent = pay, fmtRpt(l.SNR)
			q.St, q.tries, q.next = SentRReport, 0, q.Peer+" "+q.My+" R"+q.RptSent
		case isR:
			q.PeerHz = l.Hz
			q.RptRcvd, q.RptSent = pay[1:], fmtRpt(l.SNR)
			q.markComplete()
			q.St, q.tries, q.next = SentRR73, 0, q.Peer+" "+q.My+" RR73"
		default:
			return false
		}
	case SentReport:
		switch {
		case isR:
			q.PeerHz = l.Hz
			q.RptRcvd = pay[1:]
			q.markComplete()
			q.St, q.tries, q.next = SentRR73, 0, q.Peer+" "+q.My+" RR73"
		case pay == "RR73" || pay == "RRR":
			q.markComplete()
			q.St, q.tries, q.next = Sent73, 0, q.Peer+" "+q.My+" 73"
		case pay == "73":
			q.markComplete()
			q.endContact("QSO beendet")
		default:
			return false
		}
	case SentRReport:
		switch pay {
		case "RR73", "RRR":
			q.markComplete()
			q.St, q.tries, q.next = Sent73, 0, q.Peer+" "+q.My+" 73"
		case "73":
			q.markComplete()
			q.endContact("QSO beendet")
		default:
			return false
		}
	case SentRR73:
		switch {
		case pay == "73":
			q.endContact("QSO beendet")
		case isR: // our RR73 did not arrive: send it again
			q.tries = 0
		default:
			return false
		}
	default:
		return false
	}
	return true
}
