// tx.go sends the browser's mic audio to the radio as RTP-framed UDP,
// matching the format open890 uses for TX voice (lib/open890/tcp_client.ex,
// make_tx_voip_packet): 320 samples (20ms) of 16-bit PCM per packet,
// attenuated, converted to unsigned, big-endian, and wrapped in an RTP
// header shaped like RX's but with a fixed zero timestamp — verified
// against open890's source, not independently confirmed live (that needs an
// actual over-the-air test, which only the operator can do).
package audio

import (
	"encoding/binary"
	"fmt"
	"math"
	"net"
	"sync"
)

const (
	// TXFrameSamples is the number of samples per TX packet (20ms at
	// 16kHz), matching the radio's own RX audio framing and open890's TX
	// implementation.
	TXFrameSamples = 320

	// TXAttenuation scales each sample down before sending. Whatever the
	// radio's actual reason is for wanting a quieter signal here (we don't
	// have a Kenwood spec confirming it treats the network input like an
	// analog mic line, or any other mechanistic explanation -- that's an
	// unverified guess some earlier docs here stated as fact) a quiet
	// signal is empirically necessary: a packet capture of the official
	// Kenwood ARCP-890 app's own TX audio (2026-11-29) showed its own
	// speech peaks sitting around 9% of full scale (-20.7 dBFS), nowhere
	// near full scale, confirming open890's own factor (0.01, also
	// undocumented there) was in the right ballpark, just too conservative.
	// Raised to match that measured value -- not an exact derivation (we
	// only know the official app's wire-level output, not its internal
	// gain staging before that point), but a real, evidence-based number
	// instead of a blindly inherited guess. Adjustable live via the "MIC
	// PCM Scaling Faktor" slider (Server Settings > TS890); this is just
	// the startup default. Needs a live on-air retest.
	TXAttenuation = 0.09

	// txSrcPort is the local UDP port TX audio is sent from — matches
	// open890's own choice; whether the radio actually requires this
	// specific source port isn't independently confirmed, but there's no
	// reason to risk deviating from a known-working value. The destination
	// port (the radio's own VoIP port, the same one it sends RX audio FROM,
	// used bidirectionally) is caller-supplied now instead of a hardcoded
	// constant — see NewTXSender — since it's user-configurable (KNS VoIP
	// port, default 60001).
	txSrcPort = 60002

	txSSRC = 0x38393000
)

// TXSender streams mic audio to the radio over UDP, RTP-framed the way the
// radio's own TX audio ingest expects. Send is safe for concurrent use
// (guarded by mu) — found the hard way live: an earlier diagnostic test
// tone feature and real mic audio both called Send on the same TXSender
// with no coordination above this layer, and without a lock here, two
// goroutines racing on the bare seq++ interleaved their packets onto the
// wire in an unpredictable order, sounding exactly like random audio
// dropouts. That diagnostic feature is gone now, but the same lesson as
// radio.Conn's write mutex applies generally: don't leave a shared
// resource's writes unserialized just because today's callers happen not
// to overlap.
type TXSender struct {
	conn *net.UDPConn
	mu   sync.Mutex
	seq  uint16
	// atten overrides TXAttenuation when set (> 0), see SetAttenuation.
	atten float64
}

// SetAttenuation changes the sample scale factor used by Send (0 restores the
// TXAttenuation default). Called by cmd/open890rc/main.go's applyTxAttenDefault
// whenever the "MIC PCM Scaling Faktor" setting changes or a new TXSender is
// created -- voice message recording shares this same value now (Nutzer-
// Wunsch, 2026-11-29), it no longer has its own separate override.
func (t *TXSender) SetAttenuation(factor float64) {
	t.mu.Lock()
	t.atten = factor
	t.mu.Unlock()
}

// NewTXSender opens the local UDP socket and targets it at the radio's
// address (dstPort: the KNS VoIP port, default 60001, same one used
// bidirectionally for RX audio) for sending TX audio.
func NewTXSender(radioIP string, dstPort int) (*TXSender, error) {
	raddr, err := net.ResolveUDPAddr("udp", fmt.Sprintf("%s:%d", radioIP, dstPort))
	if err != nil {
		return nil, fmt.Errorf("resolving radio TX audio address: %w", err)
	}
	conn, err := net.DialUDP("udp", &net.UDPAddr{Port: txSrcPort}, raddr)
	if err != nil {
		return nil, fmt.Errorf("opening TX audio socket: %w", err)
	}
	return &TXSender{conn: conn}, nil
}

// Send takes exactly TXFrameSamples of signed 16-bit PCM and sends one RTP
// packet to the radio.
func (t *TXSender) Send(samples []int16) error {
	if len(samples) != TXFrameSamples {
		return fmt.Errorf("TX audio frame must be %d samples, got %d", TXFrameSamples, len(samples))
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	atten := TXAttenuation
	if t.atten > 0 {
		atten = t.atten
	}
	packet := make([]byte, rtpHeaderSize+len(samples)*2)
	packet[0] = 0x80 // V=2, P=0, X=0, CC=0
	packet[1] = 96   // M=0, PT=96
	binary.BigEndian.PutUint16(packet[2:4], t.seq)
	// packet[4:8] (timestamp) stays zero, matching open890 exactly.
	binary.BigEndian.PutUint32(packet[8:12], txSSRC)
	t.seq++

	for i, s := range samples {
		// Rounded, not truncated: attenuating by ~0.01-0.1 already leaves
		// only a fraction of the original 16-bit resolution, so truncating
		// toward zero on top of that (open890's own approach, via Elixir's
		// `trunc`) adds avoidable quantization distortion in an already
		// narrow range — round-to-nearest at least uses that narrow range
		// as accurately as possible.
		//
		// Little-endian, plain signed 16-bit PCM (NOT the +32768 unsigned
		// offset-binary big-endian encoding open890/this file used before,
		// 2026-11-29) -- a packet capture of the official Kenwood ARCP-890
		// app's own TX audio showed this is what the radio actually expects
		// on the wire: only this byte order + sign convention decoded into
		// a smooth, continuous waveform; big-endian and/or the +32768
		// offset both produced wild sample-to-sample swings between
		// near-opposite extremes on the same real capture, consistent with
		// this having been the real cause of "quiet-to-scratchy" TX audio,
		// not (only) a quantization/headroom problem. The RTP header
		// fields (seq, timestamp, SSRC) stay big-endian, matching the
		// capture exactly; only the sample payload changes here.
		scaled := int32(math.Round(float64(s) * atten))
		binary.LittleEndian.PutUint16(packet[rtpHeaderSize+i*2:], uint16(int16(scaled)))
	}

	_, err := t.conn.Write(packet)
	return err
}

// Close stops the sender.
func (t *TXSender) Close() error { return t.conn.Close() }

// TXFramer regroups arbitrarily-sized sample chunks (a browser audio block,
// or a decoded Opus packet — neither necessarily lines up with the radio's
// required 320-sample framing) into exact TXFrameSamples-sized groups,
// buffering any remainder for the next call. Not safe for concurrent use.
type TXFramer struct {
	buf []int16
}

// NewTXFramer creates an empty framer.
func NewTXFramer() *TXFramer {
	return &TXFramer{}
}

// Push appends samples and calls emit once for every complete
// TXFrameSamples-sized group now available. emit's slice is only valid for
// the duration of the call.
func (f *TXFramer) Push(samples []int16, emit func([]int16)) {
	f.buf = append(f.buf, samples...)
	for len(f.buf) >= TXFrameSamples {
		emit(f.buf[:TXFrameSamples])
		f.buf = f.buf[TXFrameSamples:]
	}
}
