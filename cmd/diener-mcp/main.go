// diener-mcp ist ein duenner MCP-Server (stdio, JSON-RPC 2.0) ueber der
// diener-cli: Agenten mit MCP-Unterstuetzung bekommen submit/wait/status/
// cancel/jobs/caps/fleet als Werkzeuge — ohne dass der Server eigene
// Logik haette. Config und Agent werden per Flag vorgegeben.
package main

import (
	"flag"
	"fmt"
	"os"

	"agenten-diener/internal/mcp"
)

func main() {
	fs := flag.NewFlagSet("diener-mcp", flag.ContinueOnError)
	config := fs.String("config", "", "Fleet-Config der diener-cli (Pflicht)")
	agent := fs.String("agent", "hermes", "Agent-Name (Token: tokens_dir/<agent>)")
	if err := fs.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	if *config == "" {
		fmt.Fprintln(os.Stderr, "lauter Fehler: --config ist Pflicht (Fleet-Config)")
		os.Exit(2)
	}
	base := []string{"--config", *config, "--agent", *agent}
	mcp.NewServer(base, mcp.DefaultRun()).Serve(os.Stdin, os.Stdout)
}
