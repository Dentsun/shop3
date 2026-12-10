package main

import (
	"image"
	"image/color"
	"testing"
)

var (
	testGround = color.NRGBA{243, 242, 237, 255}
	testFrame  = color.NRGBA{225, 225, 219, 255}
	testLabel  = color.NRGBA{40, 40, 40, 255}
)

// syntheticSheet draws 2 x 2 framed tiles on a light ground, a full-height grid line between the columns, an art
// block in each tile and a small label in each tile's bottom-left corner, like the real sheet.
func syntheticSheet() (*image.NRGBA, []image.Rectangle, []color.NRGBA) {
	sheet := image.NewNRGBA(image.Rect(0, 0, 120, 120))
	fill := func(r image.Rectangle, c color.NRGBA) {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				sheet.SetNRGBA(x, y, c)
			}
		}
	}
	fill(sheet.Bounds(), testGround)
	fill(image.Rect(59, 0, 61, 120), testFrame) // the grid line in the gutter
	var interiors []image.Rectangle
	var arts []color.NRGBA
	for row := range 2 {
		for col := range 2 {
			x0, y0 := 8+col*60, 8+row*60
			fill(image.Rect(x0, y0, x0+44, y0+44), testFrame)
			inner := image.Rect(x0+2, y0+2, x0+42, y0+42)
			fill(inner, testGround)
			art := color.NRGBA{[]uint8{60, 120, 180, 240}[row*2+col], 90, 160, 255}
			fill(image.Rect(x0+10, y0+6, x0+30, y0+30), art)
			fill(image.Rect(x0+4, y0+37, x0+7, y0+40), testLabel) // 9 pixels, under a twentieth of the art
			interiors, arts = append(interiors, inner), append(arts, art)
		}
	}
	return sheet, interiors, arts
}

func TestFindTiles_FindsTheFramesOfASyntheticSheet(t *testing.T) {
	sheet, want, _ := syntheticSheet()
	got := findTiles(sheet)
	if len(got) != len(want) {
		t.Fatalf("found %d tiles %v, want %d %v", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("tile %d is %v, want %v", i, got[i], want[i])
		}
	}
}

func TestCropArt_KeepsTheArtAndDropsFrameAndLabel(t *testing.T) {
	sheet, tiles, arts := syntheticSheet()
	for i, tile := range findTiles(sheet) {
		got := cropArt(sheet, tile)
		if b := got.Bounds(); b.Dx() != 24 || b.Dy() != 24 {
			t.Fatalf("tile %d: crop is %v, want a 24 x 24 square", i, b)
		}
		for y := 0; y < 24; y++ {
			for x := 0; x < 24; x++ {
				c := got.NRGBAAt(x, y)
				if c == testLabel || c == testFrame {
					t.Fatalf("tile %d (%v): pixel %d,%d is frame or label", i, tiles[i], x, y)
				}
				if inArt := x >= 2 && x < 22; inArt && c != arts[i] {
					t.Fatalf("tile %d: pixel %d,%d is %v, want the art %v", i, x, y, c, arts[i])
				}
			}
		}
	}
}
