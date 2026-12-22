package worker

import (
	"testing"
	"time"
)

// TestShouldRewriteBootID pflueckt das Boot-Modell des Windows-Pendants
// (Builder-Check #1): die persistierte UUID bleibt ueber
// Daemon-Neustarts innerhalb desselben Boots stabil und wird nur bei
// echtem Reboot (oder Uhrsprung) neu geschrieben. Nur so findet eine
// neue Daemon-Generation die running-Jobs der vorherigen Generation
// desselben Boots.
func TestShouldRewriteBootID(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name       string
		storedWall time.Time
		uptime     time.Duration
		want       bool
	}{
		{"Daemon-Neustart im selben Boot: Wallclock kurz nach Boot", now.Add(-5 * time.Minute), 4 * time.Hour, false},
		{"Wallclock fast auf den Bootanfang genau (Toleranz)", now.Add(-4*time.Hour + 10*time.Second), 4 * time.Hour, false},
		{"Wallclock von vor 3 Tagen, Boot vor 5 min -> echter Reboot", now.Add(-3 * 24 * time.Hour), 5 * time.Minute, true},
		{"Wallclock in der Zukunft (Uhrsprung) -> neu schreiben", now.Add(1 * time.Hour), 10 * time.Minute, true},
		{"Wallclock 60 s vor Bootanfang (innerhalb Toleranz 120 s)", now.Add(-4*time.Hour - 60*time.Second), 4 * time.Hour, false},
		{"Wallclock 300 s vor Bootanfang -> Reboot", now.Add(-4*time.Hour - 300*time.Second), 4 * time.Hour, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldRewriteBootID(tc.storedWall, now, tc.uptime); got != tc.want {
				t.Errorf("shouldRewriteBootID(stored=%v, uptime=%v) = %v, erwartet %v",
					tc.storedWall.Sub(now), tc.uptime, got, tc.want)
			}
		})
	}
}
