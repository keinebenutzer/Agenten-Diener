package main

import (
	"embed"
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
	os.Exit(Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, realExec))
}

// realExec ist die Produktionsfassung des injizierbaren execCmd.
func realExec(name string, argv []string) (string, error) {
	cmd := exec.Command(name, argv...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}
