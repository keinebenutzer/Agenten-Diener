package gui

import (
	"image"
	"image/color"
	"testing"
)

func solid(w, h int, r, g, b uint8) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	return img
}

func rgba(r, g, b, a uint8) color.RGBA {
	return color.RGBA{R: r, G: g, B: b, A: a}
}

func TestIsUniformFrameSolid(t *testing.T) {
	if !isUniformFrame(solid(64, 64, 10, 20, 30), 64) {
		t.Fatal("einfarbiges Bild muss uniform sein")
	}
}

func TestIsUniformFrameEmpty(t *testing.T) {
	if !isUniformFrame(image.NewRGBA(image.Rect(0, 0, 0, 0)), 64) {
		t.Fatal("Bild ohne Flaeche muss uniform sein (nichts zu sehen)")
	}
}

func TestIsUniformFrameTwoColors(t *testing.T) {
	img := solid(64, 64, 0, 0, 0)
	img.Set(63, 63, rgba(255, 255, 255, 255))
	if isUniformFrame(img, 64) {
		t.Fatal("Zweifarben-Bild ( Eckpixel anders) muss NICHT uniform sein")
	}
}

func TestIsUniformFrameNoise(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 100, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 100; x++ {
			img.Set(x, y, rgba(uint8(x), uint8(y), 7, 255))
		}
	}
	if isUniformFrame(img, 64) {
		t.Fatal("Verlaufs-Bild muss NICHT uniform sein")
	}
}

func TestIsUniformFrameSampleClamp(t *testing.T) {
	// samples=0 wird auf 2 gehoben, samples>64 auf 64 geklemmt —
	// beides darf nicht paniken und muss dasselbe Ergebnis liefern.
	img := solid(8, 8, 5, 5, 5)
	if !isUniformFrame(img, 0) || !isUniformFrame(img, 1000) {
		t.Fatal("Sample-Klemmung defekt")
	}
}
