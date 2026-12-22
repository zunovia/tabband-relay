package qr

import (
	"errors"
	"fmt"
	"strings"
)

// SVG draws the code (with the quiet zone) as a standalone SVG: a white square and
// one black path. It has no script, no style attribute and no link, so it can be
// served as an image under a strict Content-Security-Policy.
func SVG(m [][]bool) ([]byte, error) {
	p := padded(m)
	if p == nil {
		return nil, errors.New("qr: empty matrix")
	}
	n := len(p)
	var d strings.Builder
	for y := 0; y < n; y++ {
		for x := 0; x < n; {
			if !p[y][x] {
				x++
				continue
			}
			start := x
			for x < n && p[y][x] {
				x++
			}
			fmt.Fprintf(&d, "M%d %dh%dv1h-%dz", start, y, x-start, x-start)
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="%d" height="%d" shape-rendering="crispEdges">`, n, n, n, n)
	fmt.Fprintf(&b, `<rect width="%d" height="%d" fill="#fff"/><path d="%s" fill="#000"/></svg>`, n, n, d.String())
	return []byte(b.String()), nil
}
