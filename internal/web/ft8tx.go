package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"open890rc/internal/audio"
	"open890rc/internal/cat"
	"open890rc/internal/ft8dec"
	"open890rc/internal/ft8tx"
)

// FT8 transmit (Nutzer-Wunsch 2026-12-23, "FT8 senden einbauen, Funktionen aus
// open705 übernehmen"): a browser asks for a CQ or an answer to one, the
// server runs the contact (ft8tx.QSO), makes the audio (ft8tx.Synthesize),
// keys the radio (SetTX, same CAT command as a manual PTT) and feeds the
// audio straight into the existing TX audio UDP sender (txAudio.Sender --
// the same one the browser's own microphone streams through, see
// claimTXAudio in web.go) and takes part in the 15 s slots. The sender holds
// the transmit lock for the whole session (CQ or QSO), so nobody else keys
// the radio meanwhile (see the "setTX"/"setTune" gate in handleClientMessage).
//
// Timing in one own slot S (start of the slot, UTC multiple of 15 s): PTT at
// S+0.25, audio from S+0.5 (+ the delay of the settings) for 12.64 s, PTT off
// 0.15 s after the end. The answer of the other station comes in the next
// slot; its signal is over 13.2 s after the start, so the partial slot is
// decoded early around the known frequency (ft8dec.Decoder.QuickDecode,
// ported alongside ft8dec.Decoder.MarkTX) and the full decode of the slot
// (seconds later, from the regular decode path) only fills in what the early
// one missed.
const (
	ft8SlotSecs     = 15
	ft8PTTLead      = 250 * time.Millisecond
	ft8AudioStart   = 500 * time.Millisecond
	ft8PTTTail      = 150 * time.Millisecond
	ft8QuickAt      = 13700 * time.Millisecond
	ft8LogFile      = "open890rc-ft8.adi"
	ft8MinLeadSlots = 700 * time.Millisecond
)

// ft8TxSettings: set in the FT8 settings (long press on the FT8 key),
// admin-only, valid for everybody (same section of open890rc-config.json as
// the locator/callsign, see SetFT8TxSettingsStore in cmd/open890rc/main.go).
type ft8TxSettings struct {
	Level    float64 `json:"level"`    // peak level of the audio, 0.003 to 1 of full scale (-50 to 0 dB) -- goes through the TXSender's own mic-calibrated attenuation same as any other TX audio, see internal/audio/tx.go
	MaxTries int     `json:"maxTries"` // the same message at most so often without an answer (server-side default, a browser may send its own with the CQ/reply)
	CQMax    int     `json:"cqMax"`    // CQ calls without an answer (server-side default, same)
}

func defaultFt8TxSettings() ft8TxSettings {
	return ft8TxSettings{Level: 0.30, MaxTries: 5, CQMax: 10}
}

func (s *ft8TxSettings) clamp() {
	s.Level = math.Max(0.003, math.Min(1, s.Level))
	s.MaxTries = max(2, min(10, s.MaxTries))
	s.CQMax = max(1, min(60, s.CQMax))
}

type ft8TxSession struct {
	mu       sync.Mutex
	settings ft8TxSettings
	q        *ft8tx.QSO
	ownerID  uint64 // connection id of the browser that started the session, 0 = none
	call     string
	hz       int
	parity   int
	gen      uint64 // a session has a generation: a goroutine of an older one ends itself
	txing    bool
	reason   string      // why the last session ended
	recent   [][]float64 // audio frequencies of the signals in the last slots (for the free frequency)
	logged   int         // contacts logged since the server started
	comment  string      // the ADIF COMMENT of the contacts of the running session
}

func (s *Server) ft8TxGetSettings() ft8TxSettings {
	t := &s.ft8tx
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.settings
}

// SetFT8TxSettingsStore wires persistence for the admin-only TX settings
// (its own section of open890rc-config.json) -- same load-once/save-on-change
// pattern as SetFT8LocatorStore.
func (s *Server) SetFT8TxSettingsStore(load func() ([]byte, bool), save func([]byte) error) {
	set := defaultFt8TxSettings()
	if b, ok := load(); ok {
		var in ft8TxSettings
		if json.Unmarshal(b, &in) == nil {
			set = in
		}
	}
	set.clamp()
	t := &s.ft8tx
	t.mu.Lock()
	t.settings = set
	t.mu.Unlock()
	s.ft8TxSettingsSave = save
}

// SetFT8CallStore wires persistence for the own station's call sign, the
// global setting entered left of the locator in the FT8 settings overlay
// (Nutzer-Wunsch 2026-12-23: "Das Call soll man oben in den settings auch
// eingeben können") -- same pattern as SetFT8LocatorStore. Unlike open705
// (everybody logs in with their own call sign, so the login already is it),
// open890rc's logins are not call signs, so this is its own setting.
func (s *Server) SetFT8CallStore(load func() (string, bool), save func(string) error) {
	if call, ok := load(); ok {
		s.ft8Mu.Lock()
		s.ft8Call = strings.ToUpper(strings.TrimSpace(call))
		s.ft8Mu.Unlock()
	}
	s.ft8CallSave = save
}

func (s *Server) ft8CallGet() string {
	s.ft8Mu.Lock()
	defer s.ft8Mu.Unlock()
	return s.ft8Call
}

// ft8EffectiveCall is the call sign that applies to this HTTP request: a logged-in user's own
// login name (Nutzer-Wunsch 2026-12-27: "als Call für FT8 das angemeldete Rufzeichen aus dem
// Login des Users nutzen", ported from open705's identical login-is-the-callsign convention),
// or the server's stored fallback (ft8CallGet/handleFt8Call) for LAN clients, which never log
// in. editable reports whether the caller may still change the fallback themselves -- only
// true when there is no login to derive a call from.
func (s *Server) ft8EffectiveCall(r *http.Request) (call string, editable bool) {
	if u := strings.ToUpper(strings.TrimSpace(auth.sessionUser(r))); u != "" {
		return u, false
	}
	return s.ft8CallGet(), true
}

// ft8EffectiveCallForClient is ft8EffectiveCall for a WS client (ft8TxStart has no
// *http.Request, only the id captured at the WS upgrade, see Server.clientLogin).
func (s *Server) ft8EffectiveCallForClient(id uint64) string {
	if u := strings.ToUpper(strings.TrimSpace(s.clientLogin(id))); u != "" {
		return u
	}
	return s.ft8CallGet()
}

// handleFt8Tx: GET returns the FT8 transmit settings, call sign and locator
// (everybody logged in may read them, to show the settings window and the
// "CQ" button's state), POST changes the settings (admin only, see the route
// in New) or the call sign (handleFt8Call, its own endpoint: unlike the
// transmit settings a call sign is not something that risks a bad signal on
// the air, so any logged-in operator may set it, same as the locator).
func (s *Server) handleFt8Tx(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	t := &s.ft8tx
	if r.Method == http.MethodPost {
		var in ft8TxSettings
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil {
			http.Error(w, "ungültige Daten", http.StatusBadRequest)
			return
		}
		in.clamp()
		t.mu.Lock()
		t.settings = in
		t.mu.Unlock()
		if s.ft8TxSettingsSave != nil {
			if b, err := json.Marshal(in); err == nil {
				if err := s.ft8TxSettingsSave(b); err != nil {
					log.Printf("web: saving FT8 TX settings: %v", err)
				}
			}
		}
		s.ft8TxPush()
	}
	loc := ""
	if s.ft8 != nil {
		loc = s.ft8.Locator()
	}
	ctyCustom, ctyDate := false, ""
	if s.ft8CtyStatus != nil {
		ctyCustom, ctyDate = s.ft8CtyStatus()
	}
	call, callEditable := s.ft8EffectiveCall(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"settings": s.ft8TxGetSettings(), "locator": loc, "call": call, "callEditable": callEditable, "logged": s.ft8LogCount(),
		"defaultComment": s.ft8DefaultComment(), "ctyCustom": ctyCustom, "ctyDate": ctyDate,
	})
}

// handleFt8Call: POST {call} sets the fallback station call sign used for LAN clients/no login
// (any such client, not just an admin -- see handleFt8Tx's own comment). A logged-in user's own
// call comes from their login instead (ft8EffectiveCall, Nutzer-Wunsch 2026-12-27) and is not
// theirs to override here -- the settings window already shows the field disabled for them, this
// is the server-side half of that.
func (s *Server) handleFt8Call(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, editable := s.ft8EffectiveCall(r); !editable {
		http.Error(w, "das Rufzeichen kommt aus dem Login", http.StatusForbidden)
		return
	}
	var req struct {
		Call string `json:"call"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req) != nil {
		http.Error(w, "ungültige Daten", http.StatusBadRequest)
		return
	}
	call := strings.ToUpper(strings.TrimSpace(req.Call))
	if call != "" {
		if _, _, err := ft8tx.Tones("CQ " + call + " AA00"); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Das Rufzeichen " + call + " lässt sich in FT8 nicht senden."})
			return
		}
	}
	s.ft8Mu.Lock()
	s.ft8Call = call
	s.ft8Mu.Unlock()
	if s.ft8CallSave != nil {
		if err := s.ft8CallSave(call); err != nil {
			log.Printf("web: saving FT8 call sign: %v", err)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func slotIdxOf(t time.Time) int64     { return t.Unix() / ft8SlotSecs }
func slotStartOf(idx int64) time.Time { return time.Unix(idx*ft8SlotSecs, 0) }

// nextOwnSlot is the index of the next slot with this parity that starts at least lead from now.
func nextOwnSlot(now time.Time, parity int, lead time.Duration) int64 {
	for idx := slotIdxOf(now) + 1; ; idx++ {
		if int(idx%2) == parity && slotStartOf(idx).Sub(now) >= lead {
			return idx
		}
	}
}

// freePick chooses the audio frequency: the middle of the widest gap between the signals of the last slots (every signal needs about 50 Hz).
func freePick(recent [][]float64) int {
	const lo, hi = 400.0, 2600.0
	var occ []float64
	for _, sl := range recent {
		occ = append(occ, sl...)
	}
	if len(occ) == 0 {
		return 1500
	}
	best, bestD := 1500.0, -1.0
	for f := lo; f <= hi; f += 10 {
		d := 1e9
		for _, o := range occ {
			dd := math.Abs(f - o)
			if dd < d {
				d = dd
			}
		}
		if d > bestD {
			best, bestD = f, d
		}
	}
	return int(best)
}

// ft8TxActive reports whether a CQ or contact is currently running, for the
// "setTX"/"setTune" gate in handleClientMessage (a manual PTT must not cut
// into a running FT8 session, same reasoning as the existing txOwner lock
// for the microphone).
func (s *Server) ft8TxActive() bool {
	t := &s.ft8tx
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.q != nil && t.q.Active()
}

// ft8TxMsg is the state for the browsers.
func (s *Server) ft8TxMsg() []byte {
	t := &s.ft8tx
	t.mu.Lock()
	m := map[string]any{"type": "ft8tx", "active": false, "txing": false, "reason": t.reason, "logged": t.logged}
	if t.q != nil && t.q.Active() {
		msg, _ := t.q.Message()
		m["active"], m["txing"] = true, t.txing
		m["state"], m["msg"], m["peer"] = t.q.St.String(), msg, t.q.Peer
		m["call"], m["hz"], m["parity"] = t.call, t.hz, t.parity
		m["notice"], m["noticeSeq"] = t.q.Notice, t.q.NoticeSeq
		m["cqDone"], m["cqMax"], m["tries"], m["maxTries"] = t.q.CQMax-t.q.CQLeft(), t.q.CQMax, t.q.Tries(), t.q.TryLimit()
		m["ownerId"] = t.ownerID
	}
	ownerID := t.ownerID
	if t.q != nil && t.q.Peer != "" {
		m["peer"] = t.q.Peer
	}
	t.mu.Unlock()
	if ownerID != 0 {
		if label, ok := s.chatClientName(ownerID); ok {
			m["owner"] = label
		}
	}
	b, _ := json.Marshal(m)
	return b
}

func (s *Server) ft8TxPush() { s.hub.Broadcast(s.ft8TxMsg()) }

func ft8TxFailPayload(text string) []byte {
	b, _ := json.Marshal(map[string]any{"type": "ft8txError", "text": text})
	return b
}

// ft8TxStart begins a session for the client id: kind "cq" or "reply".
func (s *Server) ft8TxStart(id uint64, errCh chan<- []byte, kind string, m clientMessage) {
	t := &s.ft8tx
	set := s.ft8TxGetSettings()
	call := s.ft8EffectiveCallForClient(id)
	loc := ""
	if s.ft8 != nil {
		loc = strings.ToUpper(strings.TrimSpace(s.ft8.Locator()))
	}
	radioTX, _, ampTX := s.state.TXFlags()
	switch {
	case !s.ft8Enabled():
		errCh <- ft8TxFailPayload("Der FT8-Decoder läuft nicht.")
		return
	case call == "":
		errCh <- ft8TxFailPayload("Kein Rufzeichen: in den FT8-Einstellungen eintragen.")
		return
	case len(loc) < 4:
		errCh <- ft8TxFailPayload("Kein Locator: in den FT8-Einstellungen eintragen.")
		return
	case !s.state.Connected():
		errCh <- ft8TxFailPayload("Keine Verbindung zum Radio.")
		return
	case radioTX || ampTX || s.state.Tuner().TuningActive:
		errCh <- ft8TxFailPayload("Das Radio sendet oder tunt gerade.")
		return
	}
	loc = loc[:4]
	if _, _, err := ft8tx.Tones("CQ " + call + " " + loc); err != nil {
		errCh <- ft8TxFailPayload("Das Rufzeichen " + call + " lässt sich in FT8 nicht senden.")
		return
	}
	sender := s.txAudio.Sender()
	if sender == nil {
		errCh <- ft8TxFailPayload("Kein TX-Audio-Sender verfügbar.")
		return
	}
	q := ft8tx.New(call, loc)
	t.mu.Lock()
	q.MaxTries, q.CQMax = set.MaxTries, set.CQMax
	if m.Tries > 0 {
		q.MaxTries = max(2, min(10, m.Tries))
	}
	if m.CqMax > 0 {
		q.CQMax = max(1, min(60, m.CqMax))
	}
	q.FirstFirst = m.Order == "first"
	if t.q != nil && t.q.Active() && t.ownerID != id {
		owner := t.ownerID
		t.mu.Unlock()
		label, _ := s.chatClientName(owner)
		if label == "" {
			label = "ein anderer Client"
		}
		errCh <- ft8TxFailPayload(label + " sendet.")
		return
	}
	// The browser's own chosen TX frequency (ft8wf.js's little waterfall) wins over the
	// server's own free-gap pick when it sent one in range (Nutzer-Wunsch 2026-12-27, ported
	// from open705) -- the same 200-2850 Hz range ft8wf.js itself clamps to.
	hz := freePick(t.recent)
	if m.TxHz >= ft8WfLo && m.TxHz <= 2850 {
		hz = m.TxHz
	}
	var parity int
	if kind == "reply" {
		peer := strings.ToUpper(strings.TrimSpace(m.Call))
		if peer == "" || peer == call {
			t.mu.Unlock()
			errCh <- ft8TxFailPayload("Ungültiges Gegenüber.")
			return
		}
		q.Answer(peer, strings.ToUpper(m.Grid), float64(m.AudioHz))
		parity = int((m.Slot + 1) % 2)
	} else {
		q.CQ()
		switch m.CQSlot {
		case "even":
			parity = 0 // slots :00 and :30
		case "odd":
			parity = 1 // slots :15 and :45
		default:
			parity = int((slotIdxOf(time.Now()) + 1) % 2) // CQ goes in the next slot, whichever parity it has
		}
	}
	t.gen++
	gen := t.gen
	t.q, t.ownerID, t.call, t.hz, t.parity, t.reason = q, id, call, hz, parity, ""
	t.comment = adifText(m.Comment)
	if t.comment == "" {
		t.comment = s.ft8DefaultComment()
	}
	t.mu.Unlock()
	s.ft8TxPush()
	go s.ft8TxLoop(gen, sender)
}

// ft8TxHalt stops the session (the sender or an admin).
func (s *Server) ft8TxHalt(id uint64, admin bool, reason string) {
	t := &s.ft8tx
	t.mu.Lock()
	if t.q == nil || !t.q.Active() || (t.ownerID != id && !admin) {
		t.mu.Unlock()
		return
	}
	t.q.Stop(reason)
	t.mu.Unlock()
	s.ft8TxEnd(0)
}

// ft8TxClientGone ends the session of a browser that disconnected.
func (s *Server) ft8TxClientGone(id uint64) {
	t := &s.ft8tx
	t.mu.Lock()
	mine := t.ownerID == id && t.q != nil && t.q.Active()
	if mine {
		t.q.Stop("Verbindung des Senders verloren")
	}
	t.mu.Unlock()
	if mine {
		s.ft8TxEnd(0)
	}
}

// ft8TxEnd closes the session: the generation moves on (the sending goroutine
// stops and releases the key). gen 0 = whatever session is running.
func (s *Server) ft8TxEnd(gen uint64) {
	t := &s.ft8tx
	t.mu.Lock()
	if gen != 0 && t.gen != gen {
		t.mu.Unlock()
		return
	}
	t.gen++
	if t.q != nil {
		t.reason = t.q.Reason
	}
	t.ownerID = 0
	t.mu.Unlock()
	s.ft8TxPush()
}

// ft8TxSleep waits until at and reports whether the session of this generation goes on.
func (s *Server) ft8TxSleep(gen uint64, at time.Time) bool {
	t := &s.ft8tx
	for {
		d := time.Until(at)
		if d <= 0 {
			break
		}
		if d > 100*time.Millisecond {
			d = 100 * time.Millisecond
		}
		time.Sleep(d)
		t.mu.Lock()
		cur := t.gen
		t.mu.Unlock()
		if cur != gen {
			return false
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.gen == gen
}

func (s *Server) ft8TxLoop(gen uint64, sender *audio.TXSender) {
	t := &s.ft8tx
	for {
		t.mu.Lock()
		if t.gen != gen {
			t.mu.Unlock()
			return
		}
		parity := t.parity
		t.mu.Unlock()
		idx := nextOwnSlot(time.Now(), parity, ft8MinLeadSlots)
		start := slotStartOf(idx)
		if !s.ft8TxSleep(gen, start.Add(ft8PTTLead)) {
			return
		}
		t.mu.Lock()
		msg, ok := t.q.Message()
		hz, set := t.hz, t.settings
		t.mu.Unlock()
		switch {
		case !ok:
			s.ft8TxEnd(gen)
			return
		case !s.state.Connected():
			s.ft8TxStop(gen, "Verbindung zum Radio verloren")
			return
		case !s.ft8Enabled():
			s.ft8TxStop(gen, "Der FT8-Decoder wurde ausgeschaltet")
			return
		case s.controls.SetTX == nil:
			s.ft8TxStop(gen, "Senden nicht möglich")
			return
		}
		tones, canon, err := ft8tx.Tones(msg)
		if err != nil {
			s.ft8TxStop(gen, err.Error())
			return
		}
		audioSamples := ft8tx.Synthesize(tones, float64(hz), 16000, set.Level)
		s.ft8.MarkTX(idx)
		s.pushFT8TXLine(start, hz, canon)
		t.mu.Lock()
		t.txing = true
		t.mu.Unlock()
		s.ft8TxPush()
		if err := s.controls.SetTX(true); err != nil {
			log.Printf("web: ft8tx: SetTX(true): %v", err)
		}
		aborted := !s.ft8TxSleep(gen, start.Add(ft8AudioStart))
		if !aborted {
			t0 := time.Now()
			// Timing/send-error diagnostics (Nutzer-Report 2026-12-23: audible click/dropout
			// during FT8 TX, also visible in the waterfall) ran here briefly to rule out the
			// Pi's own pacing loop and UDP sends as the cause -- two real test transmissions
			// came back completely clean (no late frames, no send errors), so the cause sits
			// further downstream (network path to the radio, the radio itself, or the
			// receiving station) and the diagnostic was removed again per Nutzer-Wunsch.
			for i := 0; i+audio.TXFrameSamples <= len(audioSamples) && !aborted; i += audio.TXFrameSamples {
				_ = sender.Send(audioSamples[i : i+audio.TXFrameSamples])
				if d := time.Until(t0.Add(time.Duration(i/audio.TXFrameSamples+1) * 20 * time.Millisecond)); d > 0 {
					time.Sleep(d)
				}
				t.mu.Lock()
				aborted = t.gen != gen
				t.mu.Unlock()
			}
		}
		if !aborted {
			time.Sleep(ft8PTTTail)
		}
		if err := s.controls.SetTX(false); err != nil {
			log.Printf("web: ft8tx: SetTX(false): %v", err)
		}
		t.mu.Lock()
		t.txing = false
		if aborted || t.gen != gen {
			t.mu.Unlock()
			s.ft8TxPush()
			return
		}
		t.q.Transmitted()
		active := t.q.Active()
		done, my, myGrid, myHz, ownerID, comment := t.q.TakeDone(), t.call, t.q.Grid, t.hz, t.ownerID, t.comment
		t.mu.Unlock()
		s.ft8TxLogContacts(ownerID, my, myGrid, myHz, comment, done)
		s.ft8TxPush()
		if !active {
			s.ft8TxEnd(gen)
			return
		}
		go s.ft8TxQuick(gen, idx+1)
	}
}

// pushFT8TXLine puts the message we transmit into the list of every browser
// (and into the history for those that come later) -- same wire shape as a
// normally decoded slot (pushFT8 in ft8.go), just with the one TX line.
func (s *Server) pushFT8TXLine(start time.Time, hz int, text string) {
	s.pushFT8(ft8dec.Slot{Time: start.UTC(), Lines: []ft8dec.Line{{Hz: float64(hz), Text: text, TX: true}}})
}

// ft8TxStop ends the session with a reason of our own.
func (s *Server) ft8TxStop(gen uint64, reason string) {
	t := &s.ft8tx
	t.mu.Lock()
	if t.gen == gen && t.q != nil {
		t.q.Stop(reason)
	}
	t.mu.Unlock()
	s.ft8TxEnd(gen)
}

// ft8TxQuick decodes the other station's slot idx early (the signal is over 13.2 s after the start of the slot) around its frequency.
func (s *Server) ft8TxQuick(gen uint64, idx int64) {
	t := &s.ft8tx
	if !s.ft8TxSleep(gen, slotStartOf(idx).Add(ft8QuickAt)) {
		return
	}
	t.mu.Lock()
	center, span := t.q.PeerHz, 60.0
	if center == 0 {
		center, span = float64(t.hz), 160
	}
	t.mu.Unlock()
	qi, lines := s.ft8.QuickDecode(center, span)
	if qi != idx || len(lines) == 0 {
		return
	}
	s.ft8TxFeed(gen, idx, lines)
}

func toTxLines(lines []ft8dec.Line) []ft8tx.Line {
	out := make([]ft8tx.Line, 0, len(lines))
	for _, l := range lines {
		out = append(out, ft8tx.Line{SNR: l.SNR, Hz: l.Hz, Text: l.Text})
	}
	return out
}

func (s *Server) ft8TxFeed(gen uint64, idx int64, lines []ft8dec.Line) {
	t := &s.ft8tx
	t.mu.Lock()
	if t.gen != gen || t.q == nil {
		t.mu.Unlock()
		return
	}
	t.q.OnSlot(idx, toTxLines(lines))
	done, my, myGrid, myHz, ownerID, comment := t.q.TakeDone(), t.call, t.q.Grid, t.hz, t.ownerID, t.comment
	t.mu.Unlock()
	s.ft8TxLogContacts(ownerID, my, myGrid, myHz, comment, done)
	s.ft8TxPush()
}

// ft8TxLogContacts writes the finished contacts of the session into the log
// and tells every browser (a broadcast with the owner's connection id, same
// pattern as ft8TxMsg's own "ownerId" field: only the owning browser's own
// ft8tx.js reacts to it -- marks the station as worked and plays the sound --
// there is no per-client unicast in this server, only the shared hub).
func (s *Server) ft8TxLogContacts(ownerID uint64, my, myGrid string, hz int, comment string, done []ft8tx.Contact) {
	for _, c := range done {
		grid := c.Grid
		if grid == "" && s.ft8 != nil { // the other station answered with a report: the locator it was heard with (the decoder window shows it) goes into the log
			grid = s.ft8.GridOf(c.Call)
		}
		s.ft8LogAppend(ft8LogRec{Call: c.Call, Grid: grid, Sent: c.RptSent, Rcvd: c.RptRcvd, My: my, MyGrid: myGrid, Hz: hz, Comment: comment})
		b, err := json.Marshal(map[string]any{"type": "ft8worked", "call": c.Call, "ownerId": ownerID})
		if err == nil {
			s.hub.Broadcast(b)
		}
	}
}

// ft8TxOnSlot gets every decoded slot: remembers where the signals are (for the free frequency) and, in a session, feeds the QSO with the
// slots of the other station (the ones the early decode missed). Wired alongside pushFT8 as the FT8 decoder's OnSlot callback.
func (s *Server) ft8TxOnSlot(sl ft8dec.Slot) {
	t := &s.ft8tx
	idx := slotIdxOf(sl.Time)
	hzs := make([]float64, 0, len(sl.Lines))
	for _, l := range sl.Lines {
		hzs = append(hzs, l.Hz)
	}
	t.mu.Lock()
	t.recent = append(t.recent, hzs)
	if len(t.recent) > 4 {
		t.recent = t.recent[len(t.recent)-4:]
	}
	gen, mine := t.gen, t.q != nil && t.q.Active() && int(idx%2) != t.parity
	t.mu.Unlock()
	if mine {
		s.ft8TxFeed(gen, idx, sl.Lines)
	}
}

// ---- log of the completed contacts (ADIF)

type ft8LogRec struct {
	Call, Grid, Sent, Rcvd, My, MyGrid, Comment string
	Hz                                          int
}

var ft8LogMu sync.Mutex

func adifField(name, v string) string {
	if v == "" {
		return ""
	}
	return fmt.Sprintf("<%s:%d>%s ", name, len(v), v)
}

func (s *Server) ft8LogAppend(r ft8LogRec) {
	now := time.Now().UTC()
	mhz := ""
	snap := s.state.Snapshot()
	dial := snap.VFOAHz
	if s.state.ActiveVFO() == cat.VFOB {
		dial = snap.VFOBHz
	}
	if dial > 0 {
		mhz = strconv.FormatFloat((float64(dial)+float64(r.Hz))/1e6, 'f', 6, 64)
	}
	line := adifField("CALL", r.Call) + adifField("GRIDSQUARE", r.Grid) + adifField("MODE", "FT8") + adifField("FREQ", mhz) +
		adifField("RST_SENT", r.Sent) + adifField("RST_RCVD", r.Rcvd) + adifField("QSO_DATE", now.Format("20060102")) +
		adifField("TIME_ON", now.Format("150405")) + adifField("STATION_CALLSIGN", r.My) + adifField("MY_GRIDSQUARE", r.MyGrid) +
		adifField("OPERATOR", r.My) + adifField("COMMENT", r.Comment) + "<EOR>\n"
	ft8LogMu.Lock()
	defer ft8LogMu.Unlock()
	f, err := os.OpenFile(ft8LogFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	if st, _ := f.Stat(); st != nil && st.Size() == 0 {
		f.WriteString("open890rc FT8 log\n<ADIF_VER:5>3.1.4 <PROGRAMID:8>open890rc <EOH>\n")
	}
	f.WriteString(line)
	s.ft8tx.mu.Lock()
	s.ft8tx.logged++
	s.ft8tx.mu.Unlock()
}

func (s *Server) ft8LogCount() int {
	b, err := os.ReadFile(ft8LogFile)
	if err != nil {
		return 0
	}
	return strings.Count(string(b), "<EOR>")
}

var adifOrder = []string{"CALL", "GRIDSQUARE", "MODE", "FREQ", "RST_SENT", "RST_RCVD", "QSO_DATE", "TIME_ON", "STATION_CALLSIGN", "MY_GRIDSQUARE", "OPERATOR", "COMMENT"}

// ft8LogDeleteForCall removes every ADIF record whose STATION_CALLSIGN matches call (case-
// insensitive), rewriting the log with the rest, and reports how many were removed. Nutzer-
// Wunsch 2026-12-23: "eine Möglichkeit die FT8 Logs zu löschen, aber nur die für den
// jeweiligen Call" -- callers pass the server's OWN currently configured call sign
// (handleFt8LogClear below), never one a client names, so a request can't be crafted to wipe
// another operator's history from a station that has used more than one call sign over time.
func ft8LogDeleteForCall(call string) (int, error) {
	call = strings.ToUpper(strings.TrimSpace(call))
	if call == "" {
		return 0, errors.New("kein Rufzeichen gesetzt")
	}
	ft8LogMu.Lock()
	defer ft8LogMu.Unlock()
	b, err := os.ReadFile(ft8LogFile)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	var kept []map[string]string
	removed := 0
	for _, rec := range adifRecords(string(b)) {
		if strings.ToUpper(rec["STATION_CALLSIGN"]) == call {
			removed++
			continue
		}
		kept = append(kept, rec)
	}
	if removed == 0 {
		return 0, nil
	}
	var sb strings.Builder
	sb.WriteString("open890rc FT8 log\n<ADIF_VER:5>3.1.4 <PROGRAMID:8>open890rc <EOH>\n")
	for _, rec := range kept {
		for _, k := range adifOrder {
			sb.WriteString(adifField(k, rec[k]))
		}
		sb.WriteString("<EOR>\n")
	}
	tmp := ft8LogFile + ".tmp"
	if err := os.WriteFile(tmp, []byte(sb.String()), 0o644); err != nil {
		return 0, err
	}
	return removed, os.Rename(tmp, ft8LogFile)
}

// handleFt8LogClear: POST deletes the log entries of the currently configured call sign (not
// the whole log, and never a call sign the client names -- see ft8LogDeleteForCall's own
// comment). Admin only.
func (s *Server) handleFt8LogClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	call, _ := s.ft8EffectiveCall(r)
	n, err := ft8LogDeleteForCall(call)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": n, "call": call})
}

// handleFt8Log sends the ADIF log of the effective call sign to every logged-in user
// (Nutzer-Wunsch 2026-12-23: "ADIF log herunterladen soll jeder Benutzer machen dürfen", then:
// "läd nur die qsos für das eingestellte call richtig?" -- it didn't yet, fixed here). Since
// 2026-12-27 open890rc, like open705, derives a logged-in user's own call from their login
// (ft8EffectiveCall) -- only a LAN client/no login still falls back to the stored global call.
func (s *Server) handleFt8Log(w http.ResponseWriter, r *http.Request) {
	call, _ := s.ft8EffectiveCall(r)
	var sb strings.Builder
	sb.WriteString("open890rc FT8 log\n<ADIF_VER:5>3.1.4 <PROGRAMID:8>open890rc <EOH>\n")
	if b, err := os.ReadFile(ft8LogFile); err == nil {
		for _, rec := range adifRecords(string(b)) {
			if call != "" && strings.ToUpper(rec["STATION_CALLSIGN"]) != call {
				continue
			}
			for _, k := range adifOrder {
				sb.WriteString(adifField(k, rec[k]))
			}
			sb.WriteString("<EOR>\n")
		}
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="open890rc-ft8.adi"`)
	w.Write([]byte(sb.String()))
}

// adifRecords reads the records of an ADIF text: the fields of every record by name (upper case).
func adifRecords(b string) []map[string]string {
	var out []map[string]string
	rec := map[string]string{}
	i := 0
	for i < len(b) {
		lt := strings.IndexByte(b[i:], '<')
		if lt < 0 {
			break
		}
		i += lt
		gt := strings.IndexByte(b[i:], '>')
		if gt < 0 {
			break
		}
		parts := strings.Split(b[i+1:i+gt], ":")
		i += gt + 1
		name := strings.ToUpper(parts[0])
		switch name {
		case "EOR":
			out = append(out, rec)
			rec = map[string]string{}
		case "EOH":
			rec = map[string]string{}
		default:
			if len(parts) >= 2 {
				if n, err := strconv.Atoi(parts[1]); err == nil && n > 0 && i+n <= len(b) {
					rec[name] = b[i : i+n]
					i += n
				}
			}
		}
	}
	return out
}

// handleFt8Worked returns every call sign logged so far, so a browser can mark worked stations in its list.
// handleFt8Worked returns the call signs worked under the currently
// configured call sign (not the whole log -- a station worked under a
// DIFFERENT call sign this station used before must not show as already
// worked for the one configured now, same scoping as handleFt8Log).
func (s *Server) handleFt8Worked(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	call, _ := s.ft8EffectiveCall(r)
	calls := []string{}
	if b, err := os.ReadFile(ft8LogFile); err == nil {
		seen := map[string]bool{}
		for _, rec := range adifRecords(string(b)) {
			if call != "" && strings.ToUpper(rec["STATION_CALLSIGN"]) != call {
				continue
			}
			if rec["CALL"] != "" && !seen[rec["CALL"]] {
				seen[rec["CALL"]] = true
				calls = append(calls, rec["CALL"])
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"calls": calls})
}

// handleFt8Contacts: the FT8 LOG window's own table, newest first -- country and km computed
// server-side (ft8dec.CallCountry/DistanceKm) since the plain ADIF record carries neither.
// Scoped to the effective call of the request (ft8EffectiveCall: a logged-in user's own login,
// else the stored fallback for LAN/no login), same convention as handleFt8Worked/handleFt8Log
// (Nutzer-Wunsch 2026-12-27, "ebenso das FT8 LOG overview ... wie in open705" -- there is still
// no separate "all users" CSV export admins get in open705, not asked for here).
func (s *Server) handleFt8Contacts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	type row struct {
		Date    string `json:"date"`
		Time    string `json:"time"`
		Call    string `json:"call"`
		Country string `json:"country"`
		Grid    string `json:"grid"`
		Km      int    `json:"km"`
		MHz     string `json:"mhz"`
		Sent    string `json:"sent"`
		Rcvd    string `json:"rcvd"`
	}
	call, _ := s.ft8EffectiveCall(r)
	rows := []row{}
	if b, err := os.ReadFile(ft8LogFile); err == nil && call != "" {
		recs := adifRecords(string(b))
		for i := len(recs) - 1; i >= 0; i-- {
			rec := recs[i]
			if strings.ToUpper(rec["STATION_CALLSIGN"]) != call {
				continue
			}
			x := row{Date: rec["QSO_DATE"], Time: rec["TIME_ON"], Call: rec["CALL"], Country: ft8dec.CallCountry(rec["CALL"]), Grid: rec["GRIDSQUARE"], MHz: rec["FREQ"], Sent: rec["RST_SENT"], Rcvd: rec["RST_RCVD"]}
			if km, ok := ft8dec.DistanceKm(rec["MY_GRIDSQUARE"], rec["GRIDSQUARE"]); ok {
				x.Km = km
			}
			rows = append(rows, x)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"call": call, "records": rows})
}

// ft8DefaultComment is the ADIF remark when the user has set none. First left
// empty (Nutzer-Wunsch 2026-12-23: "ADIF comment leer lassen"), then given a
// fixed text instead (Nutzer-Wunsch 2026-12-24: "remote via open890rc").
func (s *Server) ft8DefaultComment() string { return "remote via open890rc" }

var adifStrip = regexp.MustCompile(`[^\x20-\x7e]`)

// adifText makes a remark fit for an ADIF field: one line, plain ASCII (umlauts are written out), at most 100 characters.
func adifText(in string) string {
	in = strings.NewReplacer("\r", " ", "\n", " ", "\t", " ", "ä", "ae", "ö", "oe", "ü", "ue", "Ä", "Ae", "Ö", "Oe", "Ü", "Ue", "ß", "ss").Replace(in)
	out := strings.Join(strings.Fields(adifStrip.ReplaceAllString(in, "")), " ")
	if len(out) > 100 {
		out = strings.TrimSpace(out[:100])
	}
	return out
}
