// Command cropsheet cuts the product sheet into one PNG per picture (ADR 0049).
//
//	go run ./scripts/cropsheet <product-sheet.png> [out dir]
//
// The sheet is an 8 x 8 grid of light frames on a light ground: odd columns are goods, even columns are cats. Each
// tile's art, without its frame or printed label, goes to <out dir>/<name>.png (default
// internal/web/static/products), named from the table below in sheet order. A sharper sheet with the same layout is
// re-cut with the same command.
package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
)

// names is the file each tile becomes, row by row. Both Black Tee products (one per size) share tee-black.
var names = []string{
	"hoodie-black", "cat-01", "tee-grey", "cat-02", "tee-cream", "cat-03", "tee-black", "cat-04",
	"cap-black", "cat-05", "beanie-forest-green", "cat-06", "hoodie-forest-green", "cat-07", "beanie-mustard", "cat-08",
	"tee-black-emblem", "cat-09", "tee-olive", "cat-10", "tee-cream-paw", "cat-11", "tee-navy-patch", "cat-12",
	"bucket-hat-black", "cat-13", "long-sleeve-black", "cat-14", "bucket-hat-navy", "cat-15", "long-sleeve-black-flame", "cat-16",
	"zip-hoodie-black", "cat-17", "tee-mustard", "cat-18", "tee-navy-framed", "cat-19", "tee-grey-paw", "cat-20",
	"cap-cream", "cat-21", "hoodie-navy", "cat-22", "work-jacket-tan", "cat-23", "crewneck-black", "cat-24",
	"crewneck-black-pocket", "cat-25", "tee-orange", "cat-26", "tee-black-graphic", "cat-27", "tee-lavender", "cat-28",
	"bucket-hat-black-logo", "cat-29", "coach-jacket-black", "cat-30", "crewneck-grey", "cat-31", "cap-lavender", "cat-32",
}

const (
	// groundTolerance is how far a channel may stray from the ground colour and still count as ground.
	groundTolerance = 8
	// inkThreshold is how far a channel must stray from the ground to count as art: frames, shadows and the faint
	// halo around the cat squares stay below it.
	inkThreshold = 32
	// lineReach is how far either side of a frame line the ground must be: frames are thin, art is not.
	lineReach = 3
)

func main() {
	if len(os.Args) < 2 || len(os.Args) > 3 {
		fmt.Fprintln(os.Stderr, "usage: cropsheet <product-sheet.png> [out dir]")
		os.Exit(2)
	}
	out := filepath.Join("internal", "web", "static", "products")
	if len(os.Args) == 3 {
		out = os.Args[2]
	}
	if err := run(os.Args[1], out); err != nil {
		fmt.Fprintln(os.Stderr, "cropsheet:", err)
		os.Exit(1)
	}
}

func run(sheetPath, out string) error {
	raw, err := os.ReadFile(sheetPath) //nolint:gosec // the operator names the sheet
	if err != nil {
		return err
	}
	sheet, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("decode %s: %w", sheetPath, err)
	}
	tiles := findTiles(sheet)
	if len(tiles) != len(names) {
		return fmt.Errorf("found %d tiles, want %d", len(tiles), len(names))
	}
	if err := os.MkdirAll(out, 0o750); err != nil { //nolint:gosec // the operator names the out dir
		return err
	}
	for i, tile := range tiles {
		if err := writePNG(filepath.Join(out, names[i]+".png"), cropArt(sheet, tile)); err != nil {
			return err
		}
	}
	return nil
}

func writePNG(path string, img image.Image) error {
	f, err := os.Create(path) //nolint:gosec // the path is the out dir plus a name from the table
	if err != nil {
		return err
	}
	if err := png.Encode(f, img); err != nil {
		_ = f.Close()
		return fmt.Errorf("encode %s: %w", path, err)
	}
	return f.Close()
}

// findTiles returns each tile's inside (within its frame), row by row. The ground colour is the sheet's top-left
// pixel.
func findTiles(sheet image.Image) []image.Rectangle {
	b := sheet.Bounds()
	ground := toNRGBA(sheet.At(b.Min.X, b.Min.Y))
	isGround := func(x, y int) bool { return distance(toNRGBA(sheet.At(x, y)), ground) <= groundTolerance }
	cols := spans(b.Min.X, b.Max.X, b.Min.Y, b.Max.Y, func(a, o int) bool { return isGround(a, o) })
	rows := spans(b.Min.Y, b.Max.Y, b.Min.X, b.Max.X, func(a, o int) bool { return isGround(o, a) })
	var tiles []image.Rectangle
	for _, r := range rows {
		for _, c := range cols {
			tiles = append(tiles, image.Rect(c[0], r[0], c[1], r[1]))
		}
	}
	return tiles
}

// spans finds the tiles along one axis. A frame line is a thin run that is not ground but has ground lineReach
// either side, along at least a quarter of the other axis; the grid lines between tiles look the same. Tiles are
// the wide gaps between consecutive lines, the narrow ones being gutters.
func spans(from, to, oFrom, oTo int, isGround func(along, other int) bool) [][2]int {
	var lines [][2]int // first and last position of each line
	for a := from + lineReach; a < to-lineReach; a++ {
		hits := 0
		for o := oFrom; o < oTo; o++ {
			if !isGround(a, o) && isGround(a-lineReach, o) && isGround(a+lineReach, o) {
				hits++
			}
		}
		if hits < (oTo-oFrom)/4 {
			continue
		}
		if n := len(lines); n > 0 && lines[n-1][1] == a-1 {
			lines[n-1][1] = a
		} else {
			lines = append(lines, [2]int{a, a})
		}
	}
	widest := 0
	for i := 1; i < len(lines); i++ {
		widest = max(widest, lines[i][0]-lines[i-1][1])
	}
	var out [][2]int
	for i := 1; i < len(lines); i++ {
		if lines[i][0]-lines[i-1][1] > widest/2 {
			out = append(out, [2]int{lines[i-1][1] + 1, lines[i][0]})
		}
	}
	return out
}

// cropArt cuts the art out of a tile's inside as a square. The art is every 8-connected patch of ink at least a
// twentieth the size of the largest, so the printed tile number, which sits apart in a corner, is left out.
func cropArt(sheet image.Image, tile image.Rectangle) *image.NRGBA {
	b := sheet.Bounds()
	ground := toNRGBA(sheet.At(b.Min.X, b.Min.Y))
	w, h := tile.Dx(), tile.Dy()
	patch := make([]int, w*h) // 0 is not ink, otherwise the patch number
	var sizes []int
	for i := range patch {
		if patch[i] != 0 || distance(toNRGBA(sheet.At(tile.Min.X+i%w, tile.Min.Y+i/w)), ground) <= inkThreshold {
			continue
		}
		sizes = append(sizes, 0)
		id := len(sizes)
		patch[i] = id
		for stack := []int{i}; len(stack) > 0; {
			p := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			sizes[id-1]++
			for dy := -1; dy <= 1; dy++ {
				for dx := -1; dx <= 1; dx++ {
					x, y := p%w+dx, p/w+dy
					if x < 0 || y < 0 || x >= w || y >= h || patch[y*w+x] != 0 {
						continue
					}
					if distance(toNRGBA(sheet.At(tile.Min.X+x, tile.Min.Y+y)), ground) > inkThreshold {
						patch[y*w+x] = id
						stack = append(stack, y*w+x)
					}
				}
			}
		}
	}
	largest := 0
	for _, s := range sizes {
		largest = max(largest, s)
	}
	keep := func(id int) bool { return id != 0 && sizes[id-1]*20 >= largest }
	art := image.Rectangle{}
	for i, id := range patch {
		if keep(id) {
			art = art.Union(image.Rect(i%w, i/w, i%w+1, i/w+1))
		}
	}
	side := max(art.Dx(), art.Dy())
	out := image.NewNRGBA(image.Rect(0, 0, side, side))
	offX, offY := (side-art.Dx())/2, (side-art.Dy())/2
	for y := range side {
		for x := range side {
			out.SetNRGBA(x, y, ground)
		}
	}
	for y := art.Min.Y; y < art.Max.Y; y++ {
		for x := art.Min.X; x < art.Max.X; x++ {
			out.SetNRGBA(offX+x-art.Min.X, offY+y-art.Min.Y, toNRGBA(sheet.At(tile.Min.X+x, tile.Min.Y+y)))
		}
	}
	return out
}

func toNRGBA(c color.Color) color.NRGBA { return color.NRGBAModel.Convert(c).(color.NRGBA) }

// distance is the largest channel difference between two colours.
func distance(a, b color.NRGBA) int {
	d := 0
	for _, v := range [][2]uint8{{a.R, b.R}, {a.G, b.G}, {a.B, b.B}} {
		d = max(d, abs(int(v[0])-int(v[1])))
	}
	return d
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
