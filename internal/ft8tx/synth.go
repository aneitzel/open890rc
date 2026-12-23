// Package ft8tx makes FT8 transmissions: the audio of a message (Synthesize) and the QSO sequence (QSO). It uses the encoder of
// github.com/ColonelBlimp/go-ft8 (GPL-3.0-only) for the symbols; the audio synthesis follows the GFSK scheme of FT8 (8 tones, 6.25 baud,
// Gaussian pulse with BT 2.0, as in ft8_lib).
package ft8tx

import (
	"fmt"
	"math"

	"github.com/ColonelBlimp/go-ft8/ft8"
)

const (
	symbols     = 79
	symbolSecs  = 0.16
	gfskBT      = 2.0
	gfskK       = 5.336446 // pi * sqrt(2 / ln 2)
	toneSpacing = 6.25
	// Seconds is the length of one transmission (79 symbols).
	Seconds = symbols * symbolSecs
)

// Tones encodes a standard message ("CQ HB9XYZ JN47", "DL1ABC HB9XYZ -07") into its 79 tones.
func Tones(text string) ([79]uint8, string, error) {
	m, err := ft8.EncodeStandardMessage(text)
	if err != nil {
		return [79]uint8{}, "", fmt.Errorf("FT8-Nachricht %q lässt sich nicht kodieren: %w", text, err)
	}
	return m.Tones, m.Text, nil
}

func pulse(n int) []float64 {
	p := make([]float64, 3*n)
	for i := range p {
		t := float64(i)/float64(n) - 1.5
		p[i] = (math.Erf(gfskK*gfskBT*(t+0.5)) - math.Erf(gfskK*gfskBT*(t-0.5))) / 2
	}
	return p
}

// Synthesize returns the audio of the 79 tones as 16 bit samples at the given rate; baseHz is the frequency of tone 0, amp the peak
// level (0..1 of full scale). The result is 12.64 s long (Seconds).
func Synthesize(tones [79]uint8, baseHz float64, rate int, amp float64) []int16 {
	n := int(0.5 + float64(rate)*symbolSecs) // samples per symbol
	nWave := symbols * n
	dphi := make([]float64, nWave+2*n)
	base := 2 * math.Pi * baseHz / float64(rate)
	for i := range dphi {
		dphi[i] = base
	}
	peak := 2 * math.Pi / float64(n) * (toneSpacing * symbolSecs) // hmod = 1
	p := pulse(n)
	for i, t := range tones {
		ib := i * n
		for j := 0; j < 3*n; j++ {
			dphi[j+ib] += peak * float64(t) * p[j]
		}
	}
	for j := 0; j < 2*n; j++ { // the first and the last symbol have no neighbour: extend their pulse
		dphi[j] += peak * p[j+n] * float64(tones[0])
		dphi[j+symbols*n] += peak * p[j] * float64(tones[symbols-1])
	}
	sig := make([]float64, nWave)
	phi := 0.0
	for k := 0; k < nWave; k++ {
		sig[k] = math.Sin(phi)
		phi = math.Mod(phi+dphi[k+n], 2*math.Pi)
	}
	ramp := n / 8
	for i := 0; i < ramp; i++ {
		env := (1 - math.Cos(2*math.Pi*float64(i)/float64(2*ramp))) / 2
		sig[i] *= env
		sig[nWave-1-i] *= env
	}
	out := make([]int16, nWave)
	for i, v := range sig {
		out[i] = int16(math.Round(v * amp * 32767))
	}
	return out
}
