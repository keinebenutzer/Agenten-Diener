package caps

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// supervisorGateWindows ist das Windows-Gate des self_restart (Spec 2):
// die Aufgaben-Aktion setzt DIENER_SUPERVISED=1 (Task-XML kennt kein
// EnvironmentVariable-Feld, der cmd.exe-Umschlag tut es). Ohne Marker
// waere self_restart ein Selbstmord ohne Rueckholung — laut abgelehnt.
// getenv als Parameter, damit die Regel auf Linux testbar ist.
func supervisorGateWindows(getenv func(string) string) error {
	if getenv("DIENER_SUPERVISED") != "1" {
		return fmt.Errorf("kein Supervisor, der mich zurueckholt — kein Supervisor-Marker (DIENER_SUPERVISED=1 aus der Aufgaben-Aktion): selbst_restart abgelehnt; setup --install richtet die Aufgabe ein")
	}
	return nil
}

// SweepOldVorher loescht beim Daemon-Start die <pfad>.vorher-Reste des
// update_stage in dir und gibt die geloeschten Namen sortiert zurueck.
// Auf Windows ist das Loeschen eines beendeten Binary erst jetzt
// sicher moeglich (File-Lock bis zum Exit). Die Zwischenstufe
// .vorher.neu ist die Quelle des Auftraggebers — sie bleibt
// unangetastet.
func SweepOldVorher(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var removed []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".vorher") {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err == nil {
			removed = append(removed, name)
		} else {
			// Laut im Log, aber kein Abbruch: ein Rest blockiert den
			// Daemon-Start nicht.
			fmt.Fprintf(os.Stderr, "update_stage: .vorher-Rest %s nicht loeschbar: %v\n", name, err)
		}
	}
	sort.Strings(removed)
	return removed
}
