package main

import (
	"bufio"
	"embed"
	"fmt"
	"io"
	"os"
	"os/exec"
)

// embeddedBinary: das Diener-Binary, das scripts/build_windows.sh vor
// dem Build hier einbettet (im Repo ein Platzhalter — die
// SHA-Pruefung in install() faengt jeden Build, bei dem Embed und
// embeddedSHA nicht zusammengehoren).
//
//go:embed embed/agenten-diener.exe
var embeddedFS embed.FS

var embeddedBinary []byte

// embeddedVersion und embeddedSHA kommen per -ldflags -X aus dem
// Build-Script.
var embeddedVersion = "dev"
var embeddedSHA = ""

func init() {
	data, err := embeddedFS.ReadFile("embed/agenten-diener.exe")
	if err != nil {
		panic("embed/agenten-diener.exe nicht lesbar: " + err.Error())
	}
	embeddedBinary = data
}

func main() {
	code := Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, realExec)
	pause(code, os.Stdin, os.Stdout)
	os.Exit(code)
}

// pause haelt das Konsolenfenster offen, bis Enter gedrueckt wird —
// per Doppelklick verschwand das DOS-Fenster bisher sofort und der
// Nutzer konnte Erfolg und Fehler nicht unterscheiden. Ist stdin keine
// Konsole (skriptierter Aufruf), liefert ReadString sofort EOF: die
// Automatisierung haengt nicht. Die Meldung ist bewusst die letzte
// Zeile nach dem vollen Protokoll von Run.
func pause(code int, in io.Reader, stdout io.Writer) {
	if code == 0 {
		fmt.Fprintln(stdout, "\nInstallation erfolgreich — mit Enter schliessen.")
	} else {
		fmt.Fprintf(stdout, "\nInstallationsfehler (Exit-Code %d) — mit Enter schliessen.\n", code)
	}
	_, _ = bufio.NewReader(in).ReadString('\n')
}

// realExec ist die Produktionsfassung des injizierbaren execCmd.
func realExec(name string, argv []string) (string, error) {
	cmd := exec.Command(name, argv...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}
