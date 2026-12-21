// Package supervisor startet und beaufsichtigt Agenten-Prozesse.
// Ein Backend kuerzt jeden Job mit Timeout ab, tötet bei Cancel die
// ganze Prozessgruppe und meldet ehrlich, ob die Gruppe wirklich
// leer ist. Grundsatz: laute Fehler — nichts wird still verworfen.
package supervisor

// ExecSpec beschreibt einen zu startenden Prozess.
type ExecSpec struct {
	Argv       []string // argv[0] ist das Programm, Rest sind Argumente
	Dir        string   // Arbeitsverzeichnis (leer = erben)
	Env        []string // Umgebung (nil = erben)
	TimeoutSec int      // > 0: harte Deadline in Wait
	GraceSec   int      // Nachlauf fuer Cancel-Cleanup (0 = Default 10)
	LogPath    string   // stdout+stderr gehen hierhin (Append, 0600)
}

// Handle ist die Referenz auf einen gestarteten Prozess.
type Handle struct {
	ExecID     string
	Backend    string
	PGID       int    // Prozessgruppen-ID; beim setpgid-Backend == PID
	CgroupPath string // leer, solange kein cgroup-Backend aktiv ist
	StartTicks uint64 // Prozess-Startzeit in Clock-Ticks (/proc/<pid>/stat)
}

// CleanupStatus sagt aus, was nach einem Kill/Timout nachweisbar ist.
type CleanupStatus string

const (
	// Verified: containment bewiesen (z. B. leere cgroup).
	Verified CleanupStatus = "verified"
	// Unverified: keine surviving members gefunden, aber Beweise
	// luecken (beim setpgid-Backend der Normalfall).
	Unverified CleanupStatus = "unverified"
	// Failed: Survivors ueberleben den Kill.
	Failed CleanupStatus = "failed"
)

// Backend startet, ueberwacht und tötet Prozesse. Alle Methoden muessen
// von beliebigen Goroutinen aufrufbar sein.
type Backend interface {
	// Name identifiziert das Backend (Journal, Logs).
	Name() string
	// Available meldet, ob das Backend auf diesem System laeuft,
	// plus Gruende falls nicht.
	Available() (bool, string)
	// Start erzeugt den Prozess und liefert sein Handle.
	Start(id string, spec ExecSpec) (*Handle, error)
	// Wait blockiert bis der Prozess endet (oder das Timeout faellt)
	// und liefert Exit-Code. Ein Timeout-Exit ist KEIN Fehler:
	// Exit-Code != 0, err == nil.
	Wait(h *Handle) (exitCode int, err error)
	// Cancel toetet die Prozessgruppe sofort.
	Cancel(h *Handle) CleanupStatus
	// Cleanup prueft nach normalem Ende, ob Gruppenmitglieder
	// uebrig sind, und tötet sie notfalls nach.
	Cleanup(h *Handle) CleanupStatus
}
