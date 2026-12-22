//go:build windows

package worker

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// maschineBootID ist das Windows-Pendant zu /proc/.../boot_id
// (Spec 2b): eine persistierte UUID in ~/.agenten-diener/boot_id.
// Sie bleibt ueber Daemon-Neustarts innerhalb desselben Boots stabil
// (shouldRewriteBootID) und wird nur bei echtem Reboot neu
// geschrieben — Recovery-Meldung "interrupted" gilt pro
// Daemon-Generierung innerhalb eines Boots, nicht pro Prozessstart.
//
// Dateiformat: Zeile 1 UUID, Zeile 2 Wanduhrzeit des Schreibens
// (RFC3339Nano).
func maschineBootID() string {
	home, err := os.UserHomeDir()
	if err != nil {
		panic(fmt.Sprintf("worker: Home nicht ermittelbar fuer boot_id: %v", err))
	}
	path := filepath.Join(home, ".agenten-diener", "boot_id")

	if data, err := os.ReadFile(path); err == nil {
		id, wall := parseBootIDFile(string(data))
		if id != "" {
			uptime := systemUptime()
			now := time.Now()
			if !wall.IsZero() && !shouldRewriteBootID(wall, now, uptime) {
				return id
			}
		}
	} else if !os.IsNotExist(err) {
		panic(fmt.Sprintf("worker: boot_id-Datei %s nicht lesbar: %v", path, err))
	}

	id, err := newUUIDv4()
	if err != nil {
		panic(fmt.Sprintf("worker: boot_id-UUID nicht erzeugbar: %v", err))
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		panic(fmt.Sprintf("worker: Verzeichnis fuer boot_id %s: %v", filepath.Dir(path), err))
	}
	content := id + "\n" + time.Now().Format(time.RFC3339Nano) + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		panic(fmt.Sprintf("worker: boot_id-Datei %s nicht schreibbar: %v", path, err))
	}
	return id
}

// parseBootIDFile liest UUID + Wanduhrzeit; unvollstaendige Datei gibt
// leere Werte zurueck (dann wird neu geschrieben).
func parseBootIDFile(content string) (string, time.Time) {
	lines := strings.Split(strings.TrimSpace(content), "\n")
	if len(lines) < 2 {
		return "", time.Time{}
	}
	id := strings.TrimSpace(lines[0])
	if id == "" {
		return "", time.Time{}
	}
	wall, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(lines[1]))
	if err != nil {
		return "", time.Time{}
	}
	return id, wall
}

// systemUptime holt die Laufzeit aus GetTickCount64 (Millisekunden seit
// Systemstart).
func systemUptime() time.Duration {
	modKernel32 := syscall.NewLazyDLL("kernel32.dll")
	proc := modKernel32.NewProc("GetTickCount64")
	ms, _, _ := proc.Call()
	return time.Duration(ms) * time.Millisecond
}

// newUUIDv4 erzeugt eine Version-4-UUID ohne neue Abhaengigkeit.
func newUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40 // Version 4
	b[8] = (b[8] & 0x3f) | 0x80 // Variante 10xx
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
