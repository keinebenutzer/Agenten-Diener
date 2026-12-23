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

// embeddedNssm: NSSM 2.24.1 (Win64, Fork fawno/nssm.cc, sha256-Pin in
// run.go) — der Dienstwrapper. Der Installer schreibt ihn als eigene
// Datei samt GPL-Lizenz nach .agenten-diener (Quelle: embed/SOURCE.md).
//
//go:embed embed/nssm.exe embed/nssm-LICENSE.txt
var nssmFS embed.FS

var embeddedBinary []byte
var embeddedNssm []byte
var embeddedNssmLicense []byte

// embeddedVersion und embeddedSHA kommen per -ldflags -X aus dem
// Build-Script.
var embeddedVersion = "dev"
var embeddedSHA = ""

// tlsVariant schaltet die TLS-Variante des Installers frei (Nutzerentscheid
// 23.12.: eigene exe mit TLS im Namen, damit der Endnutzer keinen
// Mischbetrieb mehr hat). Gebaut wird dieselbe Codebasis zweimal —
// scripts/build_windows.sh haengt -X main.tlsVariant=1 nur an die
// agenten-diener-setup-tls-<version>.exe. Die Variante aktiviert nach der
// Installation setup --tls-init ueber den Diener selbst; der HTTP-Default
// bleibt unangetastet, solange das Flag leer ist.
var tlsVariant = ""

func init() {
	data, err := embeddedFS.ReadFile("embed/agenten-diener.exe")
	if err != nil {
		panic("embed/agenten-diener.exe nicht lesbar: " + err.Error())
	}
	embeddedBinary = data
	nssmData, err := nssmFS.ReadFile("embed/nssm.exe")
	if err != nil {
		panic("embed/nssm.exe nicht lesbar: " + err.Error())
	}
	embeddedNssm = nssmData
	licData, err := nssmFS.ReadFile("embed/nssm-LICENSE.txt")
	if err != nil {
		panic("embed/nssm-LICENSE.txt nicht lesbar: " + err.Error())
	}
	embeddedNssmLicense = licData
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
