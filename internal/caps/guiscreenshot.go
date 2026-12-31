package caps

import (
	"encoding/json"
	"fmt"
	"strings"

	"agenten-diener/internal/gui"
	"agenten-diener/internal/registry"
)

// guiScreenshotPayload ist der Payload von gui_screenshot. Dekodierung
// ist STRIKT (Hausregel aus fileops): unbekannte Felder sind ein
// lauter Fehler.
type guiScreenshotPayload struct {
	Monitor int       `json:"monitor"`
	Region  *guiRect  `json:"region,omitempty"`
	Format  string    `json:"format,omitempty"`
}

type guiRect struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

func parseGuiScreenshotPayload(raw json.RawMessage) (guiScreenshotPayload, error) {
	var p guiScreenshotPayload
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("payload ungueltig: %w", err)
	}
	return p, nil
}

// GuiScreenshot liefert die Faehigkeit "gui_screenshot": Desktop-
// Screenshot (Phase 1: Monitor 0) als Base64 im Detail-JSON.
func GuiScreenshot() *registry.Capability {
	return &registry.Capability{
		Name: "gui_screenshot",
		SchemaJSON: `{"type":"object","name":"gui_screenshot","description":"Screenshot des Desktops (Monitor 0) als Base64 im detail-JSON.","fields":{"monitor":"optional; Default 0; >0 wird abgelehnt (Phase 2)","region":"optional; {x,y,width,height} in Bildpunkten, muss inside liegen","format":"optional; png (Default) oder jpeg"}}`,
		Validate: func(raw json.RawMessage) error {
			if err := guiGateChecked(); err != nil {
				return err
			}
			p, err := parseGuiScreenshotPayload(raw)
			if err != nil {
				return err
			}
			if p.Monitor < 0 {
				return fmt.Errorf("monitor = %d — negativ gibt es nicht", p.Monitor)
			}
			if p.Monitor > 0 {
				return fmt.Errorf("monitor = %d — Phase 1 kann nur Monitor 0; Multi-Monitor kommt mit Phase 2", p.Monitor)
			}
			if p.Region != nil {
				r := *p.Region
				if r.X < 0 || r.Y < 0 || r.Width <= 0 || r.Height <= 0 {
					return fmt.Errorf("region ungueltig: x=%d y=%d width=%d height=%d (x,y >= 0, width/height > 0)", r.X, r.Y, r.Width, r.Height)
				}
			}
			if p.Format == "" {
				p.Format = "png"
			}
			if p.Format != "png" && p.Format != "jpeg" {
				return fmt.Errorf("format = %q — png oder jpeg erwartet", p.Format)
			}
			return nil
		},
		Handle: func(raw json.RawMessage, run registry.RunCtx) (*registry.Result, error) {
			p, err := parseGuiScreenshotPayload(raw)
			if err != nil {
				return nil, err
			}
			if p.Monitor < 0 {
				return nil, fmt.Errorf("monitor = %d — negativ gibt es nicht", p.Monitor)
			}
			if p.Monitor > 0 {
				return nil, fmt.Errorf("monitor = %d — Phase 1 kann nur Monitor 0; Multi-Monitor kommt mit Phase 2", p.Monitor)
			}
			if p.Format == "" {
				p.Format = "png"
			}
			if p.Format != "png" && p.Format != "jpeg" {
				return nil, fmt.Errorf("format = %q — png oder jpeg erwartet", p.Format)
			}

			drv, err := gui.New()
			if err != nil {
				return nil, fmt.Errorf("gui_screenshot: Treiver nicht verbunden: %w", err)
			}
			defer drv.Close()
			info := drv.Info()

			var region *gui.Rect
			if p.Region != nil {
				r := *p.Region
				if r.X < 0 || r.Y < 0 || r.Width <= 0 || r.Height <= 0 {
					return nil, fmt.Errorf("region ungueltig: x=%d y=%d width=%d height=%d (x,y >= 0, width/height > 0)", r.X, r.Y, r.Width, r.Height)
				}
				if r.X+r.Width > info.Width || r.Y+r.Height > info.Height {
					return nil, fmt.Errorf("region %d,%d +%dx%d liegt ausserhalb des Screens %dx%d", r.X, r.Y, r.Width, r.Height, info.Width, info.Height)
				}
				region = &gui.Rect{X: r.X, Y: r.Y, Width: r.Width, Height: r.Height}
			}

			img, err := drv.Screenshot(region)
			if err != nil {
				return nil, fmt.Errorf("gui_screenshot: %w", err)
			}

			// Blackframe-Gate: einheitliches Bild = vermutlich
			// Compositing- oder Session-0-Problem.LAUT scheitern,
			// nie schwarzes Bild als Erfolg durchreichen.
			if gui.IsUniform(img) {
				return nil, fmt.Errorf("gui_screenshot: Bild ist einheitlich (%dx%d, Mono) — vermutlich Compositing- oder Session-0-Problem (Diener laeuft ausserhalb der Desktop-Sitzung?)", info.Width, info.Height)
			}

			data, mime, err := gui.Encode(img, p.Format)
			if err != nil {
				return nil, fmt.Errorf("gui_screenshot: %w", err)
			}
			detail, err := gui.DetailJSON(img, data, p.Format, mime, info.Via)
			if err != nil {
				return nil, err
			}
			return &registry.Result{
				ExitCode: 0,
				Detail:   detail,
			}, nil
		},
	}
}