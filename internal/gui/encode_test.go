package gui

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func testImg() *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, 320, 240))
	for y := 0; y < 240; y++ {
		for x := 0; x < 320; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 42, A: 255})
		}
	}
	return img
}

func TestEncodePNGRoundtrip(t *testing.T) {
	data, mime, err := Encode(testImg(), "png")
	if err != nil {
		t.Fatalf("Encode png: %v", err)
	}
	if mime != "image/png" {
		t.Fatalf("mime = %q, erwartet image/png", mime)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("png.Decode: %v", err)
	}
	b := img.Bounds()
	if b.Dx() != 320 || b.Dy() != 240 {
		t.Fatalf("Groesse = %dx%d, erwartet 320x240", b.Dx(), b.Dy())
	}
	r, g, bl, _ := img.At(10, 20).RGBA()
	if uint8(r>>8) != 10 || uint8(g>>8) != 20 || uint8(bl>>8) != 42 {
		t.Fatalf("Eckpixel = (%d,%d,%d), erwartet (10,20,42)", r>>8, g>>8, bl>>8)
	}
}

func TestEncodeJPEGRoundtrip(t *testing.T) {
	data, mime, err := Encode(testImg(), "jpeg")
	if err != nil {
		t.Fatalf("Encode jpeg: %v", err)
	}
	if mime != "image/jpeg" {
		t.Fatalf("mime = %q, erwartet image/jpeg", mime)
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("jpeg.Decode: %v", err)
	}
	b := img.Bounds()
	if b.Dx() != 320 || b.Dy() != 240 {
		t.Fatalf("Groesse = %dx%d, erwartet 320x240", b.Dx(), b.Dy())
	}
}

func TestEncodeUnbekanntesFormat(t *testing.T) {
	_, _, err := Encode(testImg(), "tiff")
	if err == nil {
		t.Fatal("unbekanntes Format muss laut scheitern")
	}
}

func TestDetailJSON(t *testing.T) {
	img := testImg()
	data, mime, err := Encode(img, "png")
	if err != nil {
		t.Fatal(err)
	}
	js, err := DetailJSON(img, data, "png", mime, "env")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(js), &m); err != nil {
		t.Fatalf("detail-JSON ungueltig: %v", err)
	}
	for _, feld := range []string{"content_b64", "format", "mime", "width", "height", "bytes", "sha256", "via"} {
		if _, ok := m[feld]; !ok {
			t.Fatalf("Feld %q fehlt im Detail-JSON", feld)
		}
	}
	decoded, err := base64.StdEncoding.DecodeString(m["content_b64"].(string))
	if err != nil {
		t.Fatalf("content_b64 dekodiert nicht: %v", err)
	}
	if !bytes.Equal(decoded, data) {
		t.Fatal("content_b64 == nicht die Kodierung")
	}
	if m["width"] != float64(320) || m["height"] != float64(240) {
		t.Fatalf("Groesse im Detail falsch: %v x %v", m["width"], m["height"])
	}
	if m["via"] != "env" {
		t.Fatalf("via = %v, erwartet env", m["via"])
	}
}
