// diener-cli ist das Agenten-Werkzeug fuer die Fleet-Bedienung des
// Agenten-Dieners (Plan Task 16): submit/wait/cancel/jobs/caps/fleet.
// Duenn: die ganze Logik liegt in internal/cli, hier steht nur der
// Exit-Code-Durchlauf.
package main

import (
	"os"

	"agenten-diener/internal/cli"
)

func main() {
	os.Exit(cli.Main())
}
