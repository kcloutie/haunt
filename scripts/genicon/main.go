// Command genicon renders The Haunt's app icon: a flat cream tile with a
// forest-green cabin mark and one lit window. The palette reuses the site's
// --bg and --accent tokens so the mark matches the UI. Drawing at 4x and
// box-averaging down yields smooth edges with no external dependencies, so
// the icon can be regenerated or resized from source.
//
// Usage (from the repo root): go run ./scripts/genicon
package main

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
)

const (
	master   = 1024 // master icon edge in pixels (Meta app icon upload)
	favicon  = 64   // favicon edge served from /static
	supersam = 4    // linear supersampling factor for anti-aliased edges
)

var (
	bg    = color.RGBA{0xf6, 0xf5, 0xf1, 0xff} // cream tile, matches --bg
	green = color.RGBA{0x2f, 0x6f, 0x4f, 0xff} // cabin mark, matches --accent
	lit   = color.RGBA{0xf2, 0xc1, 0x4e, 0xff} // warm window glow
)

type rect struct{ x0, y0, x1, y1 float64 }

func inRect(r rect, x, y float64) bool {
	return x >= r.x0 && x <= r.x1 && y >= r.y0 && y <= r.y1
}

// inTri reports whether (x, y) is inside the triangle abc using cross-product
// signs; degenerate edges count as inside.
func inTri(ax, ay, bx, by, cx, cy, x, y float64) bool {
	d1 := (bx-ax)*(y-ay) - (by-ay)*(x-ax)
	d2 := (cx-bx)*(y-by) - (cy-by)*(x-bx)
	d3 := (ax-cx)*(y-cy) - (ay-cy)*(x-cx)
	hasNeg := d1 < 0 || d2 < 0 || d3 < 0
	hasPos := d1 > 0 || d2 > 0 || d3 > 0
	return !(hasNeg && hasPos)
}

// Geometry in the 1024 grid. The chimney base sits below the roof slope so
// only its top pokes out; both are the same green, so overlap is invisible.
var (
	chimney = rect{636, 340, 688, 470}
	body    = rect{312, 470, 712, 728}
	window  = rect{468, 540, 556, 628}
)

func colorAt(x, y float64) color.RGBA {
	switch {
	case inRect(window, x, y):
		return lit
	case inTri(512, 296, 272, 480, 752, 480, x, y): // gabled roof
		return green
	case inRect(body, x, y):
		return green
	case inRect(chimney, x, y):
		return green
	}
	return bg
}

func main() {
	big := master * supersam
	src := image.NewRGBA(image.Rect(0, 0, big, big))
	for py := 0; py < big; py++ {
		for px := 0; px < big; px++ {
			src.SetRGBA(px, py, colorAt(float64(px)/supersam, float64(py)/supersam))
		}
	}
	for _, out := range []struct {
		edge int
		path string
	}{{master, "assets/app-icon.png"}, {favicon, "internal/web/static/favicon.png"}} {
		if err := os.MkdirAll(filepath.Dir(out.path), 0o755); err != nil {
			fmt.Fprintln(os.Stderr, "genicon:", err)
			os.Exit(1)
		}
		if err := downscale(src, out.edge, out.path); err != nil {
			fmt.Fprintln(os.Stderr, "genicon:", err)
			os.Exit(1)
		}
		fmt.Println("wrote", out.path)
	}
}

// downscale box-averages step x step source blocks (the master is rendered at
// supersam times the target edge) into an edge x edge image and writes it as PNG.
func downscale(src *image.RGBA, edge int, path string) error {
	step := src.Bounds().Dx() / edge
	img := image.NewRGBA(image.Rect(0, 0, edge, edge))
	for py := 0; py < edge; py++ {
		for px := 0; px < edge; px++ {
			var r, g, b, a uint64
			for dy := 0; dy < step; dy++ {
				for dx := 0; dx < step; dx++ {
					c := src.RGBAAt(px*step+dx, py*step+dy)
					r += uint64(c.R)
					g += uint64(c.G)
					b += uint64(c.B)
					a += uint64(c.A)
				}
			}
			n := uint64(step * step)
			img.SetRGBA(px, py, color.RGBA{uint8(r / n), uint8(g / n), uint8(b / n), uint8(a / n)})
		}
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := png.Encode(f, img); err != nil {
		f.Close()
		return err
	}
	// A failed close can lose buffered bytes; surface it so the tool never
	// exits 0 on a truncated icon.
	return f.Close()
}
