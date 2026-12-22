//go:build windows

package supervisor

import (
	"errors"
	"fmt"
	"log"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// jobobject-Backend: jeder Job erhaelt ein eigenes Windows Job Object
// mit JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE. Der Prozess wird
// CREATE_SUSPENDED geboren, dem Job zugewiesen und erst dann
// aufgeweckt — es gibt kein Fenster, in dem ein Kind ausserhalb des
// Jobs laufen koennte. Kill = TerminateJobObject + Handle-Close; der
// Close killt zusaetzlich per Definition (auch bei Daemon-Crash).
//
// verified-Realitaet: siehe cleanupStatus (jobobject_decision.go).
// Windows kennt keine Job-Mitglieder-Liste; die Beweiskette ist
// Handle-Close plus Poll der bekannten Root-PID.

var (
	modKernel32 = syscall.NewLazyDLL("kernel32.dll")

	procCreateJobObjectW         = modKernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject  = modKernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = modKernel32.NewProc("AssignProcessToJobObject")
	procCreateProcessW           = modKernel32.NewProc("CreateProcessW")
	procResumeThread             = modKernel32.NewProc("ResumeThread")
	procTerminateJobObject       = modKernel32.NewProc("TerminateJobObject")
	procCloseHandle              = modKernel32.NewProc("CloseHandle")
	procOpenProcess              = modKernel32.NewProc("OpenProcess")
	procWaitForSingleObject      = modKernel32.NewProc("WaitForSingleObject")
	procGetExitCodeProcess       = modKernel32.NewProc("GetExitCodeProcess")
	procCreateFileW              = modKernel32.NewProc("CreateFileW")
)

const (
	createSuspended                 = 0x00000004
	createUnicodeEnvironment        = 0x00000400
	jobObjectExtendedLimitInfoClass = 9
	jobObjectLimitKillOnJobClose    = 0x00002000
	processQueryLimitedInformation  = 0x1000
	waitObject0                     = 0
	waitTimeout                     = 258
	waitINFINITE                    = 0xFFFFFFFF
	startupInfoWSize                = 104
	startfUseStdHandles             = 0x00000100
	genericWrite                    = 0x40000000
	fileAppendData                  = 0x0004
	fileShareRead                   = 0x0001
	fileShareWrite                  = 0x0002
	openAlways                      = 4
	fileAttributeNormal             = 0x80
	invalidHandleValue              = ^uintptr(0)
	// exitCodeTimeout ist der von UNS gesetzte Terminate-Code bei
	// Timeout (Konvention: Exit != 0, err == nil — analog 137 auf
	// Linux, aber hier explizit gesetzt, nicht aus einem Signal
	// abgeleitet). Natuerliche Exit-Codes werden als Windows-DWORD
	// unveraendert durchgereicht (Spec 9).
	exitCodeTimeout = 137
	// exitCodeCancel ist der von UNS gesetzte Terminate-Code bei Cancel.
	exitCodeCancel = 143
)

// startupInfoW ist das Win32 STARTUPINFOW (Groesse 104 auf amd64).
type startupInfoW struct {
	cb              uint32
	_               [4]byte
	lpReserved      *uint16
	lpDesktop       *uint16
	lpTitle         *uint16
	dwX             uint32
	dwY             uint32
	dwXSize         uint32
	dwYSize         uint32
	dwXCountChars   uint32
	dwYCountChars   uint32
	dwFillAttribute uint32
	dwFlags         uint32
	wShowWindow     uint16
	cbReserved2     uint16
	_               [4]byte
	lpReserved2     *byte
	hStdInput       uintptr
	hStdOutput      uintptr
	hStdError       uintptr
}

// processInformation ist das Win32 PROCESS_INFORMATION.
type processInformation struct {
	hProcess    uintptr
	hThread     uintptr
	dwProcessId uint32
	_           [4]byte
}

// securityAttributes ist das Win32 SECURITY_ATTRIBUTES; nur der
// Inherit-Flag wird benoetigt (Log-Handle fuer das Kind).
type securityAttributes struct {
	length             uint32
	_                  [4]byte
	securityDescriptor uintptr
	inheritHandle      int32
	_                  [4]byte
}

// jobObjectBasicLimitInformation = JOBOBJECT_BASIC_LIMIT_INFORMATION.
// Windows-Layout x64 (64 Bytes): zwei LONGLONG, DWORD LimitFlags, dann
// SIZE_T MinimumWorkingSetSize + MaximumWorkingSetSize, DWORD
// ActiveProcessLimit, ULONG_PTR Affinity, DWORD PriorityClass,
// DWORD SchedulingClass. (Zwei fruehere Defekte: Polsterung+uintptr
// statt Working-Set-Feldern = 56/40 B; SetInformationJobObject
// antwortete ERROR_BAD_LENGTH — die Laenge muss exakt zum Kernel
// passen, bewiesen mit x/sys-Probe auf echter Maschine: 144 B ok.)
type jobObjectBasicLimitInformation struct {
	perProcessUserTimeLimit int64
	perJobUserTimeLimit     int64
	limitFlags              uint32
	minimumWorkingSetSize   uintptr
	maximumWorkingSetSize   uintptr
	activeProcessLimit      uint32
	affinity                uintptr
	priorityClass           uint32
	schedulingClass         uint32
}

type jobObjectExtendedLimitInformation struct {
	basic                 jobObjectBasicLimitInformation
	ioInfo                [6]uint64
	processMemoryLimit    uintptr
	jobMemoryLimit        uintptr
	peakProcessMemoryUsed uintptr
	peakJobMemoryUsed     uintptr
}

// jobRun haelt die Handles und Metadaten eines laufenden Jobs.
type jobRun struct {
	pid        uint32
	hJob       uintptr
	hProcess   uintptr
	timeoutSec int
	graceSec   int
}

// JobObject ist das Windows-Backend des supervisor.Backend-Interfaces.
type JobObject struct {
	mu       sync.Mutex
	runs     map[string]*jobRun
	statuses map[string]CleanupStatus // geteilter Cancel/Cleanup-Beweis
}

// NewJobObject erzeugt das Backend.
func NewJobObject() *JobObject {
	return &JobObject{
		runs:     make(map[string]*jobRun),
		statuses: make(map[string]CleanupStatus),
	}
}

func (j *JobObject) Name() string { return "jobobject" }

// Available: Job Objects gibt es auf jedem Windows. Der Grundtext
// traegt die verified-Grenze (root-pid-Liste, keine
// cgroup2-Vollzaehligkeit) — er erscheint im Startbanner und /health.
func (j *JobObject) Available() (bool, string) {
	return true, "Windows Job Object vorhanden (Kill-on-Close; verified = root-pid-Liste, keine cgroup2-Vollzaehligkeit)"
}

// envBlock baut den UTF-16-Umgebungsblock (K=V\0...\0\0); nil bei
// env == nil heisst "Umgebung erben".
func envBlock(env []string) (*uint16, error) {
	if env == nil {
		return nil, nil
	}
	var b strings.Builder
	for _, kv := range env {
		b.WriteString(kv)
		b.WriteByte(0)
	}
	b.WriteByte(0)
	u, err := syscall.UTF16FromString(b.String())
	if err != nil {
		return nil, err
	}
	return &u[0], nil
}

// createInheritableLogFileoeffnet die Log-Datei mit geerbtem Handle
// (Append). chmod 0600 gibt es auf Windows nicht — best effort ueber
// Benutzer-Standardrechte, die Doku nennt die Grenze.
func createInheritableLogFile(path string) (uintptr, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	sa := securityAttributes{
		length:        uint32(unsafe.Sizeof(securityAttributes{})),
		inheritHandle: 1,
	}
	h, _, errno := procCreateFileW.Call(
		uintptr(unsafe.Pointer(p)),
		uintptr(genericWrite|fileAppendData),
		uintptr(fileShareRead|fileShareWrite),
		uintptr(unsafe.Pointer(&sa)),
		uintptr(openAlways),
		uintptr(fileAttributeNormal),
		0,
	)
	if h == invalidHandleValue {
		return 0, fmt.Errorf("jobobject: Log-Datei %s: %w", path, errno)
	}
	return h, nil
}

// Start gebiert den Prozess suspendiert, weist ihn dem Job zu und
// weckt ihn erst dann — Containment gilt ab der ersten Instruktion.
func (j *JobObject) Start(id string, spec ExecSpec) (*Handle, error) {
	if len(spec.Argv) == 0 {
		return nil, errors.New("jobobject: argv ist leer")
	}

	jh, _, errno := procCreateJobObjectW.Call(0, 0)
	if jh == 0 {
		return nil, fmt.Errorf("jobobject: CreateJobObjectW: %w", errno)
	}
	cleanupJob := func() { procCloseHandle.Call(jh) }

	var lim jobObjectExtendedLimitInformation
	lim.basic.limitFlags = jobObjectLimitKillOnJobClose
	// cbJobInformation (4. Argument) ist Pflicht: ohne die Groesse liest
	// Windows Muell aus dem Register und antwortet ERROR_BAD_LENGTH
	// ("command length is incorrect") — Realbefund wintest .51, erster
	// echter Auftrag auf Windows, 22.12.
	r, _, errno := procSetInformationJobObject.Call(jh, jobObjectExtendedLimitInfoClass, uintptr(unsafe.Pointer(&lim)), uintptr(unsafe.Sizeof(lim)))
	if r == 0 {
		cleanupJob()
		return nil, fmt.Errorf("jobobject: SetInformationJobObject(KILL_ON_JOB_CLOSE): %w", errno)
	}

	var logH uintptr
	if spec.LogPath != "" {
		lh, err := createInheritableLogFile(spec.LogPath)
		if err != nil {
			cleanupJob()
			return nil, err
		}
		logH = lh
	}
	cleanupLog := func() {
		if logH != 0 {
			procCloseHandle.Call(logH)
		}
	}

	cmdline := strings.Join(mapSlice(spec.Argv, quoteArg), " ")
	cmdPtr, err := syscall.UTF16PtrFromString(cmdline)
	if err != nil {
		cleanupJob()
		cleanupLog()
		return nil, fmt.Errorf("jobobject: argv zu UTF-16: %w", err)
	}
	envPtr, err := envBlock(spec.Env)
	if err != nil {
		cleanupJob()
		cleanupLog()
		return nil, fmt.Errorf("jobobject: env zu UTF-16: %w", err)
	}
	var dirPtr *uint16
	if spec.Dir != "" {
		dirPtr, err = syscall.UTF16PtrFromString(spec.Dir)
		if err != nil {
			cleanupJob()
			cleanupLog()
			return nil, fmt.Errorf("jobobject: dir zu UTF-16: %w", err)
		}
	}

	var si startupInfoW
	si.cb = startupInfoWSize
	if logH != 0 {
		si.dwFlags = startfUseStdHandles
		si.hStdOutput = logH
		si.hStdError = logH
	}
	var pi processInformation

	flags := uint32(createSuspended)
	if spec.Env != nil {
		flags |= createUnicodeEnvironment
	}
	r, _, errno = procCreateProcessW.Call(
		0,
		uintptr(unsafe.Pointer(cmdPtr)),
		0, 0,
		1, // bInheritHandles — nur das Log-Handle ist als erbbar markiert
		uintptr(flags),
		uintptr(unsafe.Pointer(envPtr)),
		uintptr(unsafe.Pointer(dirPtr)),
		uintptr(unsafe.Pointer(&si)),
		uintptr(unsafe.Pointer(&pi)),
	)
	runtime.KeepAlive(cmdPtr)
	runtime.KeepAlive(envPtr)
	runtime.KeepAlive(dirPtr)
	runtime.KeepAlive(&si)
	runtime.KeepAlive(&pi)
	if r == 0 {
		cleanupJob()
		cleanupLog()
		return nil, fmt.Errorf("jobobject: CreateProcessW %q: %w", cmdline, errno)
	}

	r, _, errno = procAssignProcessToJobObject.Call(jh, pi.hProcess)
	if r == 0 {
		procTerminateJobObject.Call(jh, 1)
		procCloseHandle.Call(pi.hThread)
		procCloseHandle.Call(pi.hProcess)
		cleanupJob()
		cleanupLog()
		return nil, fmt.Errorf("jobobject: AssignProcessToJobObject: %w", errno)
	}
	r, _, errno = procResumeThread.Call(pi.hThread)
	if r == ^uintptr(0) { // (DWORD)-1 == Fehler
		procTerminateJobObject.Call(jh, 1)
		procCloseHandle.Call(pi.hThread)
		procCloseHandle.Call(pi.hProcess)
		cleanupJob()
		cleanupLog()
		return nil, fmt.Errorf("jobobject: ResumeThread: %w", errno)
	}
	procCloseHandle.Call(pi.hThread) // Thread-Handle nicht noetig

	run := &jobRun{
		pid:        pi.dwProcessId,
		hJob:       jh,
		hProcess:   pi.hProcess,
		timeoutSec: spec.TimeoutSec,
		graceSec:   spec.GraceSec,
	}
	j.mu.Lock()
	j.runs[id] = run
	j.mu.Unlock()

	return &Handle{
		ExecID:  id,
		Backend: "jobobject",
		PGID:    int(pi.dwProcessId), // Root-PID (Auskunft; kein PGID im POSIX-Sinn)
		// CgroupPath bleibt leer, StartTicks ungenutzt.
	}, nil
}

// Wait blockiert bis Job-Ende oder Timeout. Timeout: Terminate mit
// exitCodeTimeout, Exit != 0, err == nil (Konvention wie Linux).
func (j *JobObject) Wait(h *Handle) (int, error) {
	j.mu.Lock()
	run, ok := j.runs[h.ExecID]
	j.mu.Unlock()
	if !ok {
		return -1, fmt.Errorf("jobobject: Wait: kein Lauf fuer ExecID %s", h.ExecID)
	}

	ms := uintptr(waitINFINITE)
	if run.timeoutSec > 0 {
		ms = uintptr(run.timeoutSec) * 1000
	}
	w, _, errno := procWaitForSingleObject.Call(run.hProcess, ms)
	if w == waitTimeout {
		// Zwischen Timer und Terminate regulaer beendet? Nochmal
		// nicht-blockierend nachschauen.
		if w2, _, _ := procWaitForSingleObject.Call(run.hProcess, 0); w2 != waitObject0 {
			if rt, _, errno := procTerminateJobObject.Call(run.hJob, exitCodeTimeout); rt == 0 {
				return -1, fmt.Errorf("jobobject: Timeout-Terminate: %w", errno)
			}
			procWaitForSingleObject.Call(run.hProcess, waitINFINITE)
		}
	} else if w != waitObject0 {
		return -1, fmt.Errorf("jobobject: WaitForSingleObject: wait=%d errno=%w", w, errno)
	}

	var code uint32
	if r, _, errno := procGetExitCodeProcess.Call(run.hProcess, uintptr(unsafe.Pointer(&code))); r == 0 {
		return -1, fmt.Errorf("jobobject: GetExitCodeProcess: %w", errno)
	}
	return int(code), nil
}

// Cancel toetet den ganzen Job und beweist ueber Handle-Close plus
// Root-Poll (grace_sec). Ergebnis wird je ExecID geteilt (wie
// finishKill auf Linux): der zweite Aufrufer erbt den Beweis.
func (j *JobObject) Cancel(h *Handle) CleanupStatus {
	return j.finishKill(h, exitCodeCancel)
}

// Cleanup nach normalem Ende: Handles schliessen und nachweisen, dass
// nichts ueberlebt. Ohne vorherigen Cancel ist der Root tot (Wait war
// durch) — der Close ist dann Formsache, der Beweis zaehlt trotzdem.
func (j *JobObject) Cleanup(h *Handle) CleanupStatus {
	return j.finishKill(h, 0)
}

func (j *JobObject) finishKill(h *Handle, terminateCode uint32) CleanupStatus {
	j.mu.Lock()
	if st, ok := j.statuses[h.ExecID]; ok {
		j.mu.Unlock()
		return st
	}
	run, ok := j.runs[h.ExecID]
	j.mu.Unlock()
	if !ok {
		log.Printf("jobobject: finishKill: kein Lauf fuer ExecID %s — kein Beweis moeglich", h.ExecID)
		return Failed
	}

	grace := run.graceSec
	if grace <= 0 {
		grace = 10
	}

	handleClosed := true
	if terminateCode != 0 {
		if r, _, errno := procTerminateJobObject.Call(run.hJob, uintptr(terminateCode)); r == 0 {
			log.Printf("jobobject: TerminateJobObject ExecID %s: %v", h.ExecID, errno)
		}
	}
	if r, _, errno := procCloseHandle.Call(run.hJob); r == 0 {
		// Close fehlgeschlagen: Containment-Beweis lueckenhaft.
		log.Printf("jobobject: CloseHandle(Job) ExecID %s: %v", h.ExecID, errno)
		handleClosed = false
	}

	// Root-Poll: erst der eigene (offene) Prozess-Handle — der
	// zuverlaessigste Weg, weil die PID solange nicht wiederverwertet
	// wird. Ist er schon geschlossen, hilft OpenProcess als
	// Naechste-Ebene.
	alive := j.rootAlive(run)
	deadline := time.Now().Add(time.Duration(grace) * time.Second)
	for alive && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		alive = j.rootAlive(run)
	}

	procCloseHandle.Call(run.hProcess)
	run.hProcess = 0
	j.mu.Lock()
	delete(j.runs, h.ExecID)
	st := cleanupStatus(int(run.pid), handleClosed, alive)
	j.statuses[h.ExecID] = st
	j.mu.Unlock()
	return st
}

// rootAlive prueft die Root-PID.
func (j *JobObject) rootAlive(run *jobRun) bool {
	if run.hProcess != 0 {
		w, _, _ := procWaitForSingleObject.Call(run.hProcess, 0)
		return w == waitTimeout
	}
	h, _, _ := procOpenProcess.Call(processQueryLimitedInformation, 0, uintptr(run.pid))
	if h == 0 {
		return false
	}
	defer procCloseHandle.Call(h)
	w, _, _ := procWaitForSingleObject.Call(h, 0)
	return w == waitTimeout
}
