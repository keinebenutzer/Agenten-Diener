//go:build linux

package gui

import (
	"fmt"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"sync"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

// x11Driver spricht den X-Server direkt (reines Go via jezek/xgb,
// kein CGo). Phase 1: Screenshot vom Root-Fenster, Monitor 0.
// Phase 2: Eingabe (XTEST) + Failsafe-Ecke.
type x11Driver struct {
	conn *xgb.Conn
	root xproto.Window
	info DriverInfo

	// Keysym→Keycode-Tabelle (einmalig gebaut, dann gecached).
	keyMapOnce      sync.Once
	keysymToKeycode map[uint32]xproto.Keycode
	keyMapErr       error

	// Failsafe-Ecke: PointerMotionMask am Root + Event-Pumpe.
	failsafeMu       sync.Mutex
	failsafeOn       bool
	failsafeHit      bool
	failsafeStop     chan struct{}
	failsafeDisabled bool
}

// NewX11 verbindet zum X-Server. Reihenfolge DISPLAY/XAUTHORITY:
// Daemon-Env zuerst ("env"), dann Defaults (:0 bzw. ~/.Xauthority
// wenn vorhanden) — "default". xgb.NewConnDisplay uebernimmt die
// Anzeige, die Auth-Datei liegt xgb nahe (XAUTHORITY-Env wird von
// der xgb-Connection-Auswahl respektiert; sonst setzen wir sie).
func NewX11() (Driver, error) {
	display := os.Getenv("DISPLAY")
	auth := os.Getenv("XAUTHORITY")
	via := "env"
	if display == "" || auth == "" {
		via = "default"
		if display == "" {
			display = ":0"
		}
		if auth == "" {
			home, err := os.UserHomeDir()
			if err == nil {
				cand := filepath.Join(home, ".Xauthority")
				if _, err := os.Stat(cand); err == nil {
					auth = cand
				}
			}
		}
	}
	if auth != "" && os.Getenv("XAUTHORITY") == "" {
		os.Setenv("XAUTHORITY", auth)
	}

	conn, err := xgb.NewConnDisplay(display)
	if err != nil {
		return nil, fmt.Errorf("X11-Verbindung fehlgeschlagen (DISPLAY=%q XAUTHORITY=%q): %w", display, auth, err)
	}
	setup := xproto.Setup(conn)
	scr := setup.DefaultScreen(conn)
	root := scr.Root

	w, h := int(scr.WidthInPixels), int(scr.HeightInPixels)
	if w <= 0 || h <= 0 {
		conn.Close()
		return nil, fmt.Errorf("root-Geometrie unnueltig: %dx%d", w, h)
	}
	d := &x11Driver{
		conn: conn,
		root: root,
		info: DriverInfo{Display: display, Auth: auth, Width: w, Height: h, Via: via},
	}
	// XTEST-Extension initialisieren (Fehler laut — ohne XTEST ist
	// jede Eingabeaktion stumm kaputt, nicht ein Screenshot).
	if err := d.initXTEST(); err != nil {
		conn.Close()
		return nil, err
	}
	return d, nil
}

// SetFailsafeDisabled schaltet die Failsafe-Ecke ab (config
// gui_failsafe_corner=false — Headless-Testrechner ohne physische Maus).
// Muss VOR der ersten Eingabeaktion gerufen werden.
func (d *x11Driver) SetFailsafeDisabled(disabled bool) {
	d.failsafeMu.Lock()
	defer d.failsafeMu.Unlock()
	d.failsafeDisabled = disabled
}

// FailsafeActive meldet, ob die Failsafe-Pumpe läuft (Tests/Diagnose).
func (d *x11Driver) FailsafeActive() bool {
	d.failsafeMu.Lock()
	defer d.failsafeMu.Unlock()
	return d.failsafeOn
}

// stopFailsafe haelt die Event-Pumpe (Close-Pfad).
func (d *x11Driver) stopFailsafe() {
	d.failsafeMu.Lock()
	defer d.failsafeMu.Unlock()
	if d.failsafeStop != nil {
		close(d.failsafeStop)
		d.failsafeStop = nil
		d.failsafeOn = false
	}
}

func (d *x11Driver) Info() DriverInfo { return d.info }

func (d *x11Driver) Close() error {
	d.stopFailsafe()
	if d.conn != nil {
		d.conn.Close() // xgb Conn.Close gibt nichts zurueck
	}
	return nil
}

// Screenshot holt das volle Root-Fenster per GetImage (ZPixmap)
// und swappt BGRX nach RGBA. region == nil => Vollbild; eine Region
// wird client-seits ausgeschnitten (GetImage kennt zwar x/y/w/h,
// aber die Grenzen gegen den Root zu pruefen ist hier billiger
// nachvollziehbar).
func (d *x11Driver) Screenshot(region *Rect) (*image.RGBA, error) {
	w, h := d.info.Width, d.info.Height
	if region != nil {
		if region.X < 0 || region.Y < 0 || region.Width <= 0 || region.Height <= 0 {
			return nil, fmt.Errorf("region ungueltig: x=%d y=%d width=%d height=%d (x,y >= 0, width/height > 0)", region.X, region.Y, region.Width, region.Height)
		}
		if region.X+region.Width > w || region.Y+region.Height > h {
			return nil, fmt.Errorf("region %d,%d +%dx%d liegt ausserhalb des Screens %dx%d", region.X, region.Y, region.Width, region.Height, w, h)
		}
	}

	req := xproto.GetImage(d.conn, xproto.ImageFormatZPixmap, xproto.Drawable(d.root), 0, 0, uint16(w), uint16(h), 0xffffffff)
	reply, err := req.Reply()
	if err != nil {
		return nil, fmt.Errorf("X11 GetImage fehlgeschlagen: %w", err)
	}
	data := reply.Data
	if len(data) < 4*w*h {
		return nil, fmt.Errorf("X11 GetImage lieferte %d bytes, erwartet mindestens %d — Scanline-Padding? (root %dx%d)", len(data), 4*w*h, w, h)
	}

	// GetImage liefert Daten mit Scanline-Padding auf 32-Bit-Grenzen;
	// bei w ein Vielfaches von 4 ist das Padding null, sonst pro Zeile.
	stride := (w*4 + 3) / 4 * 4
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		row := data[y*stride : y*stride+w*4]
		for x := 0; x < w; x++ {
			b := row[x*4:]
			// X11 ZPixmap 32-Bit little-endian: byte0=B, byte1=G, byte2=R
			img.Set(x, y, color.RGBA{R: b[2], G: b[1], B: b[0], A: 255})
		}
	}

	if region == nil {
		return img, nil
	}
	sub := img.SubImage(image.Rect(region.X, region.Y, region.X+region.Width, region.Y+region.Height)).(*image.RGBA)
	out := image.NewRGBA(image.Rect(0, 0, region.Width, region.Height))
	for y := 0; y < region.Height; y++ {
		for x := 0; x < region.Width; x++ {
			out.Set(x, y, sub.RGBAAt(x, y))
		}
	}
	return out, nil
}
