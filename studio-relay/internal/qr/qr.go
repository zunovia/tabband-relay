// Package qr draws a QR code as terminal text (half blocks) and as a PNG.
package qr

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"strings"

	"github.com/boombuler/barcode/qr"
)

// Quiet is the empty border around the code, in modules (the QR standard asks for 4).
const Quiet = 4

// Matrix encodes text and returns the modules (true = dark), without the border.
func Matrix(text string) ([][]bool, error) {
	if text == "" {
		return nil, errors.New("qr: empty text")
	}
	bc, err := qr.Encode(text, qr.M, qr.Unicode)
	if err != nil {
		return nil, err
	}
	b := bc.Bounds()
	w, h := b.Dx(), b.Dy()
	m := make([][]bool, h)
	for y := 0; y < h; y++ {
		m[y] = make([]bool, w)
		for x := 0; x < w; x++ {
			r, g, bl, _ := bc.At(b.Min.X+x, b.Min.Y+y).RGBA()
			m[y][x] = r == 0 && g == 0 && bl == 0
		}
	}
	return m, nil
}

// padded adds the quiet zone.
func padded(m [][]bool) [][]bool {
	n := len(m)
	if n == 0 {
		return nil
	}
	size := n + 2*Quiet
	out := make([][]bool, size)
	for y := range out {
		out[y] = make([]bool, size)
	}
	for y := 0; y < n; y++ {
		copy(out[y+Quiet][Quiet:], m[y])
	}
	return out
}

// Text renders the matrix for a terminal: two module rows per text row, using
// the half blocks ▀ ▄ █ and a space. Light modules are drawn as filled blocks and
// dark modules as the terminal background, so the code (and its quiet zone)
// reads correctly on a dark terminal. Every line ends with "\n".
func Text(m [][]bool) string {
	p := padded(m)
	var sb strings.Builder
	for y := 0; y < len(p); y += 2 {
		for x := 0; x < len(p[y]); x++ {
			top := !p[y][x] // light module = filled
			bottom := true  // beyond the last row is light
			if y+1 < len(p) {
				bottom = !p[y+1][x]
			}
			switch {
			case top && bottom:
				sb.WriteRune('█')
			case top:
				sb.WriteRune('▀')
			case bottom:
				sb.WriteRune('▄')
			default:
				sb.WriteRune(' ')
			}
		}
		sb.WriteByte('\n')
	}
	return sb.String()
}

// ParseText reads the output of Text back into a matrix without the quiet zone
// (used by tests to compare drawing and matrix).
func ParseText(s string) [][]bool {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	var p [][]bool
	for _, line := range lines {
		runes := []rune(line)
		top := make([]bool, len(runes))
		bottom := make([]bool, len(runes))
		for x, r := range runes {
			switch r {
			case '█':
				top[x], bottom[x] = false, false
			case '▀':
				top[x], bottom[x] = false, true
			case '▄':
				top[x], bottom[x] = true, false
			default:
				top[x], bottom[x] = true, true
			}
		}
		p = append(p, top, bottom)
	}
	// Drop the quiet zone (and the padding row the last half-line may add).
	if len(p) < 2*Quiet+1 {
		return nil
	}
	size := len(p[0]) - 2*Quiet
	out := make([][]bool, size)
	for y := 0; y < size; y++ {
		out[y] = append([]bool(nil), p[y+Quiet][Quiet:Quiet+size]...)
	}
	return out
}

// PNG draws the code with the quiet zone, each module scale x scale pixels.
func PNG(m [][]bool, scale int) ([]byte, error) {
	if scale < 1 {
		scale = 1
	}
	p := padded(m)
	if p == nil {
		return nil, errors.New("qr: empty matrix")
	}
	size := len(p) * scale
	img := image.NewGray(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			if p[y/scale][x/scale] {
				img.SetGray(x, y, color.Gray{Y: 0})
			} else {
				img.SetGray(x, y, color.Gray{Y: 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
