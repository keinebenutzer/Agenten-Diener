package worker

import "time"

// shouldRewriteBootID ist die plattformneutrale Entscheidung des
// Windows-boot_id-Pendants (Spec 2b, Builder-Check #1 — Boot-Modell wie
// Linux): die persistierte UUID bleibt ueber Daemon-Neustarts innerhalb
// desselben Boots stabil und wird nur bei echtem Reboot neu
// geschrieben.
//
// storedWall = Wanduhrzeit, als die Datei zuletzt geschrieben wurde.
// now/uptime = jetzige Wanduhrzeit und Systemlaufzeit (GetTickCount64).
// Bootanfang dieser Laufzeit = now - uptime.
//
// Neu schreiben, wenn:
//   - storedWall in der Zukunft liegt (Uhrsprung/Manipulation), oder
//   - der aktuelle Bootanfang deutlich (>= bootIDSlack) NACH dem
//     letzten Schreib liegt: die Datei stammt aus einem frueheren Boot.
const bootIDSlack = 120 * time.Second

func shouldRewriteBootID(storedWall, now time.Time, uptime time.Duration) bool {
	if storedWall.After(now) {
		return true
	}
	bootWall := now.Add(-uptime)
	return bootWall.After(storedWall.Add(bootIDSlack))
}
