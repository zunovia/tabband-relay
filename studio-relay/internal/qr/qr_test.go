package qr

import (
	"bytes"
	"fmt"
	"image/png"
	"strings"
	"testing"
)

const sample = "studiorelay://pair?v=1&h=192.168.1.20&p=23800&c=0123456789abcdefghijkl&f=0123456789abcdefghijklmnopqrstuvwxyzABCDEFG&n=PC"

func finder(m [][]bool, x0, y0 int) bool {
	// a finder pattern: 7x7 dark ring, 5x5 light ring, 3x3 dark core
	for y := 0; y < 7; y++ {
		for x := 0; x < 7; x++ {
			ring := x == 0 || x == 6 || y == 0 || y == 6
			core := x >= 2 && x <= 4 && y >= 2 && y <= 4
			if m[y0+y][x0+x] != (ring || core) {
				return false
			}
		}
	}
	return true
}

func TestMatrixHasFinders(t *testing.T) {
	m, err := Matrix(sample)
	if err != nil {
		t.Fatal(err)
	}
	n := len(m)
	if n < 21 || (n-17)%4 != 0 {
		t.Fatalf("size %d is not a QR size", n)
	}
	for y := range m {
		if len(m[y]) != n {
			t.Fatal("not square")
		}
	}
	if !finder(m, 0, 0) || !finder(m, n-7, 0) || !finder(m, 0, n-7) {
		t.Error("finder patterns missing")
	}
}

func TestTextMatchesMatrix(t *testing.T) {
	m, _ := Matrix(sample)
	txt := Text(m)
	back := ParseText(txt)
	if len(back) != len(m) {
		t.Fatalf("size %d vs %d", len(back), len(m))
	}
	for y := range m {
		for x := range m[y] {
			if back[y][x] != m[y][x] {
				t.Fatalf("module (%d,%d) differs", x, y)
			}
		}
	}
	lines := strings.Split(strings.TrimRight(txt, "\n"), "\n")
	wantLines := (len(m) + 2*Quiet + 1) / 2
	if len(lines) != wantLines {
		t.Errorf("lines %d want %d", len(lines), wantLines)
	}
	for _, l := range lines {
		if len([]rune(l)) != len(m)+2*Quiet {
			t.Fatal("line width")
		}
	}
	// the quiet zone is light, which is drawn as filled blocks
	if !strings.HasPrefix(lines[0], strings.Repeat("█", len(m)+2*Quiet)) {
		t.Error("top border should be a solid row")
	}
	for _, r := range txt {
		if !strings.ContainsRune("█▀▄ \n", r) {
			t.Fatalf("unexpected rune %q", r)
		}
	}
}

func TestPNGMatchesMatrix(t *testing.T) {
	m, _ := Matrix(sample)
	const scale = 3
	data, err := PNG(m, scale)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	want := (len(m) + 2*Quiet) * scale
	if b := img.Bounds(); b.Dx() != want || b.Dy() != want {
		t.Fatalf("size %v want %d", b, want)
	}
	for y := range m {
		for x := range m[y] {
			px, py := (x+Quiet)*scale+1, (y+Quiet)*scale+1
			r, _, _, _ := img.At(px, py).RGBA()
			if dark := r == 0; dark != m[y][x] {
				t.Fatalf("pixel for module (%d,%d)", x, y)
			}
		}
	}
	if r, _, _, _ := img.At(1, 1).RGBA(); r == 0 {
		t.Error("quiet zone must be light")
	}
}

func TestEmpty(t *testing.T) {
	if _, err := Matrix(""); err == nil {
		t.Error("empty text must fail")
	}
}

func TestSVG(t *testing.T) {
	m, err := Matrix("studiorelay://pair?v=1")
	if err != nil {
		t.Fatal(err)
	}
	b, err := SVG(m)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.HasPrefix(s, "<svg ") || !strings.HasSuffix(s, "</svg>") {
		t.Fatalf("not an svg: %.60s", s)
	}
	for _, bad := range []string{"<script", "style=", "href"} {
		if strings.Contains(s, bad) {
			t.Errorf("svg contains %q", bad)
		}
	}
	size := len(m) + 2*Quiet
	if !strings.Contains(s, fmt.Sprintf(`viewBox="0 0 %d %d"`, size, size)) {
		t.Errorf("viewBox does not match size %d", size)
	}
	if _, err := SVG(nil); err == nil {
		t.Error("empty matrix must fail")
	}
}
