// Command open890rc connects to a Kenwood TS-890S over LAN (KNS), logs in, and
// serves a web interface showing live frequency and mode over WebSocket.
package main

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"open890rc/internal/audio"
	"open890rc/internal/cat"
	"open890rc/internal/config"
	"open890rc/internal/dxcluster"
	"open890rc/internal/ft8dec"
	"open890rc/internal/hub"
	"open890rc/internal/kpa500"
	"open890rc/internal/radio"
	"open890rc/internal/rf2k"
	"open890rc/internal/spe"
	"open890rc/internal/state"
	"open890rc/internal/web"
)

// envIntOr returns the parsed integer value of the named environment
// variable, or fallback if it's unset or not a valid integer.
func orDefault(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

func envIntOr(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

// envBoolOr returns the parsed boolean value of the named environment
// variable (accepts the same forms as strconv.ParseBool: "1", "true",
// "TRUE", "t", etc.), or fallback if it's unset or not a valid boolean.
func envBoolOr(key string, fallback bool) bool {
	if v := os.Getenv(key); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return fallback
}

// readSysLoad reads the server's own CPU/RAM utilization for the Traffic
// window (Nutzer-Wunsch, 2026-11-30). Linux-only (/proc), returns ok=false on
// any other OS or if the files are missing/unparsable — the caller then just
// skips sending that round, no error needed for what is a cosmetic readout.
func readSysLoad() (cpuPct, ramPct float64, ok bool) {
	loadData, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0, 0, false
	}
	fields := strings.Fields(string(loadData))
	if len(fields) == 0 {
		return 0, 0, false
	}
	load1, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0, 0, false
	}
	cpus := runtime.NumCPU()
	if cpus < 1 {
		cpus = 1
	}
	cpuPct = load1 / float64(cpus) * 100

	memData, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0, false
	}
	var memTotal, memAvailable float64
	for _, line := range strings.Split(string(memData), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		val, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			continue
		}
		switch strings.TrimSuffix(fields[0], ":") {
		case "MemTotal":
			memTotal = val
		case "MemAvailable":
			memAvailable = val
		}
	}
	if memTotal <= 0 {
		return 0, 0, false
	}
	ramPct = (memTotal - memAvailable) / memTotal * 100
	return cpuPct, ramPct, true
}

// readServerTempC reads the server's own CPU/SoC temperature for the Traffic
// window (Nutzer-Wunsch, 2026-12-02: "wenn verfügbar"), from the standard
// Linux thermal-zone sysfs file (millidegrees Celsius) — present on every
// Raspberry Pi, absent on most other systems (macOS during local
// development included), where this just returns ok=false and the caller
// skips the field entirely rather than showing a bogus reading.
func readServerTempC() (float64, bool) {
	data, err := os.ReadFile("/sys/class/thermal/thermal_zone0/temp")
	if err != nil {
		return 0, false
	}
	milliC, err := strconv.ParseFloat(strings.TrimSpace(string(data)), 64)
	if err != nil {
		return 0, false
	}
	return milliC / 1000, true
}

// wantMeter is the extra radio meter ("alc" = RM1, "id" = RM4, "" = none) a
// browser currently has selected on the gauge. The radio only streams these
// after "RM<P1>1" (P2 = 1 read; "RM<P1>0" = do not read, per the Kenwood
// reference, and all meters are reset to "do not read" at power-on); to save
// traffic that is only switched on while somebody looks at it.
//
// wantCompBar is a SEPARATE, independent want for RM3 (the desktop
// bars-view's own COMP bar, Nutzer-Wunsch 2026-12-13): unlike ALC/ID there is
// no needle mode for it any more (removed, same day -- the TS-890's meter
// face has no printed COMP row to put a needle on, see index.html's own
// comment on .comp-meter-svg), so this is the bar's only source and a plain
// bool is enough, no OR-with-the-needle's-choice needed.
var (
	wantMeterMu sync.Mutex
	wantMeter   string
	wantCompBar bool
)

func meterCode(mode string) string {
	switch mode {
	case "alc":
		return "1"
	case "id":
		return "4"
	}
	return ""
}

// swrPoints maps SWR ratio to the raw 0-70 meter reading the radio's own SWR
// meter (RM2) and the PA's reported SWR are both scaled against — the exact
// same table the browser's SWR bar is built from (app.js, SWR_POINTS/
// swrToRaw), just inverted here (raw -> ratio instead of ratio -> raw) so
// "SWR > 3" below means exactly what the SWR bar on screen would show.
var swrPoints = []struct{ swr, raw float64 }{
	{1, 0}, {1.5, 5.6}, {2, 18}, {3, 34}, {5, 52}, {10, 67},
}

// swrFromRaw converts a raw 0-70 SWR-meter reading into an actual SWR ratio
// by inverting swrPoints (piecewise-linear interpolation). Values past the
// table's last point extrapolate along its final segment — plenty accurate
// for a "clearly over the limit" safety check, not meant for display.
func swrFromRaw(raw int) float64 {
	r := float64(raw)
	if r <= 0 {
		return 1
	}
	for i := 1; i < len(swrPoints); i++ {
		if r <= swrPoints[i].raw || i == len(swrPoints)-1 {
			p0, p1 := swrPoints[i-1], swrPoints[i]
			if p1.raw == p0.raw {
				return p1.swr
			}
			return p0.swr + (r-p0.raw)/(p1.raw-p0.raw)*(p1.swr-p0.swr)
		}
	}
	return swrPoints[len(swrPoints)-1].swr
}

// autoOffNoisePrefixes are incoming message prefixes that change constantly
// on their own (ambient RF, not an intentional action) and must NOT count as
// "front panel activity" for the Auto Power OFF idle timer below — S/SWR/
// ALC/IC meter readings, the busy/squelch-break flag, and the 5s keepalive
// reply. Everything else that actually changes something (frequency, mode,
// AGC, TX, ...) counts.
var autoOffNoisePrefixes = []string{"SM", "RM1", "RM2", "RM3", "RM4", "BY", "PS"}

func isAutoOffNoise(msg string) bool {
	for _, p := range autoOffNoisePrefixes {
		if strings.HasPrefix(msg, p) {
			return true
		}
	}
	return false
}

// initialQueries are sent right after every successful login, whether that
// happens at startup (via flags) or later from the browser's setup dialog.
var initialQueries = []string{
	"AI2", "FR", "FA", "FB", "OM0", "RM21", "GC", "NR", "NB1", "NB2", "RG",
	"SQ", "BY", "BC", "RL1", "RL2", "NL1", "NL2", "NBT", "NBD", "NBW", "NT", "NW", "BP", "EQR0", "EQR1", "PR0", "PR1", "AN", "PC", "MG", "PL", "AC", "FL0", "RA", "PA", "LP2",
	"FL10", "FL11", "FL12", "EX00611", "EX00612", "EX00606", "EX00607", "EX00608", "EX00609", "SH0", "SL0", "##KN4", "##KN30", "##KN31", "PT", "AP0", "AP1", "AP2", "AP3", "BS4", "DD01",
	"RT", "RF", "XT", "MO0", "ML",
}

const banner = `
   ____                    ___   ___   ___
  / __ \                  / _ \ / _ \ / _ \
 | |  | |_ __   ___ _ __ | (_) | (_) | | | |_ __ ___
 | |  | | '_ \ / _ \ '_ \ > _ < \__, | | | | '__/ __|
 | |__| | |_) |  __/ | | | (_) |  / /| |_| | | | (__
  \____/| .__/ \___|_| |_|\___/  /_/  \___/|_|  \___|
        | |
        |_|

Open890RC - Web remote control for Kenwood TS890 by André HB9INA

Config / Variables found!
`

func printBanner(webURL string) {
	fmt.Print(banner)
	// Same treatment as printNoConfigBanner below: a blank line first so
	// this doesn't run straight into the banner text above it.
	fmt.Println()
	fmt.Printf(">>> WEBINTERFACE started at URL: %s <<<\n\n", webURL)
	fmt.Println("Open browser, accept certificate warning (if selfsigned) and start config via settings button")
	fmt.Println()
}

// noConfigBanner is shown instead of the regular banner specifically when
// the program is started with no flags and no OPEN890RC_* env vars set — a
// bigger nudge toward the available options than the plain banner, since at
// that point the operator has nothing configured yet at all.
const noConfigBanner = `
   ____                    ___   ___   ___
  / __ \                  / _ \ / _ \ / _ \
 | |  | |_ __   ___ _ __ | (_) | (_) | | | |_ __ ___
 | |  | | '_ \ / _ \ '_ \ > _ < \__, | | | | '__/ __|
 | |__| | |_) |  __/ | | | (_) |  / /| |_| | | | (__
  \____/| .__/ \___|_| |_|\___/  /_/  \___/|_|  \___|
        | |
        |_|

Open890RC - Many thanks to Tony Collen (SK) for inspiration.
This tool is dedicate to him and his work in open890! André HB9INA

Command line options:

-knsip        - ip/hostname of TS890 (or set OPEN890RC_IP)
-knstcpport   - KNS TCP port for transceiver control and command data, default 60000 (or set OPEN890RC_TCPPORT)
-knsvoipport  - KNS VoiP port VoIP/audio, default 60001 (or set OPEN890RC_VOIPPORT)
-knsuser      - KNS username (or set OPEN890RC_USER)
-knspass      - KNS password (or set OPEN890RC_PASS)
-knsadm       - KNS user is admin (or set OPEN890RC_ADMIN to true)

-config       - file remembering the settings made in the web UI (KNS connection, PA, PROC, equalizers), default "open890rc-config.json"

-speport      - serial port of an SPE Expert PA, e.g. /dev/cu.usbserial-1430 (or set OPEN890RC_SPEPORT)
-spebaud      - baud rate of the SPE Expert serial port, default 115200 (or set OPEN890RC_SPEBAUD)
-kpa500port   - serial port of an Elecraft KPA-500 PA, e.g. /dev/cu.usbserial-1430 (or set OPEN890RC_KPA500PORT)
-kpa500baud   - baud rate of the Elecraft KPA-500 serial port, default 38400 (or set OPEN890RC_KPA500BAUD)

-web          - address for the Open890RC web interface, default all interfaces „:8080“, for example -web :8080, or 192.168.1.174:8080
-no-tls       - serve plain HTTP instead of HTTPS (RX audio needs a secure context, so only useful when every client is literally "localhost")
-tls-cert     - path to cache the generated self-signed certificate (default "open890rc-cert.pem")
-tls-key      - path to cache the generated self-signed certificate's key (default "open890rc-key.pem")

-adduser      - create a web login on the console, e.g. -adduser HB9INA: asks for name, admin and password, then exits
`

func printNoConfigBanner(webURL string) {
	fmt.Print(noConfigBanner)
	// Blank line before this on both sides (Print above already ends with
	// one from the raw string) so it stands out from the option list
	// instead of running straight into it — this is the one line the
	// operator actually needs to act on.
	fmt.Println()
	fmt.Printf(">>> WEBINTERFACE initialized on URL: %s <<<\n\n", webURL)
	fmt.Println("Open browser, accept certificate warning (if selfsigned) and start config via settings button")
	fmt.Println()
}

// radioManager holds the single active radio connection, if any, so browser-
// triggered commands and a browser-triggered reconnect can't race each other.
type radioManager struct {
	mu   sync.Mutex
	conn *radio.Conn
}

func (r *radioManager) current() *radio.Conn {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.conn
}

// swap installs c as the current connection and returns whatever was there
// before (nil if this is the first connection), for the caller to close.
func (r *radioManager) swap(c *radio.Conn) *radio.Conn {
	r.mu.Lock()
	defer r.mu.Unlock()
	old := r.conn
	r.conn = c
	return old
}

// clearIfCurrent removes c as the current connection, but only if it's
// still installed. An unexpected drop (radio off, cable pulled, "no route
// to host") fires onClose asynchronously from the read/keepalive loop —
// without this guard, rm.conn stayed pointing at the dead connection
// forever (only connectRadio's own swap ever replaced it), so every
// control handler's "conn := rm.current(); if conn == nil { ... }" guard
// kept thinking it was connected and tried to Send() on the closed socket
// (live-observed: a string of "broken pipe" errors after a real network
// drop). A plain unconditional nil-out would be wrong too: if a reconnect
// already swapped in a newer connection before this old one's own close
// fires, that would clobber the new one.
func (r *radioManager) clearIfCurrent(c *radio.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conn == c {
		r.conn = nil
	}
}

// txSenderManager holds the current TX audio UDP sender, mirroring
// radioManager: re-created on every (re)connect since it targets a specific
// radio IP, swapped in only once the new one exists so a reconnect attempt
// can't leave TX audio with nowhere to go.
type txSenderManager struct {
	mu     sync.Mutex
	sender *audio.TXSender
}

func (t *txSenderManager) current() *audio.TXSender {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sender
}

func (t *txSenderManager) swap(s *audio.TXSender) *audio.TXSender {
	t.mu.Lock()
	defer t.mu.Unlock()
	old := t.sender
	t.sender = s
	return old
}

// audioReceiverManager holds the current RX audio UDP listener, mirroring
// txSenderManager: the KNS VoIP port is user-configurable (setup dialog or
// -knsvoipport/OPEN890RC_VOIPPORT), so the listener has to be re-bound on
// every (re)connect the same way the TX sender is re-targeted, rather than
// opened once for the process's whole lifetime on a fixed port.
type audioReceiverManager struct {
	mu   sync.Mutex
	recv *audio.Receiver
}

func (a *audioReceiverManager) swap(r *audio.Receiver) *audio.Receiver {
	a.mu.Lock()
	defer a.mu.Unlock()
	old := a.recv
	a.recv = r
	return old
}

// lostPackets reports the current receiver's RTP sequence gap count, or 0
// if there is none (not connected, or between a reconnect's close/re-bind).
func (a *audioReceiverManager) lostPackets() uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.recv == nil {
		return 0
	}
	return a.recv.LostPackets()
}

// resetLoss zeroes the current receiver's loss counter, if there is one —
// no-op while not connected.
func (a *audioReceiverManager) resetLoss() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.recv != nil {
		a.recv.ResetLoss()
	}
}

// tlsHandshakeErrorFilter drops net/http's own "TLS handshake error" log
// lines and passes everything else through unchanged.
type tlsHandshakeErrorFilter struct {
	out *os.File
}

func (f tlsHandshakeErrorFilter) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("TLS handshake error")) {
		return len(p), nil
	}
	return f.out.Write(p)
}

func main() {
	host := flag.String("knsip", os.Getenv("OPEN890RC_IP"), "ip/hostname of TS890 (or set OPEN890RC_IP — optional either way, can also be set from the web UI's setup dialog)")
	port := flag.Int("knstcpport", envIntOr("OPEN890RC_TCPPORT", radio.DefaultPort), "KNS TCP port for transceiver control and command data (or set OPEN890RC_TCPPORT)")
	voipPort := flag.Int("knsvoipport", envIntOr("OPEN890RC_VOIPPORT", audio.DefaultPort), "KNS VoIP port for VoIP/audio (or set OPEN890RC_VOIPPORT)")
	username := flag.String("knsuser", os.Getenv("OPEN890RC_USER"), "KNS username (or set OPEN890RC_USER)")
	password := flag.String("knspass", os.Getenv("OPEN890RC_PASS"), "KNS password (or set OPEN890RC_PASS)")
	admin := flag.Bool("knsadm", envBoolOr("OPEN890RC_ADMIN", false), "KNS user is admin (or set OPEN890RC_ADMIN)")
	speAmpPort := flag.String("speport", os.Getenv("OPEN890RC_SPEPORT"), "serial port of an SPE Expert PA, e.g. /dev/cu.usbserial-1430 (or set OPEN890RC_SPEPORT) — optional, can also be set from the web UI's setup dialog")
	speAmpBaud := flag.Int("spebaud", envIntOr("OPEN890RC_SPEBAUD", spe.DefaultBaud), "baud rate for the SPE Expert serial port (or set OPEN890RC_SPEBAUD)")
	kpa500Port := flag.String("kpa500port", os.Getenv("OPEN890RC_KPA500PORT"), "serial port of an Elecraft KPA-500 PA, e.g. /dev/cu.usbserial-1430 (or set OPEN890RC_KPA500PORT) — optional, can also be set from the web UI's setup dialog")
	kpa500Baud := flag.Int("kpa500baud", envIntOr("OPEN890RC_KPA500BAUD", kpa500.DefaultBaud), "baud rate for the Elecraft KPA-500 serial port (or set OPEN890RC_KPA500BAUD)")
	configFile := flag.String("config", "open890rc-config.json", "file remembering the settings made in the web UI (KNS connection incl. password, PA, PROC, equalizers)")
	addUser := flag.String("adduser", "", "create a web login on the console (asks for name, admin and password), then exit")
	usersFile := flag.String("usersfile", "open890rc-users.json", "file with the web login users (password hashes); browsers outside the local network must log in, local ones manage the users in the UI")
	webAddr := flag.String("web", ":8080", "address for the web interface")
	lanHTTPSPort := flag.String("lan-https-port", "443", "also serve https on this port on the LAN addresses of this machine (not tailscale, not loopback), so the bare name works; \"off\" = only -web")
	httpRedirect := flag.String("http-redirect", ":80", "answer plain http on this address with a redirect to https, so a bare name typed into a browser works; \"off\" = none")
	noTLS := flag.Bool("no-tls", false, "serve plain HTTP instead of HTTPS (RX audio needs a secure context, so only useful when every client is literally \"localhost\")")
	certFile := flag.String("tls-cert", "open890rc-cert.pem", "path to cache the generated self-signed certificate")
	keyFile := flag.String("tls-key", "open890rc-key.pem", "path to cache the generated self-signed certificate's key")
	// Neither a flag nor an OPEN890RC_* env var was used — nothing at all is
	// configured yet, as opposed to e.g. -knsadm alone with everything else
	// left at defaults, which still counts as "configured" and gets the
	// regular banner instead.
	noConfigGiven := len(os.Args) == 1 &&
		os.Getenv("OPEN890RC_IP") == "" &&
		os.Getenv("OPEN890RC_TCPPORT") == "" &&
		os.Getenv("OPEN890RC_VOIPPORT") == "" &&
		os.Getenv("OPEN890RC_USER") == "" &&
		os.Getenv("OPEN890RC_PASS") == "" &&
		os.Getenv("OPEN890RC_ADMIN") == "" &&
		os.Getenv("OPEN890RC_SPEPORT") == "" &&
		os.Getenv("OPEN890RC_SPEBAUD") == "" &&
		os.Getenv("OPEN890RC_KPA500PORT") == "" &&
		os.Getenv("OPEN890RC_KPA500BAUD") == ""
	// "-adduser" as the last argument has no value: the flag package would only print "flag needs an argument" plus the
	// whole usage list, so give a short hint instead
	if n := len(os.Args); n > 1 && (os.Args[n-1] == "-adduser" || os.Args[n-1] == "--adduser") {
		fmt.Fprintln(os.Stderr, "adduser: login name missing, example: open890rc -adduser HB9INA")
		os.Exit(2)
	}
	flag.Parse()
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "adduser" && f.Value.String() == "" {
			fmt.Fprintln(os.Stderr, "adduser: login name missing, example: open890rc -adduser HB9INA")
			os.Exit(2)
		}
	})
	cfgStore := config.Open(*configFile)
	web.SetUsersFile(*usersFile)
	if *addUser != "" {
		if err := web.AddUserInteractive(*addUser, os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "adduser:", err)
			os.Exit(1)
		}
		return
	}
	log.SetOutput(io.MultiWriter(os.Stderr, web.DebugLog)) // console + the Debug tab of the user window

	// Go's flag package stops parsing at the first non-flag argument — a
	// boolean flag like -knsadm given WITH a value but no "=" (e.g. "-knsadm
	// enabled" instead of just "-knsadm", or "-knsadm=true") sets -knsadm
	// true and then treats "enabled" itself as that first non-flag argument,
	// silently ending parsing right there: every flag after it (e.g. -web)
	// is never even looked at and quietly keeps its default. Live-reported
	// (2026-09-29): -web appeared to have no effect at all when given after
	// exactly this kind of -knsadm usage — not a bug in how -web itself is
	// applied, just parsing having already stopped before reaching it.
	if flag.NArg() > 0 {
		log.Printf(
			"main: ignoring unrecognized command-line argument(s) %v — flag parsing stops at the first one, so any flags meant to come after it (like -web) were never applied. A boolean flag such as -knsadm takes no value: write it alone (\"-knsadm\"), not with one (\"-knsadm enabled\").",
			flag.Args(),
		)
	}

	scheme := "https"
	if *noTLS {
		scheme = "http"
	}
	_, webPort, err := net.SplitHostPort(*webAddr)
	if err != nil {
		webPort = *webAddr
	}
	webURL := fmt.Sprintf("%s://%s:%s", scheme, web.PreferredLocalIP(), webPort)
	if noConfigGiven {
		printNoConfigBanner(webURL)
	} else {
		printBanner(webURL)
	}

	st := state.New()
	h := hub.New()
	rm := &radioManager{}
	txm := &txSenderManager{}
	arm := &audioReceiverManager{}

	broadcastState := func() {
		snap, err := json.Marshal(st.Snapshot())
		if err != nil {
			log.Printf("main: marshaling state: %v", err)
			return
		}
		h.Broadcast(snap)
	}

	// Server-Auslastung im Traffic-Fenster (Nutzer-Wunsch, 2026-11-30): CPU-
	// Last (1-Minuten-Mittel aus /proc/loadavg, auf die Kernzahl bezogen) und
	// RAM-Auslastung (aus /proc/meminfo) — Linux-spezifisch (einziges
	// Zielsystem ist der Pi), auf anderen Betriebssystemen (lokale
	// Entwicklung) liefert readSysLoad einfach ok=false und es wird
	// nichts gesendet. Eigener leichter Broadcast statt Teil von
	// broadcastState/Snapshot, da dieser sonst bei jedem S-Meter-Update
	// (mehrmals/Sekunde) unnötig /proc neu lesen würde.
	go func() {
		for range time.Tick(3 * time.Second) {
			cpuPct, ramPct, ok := readSysLoad()
			if !ok {
				continue
			}
			msg := map[string]any{"type": "serverLoad", "cpu": cpuPct, "ram": ramPct}
			// Server temperature, shown as its own row under RAM when
			// available (Nutzer-Wunsch, 2026-12-02) — a Raspberry Pi always
			// has this, a dev machine without a thermal_zone0 simply doesn't
			// get the field at all, same "cosmetic, skip if absent" spirit
			// as readSysLoad's own ok=false above.
			if tempC, ok := readServerTempC(); ok {
				msg["temp"] = tempC
			}
			payload, _ := json.Marshal(msg)
			h.Broadcast(payload)
		}
	}()

	// Auto Power OFF (Nutzer-Wunsch, 2026-11-07): "the radio just sits there
	// unused" when nobody's connected — an optional idle timeout that
	// switches it off itself (also switching the PA off first, same as the
	// manual "TS890 ausschalten" button — see radioPower further down,
	// which this reuses outright) once BOTH nobody is connected AND there's
	// been no front-panel activity for that many minutes (0 = off, never
	// triggers). See isAutoOffNoise's own comment for what counts as
	// "activity", and the idle-timeout ticker further down (near
	// radioPower, where remoteActive is in scope) for the actual check.
	var autoOffMinutes atomic.Int64
	if data, ok := cfgStore.Read("autooff"); ok {
		var c struct {
			Minutes int `json:"minutes"`
		}
		if json.Unmarshal(data, &c) == nil && c.Minutes >= 0 && c.Minutes <= 999 {
			autoOffMinutes.Store(int64(c.Minutes))
		}
	}
	st.SetAutoOffMinutes(int(autoOffMinutes.Load()))
	setAutoOffMinutes := func(minutes int) error {
		if minutes < 0 {
			minutes = 0
		}
		if minutes > 999 {
			minutes = 999
		}
		autoOffMinutes.Store(int64(minutes))
		st.SetAutoOffMinutes(minutes)
		data, _ := json.Marshal(struct {
			Minutes int `json:"minutes"`
		}{minutes})
		if err := cfgStore.Write("autooff", data); err != nil {
			log.Printf("main: saving Auto Power OFF setting to %s failed: %v", *configFile, err)
		}
		broadcastState()
		return nil
	}

	// TX audio level, labeled "MIC PCM Scaling Faktor" in the UI (Nutzer-
	// Wunsch, 2026-11-29, after comparing a packet capture of the official
	// Kenwood app's own TX audio against ours): internal/audio/tx.go's
	// TXAttenuation was a blindly-inherited open890 constant, never actually
	// measured against real hardware/software — now adjustable live instead
	// of a fixed compile-time value, as a single global setting (every
	// connected browser's TX audio goes through the same TXSender, so this
	// can't be per-browser like the client-side Mic Gain slider). Tenths of
	// a percent of full scale (originally 90 = 9.0%, the ballpark measured
	// from that capture; raised to 300 = 30.0%, then settled at 150 = 15.0%
	// on Nutzer-Wunsch, 2026-11-30). Voice message recording used this same
	// value too at first, but got its own fixed 9.0% override while actually
	// recording on Nutzer-Wunsch 2026-12-01 (see voiceMsgRecAttenuation
	// below) — this remains the value every other TX (live and recording
	// once it stops) uses.
	var txAttenTenths atomic.Int64
	txAttenTenths.Store(150)
	if data, ok := cfgStore.Read("txaudio"); ok {
		var c struct {
			Tenths int `json:"tenths"`
		}
		if json.Unmarshal(data, &c) == nil && c.Tenths >= 1 && c.Tenths <= 500 {
			txAttenTenths.Store(int64(c.Tenths))
		}
	}
	st.SetTXAttenTenths(int(txAttenTenths.Load()))
	applyTxAttenDefault := func() {
		if sender := txm.current(); sender != nil {
			sender.SetAttenuation(float64(txAttenTenths.Load()) / 1000)
		}
	}
	// TX Message recording gets its OWN fixed attenuation (Nutzer-Wunsch,
	// 2026-12-01: "bei aufnahmen von TX messages den PCM scaling factor auf
	// 9 stellen. beim verlassen des menüs wieder auf den gesetzten wert im
	// server setup [zurücksetzen]") — overrides the configured
	// txAttenTenths on the shared TXSender for as long as a recording is
	// running, WITHOUT touching/persisting the configured value itself;
	// applyTxAttenDefault (above) puts the configured value back, called
	// both when a recording stops and (as a safety net, in case the overlay
	// is closed mid-recording) when the TX Message overlay itself closes.
	const voiceMsgRecAttenuation = 0.09
	applyVoiceMsgRecAttenuation := func() {
		if sender := txm.current(); sender != nil {
			sender.SetAttenuation(voiceMsgRecAttenuation)
		}
	}
	setTxAttenDefault := func(tenths int) error {
		if tenths < 1 {
			tenths = 1
		}
		if tenths > 500 {
			tenths = 500
		}
		txAttenTenths.Store(int64(tenths))
		st.SetTXAttenTenths(tenths)
		applyTxAttenDefault()
		data, _ := json.Marshal(struct {
			Tenths int `json:"tenths"`
		}{tenths})
		if err := cfgStore.Write("txaudio", data); err != nil {
			log.Printf("main: saving TX audio level to %s failed: %v", *configFile, err)
		}
		broadcastState()
		return nil
	}

	pcmHub := hub.New()
	opusHub := hub.New()
	waterfallHub := hub.New()
	audioScopeHub := hub.New()

	// With the PA on, the TS-890's internal AT must stay off (the PA has its
	// own tuner) — enforced here. Reducing the radio's own drive (PC) to stay
	// under a configured ceiling used to be this function's job too, but
	// that's redundant now that the TS-890's own "Transmission Output
	// Limiter" (MAX-Po, "LP2") does real hardware-level limiting per
	// band/mode (Nutzer-Wunsch, 2026-12-09: "eigentlich macht die eigene PWR
	// Reduzierung keinen Sinn wenn der TS890 eine Max-Po Funktion hat") — see
	// enforceMaxPower below, which switches MAX-Po itself on/off with the PA.
	// Radio settings from before the PA went on, restored when it goes off.
	var ampSavedMu sync.Mutex
	var ampSavedValid bool
	var ampSavedAT bool
	var lastATCorrection atomic.Int64
	enforceAmpTuner := func() {
		_, ampOn := st.PowerAndAmp()
		if !ampOn {
			return
		}
		conn := rm.current()
		if conn == nil {
			return
		}
		if t := st.Tuner(); t.TXEnabled {
			now := time.Now().UnixMilli()
			if now-lastATCorrection.Load() >= 500 {
				lastATCorrection.Store(now)
				if err := conn.Send(cat.EncodeTuner(false, t.TuningActive)); err != nil {
					log.Printf("main: switching AT off for PA failed: %v", err)
				} else {
					log.Println("main: PA on, switched the TS-890's internal AT off")
				}
			}
		}
	}

	// TS-890's own Transmission Output Limiter ("MAX-Po", "LP2") mirrors the
	// PA's OPERATE state (not merely on/standby any more, Nutzer-Wunsch
	// 2026-12-10: "automatische Aktivierung ... soll erst kommen wenn eine
	// angeschlossene PA in OPERATING geht" -- a PA just sitting in STANDBY
	// isn't drawing drive, so there's nothing to guard against yet, and the
	// user is free to switch MAX-Po manually while in STANDBY). Once the PA
	// DOES enter OPERATE, this mirrors the on/off side of it: see
	// ensureMaxPowerConfirmed below for the other, more important half --
	// going INTO operate must not let the PA key up before MAX-Po is
	// actually confirmed on by the radio, which this reactive mirror alone
	// (always one poll cycle behind the PA's own status) cannot guarantee.
	// Not left switchable off again while the PA is still operating (see
	// SetMaxPowerLimiter's own guard further below) -- no independent
	// baseline to restore when the PA leaves OPERATE: "off" is the desired
	// value whenever it isn't, exactly like LA1.
	var lastMaxPowerOn atomic.Int32
	enforceMaxPower := func() {
		if st.Snapshot().AmpPort == "" {
			return
		}
		operate := st.AmpOperate()
		conn := rm.current()
		if conn == nil {
			return
		}
		want := int32(1)
		if operate {
			want = 2
		}
		if lastMaxPowerOn.Load() == want {
			return
		}
		if err := conn.Send(cat.EncodeMaxPowerLimiter(operate)); err != nil {
			log.Printf("main: setting TS-890 Transmission Output Limiter (MAX-Po) failed: %v", err)
			return
		}
		lastMaxPowerOn.Store(want)
		log.Printf("main: PA %s, TS-890 Transmission Output Limiter (MAX-Po) set to %s", map[bool]string{true: "operating", false: "not operating"}[operate], map[bool]string{true: "ON", false: "OFF"}[operate])
	}

	// maxPowerConfirmTimeout: how long ampToggleOper (below) waits for the TS-890 to
	// echo back LP21 (MAX-Po confirmed ON) before giving up and refusing to let the PA
	// enter OPERATE at all (Nutzer-Wunsch 2026-12-10: "sichergestellt werden das die
	// PA erst auf OPER geht wenn MaxPO am TS890 bestätigt ist um eine Übersteuerung mit
	// zuviel Leistung in jedem Fall zu vermeiden"). Not measured against the real
	// radio -- a generous but bounded safety margin, same spirit as the PA-TUNE LED-wait
	// loop further below.
	const maxPowerConfirmTimeout = 3 * time.Second
	// ensureMaxPowerConfirmed is the actual safety interlock: called from ampToggleOper
	// right BEFORE it would command the PA into OPERATE, never after. enforceMaxPower
	// above is purely reactive (runs after a PA status poll already reports a new
	// operate state) and so cannot by itself guarantee MAX-Po is on before the PA keys
	// up -- this instead sends LP21 and actively waits for the radio's own LP21 reply
	// (state.maxPowerLimiterOn, set from cat.ParseMaxPowerLimiter) before returning nil,
	// or an error if that confirmation never arrives, which ampToggleOper then uses to
	// refuse the OPERATE command outright (the PA stays in STANDBY).
	ensureMaxPowerConfirmed := func() error {
		if st.Snapshot().MaxPowerLimiterOn {
			lastMaxPowerOn.Store(2) // already confirmed on, e.g. the user switched it on manually first
			return nil
		}
		conn := rm.current()
		if conn == nil {
			return fmt.Errorf("not connected to radio")
		}
		if err := conn.Send(cat.EncodeMaxPowerLimiter(true)); err != nil {
			return fmt.Errorf("enabling MAX-Po failed: %w", err)
		}
		deadline := time.Now().Add(maxPowerConfirmTimeout)
		for time.Now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
			if st.Snapshot().MaxPowerLimiterOn {
				lastMaxPowerOn.Store(2)
				log.Println("main: MAX-Po confirmed ON by the TS-890, PA may enter OPERATE")
				return nil
			}
		}
		return fmt.Errorf("MAX-Po Bestätigung vom TS890 blieb aus, PA bleibt in STANDBY")
	}

	// TS-890's own "Linear Amplifier" menu item (LA1, Nutzer-Wunsch
	// 2026-11-05): mirrors the PA's on/off state exactly — OFF whenever the
	// PA isn't on, ON the moment it is. No independent baseline to restore
	// on PA-off/disconnect (unlike AT/power above): "off" IS the desired
	// value whenever there's no PA, so there's nothing to go back to.
	// Edge-triggered via lastLinearAmpOn (tri-state: 0 unknown/never sent,
	// 1 sent OFF, 2 sent ON) so a steady state doesn't resend on every
	// status line — same looseness as lastPowerCorrection above (check-
	// then-act across goroutines, not mutex-guarded; worst case is one
	// redundant resend, never a wrong value, since enforceLinearAmp is
	// idempotent per call).
	//
	// GUARD (Nutzer-Wunsch 2026-12-07): some operators run a PA we don't
	// integrate at all (neither SPE nor RF2K-S configured here), often
	// wired so LA1 itself switches an external relay/PA by hand. For them
	// AmpOn is simply always false (nothing ever reports a PA as "on"),
	// which used to mean this function would still force LA1 to OFF right
	// after every radio connect — silently flipping their relay off even
	// though no PA backend of ours is involved at all. st.Snapshot().AmpPort
	// is "" exactly when neither connectAmp (SPE) nor connectRF2K has an
	// actually open connection (both clear it on disconnect, set it on
	// connect) -- skip touching LA1 entirely whenever that's the case, so a
	// value the user set by hand (or left on from before this process even
	// started) is left alone for as long as neither backend is in use.
	var lastLinearAmpOn atomic.Int32
	enforceLinearAmp := func() {
		if st.Snapshot().AmpPort == "" {
			return
		}
		_, ampOn := st.PowerAndAmp()
		conn := rm.current()
		if conn == nil {
			return
		}
		want := int32(1)
		if ampOn {
			want = 2
		}
		if lastLinearAmpOn.Load() == want {
			return
		}
		if err := conn.Send(cat.EncodeLinearAmp(ampOn)); err != nil {
			log.Printf("main: setting TS-890 Linear Amplifier menu (LA1) failed: %v", err)
			return
		}
		lastLinearAmpOn.Store(want)
		log.Printf("main: PA %s, TS-890 Linear Amplifier menu (LA1) set to %s", map[bool]string{true: "on", false: "off"}[ampOn], map[bool]string{true: "ON", false: "OFF"}[ampOn])
	}

	// TX SWR protection (Nutzer-Wunsch 2026-11-05): aborts TX the instant SWR
	// exceeds 3:1, EXCEPT during a TUNE cycle (TS-890's own AT or the PA's —
	// SWR is naturally bad there, by design, not a fault). Uses the PA's own
	// reported SWR (reflects the antenna side, past the amp) while it's on,
	// the radio's own SWR meter (RM2, via swrFromRaw) otherwise — same
	// precedence the SWR bar itself already uses (app.js meterValues), so
	// what trips this is exactly what the bar on screen would show.
	// swrTripped is re-armed the moment TX ends, so one trip doesn't
	// permanently latch the radio into refusing to transmit.
	var swrTripped atomic.Bool
	// swrProtectLimitTenths: the trip point, as tenths of the SWR ratio
	// (originally 30 = 3.0:1, the first hardcoded default; raised to
	// 35 = 3.5:1 on Nutzer-Wunsch, 2026-11-30) — same scaled-integer
	// convention as txAttenTenths above, now adjustable via the "TX/SWR
	// Protection" slider in Server Settings (Nutzer-Wunsch, 2026-11-30:
	// "ist die einstellbar?"), range 1.5:1-6.0:1 (15-60 tenths).
	var swrProtectLimitTenths atomic.Int64
	swrProtectLimitTenths.Store(35)
	// swrProtectEnabled: whether the whole feature is enforced at all
	// (Nutzer-Wunsch 2026-12-10, "Option um SWR protection aus/anzuschalten
	// hinzufügen") — default true, since the feature was always-on before
	// this flag existed and should keep working for anyone who never
	// touches the new checkbox.
	var swrProtectEnabled atomic.Bool
	swrProtectEnabled.Store(true)
	type swrProtectConfig struct {
		Tenths int `json:"tenths"`
		// Pointer so an older config file (written before this flag existed)
		// reads back as nil, not false -- which would otherwise silently
		// turn protection off for everyone already using it.
		Enabled *bool `json:"enabled"`
	}
	if data, ok := cfgStore.Read("swrprotect"); ok {
		var c swrProtectConfig
		if json.Unmarshal(data, &c) == nil {
			if c.Tenths >= 15 && c.Tenths <= 60 {
				swrProtectLimitTenths.Store(int64(c.Tenths))
			}
			if c.Enabled != nil {
				swrProtectEnabled.Store(*c.Enabled)
			}
		}
	}
	st.SetSWRProtectLimit(float64(swrProtectLimitTenths.Load()) / 10)
	st.SetSWRProtectEnabled(swrProtectEnabled.Load())
	saveSWRProtectConfig := func() {
		enabled := swrProtectEnabled.Load()
		data, _ := json.Marshal(swrProtectConfig{Tenths: int(swrProtectLimitTenths.Load()), Enabled: &enabled})
		if err := cfgStore.Write("swrprotect", data); err != nil {
			log.Printf("main: saving SWR protection config to %s failed: %v", *configFile, err)
		}
	}
	setSWRProtectLimit := func(tenths int) error {
		if tenths < 15 {
			tenths = 15
		}
		if tenths > 60 {
			tenths = 60
		}
		swrProtectLimitTenths.Store(int64(tenths))
		st.SetSWRProtectLimit(float64(tenths) / 10)
		saveSWRProtectConfig()
		broadcastState()
		return nil
	}
	setSWRProtectEnabled := func(enabled bool) error {
		swrProtectEnabled.Store(enabled)
		st.SetSWRProtectEnabled(enabled)
		if !enabled {
			swrTripped.Store(false) // don't leave a stale trip latched while the feature is off
		}
		saveSWRProtectConfig()
		broadcastState()
		return nil
	}
	enforceSWRProtection := func() {
		if !swrProtectEnabled.Load() {
			return
		}
		snap := st.Snapshot()
		if !(snap.TX || snap.AmpTX) {
			swrTripped.Store(false)
			return
		}
		if snap.Tuning || snap.AmpTuning {
			return // TUNE cycles are exempt: a bad SWR there is expected, not a fault
		}
		if swrTripped.Load() {
			return // already aborted this TX, wait for it to end before re-arming
		}
		swr := swrFromRaw(snap.SWRMeter)
		if snap.AmpOn {
			swr = snap.AmpSWR
		}
		limit := float64(swrProtectLimitTenths.Load()) / 10
		if swr <= limit {
			return
		}
		swrTripped.Store(true)
		if conn := rm.current(); conn != nil {
			if err := conn.Send("RX"); err != nil {
				log.Printf("main: SWR protection: aborting TX failed: %v", err)
			}
		}
		log.Printf("main: SWR protection tripped (SWR %.1f > %.1f:1), TX aborted", swr, limit)
		// limit included so the client can show the actual configured trip point that fired,
		// not a hardcoded guess (Nutzer-Wunsch 2026-12-10: "Diese Message anpassen auf den
		// eingestellten Wert").
		if payload, err := json.Marshal(map[string]any{"type": "txSwrAbort", "limit": limit}); err == nil {
			h.Broadcast(payload)
		}
	}

	// Power status replies ("PS0"/"PS1") for radioPower, see there.
	psReplies := make(chan string, 8)
	// "MS0<P2><P3>" replies (TX audio source for SEND/PTT), see applyTXSource.
	msReplies := make(chan string, 4)
	// "PR0<n>" / "PR1<n>" / "PL<in><out>" replies, see applyProcSettings.
	prReplies := make(chan string, 4)
	pr1Replies := make(chan string, 4)
	plReplies := make(chan string, 4)
	// "EQT0<n>" replies (TX equalizer on/off), see forceTXEQOff.
	eqReplies := make(chan string, 4)
	// "EQR0<n>" replies (RX equalizer on/off), see forceRXEQOff.
	eqRxReplies := make(chan string, 4)
	// "EQT1<n>" / "EQR1<n>" replies (selected TX/RX equalizer effect), see syncEQEffect.
	eqEffReplies := make(chan string, 4)
	eqRxEffReplies := make(chan string, 4)
	// "MO0<n>" replies (TX monitor on/off), see forceTXMonOff.
	txMonReplies := make(chan string, 4)
	// "BS3<n>" replies (band scope mode), see applyBandScopeCenter.
	bs3Replies := make(chan string, 4)
	// "BSA<n>" replies (band scope averaging), see applyBandScopeAveraging.
	bsaReplies := make(chan string, 4)
	// "FM2<nn>" / "FM3<nn><11-digit Hz>" replies (frequency marker list), see refreshMarkers.
	fm2Replies := make(chan string, 4)
	fm3Replies := make(chan string, 8)
	// Mode-change hook for the TX/RX equalizers (set further down, after the
	// equalizer state exists).
	var onModeChanged func()
	// TX-confirmed hook for the TX-triggered VoIP stream reset (set further
	// down, after that machinery exists) — see its own assignment for why.
	var onRadioTXConfirmed func(radioTX bool)

	// Every message from the radio is read and dispatched by ONE goroutine
	// (radio.Conn's readLoop calls onMsg synchronously, one message at a
	// time, before reading the next). Band-scope ("##DD2") lines are cheap
	// to dispatch (a non-blocking hub broadcast), but a normal status line
	// (S-meter, PC, SWR, TX flag, ...) triggers st.Update + broadcastState,
	// a full JSON marshal of the whole snapshot plus a fan-out to every /ws
	// client — synchronously, on that same goroutine. The radio sends a
	// burst of exactly these status lines around every TX/RX transition, so
	// that burst could delay dispatch of a "##DD2" line interleaved right
	// behind it, which showed up as the waterfall stuttering around TX/RX
	// switching. Moving the non-urgent state processing to its own
	// goroutine keeps onMsg itself fast, so a slow burst there can never
	// delay the next band-scope line.
	// Beep volume ("EX00100") answers, read by muteBeep further down.
	beepReplies := make(chan string, 8)
	// Whether any browser shows the audio scope (DD11), re-sent after every (re)connect.
	var audioScopeWanted atomic.Bool
	// Auto Power OFF (Nutzer-Wunsch, 2026-11-07): "unix ms of the last
	// meaningful change" — updated below on every genuine, non-noise state
	// change (isAutoOffNoise's own comment), regardless of what caused it.
	// While a browser client is connected, something here keeps resetting
	// almost constantly anyway (any command sent echoes back as a change),
	// so the radio never looks idle while attended; declared this early so
	// it's in scope for this goroutine, which starts before remoteActive
	// further down exists — the idle-timeout ticker (also further down,
	// where remoteActive and the configured minutes ARE in scope) is what
	// actually decides whether being idle this long, with nobody connected,
	// should power the radio off.
	var lastActivity atomic.Int64
	lastActivity.Store(time.Now().UnixMilli())
	stateMsgs := make(chan string, 128)
	go func() {
		for msg := range stateMsgs {
			changed := st.Update(msg)
			if changed {
				broadcastState()
				if onRadioTXConfirmed != nil {
					radioTX, _, _ := st.TXFlags()
					onRadioTXConfirmed(radioTX)
				}
			}
			if changed && !isAutoOffNoise(msg) {
				lastActivity.Store(time.Now().UnixMilli())
			}
			enforceAmpTuner()
			enforceMaxPower()
			enforceLinearAmp()
			enforceSWRProtection()

			// The radio's "MG" query returns a stale, frozen mic-gain value
			// the whole time PROC is on — a SET still applies underneath,
			// but only shows up in a query once PROC is off (verified live:
			// setting MG while PROC was on echoed the old value, yet
			// appeared correctly the moment PROC was switched off). Refresh
			// it right when it becomes trustworthy and relevant (the UI now
			// shows the MIC slider).
			if strings.HasPrefix(msg, "OM0") && onModeChanged != nil {
				onModeChanged()
			}
			if enabled, err := cat.ParseProc(msg); err == nil && !enabled {
				if conn := rm.current(); conn != nil {
					if err := conn.Send("MG"); err != nil {
						log.Printf("main: refreshing mic gain after PROC off failed: %v", err)
					}
				}
			}
		}
	}()

	// Audio scope lines are forwarded to the browsers at most every 40 ms (the radio sends about 8 a second,
	// measured 2026-10-30; the limit only guards against a faster stream).
	var dd3Last atomic.Int64 // unix nanoseconds of the last forwarded line
	onMsg := func(msg string) {
		// Scope lines first and before every other check: they are by far the most frequent messages.
		// Band scope lines are high-frequency data, not part of the JSON state snapshot: relayed straight
		// to their own hub instead of through st.Update. Audio scope lines (only while a browser shows
		// the scope, see SetAudioScope) go the same way.
		if strings.HasPrefix(msg, "##DD") {
			if line, ok := cat.ParseBandScopeLine(msg); ok {
				waterfallHub.Broadcast(line)
				return
			}
			if line, ok := cat.ParseAudioScopeLine(msg); ok {
				if now := time.Now().UnixNano(); now-dd3Last.Load() >= int64(40*time.Millisecond) {
					dd3Last.Store(now)
					audioScopeHub.Broadcast(line)
				}
				return
			}
		}
		if strings.HasPrefix(msg, "EX00100") {
			select {
			case beepReplies <- msg:
			default:
			}
		}
		if len(msg) == 5 && strings.HasPrefix(msg, "EQT0") {
			select {
			case eqReplies <- msg:
			default:
			}
		}
		if len(msg) == 5 && strings.HasPrefix(msg, "EQT1") {
			select {
			case eqEffReplies <- msg:
			default:
			}
		}
		if len(msg) == 5 && strings.HasPrefix(msg, "EQR1") {
			select {
			case eqRxEffReplies <- msg:
			default:
			}
		}
		if len(msg) == 5 && strings.HasPrefix(msg, "EQR0") {
			select {
			case eqRxReplies <- msg:
			default:
			}
		}
		if len(msg) == 4 && strings.HasPrefix(msg, "MO0") {
			select {
			case txMonReplies <- msg:
			default:
			}
		}
		if len(msg) == 4 && strings.HasPrefix(msg, "PR0") {
			select {
			case prReplies <- msg:
			default:
			}
		}
		if len(msg) == 4 && strings.HasPrefix(msg, "PR1") {
			select {
			case pr1Replies <- msg:
			default:
			}
		}
		if len(msg) == 8 && strings.HasPrefix(msg, "PL") {
			select {
			case plReplies <- msg:
			default:
			}
		}
		if len(msg) == 5 && strings.HasPrefix(msg, "MS0") {
			select {
			case msReplies <- msg:
			default:
			}
		}
		if len(msg) == 4 && strings.HasPrefix(msg, "BS3") {
			select {
			case bs3Replies <- msg:
			default:
			}
		}
		if len(msg) == 4 && strings.HasPrefix(msg, "BSA") {
			select {
			case bsaReplies <- msg:
			default:
			}
		}
		if len(msg) == 5 && strings.HasPrefix(msg, "FM2") {
			select {
			case fm2Replies <- msg:
			default:
			}
		}
		if len(msg) == 16 && strings.HasPrefix(msg, "FM3") {
			select {
			case fm3Replies <- msg:
			default:
			}
		}
		// The radio answers a rejected command with "?" (or "E"): worth a log
		// line, otherwise nothing shows that a command was refused.
		if msg == "?" || msg == "E" {
			log.Printf("radio: reply %q", msg)
		}
		// TX message playback status (PB1 <ch> <op> ...): logged so the
		// repeat pause (op 6) and the end of a message (op 0) can be checked
		// against the TX MSG LED (2026-11-08).
		if strings.HasPrefix(msg, "PB1") && len(msg) > 4 {
			log.Printf("radio: < %s", msg)
		}
		// Pop-up message IDs (ME0/ME1) only ever surface as cat.MessageText's
		// mapped text (often generic for a whole ID range, e.g. 10-21 all
		// show "DSP error") — log the raw ID too so a report like "DSP error
		// shows but nothing's actually wrong" (Nutzer-Report, 2026-10-28:
		// happens even sending a TX Message from the front panel, which
		// shows nothing on its own screen) can be tied to the EXACT 3-digit
		// code instead of just "somewhere in that range".
		// 0 (message cleared) and 8/9/10 (routine status of TX message recording and
		// playback, nothing shown by the radio) are not logged: they came with every
		// TX message action and drowned the log (Nutzer-Wunsch 2026-10-30).
		if _, id, err := cat.ParseMessageID(msg); err == nil && !(id == 7 && st.VoiceRecRecent()) && id != 0 && id != 8 && id != 9 && id != 10 {
			log.Printf("radio: pop-up message %q (text: %q)", msg, cat.MessageText(id))
		}
		if strings.HasPrefix(msg, "PS") && len(msg) >= 3 {
			select {
			case psReplies <- msg:
			default:
			}
		}

		// Everything else (state updates, PA enforcement, EQ/mic-gain
		// follow-ups) is handled off this goroutine — see the comment on
		// stateMsgs above for why.
		stateMsgs <- msg
	}

	opusEncoder, err := audio.NewOpusEncoder()
	if err != nil {
		log.Fatalf("creating opus encoder: %v", err)
	}

	// opusEncoder is shared by two independent callers once TX relay is
	// wired in below: the radio's own readLoop goroutine (via onPCM) and
	// whichever browser connection currently owns TX (via handleTXAudioWS,
	// a different goroutine per claimTXAudio). OpusEncoder is explicitly
	// documented as not safe for concurrent use (it reuses an internal
	// scratch buffer) — same lesson as radio.Conn's write mutex and
	// TXSender's own mutex, a shared mutable resource needs serialized
	// access the moment more than one goroutine can reach it.
	var opusEncMu sync.Mutex

	// broadcastRXAudio fans one raw little-endian 16-bit PCM frame out to
	// every browser on the RX audio stream (PCM as-is, Opus-encoded only if
	// anyone is actually subscribed to it). Used both for real RX audio
	// from the radio (onPCM below) and, once wired into txAudio.Relay
	// further down, to echo a transmitting client's own mic audio to every
	// other connected client — the link is simplex, so there is no real RX
	// audio to talk over while someone is sending anyway (Nutzer-Wunsch,
	// 2026-10-14: mix into the existing stream instead of a separate
	// monitor channel).
	broadcastRXAudio := func(pcm []byte) {
		pcmHub.Broadcast(pcm)
		if opusHub.Len() > 0 {
			opusEncMu.Lock()
			packet, err := opusEncoder.Encode(pcm)
			opusEncMu.Unlock()
			if err != nil {
				log.Printf("audio: opus encode failed: %v", err)
			} else {
				opusHub.Broadcast(packet)
			}
		}
	}

	// lastReportedLost is only ever touched from onPCM, which the currently
	// active Receiver's single readLoop goroutine calls one packet at a
	// time (the old one is always closed before a new one starts, see
	// connectRadio below) — safe without its own lock.
	var lastReportedLost uint64
	// Forward-declared (same pattern as radioManager's conn in connectRadio's
	// onClose) — onPCM, defined now but only actually called once a radio
	// connection exists, needs srv.TXAudioActive() below; srv itself is only
	// constructed much further down, after txAudio (which closes over onPCM
	// indirectly via broadcastRXAudio) is built.
	var srv *web.Server
	onPCM := func(pcm []byte) {
		// While transmitting, the link is simplex (no real RX content), but
		// the radio's own LAN audio output was found to keep streaming RTP
		// packets at the normal real-time cadence regardless — broadcasting
		// those alongside the new TX-audio relay below roughly doubled the
		// data rate into the RX hubs during TX, growing a listening
		// client's playback backlog continuously and triggering frequent
		// buffer trims, heard as distortion/dropouts (Nutzer-Report,
		// 2026-10-14: "rx audio: browser buffer trimmed" firing about once
		// a second for the whole duration of a TX). Skipping the
		// radio-origin broadcast during TX leaves only the mic relay
		// feeding the hubs — a single real-time stream again.
		//
		// BUT only while the mic relay is actually the one feeding them
		// (srv.TXAudioActive(), see its own comment) — a TX Message send
		// (PB1<ch>5/RE1) also sets radioTX, but nothing streams mic audio
		// for one, so blanket-skipping here left listeners hearing nothing
		// at all for its whole duration (Nutzer-Report, 2026-10-29) even
		// though the radio's LAN audio output keeps carrying it, same as it
		// would carry a TX monitor. srv is nil for a brief window at
		// startup before it's constructed (see its own comment) — treated
		// as "no mic relay", i.e. broadcast normally, the safe default.
		if radioTX, _, _ := st.TXFlags(); !radioTX || srv == nil || !srv.TXAudioActive() {
			broadcastRXAudio(pcm)
		}
		// FT8 decoder (Nutzer-Wunsch 2026-11-30, ported from open705's
		// internal/ft8dec): fed the raw radio-origin RX audio unconditionally
		// (not the TX-skip logic above, which is only about what listening
		// browsers hear) -- it's a no-op while switched off, and a self-
		// transmission wouldn't decode as another station's FT8 anyway, so
		// feeding it during TX too costs nothing.
		if srv != nil {
			srv.FT8Feed(pcm)
		}
		// Checked once per incoming packet (every ~20ms) rather than on a
		// separate timer — cheap (an atomic load), and only actually
		// broadcasts on a change, which real packet loss is rare enough
		// that this doesn't add meaningful broadcast traffic.
		if lost := arm.lostPackets(); lost != lastReportedLost {
			lastReportedLost = lost
			st.SetRxAudioLost(lost)
			broadcastState()
		}
	}

	// Diagnostic for the "Klatschen" (2026-10-11): audio packets that did not reach a
	// browser because its queue was full (server -> browser too slow). Logged only
	// when it happened; the matching radio -> server check is in internal/audio.
	go func() {
		var lastPCM, lastOpus uint64
		for range time.Tick(10 * time.Second) {
			p, o := pcmHub.Dropped(), opusHub.Dropped()
			if p != lastPCM || o != lastOpus {
				log.Printf("audio: packets dropped for slow browser clients, last 10 s: PCM %d, Opus %d", p-lastPCM, o-lastOpus)
				lastPCM, lastOpus = p, o
			}
		}
	}()

	// TX audio source ("MS" command). Remote TX sends its audio over LAN, so
	// while we are connected the radio must take SEND/PTT audio from the LAN
	// (rear, P3=3) with the front microphone off (P2=0). The settings found at
	// connect time are put back when we let go (disconnect, power off,
	// shutdown). Default if they could not be read: microphone + LAN.
	var txSrcMu sync.Mutex
	txSrcOrig := "13" // P2 (front) + P3 (rear) as found on the radio
	txSrcApplied := false
	applyTXSource := func(conn *radio.Conn) {
		for len(msReplies) > 0 {
			<-msReplies
		}
		if err := conn.Send("MS0"); err != nil {
			return
		}
		var found string
		select {
		case m := <-msReplies:
			found = m[3:]
		case <-time.After(2 * time.Second):
			log.Println("radio: TX audio source (MS) not answered, assuming mic + LAN as the original")
		}
		txSrcMu.Lock()
		// After a reconnect without a restore in between, the radio still
		// holds OUR setting: keep the original found earlier.
		if found != "" && !txSrcApplied {
			txSrcOrig = found
		}
		txSrcApplied = true
		orig := txSrcOrig
		txSrcMu.Unlock()
		log.Printf("radio: TX audio source: front mic off, LAN on (original MS0%s)", orig)
		if err := conn.Send("MS003"); err != nil {
			log.Printf("main: setting TX audio source failed: %v", err)
		}
	}
	restoreTXSource := func(conn *radio.Conn) {
		if conn == nil {
			return
		}
		txSrcMu.Lock()
		applied, orig := txSrcApplied, txSrcOrig
		txSrcApplied = false
		txSrcMu.Unlock()
		if !applied {
			return
		}
		log.Printf("radio: restoring TX audio source MS0%s", orig)
		if conn.Send("MS0"+orig) == nil {
			time.Sleep(150 * time.Millisecond) // let it leave the socket before closing
		}
	}

	// Band scope mode ("BS3"): the waterfall's VFO line and click-to-tune
	// both assume the radio is in "center" mode (see waterfall.js), so the
	// mode found at connect time is forced to center while a browser client
	// is around and put back when we let go (Nutzer-Wunsch, 2026-10-18) —
	// same remember/apply/restore shape as applyTXSource/restoreTXSource
	// above. Default if unreadable: "0" (center) — a reasonable guess, and
	// restoring to it is harmless even if wrong.
	var bs3Mu sync.Mutex
	bs3Orig := "0"
	bs3Applied := false
	applyBandScopeCenter := func(conn *radio.Conn) {
		for len(bs3Replies) > 0 {
			<-bs3Replies
		}
		if err := conn.Send("BS3"); err != nil {
			return
		}
		var found string
		select {
		case m := <-bs3Replies:
			found = m[3:]
		case <-time.After(2 * time.Second):
			log.Println("radio: band scope mode (BS3) not answered, assuming center as the original")
		}
		bs3Mu.Lock()
		// After a reconnect without a restore in between, the radio still
		// holds OUR setting: keep the original found earlier.
		if found != "" && !bs3Applied {
			bs3Orig = found
		}
		bs3Applied = true
		orig := bs3Orig
		bs3Mu.Unlock()
		log.Printf("radio: band scope mode: center (original BS3%s)", orig)
		if err := conn.Send("BS30"); err != nil {
			log.Printf("main: setting band scope center mode failed: %v", err)
		}
	}
	restoreBandScopeMode := func(conn *radio.Conn) {
		if conn == nil {
			return
		}
		bs3Mu.Lock()
		applied, orig := bs3Applied, bs3Orig
		bs3Applied = false
		bs3Mu.Unlock()
		if !applied {
			return
		}
		log.Printf("radio: restoring band scope mode BS3%s", orig)
		conn.Send("BS3" + orig)
	}

	// Band scope averaging ("BSA"): queried and remembered the moment a
	// browser client is around (same trigger as applyBandScopeCenter above,
	// which is effectively "we're about to request/show spectrum data" since
	// DD01 already runs unconditionally from initialQueries regardless of
	// clients), forced OFF for as long as anyone's watching, and put back
	// once the last client leaves (Nutzer-Wunsch, 2026-12-01). Same
	// remember/apply/restore shape as applyBandScopeCenter/
	// restoreBandScopeMode just above. Default if unreadable: "0" (off) —
	// harmless even if wrong.
	var bsaMu sync.Mutex
	bsaOrig := "0"
	bsaApplied := false
	applyBandScopeAveraging := func(conn *radio.Conn) {
		for len(bsaReplies) > 0 {
			<-bsaReplies
		}
		if err := conn.Send(cat.EncodeBandScopeAvgQuery()); err != nil {
			return
		}
		var found string
		select {
		case m := <-bsaReplies:
			found = m[3:]
		case <-time.After(2 * time.Second):
			log.Println("radio: band scope averaging (BSA) not answered, assuming off as the original")
		}
		bsaMu.Lock()
		// After a reconnect without a restore in between, the radio still
		// holds OUR setting: keep the original found earlier.
		if found != "" && !bsaApplied {
			bsaOrig = found
		}
		bsaApplied = true
		orig := bsaOrig
		bsaMu.Unlock()
		log.Printf("radio: band scope averaging: off (original BSA%s)", orig)
		if cmd, err := cat.EncodeBandScopeAvg(0); err == nil {
			if err := conn.Send(cmd); err != nil {
				log.Printf("main: setting band scope averaging off failed: %v", err)
			}
		}
	}
	restoreBandScopeAveraging := func(conn *radio.Conn) {
		if conn == nil {
			return
		}
		bsaMu.Lock()
		applied, orig := bsaApplied, bsaOrig
		bsaApplied = false
		bsaMu.Unlock()
		if !applied {
			return
		}
		log.Printf("radio: restoring band scope averaging BSA%s", orig)
		conn.Send("BSA" + orig)
	}

	// Speech processor (PROC): the PROC on/off state, input/output levels, and
	// effect type (Soft/Hard, "PR1" — a separate command from "PR0" on/off and
	// "PL" levels, see cat.EncodeProcType) found at connect time are put back
	// when we let go. The last choices made in the web UI are remembered
	// (-config, section "proc") and applied to the radio at the next connect (if they
	// differ from what the radio has). Levels are remembered as separate
	// Input/Output wants (not mode-dependent anymore — both are shown and
	// settable directly in the UI's PROC config overlay).
	var procMu sync.Mutex
	procApplied := false
	procOrigOn := false
	procOrigType := false
	procHaveType := false
	procOrigLevels := cat.ProcLevels{}
	procHaveLevels := false
	procWant, procHaveWant := false, false
	procWantType, procHaveWantType := false, false
	procWantIn, procHaveWantIn := 0, false
	procWantOut, procHaveWantOut := 0, false
	if data, ok := cfgStore.Read("proc"); ok {
		var c struct {
			Proc  string `json:"proc"`
			Off   bool   `json:"procOff"` // older files: only "off" was remembered
			Level *int   `json:"level"`   // older files: one value, Output's predecessor
			In    *int   `json:"in"`
			Out   *int   `json:"out"`
			Type  string `json:"type"` // "soft" / "hard"
		}
		if json.Unmarshal(data, &c) == nil {
			// An older file's single "level" seeds both — it predates the
			// Input/Output split, no way to know which one it really meant.
			if c.Level != nil {
				procWantIn, procHaveWantIn = *c.Level, true
				procWantOut, procHaveWantOut = *c.Level, true
			}
			if c.In != nil {
				procWantIn, procHaveWantIn = *c.In, true
			}
			if c.Out != nil {
				procWantOut, procHaveWantOut = *c.Out, true
			}
			switch c.Type {
			case "soft":
				procWantType, procHaveWantType = false, true
			case "hard":
				procWantType, procHaveWantType = true, true
			}
			switch {
			case c.Proc == "on":
				procWant, procHaveWant = true, true
			case c.Proc == "off" || c.Off:
				procWant, procHaveWant = false, true
			}
		}
	}
	// Caller holds procMu.
	writeProcConfig := func() {
		var c struct {
			Proc string `json:"proc,omitempty"`
			In   *int   `json:"in,omitempty"`
			Out  *int   `json:"out,omitempty"`
			Type string `json:"type,omitempty"`
		}
		if procHaveWant {
			c.Proc = "off"
			if procWant {
				c.Proc = "on"
			}
		}
		if procHaveWantIn {
			v := procWantIn
			c.In = &v
		}
		if procHaveWantOut {
			v := procWantOut
			c.Out = &v
		}
		if procHaveWantType {
			c.Type = "soft"
			if procWantType {
				c.Type = "hard"
			}
		}
		data, _ := json.Marshal(c)
		if err := cfgStore.Write("proc", data); err != nil {
			log.Printf("main: saving PROC setting to %s failed: %v", *configFile, err)
		}
	}
	saveProcPref := func(on bool) {
		procMu.Lock()
		defer procMu.Unlock()
		procWant, procHaveWant = on, true
		writeProcConfig()
	}
	saveProcType := func(hard bool) {
		procMu.Lock()
		defer procMu.Unlock()
		procWantType, procHaveWantType = hard, true
		writeProcConfig()
	}
	saveProcLevelIn := func(level int) {
		procMu.Lock()
		defer procMu.Unlock()
		procWantIn, procHaveWantIn = level, true
		writeProcConfig()
	}
	saveProcLevelOut := func(level int) {
		procMu.Lock()
		defer procMu.Unlock()
		procWantOut, procHaveWantOut = level, true
		writeProcConfig()
	}
	applyProcSettings := func(conn *radio.Conn) {
		for len(prReplies) > 0 {
			<-prReplies
		}
		for len(pr1Replies) > 0 {
			<-pr1Replies
		}
		for len(plReplies) > 0 {
			<-plReplies
		}
		var foundOn, haveOn bool
		var foundType, haveType bool
		var foundLevels cat.ProcLevels
		var haveLevels bool
		if conn.Send("PR0") == nil {
			select {
			case m := <-prReplies:
				if on, err := cat.ParseProc(m); err == nil {
					foundOn, haveOn = on, true
				}
			case <-time.After(2 * time.Second):
			}
		}
		if conn.Send("PR1") == nil {
			select {
			case m := <-pr1Replies:
				if hard, err := cat.ParseProcType(m); err == nil {
					foundType, haveType = hard, true
				}
			case <-time.After(2 * time.Second):
			}
		}
		if conn.Send("PL") == nil {
			select {
			case m := <-plReplies:
				if l, err := cat.ParseProcLevels(m); err == nil {
					foundLevels, haveLevels = l, true
				}
			case <-time.After(2 * time.Second):
			}
		}
		procMu.Lock()
		// After a reconnect without a restore in between, the radio still
		// holds OUR setting: keep the original found earlier.
		if !procApplied {
			if haveOn {
				procOrigOn = foundOn
			}
			if haveType {
				procOrigType, procHaveType = foundType, true
			}
			if haveLevels {
				procOrigLevels, procHaveLevels = foundLevels, true
			}
			procApplied = haveOn || haveType || haveLevels
		}
		want, haveWant := procWant, procHaveWant
		wantType, haveWantType := procWantType, procHaveWantType
		wantIn, haveWantIn := procWantIn, procHaveWantIn
		wantOut, haveWantOut := procWantOut, procHaveWantOut
		procMu.Unlock()
		if haveLevels && ((haveWantIn && wantIn != foundLevels.Input) || (haveWantOut && wantOut != foundLevels.Output)) {
			l := foundLevels
			if haveWantIn {
				l.Input = wantIn
			}
			if haveWantOut {
				l.Output = wantOut
			}
			if cmd, err := cat.EncodeProcLevels(l); err == nil {
				log.Printf("radio: applying PROC levels remembered from this tool: %s", cmd)
				if err := conn.Send(cmd); err != nil {
					log.Printf("main: applying PROC levels failed: %v", err)
				}
			}
		}
		if haveWantType && haveType && wantType != foundType {
			cmd, _ := cat.EncodeProcType(wantType)
			log.Printf("radio: applying PROC type remembered from this tool: %s", cmd)
			if err := conn.Send(cmd); err != nil {
				log.Printf("main: applying PROC type failed: %v", err)
			}
		}
		if haveWant && haveOn && want != foundOn {
			cmd, _ := cat.EncodeProc(want)
			log.Printf("radio: applying PROC choice remembered from this tool: %s", cmd)
			if err := conn.Send(cmd); err != nil {
				log.Printf("main: applying PROC choice failed: %v", err)
			}
		}
	}
	restoreProcSettings := func(conn *radio.Conn) {
		procMu.Lock()
		applied := procApplied
		on, levels, haveLevels := procOrigOn, procOrigLevels, procHaveLevels
		procType, haveType := procOrigType, procHaveType
		procApplied = false
		procMu.Unlock()
		if !applied {
			return
		}
		if haveLevels {
			if cmd, err := cat.EncodeProcLevels(levels); err == nil {
				log.Printf("radio: restoring PROC levels %s", cmd)
				conn.Send(cmd)
			}
		}
		if haveType {
			if cmd, err := cat.EncodeProcType(procType); err == nil {
				log.Printf("radio: restoring PROC type %s", cmd)
				conn.Send(cmd)
			}
		}
		cmd, _ := cat.EncodeProc(on)
		log.Printf("radio: restoring PROC state %s", cmd)
		conn.Send(cmd)
	}
	// remoteActive is true exactly while at least one browser client is
	// connected (set by Controls.OnFirstClientConnected, cleared ONLY by
	// Controls.OnAllClientsGone, 15s after the last client leaves — see that
	// function's own comment for why restoreRadioSettings itself must not
	// touch it). Gates every remote-operation override below (PROC/MIC
	// input/TX-EQ/RX-EQ/TX monitor): a plain server<->radio KNS connection on
	// its own — server startup, "KNS auto connect", a radio power-cycle
	// reconnect — must NOT touch the radio at all when nobody is actually
	// operating it remotely (Nutzer-Wunsch, 2026-10-14: "da kein Benutzer
	// aktiv braucht es das ja nicht" — correct, the old code forced these
	// overrides on every KNS dial regardless of client count, which could
	// silently change a purely-local, nobody-watching radio the moment the
	// Pi's auto-connect happened to dial in).
	var remoteActive atomic.Bool

	// Remembered TX/RX equalizer and TX monitor on/off choices (Nutzer-
	// Wunsch, 2026-10-14: "wie PROC persistieren" — same idea as procWant
	// below: the LAST choice made in the web UI, applied to the radio
	// whenever a remote session starts, surviving server restarts. Without
	// this, forceTXEQOff/forceRXEQOff/forceTXMonOff only had eqUserOn/
	// eqRxUserOn/txMonUserOn to go on — purely in-memory for the CURRENT
	// session, cleared on every restore — so turning e.g. RX EQ on, ending
	// the session, and starting a new one later never brought it back; only
	// PROC (which already had this) did. TX-EQ/RX-EQ stay per-mode (matching
	// their own per-mode capture/restore, since the radio genuinely has a
	// separate EQT0/EQR0 state per mode); TX monitor is a single global
	// value (MO0 isn't documented as mode-restricted the way EQT0 is).
	var eqCfg struct {
		TXEq  map[string]bool `json:"txEq"`
		RXEq  map[string]bool `json:"rxEq"`
		TXMon *bool           `json:"txMon"`
		// last equalizer EFFECT (0-8) chosen in this tool, per mode (the curve itself is not stored)
		TXEffect map[string]int `json:"txEffect"`
		RXEffect map[string]int `json:"rxEffect"`
	}
	if data, ok := cfgStore.Read("eq"); ok {
		json.Unmarshal(data, &eqCfg)
	}
	if eqCfg.TXEq == nil {
		eqCfg.TXEq = map[string]bool{}
	}
	if eqCfg.RXEq == nil {
		eqCfg.RXEq = map[string]bool{}
	}
	if eqCfg.TXEffect == nil {
		eqCfg.TXEffect = map[string]int{}
	}
	if eqCfg.RXEffect == nil {
		eqCfg.RXEffect = map[string]int{}
	}
	var eqCfgMu sync.Mutex
	writeEQConfig := func() {
		// Caller holds eqCfgMu.
		data, _ := json.Marshal(eqCfg)
		if err := cfgStore.Write("eq", data); err != nil {
			log.Printf("main: saving TX/RX equalizer and TX monitor preferences to %s failed: %v", *configFile, err)
		}
	}
	saveTXEQPref := func(mode string, on bool) {
		eqCfgMu.Lock()
		defer eqCfgMu.Unlock()
		eqCfg.TXEq[mode] = on
		writeEQConfig()
	}
	saveRXEQPref := func(mode string, on bool) {
		eqCfgMu.Lock()
		defer eqCfgMu.Unlock()
		eqCfg.RXEq[mode] = on
		writeEQConfig()
	}
	saveTXEffectPref := func(mode string, effect int) {
		eqCfgMu.Lock()
		defer eqCfgMu.Unlock()
		eqCfg.TXEffect[mode] = effect
		writeEQConfig()
	}
	saveRXEffectPref := func(mode string, effect int) {
		eqCfgMu.Lock()
		defer eqCfgMu.Unlock()
		eqCfg.RXEffect[mode] = effect
		writeEQConfig()
	}
	txEffectWant := func(mode string) (int, bool) {
		eqCfgMu.Lock()
		defer eqCfgMu.Unlock()
		v, ok := eqCfg.TXEffect[mode]
		return v, ok
	}
	rxEffectWant := func(mode string) (int, bool) {
		eqCfgMu.Lock()
		defer eqCfgMu.Unlock()
		v, ok := eqCfg.RXEffect[mode]
		return v, ok
	}
	saveTXMonPref := func(on bool) {
		eqCfgMu.Lock()
		defer eqCfgMu.Unlock()
		eqCfg.TXMon = &on
		writeEQConfig()
	}
	// txEqWant/rxEqWant/txMonWant read a remembered preference; ok is false
	// if none was ever saved for that key (vs. a saved "off").
	txEqWant := func(mode string) (want, ok bool) {
		eqCfgMu.Lock()
		defer eqCfgMu.Unlock()
		v, ok := eqCfg.TXEq[mode]
		return v, ok
	}
	rxEqWant := func(mode string) (want, ok bool) {
		eqCfgMu.Lock()
		defer eqCfgMu.Unlock()
		v, ok := eqCfg.RXEq[mode]
		return v, ok
	}
	txMonWant := func() (want, ok bool) {
		eqCfgMu.Lock()
		defer eqCfgMu.Unlock()
		if eqCfg.TXMon == nil {
			return false, false
		}
		return *eqCfg.TXMon, true
	}
	// TX equalizer ("EQT0"): it colours the transmitted audio and falsifies remote
	// operation, so it is switched OFF while we are connected and put back when we
	// let go. The radio reads/sets it for the SELECTED TRANSMIT MODE only and not at
	// all in CW/FSK/PSK, so this is done per mode: whenever the radio is in a mode
	// that has the equalizer (at connect and on every mode change) it is checked, and
	// the state found there is remembered per mode. At restore time only the mode the
	// radio is in then can be put back; equalizers we switched off in other modes
	// during the session cannot be reached without changing the radio's mode, and
	// stay off (reported in the log).
	var eqMu sync.Mutex
	eqOrig := map[string]bool{}   // mode -> equalizer state found before we touched it
	eqOff := map[string]bool{}    // modes where WE switched it off
	eqChecked := ""               // mode last checked
	eqUserOn := map[string]bool{} // modes where the operator switched the TX equalizer ON in the UI
	var eqOpMu sync.Mutex         // one check at a time
	onOffWord := func(on bool) string {
		if on {
			return "ON"
		}
		return "OFF"
	}
	// Selected equalizer EFFECT ("EQT1"/"EQR1", 0-8) per mode: the effect found at
	// connect is remembered, the effect last chosen in this tool is applied, and the
	// remembered original is put back when we let go (Nutzer-Wunsch 2026-10-21). The
	// curve of an effect ("UT"/"UR") is deliberately NOT saved or restored.
	type effectState struct {
		mu      sync.Mutex
		orig    map[string]int  // mode -> effect found before we touched it
		touched map[string]bool // modes where WE (or the operator) changed it
	}
	newEffectState := func() *effectState {
		return &effectState{orig: map[string]int{}, touched: map[string]bool{}}
	}
	txEff, rxEff := newEffectState(), newEffectState()
	// reset hands back what was remembered and starts the next session empty.
	resetEffects := func(es *effectState) (map[string]int, map[string]bool) {
		es.mu.Lock()
		defer es.mu.Unlock()
		o, t := es.orig, es.touched
		es.orig, es.touched = map[string]int{}, map[string]bool{}
		return o, t
	}
	// markEffectChanged is called when the operator picks an effect in the UI.
	markEffectChanged := func(es *effectState, mode string) {
		es.mu.Lock()
		es.touched[mode] = true
		es.mu.Unlock()
	}
	// syncEQEffect reads the effect of the current mode, remembers the original and
	// applies the effect last chosen in this tool, if there is one and it differs.
	syncEQEffect := func(conn *radio.Conn, es *effectState, label, query string, replies chan string,
		parse func(string) (int, error), encode func(int) (string, error), want func(string) (int, bool), mode string) {
		for len(replies) > 0 {
			<-replies
		}
		if conn.Send(query) != nil {
			return
		}
		var cur int
		select {
		case m := <-replies:
			v, err := parse(m)
			if err != nil {
				return
			}
			cur = v
		case <-time.After(2 * time.Second):
			log.Printf("radio: %s equalizer effect (%s) not answered in mode %s", label, query, mode)
			return
		}
		es.mu.Lock()
		if _, seen := es.orig[mode]; !seen {
			es.orig[mode] = cur
		}
		es.mu.Unlock()
		w, ok := want(mode)
		if !ok || w == cur {
			return
		}
		cmd, err := encode(w)
		if err != nil {
			return
		}
		log.Printf("radio: applying %s equalizer effect remembered from this tool: %d (found %d) in mode %s", label, w, cur, mode)
		if conn.Send(cmd) != nil {
			return
		}
		markEffectChanged(es, mode)
		conn.Send(query) // let the UI show the new effect
	}
	// restoreEffects puts the original effect back for the radio's current mode;
	// other modes cannot be reached without changing the radio's mode.
	restoreEffects := func(conn *radio.Conn, es *effectState, label string, applies func(string) bool, encode func(int) (string, error)) {
		orig, touched := resetEffects(es)
		if conn == nil {
			return
		}
		mode := st.Mode()
		for m := range touched {
			if _, ok := orig[m]; ok && m != mode {
				log.Printf("radio: %s equalizer effect of mode %s could not be restored to %d (radio is in mode %s)", label, m, orig[m], mode)
			}
		}
		if o, ok := orig[mode]; ok && touched[mode] && applies(mode) {
			if cmd, err := encode(o); err == nil {
				log.Printf("radio: restoring %s equalizer effect %d in mode %s", label, o, mode)
				conn.Send(cmd)
			}
		}
	}
	forceTXEQOff := func(conn *radio.Conn, mode string) {
		if conn == nil || !cat.TXEQApplies(mode) {
			return
		}
		eqOpMu.Lock()
		defer eqOpMu.Unlock()
		for len(eqReplies) > 0 {
			<-eqReplies
		}
		if err := conn.Send("EQT0"); err != nil {
			return
		}
		var on bool
		select {
		case m := <-eqReplies:
			v, err := cat.ParseTXEQ(m)
			if err != nil {
				return
			}
			on = v
		case <-time.After(2 * time.Second):
			log.Printf("radio: TX equalizer (EQT0) not answered in mode %s", mode)
			return
		}
		eqMu.Lock()
		if _, seen := eqOrig[mode]; !seen {
			eqOrig[mode] = on
		}
		if on {
			eqOff[mode] = true
		}
		orig := eqOrig[mode]
		eqMu.Unlock()
		// effect shown in the UI (voice modes only, like EQT0 itself); the one chosen
		// last in this tool is applied here
		syncEQEffect(conn, txEff, "TX", "EQT1", eqEffReplies, cat.ParseTXEQEffect, cat.EncodeTXEQEffect, txEffectWant, mode)
		// A remembered preference (Nutzer-Wunsch, 2026-10-14: "wie PROC
		// persistieren") wins over both "leave as found" and "force off
		// unless chosen this session" below — applied unconditionally
		// whenever it differs from what's live, same as PROC's own want-vs-
		// found comparison in applyProcSettings.
		if want, ok := txEqWant(mode); ok {
			if want != on {
				log.Printf("radio: applying TX equalizer preference remembered from this tool: %s in mode %s", onOffWord(want), mode)
				conn.Send(cat.EncodeTXEQ(want))
				conn.Send("EQT0")
			}
			if want {
				eqMu.Lock()
				eqUserOn[mode] = true
				eqMu.Unlock()
			}
			return
		}
		if !on {
			return
		}
		eqMu.Lock()
		userWants := eqUserOn[mode]
		eqMu.Unlock()
		if userWants {
			return // the operator chose ON for this mode in the UI
		}
		log.Printf("radio: TX equalizer was ON in mode %s (original: %v), switched OFF for remote operation", mode, orig)
		if err := conn.Send(cat.EncodeTXEQ(false)); err != nil {
			log.Printf("main: switching TX equalizer off failed: %v", err)
			return
		}
		conn.Send("EQT0") // let the UI show the new state
	}
	// RX equalizer ("EQR0"): same reasoning and structure as the TX equalizer
	// above, just for the receive side — colours what every connected browser
	// hears over the shared LAN RX audio stream (not something a browser could
	// undo on its own), so it is handled identically: switched off while
	// connected unless the operator explicitly chose ON in the UI for this
	// mode, and the original per-mode state is put back when we let go
	// (2026-10-14, Nutzer-Wunsch "RX EQ auch mit aufnehmen").
	var eqRxMu sync.Mutex
	eqRxOrig := map[string]bool{}
	eqRxOff := map[string]bool{}
	eqRxChecked := ""
	eqRxUserOn := map[string]bool{}
	var eqRxOpMu sync.Mutex
	forceRXEQOff := func(conn *radio.Conn, mode string) {
		if conn == nil || !cat.RXEQApplies(mode) {
			return
		}
		eqRxOpMu.Lock()
		defer eqRxOpMu.Unlock()
		for len(eqRxReplies) > 0 {
			<-eqRxReplies
		}
		if err := conn.Send("EQR0"); err != nil {
			return
		}
		var on bool
		select {
		case m := <-eqRxReplies:
			v, err := cat.ParseRXEQ(m)
			if err != nil {
				return
			}
			on = v
		case <-time.After(2 * time.Second):
			log.Printf("radio: RX equalizer (EQR0) not answered in mode %s", mode)
			return
		}
		eqRxMu.Lock()
		if _, seen := eqRxOrig[mode]; !seen {
			eqRxOrig[mode] = on
		}
		if on {
			eqRxOff[mode] = true
		}
		orig := eqRxOrig[mode]
		eqRxMu.Unlock()
		// effect shown in the UI (voice modes only, like EQR0 itself); the one chosen
		// last in this tool is applied here
		syncEQEffect(conn, rxEff, "RX", "EQR1", eqRxEffReplies, cat.ParseRXEQEffect, cat.EncodeRXEQEffect, rxEffectWant, mode)
		if want, ok := rxEqWant(mode); ok {
			if want != on {
				log.Printf("radio: applying RX equalizer preference remembered from this tool: %s in mode %s", onOffWord(want), mode)
				conn.Send(cat.EncodeRXEQ(want))
				conn.Send("EQR0")
			}
			if want {
				eqRxMu.Lock()
				eqRxUserOn[mode] = true
				eqRxMu.Unlock()
			}
			return
		}
		if !on {
			return
		}
		eqRxMu.Lock()
		userWants := eqRxUserOn[mode]
		eqRxMu.Unlock()
		if userWants {
			return // the operator chose ON for this mode in the UI
		}
		log.Printf("radio: RX equalizer was ON in mode %s (original: %v), switched OFF for remote operation", mode, orig)
		if err := conn.Send(cat.EncodeRXEQ(false)); err != nil {
			log.Printf("main: switching RX equalizer off failed: %v", err)
			return
		}
		conn.Send("EQR0") // let the UI show the new state
	}
	onModeChanged = func() {
		conn := rm.current()
		mode := st.Mode()
		if conn == nil || !remoteActive.Load() {
			return
		}
		if cat.TXEQApplies(mode) {
			eqMu.Lock()
			same := eqChecked == mode
			eqChecked = mode
			eqMu.Unlock()
			if !same {
				go forceTXEQOff(conn, mode)
			}
		}
		if cat.RXEQApplies(mode) {
			eqRxMu.Lock()
			same := eqRxChecked == mode
			eqRxChecked = mode
			eqRxMu.Unlock()
			if !same {
				go forceRXEQOff(conn, mode)
			}
		}
	}
	// touched (eqOff ∪ eqUserOn) is every mode where the LIVE state might
	// differ from eqOrig this session, regardless of which direction caused
	// it: eqOff is set when WE auto-switched it off (forceTXEQOff), eqUserOn
	// when the OPERATOR explicitly switched it on via the UI (SetTXEQ) — a
	// bug found live (2026-10-14, Nutzer-Frage: "wenn ich TX EQ aktiviere
	// und die Browser Session beende... wird dann wieder TX EQ aktiviert?"):
	// the OLD code here only ever considered eqOff and only ever sent ON,
	// so an operator's explicit ON choice was never reverted on restore —
	// TX-EQ stayed on at the radio indefinitely (until a mode change/
	// reconnect happened to re-run forceTXEQOff), exactly the "local
	// operator finds it still on the remote operator's setting" problem the
	// idle-restore feature exists to prevent. Restoring to orig[mode]
	// (whichever direction that actually is) for every touched mode fixes
	// both: our own auto-off gets put back ON, the operator's explicit ON
	// gets put back OFF.
	restoreTXEQ := func(conn *radio.Conn) {
		eqMu.Lock()
		orig := eqOrig
		touched := map[string]bool{}
		for m := range eqOff {
			touched[m] = true
		}
		for m := range eqUserOn {
			touched[m] = true
		}
		eqOrig, eqOff, eqChecked, eqUserOn = map[string]bool{}, map[string]bool{}, "", map[string]bool{}
		eqMu.Unlock()
		if conn == nil {
			return
		}
		mode := st.Mode()
		for m := range touched {
			if m != mode {
				log.Printf("radio: TX equalizer of mode %s could not be restored to %s (radio is in mode %s)", m, onOffWord(orig[m]), mode)
			}
		}
		if touched[mode] && cat.TXEQApplies(mode) {
			log.Printf("radio: restoring TX equalizer %s in mode %s", onOffWord(orig[mode]), mode)
			conn.Send(cat.EncodeTXEQ(orig[mode]))
		}
	}
	restoreRXEQ := func(conn *radio.Conn) {
		eqRxMu.Lock()
		orig := eqRxOrig
		touched := map[string]bool{}
		for m := range eqRxOff {
			touched[m] = true
		}
		for m := range eqRxUserOn {
			touched[m] = true
		}
		eqRxOrig, eqRxOff, eqRxChecked, eqRxUserOn = map[string]bool{}, map[string]bool{}, "", map[string]bool{}
		eqRxMu.Unlock()
		if conn == nil {
			return
		}
		mode := st.Mode()
		for m := range touched {
			if m != mode {
				log.Printf("radio: RX equalizer of mode %s could not be restored to %s (radio is in mode %s)", m, onOffWord(orig[m]), mode)
			}
		}
		if touched[mode] && cat.RXEQApplies(mode) {
			log.Printf("radio: restoring RX equalizer %s in mode %s", onOffWord(orig[mode]), mode)
			conn.Send(cat.EncodeRXEQ(orig[mode]))
		}
	}
	// TX Monitor ("MO0"): treated the same as TX/RX-EQ above (Nutzer-Wunsch,
	// 2026-10-14) — forced off while remote unless the operator explicitly
	// chose on this session or via a remembered preference, restored to the
	// pre-session original on disconnect/idle. Global, not per-mode (MO0/ML
	// aren't documented as mode-restricted the way EQT0 is), so this mirrors
	// PROC's simpler single-value capture/restore (an "applied" flag plus one
	// orig value) instead of TX/RX-EQ's per-mode bookkeeping.
	var txMonMu sync.Mutex
	var txMonApplied bool
	var txMonOrig bool
	var txMonUserOn bool
	var txMonOpMu sync.Mutex
	forceTXMonOff := func(conn *radio.Conn) {
		if conn == nil {
			return
		}
		txMonOpMu.Lock()
		defer txMonOpMu.Unlock()
		for len(txMonReplies) > 0 {
			<-txMonReplies
		}
		if err := conn.Send("MO0"); err != nil {
			return
		}
		var on bool
		select {
		case m := <-txMonReplies:
			v, err := cat.ParseTXMonitor(m)
			if err != nil {
				return
			}
			on = v
		case <-time.After(2 * time.Second):
			log.Println("radio: TX monitor (MO0) not answered")
			return
		}
		txMonMu.Lock()
		if !txMonApplied {
			txMonOrig = on
			txMonApplied = true
		}
		orig := txMonOrig
		txMonMu.Unlock()
		if want, ok := txMonWant(); ok {
			if want != on {
				log.Printf("radio: applying TX monitor preference remembered from this tool: %s", onOffWord(want))
				conn.Send(cat.EncodeTXMonitor(want))
			}
			if want {
				txMonMu.Lock()
				txMonUserOn = true
				txMonMu.Unlock()
			}
			return
		}
		if !on {
			return
		}
		txMonMu.Lock()
		userWants := txMonUserOn
		txMonMu.Unlock()
		if userWants {
			return // the operator chose ON this session in the UI
		}
		log.Printf("radio: TX monitor was ON (original: %v), switched OFF for remote operation", orig)
		if err := conn.Send(cat.EncodeTXMonitor(false)); err != nil {
			log.Printf("main: switching TX monitor off failed: %v", err)
		}
	}
	restoreTXMon := func(conn *radio.Conn) {
		txMonMu.Lock()
		applied, orig := txMonApplied, txMonOrig
		txMonApplied, txMonUserOn = false, false
		txMonMu.Unlock()
		if conn == nil || !applied {
			return
		}
		log.Printf("radio: restoring TX monitor %s", onOffWord(orig))
		conn.Send(cat.EncodeTXMonitor(orig))
	}
	// Beep volume (menu "EX00100", Nutzer-Wunsch 2026-10-30): the radio beeps when a TX
	// message recording starts and that beep lands in the recording. While the TX
	// Messages overlay is open the beep is muted (volume 0) and the original volume is put
	// back when it closes, and, like the other settings, on disconnect/power-off/exit.
	// beepWanted follows the overlay so a close that comes before the radio's answer
	// cannot be overtaken by the late mute.
	var beepMu sync.Mutex
	var beepApplied bool
	var beepOrig int
	var beepWanted atomic.Bool
	muteBeep := func(conn *radio.Conn) {
		if conn == nil {
			return
		}
		beepMu.Lock()
		defer beepMu.Unlock()
		if beepApplied {
			return
		}
		for len(beepReplies) > 0 {
			<-beepReplies
		}
		if err := conn.Send(cat.EncodeBeepVolumeQuery()); err != nil {
			return
		}
		select {
		case m := <-beepReplies:
			v, err := cat.ParseBeepVolume(m)
			if err != nil {
				log.Printf("main: reading the beep volume: %v", err)
				return
			}
			beepOrig = v
		case <-time.After(2 * time.Second):
			log.Println("radio: beep volume (EX00100) not answered")
			return
		}
		if beepOrig == 0 || !beepWanted.Load() {
			return // already silent, or the overlay is closed again
		}
		log.Printf("radio: beep volume %d muted for the TX message recording", beepOrig)
		if err := conn.Send(cat.EncodeBeepVolume(0)); err == nil {
			beepApplied = true
		}
	}
	restoreBeep := func(conn *radio.Conn) {
		beepMu.Lock()
		applied, orig := beepApplied, beepOrig
		beepApplied = false
		beepMu.Unlock()
		if conn == nil || !applied {
			return
		}
		log.Printf("radio: restoring beep volume %d", orig)
		conn.Send(cat.EncodeBeepVolume(orig))
	}
	// Everything we changed on the radio for our session, put back.
	//
	// Deliberately does NOT touch remoteActive (an earlier version cleared it
	// right here, unconditionally — wrong: most callers of this function
	// (explicit Trennen, radio power-off, reconnect-to-a-different-radio)
	// can run with a browser client very much still connected, e.g. the same
	// operator who just clicked "Trennen" in the Setup overlay clicking
	// "Verbinden" right after. Clearing remoteActive there made the
	// subsequent connectRadio treat that reconnect as "nobody's watching"
	// and skip re-applying PROC/MIC input/TX-EQ/RX-EQ entirely — live bug,
	// 2026-10-14: "beim manuellen trennen und verbinden ... werden die Werte
	// die wir uns für remote Betrieb merken ... nicht gesetzt", and the same
	// gap affected a remote power OFF/ON cycle for the same reason. Only
	// Controls.OnAllClientsGone (genuinely zero clients) clears remoteActive
	// now, right where it already belongs.
	restoreRadioSettings := func(conn *radio.Conn) {
		if conn == nil {
			return
		}
		restoreTXEQ(conn)
		restoreRXEQ(conn)
		restoreEffects(conn, txEff, "TX", cat.TXEQApplies, cat.EncodeTXEQEffect)
		restoreEffects(conn, rxEff, "RX", cat.RXEQApplies, cat.EncodeRXEQEffect)
		restoreTXMon(conn)
		restoreBeep(conn)
		restoreProcSettings(conn)
		restoreTXSource(conn)
		restoreBandScopeMode(conn)
		restoreBandScopeAveraging(conn)
	}

	// The radio has no readback for the scope rate, so remember the last one
	// the browser chose and re-apply it after every (re)connect — otherwise
	// initialQueries' DD01 silently resets a Mid/Lo choice to fast.
	var scopeRateMu sync.Mutex
	scopeRate := "high"

	// Last successfully used connection settings, so "power on" can redial
	// the radio after it was switched off (or never connected this run).
	var lastReq *web.ConnectRequest
	var lastReqMu sync.Mutex

	// refreshMarkers re-reads the whole frequency marker list (FM2 = count, then FM3<nn>
	// for each 1..count) and broadcasts it via srv.SetMarkers. Shared by the RefreshMarkers
	// Controls func, by AddMarker/DeleteMarker/DeleteAllMarkers below (which all call it after
	// their own command so every browser's list stays in sync -- FM1/FM4 have no "Answer" of
	// their own, per the Kenwood reference screenshot, only a fresh FM2/FM3 readout shows
	// whether the change actually took), and by connectRadio itself (so a browser that was
	// never the one to open the marker settings overlay still sees the radio's actual stored
	// list, see connectRadio's own comment on this). Declared here, before connectRadio, rather
	// than near the other marker-related code further down: a plain Go closure (unlike a
	// hoisted JS function) must be declared before its first use in the same scope.
	refreshMarkers := func() error {
		conn := rm.current()
		if conn == nil {
			return fmt.Errorf("not connected to radio")
		}
		for len(fm2Replies) > 0 {
			<-fm2Replies
		}
		if err := conn.Send("FM2"); err != nil {
			return err
		}
		var count int
		select {
		case m := <-fm2Replies:
			n, err := cat.ParseMarkerCount(m)
			if err != nil {
				return err
			}
			count = n
		case <-time.After(2 * time.Second):
			return fmt.Errorf("marker list: no reply to FM2")
		}
		list := make([]web.MarkerEntry, 0, count)
		for i := 1; i <= count; i++ {
			if rm.current() != conn {
				return fmt.Errorf("marker list: connection changed mid-refresh")
			}
			for len(fm3Replies) > 0 {
				<-fm3Replies
			}
			cmd, err := cat.EncodeMarkerReadQuery(i)
			if err != nil {
				return err
			}
			if err := conn.Send(cmd); err != nil {
				return err
			}
			select {
			case m := <-fm3Replies:
				listNum, hz, err := cat.ParseMarkerRead(m)
				if err != nil {
					return err
				}
				list = append(list, web.MarkerEntry{Num: listNum, FreqHz: hz})
			case <-time.After(2 * time.Second):
				return fmt.Errorf("marker list: no reply to FM3%02d", i)
			}
		}
		srv.SetMarkers(list)
		return nil
	}

	connectRadio := func(req web.ConnectRequest) error {
		port := req.Port
		if port == 0 {
			port = radio.DefaultPort
		}
		voipPort := req.VoipPort
		if voipPort == 0 {
			voipPort = audio.DefaultPort
		}
		addr := fmt.Sprintf("%s:%d", req.Host, port)
		creds := radio.Credentials{Username: req.User, Password: req.Pass, IsAdmin: req.Admin}

		// conn is assigned below, after DialTimeout succeeds; onClose only
		// ever fires afterwards (from the read/keepalive loop), so the
		// closure correctly sees the final pointer by the time it runs.
		var conn *radio.Conn
		onClose := func() {
			rm.clearIfCurrent(conn)
			st.SetConnected(false)
			broadcastState()
		}

		connectTO, loginTO := 5*time.Second, 5*time.Second
		if req.Timeout > 0 {
			connectTO, loginTO = req.Timeout, 15*time.Second
		}
		var err error
		conn, err = radio.DialTimeout(addr, creds, onMsg, onClose, connectTO, loginTO)
		if err != nil {
			return err
		}

		if old := rm.swap(conn); old != nil {
			restoreRadioSettings(old)
			old.Close()
		}

		// The KNS VoIP port is user-configurable, so both the RX listener and
		// the TX sender's destination need to be (re)bound to it on every
		// (re)connect, not just once at startup on a fixed port.
		if receiver, err := audio.Listen(voipPort, onPCM); err != nil {
			log.Printf("main: opening RX audio receiver on port %d failed (RX audio unavailable): %v", voipPort, err)
		} else if old := arm.swap(receiver); old != nil {
			old.Close()
		}

		if txSender, err := audio.NewTXSender(req.Host, voipPort); err != nil {
			log.Printf("main: opening TX audio sender failed (TX mic audio unavailable): %v", err)
		} else {
			// A fresh TXSender starts at its own zero-value attenuation
			// (falls back to the compiled-in TXAttenuation constant) —
			// apply the user's configured level right away so a reconnect
			// doesn't silently drop back to that stale default.
			txSender.SetAttenuation(float64(txAttenTenths.Load()) / 1000)
			if old := txm.swap(txSender); old != nil {
				old.Close()
			}
		}

		lastReqMu.Lock()
		lastReq = &req
		lastReqMu.Unlock()
		st.SetRadioConnection(req.Host, port, voipPort, req.User, req.Admin)
		st.SetConnected(true)
		broadcastState()
		log.Printf("radio: connected to %s (from %s)", addr, conn.LocalAddr())

		for _, cmd := range initialQueries {
			if err := conn.Send(cmd); err != nil {
				log.Printf("main: sending initial query %q failed: %v", cmd, err)
			}
		}
		// Frequency markers (FM1-FM4, Nutzer-Bug 2026-12-15: "MKR button öffnet settings auch
		// wenn im gerät marker gespeichert sind... offenbar liest er sie erst aus wenn sich das
		// fenster öffnet") -- the radio's own marker list was previously only read on demand,
		// the very first time SOME browser opened the marker settings overlay (openMarkerOverlay
		// sends "refreshMarkers"). A browser connecting before that point saw an empty list and
		// (per the "open settings when list is empty" behaviour added moments earlier) a short
		// click on MKR opened settings instead of toggling display, even though the radio
		// actually has markers stored. Read the list once, right after every successful connect
		// (Nutzer-Wunsch: "einmalig nach start", not repeated), same way the other per-connect
		// initial queries above are unconditional regardless of whether a browser is watching
		// yet. Runs in its own goroutine: unlike initialQueries' fire-and-forget conn.Send
		// calls, refreshMarkers() actively waits on FM2/FM3 replies (up to 50 of them) and would
		// otherwise block this connect path for no good reason.
		go func() {
			if err := refreshMarkers(); err != nil {
				log.Printf("main: refreshing frequency markers after connect failed: %v", err)
			}
		}()
		// A fresh connection doesn't know what the LAST connection left LA1
		// or MAX-Po at (reset, power cycle, a different radio entirely) —
		// force a resend regardless of whether the PA's on/off state itself
		// changed since the last time enforceLinearAmp/enforceMaxPower ran.
		// Not gated on remoteActive: this mirrors the PA's actual state,
		// independent of whether a browser happens to be watching (same
		// reasoning as enforceAmpTuner, which isn't gated either).
		lastLinearAmpOn.Store(0)
		enforceLinearAmp()
		lastMaxPowerOn.Store(0)
		enforceMaxPower()
		// The VoIP/RX audio stream runs only while a browser client is
		// connected (Nutzer-Wunsch, 2026-10-16): with nobody here it would
		// only be thrown away, and a long-running stream is what tended to
		// develop the delayed echo. A client arriving later starts it fresh
		// (Controls.OnFirstClientConnected), the last one leaving stops it.
		if remoteActive.Load() {
			if err := conn.Send("##VP1"); err != nil {
				log.Printf("main: starting the VoIP stream failed: %v", err)
			}
		} else if err := conn.Send("##VP0"); err != nil {
			log.Printf("main: stopping the idle VoIP stream failed: %v", err)
		}
		wantMeterMu.Lock()
		if code := meterCode(wantMeter); code != "" {
			_ = conn.Send("RM" + code + "1")
		}
		if wantCompBar {
			_ = conn.Send("RM31")
		}
		wantMeterMu.Unlock()
		if audioScopeWanted.Load() {
			_ = conn.Send(cat.EncodeAudioScope(true))
		}
		// Remote-operation overrides (MIC input/PROC/TX-EQ/RX-EQ/TX monitor/band scope mode) only belong
		// here if a browser client was ALREADY connected at the moment this
		// (re)dial happened — e.g. the radio power-cycled and redialled while
		// people were using it. The far more common case, a plain KNS
		// auto-connect at server startup or an operator-triggered reconnect
		// with nobody watching yet, must leave the radio untouched
		// (Controls.OnFirstClientConnected below is what applies these the
		// very first time someone actually connects).
		if remoteActive.Load() {
			// check the TX/RX equalizers again with the first mode report of
			// this connection (also after a reconnect without restore: the
			// radio may have been power cycled)
			eqMu.Lock()
			eqChecked = ""
			eqMu.Unlock()
			eqRxMu.Lock()
			eqRxChecked = ""
			eqRxMu.Unlock()
			go applyTXSource(conn)
			go applyProcSettings(conn)
			go forceTXMonOff(conn)
			go applyBandScopeCenter(conn)
			go applyBandScopeAveraging(conn)
		}
		scopeRateMu.Lock()
		rate := scopeRate
		scopeRateMu.Unlock()
		if rate != "high" {
			if cmd, err := cat.EncodeBandScopeRate(rate); err == nil {
				if err := conn.Send(cmd); err != nil {
					log.Printf("main: restoring scope rate %q failed: %v", rate, err)
				}
			}
		}
		return nil
	}

	// KNS settings remembered from the web UI (-config file, section "kns"). With
	// "KNS auto connect" on they are used at start when no -knsip was given.
	var knsCfg struct {
		Host     string `json:"host"`
		Port     int    `json:"port"`
		VoipPort int    `json:"voipPort"`
		User     string `json:"user"`
		Pass     string `json:"pass"`
		Admin    bool   `json:"admin"`
		Auto     bool   `json:"auto"`
		Mac      string `json:"mac"` // radio MAC for Wake-on-LAN
	}
	var knsCfgMu sync.Mutex
	if data, ok := cfgStore.Read("kns"); ok {
		json.Unmarshal(data, &knsCfg)
	}
	st.SetKnsAuto(knsCfg.Auto)
	st.SetKnsMac(knsCfg.Mac)
	saveKnsCfgLocked := func() {
		data, _ := json.Marshal(knsCfg)
		// the file is 0600: it contains the KNS password.
		if err := cfgStore.Write("kns", data); err != nil {
			log.Printf("kns: saving settings to %s failed: %v", *configFile, err)
		}
	}
	// learnMAC remembers the radio's MAC from the ARP cache (the radio was
	// just contacted, so it's there) when none is known yet, for Wake-on-LAN.
	learnMAC := func(host string) {
		knsCfgMu.Lock()
		defer knsCfgMu.Unlock()
		if knsCfg.Mac != "" || host == "" {
			return
		}
		if mac := radio.LookupMAC(host); mac != "" {
			knsCfg.Mac = mac
			st.SetKnsMac(mac)
			if knsCfg.Host != "" { // only persist alongside an existing saved config
				saveKnsCfgLocked()
			}
		}
	}
	// Browser-initiated connect: remember the settings after it succeeded.
	connectFromUI := func(req web.ConnectRequest) error {
		// The KNS only tolerates one session and drops the working one when a
		// second login attempt arrives, so never redial an identical, already
		// active connection (e.g. OK in the settings dialog without changes).
		// Only the remembered settings (password, auto connect) are updated.
		lastReqMu.Lock()
		prev := lastReq
		lastReqMu.Unlock()
		sameAsActive := rm.current() != nil && st.Connected() && prev != nil &&
			prev.Host == req.Host &&
			orDefault(prev.Port, radio.DefaultPort) == orDefault(req.Port, radio.DefaultPort) &&
			orDefault(prev.VoipPort, audio.DefaultPort) == orDefault(req.VoipPort, audio.DefaultPort) &&
			prev.User == req.User && prev.Admin == req.Admin
		// "First come, first serve" (Nutzer-Wunsch, 2026-10-14): a DIFFERENT
		// target while a session is already up is refused outright, not
		// silently redialled — without this, any client's "Verbinden" (a
		// second operator's browser, still holding a different host/user/etc.
		// from an earlier session in its own localStorage) would evict the
		// session someone else is actively using (same KNS single-session
		// eviction this function already protects the IDENTICAL-request case
		// from). The app.js Setup overlay already avoids resubmitting an
		// unchanged, already-active connection on its own (pre-fills every
		// field but the password from the server's live-reported values
		// while connected) — this is the server-side backstop for every
		// other case: a deliberately edited host/port/user, or any other
		// client that doesn't run that same JS logic. Whoever actually wants
		// to point this server at a different radio has to explicitly
		// disconnect first (Setup overlay's "Trennen"/toggle button), which
		// already runs restoreRadioSettings cleanly before freeing the
		// session up.
		//
		// Checks rm.current() (set/cleared synchronously by connectRadio and
		// closeRadio/disconnectRadio), NOT st.Connected(): that flag is only
		// flipped to false later, asynchronously, by radio.Conn's onClose
		// callback once its readLoop goroutine notices the socket actually
		// closed (radio/conn.go) — conn.Close() itself doesn't wait for
		// that. Checking st.Connected() here raced with that: Trennen
		// followed right away by "Verbinde WebServer <-> TS890" (the
		// Setup overlay's own toggle button, deliberately a single click)
		// regularly hit the window where rm.current() was already nil but
		// st.Connected() hadn't caught up yet — the explicit reconnect got
		// rejected as "already connected" even though nothing was (live
		// Nutzer-Report, 2026-10-14: "dann geht der Verbinden Button"
		// nicht mehr, nur durch einen Umweg der zufällig genug Zeit liess
		// zuverlässig reproduzierbar). rm.current() has no such gap.
		if !sameAsActive && rm.current() != nil {
			return fmt.Errorf("already connected to %s — disconnect first before connecting elsewhere", prev.Host)
		}
		if !sameAsActive {
			if err := connectRadio(req); err != nil {
				return err
			}
		}
		knsCfgMu.Lock()
		knsCfg.Host, knsCfg.Port, knsCfg.VoipPort = req.Host, req.Port, req.VoipPort
		knsCfg.User, knsCfg.Pass, knsCfg.Admin, knsCfg.Auto = req.User, req.Pass, req.Admin, req.Auto
		saveKnsCfgLocked()
		knsCfgMu.Unlock()
		st.SetKnsAuto(req.Auto)
		learnMAC(req.Host)
		broadcastState()
		return nil
	}
	setKnsMac := func(mac string) error {
		norm, err := radio.NormalizeMAC(mac)
		if err != nil {
			return err
		}
		knsCfgMu.Lock()
		knsCfg.Mac = norm
		saveKnsCfgLocked()
		knsCfgMu.Unlock()
		st.SetKnsMac(norm)
		broadcastState()
		return nil
	}
	setKnsAuto := func(enabled bool) error {
		knsCfgMu.Lock()
		knsCfg.Auto = enabled
		saveKnsCfgLocked()
		knsCfgMu.Unlock()
		st.SetKnsAuto(enabled)
		broadcastState()
		return nil
	}

	// Power button: off = "PS0" on the live session. On = "PS1"; without a
	// live session, first (re)dial with the last used / remembered settings.
	// Untested against real hardware whether a switched-off TS-890 still
	// accepts the KNS login to receive PS1.
	if *host != "" {
		log.Printf("connecting to %s ...", *host)
		if err := connectRadio(web.ConnectRequest{Host: *host, Port: *port, VoipPort: *voipPort, User: *username, Pass: *password, Admin: *admin}); err != nil {
			log.Printf("radio: not reachable at start (switched off?) — use the power button or the settings in the web UI (%v)", err)
		} else {
			learnMAC(*host)
		}
	} else if knsCfg.Auto && knsCfg.Host != "" {
		log.Printf("kns auto connect to %s ...", knsCfg.Host)
		if err := connectRadio(web.ConnectRequest{Host: knsCfg.Host, Port: knsCfg.Port, VoipPort: knsCfg.VoipPort, User: knsCfg.User, Pass: knsCfg.Pass, Admin: knsCfg.Admin}); err != nil {
			log.Printf("radio: not reachable at start (switched off?) — use the power button or the settings in the web UI (%v)", err)
		} else {
			learnMAC(knsCfg.Host)
		}
	}

	sendEncoded := func(encode func() (string, error)) error {
		conn := rm.current()
		if conn == nil {
			return fmt.Errorf("not connected to radio")
		}
		cmd, err := encode()
		if err != nil {
			return err
		}
		return conn.Send(cmd)
	}

	// resetRXAudio is the low-risk alternative to a full CAT reconnect for
	// clearing RX audio dropouts (Nutzer-Wunsch, 2026-09-29, after ruling out
	// touching CAT at all if possible): toggles the radio's own RTP sender
	// off and back on via "##VP0"/"##VP1" on the EXISTING, already-logged-in
	// CAT session, instead of tearing down and redialing the whole KNS
	// session. Never touches rm/arm/txm, so it can't trip the single-session
	// KNS rejection the full-reconnect path had to work around. Genuinely
	// untested against real hardware — the previous, narrower attempt
	// (re-binding our own RX UDP socket + re-sending a bare "##VP1" without
	// ever turning it off first) was confirmed live as insufficient, but an
	// actual off/on cycle of the radio's own sender is a meaningfully
	// different, not-yet-tried action, not just a repeat of that. Small
	// delay between the two so the radio has a moment to actually tear down
	// its RTP sender before being asked to start a new one (not measured
	// against real hardware — a reasonable margin, not a confirmed value).
	// One reset at a time (manual button and the TX-triggered reset may overlap).
	var rxResetMu sync.Mutex
	resetRXAudio := func() error {
		rxResetMu.Lock()
		defer rxResetMu.Unlock()
		conn := rm.current()
		if conn == nil {
			return fmt.Errorf("not connected to radio")
		}
		// Stopping/restarting the radio's own RTP sender is a deliberate
		// stream restart, not real loss — the resulting sequence-number
		// jump would otherwise get counted as a burst of lost packets, and
		// live-reported (2026-09-29): the OLD accumulated count also just
		// sits there afterward even once nothing is actually being lost
		// anymore, no longer a useful "is there a problem right now"
		// signal. Reset before touching ##VP0/##VP1 so the UI reflects
		// zero immediately rather than waiting for the next packet to
		// happen to change the value.
		arm.resetLoss()
		st.SetRxAudioLost(0)
		broadcastState()
		if err := conn.Send("##VP0"); err != nil {
			return fmt.Errorf("stopping RX audio stream: %w", err)
		}
		// Measured 2026-10-16 (tcpdump on the Pi): the radio stops sending
		// at once on ##VP0 and needs ~150 ms to start again after ##VP1;
		// the pause here is only a safety margin.
		time.Sleep(50 * time.Millisecond)
		if err := conn.Send("##VP1"); err != nil {
			return fmt.Errorf("restarting RX audio stream: %w", err)
		}
		return nil
	}

	// TX-triggered RX stream reset (2026-10-24, Nutzer-Wunsch): fires the
	// instant the radio confirms it is now transmitting (onMsg, every
	// incoming CAT line — front-panel PTT included, not just this tool's own
	// TX button) if the last such reset was 10+ seconds ago, completely
	// independent of the VOIP auto sync setting above — on/off/minutes there
	// make no difference here, by design (Nutzer-Wunsch: "Unabhängig was im
	// auto sync steht oder ob dieser überhaupt aktiviert ist"). Deliberately
	// its own lastTXReset, not the auto sync's lastRXSync, so the two stay
	// fully decoupled (easy to rip the auto sync block back out later without
	// touching this one, which is the plan if this alone turns out to be
	// enough). onPCM already skips broadcasting the real radio-origin RX
	// audio to every listener while radioTX is true (the link is simplex,
	// mic relay takes over instead — see onPCM's own comment), so the
	// ~150ms ##VP0/##VP1 gap this causes on the RADIO's own RTP sender is
	// inaudible to literally everyone for that whole window. TX audio itself
	// (mic -> radio) is a fully separate UDP flow (TXSender, see
	// internal/audio/tx.go) that ##VP0/##VP1 — a CAT command about the
	// radio's RX-direction sender only — has no code-level connection to;
	// confirmed by inspection, still NOT yet confirmed against real
	// hardware. Runs resetRXAudio in its own goroutine: onMsg is the hot
	// path for every incoming CAT line and must not block on the
	// ~150-250ms the CAT round trip takes.
	const txResetCooldown = 5 * time.Second // test 2026-11-08 (was 60 s)
	var prevRadioTXForReset bool
	var lastTXReset atomic.Int64 // unix nanoseconds, 0 = never
	onRadioTXConfirmed = func(radioTX bool) {
		wasTX := prevRadioTXForReset
		prevRadioTXForReset = radioTX
		// Falling edge (TX -> RX) since 2026-11-08: on the rising edge the
		// ##VP0 gap made the radio refuse the first mic frames ("write udp ...
		// connection refused" in the debug log, start of the transmission
		// clipped). After TX ends nothing is being sent to the radio.
		if radioTX || !wasTX {
			return // only the true->false edge
		}
		if time.Since(time.Unix(0, lastTXReset.Load())) < txResetCooldown {
			return
		}
		lastTXReset.Store(time.Now().UnixNano())
		go func() {
			if err := resetRXAudio(); err != nil {
				log.Printf("audio: TX-triggered RX stream reset failed: %v", err)
			} else {
				log.Printf("audio: RX stream reset after TX (5s cooldown)")
			}
		}()
	}
	// disconnectRadio is the setup overlay's manual "Trennen" button — lets
	// the operator drop the current KNS session without having to close the
	// browser tab (e.g. to free it up for another KNS client, or before a
	// deliberate reconnect with different credentials). The onClose callback
	// (wired in connectRadio) already does the "mark disconnected and
	// broadcast" work whenever the CAT connection drops for any reason, so
	// closing that alone would look complete — but it leaves the RX audio
	// UDP receiver and TX sender open. Live-reported bug (2026-09-28,
	// tested twice): a later "Verbinden" then failed to re-bind either,
	// with "address already in use" — the original ones were never
	// released, unlike every other reconnect path (connectRadio's own
	// swap+Close for both). Disconnect has to release the same two things.
	closeRadio := func(quiet bool) error {
		conn := rm.swap(nil)
		if conn == nil {
			return fmt.Errorf("not connected to radio")
		}
		restoreRadioSettings(conn)
		conn.Close()
		if old := arm.swap(nil); old != nil {
			old.Close()
		}
		if old := txm.swap(nil); old != nil {
			old.Close()
		}
		if !quiet {
			log.Println("radio: disconnected")
		}
		return nil
	}
	disconnectRadio := func() error { return closeRadio(false) }

	// The redial after a wake-on-lan power on IS needed (tested 2026-10-02
	// with false: the session that logged in during standby is unusable).
	const powerOnCleanReconnect = true
	var powering atomic.Bool
	// Set once the PA is set up (further down): switches a running PA off
	// and reports whether it did, so the radio is only cut afterwards.
	var ampOffForRadioOff func() bool
	radioPower := func(on bool) error {
		if !powering.CompareAndSwap(false, true) {
			return fmt.Errorf("power command already in progress")
		}
		defer powering.Store(false)
		if !on {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			// PA still on: switch it off first and give it a moment.
			if ampOffForRadioOff != nil && ampOffForRadioOff() {
				time.Sleep(2 * time.Second)
			}
			restoreRadioSettings(conn)
			if err := conn.Send("PS0"); err != nil {
				return err
			}
			// Go to the same "radio off" state as at start: drop our side of
			// the session now instead of waiting for the radio to cut it
			// (that also frees the audio ports for the next power on).
			time.Sleep(300 * time.Millisecond) // let PS0 leave the socket
			closeRadio(true)
			log.Printf("radio: powered off")
			return nil
		}
		var reconnectReq *web.ConnectRequest
		// After the radio dropped the link (power off), rm still holds the
		// dead connection and arm/txm still hold the audio ports — release
		// all of it first, otherwise PS1 goes to a dead socket and redialing
		// fails to rebind the audio ports.
		// The same goes for a session that is still up but whose radio reported
		// standby (PS0): the radio drops its side while off, so the socket is
		// stale by the time it is switched on again ("write: broken pipe").
		if rm.current() != nil && (!st.Connected() || st.Snapshot().RadioStandby) {
			disconnectRadio()
		}
		conn := rm.current()
		if conn == nil {
			lastReqMu.Lock()
			req := lastReq
			lastReqMu.Unlock()
			knsCfgMu.Lock()
			mac := knsCfg.Mac
			if req == nil && knsCfg.Host != "" {
				req = &web.ConnectRequest{Host: knsCfg.Host, Port: knsCfg.Port, VoipPort: knsCfg.VoipPort, User: knsCfg.User, Pass: knsCfg.Pass, Admin: knsCfg.Admin}
			}
			knsCfgMu.Unlock()
			if req == nil && *host != "" {
				req = &web.ConnectRequest{Host: *host, Port: *port, VoipPort: *voipPort, User: *username, Pass: *password, Admin: *admin}
			}
			log.Printf("radio: power on requested (host %v, mac %q)", req != nil, mac)
			if req == nil {
				return fmt.Errorf("no connection settings known — connect once via Settings first")
			}
			// First just try to connect: a radio that is on and reachable gets its
			// session without any wake-on-lan; only when that fails is it woken
			// (Nutzer-Wunsch 2026-10-11). A short timeout keeps the wait small.
			reachable := false
			quick := *req
			quick.Timeout = 2 * time.Second
			if qerr := connectRadio(quick); qerr == nil {
				reachable = true
				log.Printf("radio: power on: radio is reachable, no wake-on-lan needed")
			} else {
				log.Printf("radio: power on: radio not reachable (%v)", qerr)
			}
			attempts := 1
			wolMAC := ""
			if mac != "" && !reachable {
				// Wake-on-LAN first (the radio's network part wakes on the
				// magic packet), then keep trying the KNS login while it boots.
				log.Printf("radio: sending wake-on-lan to %s", mac)
				if err := radio.SendWOL(mac, req.Host); err != nil {
					return err
				}
				wolMAC = mac
				// The connection attempt itself wakes the radio from its
				// standby and it needs a while to answer. Many SHORT attempts
				// beat one long one (the OS's SYN retransmits back off
				// exponentially, live-measured 29s vs 14s); the login on an
				// accepted connection gets a longer timeout.
				attempts = 20
				r := *req
				r.Timeout = 3 * time.Second
				req = &r
			}
			var err error
			for i := 0; i < attempts && !reachable; i++ {
				if i > 0 {
					time.Sleep(time.Second)
					// A radio that was just switched off may not have been
					// in standby yet when the first packet arrived — resend.
					if i%5 == 0 {
						radio.SendWOL(wolMAC, req.Host)
					}
				}
				if err = connectRadio(*req); err == nil {
					break
				}
				if attempts > 1 && i == 0 {
					log.Printf("radio: power on: waiting for the radio to wake up ...")
				}
				if i == attempts-1 {
					log.Printf("radio: power on: last connect attempt failed: %v", err)
				}
			}
			if err != nil {
				if mac == "" {
					return fmt.Errorf("radio not reachable (no MAC known for wake-on-lan): %w", err)
				}
				return fmt.Errorf("radio did not come up after wake-on-lan: %w", err)
			}
			log.Printf("radio: power on: connected, sending PS1")
			learnMAC(req.Host)
			reconnectReq = req
			conn = rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
		}
		// waitPS waits for a power status reply satisfying want (nil = any).
		waitPS := func(d time.Duration, want func(string) bool) (string, bool) {
			deadline := time.After(d)
			for {
				select {
				case m := <-psReplies:
					if want == nil || want(m) {
						return m, true
					}
				case <-deadline:
					return "", false
				}
			}
		}
		// Ask first (PS;): only a radio that reports it is off needs PS1;
		// to switch it fully on.
		for len(psReplies) > 0 {
			<-psReplies
		}
		if err := conn.Send("PS"); err != nil {
			return err
		}
		if m, ok := waitPS(3*time.Second, nil); ok && m == "PS1" {
			log.Printf("radio: power on: radio already reports power on, nothing to do")
			return nil
		}
		if err := conn.Send("PS1"); err != nil {
			return err
		}
		// A session logged in while the radio was still in its wake-on-lan
		// standby doesn't get usable data after it finishes powering up
		// (live-reported: only a manual disconnect + connect fixed it). So
		// once the radio reports PS1 (or after 20s at the latest), redial
		// exactly like that manual workaround does.
		if req := reconnectReq; req != nil {
			if !powerOnCleanReconnect {
				if _, ok := waitPS(20*time.Second, func(m string) bool { return m == "PS1" }); ok {
					log.Printf("radio: power on: radio reports power on")
				} else {
					log.Printf("radio: power on: no PS1 seen after 20s")
				}
				return nil
			}
			if _, ok := waitPS(20*time.Second, func(m string) bool { return m == "PS1" }); ok {
				log.Printf("radio: power on: radio reports power on")
			} else {
				log.Printf("radio: power on: no PS1 seen after 20s, reconnecting anyway")
			}
			time.Sleep(3 * time.Second) // let it finish booting
			log.Printf("radio: power on: reconnecting for a clean session")
			closeRadio(true)
			time.Sleep(500 * time.Millisecond)
			if err := connectRadio(*req); err != nil {
				return fmt.Errorf("reconnect after power on failed: %w", err)
			}
			log.Printf("radio: power on: reconnected")
		}
		return nil
	}

	// Auto Power OFF idle-timeout ticker (see its own comment further up,
	// near autoOffMinutes/lastActivity, for what counts as "activity").
	// Checked every 10s rather than computing a deadline, same reasoning as
	// the PA TX timeout watcher elsewhere in this file: simple, and the
	// setting can change (or a client can reconnect) at any moment anyway.
	go func() {
		for range time.Tick(10 * time.Second) {
			minutes := autoOffMinutes.Load()
			if minutes <= 0 || remoteActive.Load() || !st.Connected() {
				continue
			}
			idleFor := time.Since(time.UnixMilli(lastActivity.Load()))
			if idleFor < time.Duration(minutes)*time.Minute {
				continue
			}
			log.Printf("main: Auto Power OFF — idle %v with no browser client connected, switching the TS-890 off", idleFor.Round(time.Second))
			if err := radioPower(false); err != nil {
				log.Printf("main: Auto Power OFF failed: %v", err)
			}
			// Whether it worked or not, don't immediately retry every 10s —
			// the next real trigger is a fresh idle period starting now.
			lastActivity.Store(time.Now().UnixMilli())
		}
	}()

	setFrequency := func(hz int) error {
		return sendEncoded(func() (string, error) { return cat.EncodeFrequency(st.ActiveVFO(), hz) })
	}

	setMode := func(mode string) error {
		return sendEncoded(func() (string, error) { return cat.EncodeMode(0, mode) })
	}

	setBand := func(band string) error {
		return sendEncoded(func() (string, error) { return cat.EncodeBand(st.ActiveVFO(), band) })
	}

	// SPE Expert PA: independent of the radio connection, so (re)connecting
	// either one never touches the other.
	var ampMu sync.Mutex
	var amp *spe.Amp
	currentAmp := func() (*spe.Amp, error) {
		ampMu.Lock()
		defer ampMu.Unlock()
		if amp == nil {
			return nil, fmt.Errorf("PA not connected (no serial port set)")
		}
		return amp, nil
	}
	// No PA polling while the radio is off (the PA buttons are unavailable
	// then and the PA is normally off too).
	go func() {
		for range time.Tick(time.Second) {
			ampMu.Lock()
			a := amp
			ampMu.Unlock()
			if a != nil {
				a.SetPaused(!st.Connected())
			}
		}
	}()
	connectAmp := func(port string) error {
		ampMu.Lock()
		defer ampMu.Unlock()
		if amp != nil {
			amp.Close()
			amp = nil
		}
		st.SetAmpPort("")
		if port == "" {
			broadcastState()
			log.Println("spe: disconnected")
			return nil
		}
		a, err := spe.Open(port, *speAmpBaud, func(s spe.Status) {
			_, wasOn := st.PowerAndAmp()
			if s.On && !wasOn {
				ampSavedMu.Lock()
				ampSavedValid = true
				ampSavedAT = st.Tuner().TXEnabled
				ampSavedMu.Unlock()
			} else if !s.On && wasOn {
				ampSavedMu.Lock()
				valid, at := ampSavedValid, ampSavedAT
				ampSavedValid = false
				ampSavedMu.Unlock()
				if conn := rm.current(); conn != nil && valid && at {
					if err := conn.Send(cat.EncodeTuner(true, false)); err != nil {
						log.Printf("main: restoring AT after PA off failed: %v", err)
					} else {
						log.Println("main: PA off, restored AT")
					}
				}
			}
			st.SetAmpStatus(s.On, s.Operate, s.TX, s.Level, s.Warning, s.Alarm, s.Model, s.PowerW, s.SWR, s.Antenna)
			enforceAmpTuner()
			enforceMaxPower()
			enforceLinearAmp()
			enforceSWRProtection()
			broadcastState()
		})
		if err != nil {
			broadcastState()
			return err
		}
		amp = a
		st.SetAmpPort(port)
		broadcastState()
		log.Printf("spe: opened %s at %d baud", port, *speAmpBaud)
		return nil
	}
	ampDo := func(f func(*spe.Amp) error) func() error {
		return func() error {
			a, err := currentAmp()
			if err != nil {
				return err
			}
			return f(a)
		}
	}

	// Elecraft KPA-500 PA: a third backend alongside the SPE Expert above,
	// also over a serial port (internal/kpa500) but a different, ASCII
	// command set, taken from github.com/n1kdo/KPA500-remote (its own
	// reverse-engineered/implemented remote-control protocol for this amp —
	// see that package's own doc comment) and NOT verified against real
	// hardware. Mirrors connectAmp's own AT-restore logic (ampSavedMu/...
	// declared further up in main) since that's a generic "AT got forced off
	// for this PA's reach, put it back when the PA goes off again" behavior,
	// not SPE-specific.
	var kpa500Mu sync.Mutex
	var kpa500Amp *kpa500.Amp
	currentKPA500 := func() (*kpa500.Amp, error) {
		kpa500Mu.Lock()
		defer kpa500Mu.Unlock()
		if kpa500Amp == nil {
			return nil, fmt.Errorf("PA not connected (no serial port set)")
		}
		return kpa500Amp, nil
	}
	go func() {
		for range time.Tick(time.Second) {
			kpa500Mu.Lock()
			a := kpa500Amp
			kpa500Mu.Unlock()
			if a != nil {
				a.SetPaused(!st.Connected())
			}
		}
	}()
	connectKPA500 := func(port string) error {
		kpa500Mu.Lock()
		defer kpa500Mu.Unlock()
		if kpa500Amp != nil {
			kpa500Amp.Close()
			kpa500Amp = nil
		}
		st.SetAmpPort("")
		if port == "" {
			broadcastState()
			log.Println("kpa500: disconnected")
			return nil
		}
		a, err := kpa500.Open(port, *kpa500Baud, func(s kpa500.Status) {
			_, wasOn := st.PowerAndAmp()
			if s.On && !wasOn {
				ampSavedMu.Lock()
				ampSavedValid = true
				ampSavedAT = st.Tuner().TXEnabled
				ampSavedMu.Unlock()
			} else if !s.On && wasOn {
				ampSavedMu.Lock()
				valid, at := ampSavedValid, ampSavedAT
				ampSavedValid = false
				ampSavedMu.Unlock()
				if conn := rm.current(); conn != nil && valid && at {
					if err := conn.Send(cat.EncodeTuner(true, false)); err != nil {
						log.Printf("main: restoring AT after PA off failed: %v", err)
					} else {
						log.Println("main: PA off, restored AT")
					}
				}
			}
			// No level/antenna concept in this protocol (fixed 500W, single
			// TX path) -- passed through as "" so the UI shows neither.
			st.SetAmpStatus(s.On, s.Operate, s.PowerW > 0, "", "", s.Fault, "KPA-500", s.PowerW, s.SWR, "")
			enforceAmpTuner()
			enforceMaxPower()
			enforceLinearAmp()
			enforceSWRProtection()
			broadcastState()
		})
		if err != nil {
			broadcastState()
			return err
		}
		kpa500Amp = a
		st.SetAmpPort(port)
		broadcastState()
		log.Printf("kpa500: opened %s at %d baud", port, *kpa500Baud)
		return nil
	}
	kpa500Do := func(f func(*kpa500.Amp) error) func() error {
		return func() error {
			a, err := currentKPA500()
			if err != nil {
				return err
			}
			return f(a)
		}
	}

	// Covers both serial backends (SPE and KPA-500 -- RF2K-S has no
	// documented power-off call, see its own package comment, so it's left
	// out here just like it already is for AmpPowerOn/Off/CycleLevel/etc.
	// below).
	ampOffForRadioOff = func() bool {
		if _, ampOn := st.PowerAndAmp(); !ampOn {
			return false
		}
		if a, err := currentKPA500(); err == nil {
			log.Println("kpa500: radio power off requested, switching PA OFF first")
			return a.PowerOff() == nil
		}
		a, err := currentAmp()
		if err != nil {
			return false
		}
		log.Println("spe: radio power off requested, switching PA OFF first")
		return a.PowerOff() == nil
	}

	// RF-KIT RF2K-S PA: an alternative PA backend to the SPE Expert above,
	// talked to over its REST/LAN API (internal/rf2k) instead of a serial
	// port. Only one backend is ever actually connected at a time -- which
	// one is selected by ampBackend below (persisted, "spe" or "rf2k"); this
	// manager only opens a connection when that choice is "rf2k". Protocol
	// comes from the RFKIT API doc's own embedded OpenAPI schema (see
	// internal/rf2k's package comment), not guessed, but NONE of this has
	// been verified against real hardware. The API DOES document a tuner
	// (GET /tuner, modes incl. AUTO_TUNING) and antenna switching (GET
	// /antennas, PUT /antennas/active) -- so the RF2K-S, unlike the KPA-500,
	// has both -- but there's no documented call to actually START a tune
	// cycle, only to read its status, and the amplifier's own TX detection,
	// warnings/alarms and power-level cycling (it has no L/M/H concept) have
	// no documented equivalent either. AmpTune/AmpCycleLevel therefore stay
	// SPE-only below and simply report "PA not connected" while this backend
	// is active, since currentAmp() keeps returning that error (the serial
	// `amp` variable above stays nil); AmpCycleAntenna DOES dispatch to
	// RF2K-S (see ampCycleAntenna/rf2kCycleAntenna below), and
	// AmpPowerOn/AmpPowerOff/AmpToggleOper dispatch to KPA-500 (see
	// ampPowerOn/ampPowerOff/ampToggleOper below). The KPA-500 itself has
	// none of tuner/antenna/level at all (fixed output, single TX path, no
	// ATU of its own, per n1kdo/KPA500-remote).
	var rf2kMu sync.Mutex
	var rf2kClient *rf2k.Client
	var rf2kStop chan struct{}
	currentRF2K := func() (*rf2k.Client, error) {
		rf2kMu.Lock()
		defer rf2kMu.Unlock()
		if rf2kClient == nil {
			return nil, fmt.Errorf("RF2K-S not connected (no host set)")
		}
		return rf2kClient, nil
	}
	pollRF2K := func(c *rf2k.Client, stop <-chan struct{}) {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				mode, err := c.GetOperateMode()
				if err != nil {
					log.Printf("rf2k: poll failed: %v", err)
					continue
				}
				pw, err := c.GetPower()
				if err != nil {
					log.Printf("rf2k: power poll failed: %v", err)
					continue
				}
				info, _ := c.GetInfo()
				antenna := ""
				if ant, err := c.GetActiveAntenna(); err == nil {
					antenna = strconv.Itoa(ant.Number)
				}
				st.SetAmpStatus(true, mode == rf2k.ModeOperate, false, "", "", "", info.Device, float64(pw.Forward.Value), pw.SWR.Value, antenna)
				// Tune button feedback (Nutzer-Wunsch 2026-12-10): no RCU/LED dance like the
				// SPE Expert's own paTune, just reflecting the amp's own reported tuner mode
				// back so the TUNE button blinks for as long as AUTO_TUNING lasts.
				if tuner, err := c.GetTuner(); err == nil {
					st.SetAmpTuning(tuner.Mode == "AUTO_TUNING")
				}
				enforceAmpTuner()
				enforceMaxPower()
				enforceLinearAmp()
				enforceSWRProtection()
				broadcastState()
			}
		}
	}
	connectRF2K := func(host string, port int) error {
		rf2kMu.Lock()
		if rf2kStop != nil {
			close(rf2kStop)
			rf2kStop = nil
		}
		rf2kClient = nil
		rf2kMu.Unlock()
		st.SetAmpPort("")
		if host == "" {
			broadcastState()
			log.Println("rf2k: disconnected")
			return nil
		}
		c := rf2k.New(host, port)
		if _, err := c.GetInfo(); err != nil {
			broadcastState()
			return fmt.Errorf("rf2k: %w", err)
		}
		stop := make(chan struct{})
		rf2kMu.Lock()
		rf2kClient = c
		rf2kStop = stop
		rf2kMu.Unlock()
		st.SetAmpPort(fmt.Sprintf("%s:%d", host, port))
		broadcastState()
		log.Printf("rf2k: connected to %s:%d", host, port)
		go pollRF2K(c, stop)
		return nil
	}
	ampToggleOper := func() error {
		// Going from STANDBY into OPERATE: MAX-Po must be confirmed on first (Nutzer-Wunsch
		// 2026-12-10), so this blocks here -- see ensureMaxPowerConfirmed's own comment.
		// Going the other way (OPERATE -> STANDBY) needs no such guard, it only ever
		// reduces risk.
		if !st.AmpOperate() {
			if err := ensureMaxPowerConfirmed(); err != nil {
				return err
			}
		}
		if c, err := currentRF2K(); err == nil {
			mode, err := c.GetOperateMode()
			if err != nil {
				return err
			}
			next := rf2k.ModeOperate
			if mode == rf2k.ModeOperate {
				next = rf2k.ModeStandby
			}
			return c.SetOperateMode(next)
		}
		if _, err := currentKPA500(); err == nil {
			return kpa500Do((*kpa500.Amp).ToggleOperate)()
		}
		return ampDo((*spe.Amp).ToggleOperate)()
	}
	ampPowerOn := func() error {
		if _, err := currentKPA500(); err == nil {
			return kpa500Do((*kpa500.Amp).PowerOn)()
		}
		return ampDo((*spe.Amp).PowerOn)()
	}
	ampPowerOff := func() error {
		if _, err := currentKPA500(); err == nil {
			return kpa500Do((*kpa500.Amp).PowerOff)()
		}
		return ampDo((*spe.Amp).PowerOff)()
	}

	// RF2K-S antenna cycling: the RFKIT API documents /antennas (GetAntennas,
	// each with Type INTERNAL/EXTERNAL and a State) and PUT /antennas/active
	// (SetActiveAntenna) -- but, unlike the SPE Expert's single ANT command,
	// there's no "cycle to next" call, so this walks the INTERNAL list
	// (SetActiveAntenna only accepts INTERNAL per the schema -- EXTERNAL ones
	// are read-only) itself, same spirit as the SPE version: pick whatever
	// comes after the currently active one, wrapping around. NOT verified
	// against real hardware.
	rf2kCycleAntenna := func(c *rf2k.Client) error {
		antennas, err := c.GetAntennas()
		if err != nil {
			return err
		}
		var internal []int
		for _, a := range antennas {
			if a.Type == "INTERNAL" {
				internal = append(internal, a.Number)
			}
		}
		if len(internal) == 0 {
			return fmt.Errorf("rf2k: no internal antenna configured")
		}
		active, err := c.GetActiveAntenna()
		if err != nil {
			return err
		}
		next := internal[0]
		for i, n := range internal {
			if n == active.Number {
				next = internal[(i+1)%len(internal)]
				break
			}
		}
		return c.SetActiveAntenna(next)
	}
	ampCycleAntenna := func() error {
		if c, err := currentRF2K(); err == nil {
			return rf2kCycleAntenna(c)
		}
		return ampDo((*spe.Amp).CycleAntenna)()
	}

	// RESET button (Nutzer-Wunsch 2026-12-10): clears the PA's own latched error/fault
	// state. RF2K-S has a documented call for this (POST /error/reset); the KPA-500 has
	// one too (kpa500.Amp.ClearFault, already implemented but never wired to a button
	// until now); the SPE Expert has no equivalent in this codebase.
	// RF2K-S only (Nutzer-Korrektur 2026-12-13, "PA reset ist keine Funktion der SPE oder
	// KPA500") -- kpa500.Amp.ClearFault exists but isn't a real equivalent of RF2K-S's
	// documented POST /error/reset for this button's purpose, so it's not dispatched here any
	// more; the button itself is now RF2K-S-only too, see applyAmpState in app.js.
	ampResetError := func() error {
		if c, err := currentRF2K(); err == nil {
			return c.ResetError()
		}
		return fmt.Errorf("not supported for this PA")
	}

	// PA TUNE: the amp's ATU needs an RF carrier. Press TUNE on the amp, switch
	// the radio to CW at 10W, key it, and hold the carrier until the amp's
	// front-panel TUNE LED (only visible in its RCU LCD frames) goes out again,
	// then restore the radio's mode and power. A second click cancels. Failsafes:
	// the LED must light within tuneStartWait, and the whole run is capped at
	// tuneMaxRun. NOT verified against real hardware (LED bit position and
	// whether TX0 keys a CW carrier are taken from MacExpert / assumed).
	const (
		tuneWatts     = 10
		tuneStartWait = 5 * time.Second
		tuneMaxRun    = 25 * time.Second
	)
	var tuneMu sync.Mutex
	var tuneCancel chan struct{} // non-nil while a tune run is active
	paTune := func() error {
		// RF2K-S: a single fire-and-forget API call (Nutzer-Wunsch 2026-12-10), unlike the
		// SPE Expert's own elaborate RCU/LED-watching dance below -- the amplifier runs its
		// own tune cycle, we just trigger it and let pollRF2K's GetTuner() poll (mode
		// AUTO_TUNING) reflect progress back via st.SetAmpTuning for the UI. No cancel
		// support: no documented way to abort an RF2K-S tune once started.
		if c, err := currentRF2K(); err == nil {
			return c.Tune()
		}
		a, err := currentAmp()
		if err != nil {
			return err
		}
		tuneMu.Lock()
		if tuneCancel != nil { // second click: cancel the running tune
			close(tuneCancel)
			tuneCancel = nil
			tuneMu.Unlock()
			return nil
		}
		conn := rm.current()
		_, ampOn := st.PowerAndAmp()
		switch {
		case conn == nil:
			tuneMu.Unlock()
			return fmt.Errorf("PA tune needs the radio connected (it supplies the carrier)")
		case !ampOn:
			tuneMu.Unlock()
			return fmt.Errorf("PA is not on")
		case st.AmpOperate():
			tuneMu.Unlock()
			return fmt.Errorf("PA tune only works in STANDBY")
		case st.Snapshot().TX:
			tuneMu.Unlock()
			return fmt.Errorf("radio is already transmitting")
		}
		cancel := make(chan struct{})
		tuneCancel = cancel
		tuneMu.Unlock()

		go func() {
			prevMode := st.Mode()
			prevPower, _ := st.PowerAndAmp()
			st.SetAmpTuning(true)
			broadcastState()
			log.Printf("spe: tune started (radio mode %s, %dW before)", prevMode, prevPower)

			defer func() {
				conn.Send("RX")
				time.Sleep(250 * time.Millisecond)
				if cmd, err := cat.EncodeMode(0, prevMode); err == nil {
					conn.Send(cmd)
				}
				if prevPower > 0 {
					if cmd, err := cat.EncodePower(prevPower); err == nil {
						conn.Send(cmd)
					}
				}
				a.StopRCU()
				tuneMu.Lock()
				tuneCancel = nil
				tuneMu.Unlock()
				st.SetAmpTuning(false)
				broadcastState()
				log.Println("spe: tune finished, radio mode and power restored")
			}()

			if err := a.StartRCU(); err != nil {
				log.Printf("spe: tune: entering RCU mode failed: %v", err)
				return
			}
			if cmd, err := cat.EncodeMode(0, "CW"); err == nil {
				conn.Send(cmd)
			}
			if cmd, err := cat.EncodePower(tuneWatts); err == nil {
				conn.Send(cmd)
			}
			time.Sleep(250 * time.Millisecond)
			if err := a.Tune(); err != nil {
				log.Printf("spe: tune: TUNE command failed: %v", err)
				return
			}
			time.Sleep(150 * time.Millisecond)
			if err := conn.Send("TX0"); err != nil {
				log.Printf("spe: tune: keying the radio failed: %v", err)
				return
			}

			start := time.Now()
			ledSeen := false
			for {
				select {
				case <-cancel:
					log.Println("spe: tune cancelled")
					return
				case <-time.After(340 * time.Millisecond):
				}
				if err := a.RCUHeartbeat(); err != nil {
					log.Printf("spe: tune: RCU heartbeat failed: %v", err)
					return
				}
				on, _ := a.TuneLED()
				if on {
					ledSeen = true
				} else if ledSeen {
					return // LED went out: tuning done
				}
				if !ledSeen && time.Since(start) > tuneStartWait {
					log.Println("spe: tune: TUNE LED never lit, aborting")
					return
				}
				if time.Since(start) > tuneMaxRun {
					log.Println("spe: tune: max run time reached, aborting")
					return
				}
			}
		}()
		return nil
	}

	// PA settings remembered across restarts (-config file, section "spe"): the last port
	// used and the "auto connect" flag. Auto connect reconnects that port on
	// start if the device still exists; an explicit -speport always wins.
	var speCfg struct {
		Port      string `json:"port"`
		Auto      bool   `json:"auto"`
		TxTimeout int    `json:"txTimeout"`
	}
	var speTxTimeout atomic.Int64 // seconds, 0 = off
	if data, ok := cfgStore.Read("spe"); ok {
		json.Unmarshal(data, &speCfg)
	}
	saveSpeCfg := func() {
		st.SetAmpConfig(speCfg.Port, speCfg.Auto, speCfg.TxTimeout)
		data, _ := json.Marshal(speCfg)
		if err := cfgStore.Write("spe", data); err != nil {
			log.Printf("spe: saving settings to %s failed: %v", *configFile, err)
		}
	}
	st.SetAmpConfig(speCfg.Port, speCfg.Auto, speCfg.TxTimeout)
	speTxTimeout.Store(int64(speCfg.TxTimeout))
	setAmpTxTimeout := func(seconds int) error {
		if seconds < 0 {
			seconds = 0
		}
		if seconds > 999 {
			seconds = 999
		}
		speCfg.TxTimeout = seconds
		speTxTimeout.Store(int64(seconds))
		saveSpeCfg()
		broadcastState()
		return nil
	}

	// PA TX timeout: while the PA is on and anything transmits, count the
	// time; past the limit switch the radio to RX, and if TX is still there
	// 2s later switch the PA off.
	go func() {
		var txSince, rxSentAt, offSentAt time.Time
		for range time.Tick(200 * time.Millisecond) {
			radioTX, ampOn, ampTX := st.TXFlags()
			if !ampOn || !(radioTX || ampTX) {
				txSince, rxSentAt, offSentAt = time.Time{}, time.Time{}, time.Time{}
				continue
			}
			now := time.Now()
			if txSince.IsZero() {
				txSince = now
			}
			limit := time.Duration(speTxTimeout.Load()) * time.Second
			if limit == 0 || now.Sub(txSince) < limit {
				continue
			}
			if now.Sub(rxSentAt) >= time.Second {
				firstHit := rxSentAt.IsZero()
				rxSentAt = now
				log.Printf("main: PA TX TOT (%s) reached, switching radio to RX", limit)
				if conn := rm.current(); conn != nil {
					conn.Send("RX")
				}
				// Only once per trip (same reasoning as swrTripped in
				// enforceSWRProtection above) — rxSentAt itself is re-sent
				// every second as long as TX somehow keeps going, but the
				// client-visible error should appear once, not get its
				// countdown restarted every second.
				if firstHit {
					if payload, err := json.Marshal(map[string]string{"type": "txTotAbort"}); err == nil {
						h.Broadcast(payload)
					}
				}
			}
			// Still transmitting 2s after the first RX request: cut the PA.
			if now.Sub(txSince) >= limit+2*time.Second && now.Sub(offSentAt) >= 3*time.Second {
				offSentAt = now
				log.Println("main: still transmitting after RX request, switching PA OFF")
				if a, err := currentKPA500(); err == nil {
					a.PowerOff()
				} else if a, err := currentAmp(); err == nil {
					a.PowerOff()
				}
			}
		}
	}()

	userConnectAmp := func(port string) error {
		err := connectAmp(port)
		if err == nil && port != "" && port != speCfg.Port {
			speCfg.Port = port
			saveSpeCfg()
		}
		return err
	}
	setAmpAuto := func(port string, enabled bool) error {
		if port != "" {
			speCfg.Port = port
		}
		speCfg.Auto = enabled
		saveSpeCfg()
		broadcastState()
		if _, err := currentAmp(); err != nil && enabled && speCfg.Port != "" {
			return connectAmp(speCfg.Port)
		}
		return nil
	}
	// Which PA backend ("spe" or "rf2k") the settings UI drives (-config
	// file, section "amp"); default to "spe" so existing users/configs are
	// unaffected.
	var ampCfg struct {
		Backend string `json:"backend"`
	}
	if data, ok := cfgStore.Read("amp"); ok {
		json.Unmarshal(data, &ampCfg)
	}
	if ampCfg.Backend != "rf2k" && ampCfg.Backend != "kpa500" && ampCfg.Backend != "none" && ampCfg.Backend != "spe" {
		// A fresh/empty config (no "amp" section at all, never saved before)
		// defaults to "none" -- Nutzer-Wunsch, 2026-12-09: someone without
		// any controllable PA shouldn't be defaulted into "spe". Anyone who
		// already has an explicit "spe"/"rf2k"/"kpa500"/"none" saved keeps
		// it untouched by this (that's the point of the condition above only
		// matching the "never set" case, not "set to something unknown").
		ampCfg.Backend = "none"
	}
	saveAmpCfg := func() {
		data, _ := json.Marshal(ampCfg)
		if err := cfgStore.Write("amp", data); err != nil {
			log.Printf("main: saving PA backend choice to %s failed: %v", *configFile, err)
		}
	}
	st.SetAmpBackend(ampCfg.Backend)

	// RF-KIT RF2K-S settings remembered across restarts (-config file,
	// section "rf2k"): host/port and the "auto connect" flag, same pattern
	// as the SPE "spe" section above.
	var rf2kCfg struct {
		Host string `json:"host"`
		Port int    `json:"port"`
		Auto bool   `json:"auto"`
	}
	if data, ok := cfgStore.Read("rf2k"); ok {
		json.Unmarshal(data, &rf2kCfg)
	}
	if rf2kCfg.Port == 0 {
		rf2kCfg.Port = rf2k.DefaultPort
	}
	saveRF2KCfg := func() {
		st.SetRF2KConfig(rf2kCfg.Host, rf2kCfg.Port, rf2kCfg.Auto)
		data, _ := json.Marshal(rf2kCfg)
		if err := cfgStore.Write("rf2k", data); err != nil {
			log.Printf("rf2k: saving settings to %s failed: %v", *configFile, err)
		}
	}
	st.SetRF2KConfig(rf2kCfg.Host, rf2kCfg.Port, rf2kCfg.Auto)
	userConnectRF2K := func(host string, port int) error {
		err := connectRF2K(host, port)
		if err == nil && (host != rf2kCfg.Host || port != rf2kCfg.Port) {
			rf2kCfg.Host, rf2kCfg.Port = host, port
			saveRF2KCfg()
		}
		return err
	}
	setRF2KAuto := func(host string, port int, enabled bool) error {
		if host != "" {
			rf2kCfg.Host = host
		}
		if port != 0 {
			rf2kCfg.Port = port
		}
		rf2kCfg.Auto = enabled
		saveRF2KCfg()
		broadcastState()
		if _, err := currentRF2K(); err != nil && enabled && rf2kCfg.Host != "" {
			return connectRF2K(rf2kCfg.Host, rf2kCfg.Port)
		}
		return nil
	}
	if ampCfg.Backend == "rf2k" && rf2kCfg.Auto && rf2kCfg.Host != "" {
		if err := connectRF2K(rf2kCfg.Host, rf2kCfg.Port); err != nil {
			log.Printf("rf2k: connecting to %s:%d failed: %v", rf2kCfg.Host, rf2kCfg.Port, err)
		}
	}

	// Elecraft KPA-500 settings remembered across restarts (-config file,
	// section "kpa500"): serial port and the "auto connect" flag, same
	// pattern as the SPE "spe" section above (it's also a serial backend).
	var kpa500Cfg struct {
		Port string `json:"port"`
		Auto bool   `json:"auto"`
	}
	if data, ok := cfgStore.Read("kpa500"); ok {
		json.Unmarshal(data, &kpa500Cfg)
	}
	saveKPA500Cfg := func() {
		st.SetKPA500Config(kpa500Cfg.Port, kpa500Cfg.Auto)
		data, _ := json.Marshal(kpa500Cfg)
		if err := cfgStore.Write("kpa500", data); err != nil {
			log.Printf("kpa500: saving settings to %s failed: %v", *configFile, err)
		}
	}
	st.SetKPA500Config(kpa500Cfg.Port, kpa500Cfg.Auto)
	userConnectKPA500 := func(port string) error {
		err := connectKPA500(port)
		if err == nil && port != "" && port != kpa500Cfg.Port {
			kpa500Cfg.Port = port
			saveKPA500Cfg()
		}
		return err
	}
	setKPA500Auto := func(port string, enabled bool) error {
		if port != "" {
			kpa500Cfg.Port = port
		}
		kpa500Cfg.Auto = enabled
		saveKPA500Cfg()
		broadcastState()
		if _, err := currentKPA500(); err != nil && enabled && kpa500Cfg.Port != "" {
			return connectKPA500(kpa500Cfg.Port)
		}
		return nil
	}
	if ampCfg.Backend == "kpa500" && kpa500Cfg.Auto && kpa500Cfg.Port != "" {
		if _, err := os.Stat(kpa500Cfg.Port); err == nil {
			if err := connectKPA500(kpa500Cfg.Port); err != nil {
				log.Printf("kpa500: connecting to %s failed: %v", kpa500Cfg.Port, err)
			}
		} else {
			log.Printf("kpa500: saved port %s no longer exists, not connecting", kpa500Cfg.Port)
		}
	}

	setAmpBackend := func(backend string) error {
		if backend != "spe" && backend != "rf2k" && backend != "kpa500" && backend != "none" {
			return fmt.Errorf("unknown PA backend %q", backend)
		}
		// Only one backend is ever meant to be actually connected at a time
		// (ampPort/ampOn/etc. are shared between all three) -- but switching
		// this choice alone doesn't by itself disconnect whichever one is
		// still physically open, so do that here. Found live (2026-12-04):
		// without this, switching to "rf2k" while an SPE amp was still
		// connected over serial left that real connection running but
		// orphaned the moment any rf2k connect attempt cleared the shared
		// ampPort field out from under it -- same reasoning extends to the
		// third backend below.
		if backend != "spe" {
			if err := connectAmp(""); err != nil {
				log.Printf("main: closing SPE PA before switching backend failed: %v", err)
			}
		}
		if backend != "rf2k" {
			if err := connectRF2K("", 0); err != nil {
				log.Printf("main: closing RF2K-S before switching backend failed: %v", err)
			}
		}
		if backend != "kpa500" {
			if err := connectKPA500(""); err != nil {
				log.Printf("main: closing KPA-500 before switching backend failed: %v", err)
			}
		}
		switch backend {
		case "none":
			// No controllable PA at all (Nutzer-Wunsch: a "---" choice for
			// anyone without one) -- the three disconnects above already
			// leave everything closed; nothing to auto-connect.
		case "rf2k":
			if rf2kCfg.Auto && rf2kCfg.Host != "" {
				if err := connectRF2K(rf2kCfg.Host, rf2kCfg.Port); err != nil {
					log.Printf("rf2k: auto-connecting to %s:%d failed: %v", rf2kCfg.Host, rf2kCfg.Port, err)
				}
			}
		case "kpa500":
			if kpa500Cfg.Auto && kpa500Cfg.Port != "" {
				if err := connectKPA500(kpa500Cfg.Port); err != nil {
					log.Printf("kpa500: auto-connecting to %s failed: %v", kpa500Cfg.Port, err)
				}
			}
		default:
			if speCfg.Auto && speCfg.Port != "" {
				if err := connectAmp(speCfg.Port); err != nil {
					log.Printf("spe: auto-connecting to %s failed: %v", speCfg.Port, err)
				}
			}
		}
		ampCfg.Backend = backend
		saveAmpCfg()
		st.SetAmpBackend(backend)
		broadcastState()
		return nil
	}

	// DX cluster spot feed (Server Settings, "DX" tab, Nutzer-Wunsch
	// 2026-12-04): one shared connection for the whole server, like the
	// radio/PA connections above -- NOT verified against the real
	// dxcluster.net (no network access while this was written; tested only
	// against a throwaway fake server, see internal/dxcluster's tests). The
	// connection/spot state is NOT part of state.State/Snapshot (unlike the
	// radio/PA fields above) -- it has nothing to do with the radio, so it
	// goes through its own srv.PushDXSpot/srv.SetDXClusterState channel
	// instead (same reasoning as the FT8 decoder's separate ft8State/ft8
	// messages), which is why the one-time auto-connect-at-startup call
	// further below is deferred until after srv is actually assigned (unlike
	// SPE/RF2K's auto-connect above, which only ever touches the already-
	// created st/broadcastState and so has no such ordering requirement).
	//
	// Settings remembered across restarts (-config file, section
	// "dxcluster"): host/port/callsign/password and the "auto connect" flag,
	// same pattern as the SPE/RF2K sections above. The password is kept in
	// plain text like the radio's own KNS password -- same file, same
	// reasoning (a LAN tool's own config, not shared). Declared before
	// connectDXCluster below since it reads dxCfg.Auto directly (Go requires
	// a := variable to exist before use within the same function -- the
	// exact ordering mistake documented elsewhere in this file for
	// setAmpBackend, avoided here by declaring dxCfg first).
	var dxCfg struct {
		Host     string `json:"host"`
		Port     int    `json:"port"`
		Callsign string `json:"callsign"`
		Password string `json:"password"`
		Auto     bool   `json:"auto"`
	}
	if data, ok := cfgStore.Read("dxcluster"); ok {
		json.Unmarshal(data, &dxCfg)
	}
	if dxCfg.Port == 0 {
		dxCfg.Port = dxcluster.DefaultPort
	}
	saveDXCfg := func() {
		data, _ := json.Marshal(dxCfg)
		if err := cfgStore.Write("dxcluster", data); err != nil {
			log.Printf("dxcluster: saving settings to %s failed: %v", *configFile, err)
		}
	}

	var dxMu sync.Mutex
	var dxConn *dxcluster.Conn
	connectDXCluster := func(host string, port int, callsign, password string) error {
		dxMu.Lock()
		if dxConn != nil {
			dxConn.Close()
			dxConn = nil
		}
		dxMu.Unlock()
		if host == "" {
			srv.SetDXClusterState(false, "", 0, "", dxCfg.Auto, "")
			log.Println("dxcluster: disconnected")
			return nil
		}
		conn, err := dxcluster.Dial(dxcluster.Client{Host: host, Port: port, Callsign: callsign, Password: password}, func(sp dxcluster.Spot) {
			srv.PushDXSpot(sp)
		}, func() {
			dxMu.Lock()
			dxConn = nil
			dxMu.Unlock()
			srv.SetDXClusterState(false, host, port, callsign, dxCfg.Auto, "connection lost")
			log.Println("dxcluster: connection lost")
		})
		if err != nil {
			srv.SetDXClusterState(false, host, port, callsign, dxCfg.Auto, err.Error())
			return err
		}
		dxMu.Lock()
		dxConn = conn
		dxMu.Unlock()
		srv.SetDXClusterState(true, host, port, callsign, dxCfg.Auto, "")
		log.Printf("dxcluster: connected to %s:%d", host, port)
		return nil
	}

	userConnectDXCluster := func(host string, port int, callsign, password string) error {
		err := connectDXCluster(host, port, callsign, password)
		if err == nil {
			dxCfg.Host, dxCfg.Port, dxCfg.Callsign, dxCfg.Password = host, port, callsign, password
			saveDXCfg()
		}
		return err
	}
	setDXClusterAuto := func(host string, port int, callsign, password string, enabled bool) error {
		if host != "" {
			dxCfg.Host = host
		}
		if port != 0 {
			dxCfg.Port = port
		}
		if callsign != "" {
			dxCfg.Callsign = callsign
		}
		if password != "" {
			dxCfg.Password = password
		}
		dxCfg.Auto = enabled
		saveDXCfg()
		if dxConn == nil && enabled && dxCfg.Host != "" {
			return connectDXCluster(dxCfg.Host, dxCfg.Port, dxCfg.Callsign, dxCfg.Password)
		}
		return nil
	}

	// Tied to the radio session existing, not to the power button
	// specifically (Nutzer-Wunsch 2026-12-07, clarified: "sobald eine radio
	// session läuft und cluster ist durch den client auf AUTO connect
	// gesetzt, dann verbinden. Wenn der TS890 aus ist macht das Empfangen
	// von cluster meldungen keinen Sinn") -- covers "TS890 ausschalten"/
	// "einschalten" but also a manual Trennen/Verbinden in den
	// Einstellungen or an unexpected drop, since none of those have
	// anything to do with the DX cluster's own, otherwise-unrelated TCP
	// connection either.
	//
	// A poll (same pattern as the PA-pause/auto-off watchers further up in
	// this file: "simple, and the setting can change at any moment
	// anyway") rather than hooking directly into connectRadio/onClose:
	// those fire asynchronously, and a reconnect closes the OLD connection
	// only after the NEW one already took over (see
	// radioManager.clearIfCurrent's own comment for the identical race on
	// rm.conn) -- hooking in there would risk a spurious DX-cluster
	// disconnect/reconnect blip on every ordinary radio reconnect. Checked
	// every 2s; disconnects any live dxConn (manual or auto) the moment the
	// radio session isn't up, and only RE-connects automatically if "auto
	// connect" is on.
	go func() {
		for range time.Tick(2 * time.Second) {
			connected := st.Connected()
			dxMu.Lock()
			has := dxConn != nil
			dxMu.Unlock()
			if !connected && has {
				dxMu.Lock()
				conn := dxConn
				dxConn = nil
				dxMu.Unlock()
				conn.Close()
				srv.SetDXClusterState(false, dxCfg.Host, dxCfg.Port, dxCfg.Callsign, dxCfg.Auto, "")
				log.Println("dxcluster: disconnected (no radio session)")
			} else if connected && !has && dxCfg.Auto && dxCfg.Host != "" {
				if err := connectDXCluster(dxCfg.Host, dxCfg.Port, dxCfg.Callsign, dxCfg.Password); err != nil {
					log.Printf("dxcluster: auto-connecting failed: %v", err)
				}
			}
		}
	}()

	startPort := *speAmpPort
	if startPort == "" && ampCfg.Backend == "spe" && speCfg.Auto && speCfg.Port != "" {
		if _, err := os.Stat(speCfg.Port); err == nil {
			startPort = speCfg.Port
		} else {
			log.Printf("spe: saved port %s no longer exists, not connecting", speCfg.Port)
		}
	}
	if startPort != "" {
		if err := connectAmp(startPort); err != nil {
			log.Printf("spe: opening %s failed: %v", startPort, err)
		}
	}
	// -kpa500port is an explicit CLI override, same precedence as -speport
	// above: it wins regardless of the saved backend/auto-connect choice
	// (the kpa500Cfg.Auto startup connect above only fires when nothing here
	// is given).
	if *kpa500Port != "" {
		if err := connectKPA500(*kpa500Port); err != nil {
			log.Printf("kpa500: opening %s failed: %v", *kpa500Port, err)
		}
	}

	controls := web.Controls{
		ConnectAmp:           userConnectAmp,
		SetAmpAuto:           setAmpAuto,
		SetAmpTxTimeout:      setAmpTxTimeout,
		AmpPowerOn:           ampPowerOn,
		AmpPowerOff:          ampPowerOff,
		AmpToggleOper:        ampToggleOper,
		AmpCycleLevel:        ampDo((*spe.Amp).CyclePowerLevel),
		AmpCycleAntenna:      ampCycleAntenna,
		AmpResetError:        ampResetError,
		AmpTune:              paTune,
		SetAmpBackend:        setAmpBackend,
		ConnectRF2K:          userConnectRF2K,
		SetRF2KAuto:          setRF2KAuto,
		ConnectKPA500:        userConnectKPA500,
		SetKPA500Auto:        setKPA500Auto,
		ConnectDXCluster:     userConnectDXCluster,
		SetDXClusterAuto:     setDXClusterAuto,
		Connect:              connectFromUI,
		SetKnsAuto:           setKnsAuto,
		SetAutoOffMinutes:    setAutoOffMinutes,
		SetSWRProtectLimit:   setSWRProtectLimit,
		SetSWRProtectEnabled: setSWRProtectEnabled,
		RadioPower:           radioPower,
		SetKnsMac:            setKnsMac,
		SetFrequency:         setFrequency,
		SetMode:              setMode,
		SetBand:              setBand,
		SetAGC: func(value string) error {
			return sendEncoded(func() (string, error) { return cat.EncodeAGC(value) })
		},
		SetNR: func(value int) error {
			return sendEncoded(func() (string, error) { return cat.EncodeNR(value) })
		},
		SetATT: func(value int) error {
			return sendEncoded(func() (string, error) { return cat.EncodeATT(value) })
		},
		SetPRE: func(value int) error {
			return sendEncoded(func() (string, error) { return cat.EncodePRE(value) })
		},
		// RIT knob (desktop, 2026-10-13): RU/RD/RC are bare commands, no
		// encoding to fail on — same shape as sendEncoded's other callers
		// regardless, so a dead connection still gets reported consistently.
		SetRIT: func(enabled bool) error {
			return sendEncoded(func() (string, error) { return cat.EncodeRIT(enabled), nil })
		},
		RITStep: func(up bool) error {
			cmd := "RD"
			if up {
				cmd = "RU"
			}
			return sendEncoded(func() (string, error) { return cmd, nil })
		},
		RITClear: func() error {
			return sendEncoded(func() (string, error) { return "RC", nil })
		},
		// XIT shares RIT's offset (RU/RD/RC above) — only the on/off switch
		// is separate.
		SetXIT: func(enabled bool) error {
			return sendEncoded(func() (string, error) { return cat.EncodeXIT(enabled), nil })
		},
		SetNB: func(which int, enabled bool) error {
			return sendEncoded(func() (string, error) { return cat.EncodeNB(which, enabled) })
		},
		SetRFGain: func(value int) error {
			return sendEncoded(func() (string, error) { return cat.EncodeRFGain(value) })
		},
		SetSquelch: func(value int) error {
			return sendEncoded(func() (string, error) { return cat.EncodeSquelch(value) })
		},
		SetBC: func(value int) error {
			return sendEncoded(func() (string, error) { return cat.EncodeBC(value) })
		},
		// Noise blanker settings (long press on NB1/NB2): each is sent and read
		// back so the UI shows what the radio really took.
		// Active VFO (A/B): FR0 / FR1; the radio answers with its FR report, which is
		// what moves the UI (frequency, indicator, scope).
		SetVFO: func(vfo string) error {
			return sendEncoded(func() (string, error) { return cat.EncodeActiveReceiver(cat.VFO(vfo)) })
		},
		SetNRSetting: func(which, v int) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			cmd, err := cat.EncodeNRSetting(which, v)
			if err != nil {
				return err
			}
			if err := conn.Send(cmd); err != nil {
				return err
			}
			return conn.Send(fmt.Sprintf("RL%d", which))
		},
		SetNBLevel: func(which, level int) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			cmd, err := cat.EncodeNBLevel(which, level)
			if err != nil {
				return err
			}
			if err := conn.Send(cmd); err != nil {
				return err
			}
			return conn.Send(fmt.Sprintf("NL%d", which))
		},
		// Transmission Output Limiter master ON/OFF ("LP2" -- the PF-key
		// function Kenwood calls "MAX-Po", screenshots supplied by the user
		// 2026-12-09). Simple toggle, no mode/band gating documented (unlike
		// TX EQ above) -- the per-mode/per-band ceilings themselves ("LP1")
		// are read-only here, not exposed for editing.
		SetMaxPowerLimiter: func(on bool) error {
			// Locked ON while the PA is OPERATING, not merely on/standby any more
			// (Nutzer-Wunsch 2026-12-10, same reasoning as enforceMaxPower's own
			// comment above): a plain client-side disabled button isn't enough on
			// its own, since this is reachable directly over the WS too.
			if !on {
				if st.AmpOperate() {
					return fmt.Errorf("Transmission Output Limiter (MAX-Po) cannot be switched off while the PA is operating")
				}
			}
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			return conn.Send(cat.EncodeMaxPowerLimiter(on))
		},
		SetNotch: func(on bool) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			if err := conn.Send(cat.EncodeNotch(on)); err != nil {
				return err
			}
			return conn.Send("NT")
		},
		SetNotchWidth: func(w int) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			cmd, err := cat.EncodeNotchWidth(w)
			if err != nil {
				return err
			}
			if err := conn.Send(cmd); err != nil {
				return err
			}
			return conn.Send("NW")
		},
		SetNotchPos: func(pos int) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			cmd, err := cat.EncodeNotchPos(pos)
			if err != nil {
				return err
			}
			if err := conn.Send(cmd); err != nil {
				return err
			}
			return conn.Send("BP")
		},
		SetNBType: func(typeB bool) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			if err := conn.Send(cat.EncodeNBType(typeB)); err != nil {
				return err
			}
			return conn.Send("NBT")
		},
		SetNBDepth: func(v int) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			cmd, err := cat.EncodeNBDepth(v)
			if err != nil {
				return err
			}
			if err := conn.Send(cmd); err != nil {
				return err
			}
			return conn.Send("NBD")
		},
		SetNBWidth: func(v int) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			cmd, err := cat.EncodeNBWidth(v)
			if err != nil {
				return err
			}
			if err := conn.Send(cmd); err != nil {
				return err
			}
			return conn.Send("NBW")
		},
		// TX equalizer (button + effect in the UI). Only for modes that have it. The
		// operator's ON choice stays for this session in that mode (the automatic
		// "off for remote operation" does not override it); the original state is
		// still put back when we let go.
		SetTXEQ: func(on bool) error {
			conn := rm.current()
			mode := st.Mode()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			if !cat.TXEQApplies(mode) {
				return fmt.Errorf("TX equalizer is not available in mode %s", mode)
			}
			eqMu.Lock()
			if on {
				eqUserOn[mode] = true
			} else {
				delete(eqUserOn, mode)
			}
			eqMu.Unlock()
			saveTXEQPref(mode, on)
			if err := conn.Send(cat.EncodeTXEQ(on)); err != nil {
				return err
			}
			return conn.Send("EQT0")
		},
		SetTXEQEffect: func(effect int) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			if !cat.TXEQApplies(st.Mode()) {
				return fmt.Errorf("TX equalizer is not available in mode %s", st.Mode())
			}
			cmd, err := cat.EncodeTXEQEffect(effect)
			if err != nil {
				return err
			}
			if err := conn.Send(cmd); err != nil {
				return err
			}
			saveTXEffectPref(st.Mode(), effect)
			markEffectChanged(txEff, st.Mode())
			conn.Send("EQT1")
			return conn.Send("UT")
		},
		// Same "operator's ON choice stays for this session in that mode" rule
		// as SetTXEQ above, via eqRxUserOn (forceRXEQOff checks it the same
		// way forceTXEQOff checks eqUserOn). Deliberately NOT gated on
		// cat.RXEQApplies the way SetTXEQ is gated on TXEQApplies: that
		// mode list is an unconfirmed assumption for RX (see RXEQApplies'
		// own comment), so this manual toggle keeps working exactly as
		// before in every mode regardless — only the new force-off/restore
		// machinery uses the assumption, nothing that could regress existing
		// behavior.
		SetRXEQ: func(on bool) error {
			conn := rm.current()
			mode := st.Mode()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			eqRxMu.Lock()
			if on {
				eqRxUserOn[mode] = true
			} else {
				delete(eqRxUserOn, mode)
			}
			eqRxMu.Unlock()
			saveRXEQPref(mode, on)
			if err := conn.Send(cat.EncodeRXEQ(on)); err != nil {
				return err
			}
			return conn.Send("EQR0")
		},
		SetRXEQEffect: func(effect int) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			cmd, err := cat.EncodeRXEQEffect(effect)
			if err != nil {
				return err
			}
			if err := conn.Send(cmd); err != nil {
				return err
			}
			saveRXEffectPref(st.Mode(), effect)
			markEffectChanged(rxEff, st.Mode())
			conn.Send("EQR1")
			return conn.Send("UR")
		},
		SetEQBands: func(tx bool, raw []int) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			cmd, err := cat.EncodeEQBands(tx, raw)
			if err != nil {
				return err
			}
			if err := conn.Send(cmd); err != nil {
				return err
			}
			// the radio's own reading shows what it really took (also after a 99 reset)
			if tx {
				return conn.Send("UT")
			}
			return conn.Send("UR")
		},
		QueryEQBands: func(tx bool) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			if tx {
				return conn.Send("UT")
			}
			return conn.Send("UR")
		},
		// TX Monitor ("MO0" on/off, "ML" level 0-20, Kenwood PC Command
		// Reference). Same "operator's ON choice stays for this session, and
		// is remembered for the next one" rule as TX/RX-EQ above (Nutzer-
		// Wunsch, 2026-10-14: "TX MON auch mit aufnehmen") — forceTXMonOff
		// checks txMonUserOn/txMonWant the same way forceTXEQOff checks
		// eqUserOn/txEqWant.
		SetTXMonitor: func(on bool) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			txMonMu.Lock()
			txMonUserOn = on
			txMonMu.Unlock()
			saveTXMonPref(on)
			if err := conn.Send(cat.EncodeTXMonitor(on)); err != nil {
				return err
			}
			return conn.Send("MO0")
		},
		SetTXMonitorLevel: func(level int) error {
			return sendEncoded(func() (string, error) { return cat.EncodeTXMonitorLevel(level) })
		},
		SetProc: func(enabled bool) error {
			err := sendEncoded(func() (string, error) { return cat.EncodeProc(enabled) })
			if err == nil {
				saveProcPref(enabled)
			}
			return err
		},
		SetProcType: func(hard bool) error {
			err := sendEncoded(func() (string, error) { return cat.EncodeProcType(hard) })
			if err == nil {
				saveProcType(hard)
			}
			return err
		},
		SetAnt: func(ant string) error {
			return sendEncoded(func() (string, error) {
				a := st.Antenna()
				a.Selected = ant
				return cat.EncodeAntenna(a)
			})
		},
		// RX ANT (Nutzer-Wunsch, 2026-12-04): the TS-890 has a dedicated
		// receive-only antenna input, toggled as the 2nd field of the same
		// "AN" command ANT 1/2 selection already uses (cat.Antenna.
		// RXAntEnabled) — the protocol support for this already existed
		// (ParseAntenna/EncodeAntenna), just never had its own UI control.
		// Same "resend all four AN fields, only change the one we mean"
		// pattern as SetAnt right above.
		SetRXAnt: func(enabled bool) error {
			return sendEncoded(func() (string, error) {
				a := st.Antenna()
				a.RXAntEnabled = enabled
				return cat.EncodeAntenna(a)
			})
		},
		SetPower: func(value int) error {
			return sendEncoded(func() (string, error) { return cat.EncodePower(value) })
		},
		SetMicGain: func(value int) error {
			return sendEncoded(func() (string, error) { return cat.EncodeMicGain(value) })
		},
		SetProcLevelIn: func(value int) error {
			err := sendEncoded(func() (string, error) {
				levels := st.ProcLevels()
				levels.Input = value
				return cat.EncodeProcLevels(levels)
			})
			if err == nil {
				saveProcLevelIn(value)
			}
			return err
		},
		SetProcLevelOut: func(value int) error {
			err := sendEncoded(func() (string, error) {
				levels := st.ProcLevels()
				levels.Output = value
				return cat.EncodeProcLevels(levels)
			})
			if err == nil {
				saveProcLevelOut(value)
			}
			return err
		},
		SetIFFilter: func(filter string) error {
			return sendEncoded(func() (string, error) { return cat.EncodeIFFilter(filter) })
		},
		SetTuner: func(enabled bool) error {
			if _, ampOn := st.PowerAndAmp(); ampOn && enabled {
				return fmt.Errorf("internal AT stays off while the PA is on")
			}
			return sendEncoded(func() (string, error) {
				t := st.Tuner()
				return cat.EncodeTuner(enabled, t.TuningActive), nil
			})
		},
		SetMeterMode: func(mode string) error {
			if meterCode(mode) == "" {
				mode = ""
			}
			wantMeterMu.Lock()
			defer wantMeterMu.Unlock()
			old := wantMeter
			if old == mode {
				return nil
			}
			wantMeter = mode
			conn := rm.current()
			if conn == nil {
				return nil // sent after the next connect
			}
			if code := meterCode(old); code != "" {
				if err := conn.Send("RM" + code + "0"); err != nil {
					return err
				}
			}
			if code := meterCode(mode); code != "" {
				return conn.Send("RM" + code + "1")
			}
			return nil
		},
		SetCompBarWanted: func(enabled bool) error {
			wantMeterMu.Lock()
			defer wantMeterMu.Unlock()
			if wantCompBar == enabled {
				return nil
			}
			wantCompBar = enabled
			conn := rm.current()
			if conn == nil {
				return nil // sent after the next connect
			}
			if enabled {
				return conn.Send("RM31")
			}
			return conn.Send("RM30")
		},
		SetTune: func() error {
			// The PA has its own tuner (PA TUNE); only a running internal
			// tune may still be stopped.
			if _, ampOn := st.PowerAndAmp(); ampOn && !st.Tuner().TuningActive {
				return fmt.Errorf("internal TUNE is not available while the PA is on")
			}
			return sendEncoded(func() (string, error) {
				t := st.Tuner()
				return cat.EncodeTuner(t.TXEnabled, !t.TuningActive), nil
			})
		},
		SetTX: func(transmitting bool) error {
			return sendEncoded(func() (string, error) { return cat.EncodeTX(transmitting), nil })
		},
		SetAudioWidth: func(widthHz int) error {
			return sendEncoded(func() (string, error) {
				mode, filterMode, _ := st.AudioFilterConfig()
				return cat.EncodeAudioWidth(mode, filterMode, widthHz)
			})
		},
		// VoIP jitter buffer (##KN4): the radio only accepts it for a KNS
		// admin login; re-read afterwards to show what it really took.
		// Audio peak filter (CW): on/off (AP0) and shift around the pitch
		// (AP1); re-read afterwards so the UI shows what the radio took.
		SetAPF: func(on bool) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			if err := conn.Send(cat.EncodeAPFOn(on)); err != nil {
				return err
			}
			return conn.Send("AP0")
		},
		SetAPFShift: func(hz int) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			if err := conn.Send(cat.EncodeAPFShift(hz)); err != nil {
				return err
			}
			return conn.Send("AP1")
		},
		SetAPFBandwidth: func(idx int) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			cmd, err := cat.EncodeAPFBandwidth(idx)
			if err != nil {
				return err
			}
			if err := conn.Send(cmd); err != nil {
				return err
			}
			return conn.Send("AP2")
		},
		SetAPFGain: func(gain int) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			cmd, err := cat.EncodeAPFGain(gain)
			if err != nil {
				return err
			}
			if err := conn.Send(cmd); err != nil {
				return err
			}
			return conn.Send("AP3")
		},
		SetJitterBuffer: func(ms int) error {
			if !st.Snapshot().RadioAdmin {
				return fmt.Errorf("jitter buffer needs a KNS admin login")
			}
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			cmd := cat.EncodeJitterBuffer(ms)
			if err := conn.Send(cmd); err != nil {
				return err
			}
			return conn.Send("##KN4")
		},
		// VoIP audio input/output level ("##KN3", Nutzer-Wunsch 2026-10-14):
		// same admin-only-to-set, anyone-can-read rule as the jitter buffer
		// above.
		SetVoipInLevel: func(level int) error {
			if !st.Snapshot().RadioAdmin {
				return fmt.Errorf("VoIP audio level needs a KNS admin login")
			}
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			cmd, err := cat.EncodeVoipLevel(false, level)
			if err != nil {
				return err
			}
			if err := conn.Send(cmd); err != nil {
				return err
			}
			return conn.Send(cat.EncodeVoipLevelQuery(false))
		},
		SetVoipOutLevel: func(level int) error {
			if !st.Snapshot().RadioAdmin {
				return fmt.Errorf("VoIP audio level needs a KNS admin login")
			}
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			cmd, err := cat.EncodeVoipLevel(true, level)
			if err != nil {
				return err
			}
			if err := conn.Send(cmd); err != nil {
				return err
			}
			return conn.Send(cat.EncodeVoipLevelQuery(true))
		},
		// Switch the SSB filter display between hi/lo cut and shift/width (menu
		// EX00611, or EX00612 in the data modes); re-read both the menu item
		// and the passband values, whose meaning changes with it.
		SetSSBFilterMode: func(hiLoCut bool) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			mode, _, _ := st.AudioFilterConfig()
			data := mode == "LSB-D" || mode == "USB-D"
			if mode != "LSB" && mode != "USB" && !data {
				return fmt.Errorf("SSB filter mode doesn't apply to mode %q", mode)
			}
			item := "EX00611"
			if data {
				item = "EX00612"
			}
			for _, cmd := range []string{cat.EncodeSSBFilterMode(data, hiLoCut), item, "SH0", "SL0"} {
				if err := conn.Send(cmd); err != nil {
					return err
				}
			}
			return nil
		},
		SetShift: func(hz int) error {
			return sendEncoded(func() (string, error) {
				mode, filterMode, _ := st.AudioFilterConfig()
				return cat.EncodeShift(mode, filterMode, hz)
			})
		},
		SetLoCut: func(hz int) error {
			return sendEncoded(func() (string, error) {
				mode, filterMode, _ := st.AudioFilterConfig()
				return cat.EncodeLoCut(mode, filterMode, hz)
			})
		},
		SetHiCut: func(hz int) error {
			return sendEncoded(func() (string, error) {
				mode, filterMode, _ := st.AudioFilterConfig()
				return cat.EncodeHiCut(mode, filterMode, hz)
			})
		},
		SetScopeRate: func(rate string) error {
			err := sendEncoded(func() (string, error) { return cat.EncodeBandScopeRate(rate) })
			if err == nil {
				scopeRateMu.Lock()
				scopeRate = rate
				scopeRateMu.Unlock()
				st.SetScopeRate(rate)
				broadcastState()
			}
			return err
		},
		SetScopeSpan: func(hz int) error {
			return sendEncoded(func() (string, error) { return cat.EncodeBandScopeSpan(hz), nil })
		},
		ResetRXAudio: resetRXAudio,
		Disconnect:   disconnectRadio,
		// Idle restore (Nutzer-Wunsch, 2026-10-14): "last browser gone" (+15s
		// grace, see clientIdleRestoreDelay in web.go) puts PROC/MIC
		// input/TX-EQ/RX-EQ/TX monitor back to normal shack operation, same
		// restoreRadioSettings bundle the Trennen button and radio-power-off
		// already use, but WITHOUT closing the KNS connection — the Pi stays
		// dialled into the radio regardless of client count. Also clears
		// remoteActive itself, so a later plain radio reconnect (no client
		// around) won't re-apply anything. This is the ONE place remoteActive
		// is cleared (see its own and
		// restoreRadioSettings' comments) — done unconditionally, even if no
		// radio happens to be connected right now, since "no clients" always
		// means "not remote active" regardless.
		OnAllClientsGone: func() {
			remoteActive.Store(false)
			// Auto Power OFF's idle clock starts fresh exactly when the radio
			// genuinely becomes unattended (see its own comment further up) —
			// not from whatever idle time had already quietly built up
			// beforehand.
			lastActivity.Store(time.Now().UnixMilli())
			conn := rm.current()
			if conn == nil {
				return
			}
			log.Println("radio: no browser clients left, restoring shack-normal PROC/MIC input/TX-EQ/RX-EQ/TX monitor/band scope mode")
			restoreRadioSettings(conn)
			if err := conn.Send("##VP0"); err != nil {
				log.Printf("main: stopping the idle VoIP stream failed: %v", err)
			} else {
				log.Println("audio: no browser clients, VoIP stream stopped")
			}
		},
		// The counterpart (Nutzer-Wunsch, 2026-10-14): remote-operation
		// overrides apply only once someone is ACTUALLY here, not just
		// because the radio happens to be connected — see remoteActive's own
		// comment above. Fires on every 0->1 client transition, including
		// the very first client this process ever sees (not only ones
		// following an actual OnAllClientsGone restore). Mirrors the steps
		// connectRadio runs once at login (go applyTXSource / go
		// applyProcSettings / onModeChanged's forceTXEQOff/forceRXEQOff) —
		// onModeChanged is called directly rather than only resetting
		// eqChecked/eqRxChecked the way connectRadio does, because st.Mode()
		// is already known here (the radio's been connected and reporting
		// for a while) — connectRadio's fresh-dial case has to wait for the
		// first OM0 reply instead since the mode isn't known yet at that
		// point.
		OnFirstClientConnected: func() {
			remoteActive.Store(true)
			conn := rm.current()
			if conn == nil {
				return
			}
			log.Println("radio: first browser client connected, applying remote-operation PROC/MIC input/TX-EQ/RX-EQ/TX monitor/band scope mode/averaging")
			// A fresh VoIP stream for the new listener (off/on cycle, so it
			// also starts clean if it was still running, e.g. a page reload).
			go func() {
				if err := resetRXAudio(); err != nil {
					log.Printf("audio: starting the VoIP stream for the new client failed: %v", err)
				} else {
					log.Println("audio: VoIP stream started fresh for the first browser client")
				}
			}()
			go applyTXSource(conn)
			go applyProcSettings(conn)
			go forceTXMonOff(conn)
			go applyBandScopeCenter(conn)
			go applyBandScopeAveraging(conn)
			onModeChanged()
		},
		// Voice message memory ("TX Messages", desktop only — see the
		// overlay's own comment in app.js). From the official TS-890 PC
		// Command Reference (operator-provided screenshots, 2026-10-27), not
		// in open890 at all.
		SetVoiceMsgOverlay: func(open bool) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			if err := conn.Send(cat.EncodePBListDisplay(open)); err != nil {
				return err
			}
			beepWanted.Store(open)
			if !open {
				restoreBeep(conn)
				applyTxAttenDefault() // safety net: in case the overlay closed mid-recording
				return nil
			}
			go muteBeep(conn) // reads the old volume first, which can take a moment
			// The reference notes PB1-PB6 refuse ("?") until the Voice
			// Message List display is actually on, which isn't instant — so
			// these follow a short delay rather than going out right behind
			// PB01 on the same write. Not timed against the real radio; a
			// plausible, generous guess, same spirit as several other such
			// delays in this file (e.g. the VoIP VP0/VP1 reset).
			go func() {
				time.Sleep(200 * time.Millisecond)
				conn := rm.current()
				if conn == nil {
					return
				}
				for _, q := range []string{"PB1", "PB5", "PB6"} {
					if err := conn.Send(q); err != nil {
						log.Printf("main: querying %q for the TX Messages overlay failed: %v", q, err)
					}
				}
				for ch := 1; ch <= 6; ch++ {
					if q, err := cat.EncodePBRegistrationQuery(ch); err == nil {
						_ = conn.Send(q)
					}
					if q, err := cat.EncodePBNameQuery(ch); err == nil {
						_ = conn.Send(q)
					}
					if q, err := cat.EncodePBRepeatQuery(ch); err == nil {
						_ = conn.Send(q)
					}
				}
			}()
			return nil
		},
		VoiceMsgControl: func(channel, op int) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			cmd, err := cat.EncodePBPlayback(channel, op)
			if err != nil {
				return err
			}
			return conn.Send(cmd)
		},
		SetVoiceMsgRepeat: func(channel int, on bool) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			cmd, err := cat.EncodePBRepeat(channel, on)
			if err != nil {
				return err
			}
			return conn.Send(cmd)
		},
		SetVoiceMsgName: func(channel int, name string) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			cmd, err := cat.EncodePBName(channel, name)
			if err != nil {
				return err
			}
			return conn.Send(cmd)
		},
		// First half of a recording: source (PB5) and "ready" (LM<ch>1, the
		// first LM2 try, 2026-10-29, was refused with "?" because the
		// reference allows the start only while the channel is ready; that
		// op 1 can be SET is an assumption that worked live). The browser
		// then starts the mic so the radio's ALC settles, and only then sends
		// the start (SetVoiceMsgRecording, LM<ch>2) - Nutzer-Wunsch 2026-10-30.
		PrepareVoiceMsgRecording: func(channel, source int) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			readyCmd, err := cat.EncodeVoiceMsgChannelOp(channel, cat.VoiceMsgLMOpReady)
			if err != nil {
				return err
			}
			st.MarkVoiceRecActivity()
			if err := conn.Send(readyCmd); err != nil {
				return err
			}
			// source only after the ready command went out (Nutzer-Wunsch 2026-10-30)
			sourceCmd, err := cat.EncodePBRecordingSource(source)
			if err != nil {
				return err
			}
			return conn.Send(sourceCmd)
		},
		// Recording uses LM only (Nutzer-Screenshot of the LM reference,
		// 2026-10-29): LM<channel>2 starts recording (valid only while the
		// channel's recording is "ready" and the Voice Message List display
		// PB0 is on), LM<channel>0 ends it. The earlier RE1/RE0 second step
		// is gone: RE has no channel parameter and the reference ties the
		// start to LM. PB5 (source) is sent once before starting. The radio
		// refuses with "?" when it is not ready; the "radio: > LM.." and
		// "radio: reply" log lines show that. Not live-verified yet.
		SetVoiceMsgRecording: func(channel int, recording bool, source int) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			if !recording {
				stopCmd, err := cat.EncodeVoiceMsgRecordStop(channel)
				if err != nil {
					return err
				}
				err = conn.Send(stopCmd)
				applyTxAttenDefault() // back to the configured MIC PCM Scaling Faktor
				return err
			}
			startCmd, err := cat.EncodeVoiceMsgRecordStart(channel)
			if err != nil {
				return err
			}
			applyVoiceMsgRecAttenuation()
			return conn.Send(startCmd)
		},
		SetAudioScope: func(on bool) error {
			audioScopeWanted.Store(on)
			conn := rm.current()
			if conn == nil {
				return nil // sent after the next connect
			}
			return conn.Send(cat.EncodeAudioScope(on))
		},
		SetTXAttenDefault: setTxAttenDefault,
		DeleteVoiceMsg: func(channel int) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			cmd, err := cat.EncodeVoiceMsgDelete(channel)
			if err != nil {
				return err
			}
			if err := conn.Send(cmd); err != nil {
				return err
			}
			// LM's own answer only carries channel/op/elapsed (no
			// registered/length/name), so the row would otherwise keep
			// showing the just-deleted recording until something else
			// happened to re-query it. Re-query PB2 (and PB4, since a
			// deleted channel likely loses its name too) after a short
			// pause for the radio to actually process the delete — same
			// "give the radio a moment, then re-query" pattern as
			// SetVoiceMsgOverlay's own channel queries above.
			go func() {
				time.Sleep(200 * time.Millisecond)
				if conn := rm.current(); conn != nil {
					if q, err := cat.EncodePBRegistrationQuery(channel); err == nil {
						_ = conn.Send(q)
					}
					if q, err := cat.EncodePBNameQuery(channel); err == nil {
						_ = conn.Send(q)
					}
				}
			}()
			return nil
		},
		// Does not turn PB0 back off afterward (unlike SetVoiceMsgOverlay's
		// close path) — a quick send that happened without the overlay ever
		// being opened has no "close" moment to hook that into, and turning
		// the display off while a just-started playback might still be
		// running is an unverified risk not worth taking for a purely
		// cosmetic radio-display state. Worst case it stays on until the
		// overlay is opened and closed once (same as leaving the overlay
		// itself open always has).
		QuickSendVoiceMsg: func(channel int) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			// Defense in depth — app.js already refuses this and opens the
			// overlay instead when the selected channel isn't known to have
			// a recording (see State.VoiceMsgChannelRegistered's own
			// comment on the DSP error this avoids).
			if !st.VoiceMsgChannelRegistered(channel) {
				return fmt.Errorf("TX message channel %d has no recording", channel)
			}
			cmd, err := cat.EncodePBPlayback(channel, cat.VoiceMsgOpSend)
			if err != nil {
				return err
			}
			// Skip the on/wait round trip if the list display is already
			// known to be on (st.VoiceMsgListOn — e.g. the TX Messages
			// overlay is open right now), same reasoning/delay as
			// SetVoiceMsgOverlay above otherwise.
			if st.VoiceMsgListOn() {
				return conn.Send(cmd)
			}
			if err := conn.Send(cat.EncodePBListDisplay(true)); err != nil {
				return err
			}
			go func() {
				time.Sleep(200 * time.Millisecond)
				if conn := rm.current(); conn != nil {
					if err := conn.Send(cmd); err != nil {
						log.Printf("main: quick-sending TX message channel %d failed: %v", channel, err)
					}
				}
			}()
			return nil
		},
		AddMarker: func(hz int) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			cmd, err := cat.EncodeMarkerRegister(hz)
			if err != nil {
				return err
			}
			if err := conn.Send(cmd); err != nil {
				return err
			}
			time.Sleep(200 * time.Millisecond) // let the radio actually register it before reading the list back
			return refreshMarkers()
		},
		DeleteMarker: func(num int) error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			cmd, err := cat.EncodeMarkerDeleteByNumber(num)
			if err != nil {
				return err
			}
			if err := conn.Send(cmd); err != nil {
				return err
			}
			time.Sleep(200 * time.Millisecond)
			return refreshMarkers()
		},
		DeleteAllMarkers: func() error {
			conn := rm.current()
			if conn == nil {
				return fmt.Errorf("not connected to radio")
			}
			if err := conn.Send(cat.EncodeMarkerDeleteAll()); err != nil {
				return err
			}
			time.Sleep(200 * time.Millisecond)
			return refreshMarkers()
		},
		RefreshMarkers: refreshMarkers,
	}

	txAudio := web.TXAudio{
		Sender:     txm.current,
		NewDecoder: audio.NewOpusDecoder,
		Relay:      broadcastRXAudio,
	}
	srv = web.New(h, st, controls, web.AudioHubs{PCM: pcmHub, Opus: opusHub}, txAudio, waterfallHub)
	srv.SetAudioScopeHub(audioScopeHub)
	// the chat history survives restarts: loaded now, written 30 s after a change and at shutdown (web.ChatFlush)
	srv.SetChatStore(
		func() ([]byte, bool) { return cfgStore.Read("chat") },
		func(data []byte) error { return cfgStore.Write("chat", data) },
	)
	// DX spot backlog survives restarts too (Nutzer-Wunsch 2026-12-08), same
	// pattern as chat above: loaded now (SetDXSpotStore itself drops
	// anything already past dxBacklogMaxAge), written 30 s after a change
	// and at shutdown (web.DXSpotFlush).
	srv.SetDXSpotStore(
		func() ([]byte, bool) { return cfgStore.Read("dxspots") },
		func(data []byte) error { return cfgStore.Write("dxspots", data) },
	)
	// FT8 own-station locator (Nutzer-Wunsch 2026-11-30): survives restarts,
	// same config.Store pattern as everything else kept in
	// open890rc-config.json.
	srv.SetFT8LocatorStore(
		func() (string, bool) {
			data, ok := cfgStore.Read("ft8")
			if !ok {
				return "", false
			}
			var c struct {
				Locator string `json:"locator"`
			}
			if json.Unmarshal(data, &c) != nil || c.Locator == "" {
				return "", false
			}
			return c.Locator, true
		},
		func(loc string) error {
			data, _ := json.Marshal(struct {
				Locator string `json:"locator"`
			}{loc})
			return cfgStore.Write("ft8", data)
		},
	)
	// FT8 own station call sign for TX (Nutzer-Wunsch 2026-12-23, "Das Call
	// soll man oben in den settings auch eingeben können") -- its own section
	// (not folded into "ft8" above: config.Store.Write replaces a section's
	// whole JSON blob, writing the locator and the call sign into the same
	// one from two different save callbacks would have each one clobber the
	// other's most recent value).
	srv.SetFT8CallStore(
		func() (string, bool) {
			data, ok := cfgStore.Read("ft8call")
			if !ok {
				return "", false
			}
			var c struct {
				Call string `json:"call"`
			}
			if json.Unmarshal(data, &c) != nil || c.Call == "" {
				return "", false
			}
			return c.Call, true
		},
		func(call string) error {
			data, _ := json.Marshal(struct {
				Call string `json:"call"`
			}{call})
			return cfgStore.Write("ft8call", data)
		},
	)
	// FT8 TX settings (Sendepegel/Zeitversatz/Wiederholungen/Anzahl CQ), admin
	// only, same reasoning as the separate section above.
	srv.SetFT8TxSettingsStore(
		func() ([]byte, bool) { return cfgStore.Read("ft8tx") },
		func(data []byte) error { return cfgStore.Write("ft8tx", data) },
	)
	// An uploaded FT8 country DB (Nutzer-Wunsch 2026-11-30: "soll einen
	// Neustart überleben, im gleichen Verzeichnis wie open890rc") -- a plain
	// file next to open890rc-config.json/-users.json/-cert.pem etc. (not a
	// cfgStore section: it's the raw cty.dat text format, not JSON, and can
	// be ~100 KB, much bigger than everything else kept there).
	const ft8CtyFile = "open890rc-cty.dat"
	srv.SetFT8CtyStore(
		func() ([]byte, bool) {
			data, err := os.ReadFile(ft8CtyFile)
			if err != nil {
				return nil, false
			}
			return data, true
		},
		func(data []byte) error {
			return os.WriteFile(ft8CtyFile, data, 0o644)
		},
	)
	// Whether the embedded default or ft8CtyFile is in effect, and since when: the file's own
	// mtime (set by the WriteFile call above, no separate timestamp to keep in sync) for an
	// uploaded cty.dat, else ft8dec.EmbeddedCtyDate (Nutzer-Wunsch 2026-12-24: "Build-Datum der
	// mitgelieferten cty.dat"). Shown next to "cty.dat aktualisieren" in the FT8 settings window.
	srv.SetFT8CtyStatus(func() (bool, string) {
		fi, err := os.Stat(ft8CtyFile)
		if err != nil {
			return false, ft8dec.EmbeddedCtyDate
		}
		return true, fi.ModTime().Format("02.01.2006")
	})
	// Initial DX cluster display state, deferred until here (see the long
	// comment at connectDXCluster's own declaration for why):
	// srv.SetDXClusterState must exist before this can call it. Does NOT
	// connect here even if "auto connect" is on -- that is now the poll
	// loop's job (declared near dxCfg/connectDXCluster further up), tied to
	// the radio session actually being up rather than firing unconditionally
	// at server start regardless of whether the TS-890 itself is on
	// (Nutzer-Wunsch 2026-12-07). The poll runs every 2s and picks this up
	// on its own once st.Connected() is true, whether that happened already
	// (the KNS auto-connect above, if configured, has already run by the
	// time execution reaches this point) or happens later.
	srv.SetDXClusterState(false, dxCfg.Host, dxCfg.Port, dxCfg.Callsign, dxCfg.Auto, "")

	// Graceful shutdown on Ctrl-C/SIGTERM. Without this, killing the process
	// (there was no signal handling at all before) leaves the OS to just
	// reap the CAT TCP socket — which closes it, but never sends "##VP0" to
	// tell the radio to stop its RTP audio stream first. Live-reported
	// (2026-09-30): the radio keeps blindly firing RTP packets at the now-
	// dead UDP destination (RX audio is decoupled from the CAT session) —
	// every one of those gets an ICMP
	// "port unreachable" back once nothing's listening, and the TS-890's own
	// network stack apparently can't handle that flood for long: it stopped
	// responding to even plain ping until power-cycled. Sending "##VP0"
	// before exiting stops that stream cleanly, the same toggle already used
	// by the RX-audio reset button elsewhere in this file.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		log.Println("shutting down...")
		srv.ChatFlush()
		srv.DXSpotFlush()
		if conn := rm.current(); conn != nil {
			restoreRadioSettings(conn)
			if err := conn.Send("##VP0"); err != nil {
				log.Printf("shutdown: stopping RX audio stream: %v", err)
			}
			conn.Close()
		}
		os.Exit(0)
	}()

	if *noTLS {
		log.Printf("web interface on http://%s (no TLS: RX audio only works from literally \"localhost\")", *webAddr)
		log.Fatal(http.ListenAndServe(*webAddr, srv.Handler()))
	}

	cert, err := web.EnsureSelfSignedCert(*certFile, *keyFile)
	if err != nil {
		log.Fatalf("setting up TLS certificate: %v", err)
	}

	httpsSrv := &http.Server{
		Addr:      *webAddr,
		Handler:   srv.Handler(),
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}},
		// net/http logs "TLS handshake error" to the default logger for
		// every failed handshake, including totally routine ones for a
		// self-signed cert: a browser/OS reconnecting before the one-time
		// certificate warning is accepted, or a stray probe from something
		// else on the LAN. Filtered out here since it's noise, not
		// something actionable — everything else still logs normally.
		ErrorLog: log.New(tlsHandshakeErrorFilter{out: os.Stderr}, "", log.LstdFlags),
	}
	log.Printf("web interface on https://%s (self-signed cert — accept the browser's one-time warning)", *webAddr)
	go serveRedirect(*httpRedirect, *lanHTTPSPort, *webAddr)
	go serveLANHTTPS(httpsSrv, *lanHTTPSPort, *webAddr)
	log.Fatal(httpsSrv.ListenAndServeTLS("", ""))
}

// lanAddrs lists the addresses of this machine's network interfaces that count as "the LAN": no loopback, no tailscale
// (tailscale itself listens on its own address on port 443), no link-local IPv6 (it would need a zone).
func lanAddrs() []net.IP {
	var out []net.IP
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || strings.HasPrefix(ifc.Name, "tailscale") {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.IsLoopback() || ipn.IP.IsLinkLocalUnicast() || ipn.IP.IsLinkLocalMulticast() {
				continue
			}
			out = append(out, ipn.IP)
		}
	}
	return out
}

// serveLANHTTPS serves the same https server on the given port on every LAN address (see lanAddrs), so that the page opens
// without a port number. Ports below 1024 need CAP_NET_BIND_SERVICE; an address that cannot be bound is only logged, the page
// stays reachable on -web as before.
func serveLANHTTPS(srv *http.Server, port, webAddr string) {
	if port == "" || port == "off" {
		return
	}
	if _, p, err := net.SplitHostPort(webAddr); err == nil && p == port {
		return // already served there
	}
	for _, ip := range lanAddrs() {
		addr := net.JoinHostPort(ip.String(), port)
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			log.Printf("web interface not available on https://%s (%v)", addr, err)
			continue
		}
		log.Printf("web interface also on https://%s", addr)
		go func() {
			if err := srv.ServeTLS(ln, "", ""); err != nil {
				log.Printf("https on %s stopped: %v", ln.Addr(), err)
			}
		}()
	}
}

// serveRedirect answers plain http:// on the given address (normally :80) with a redirect to the https page, so that the
// bare name typed into a browser works. If it cannot be bound, the page stays reachable over https as before.
func serveRedirect(redirect, lanPort, webAddr string) {
	if redirect == "" || redirect == "off" {
		return
	}
	port := lanPort
	if port == "" || port == "off" {
		if _, p, err := net.SplitHostPort(webAddr); err == nil {
			port = p
		} else {
			port = "8080"
		}
	}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if hh, _, err := net.SplitHostPort(host); err == nil {
			host = hh
		}
		if strings.Contains(host, ":") { // an IPv6 address needs its brackets back
			host = "[" + strings.Trim(host, "[]") + "]"
		}
		target := "https://" + host
		if port != "443" {
			target += ":" + port
		}
		http.Redirect(w, r, target+r.URL.RequestURI(), http.StatusTemporaryRedirect)
	})
	srv := &http.Server{Addr: redirect, Handler: h, ErrorLog: log.New(tlsHandshakeErrorFilter{out: os.Stderr}, "", log.LstdFlags)}
	log.Printf("http redirect on %s to https (port %s)", redirect, port)
	if err := srv.ListenAndServe(); err != nil {
		log.Printf("http redirect not available (%v): the page stays reachable over https only", err)
	}
}
