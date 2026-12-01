package core

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/IZZY-Agency/sitboard/internal/model"
	"github.com/IZZY-Agency/sitboard/internal/source"
)

// slowRepos holds every lookup until released and counts how many run at
// once, and how many wait for a slot (b.resolveQueued).
type slowRepos struct {
	mu                    sync.Mutex
	running, most, queued int
	release               chan struct{}
	changed               chan struct{} // a nudge after every count change
}

func (s *slowRepos) count(f func()) {
	s.mu.Lock()
	f()
	s.mu.Unlock()
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

func (s *slowRepos) Probe(context.Context) source.Status { return source.Status{Kind: source.KindGit} }
func (s *slowRepos) Resolve(_ context.Context, folder string) (model.Repo, error) {
	s.count(func() { s.running++; s.most = max(s.most, s.running) })
	<-s.release
	s.count(func() { s.running-- })
	return model.Repo{Root: folder, MainRoot: folder}, nil
}

// A start that brings many sessions in many folders runs at most maxResolves
// git lookups at once.
func TestGitLookupsAreCapped(t *testing.T) {
	const n = 40
	repos := &slowRepos{release: make(chan struct{}), changed: make(chan struct{}, 1)}
	clock := &fakeClock{t: tNow}
	b := newBoard(t, Options{Repos: repos, Now: clock.Now, StaleAfter: 20 * time.Minute})
	b.resolveQueued = func() { repos.count(func() { repos.queued++ }) }
	for i := range n {
		s := session(fmt.Sprintf("s%d", i), model.StatusFinished, tNow)
		s.Folder = fmt.Sprintf("%s/f%d", alpha, i)
		b.Apply(s) // not applySync: that waits for the lookups held here
	}
	// Every lookup either runs (held in Resolve) or found every slot taken
	// and waits for one; none is let go before the count is read.
	deadline := time.After(10 * time.Second)
	for {
		repos.mu.Lock()
		arrived := repos.running + repos.queued
		repos.mu.Unlock()
		if arrived == n {
			break
		}
		select {
		case <-repos.changed:
		case <-deadline:
			t.Fatalf("only %d of %d lookups ran or waited for a slot", arrived, n)
		}
	}
	repos.mu.Lock()
	most := repos.most
	repos.mu.Unlock()
	close(repos.release)
	b.resolving.Wait()
	if most != maxResolves {
		t.Fatalf("%d lookups at once, want %d", most, maxResolves)
	}
}
