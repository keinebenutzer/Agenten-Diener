package caps

import (
	"encoding/json"
	"fmt"

	"agenten-diener/internal/registry"
)

// Exec liefert die Faehigkeit "exec": beliebigen argv starten.
func Exec() *registry.Capability {
	return &registry.Capability{
		Name:       "exec",
		SchemaJSON: `{"type":"object","name":"exec","description":"Startet einen Prozess per argv.","fields":{"argv":"nicht-leeres Array von Strings (argv[0] = Programm)","working_dir":"optional; ~ wird expandiert; muss unter allowed_roots liegen; leer = Daemon-Home","env":"optional; Array von K=V","timeout_sec":"optional; >= 0","grace_sec":"optional; >= 0"}}`,
		Validate: func(raw json.RawMessage) error {
			p, err := parsePayload(raw)
			if err != nil {
				return err
			}
			if err := validateCommon(p, true); err != nil {
				return err
			}
			if p.ScriptName != "" || p.Args != nil {
				return fmt.Errorf("exec versteht weder script_name noch args — payload-Feld pruefen")
			}
			return nil
		},
		Handle: func(raw json.RawMessage, run registry.RunCtx) (*registry.Result, error) {
			p, err := parsePayload(raw)
			if err != nil {
				return nil, err
			}
			if err := validateCommon(p, true); err != nil {
				return nil, err
			}
			dir, err := resolveDir(p, run)
			if err != nil {
				return nil, err
			}
			return runAndClean(p, dir, p.Argv, run)
		},
	}
}
