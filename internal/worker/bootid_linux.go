//go:build linux

package worker

import (
	"fmt"
	"os"
	"strings"
)

// maschineBootID liefert die Boot-ID dieses Maschinen-Boots aus
// /proc/sys/kernel/random/boot_id. Sie ist ueber Daemon-Neustarts
// innerhalb eines Boots stabil — daran erkennen ClaimNextJob und
// MarkInterruptedRunning ihre eigenen laufenden Jobs.
func maschineBootID() string {
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		panic(fmt.Sprintf("worker: Maschinen-Boot-ID nicht lesbar (/proc/sys/kernel/random/boot_id): %v", err))
	}
	id := strings.TrimSpace(string(data))
	if id == "" {
		panic("worker: Maschinen-Boot-ID ist leer")
	}
	return id
}
