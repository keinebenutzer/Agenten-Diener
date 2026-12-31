//go:build windows

package gui

import (
	"fmt"
	"image"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Win32-Treiber Phase 1: Screenshot ueber GetDC/BitBlt/GetDIBits.
// Kein SendInput, kein KeyType — Maus/Tastatur kommen mit Phase 2.
//
// Sitzungs-Hinweis (dokumentierte Grenze, kein Bug): laeuft der
// Diener als LocalSystem-Dienst (NSSM), sitzt er in Session 0 —
// der Screenshot trifft dann den Session-0-Desktop (schwarz/
// einheitlich) oder scheitert; das Blackframe-Gate in der
// Capability macht daraus einen lauten Fehler.
var (
	user32                     = windows.NewLazySystemDLL("user32.dll")
	gdi32                      = windows.NewLazySystemDLL("gdi32.dll")
	procGetSystemMetrics       = user32.NewProc("GetSystemMetrics")
	procGetDC                  = user32.NewProc("GetDC")
	procReleaseDC              = user32.NewProc("ReleaseDC")
	procCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	procCreateCompatibleBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject           = gdi32.NewProc("SelectObject")
	procBitBlt                 = gdi32.NewProc("BitBlt")
	procGetDIBits              = gdi32.NewProc("GetDIBits")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procDeleteDC               = gdi32.NewProc("DeleteDC")
)

const (
	smCxScreen = 0
	smCyScreen = 1
	srccopy    = 0x00CC0020
)

type bitmapInfoHeader struct {
	biSize          uint32
	biWidth         int32
	biHeight        int32
	biPlanes        uint16
	biBitCount      uint16
	biCompression   uint32
	biSizeImage     uint32
	biXPelsPerMeter int32
	biYPelsPerMeter int32
	biClrUsed       uint32
	biClrImportant  uint32
}

type win32Driver struct {
	hdcScreen windows.Handle
	w, h      int

	// Failsafe-Ecke (Phase 2): GetCursorPos-Poll im Goroutine.
	failsafeMu       sync.Mutex
	failsafeOn       bool
	failsafeHit      bool
	failsafeStop     chan struct{}
	failsafeDisabled bool
}

// NewWin32 oeffnet den Screen-DC (GetDC(0)) und liest die Groesse
// des Primärmonitors.
func NewWin32() (Driver, error) {
	w, _, _ := procGetSystemMetrics.Call(smCxScreen)
	h, _, _ := procGetSystemMetrics.Call(smCyScreen)
	if w == 0 || h == 0 {
		return nil, fmt.Errorf("GetSystemMetrics lieferte %dx%d — keine Screen-Groesse", w, h)
	}
	hdc, _, err := procGetDC.Call(0)
	if hdc == 0 {
		return nil, fmt.Errorf("GetDC(0) fehlgeschlagen: %w", err)
	}
	return &win32Driver{
		hdcScreen: windows.Handle(hdc),
		w:         int(w),
		h:         int(h),
	}, nil
}

func (d *win32Driver) Info() DriverInfo {
	return DriverInfo{Display: "win32", Width: d.w, Height: d.h, Via: "win32"}
}

// SetFailsafeDisabled schaltet die Failsafe-Ecke ab (config
// gui_failsafe_corner=false). Muss VOR der ersten Eingabeaktion
// gerufen werden.
func (d *win32Driver) SetFailsafeDisabled(disabled bool) {
	d.failsafeMu.Lock()
	defer d.failsafeMu.Unlock()
	d.failsafeDisabled = disabled
}

// EnableFailsafe startet den GetCursorPos-Poll-Wächter (öffentlicher
// Einstieg fuer die Caps-Schicht — idempotent).
func (d *win32Driver) EnableFailsafe() error {
	d.failsafeMu.Lock()
	on, disabled := d.failsafeOn, d.failsafeDisabled
	d.failsafeMu.Unlock()
	if on || disabled {
		return nil
	}
	d.startFailsafeWatch()
	return nil
}

// stopFailsafe haelt den Poll-Wächter (Close-Pfad).
func (d *win32Driver) stopFailsafe() {
	d.failsafeMu.Lock()
	defer d.failsafeMu.Unlock()
	if d.failsafeStop != nil {
		close(d.failsafeStop)
		d.failsafeStop = nil
		d.failsafeOn = false
	}
}

func (d *win32Driver) Close() error {
	d.stopFailsafe()
	if d.hdcScreen == 0 {
		return nil
	}
	procReleaseDC.Call(0, uintptr(d.hdcScreen))
	d.hdcScreen = 0
	return nil
}

func (d *win32Driver) Screenshot(region *Rect) (*image.RGBA, error) {
	x, y, w, h := 0, 0, d.w, d.h
	if region != nil {
		if region.X < 0 || region.Y < 0 || region.Width <= 0 || region.Height <= 0 {
			return nil, fmt.Errorf("region ungueltig: x=%d y=%d width=%d height=%d (x,y >= 0, width/height > 0)", region.X, region.Y, region.Width, region.Height)
		}
		if region.X+region.Width > d.w || region.Y+region.Height > d.h {
			return nil, fmt.Errorf("region %d,%d +%dx%d liegt ausserhalb des Screens %dx%d", region.X, region.Y, region.Width, region.Height, d.w, d.h)
		}
		x, y, w, h = region.X, region.Y, region.Width, region.Height
	}

	hdcMem, _, _ := procCreateCompatibleDC.Call(uintptr(d.hdcScreen))
	if hdcMem == 0 {
		return nil, fmt.Errorf("CreateCompatibleDC fehlgeschlagen")
	}
	defer procDeleteDC.Call(hdcMem)

	hBitmap, _, _ := procCreateCompatibleBitmap.Call(uintptr(d.hdcScreen), uintptr(w), uintptr(h))
	if hBitmap == 0 {
		return nil, fmt.Errorf("CreateCompatibleBitmap fehlgeschlagen")
	}
	defer procDeleteObject.Call(hBitmap)

	procSelectObject.Call(hdcMem, hBitmap)
	procBitBlt.Call(hdcMem, 0, 0, uintptr(w), uintptr(h), uintptr(d.hdcScreen), uintptr(x), uintptr(y), srccopy)

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	bi := bitmapInfoHeader{
		biSize:        uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		biWidth:       int32(w),
		biHeight:      -int32(h), // negativ = Top-Down DIB
		biPlanes:      1,
		biBitCount:    32,
		biCompression: 0, // BI_RGB
	}
	scanned, _, err := procGetDIBits.Call(
		hdcMem, hBitmap,
		0, uintptr(h),
		uintptr(unsafe.Pointer(&img.Pix[0])),
		uintptr(unsafe.Pointer(&bi)),
		0,
	)
	if scanned == 0 {
		return nil, fmt.Errorf("GetDIBits lieferte %d Zeilen: %w", scanned, err)
	}
	// Windows liefert BGRA -> RGBA swapten (in-place).
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+2] = img.Pix[i+2], img.Pix[i]
	}
	return img, nil
}
