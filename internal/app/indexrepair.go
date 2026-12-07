package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// indexDirtyMarker (under the data directory, next to the gitignored index)
// records that the search projection may miss records: a write could not
// update it, or a sync pulled records written elsewhere. The next search
// reindexes and a successful Reindex removes the marker.
const indexDirtyMarker = "index/dirty"

// indexRepairWait bounds how long a caller that must report a completed
// refresh (sync after a pull, an explicit brain index) waits for a repair
// another process is running. A search never waits. It is a variable only so
// tests can shorten it.
var indexRepairWait = 2 * time.Minute

// indexRepairPollMin and indexRepairPollMax pace the bounded wait.
const (
	indexRepairPollMin = 50 * time.Millisecond
	indexRepairPollMax = time.Second
)

// errIndexRepairBusy reports that another process holds the repair lock.
var errIndexRepairBusy = errors.New("an index refresh is already running for this data directory")

// IndexRefreshNotice is the search notice shown while another process
// refreshes the index: the answer comes from the projection as it was.
const IndexRefreshNotice = "the search index is being refreshed by another process; results may miss the newest records"

// indexRepairLocker is the optional store capability that serializes index
// repairs across processes. TryLockIndexRepair never waits: acquired is false,
// without an error, while a live process holds the lock.
type indexRepairLocker interface {
	TryLockIndexRepair(ctx context.Context) (release func(), acquired bool, err error)
}

func (a *App) indexDirtyPath() string {
	if a.cfg.DataDir == "" || a.deps.Index == nil {
		return ""
	}
	return filepath.Join(a.cfg.DataDir, filepath.FromSlash(indexDirtyMarker))
}

// markIndexDirty is best effort: the marker only speeds up recovery; doctor
// and `brain index` still repair the index without it. The content is a
// nanosecond timestamp, so a marker rewritten during a reindex differs from
// the one the reindex saw at its start.
func (a *App) markIndexDirty() {
	path := a.indexDirtyPath()
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	_ = os.WriteFile(path, []byte(time.Now().UTC().Format(time.RFC3339Nano)+"\n"), 0o644)
}

func (a *App) indexDirty() bool {
	path := a.indexDirtyPath()
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

// indexDirtySnapshot is the marker as one reindex saw it at its start.
type indexDirtySnapshot struct {
	present bool
	content []byte
	modTime time.Time
}

func (a *App) readIndexDirty() indexDirtySnapshot {
	path := a.indexDirtyPath()
	if path == "" {
		return indexDirtySnapshot{}
	}
	info, err := os.Stat(path)
	if err != nil {
		return indexDirtySnapshot{}
	}
	content, err := os.ReadFile(path)
	if err != nil {
		// Unreadable but present: keep it, a later run retries.
		return indexDirtySnapshot{present: true, modTime: time.Time{}}
	}
	return indexDirtySnapshot{present: true, content: content, modTime: info.ModTime()}
}

// clearIndexDirtyIfUnchanged removes the marker after a completed reindex,
// unless it was created or rewritten while the reindex ran: such a marker
// names a write the run may have listed before it happened, so it must
// survive for the next repair.
func (a *App) clearIndexDirtyIfUnchanged(start indexDirtySnapshot) {
	current := a.readIndexDirty()
	if !current.present {
		return
	}
	if !start.present || !bytes.Equal(current.content, start.content) || !current.modTime.Equal(start.modTime) {
		return
	}
	if path := a.indexDirtyPath(); path != "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return
		}
	}
}

// lockIndexRepair takes the repair lock, waiting at most wait for a live
// holder. It returns errIndexRepairBusy when the holder kept it. A store
// without the capability needs no lock.
func (a *App) lockIndexRepair(ctx context.Context, wait time.Duration) (func(), error) {
	locker, ok := a.deps.Store.(indexRepairLocker)
	if !ok {
		return func() {}, nil
	}
	deadline := time.Now().Add(wait)
	poll := indexRepairPollMin
	for {
		release, acquired, err := locker.TryLockIndexRepair(ctx)
		if err != nil {
			return nil, err
		}
		if acquired {
			return release, nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, errIndexRepairBusy
		}
		timer := time.NewTimer(min(poll, remaining))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		poll = min(poll*2, indexRepairPollMax)
	}
}

// repairIndexIfDirty reindexes when the marker is set, as the only repair on
// this data directory. With wait zero (a search) it returns
// errIndexRepairBusy at once when another process is already repairing; with
// a wait it blocks up to that long. After taking the lock it checks the marker
// again: the repair that held the lock usually cleared it. A failed reindex
// keeps the marker so a later run retries.
func (a *App) repairIndexIfDirty(ctx context.Context, wait time.Duration) error {
	if !a.indexDirty() {
		return nil
	}
	release, err := a.lockIndexRepair(ctx, wait)
	if err != nil {
		return err
	}
	defer release()
	if !a.indexDirty() {
		return nil
	}
	_, err = a.reindexLocked(ctx, IndexOptions{})
	return err
}
