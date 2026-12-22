package setup

import (
	"fmt"
	"path/filepath"
	"strings"
)

// TaskName ist der Name der Windows-Aufgabe — Supervisor des Daemons
// (ONLOGON + RestartOnFailure). Ein Name, eine Aufgabe: der setup.exe
// delegiert die Anlage hierher, es gibt keinen zweiten Task-XML-Pfad.
const TaskName = "agenten-diener"

// RenderTaskXML liefert den Rumpf der Aufgaben-Definition (ohne
// XML-Deklaration — die Windows-Installation schreibt sie als
// UTF-16LE mit BOM, hier bleibt der String testbar).
//
// Bedeutung der Knoten (Spec 2/4):
//   - LogonTrigger: der Nutzer meldet sich an, der Daemon startet.
//     Kein Boot-Trigger, kein Autologon — "ONLOGON reicht" (Nutzer).
//   - RestartOnFailure PT1M: der Supervisor holt den Daemon nach
//     jedem Exit != 0 zurueck (self_restart exitet auf Windows mit 3,
//     damit dieser Zweig greift).
//   - ExecutionTimeLimit PT0S: die Aufgabe darf nie enden.
//   - MultipleInstancesPolicy IgnoreNew: kein zweiter Daemon neben dem
//     laufenden.
//   - RunLevel: bewusst NICHT geschrieben — Limited ist der Schema-Default,
//     und schtasks verwirft ein explizites <RunLevel>Limited</RunLevel>
//     (Fehler '(13,27):RunLevel:Limited — Wert falsch formatiert',
//     Realbefund Windows-Sandbox 22.12.). Der Daemon laeuft ohne
//     Admin-Rechte; nur die Anlage der Aufgabe braucht welche.
//   - Aktion ueber cmd.exe: Task-XML kennt kein
//     EnvironmentVariable-Feld, der Supervisor-Marker
//     DIENER_SUPERVISED=1 kommt per Befehlszeile in die Umgebung des
//     Daemons (Gate des self_restart).
func RenderTaskXML(exePath, home, tokenDir string) string {
	workingDir := filepath.Join(home, ".agenten-diener")
	if tokenDir != "" {
		workingDir = tokenDir
	}
	args := xmlEscapeQuote(`/C "set DIENER_SUPERVISED=1 && ` + exePath + ` >> logs\daemon.log 2>&1"`)
	return fmt.Sprintf(`<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>Agenten-Diener — LAN-Auftragsempfaenger (ONLOGON, RestartOnFailure PT1M)</Description>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <RestartOnFailure>
      <Interval>PT1M</Interval>
      <Count>999</Count>
    </RestartOnFailure>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>cmd.exe</Command>
      <Arguments>%s</Arguments>
      <WorkingDirectory>%s</WorkingDirectory>
    </Exec>
  </Actions>
</Task>
`, args, xmlEscapeQuote(workingDir))
}

// xmlEscapeQuote maskiert fuer XML-Textknoten inkl. Anführungszeichen
// (die exe liegt in "..." innerhalb von Arguments).
func xmlEscapeQuote(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;")
	return r.Replace(s)
}
