package caps

import "sync"

// guiMu serialisiert ALLE gui_*-Handler (gui_screenshot, gui_mouse,
// gui_keyboard) ueber ein globales Mutex — auch bei max_concurrency > 1.
// Grund: Eingaben und Screens sind Zustandsteile des Desktops; zwei
// gleichzeitige Eingabeschleifen wuerden sich in der Maus koordinaten
// in die Quere kommen. Der Lock wird bewusst NICHT pro Treiber-Instanz
// gehalten, sondern pro Paket — es gibt genau einen Desktop.
var guiMu sync.Mutex

// lockGUI sperrt den Desktop fuer die gerade laufende gui_*-Aktion.
func lockGUI() { guiMu.Lock() }

// unlockGUI gibt den Desktop wieder frei.
func unlockGUI() { guiMu.Unlock() }

// guiEnabledGate ist das Opt-In-Gate fuer die gui_*-Faehigkeiten
// (config enable_gui, Default AUS). main schreibt den Config-Wert über
// SetGUIEnabled; Validate der gui_*-Caps liest es. Package-Variable wie
// gateGetenv im selfrestart-Muster — Tests spiegeln sie.
var (
	guiEnabledMu    sync.RWMutex
	guiEnabledValue bool
)

// SetGUIEnabled setzt den enable_gui-Wert (main, nach dem Config-Load).
func SetGUIEnabled(v bool) {
	guiEnabledMu.Lock()
	defer guiEnabledMu.Unlock()
	guiEnabledValue = v
}

// guiEnabled liest den enable_gui-Wert (Validate der gui_*-Caps).
func guiEnabled() bool {
	guiEnabledMu.RLock()
	defer guiEnabledMu.RUnlock()
	return guiEnabledValue
}

// guiFailsafeDisabledGate spiegelt config gui_failsafe_corner (Default AN):
// true heisst, die Eck-Ueberwachung ist bewusst AUS (Headless-Testrechner
// ohne physische Maus). main schreibt den Wert ueber
// SetGUIFailsafeDisabled; die gui_*-Caps lesen ihn vor EnableFailsafe.
var (
	guiFailsafeDisabledMu    sync.RWMutex
	guiFailsafeDisabledValue bool
)

// SetGUIFailsafeDisabled setzt den gui_failsafe_corner-Wert (main, invertiert
// aus cfg.GUIFailsafeCorner).
func SetGUIFailsafeDisabled(v bool) {
	guiFailsafeDisabledMu.Lock()
	defer guiFailsafeDisabledMu.Unlock()
	guiFailsafeDisabledValue = v
}

// guiFailsafeDisabled liest den Wert.
func guiFailsafeDisabled() bool {
	guiFailsafeDisabledMu.RLock()
	defer guiFailsafeDisabledMu.RUnlock()
	return guiFailsafeDisabledValue
}

// guiGateChecked prueft das Opt-In-Gate und liefert die Lehnung, wenn
// enable_gui fehlt. Wird vom Validate JEDES gui_*-Caps aufgerufen.
func guiGateChecked() error {
	if !guiEnabled() {
		return errGUIGateDisabled
	}
	return nil
}

// errGUIGateDisabled ist die laute Lehnung, wenn ein gui_*-Cap aufgerufen
// wird, obwohl enable_gui nicht gesetzt ist.
var errGUIGateDisabled = guiGateError("enable_gui ist aus — Config enable_gui=true setzen")

// guiGateError ist ein simpler Fehler-Typ ohne Stack.
type guiGateError string

func (e guiGateError) Error() string { return string(e) }