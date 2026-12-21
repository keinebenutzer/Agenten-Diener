package caps

import (
	"errors"
	"os"
	"path/filepath"
	"sync"

	"agenten-diener/internal/supervisor"
)

// fakeBackend ist ein testbestimmtes supervisor.Backend: Exit-Code,
// Wait-Fehler und Cleanup-Status werden vorgegeben, der letzte
// ExecSpec wird aufgezeichnet.
type fakeBackend struct {
	mu         sync.Mutex
	lastID     string
	lastSpec   supervisor.ExecSpec
	exitCode   int
	waitErr    error
	cleanup    supervisor.CleanupStatus
	startErr   error
	cleanupN   int
	cancelled  int
	logContent string // wenn gesetzt: wird bei Start nach spec.LogPath geschrieben
}

func (f *fakeBackend) Name() string { return "fake" }

func (f *fakeBackend) Available() (bool, string) { return true, "" }

func (f *fakeBackend) Start(id string, spec supervisor.ExecSpec) (*supervisor.Handle, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return nil, f.startErr
	}
	if id == "" {
		return nil, errors.New("fake: leere ExecID")
	}
	f.lastID = id
	f.lastSpec = spec
	if f.logContent != "" && spec.LogPath != "" {
		_ = os.MkdirAll(filepath.Dir(spec.LogPath), 0o755)
		_ = os.WriteFile(spec.LogPath, []byte(f.logContent), 0o600)
	}
	return &supervisor.Handle{ExecID: id, Backend: "fake", PGID: 4242}, nil
}

func (f *fakeBackend) Wait(h *supervisor.Handle) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.exitCode, f.waitErr
}

func (f *fakeBackend) Cancel(h *supervisor.Handle) supervisor.CleanupStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelled++
	return f.cleanup
}

func (f *fakeBackend) Cleanup(h *supervisor.Handle) supervisor.CleanupStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleanupN++
	return f.cleanup
}

func (f *fakeBackend) spec() supervisor.ExecSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastSpec
}

func (f *fakeBackend) id() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastID
}
