package caps

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"agenten-diener/internal/registry"
	"agenten-diener/internal/supervisor"
	"agenten-diener/internal/ulid"
)

// gpuApp ist eine GPU-Prozess-Zeile aus nvidia-smi.
type gpuApp struct {
	PID        int    `json:"pid"`
	UsedMemory string `json:"used_memory"`
	Comm       string `json:"comm"`
}

// parseSmiComputeApps parst CSV-Zeilen der Form "PID, 123 MiB". Leere
// Zeilen werden uebersprungen; alles andere Kaputte ist ein lauter Fehler.
// Der Parser ist bewusst von der Prozessausfuehrung getrennt, damit er
// auch ohne nvidia-smi testbar bleibt.
func parseSmiComputeApps(csv string) ([]gpuApp, error) {
	apps := make([]gpuApp, 0)
	for i, line := range strings.Split(csv, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		pidStr, memStr, found := strings.Cut(line, ",")
		if !found {
			return nil, fmt.Errorf("nvidia-smi-Zeile %d %q hat kein Komma — CSV erwartet", i+1, line)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(pidStr))
		if err != nil {
			return nil, fmt.Errorf("nvidia-smi-Zeile %d: PID %q ist keine Zahl: %w", i+1, strings.TrimSpace(pidStr), err)
		}
		mem := strings.TrimSpace(memStr)
		if mem == "" {
			return nil, fmt.Errorf("nvidia-smi-Zeile %d: used_memory fehlt", i+1)
		}
		apps = append(apps, gpuApp{PID: pid, UsedMemory: mem, Comm: commOf(pid)})
	}
	return apps, nil
}

// commOf liest /proc/<pid>/comm; fehlt die Datei (Prozess schon weg),
// ist das Ergebnis "unknown" — still-rateueckei ist hier die falsche
// Antwort, aber ein Fehler wieder auch nicht.
func commOf(pid int) string {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return "unknown"
	}
	comm := strings.TrimSpace(string(data))
	if comm == "" {
		return "unknown"
	}
	return comm
}

// GPUStatus liefert die Faehigkeit "gpu_status": belegter GPU-Speicher
// per nvidia-smi. Der Start laeuft ZWAR ueber run.Sup (Supervisor-
// Disziplin fuer alles), aber LookPath prueft vorher, ob ueberhaupt
// etwas da ist — fehlt nvidia-smi, ist das ein sauberer Report
// {"available":false}, kein Fehler.
func GPUStatus() *registry.Capability {
	return &registry.Capability{
		Name:       "gpu_status",
		SchemaJSON: `{"type":"object","name":"gpu_status","description":"Listet GPU-Prozesse (PID, Speicherverbrauch, Kommando) per nvidia-smi. Fehlendes nvidia-smi ist kein Fehler, sondern available:false.","fields":{}}`,
		Validate: func(raw json.RawMessage) error {
			return validateGPUPayload(raw)
		},
		Handle: func(raw json.RawMessage, run registry.RunCtx) (*registry.Result, error) {
			if err := validateGPUPayload(raw); err != nil {
				return nil, err
			}
			if run.Sup == nil {
				return nil, fmt.Errorf("kein supervisor.Backend im RunCtx gesetzt")
			}
			smiPath, err := exec.LookPath("nvidia-smi")
			if err != nil {
				detail, _ := json.Marshal(map[string]any{
					"available": false,
					"grund":     fmt.Sprintf("nvidia-smi nicht gefunden: %v", err),
				})
				return &registry.Result{ExitCode: 0, Status: "done", Detail: string(detail)}, nil
			}

			execID := ulid.New()
			logPath := filepath.Join(run.LogDir, execID+".log")
			spec := supervisor.ExecSpec{
				Argv: []string{
					smiPath,
					"--query-compute-apps=pid,used_memory",
					"--format=csv,noheader",
				},
				TimeoutSec: 10,
				LogPath:    logPath,
			}
			h, err := run.Sup.Start(execID, spec)
			if err != nil {
				return nil, fmt.Errorf("Start nvidia-smi fehlgeschlagen: %w", err)
			}
			code, err := run.Sup.Wait(h)
			if err != nil {
				return nil, fmt.Errorf("Wait fuer nvidia-smi fehlgeschlagen (Exec %s): %w", execID, err)
			}
			cleanup := run.Sup.Cleanup(h)

			logContent, readErr := os.ReadFile(logPath)
			if readErr != nil {
				logContent = []byte{}
			}

			if code != 0 {
				fehler := strings.TrimSpace(string(logContent))
				if fehler == "" {
					fehler = fmt.Sprintf("nvidia-smi endete mit Exit-Code %d", code)
				}
				detail, _ := json.Marshal(map[string]any{
					"available": true,
					"fehler":    fehler,
					"exit":      code,
				})
				return &registry.Result{
					ExitCode: code,
					Status:   "failed",
					Detail:   string(detail),
					Cleanup:  cleanup,
					LogPath:  logPath,
				}, nil
			}

			apps, err := parseSmiComputeApps(string(logContent))
			if err != nil {
				return nil, fmt.Errorf("nvidia-smi-Ausgabe nicht parsebar: %w", err)
			}
			detail, err := json.Marshal(map[string]any{
				"available": true,
				"apps":      apps,
			})
			if err != nil {
				return nil, fmt.Errorf("detail nicht serialisierbar: %w", err)
			}
			return &registry.Result{
				ExitCode: 0,
				Status:   "done",
				Detail:   string(detail),
				Cleanup:  cleanup,
				LogPath:  logPath,
			}, nil
		},
	}
}

// validateGPUPayload prueft, dass das Payload ein leeres Objekt ist.
func validateGPUPayload(raw json.RawMessage) error {
	var obj map[string]json.RawMessage
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&obj); err != nil {
		return fmt.Errorf("payload ungueltig: gpu_status nimmt ein leeres Objekt {} — %w", err)
	}
	if obj == nil {
		return fmt.Errorf("gpu_status nimmt ein leeres Objekt {} — Payload ist kein JSON-Objekt")
	}
	if len(obj) != 0 {
		return fmt.Errorf("gpu_status nimmt ein leeres Objekt {} — Payload hat %d Felder", len(obj))
	}
	return nil
}
