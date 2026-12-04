// Package dxcluster talks to a classic "DX cluster" spot feed (dxcluster.net
// and the wider AR-Cluster/DXSpider/CC-Cluster family) over a plain TCP text
// connection: a login prompt asking for a callsign (sometimes followed by a
// password prompt), then a continuous stream of newline-terminated ASCII
// lines, most of them spot announcements in the classic form
//
//	DX de SPOTTER-#:    14074.0  DXCALL       comment text           1234Z
//
// NONE of this has been verified against a real cluster (no network access
// to dxcluster.net while this was written). The line format follows the
// widely documented classic AR-Cluster convention that practically every DX
// cluster software still emits for backward compatibility with plain telnet
// clients, and "ask for a callsign, maybe a password" is the common login
// pattern across that software family -- but dxcluster.net's own exact
// prompt wording and port are unconfirmed. DefaultPort below is a common
// default for this class of server, not a confirmed fact about this
// particular site. Test against the real server with real credentials
// before relying on this.
package dxcluster

import (
	"bufio"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// DefaultPort is a commonly used telnet port for this class of server
// (unconfirmed for dxcluster.net specifically -- see the package comment).
const DefaultPort = 7300

// Spot is one DX spot announcement.
type Spot struct {
	FreqHz      int       // dial frequency, converted from the cluster's kHz
	DXCall      string    // the station being spotted
	Spotter     string    // who sent the spot (node suffix like "-#" stripped)
	Comment     string    // free text, often has the mode/report in it, may be empty
	ClusterTime string    // the "HHMMZ" field as received, display-only (today's UTC per the cluster's clock, ambiguous across midnight)
	ReceivedAt  time.Time // when we parsed it, the authoritative time for "how old is this spot"
}

// spotLine matches the classic AR-Cluster spot announcement. The spotter's
// callsign may carry a "-#" node suffix (stripped, not captured); frequency
// is in kHz with an optional decimal; the comment is free text and may be
// empty; the time is a 4-digit HHMM followed by "Z".
// Deliberately NOT anchored at the end ("$"): real spot lines from
// dxcluster.net carry one or more trailing BEL characters (0x07) after the
// "HHMMZ" field (confirmed live; readLoop already strips them, but matching
// without a strict end-anchor here means any other trailing junk a cluster
// might add -- a BEL, stray whitespace, anything -- is tolerated too,
// instead of silently failing to parse every single spot the way the
// original anchored version did).
var spotLine = regexp.MustCompile(`^DX de ([A-Za-z0-9/]+)(?:-#)?:\s+(\d+(?:\.\d+)?)\s+([A-Za-z0-9/]+)\s*(.*?)\s*(\d{4})Z`)

// ParseSpot parses one line of cluster output. ok is false for anything that
// is not a "DX de" spot announcement (login banners, "WWV de", chat between
// spotters, etc.) -- callers should just skip those, not treat them as
// errors.
func ParseSpot(line string) (Spot, bool) {
	m := spotLine.FindStringSubmatch(line)
	if m == nil {
		return Spot{}, false
	}
	khz, err := strconv.ParseFloat(m[2], 64)
	if err != nil {
		return Spot{}, false
	}
	return Spot{
		FreqHz:      int(khz*1000 + 0.5),
		Spotter:     m[1],
		DXCall:      m[3],
		Comment:     strings.TrimSpace(m[4]),
		ClusterTime: m[5],
		ReceivedAt:  time.Now(),
	}, true
}

// Client describes how to connect and log in.
type Client struct {
	Host     string
	Port     int
	Callsign string
	Password string // optional, sent only if the server's prompt mentions one
}

const (
	dialTimeout    = 8 * time.Second
	writeDelay     = 150 * time.Millisecond // a beat between TCP connect and sending the callsign, in case the server is slow to show its prompt (not measured against a real server)
	loginTimeout   = 20 * time.Second       // give up if no login/call prompt shows up within this long
	passwordWindow = 3 * time.Second        // after sending the callsign, how long to watch for a password prompt before moving on regardless
)

// Dial connects to the cluster, performs the login handshake (see login
// below -- confirmed live against dxcluster.net: its "login:" prompt has no
// trailing newline, so the handshake reads raw bytes rather than lines),
// and starts a background goroutine that reads spot lines and calls onSpot
// for each one. onClose, if not nil, is called
// once the connection ends for any reason (network error, the server
// closing it, or Close being called). It blocks only for the TCP connect
// itself -- there is no cluster-side acknowledgement of a successful login
// to wait for (unlike the radio's own KNS handshake), so a wrong callsign/
// password may just silently never produce spots; that limitation is
// inherent to this protocol family, not a bug here.
func Dial(c Client, onSpot func(Spot), onClose func()) (*Conn, error) {
	if c.Port == 0 {
		c.Port = DefaultPort
	}
	addr := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	nc, err := net.DialTimeout("tcp", addr, dialTimeout)
	if err != nil {
		return nil, fmt.Errorf("dxcluster: dial %s: %w", addr, err)
	}
	conn := &Conn{conn: nc}
	go conn.readLoop(c, onSpot, onClose)
	return conn, nil
}

// Conn is one open cluster connection.
type Conn struct {
	conn net.Conn
}

// Close ends the connection; the readLoop's onClose callback still fires
// once the resulting read error is noticed.
func (c *Conn) Close() error {
	return c.conn.Close()
}

func (c *Conn) readLoop(cfg Client, onSpot func(Spot), onClose func()) {
	defer func() {
		c.conn.Close()
		if onClose != nil {
			onClose()
		}
	}()
	if !c.login(cfg) {
		return
	}
	scanner := bufio.NewScanner(c.conn)
	scanner.Buffer(make([]byte, 0, 4096), 1<<16)
	for scanner.Scan() {
		// Confirmed live against dxcluster.net: real spot lines end with one or
		// more BEL characters (0x07, "\a") after the "HHMMZ" field -- presumably
		// meant to sound an audible alert in old-school terminal clients. TrimRight
		// alone would not have caught this (regexp's \s does not match \a), so
		// every real spot line failed to parse until this was found and fixed.
		line := strings.TrimRight(strings.TrimRight(scanner.Text(), "\r"), "\a")
		if spot, ok := ParseSpot(line); ok && onSpot != nil {
			onSpot(spot)
		}
	}
}

// login performs the handshake over the raw connection, not a line-based
// reader: dxcluster.net's "login:" prompt (confirmed live against the real
// server) has no trailing newline -- it waits for the reply on the same
// line -- so a newline-splitting reader like bufio.Scanner blocks forever
// waiting for a line that never arrives, and the server eventually drops
// the idle connection (this was a real, confirmed bug: the connection
// dropped after ~60s on every attempt because the callsign was never sent).
// Reads raw chunks into a small rolling buffer instead and checks it for the
// prompt substrings after every read. Returns false if the connection ended
// (network error/EOF) before a call/login prompt ever showed up.
func (c *Conn) login(cfg Client) bool {
	buf := make([]byte, 0, 512)
	chunk := make([]byte, 512)
	c.conn.SetReadDeadline(time.Now().Add(loginTimeout))
	for {
		n, err := c.conn.Read(chunk)
		if n > 0 {
			buf = append(buf, chunk[:n]...)
			if len(buf) > 2048 {
				buf = buf[len(buf)-2048:]
			}
			lower := strings.ToLower(string(buf))
			if strings.Contains(lower, "call") || strings.Contains(lower, "login") {
				break
			}
		}
		if err != nil {
			return false
		}
	}
	time.Sleep(writeDelay)
	fmt.Fprintf(c.conn, "%s\r\n", cfg.Callsign)
	if cfg.Password != "" {
		buf = buf[:0]
		c.conn.SetReadDeadline(time.Now().Add(passwordWindow))
		for {
			n, err := c.conn.Read(chunk)
			if n > 0 {
				buf = append(buf, chunk[:n]...)
				if strings.Contains(strings.ToLower(string(buf)), "password") {
					fmt.Fprintf(c.conn, "%s\r\n", cfg.Password)
					break
				}
			}
			if err != nil {
				break // just the password-window timeout, or a real error either way -- move on to normal reading
			}
		}
	}
	c.conn.SetReadDeadline(time.Time{}) // clear: the rest of the connection has no deadline
	return true
}
