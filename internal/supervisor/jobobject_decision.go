package supervisor

import "strings"

// cleanupStatus ist die verified-Regel des jobobject-Backends
// (Spec 2c): Windows hat keine API, die Job-Mitglieder listet. Der
// Handle-Close auf ein Job Object mit KILL_ON_JOB_CLOSE toetet die
// Mitglieder per Definition — verified gilt erst, wenn der Close
// vollzogen ist UND die bekannte Root-PID tot ist. Ein lebender Root
// nach Close ist ein Survivor -> failed. Close ausstehend, Root tot:
// kein Containment-Beweis -> unverified.
//
// Das ist staerker als setpgid (Enkel brechen nicht aus), aber es ist
// nicht die cgroup2-Vollzaehligkeit — die Einschraenkung steht in
// Available(), Startbanner und Doku, nicht im Statusstring.
func cleanupStatus(rootPID int, handleClosed, rootAlive bool) CleanupStatus {
	_ = rootPID // Identitaet steht im Handle; die Regel ist zustandsbasiert.
	if rootAlive {
		return Failed
	}
	if handleClosed {
		return Verified
	}
	return Unverified
}

// quoteArg maskiert ein Argument fuer die Windows-Kommandozeile
// (CommandLineToArgvW-Regeln: Backslashes vor Quotes verdoppeln,
// haengende Backslashes am Argumentende verdoppeln). Plattformneutral
// gehalten, damit sie auf Linux testbar ist.
func quoteArg(a string) string {
	if a == "" {
		return `""`
	}
	if !strings.ContainsAny(a, " 	\"") {
		return a
	}
	var b strings.Builder
	b.WriteByte('"')
	bs := 0
	for i := 0; i < len(a); i++ {
		c := a[i]
		if c == '\\' {
			bs++
			continue
		}
		if c == '"' {
			b.WriteString(strings.Repeat("\\", bs*2+1))
			b.WriteByte('"')
			bs = 0
			continue
		}
		b.WriteString(strings.Repeat("\\", bs))
		b.WriteByte(c)
		bs = 0
	}
	b.WriteString(strings.Repeat("\\", bs*2))
	b.WriteByte('"')
	return b.String()
}

// mapSlice kleine Hilfe ohne fremde Abhaengigkeit.
func mapSlice(in []string, f func(string) string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = f(s)
	}
	return out
}
