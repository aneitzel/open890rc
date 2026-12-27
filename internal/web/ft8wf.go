package web

import (
	"encoding/binary"
	"encoding/json"
	"math"
	"math/cmplx"
	"slices"
	"sync"

	"gonum.org/v1/gonum/dsp/fourier"
)

// The little waterfall in the FT8 window (desktop): the received audio from 200 to 2900 Hz, one
// row every half second, for choosing the own transmit frequency. Ported from open705 (Nutzer-
// Wunsch 2026-12-27, "TX Frequenz button / Funktion auch in open890rc übernehmen").
//
// open705 tracks a per-client "wants the waterfall" lease and only sends rows to those browsers
// (it keeps a long-lived per-client send channel outside the shared hub). open890rc's hub only
// broadcasts to everyone, so live rows go out to every connected browser once the FT8 decoder is
// on, same low-frequency-broadcast convention this project already uses for chat/DX spots --
// cheap, a few hundred bytes every 0.5 s, and the client itself ignores them while its own
// little waterfall is hidden (see ft8wf.js's own draw()). Only the 30 s of HISTORY sent when a
// browser first opens it is still a single-client reply (handleClientMessage's "ft8Wf" case,
// answered over errCh the same way ft8Cq's error replies are), so a browser that joins later
// doesn't get everyone else's history too.
const (
	ft8WfChunk = 8000 // 0.5 s at 16 kHz
	ft8WfFFT   = 2048
	ft8WfLo    = 200 // Hz of the first column
	ft8WfStep  = 10  // Hz per column
	ft8WfCols  = 270
	ft8WfKeep  = 60 // rows kept (30 s, two FT8 slots -- the height of the client's canvas)
)

type ft8WfState struct {
	mu   sync.Mutex
	buf  []int16
	fft  *fourier.CmplxFFT
	hist [][]byte // the last rows, oldest first
}

// ft8WfRow turns half a second of audio into one row: 0 = at the noise floor or below, 255 = 36 dB and more above it.
func ft8WfRow(plan *fourier.CmplxFFT, pcm []int16) []byte {
	in := make([]complex128, ft8WfFFT)
	pow := make([]float64, ft8WfFFT/2)
	for at := 0; at+ft8WfFFT <= len(pcm); at += ft8WfFFT / 2 {
		for i := range in {
			w := 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/(ft8WfFFT-1))
			in[i] = complex(float64(pcm[at+i])*w, 0)
		}
		out := plan.Coefficients(nil, in)
		for i := range pow {
			a := cmplx.Abs(out[i])
			pow[i] += a * a
		}
	}
	cols := make([]float64, ft8WfCols)
	for c := range cols {
		lo := (ft8WfLo + c*ft8WfStep) * ft8WfFFT / 16000
		hi := max(lo+1, (ft8WfLo+(c+1)*ft8WfStep)*ft8WfFFT/16000)
		for i := lo; i < hi && i < len(pow); i++ {
			cols[c] = max(cols[c], pow[i])
		}
	}
	sorted := slices.Clone(cols)
	slices.Sort(sorted)
	floor := max(sorted[ft8WfCols*4/10], 1)
	row := make([]byte, ft8WfCols)
	for c, p := range cols {
		db := 10 * math.Log10(max(p, 1)/floor)
		row[c] = byte(max(0, min(255, db*255/36)))
	}
	return row
}

// ft8WfFeed gets every packet of received audio (FT8Feed, ft8.go).
func (s *Server) ft8WfFeed(pcm []byte) {
	w := &s.ft8wf
	w.mu.Lock()
	for i := 0; i+1 < len(pcm); i += 2 {
		w.buf = append(w.buf, int16(binary.LittleEndian.Uint16(pcm[i:])))
	}
	if len(w.buf) < ft8WfChunk {
		w.mu.Unlock()
		return
	}
	chunk := w.buf
	w.buf = nil
	if !s.ft8Enabled() {
		w.hist = nil
		w.mu.Unlock()
		return
	}
	t := &s.ft8tx
	t.mu.Lock()
	txing, free := t.txing, freePick(t.recent)
	t.mu.Unlock()
	if txing { // a transmission of our own would otherwise show up as a (very loud) signal
		w.mu.Unlock()
		return
	}
	if w.fft == nil {
		w.fft = fourier.NewCmplxFFT(ft8WfFFT)
	}
	row := ft8WfRow(w.fft, chunk)
	w.hist = append(w.hist, row)
	if len(w.hist) > ft8WfKeep {
		w.hist = w.hist[len(w.hist)-ft8WfKeep:]
	}
	w.mu.Unlock()
	b, _ := json.Marshal(map[string]any{"type": "ft8wf", "row": row, "free": free})
	s.hub.Broadcast(b)
}

// ft8WfHistoryPayload: the last rows kept plus the server's current free-frequency pick, sent to
// a single client on request (the "ft8Wf" WS message) so opening the little waterfall isn't
// empty for the first 30 s.
func (s *Server) ft8WfHistoryPayload() []byte {
	w := &s.ft8wf
	w.mu.Lock()
	rows := slices.Clone(w.hist)
	w.mu.Unlock()
	t := &s.ft8tx
	t.mu.Lock()
	free := freePick(t.recent)
	t.mu.Unlock()
	b, _ := json.Marshal(map[string]any{"type": "ft8wf", "rows": rows, "free": free})
	return b
}
