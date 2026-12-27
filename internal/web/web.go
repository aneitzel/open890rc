// Package web serves the browser frontend and a WebSocket endpoint that
// streams radio state to it.
package web

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"go.bug.st/serial"

	"open890rc/internal/audio"
	"open890rc/internal/ft8dec"
	"open890rc/internal/hub"
	"open890rc/internal/state"
)

func init() {
	// The Home Screen web app manifest (static/manifest.webmanifest) would
	// otherwise be served as text/plain.
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
}

//go:embed static
var staticFiles embed.FS

var upgrader = websocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 1024,
	// This serves a LAN-only tool with no auth of its own yet, so any
	// origin on the network is accepted.
	CheckOrigin: func(r *http.Request) bool { return true },
}

// Controls are the radio-mutating actions a browser client can trigger.
type Controls struct {
	Connect              func(req ConnectRequest) error
	SetKnsAuto           func(enabled bool) error
	SetAutoOffMinutes    func(minutes int) error
	SetSWRProtectLimit   func(tenths int) error
	SetSWRProtectEnabled func(enabled bool) error
	RadioPower           func(on bool) error
	SetKnsMac            func(mac string) error
	SetFrequency         func(hz int) error
	SetMode              func(mode string) error
	SetBand              func(band string) error
	SetAGC               func(value string) error
	SetNR                func(value int) error
	SetATT               func(value int) error
	SetPRE               func(value int) error
	SetRIT               func(enabled bool) error
	RITStep              func(up bool) error
	RITClear             func() error
	SetXIT               func(enabled bool) error
	SetNB                func(which int, enabled bool) error
	SetRFGain            func(value int) error
	SetSquelch           func(value int) error
	SetBC                func(value int) error
	SetVFO               func(vfo string) error
	SetNRSetting         func(which, v int) error
	SetNBLevel           func(which, level int) error
	SetNBType            func(typeB bool) error
	SetNBDepth           func(v int) error
	SetNBWidth           func(v int) error
	SetNotch             func(on bool) error
	SetNotchWidth        func(w int) error
	SetNotchPos          func(pos int) error
	SetMaxPowerLimiter   func(on bool) error
	SetTXEQ              func(on bool) error
	SetTXEQEffect        func(effect int) error
	SetRXEQ              func(on bool) error
	SetRXEQEffect        func(effect int) error
	SetEQBands           func(tx bool, raw []int) error
	QueryEQBands         func(tx bool) error
	SetTXMonitor         func(on bool) error
	SetTXMonitorLevel    func(level int) error
	SetProc              func(enabled bool) error
	SetProcType          func(hard bool) error
	SetAnt               func(ant string) error
	SetRXAnt             func(enabled bool) error
	SetPower             func(value int) error
	SetMicGain           func(value int) error
	SetProcLevelIn       func(value int) error
	SetProcLevelOut      func(value int) error
	SetIFFilter          func(filter string) error
	SetTuner             func(enabled bool) error
	SetTune              func() error
	SetMeterMode         func(mode string) error
	SetCompBarWanted     func(enabled bool) error
	SetTX                func(transmitting bool) error
	SetAudioWidth        func(widthHz int) error
	SetShift             func(hz int) error
	SetJitterBuffer      func(ms int) error
	SetVoipInLevel       func(level int) error
	SetVoipOutLevel      func(level int) error
	SetAPF               func(on bool) error
	SetAPFShift          func(hz int) error
	SetAPFBandwidth      func(idx int) error
	SetSSBFilterMode     func(hiLoCut bool) error
	SetAPFGain           func(gain int) error
	SetLoCut             func(hz int) error
	SetHiCut             func(hz int) error
	SetScopeRate         func(rate string) error
	SetScopeSpan         func(hz int) error
	ResetRXAudio         func() error
	Disconnect           func() error
	// OnAllClientsGone is called once, clientIdleRestoreDelay after the last
	// connected /ws client disconnected, if the server is STILL clientless at
	// that point (a client reconnecting within the delay cancels it — see
	// Server.scheduleIdleRestore/cancelIdleRestore). The KNS connection itself
	// is not touched here, only whatever the caller wants reverted on it. nil
	// disables the whole feature (no timer is ever started).
	OnAllClientsGone func()
	// OnFirstClientConnected is called whenever the connected-client count
	// goes from 0 to 1 (Nutzer-Wunsch, 2026-10-14: remote-operation overrides
	// belong to "someone is actually using this remotely", not to the radio
	// connection existing at all — a server start/auto-connect with nobody
	// watching should leave the radio exactly as the local operator left it).
	// Unlike the old OnClientReturned this fires on EVERY such transition,
	// not only ones that follow an actual OnAllClientsGone — including the
	// very first client ever, even if OnAllClientsGone never ran this
	// process lifetime.
	OnFirstClientConnected func()
	// SPE Expert PA (serial). ConnectAmp with port "" disconnects.
	ConnectAmp      func(port string) error
	SetAmpAuto      func(port string, enabled bool) error
	SetAmpTxTimeout func(seconds int) error
	AmpPowerOn      func() error
	AmpPowerOff     func() error
	AmpToggleOper   func() error
	AmpCycleLevel   func() error
	AmpCycleAntenna func() error
	AmpResetError   func() error
	AmpTune         func() error
	// Which PA backend the "pa" settings tab should drive -- "spe" (SPE
	// Expert, serial, the above) or "rf2k" (RF-KIT RF2K-S, REST/LAN, below).
	SetAmpBackend func(backend string) error
	// RF-KIT RF2K-S PA over its REST API. ConnectRF2K with host "" disconnects.
	ConnectRF2K func(host string, port int) error
	SetRF2KAuto func(host string, port int, enabled bool) error
	// Elecraft KPA-500 PA over its serial port, a third backend alongside
	// SPE/RF2K above (same "backend" selector, see SetAmpBackend). ConnectKPA500
	// with port "" disconnects.
	ConnectKPA500 func(port string) error
	SetKPA500Auto func(port string, enabled bool) error
	// DX cluster spot feed (Server Settings, "DX" tab), one shared connection
	// for the whole server, like the PA backends above. ConnectDXCluster with
	// host "" disconnects.
	ConnectDXCluster func(host string, port int, callsign, password string) error
	SetDXClusterAuto func(host string, port int, callsign, password string, enabled bool) error
	// Voice message memory ("TX Messages", desktop only). SetVoiceMsgOverlay
	// turns the radio's Voice Message List display on/off (PB0) — everything
	// else refuses while it's off — and, on open, queries all six channels.
	SetVoiceMsgOverlay func(open bool) error
	VoiceMsgControl    func(channel, op int) error
	SetVoiceMsgRepeat  func(channel int, on bool) error
	SetVoiceMsgName    func(channel int, name string) error
	// SetVoiceMsgRecording starts/stops a recording on one channel via LM
	// only (LM<channel>2 start, LM<channel>0 stop, see cat.EncodeVoiceMsgRecordStart/Stop).
	// On start, sets the recording source (PB5) first — source is ignored on
	// stop (cat.VoiceMsgSourceMic/ACC2/USB/LAN).
	SetVoiceMsgRecording func(channel int, recording bool, source int) error
	// PrepareVoiceMsgRecording sends the source (PB5) and "ready" (LM<ch>1)
	// before the browser starts the mic and then calls SetVoiceMsgRecording.
	PrepareVoiceMsgRecording func(channel, source int) error
	// DeleteVoiceMsg erases a channel's recording (LM<channel>3 — a
	// different, per-channel command family than RE above, see
	// cat.EncodeVoiceMsgDelete's own comment).
	DeleteVoiceMsg func(channel int) error
	// SetAudioScope switches the radio's audio scope stream on/off (cat.EncodeAudioScope).
	SetAudioScope func(on bool) error
	// SetTXAttenDefault sets the persistent, global TX audio level (tenths
	// of a percent of full scale, "MIC PCM Scaling Faktor" in the UI) used
	// for every transmission by every connected browser, voice message
	// recording included - unlike the per-browser client-side Mic Gain
	// slider, this is a single server-wide value, saved across restarts.
	SetTXAttenDefault func(tenthsPercent int) error
	// QuickSendVoiceMsg sends a channel without the overlay having been
	// opened first (Nutzer-Wunsch 2026-10-28: short click on the TX MSG
	// button) — PB1 refuses while the Voice Message List display (PB0) is
	// off, so this turns it on first if needed, same as
	// SetVoiceMsgOverlay(true) but without that one's full channel re-query.
	QuickSendVoiceMsg func(channel int) error
	// Frequency marker list (FM1-FM4, see marker.go/cat/marker.go). AddMarker
	// registers hz (Set 2 -- the browser always sends an explicit frequency, Set
	// 1's "register the current rx frequency" is covered by the browser just
	// sending its own current frequency). DeleteMarker removes one list entry by
	// its 1-50 position (Set 2), DeleteAllMarkers clears the whole list (Set 1).
	// RefreshMarkers re-reads the whole list (FM2 + FM3 x N) and broadcasts it,
	// used after every add/delete and on demand (e.g. opening the settings
	// overlay).
	AddMarker        func(hz int) error
	DeleteMarker     func(num int) error
	DeleteAllMarkers func() error
	RefreshMarkers   func() error
}

// ConnectRequest is what a browser client's setup dialog supplies to (re)dial
// a physical radio.
type ConnectRequest struct {
	Host     string
	Port     int
	VoipPort int
	User     string
	Pass     string
	Admin    bool
	Timeout  time.Duration // optional: TCP connect timeout (0 = default); login gets a longer one then; never set by browsers
	Auto     bool          // "KNS auto connect": remember these settings and reconnect on server start
}

// AudioHubs are the fan-out hubs for each audio delivery mode a browser
// client can request from /audio-ws. Opus is nil if it isn't available.
type AudioHubs struct {
	PCM  *hub.Hub
	Opus *hub.Hub
}

// TXAudio provides what /audio-tx-ws needs to relay the browser's mic audio
// to the radio: the currently active UDP sender (nil if no radio is
// connected — swapped out by the caller on reconnect, possibly to a
// different host), a constructor for a fresh Opus decoder per connection
// (decoder state isn't safe to share across connections), and Relay, which
// echoes the same mic audio (pre-attenuation, i.e. at normal RX-ish volume,
// not the radio's own quiet mic-line level) into the RX audio hubs so every
// other connected client hears the transmitting client speak — the link is
// simplex, so there's no real RX audio to talk over while someone sends
// anyway (Nutzer-Wunsch, 2026-10-14). nil disables the relay.
type TXAudio struct {
	Sender     func() *audio.TXSender
	NewDecoder func() (*audio.OpusDecoder, error)
	Relay      func(pcmLE []byte)
}

// Server serves the static frontend and the /ws state stream.
type Server struct {
	hub       *hub.Hub
	state     *state.State
	controls  Controls
	audio     AudioHubs
	txAudio   TXAudio
	waterfall *hub.Hub
	// audioScope streams the radio's audio scope lines (nil until SetAudioScopeHub); scopeWanted
	// records which /ws clients currently show the scope, so the radio only sends it while someone does.
	audioScope   *hub.Hub
	scopeWantedM sync.Mutex
	scopeWanted  map[uint64]bool

	clientsMu sync.Mutex
	clients   map[uint64]*clientInfo // connected /ws clients, by connection id

	chatMu       sync.Mutex // chat.go
	chatLog      []chatEntry
	chatSeq      uint64
	chatLastPost map[uint64]time.Time // by client id
	chatLastJoin map[string]time.Time // by chat name
	chatStore    *chatStore           // nil = history only in memory
	chatDirty    bool                 // changed since the last write
	chatTimer    *time.Timer          // pending write

	idleMu    sync.Mutex
	idleTimer *time.Timer // pending OnAllClientsGone call, nil if none scheduled

	txOwnerMu   sync.Mutex
	txOwner     *websocket.Conn // TX audio socket currently feeding the sender
	txOwnerLast time.Time

	ft8            *ft8dec.Decoder // ft8.go; nil-safe (FT8Feed/ft8Enabled check)
	ft8Mu          sync.Mutex
	ft8Hist        []ft8dec.Slot      // slots decoded since the decoder was last switched on, for a browser that joins later
	ft8Saved       *ft8SavedState     // frequency/mode from before the FT8 button, for ft8RestoreRadioMode; nil = nothing to restore
	ft8LocatorSave func(string) error // persists the own-station locator (SetFT8LocatorStore), nil before it's wired
	ft8CtySave     func([]byte) error // persists an uploaded country DB (SetFT8CtyStore), nil before it's wired
	ft8CtyStatus   func() (custom bool, date string) // whether the embedded default or an uploaded cty.dat is in effect, and since when ("DD.MM.YYYY", SetFT8CtyStatus), nil before it's wired
	ft8Call        string             // own station's call sign for FT8 TX (ft8tx.go), guarded by ft8Mu like the rest of this group
	ft8CallSave    func(string) error // persists ft8Call (SetFT8CallStore), nil before it's wired

	ft8tx             ft8TxSession       // FT8 transmit: the running CQ or contact (ft8tx.go)
	ft8TxSettingsSave func([]byte) error // persists ft8tx.settings (SetFT8TxSettingsStore), nil before it's wired
	ft8wf             ft8WfState         // the little waterfall for choosing the TX frequency (ft8wf.go)

	dxMu        sync.Mutex // dxspot.go: guards dxLog/dxSeq
	dxLog       []dxSpotEntry
	dxSeq       uint64
	dxStore     *dxSpotStore // nil = backlog only in memory, gone on restart
	dxDirty     bool         // changed since the last write
	dxTimer     *time.Timer  // pending write
	dxConnMu    sync.Mutex   // guards the connection-state mirror below
	dxConnected bool
	dxHost      string
	dxPort      int
	dxCallsign  string
	dxAuto      bool
	dxLastErr   string

	markers markerState // marker.go
}

// clientIdleRestoreDelay is the grace period after the last /ws client
// disconnects before Controls.OnAllClientsGone fires (Nutzer-Wunsch,
// 2026-10-14: the Pi stays connected to the radio nearly around the clock —
// a normal page reload or a flaky connection briefly dropping to zero
// clients must not immediately revert PROC/MIC input/TX-EQ, only a genuinely
// empty shack for a while should).
const clientIdleRestoreDelay = 15 * time.Second

// scheduleIdleRestore (re)starts the idle timer; called with the clients map
// already confirmed empty. A client reconnecting before it fires cancels it
// via cancelIdleRestore, so flapping around the zero-client boundary (a
// reload, a brief network blip) never reaches the radio.
func (s *Server) scheduleIdleRestore() {
	if s.controls.OnAllClientsGone == nil {
		return
	}
	s.idleMu.Lock()
	defer s.idleMu.Unlock()
	if s.idleTimer != nil {
		s.idleTimer.Stop()
	}
	s.idleTimer = time.AfterFunc(clientIdleRestoreDelay, func() {
		s.clientsMu.Lock()
		stillEmpty := len(s.clients) == 0
		s.clientsMu.Unlock()
		if !stillEmpty {
			return // a client slipped back in right as the timer fired
		}
		s.idleMu.Lock()
		s.idleTimer = nil
		s.idleMu.Unlock()
		s.controls.OnAllClientsGone()
	})
}

// cancelIdleRestore stops a pending timer (if any) — called on every client
// add, not just ones following an actual OnAllClientsGone (see addClient,
// which separately calls OnFirstClientConnected for the 0->1 transition).
func (s *Server) cancelIdleRestore() {
	s.idleMu.Lock()
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	s.idleMu.Unlock()
}

// claimTXAudio lets one TX audio socket at a time feed the radio: a second
// client's audio would interleave with the speaker's. The owner changes only
// after it has been silent for a moment.
func (s *Server) claimTXAudio(c *websocket.Conn) bool {
	s.txOwnerMu.Lock()
	defer s.txOwnerMu.Unlock()
	now := time.Now()
	if s.txOwner == nil || s.txOwner == c || now.Sub(s.txOwnerLast) > 500*time.Millisecond {
		s.txOwner = c
		s.txOwnerLast = now
		return true
	}
	return false
}

func (s *Server) releaseTXAudio(c *websocket.Conn) {
	s.txOwnerMu.Lock()
	if s.txOwner == c {
		s.txOwner = nil
	}
	s.txOwnerMu.Unlock()
}

// TXAudioActive reports whether a browser's mic audio is actively being
// relayed to the radio right now (claimTXAudio has an owner that sent
// something within the last 500ms, the same window claimTXAudio itself uses
// to let a new owner take over). Used by onPCM (main.go) to tell a real PTT
// transmission — where suppressing the radio's own LAN audio is correct,
// the mic relay is the only real-time RX-audio-hub source left, see that
// function's own comment — apart from a TX Message send (PB1<ch>5/RE1,
// Nutzer-Report 2026-10-29): nothing feeds the mic relay there at all, so
// blanket-suppressing during every TX left listeners hearing nothing while
// the radio played/sent a voice message, even though its own LAN audio
// output keeps carrying it the whole time.
func (s *Server) TXAudioActive() bool {
	s.txOwnerMu.Lock()
	defer s.txOwnerMu.Unlock()
	return s.txOwner != nil && time.Since(s.txOwnerLast) <= 500*time.Millisecond
}

// New creates a Server backed by the given hub, state, controls, audio hubs,
// and waterfall (band scope) hub.
func New(h *hub.Hub, st *state.State, controls Controls, audioHubs AudioHubs, txAudio TXAudio, waterfall *hub.Hub) *Server {
	s := &Server{hub: h, state: st, controls: controls, audio: audioHubs, txAudio: txAudio, waterfall: waterfall, clients: map[uint64]*clientInfo{}, ft8: ft8dec.New()}
	s.ft8tx.settings = defaultFt8TxSettings()
	s.ft8.OnSlot = func(sl ft8dec.Slot) {
		s.pushFT8(sl)
		s.ft8TxOnSlot(sl)
	}
	return s
}

// SetAudioScopeHub wires the hub the audio scope lines (cat.ParseAudioScopeLine) are
// broadcast on; /audioscope-ws streams it.
func (s *Server) SetAudioScopeHub(h *hub.Hub) { s.audioScope = h }

// setClientAudioScope records that a client does or does not show the audio scope and
// tells the radio to start/stop the stream when the "anyone wants it" state changes.
func (s *Server) setClientAudioScope(id uint64, on bool) {
	s.scopeWantedM.Lock()
	if s.scopeWanted == nil {
		s.scopeWanted = map[uint64]bool{}
	}
	before := len(s.scopeWanted) > 0
	if on {
		s.scopeWanted[id] = true
	} else {
		delete(s.scopeWanted, id)
	}
	after := len(s.scopeWanted) > 0
	s.scopeWantedM.Unlock()
	if before != after && s.controls.SetAudioScope != nil {
		if err := s.controls.SetAudioScope(after); err != nil {
			log.Printf("web: switching the audio scope: %v", err)
		}
	}
}

// clientMessage is the JSON shape browser clients send over the WebSocket.
type clientMessage struct {
	Type       string  `json:"type"`
	Hz         int     `json:"hz"`
	Mode       string  `json:"mode"`
	Band       string  `json:"band"`
	AGC        string  `json:"agc"`
	Value      int     `json:"value"`
	Which      int     `json:"which"`
	Enabled    bool    `json:"enabled"`
	Ant        string  `json:"ant"`
	Host       string  `json:"host"`
	Port       int     `json:"port"`
	VoipPort   int     `json:"voipPort"`
	User       string  `json:"user"`
	Pass       string  `json:"pass"`
	Admin      bool    `json:"admin"`
	Auto       bool    `json:"auto"`
	T          float64 `json:"t"`
	Mac        string  `json:"mac"`
	Filter     string  `json:"filter"`
	Rate       string  `json:"rate"`
	SerialPort string  `json:"serialPort"`
	Before     float64 `json:"before"`  // rxTrim: backlog before the cut, seconds
	After      float64 `json:"after"`   // rxTrim: backlog after the cut, seconds
	N          int     `json:"n"`       // rxTrim: how many cuts this page has made so far
	Values     []int   `json:"values"`  // setTxEqBands/setRxEqBands: 18 raw band values
	Text       string  `json:"text"`    // chat: the message
	Seq        uint64  `json:"seq"`     // chatDelete: the line to remove
	Codec      string  `json:"codec"`   // audioCodec: "pcm"/"opus" while RX audio plays, "" once stopped
	Channel    int     `json:"channel"` // voiceMsgControl/setVoiceMsgRepeat/setVoiceMsgName: 1-6
	Name       string  `json:"name"`    // setVoiceMsgName: the new channel name, up to 30 characters
	Backend    string  `json:"backend"` // setAmpBackend: "spe" or "rf2k"
	Call       string  `json:"call"`    // ft8Reply: the call sign to answer
	Grid       string  `json:"grid"`    // ft8Reply: the locator the CQ carried (may be empty, a report was sent instead)
	AudioHz    int     `json:"audioHz"` // ft8Reply: the audio frequency (Hz, within the passband) of the CQ answered -- ft8tx.go, not Hz (the radio's own frequency)
	Slot       int64   `json:"slot"`    // ft8Reply: the slot index (unix seconds / 15) the CQ was heard in
	Tries      int     `json:"tries"`   // ft8Cq/ft8Reply: repeats before giving up without an answer (this browser's own choice)
	CqMax      int     `json:"cqMax"`   // ft8Cq: CQ calls before giving up
	Order      string  `json:"order"`   // ft8Cq: "first" = whoever called first goes first, else the strongest signal
	Comment    string  `json:"comment"` // ft8Cq/ft8Reply: ADIF COMMENT for the contacts of this session ("" = the configured default)
	CQSlot     string  `json:"cqSlot"`  // ft8Cq: "even"/"odd" fixes which half of the minute the CQ goes out in, else the next slot of either parity (ported from open705, Nutzer-Wunsch 2026-12-27)
	TxHz       int     `json:"txHz"`    // ft8Cq/ft8Reply: the browser's own chosen TX audio frequency (ft8wf.js's little waterfall), 0 = let the server pick the widest free gap
}

// rxTrimTotal counts the browser-side RX audio buffer cuts reported by all
// clients since the server started (see the "rxTrim" message).
var rxTrimTotal atomic.Int64

// serverError is a one-off message sent back to just the client whose
// request failed (e.g. a wrong password on "connect"), as opposed to the
// state snapshots broadcast to everyone.
type serverError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// handleClientMessage applies a message from one browser client. errCh
// carries any error that client alone should be told about (right now, just
// a failed "connect") back to handleWS's single writer goroutine — a second
// writer here would race the broadcast writes already happening on the same
// connection.
func (s *Server) handleClientMessage(data []byte, id uint64, errCh chan<- []byte, remote string, paOK, txOK, adminOK bool) {
	var msg clientMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		log.Printf("web: invalid client message: %v", err)
		return
	}

	// PA commands only from clients that may see/use the PA (LAN, admins, PA flag)
	if !paOK && (strings.HasPrefix(msg.Type, "amp") || msg.Type == "connectAmp" || msg.Type == "setAmpAuto" || msg.Type == "setAmpTxTimeout" || msg.Type == "setAmpBackend" || msg.Type == "connectRf2k" || msg.Type == "setRf2kAuto" || msg.Type == "connectKpa500" || msg.Type == "setKpa500Auto") {
		log.Printf("web: %s ignored: client %s has no PA access", msg.Type, remote)
		return
	}

	// setTX/setTune key the transmitter — only from clients allowed to
	// transmit (LAN, admins, any user not on the noTX deny list). The
	// client also hides/disables the TX and TUNE controls and never opens
	// the microphone for such a user, this is the actual enforcement for
	// anyone who bypasses that (Nutzer-Wunsch 2026-10-18).
	// Same TX gate for voice messages, but only the one PB1 operation that
	// actually keys the transmitter (5 = "Begin Transmission Playback",
	// cat.VoiceMsgOpSend) — play/stop/pause/rewind/fast-forward just
	// preview locally and stay available to anyone who can open the
	// overlay at all.
	if !txOK && msg.Type == "voiceMsgControl" && msg.Value == 5 {
		log.Printf("web: %s (send) ignored: client %s has no TX access", msg.Type, remote)
		return
	}
	// voiceMsgQuickSend (Nutzer-Wunsch 2026-10-28: short click on the TX MSG
	// button sends the selected channel directly) always transmits — same
	// gate as the value==5 case above, there's no non-transmitting variant
	// of this one.
	if !txOK && msg.Type == "voiceMsgQuickSend" {
		log.Printf("web: %s ignored: client %s has no TX access", msg.Type, remote)
		return
	}

	if !txOK && (msg.Type == "setTX" || msg.Type == "setTune") {
		log.Printf("web: %s ignored: client %s has no TX access", msg.Type, remote)
		return
	}
	// A manual PTT/TUNE must not cut into a running FT8 CQ or contact (the
	// transmit lock ft8TxStart itself already enforces the other direction).
	if msg.Type == "setTX" && msg.Enabled && s.ft8TxActive() {
		log.Printf("web: setTX ignored: client %s, an FT8 session is transmitting", remote)
		return
	}
	if msg.Type == "setTune" && s.ft8TxActive() {
		log.Printf("web: setTune ignored: client %s, an FT8 session is transmitting", remote)
		return
	}

	var err error
	switch msg.Type {
	case "connect":
		err = s.controls.Connect(ConnectRequest{
			Host:     msg.Host,
			Port:     msg.Port,
			VoipPort: msg.VoipPort,
			User:     msg.User,
			Pass:     msg.Pass,
			Admin:    msg.Admin,
			Auto:     msg.Auto,
		})
		// Acknowledged explicitly (not inferred from Snapshot.Connected):
		// that flag stays true from whatever connection already existed even
		// when THIS request fails, so the browser can't use it to tell "my
		// attempt just succeeded" from "some earlier connection is still up".
		ackType := "connectOk"
		message := ""
		if err != nil {
			ackType = "connectError"
			message = err.Error()
		}
		if payload, marshalErr := json.Marshal(serverError{Type: ackType, Message: message}); marshalErr == nil {
			errCh <- payload
		}
	case "audioCodec":
		s.setClientCodec(id, msg.Codec)
		return
	case "chat":
		s.chatPost(id, msg.Text)
		return
	case "chatClear":
		if !adminOK {
			log.Printf("web: %s ignored: client %s is no admin", msg.Type, remote)
			return
		}
		s.chatClear()
		return
	case "chatDelete":
		// only admins (LAN clients and users with the admin flag) may delete chat lines
		if !adminOK {
			log.Printf("web: %s ignored: client %s is no admin", msg.Type, remote)
			return
		}
		s.chatDelete(msg.Seq)
		return
	case "setAudioScope":
		s.setClientAudioScope(id, msg.Enabled)
		return
	case "setFt8":
		// FT8 decoder on/off for everybody (it works on the server, fed from
		// FT8Feed in main.go's onPCM) - same as open705's own setFT8/"setFt8".
		s.setFT8(msg.Enabled)
		s.hub.Broadcast(s.ft8StatePayload())
		return
	case "setFt8Locator":
		// Own station locator (Nutzer-Wunsch 2026-11-30), for the FT8
		// decoder's distance-from-sender annotation (ft8dec.Decoder.annotate)
		// - global, not per-browser, same as the decoder itself, so every
		// connected browser's settings window gets the new value too.
		if s.ft8 != nil {
			s.ft8.SetLocator(msg.Text)
		}
		if s.ft8LocatorSave != nil {
			if err := s.ft8LocatorSave(msg.Text); err != nil {
				log.Printf("web: saving FT8 locator: %v", err)
			}
		}
		s.hub.Broadcast(s.ft8StatePayload())
		return
	case "ft8Cq", "ft8Reply":
		if !txOK {
			log.Printf("web: %s ignored: client %s has no TX access", msg.Type, remote)
			return
		}
		s.ft8TxStart(id, errCh, strings.TrimPrefix(strings.ToLower(msg.Type), "ft8"), msg)
		return
	case "ft8Halt":
		s.ft8TxHalt(id, adminOK, "abgebrochen")
		return
	case "ft8Wf":
		// The little TX-frequency waterfall just opened (or asks again, see ft8wf.js's own
		// ask()): the last ~30 s of history, answered to just this client (Nutzer-Wunsch
		// 2026-12-27, ported from open705's own per-client lease -- here a single on-demand
		// reply instead, see ft8wf.go's own comment on why).
		errCh <- s.ft8WfHistoryPayload()
		return
	case "rxTrim":
		// The browser's RX audio ring buffer dropped its oldest samples because
		// the backlog ran past its limit (see pcm-player-processor.js): logged so
		// we can see later how often that happens.
		total := rxTrimTotal.Add(1)
		log.Printf("rx audio: browser buffer trimmed %.2fs -> %.2fs (%s; #%d on this page, #%d since server start; client %s)",
			msg.Before, msg.After, msg.Mode, msg.N, total, remote)
		return
	case "ping":
		// Latency probe: echo the client's own timestamp straight back so it
		// can measure the round trip. Dropped if the client's queue is full.
		if payload, marshalErr := json.Marshal(map[string]any{"type": "pong", "t": msg.T}); marshalErr == nil {
			select {
			case errCh <- payload:
			default:
			}
		}
	case "radioPower":
		// Can take a while (wake-on-lan + waiting for the radio to boot), so
		// run off the client's read loop and report the outcome afterwards.
		enabled := msg.Enabled
		go func() {
			err := s.controls.RadioPower(enabled)
			ackType, message := "powerOk", ""
			if err != nil {
				ackType, message = "powerError", err.Error()
				log.Printf("web: radioPower failed: %v", err)
			}
			if payload, marshalErr := json.Marshal(serverError{Type: ackType, Message: message}); marshalErr == nil {
				select {
				case errCh <- payload:
				case <-time.After(2 * time.Second):
				}
			}
		}()
		return
	case "setKnsMac":
		err = s.controls.SetKnsMac(msg.Mac)
	case "setKnsAuto":
		err = s.controls.SetKnsAuto(msg.Enabled)
	case "setAutoOffMinutes":
		err = s.controls.SetAutoOffMinutes(msg.Value)
	case "setSwrProtectLimit":
		err = s.controls.SetSWRProtectLimit(msg.Value)
	case "setSwrProtectEnabled":
		err = s.controls.SetSWRProtectEnabled(msg.Enabled)
	case "setFreq":
		err = s.controls.SetFrequency(msg.Hz)
	case "setMode":
		err = s.controls.SetMode(msg.Mode)
	case "setBand":
		err = s.controls.SetBand(msg.Band)
	case "setAGC":
		err = s.controls.SetAGC(msg.AGC)
	case "setNR":
		err = s.controls.SetNR(msg.Value)
	case "setATT":
		err = s.controls.SetATT(msg.Value)
	case "setPRE":
		err = s.controls.SetPRE(msg.Value)
	case "setRit":
		err = s.controls.SetRIT(msg.Enabled)
	case "ritStep":
		err = s.controls.RITStep(msg.Enabled)
	case "ritClear":
		err = s.controls.RITClear()
	case "setXit":
		err = s.controls.SetXIT(msg.Enabled)
	case "setNB":
		err = s.controls.SetNB(msg.Which, msg.Enabled)
	case "setRFGain":
		err = s.controls.SetRFGain(msg.Value)
	case "setSquelch":
		err = s.controls.SetSquelch(msg.Value)
	case "setBC":
		err = s.controls.SetBC(msg.Value)
	case "setVfo":
		vfo := "A"
		if msg.Value == 1 {
			vfo = "B"
		}
		err = s.controls.SetVFO(vfo)
	case "setNr1Level":
		err = s.controls.SetNRSetting(1, msg.Value)
	case "setNr2Tc":
		err = s.controls.SetNRSetting(2, msg.Value)
	case "setNb1Level":
		err = s.controls.SetNBLevel(1, msg.Value)
	case "setNb2Level":
		err = s.controls.SetNBLevel(2, msg.Value)
	case "setNbType":
		err = s.controls.SetNBType(msg.Enabled)
	case "setNbDepth":
		err = s.controls.SetNBDepth(msg.Value)
	case "setNotch":
		err = s.controls.SetNotch(msg.Enabled)
	case "setNotchWidth":
		err = s.controls.SetNotchWidth(msg.Value)
	case "setNotchPos":
		err = s.controls.SetNotchPos(msg.Value)
	case "setNbWidth":
		err = s.controls.SetNBWidth(msg.Value)
	case "setMaxPowerLimiter":
		err = s.controls.SetMaxPowerLimiter(msg.Enabled)
	case "setTxEq":
		err = s.controls.SetTXEQ(msg.Enabled)
	case "setTxEqEffect":
		err = s.controls.SetTXEQEffect(msg.Value)
	case "setRxEq":
		err = s.controls.SetRXEQ(msg.Enabled)
	case "setRxEqEffect":
		err = s.controls.SetRXEQEffect(msg.Value)
	case "setTxEqBands":
		err = s.controls.SetEQBands(true, msg.Values)
	case "setRxEqBands":
		err = s.controls.SetEQBands(false, msg.Values)
	case "queryTxEqBands":
		err = s.controls.QueryEQBands(true)
	case "queryRxEqBands":
		err = s.controls.QueryEQBands(false)
	case "setTxMonitor":
		err = s.controls.SetTXMonitor(msg.Enabled)
	case "setTxMonitorLevel":
		err = s.controls.SetTXMonitorLevel(msg.Value)
	case "setProc":
		err = s.controls.SetProc(msg.Enabled)
	case "setProcType":
		err = s.controls.SetProcType(msg.Enabled)
	case "setAnt":
		err = s.controls.SetAnt(msg.Ant)
	case "setRxAnt":
		err = s.controls.SetRXAnt(msg.Enabled)
	case "setPower":
		err = s.controls.SetPower(msg.Value)
	case "setMicGain":
		err = s.controls.SetMicGain(msg.Value)
	case "setProcLevelIn":
		err = s.controls.SetProcLevelIn(msg.Value)
	case "setProcLevelOut":
		err = s.controls.SetProcLevelOut(msg.Value)
	case "setIFFilter":
		err = s.controls.SetIFFilter(msg.Filter)
	case "setTuner":
		err = s.controls.SetTuner(msg.Enabled)
	case "setMeterMode":
		err = s.controls.SetMeterMode(msg.Mode)
	case "setCompBarWanted":
		err = s.controls.SetCompBarWanted(msg.Enabled)
	case "setTune":
		err = s.controls.SetTune()
	case "setTX":
		err = s.controls.SetTX(msg.Enabled)
	case "setAudioWidth":
		err = s.controls.SetAudioWidth(msg.Value)
	case "setApf":
		err = s.controls.SetAPF(msg.Enabled)
	case "setSsbFilterMode":
		err = s.controls.SetSSBFilterMode(msg.Enabled)
	case "setApfBw":
		err = s.controls.SetAPFBandwidth(msg.Value)
	case "setApfGain":
		err = s.controls.SetAPFGain(msg.Value)
	case "setApfShift":
		err = s.controls.SetAPFShift(msg.Value)
	case "setJitterBuffer":
		err = s.controls.SetJitterBuffer(msg.Value)
	case "setVoipInLevel":
		err = s.controls.SetVoipInLevel(msg.Value)
	case "setVoipOutLevel":
		err = s.controls.SetVoipOutLevel(msg.Value)
	case "setShift":
		err = s.controls.SetShift(msg.Value)
	case "setLoCut":
		err = s.controls.SetLoCut(msg.Value)
	case "setHiCut":
		err = s.controls.SetHiCut(msg.Value)
	case "setScopeRate":
		err = s.controls.SetScopeRate(msg.Rate)
	case "setScopeSpan":
		err = s.controls.SetScopeSpan(msg.Value)
	case "resetRxAudio":
		err = s.controls.ResetRXAudio()
	case "disconnect":
		err = s.controls.Disconnect()
	case "connectAmp", "setAmpAuto":
		if msg.Type == "connectAmp" {
			err = s.controls.ConnectAmp(msg.SerialPort)
		} else {
			err = s.controls.SetAmpAuto(msg.SerialPort, msg.Enabled)
		}
		ackType, message := "ampOk", ""
		if err != nil {
			ackType, message = "ampError", err.Error()
		}
		if payload, marshalErr := json.Marshal(serverError{Type: ackType, Message: message}); marshalErr == nil {
			errCh <- payload
		}
	case "setAmpTxTimeout":
		err = s.controls.SetAmpTxTimeout(msg.Value)
	case "ampPowerOn":
		err = s.controls.AmpPowerOn()
	case "ampPowerOff":
		err = s.controls.AmpPowerOff()
	case "ampToggleOperate":
		err = s.controls.AmpToggleOper()
	case "ampTune":
		err = s.controls.AmpTune()
	case "ampCycleLevel":
		err = s.controls.AmpCycleLevel()
	case "ampCycleAntenna":
		err = s.controls.AmpCycleAntenna()
	case "ampResetError":
		err = s.controls.AmpResetError()
	case "setAmpBackend":
		err = s.controls.SetAmpBackend(msg.Backend)
	case "connectRf2k", "setRf2kAuto":
		if msg.Type == "connectRf2k" {
			err = s.controls.ConnectRF2K(msg.Host, msg.Port)
		} else {
			err = s.controls.SetRF2KAuto(msg.Host, msg.Port, msg.Enabled)
		}
		ackType, message := "ampOk", ""
		if err != nil {
			ackType, message = "ampError", err.Error()
		}
		if payload, marshalErr := json.Marshal(serverError{Type: ackType, Message: message}); marshalErr == nil {
			errCh <- payload
		}
	case "connectKpa500", "setKpa500Auto":
		if msg.Type == "connectKpa500" {
			err = s.controls.ConnectKPA500(msg.SerialPort)
		} else {
			err = s.controls.SetKPA500Auto(msg.SerialPort, msg.Enabled)
		}
		ackType, message := "ampOk", ""
		if err != nil {
			ackType, message = "ampError", err.Error()
		}
		if payload, marshalErr := json.Marshal(serverError{Type: ackType, Message: message}); marshalErr == nil {
			errCh <- payload
		}
	case "connectDxCluster", "setDxClusterAuto":
		if !adminOK {
			log.Printf("web: %s ignored: client %s is no admin", msg.Type, remote)
			return
		}
		if msg.Type == "connectDxCluster" {
			err = s.controls.ConnectDXCluster(msg.Host, msg.Port, msg.User, msg.Pass)
		} else {
			err = s.controls.SetDXClusterAuto(msg.Host, msg.Port, msg.User, msg.Pass, msg.Enabled)
		}
		ackType, message := "dxClusterOk", ""
		if err != nil {
			ackType, message = "dxClusterError", err.Error()
		}
		if payload, marshalErr := json.Marshal(serverError{Type: ackType, Message: message}); marshalErr == nil {
			errCh <- payload
		}
	case "voiceMsgOverlay":
		err = s.controls.SetVoiceMsgOverlay(msg.Enabled)
	case "voiceMsgControl":
		err = s.controls.VoiceMsgControl(msg.Channel, msg.Value)
	case "setVoiceMsgRepeat":
		err = s.controls.SetVoiceMsgRepeat(msg.Channel, msg.Enabled)
	case "setVoiceMsgName":
		err = s.controls.SetVoiceMsgName(msg.Channel, msg.Name)
	case "prepareVoiceMsgRecording":
		err = s.controls.PrepareVoiceMsgRecording(msg.Channel, msg.Value)
	case "setVoiceMsgRecording":
		err = s.controls.SetVoiceMsgRecording(msg.Channel, msg.Enabled, msg.Value)
	case "setTxAttenDefault":
		err = s.controls.SetTXAttenDefault(msg.Value)
	case "deleteVoiceMsg":
		err = s.controls.DeleteVoiceMsg(msg.Channel)
	case "voiceMsgQuickSend":
		err = s.controls.QuickSendVoiceMsg(msg.Channel)
	case "addMarker":
		err = s.controls.AddMarker(msg.Hz)
	case "deleteMarker":
		err = s.controls.DeleteMarker(msg.Value)
	case "deleteAllMarkers":
		err = s.controls.DeleteAllMarkers()
	case "refreshMarkers":
		err = s.controls.RefreshMarkers()
	default:
		log.Printf("web: unknown client message type %q", msg.Type)
		return
	}

	if err != nil {
		log.Printf("web: %s failed: %v", msg.Type, err)
		// PA commands (power, operate, tune, level) tell the browser about a
		// failure, which shows it in the status line.
		if strings.HasPrefix(msg.Type, "amp") {
			if payload, marshalErr := json.Marshal(serverError{Type: "ampCmdError", Message: err.Error()}); marshalErr == nil {
				select {
				case errCh <- payload:
				default:
				}
			}
		}
	}
}

// Handler returns the HTTP handler for the frontend and WebSocket endpoint.
func (s *Server) Handler() http.Handler {
	sub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		log.Fatalf("web: embedding static files: %v", err)
	}

	mux := http.NewServeMux()
	mux.Handle("/", http.FileServer(http.FS(sub)))
	mux.HandleFunc("/ws", requireAuth(s.handleWS))
	mux.HandleFunc("/serial-ports", requireAuth(s.handleSerialPorts))
	mux.HandleFunc("/audio-ws", requireAuth(s.handleAudioWS))
	mux.HandleFunc("/audio-tx-ws", requireAuth(requireTX(s.handleTXAudioWS)))
	mux.HandleFunc("/waterfall-ws", requireAuth(s.handleWaterfallWS))
	mux.HandleFunc("/audioscope-ws", requireAuth(s.handleAudioScopeWS))
	mux.HandleFunc("/ca.crt", handleCACert)
	mux.HandleFunc("/auth/status", handleAuthStatus)
	mux.HandleFunc("/auth/login", handleLogin)
	mux.HandleFunc("/auth/logout", handleLogout)
	mux.HandleFunc("/api/users", requireAdmin(handleUsers))
	mux.HandleFunc("/api/login-message", requireAdmin(handleLoginMessage))
	mux.HandleFunc("/api/window-title", requireAdmin(handleWindowTitle))
	mux.HandleFunc("/api/chat-enabled", requireAdmin(s.handleChatEnabled))
	// Nutzer-Wunsch 2026-12-24: alle FT8-Sendeeinstellungen (inkl. Sendepegel, Länder-DB,
	// Log löschen) für jeden angemeldeten Anwender, nicht nur Admins -- vorher requireAdmin/
	// adminWrite. authWrite keeps the CSRF header check on the writing requests.
	mux.HandleFunc("/api/ft8-cty", authWrite(s.handleFT8Cty))
	mux.HandleFunc("/api/ft8tx", authWrite(s.handleFt8Tx))
	mux.HandleFunc("/api/ft8tx/call", requireAuth(s.handleFt8Call))
	mux.HandleFunc("/api/ft8tx/log", requireAuth(s.handleFt8Log))
	mux.HandleFunc("/api/ft8tx/log-clear", authWrite(s.handleFt8LogClear))
	mux.HandleFunc("/api/ft8tx/worked", requireAuth(s.handleFt8Worked))
	// FT8 LOG window (Nutzer-Wunsch 2026-12-27, ported from open705): structured rows (country/km
	// computed server-side) for the table, same call-scoping as handleFt8Log/handleFt8Worked.
	mux.HandleFunc("/api/ft8tx/contacts", requireAuth(s.handleFt8Contacts))
	mux.HandleFunc("/debug-ws", handleDebugWS)
	return mux
}

// streamHubFrames subscribes to h and writes every broadcast frame to conn
// (as messageType) until the connection dies or the client closes it.
// Shared by handleWaterfallWS and handleAudioWS, which used to each run
// their own copy of this loop with neither a read nor a write deadline —
// found live, 2026-10-16: on a stalled connection (a flaky Wi-Fi hop
// between the Pi and a browser, not uncommon here — see the WLAN power-save
// notes elsewhere in this codebase) conn.WriteMessage blocks with nothing
// to time it out, so nobody drains the hub's channel, and the hub's own
// non-blocking Broadcast silently drops every frame meant for that client
// ("packets dropped for slow browser clients" in the server log) until the
// OS network stack eventually notices the dead TCP connection on its own,
// which with no deadline set can take a very long time (observed: a solid
// 12 minutes of 100% Opus loss after one such Wi-Fi hiccup) — heard as the
// RX audio "clapping"/dropping out. Mirrors the ping/pong read-deadline
// pattern handleWS already uses for the control socket (wsPingInterval/
// wsReadTimeout) and adds a write deadline, so a stalled client is detected
// and dropped within seconds instead of staying a silent zombie subscriber.
func streamHubFrames(conn *websocket.Conn, h *hub.Hub, messageType int) {
	ch := h.Subscribe()
	defer h.Unsubscribe(ch)

	_ = conn.SetReadDeadline(time.Now().Add(wsReadTimeout))
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(wsReadTimeout)) })
	done := make(chan struct{})
	go func() {
		for {
			if _, _, err := conn.NextReader(); err != nil {
				conn.Close()
				close(done)
				return
			}
		}
	}()

	pingTicker := time.NewTicker(wsPingInterval)
	defer pingTicker.Stop()

	for {
		select {
		case <-done:
			return
		case <-pingTicker.C:
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(wsPingWriteWait)); err != nil {
				return
			}
		case frame, ok := <-ch:
			if !ok {
				return
			}
			_ = conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
			if err := conn.WriteMessage(messageType, frame); err != nil {
				return
			}
		}
	}
}

// handleWaterfallWS streams band scope lines (see cat.ParseBandScopeLine) to
// a client as binary frames, one per line, each cat.BandScopeLineBytes long.
func (s *Server) handleWaterfallWS(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("web: waterfall websocket upgrade failed: %v", err)
		return
	}
	defer conn.Close()
	streamHubFrames(conn, s.waterfall, websocket.BinaryMessage)
}

// handleAudioScopeWS streams the audio scope lines (cat.ParseAudioScopeLine) as binary frames.
func (s *Server) handleAudioScopeWS(w http.ResponseWriter, r *http.Request) {
	if s.audioScope == nil {
		http.Error(w, "audio scope not available", http.StatusServiceUnavailable)
		return
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("web: audio scope websocket upgrade failed: %v", err)
		return
	}
	defer conn.Close()
	streamHubFrames(conn, s.audioScope, websocket.BinaryMessage)
}

// handleAudioWS streams one audio delivery mode's binary frames to a
// client: /audio-ws?codec=pcm for raw low-latency PCM (the default) or
// /audio-ws?codec=opus for the lower-bandwidth encoded stream.
func (s *Server) handleAudioWS(w http.ResponseWriter, r *http.Request) {
	audioHub := s.audio.PCM
	if r.URL.Query().Get("codec") == "opus" {
		audioHub = s.audio.Opus
	}
	if audioHub == nil {
		http.Error(w, "audio codec not available", http.StatusServiceUnavailable)
		return
	}

	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("web: audio websocket upgrade failed: %v", err)
		return
	}
	defer conn.Close()
	streamHubFrames(conn, audioHub, websocket.BinaryMessage)
}

// handleTXAudioWS relays one browser client's mic audio to the radio:
// /audio-tx-ws?codec=pcm for raw little-endian 16-bit PCM (the wire format
// between browser and server; unrelated to the radio's own very different
// TX format, which audio.TXSender handles) or /audio-tx-ws?codec=opus for
// WebCodecs-encoded frames, decoded here before relaying. Silently drops
// audio if no radio is currently connected, rather than erroring — the
// browser can't always know that instantly, and dropping is harmless.
func (s *Server) handleTXAudioWS(w http.ResponseWriter, r *http.Request) {
	var opusDec *audio.OpusDecoder
	if r.URL.Query().Get("codec") == "opus" {
		var err error
		opusDec, err = s.txAudio.NewDecoder()
		if err != nil {
			log.Printf("web: creating opus decoder for TX audio: %v", err)
			http.Error(w, "opus not available", http.StatusServiceUnavailable)
			return
		}
	}

	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("web: TX audio websocket upgrade failed: %v", err)
		return
	}
	defer conn.Close()
	defer s.releaseTXAudio(conn)

	framer := audio.NewTXFramer()

	for {
		msgType, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if msgType != websocket.BinaryMessage {
			continue
		}

		sender := s.txAudio.Sender()
		if sender == nil {
			continue
		}
		if !s.claimTXAudio(conn) {
			continue
		}

		samples, err := decodeTXSamples(data, opusDec)
		if err != nil {
			log.Printf("web: decoding TX audio failed: %v", err)
			continue
		}

		framer.Push(samples, func(frame []int16) {
			if err := sender.Send(frame); err != nil {
				log.Printf("web: sending TX audio failed: %v", err)
			}
			if s.txAudio.Relay != nil {
				s.txAudio.Relay(pcmBytesLE(frame))
			}
		})
	}
}

// decodeTXSamples decodes one incoming WS frame into PCM samples: through
// opusDec if given, otherwise interpreted directly as little-endian 16-bit
// PCM (the browser<->server wire convention for the "pcm" codec).
func decodeTXSamples(data []byte, opusDec *audio.OpusDecoder) ([]int16, error) {
	if opusDec != nil {
		return opusDec.Decode(data)
	}
	samples := make([]int16, len(data)/2)
	for i := range samples {
		samples[i] = int16(data[i*2]) | int16(data[i*2+1])<<8
	}
	return samples, nil
}

// pcmBytesLE is decodeTXSamples' mirror: encodes samples back to
// little-endian 16-bit PCM, the same wire format the RX audio hubs (and
// their Opus encoder) already expect — used to feed a transmitting client's
// mic audio into TXAudio.Relay.
func pcmBytesLE(samples []int16) []byte {
	out := make([]byte, len(samples)*2)
	for i, s := range samples {
		out[i*2] = byte(s)
		out[i*2+1] = byte(s >> 8)
	}
	return out
}

// clientIP is the address of the browser behind a request. A direct connection
// gives its own address. When the request comes from this machine itself (a local
// reverse proxy such as `tailscale serve`), the proxy's forwarding headers name
// the real client (X-Forwarded-For: first entry, else X-Real-IP) — those headers
// are only believed in that case, since any direct client could forge them.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			if first := strings.TrimSpace(strings.Split(xff, ",")[0]); first != "" {
				return first
			}
		}
		if xr := strings.TrimSpace(r.Header.Get("X-Real-IP")); xr != "" {
			return xr
		}
	}
	return host
}

const (
	wsPingInterval  = 15 * time.Second
	wsReadTimeout   = 45 * time.Second
	wsWriteTimeout  = 5 * time.Second
	wsPingWriteWait = 5 * time.Second
)

var clientNoticeSeq atomic.Uint64

// clientInfo is one connected /ws client as listed in the Traffic window.
type clientInfo struct {
	ID    uint64 `json:"id"`
	User  string `json:"user,omitempty"` // login name (clients outside the local network)
	Name  string `json:"name,omitempty"` // that user's display name
	IP    string `json:"ip"`
	Host  string `json:"host,omitempty"`
	Codec string `json:"codec,omitempty"` // "pcm"/"opus" while this client's RX audio plays, "" otherwise — self-reported, see "audioCodec" below
	Since int64  `json:"since"`           // unix milliseconds
}

// clientLogin is the login name a connected client authenticated with (captured once at the WS
// upgrade, see handleWS), "" for a LAN client or one whose connection has already gone. Used by
// ft8EffectiveCallForClient (Nutzer-Wunsch 2026-12-27) since a WS message has no *http.Request
// of its own to read auth.sessionUser from.
func (s *Server) clientLogin(id uint64) string {
	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()
	if c, ok := s.clients[id]; ok {
		return c.User
	}
	return ""
}

func (s *Server) addClient(id uint64, ip, user, name string) {
	s.clientsMu.Lock()
	first := len(s.clients) == 0
	s.clients[id] = &clientInfo{ID: id, User: user, Name: name, IP: ip, Since: time.Now().UnixMilli()}
	s.clientsMu.Unlock()
	s.hub.Broadcast(s.clientsPayload())
	// Any client arriving cancels a pending idle restore.
	s.cancelIdleRestore()
	if first && s.controls.OnFirstClientConnected != nil {
		s.controls.OnFirstClientConnected()
	}
}

func (s *Server) removeClient(id uint64) {
	s.setClientAudioScope(id, false)
	s.chatForget(id)
	s.chatLeave(id)
	s.ft8TxClientGone(id)
	s.clientsMu.Lock()
	delete(s.clients, id)
	empty := len(s.clients) == 0
	s.clientsMu.Unlock()
	s.hub.Broadcast(s.clientsPayload())
	if empty {
		s.scheduleIdleRestore()
	}
}

func (s *Server) setClientHost(id uint64, host string) {
	s.clientsMu.Lock()
	if c, ok := s.clients[id]; ok {
		c.Host = host
	}
	s.clientsMu.Unlock()
	s.hub.Broadcast(s.clientsPayload())
}

// setClientCodec records which RX audio codec a client is currently playing
// (Nutzer-Wunsch, 2026-10-16: visible per client in the client list, since
// different clients can each pick PCM or Opus independently over their own
// /audio-ws connection — a connection the server has no own way to tie back
// to this client's /ws entry, so the browser self-reports it via the
// "audioCodec" message instead, same pattern as setClientHost above).
func (s *Server) setClientCodec(id uint64, codec string) {
	s.clientsMu.Lock()
	if c, ok := s.clients[id]; ok {
		c.Codec = codec
	}
	s.clientsMu.Unlock()
	s.hub.Broadcast(s.clientsPayload())
}

// clientsPayload is the {"type":"clients","list":[...]} message, oldest first.
func (s *Server) clientsPayload() []byte {
	s.clientsMu.Lock()
	list := make([]clientInfo, 0, len(s.clients))
	for _, c := range s.clients {
		list = append(list, *c)
	}
	s.clientsMu.Unlock()
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	payload, _ := json.Marshal(map[string]any{"type": "clients", "list": list})
	return payload
}

var (
	hostNameMu    sync.Mutex
	hostNameCache = map[string]string{}
)

// lookupHostName resolves a client address to a host name by reverse DNS (with
// Tailscale's MagicDNS that gives the device name), or "" when it cannot be
// resolved quickly. Results, including failures, are cached per address so a
// reconnecting client does not repeat a slow lookup. Loopback is not looked up.
func lookupHostName(ip string) string {
	if parsed := net.ParseIP(ip); parsed == nil || parsed.IsLoopback() {
		return ""
	}
	hostNameMu.Lock()
	name, ok := hostNameCache[ip]
	hostNameMu.Unlock()
	if ok {
		return name
	}
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	if names, err := net.DefaultResolver.LookupAddr(ctx, ip); err == nil && len(names) > 0 {
		name = strings.TrimSuffix(names[0], ".")
	}
	if name == "" {
		// no reverse DNS entry (typical for phones): ask the device itself by mDNS
		mctx, mcancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		name = mdnsReverse(mctx, ip)
		mcancel()
	}
	hostNameMu.Lock()
	hostNameCache[ip] = name
	hostNameMu.Unlock()
	return name
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("web: websocket upgrade failed: %v", err)
		return
	}
	defer conn.Close()

	// Register this client (shown in the Traffic window's client list) and tell
	// the others. The address is the one the server sees: behind a reverse
	// proxy/tunnel that is the proxy's, unless it forwards the real one.
	paOK := hasPA(r)
	txOK := hasTX(r)
	adminOK := isAdmin(r)
	ip := clientIP(r)
	id := clientNoticeSeq.Add(1)
	user := auth.sessionUser(r)
	userName := auth.displayName(user)
	s.addClient(id, ip, user, userName)
	defer s.removeClient(id)
	// The reverse lookup of the host name may take a moment, so it (and the
	// "client connected" notice) is done from a goroutine. By then this client is
	// subscribed, so its own copy of the notice is recognised and skipped in the
	// writer loop (the id makes the payload unique per connection: two clients
	// behind the same address must not be mistaken for each other).
	var selfNotice atomic.Pointer[[]byte]
	go func() {
		msg := map[string]any{"type": "clientConnected", "ip": ip, "id": id}
		if user != "" {
			msg["user"] = user
			if userName != "" {
				msg["name"] = userName
			}
		}
		if name := lookupHostName(ip); name != "" {
			msg["host"] = name
			s.setClientHost(id, name)
		}
		s.chatJoin(id)
		if payload, marshalErr := json.Marshal(msg); marshalErr == nil {
			selfNotice.Store(&payload)
			s.hub.Broadcast(payload)
		}
	}()

	ch := s.hub.Subscribe()
	defer s.hub.Unsubscribe(ch)

	snap, err := json.Marshal(s.state.Snapshot())
	if err != nil {
		log.Printf("web: marshaling initial state: %v", err)
		return
	}
	if err := conn.WriteMessage(websocket.TextMessage, snap); err != nil {
		return
	}
	// This client's own id (to mark "you" in the list) and the current client list.
	if idMsg, e := json.Marshal(map[string]any{"type": "clientId", "id": id}); e == nil {
		_ = conn.WriteMessage(websocket.TextMessage, idMsg)
	}
	_ = conn.WriteMessage(websocket.TextMessage, s.clientsPayload())
	_ = conn.WriteMessage(websocket.TextMessage, chatConfigPayload())
	_ = conn.WriteMessage(websocket.TextMessage, s.chatHistoryPayload())
	_ = conn.WriteMessage(websocket.TextMessage, s.ft8StatePayload())
	_ = conn.WriteMessage(websocket.TextMessage, s.ft8HistoryPayload())
	_ = conn.WriteMessage(websocket.TextMessage, s.ft8TxMsg())
	_ = conn.WriteMessage(websocket.TextMessage, s.dxClusterStatePayload())
	_ = conn.WriteMessage(websocket.TextMessage, s.dxSpotHistoryPayload())
	_ = conn.WriteMessage(websocket.TextMessage, s.markersPayload())

	// errCh carries one-off messages meant for just this client (a failed
	// "connect", right now) into the same writer loop below as the broadcast
	// channel, so this connection only ever has one goroutine writing to it —
	// gorilla/websocket doesn't allow concurrent writers on one connection.
	errCh := make(chan []byte, 4)

	// done closes when the reader sees the connection end, so the writer loop
	// below (and with it the client list entry) goes away at once, not only at
	// the next broadcast it fails to write.
	done := make(chan struct{})
	// Dead connections (laptop asleep, Wi-Fi gone, no close frame) would otherwise
	// stay "connected" — and in the client list — until TCP gives up, which can
	// take very long. The server pings every wsPingInterval (the browser answers
	// by itself, no JS involved) and drops a connection that stayed silent for
	// wsReadTimeout.
	_ = conn.SetReadDeadline(time.Now().Add(wsReadTimeout))
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(wsReadTimeout)) })
	go func() {
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				conn.Close()
				close(done)
				return
			}
			_ = conn.SetReadDeadline(time.Now().Add(wsReadTimeout))
			s.handleClientMessage(data, id, errCh, conn.RemoteAddr().String(), paOK, txOK, adminOK)
		}
	}()
	pingTicker := time.NewTicker(wsPingInterval)
	defer pingTicker.Stop()

	for {
		select {
		case <-done:
			return
		case <-pingTicker.C:
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(wsPingWriteWait)); err != nil {
				return
			}
		case msg, ok := <-ch:
			if !ok {
				return
			}
			if own := selfNotice.Load(); own != nil && bytes.Equal(msg, *own) {
				continue // the "client connected" notice about this very connection
			}
			if err := conn.WriteMessage(websocket.TextMessage, msg); err != nil {
				return
			}
		case msg := <-errCh:
			if err := conn.WriteMessage(websocket.TextMessage, msg); err != nil {
				return
			}
		}
	}
}

// handleSerialPorts lists the serial ports this machine offers, for the
// setup dialog's PA port picker. On macOS the /dev/tty.* twins of each
// /dev/cu.* device are dropped — cu.* is the one to use for outgoing
// connections like this.
func (s *Server) handleSerialPorts(w http.ResponseWriter, r *http.Request) {
	ports, err := serial.GetPortsList()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	out := make([]string, 0, len(ports))
	for _, p := range ports {
		if strings.HasPrefix(p, "/dev/tty.") {
			continue
		}
		out = append(out, p)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}
