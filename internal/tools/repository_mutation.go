package tools

import (
	"context"
	"strings"
)

type repositoryMutation struct {
	held  chan struct{}
	users int
}

// Keep duplicate checks and writes together for one repository. Other repositories
// and cancelled or expired calls must not wait behind those API requests.
func (t *tools) lockRepositoryMutation(ctx context.Context, repo string) (func(), error) {
	key := strings.ToLower(repo)
	t.mu.Lock()
	if t.repoMutations == nil {
		t.repoMutations = make(map[string]*repositoryMutation)
	}
	entry := t.repoMutations[key]
	if entry == nil {
		entry = &repositoryMutation{held: make(chan struct{}, 1)}
		t.repoMutations[key] = entry
	}
	entry.users++
	t.mu.Unlock()

	done := func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		entry.users--
		if entry.users == 0 {
			delete(t.repoMutations, key)
		}
	}
	select {
	case entry.held <- struct{}{}:
		unlock := func() {
			<-entry.held
			done()
		}
		if err := ctx.Err(); err != nil {
			unlock()
			return nil, err
		}
		return unlock, nil
	case <-ctx.Done():
		done()
		return nil, ctx.Err()
	}
}
