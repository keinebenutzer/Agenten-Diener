//go:build windows

package setup

// defaultTTY: auf Windows gilt die Frage-Stelle als nicht-interaktiv
// (der Doppelklick-Installer antwortet nicht auf stdin; TLS ist auf
// Windows ohnehin nicht vorgesehen). AskTLS faellt damit immer auf N.
func defaultTTY() bool { return false }
