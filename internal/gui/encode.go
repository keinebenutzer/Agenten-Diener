package gui

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
)

// Encode kodiert das Bild; format ist "png" oder "jpeg" — alles
// andere ist ein lauter Fehler, kein Default.
func Encode(img *image.RGBA, format string) ([]byte, string, error) {
	var buf bytes.Buffer
	switch format {
	case "png":
		if err := png.Encode(&buf, img); err != nil {
			return nil, "", fmt.Errorf("png-Kodierung fehlgeschlagen: %w", err)
		}
		return buf.Bytes(), "image/png", nil
	case "jpeg":
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
			return nil, "", fmt.Errorf("jpeg-Kodierung fehlgeschlagen: %w", err)
		}
		return buf.Bytes(), "image/jpeg", nil
	default:
		return nil, "", fmt.Errorf("unbekanntes Format %q — png oder jpeg erwartet", format)
	}
}

// DetailJSON baut das Result-JSON fuer das Job-Ergebnis (gleicher
// Vertragsplatz wie file_fetch: content_b64 im detail-Feld). via
// nennt, ob DISPLAY/XAUTHORITY aus der Env kamen oder Defaults.
func DetailJSON(img *image.RGBA, data []byte, format, mime, via string) (string, error) {
	b := img.Bounds()
	sum := sha256.Sum256(data)
	m := map[string]any{
		"content_b64": base64.StdEncoding.EncodeToString(data),
		"format":      format,
		"mime":        mime,
		"width":       b.Dx(),
		"height":      b.Dy(),
		"bytes":       len(data),
		"sha256":      fmt.Sprintf("%x", sum),
		"via":         via,
	}
	out, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("detail-JSON nicht baubar: %w", err)
	}
	return string(out), nil
}
