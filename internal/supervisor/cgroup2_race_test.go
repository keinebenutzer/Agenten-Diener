//go:build linux

package supervisor

import (
	"fmt"
	"sync"
	"testing"
)

// TestStatusesRaceReaperVsFinishKill: Regressionstest fuer die
// statuses-Map-Invariante. Vor der Reparatur hat die
// Reaper-Goroutine `delete(b.statuses, old)` unter b.mu ausgefuehrt,
// waehrend finishKill unter killMu gelesen/schrieben hat — zwei
// verschiedene Mutexe auf derselben Map => das Race-Detector kann
// den Prozess fatal abbrechen ("concurrent map read and map write").
//
// Abdeckung ehrlich benannt: Der Test ohne echtes cgroup uebt den
// ECHTEN Evict-Pfad der Reaper-Goroutine (publishResult, der aus der
// Goroutine in Start heraus aufgerufen wird) gegen den ECHTEN
// statuses-Zugriff von finishKill (Pfad existiert nicht =>
// killAndVerify laeuft bis zum os.Stat-Fruhabbruch und schreibt
// Unverified in die Map). Der volle Kill-Pfad auf eine echte
// Job-Cgroup wird hier NICHT durchlaufen; die Map-Invariante (nur
// killMu beruehrt b.statuses) wird aber genau an der Konkurrenzstelle
// Reaper-Evict-vs-Cancel belastet.
func TestStatusesRaceReaperVsFinishKill(t *testing.T) {
	b := NewCgroup2("/diener-nur-platzhalter").(*cgroup2Backend)

	// Ergebnis-Cache fuellen: publishResult evictet ab
	// resultCacheSize+1 das aelteste Ergebnis inkl. statuses-Eintrag.
	for i := 0; i < resultCacheSize; i++ {
		id := fmt.Sprintf("alt-%d", i)
		b.results[id] = runResult{}
		b.statuses[id] = Verified
		b.order = append(b.order, id)
	}

	const rounds = 500
	var wg sync.WaitGroup
	wg.Add(2)

	// Reaper-Seite: derselbe Code, den die Goroutine in Start nach
	// cmd.Wait() ausfuehrt.
	go func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			r := &run{done: make(chan struct{})}
			b.publishResult(r, fmt.Sprintf("neu-%d", i), runResult{})
			<-r.done
		}
	}()

	// Cancel-Seite: finishKill greift unter killMu auf statuses zu.
	go func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			if st := b.finishKill(fmt.Sprintf("kill-%d", i), "/cgroup/gibts/nicht", 0); st != Unverified {
				t.Errorf("finishKill(%d) = %q, erwartet Unverified (Pfad existiert nicht)", i, st)
			}
		}
	}()

	wg.Wait()
}
