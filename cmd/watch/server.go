package watch

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LegacyCodeHQ/clarity/cmd/watch/protocol"
	"github.com/LegacyCodeHQ/clarity/cmd/watch/store"
	"github.com/LegacyCodeHQ/clarity/vcs"
	"github.com/LegacyCodeHQ/clarity/vcs/git"
	"github.com/google/uuid"
)

const maxSnapshots = 250

const watchPageTitleSuffix = "clarity watch"

// worktreeState holds the per-worktree snapshot history and archived cycles.
type worktreeState struct {
	// update serializes snapshot writes and session closure for this worktree.
	// Take it before broker.mu, and release broker.mu before doing SQLite I/O.
	update         chan struct{}
	history        []protocol.GraphSnapshot
	archivedCycles []protocol.SnapshotCollection
	hasState       bool
	// observedHEAD survives a watcher restart for this worktree. broker.mu protects it.
	observedHEAD git.HEADState
	// sessionStarted records whether this worktree's first snapshot (the
	// watcher-attach state) has already been emitted. Set once and never reset,
	// so the session-start marker doesn't reappear after commit/archive cycles.
	sessionStarted bool
	// dbSessionID and dbSnapshotPos track the current persisted session and
	// are protected by update. The first snapshot opens or resumes a session.
	dbSessionID   int64
	dbSnapshotPos int
	// pendingSnapshots retains live graphs in publication order until SQLite saves them.
	// It is protected by update.
	pendingSnapshots []snapshotWrite
	// resumeNextPosition is the next stored position at resume, or zero for
	// a session created by this broker. It is protected by update.
	resumeNextPosition int
	// priorSessionsReconciled is set after deciding whether to resume or close
	// sessions carried over from an earlier run. It is protected by update.
	priorSessionsReconciled bool
}

type snapshotWrite struct {
	graph     protocol.GraphSnapshot
	path      string
	format    string
	head      git.HEADState
	evidence  store.CommitEvidence
	openFresh bool
}

func (s *worktreeState) finishUpdate() {
	<-s.update
}

// broker manages SSE client connections and broadcasts graph snapshots.
// It maintains independent snapshot history per registered worktree (`worktreeID`)
// while aggregating them into a single flat SSE payload.
type broker struct {
	mu             sync.Mutex
	streamID       string
	clients        map[chan protocol.GraphStreamPayload]struct{}
	worktrees      []protocol.WorktreeDescriptor
	worktreeIndex  map[string]int
	worktreeStates map[string]*worktreeState
	nextID         int64
	nextCycleID    int64

	sessionListRevision uint64
	// format is the session-global render format ("dot" or "mermaid") echoed to
	// clients so the viewer knows how to render each snapshot's DOT payload. An
	// empty value is treated as "dot".
	format string
	// dbStore, projectID, and runID enable persisting worktree lifecycle
	// events (see enablePersistence). dbStore is nil by default, which
	// makes every persistence call in this file a no-op — existing tests
	// constructing a broker with newBroker() are unaffected.
	dbStore   *sql.DB
	projectID string
	// runID is this process's watch_runs row (see store.OpenRun), stamped
	// onto every session this broker opens fresh (never onto one it
	// resumes — see store.OpenOrResumeSession).
	runID int64
}

func newBroker() *broker {
	return &broker{
		streamID:       uuid.NewString(),
		clients:        make(map[chan protocol.GraphStreamPayload]struct{}),
		worktreeIndex:  make(map[string]int),
		worktreeStates: make(map[string]*worktreeState),
	}
}

// enablePersistence turns on shadow-writing worktree lifecycle events
// (registration, disposal, hiding) and sessions to db, under projectID and
// this process's watch_runs row runID (see store.OpenRun). It must be
// called before any worktree is registered. Persistence failures are
// logged, never fatal — clarity watch's live behavior does not depend on
// the database.
func (b *broker) enablePersistence(db *sql.DB, projectID string, runID int64) {
	b.dbStore = db
	b.projectID = projectID
	b.runID = runID
}

func (b *broker) subscribe() chan protocol.GraphStreamPayload {
	ch := make(chan protocol.GraphStreamPayload, 1)
	b.mu.Lock()
	b.clients[ch] = struct{}{}
	payload, ok := b.currentPayloadLocked()
	if ok {
		ch <- payload
	}
	b.mu.Unlock()
	return ch
}

func (b *broker) unsubscribe(ch chan protocol.GraphStreamPayload) {
	b.mu.Lock()
	delete(b.clients, ch)
	close(ch)
	b.mu.Unlock()
}

// registerWorktree adds a worktree to the broker's tab set. If `desc.ID`
// already exists, the descriptor is updated in place (path/label/kind
// may change on git operations like `worktree move`).
func (b *broker) registerWorktree(desc protocol.WorktreeDescriptor) {
	b.mu.Lock()
	if idx, ok := b.worktreeIndex[desc.ID]; ok {
		// The change count is owned by the watcher (see setChangedFiles), not
		// by whoever re-registers the path/label, so it survives the update.
		desc.ChangedFiles = b.worktrees[idx].ChangedFiles
		b.worktrees[idx] = desc
	} else {
		b.worktreeIndex[desc.ID] = len(b.worktrees)
		b.worktrees = append(b.worktrees, desc)
		b.worktreeStates[desc.ID] = &worktreeState{update: make(chan struct{}, 1)}
	}
	b.broadcastLocked()
	dbStore, projectID := b.dbStore, b.projectID
	b.mu.Unlock()

	if dbStore != nil {
		if err := store.RegisterWorktree(dbStore, desc.ID, projectID, desc.Path, desc.Kind, desc.Label); err != nil {
			fmt.Fprintf(os.Stderr, "persist worktree %s: %v\n", desc.ID, err)
		}
	}
}

func (b *broker) worktreeHEAD(worktreeID string) git.HEADState {
	b.mu.Lock()
	defer b.mu.Unlock()
	if s := b.worktreeStates[worktreeID]; s != nil {
		return s.observedHEAD
	}
	return git.HEADState{}
}

func (b *broker) observeWorktreeHEAD(worktreeID, path string, previous, head git.HEADState) error {
	if previous == head {
		return nil
	}
	// Switching checkouts can carry uncommitted edits across refs. Only a
	// change to the same ref can end the working set with a commit.
	if previous.Commit != "" && previous.Ref == head.Ref {
		commits, err := git.GetCommitHistory(path, previous.Commit, head.Commit)
		if err != nil {
			return err
		}
		b.archiveWorkingSetWithCommitHistory(worktreeID, commits)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if s := b.worktreeStates[worktreeID]; s != nil {
		s.observedHEAD = head
	}
	return nil
}

// setChangedFiles records how many uncommitted files a worktree has and
// broadcasts the new tab set when the number actually changed.
func (b *broker) setChangedFiles(worktreeID string, count int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	idx, ok := b.worktreeIndex[worktreeID]
	if !ok || b.worktrees[idx].ChangedFiles == count {
		return
	}
	b.worktrees[idx].ChangedFiles = count
	b.broadcastLocked()
}

// unregisterWorktree removes a worktree and its snapshot history outright.
// Used on shutdown; the live `git worktree remove` path goes through
// markWorktreeFinished instead so the tab lingers as a closable record.
func (b *broker) unregisterWorktree(worktreeID string) {
	b.mu.Lock()
	if idx, ok := b.worktreeIndex[worktreeID]; ok {
		b.unregisterWorktreeLocked(idx, worktreeID)
		b.broadcastLocked()
	}
	b.mu.Unlock()
}

// unregisterWorktreeLocked drops a worktree from the tab set and deletes its
// state. The caller must hold b.mu and is responsible for broadcasting.
func (b *broker) unregisterWorktreeLocked(idx int, worktreeID string) {
	b.worktrees = append(b.worktrees[:idx], b.worktrees[idx+1:]...)
	delete(b.worktreeIndex, worktreeID)
	delete(b.worktreeStates, worktreeID)
	for id, i := range b.worktreeIndex {
		if i > idx {
			b.worktreeIndex[id] = i - 1
		}
	}
}

// markWorktreeFinished flips a worktree to inactive when its git working
// tree is removed. The tab and its snapshot history are KEPT so the user can
// still browse the frozen final state; the UI surfaces a close affordance
// and the teardown completes via closeWorktree.
func (b *broker) markWorktreeFinished(worktreeID string) {
	s, idx, prefix := b.lockWorktreeArchive(worktreeID)
	if s == nil {
		return
	}
	defer s.finishUpdate()
	dbSessionID, hadHistory := b.archiveWorkingSetLocked(worktreeID, s, nil, prefix)
	b.worktrees[idx].Active = false
	b.broadcastLocked()
	dbStore := b.dbStore
	b.mu.Unlock()

	if dbStore == nil {
		return
	}

	if err := store.MarkWorktreeDisposed(dbStore, worktreeID); err != nil {
		fmt.Fprintf(os.Stderr, "persist worktree %s disposed: %v\n", worktreeID, err)
	}
	// A session can still have been open (uncommitted snapshots in flight)
	// when the worktree disappeared — distinct from the user reverting
	// while still watching, hence its own closed_reason.
	if hadHistory && dbSessionID != 0 {
		if err := store.CloseSessionWorktreeRemoved(dbStore, dbSessionID); err != nil {
			fmt.Fprintf(os.Stderr, "persist session close (worktree_removed) for %s: %v\n", worktreeID, err)
		} else {
			b.invalidateSessionList()
		}
	}
}

// closeOutcome reports how a closeWorktree request resolved, letting the
// HTTP layer map it to a status code without leaking transport concerns into
// the broker.
type closeOutcome int

const (
	closeOK closeOutcome = iota
	closeNotFound
	closeActive
)

// closeWorktree tears down a finished tab at the user's request. Active
// worktrees are pinned: they cannot be closed while still being watched.
func (b *broker) closeWorktree(worktreeID string) closeOutcome {
	b.mu.Lock()
	idx, ok := b.worktreeIndex[worktreeID]
	if !ok {
		b.mu.Unlock()
		return closeNotFound
	}
	if b.worktrees[idx].Active {
		b.mu.Unlock()
		return closeActive
	}
	b.unregisterWorktreeLocked(idx, worktreeID)
	dbStore := b.dbStore
	if dbStore != nil {
		b.sessionListRevision++
	}
	b.broadcastLocked()
	b.mu.Unlock()

	if dbStore != nil {
		if err := store.MarkWorktreeHidden(dbStore, worktreeID); err != nil {
			fmt.Fprintf(os.Stderr, "persist worktree %s hidden: %v\n", worktreeID, err)
		}
	}
	return closeOK
}

// lockActiveWorktreeUpdate returns the active state and tab index with both
// its update slot and b.mu held, or nil with neither held. Recheck the tab after
// waiting for SQLite work so an old update cannot use a removed state.
func (b *broker) lockActiveWorktreeUpdate(worktreeID string) (*worktreeState, int) {
	b.mu.Lock()
	s := b.worktreeStates[worktreeID]
	b.mu.Unlock()
	if s == nil {
		return nil, 0
	}

	s.update <- struct{}{}
	b.mu.Lock()
	idx, ok := b.worktreeIndex[worktreeID]
	if !ok || !b.worktrees[idx].Active || b.worktreeStates[worktreeID] != s {
		b.mu.Unlock()
		s.finishUpdate()
		return nil, 0
	}
	return s, idx
}

func (b *broker) publish(worktreeID, dot string) {
	b.publishWithCommitEvidence(worktreeID, "", dot, store.CommitEvidence{})
}

func (b *broker) publishWithCommitEvidence(worktreeID, path, dot string, evidence store.CommitEvidence) {
	s, _ := b.lockActiveWorktreeUpdate(worktreeID)
	if s == nil {
		return
	}
	defer s.finishUpdate()
	dbStore, runID := b.dbStore, b.runID
	if len(s.history) == 0 || s.history[len(s.history)-1].DOT != dot {
		b.nextID++
		graph := protocol.GraphSnapshot{
			ID:           b.nextID,
			WorktreeID:   worktreeID,
			Timestamp:    time.Now().UTC(),
			DOT:          dot,
			SessionStart: !s.sessionStarted,
		}
		s.sessionStarted = true
		s.history = append(s.history, graph)
		if len(s.history) > maxSnapshots {
			s.history = s.history[len(s.history)-maxSnapshots:]
		}
		s.hasState = true
		if dbStore != nil {
			head := s.observedHEAD
			if evidence.BaseCommit != "" {
				head = git.HEADState{Ref: evidence.Ref, Commit: evidence.BaseCommit}
			}
			s.pendingSnapshots = append(s.pendingSnapshots, snapshotWrite{
				graph: graph, path: path, format: b.format, head: head, evidence: evidence,
			})
		}
		b.broadcastLocked()
	}
	b.mu.Unlock()
	b.flushSnapshotWrites(dbStore, s, runID)
}

// flushSnapshotWrites retries only persistence. The update slot is held and b.mu
// is released so subscribers can continue reading while SQLite is busy.
func (b *broker) flushSnapshotWrites(dbStore *sql.DB, s *worktreeState, runID int64) {
	for len(s.pendingSnapshots) > 0 {
		if !b.persistSnapshot(dbStore, s, runID, &s.pendingSnapshots[0]) {
			return
		}
		s.pendingSnapshots[0] = snapshotWrite{}
		s.pendingSnapshots = s.pendingSnapshots[1:]
	}
	s.pendingSnapshots = nil
}

// persistSnapshot reports whether the pending snapshot is already durable or
// was written successfully. Its position is consumed only by a successful write.
func (b *broker) persistSnapshot(dbStore *sql.DB, s *worktreeState, runID int64, write *snapshotWrite) bool {
	graph := write.graph
	if s.dbSessionID == 0 {
		if !write.openFresh && write.path != "" && !s.priorSessionsReconciled {
			recovered, err := recoverOfflineCommit(dbStore, graph.WorktreeID, write.path, runID, write.head)
			if err != nil {
				fmt.Fprintf(os.Stderr, "reconcile prior session for %s: %v\n", graph.WorktreeID, err)
				return false
			}
			if recovered {
				defer b.invalidateSessionList()
				// A verified commit separates sessions even when their graphs match.
				write.openFresh = true
			}
		}
		var opened store.SessionOpenResult
		var err error
		if write.openFresh {
			opened.SessionID, err = store.OpenSession(dbStore, graph.WorktreeID, runID)
		} else {
			opened, err = store.OpenOrResumeSession(dbStore, graph.WorktreeID, graph.DOT, runID)
			if opened.ClosedStale {
				defer b.invalidateSessionList()
				write.openFresh = true
			}
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "open persisted session for %s: %v\n", graph.WorktreeID, err)
			return false
		}
		s.dbSessionID = opened.SessionID
		s.dbSnapshotPos = opened.NextPosition
		s.priorSessionsReconciled = true
		if opened.Resumed {
			s.resumeNextPosition = opened.NextPosition
			return true
		}
	}

	format := write.format
	if format == "" {
		format = "dot"
	}
	kind := "incremental"
	if graph.SessionStart {
		kind = "baseline"
	}
	if err := store.AppendSnapshotWithEvidence(dbStore, s.dbSessionID, s.dbSnapshotPos, graph.DOT, format, kind, graph.Timestamp, write.evidence); err != nil {
		fmt.Fprintf(os.Stderr, "persist snapshot for %s: %v\n", graph.WorktreeID, err)
		return false
	}
	s.dbSnapshotPos++
	return true
}

func (b *broker) archiveWorkingSet(worktreeID string) {
	s, _, prefix := b.lockWorktreeArchive(worktreeID)
	if s == nil {
		return
	}
	defer s.finishUpdate()
	b.archiveWorkingSetLocked(worktreeID, s, nil, prefix)
	b.broadcastLocked()
	b.mu.Unlock()
}

// archiveWorkingSetWithCommitHistory closes the current session on a real
// commit. A HEAD change with no reachable commits (git reset --hard, amend,
// rebase discarding work) is not a new session — it's a no-op here, and the
// working set stays open so the next real commit picks it back up.
func (b *broker) archiveWorkingSetWithCommitHistory(worktreeID string, commitHistory []vcs.CommitSummary) {
	if len(commitHistory) == 0 {
		return
	}
	s, _, prefix := b.lockWorktreeArchive(worktreeID)
	if s == nil {
		return
	}
	defer s.finishUpdate()
	dbStore := b.dbStore
	dbSessionID, hadHistory := b.archiveWorkingSetLocked(worktreeID, s, commitHistory, prefix)
	b.broadcastLocked()
	b.mu.Unlock()

	if !hadHistory || dbStore == nil || dbSessionID == 0 {
		return
	}
	commits := make([]store.CommitRecord, len(commitHistory))
	for i, c := range commitHistory {
		commits[i] = store.CommitRecord{Position: i, Hash: c.Hash, Subject: c.Subject}
	}
	if err := store.CloseSessionCommitted(dbStore, dbSessionID, commits); err != nil {
		fmt.Fprintf(os.Stderr, "persist session close (committed) for %s: %v\n", worktreeID, err)
	}
}

// lockWorktreeArchive returns the active state and its saved prefix with both
// its update slot and b.mu held, or nil with neither held.
func (b *broker) lockWorktreeArchive(worktreeID string) (*worktreeState, int, []store.SnapshotRecord) {
	s, idx := b.lockActiveWorktreeUpdate(worktreeID)
	if s == nil || (len(s.pendingSnapshots) == 0 && s.resumeNextPosition == 0) {
		return s, idx, nil
	}

	dbStore, runID := b.dbStore, b.runID
	workingCount := len(s.history)
	b.mu.Unlock()
	b.flushSnapshotWrites(dbStore, s, runID)
	var prefix []store.SnapshotRecord
	if s.resumeNextPosition > 0 {
		// Include earlier runs and snapshots that rolled out of the live timeline.
		// The in-memory suffix retains its IDs for existing bookmarks.
		before := max(s.resumeNextPosition-1, s.dbSnapshotPos-workingCount)
		if before > 0 {
			var err error
			prefix, err = store.ListSessionSnapshotsBefore(dbStore, s.dbSessionID, before)
			if err != nil {
				fmt.Fprintf(os.Stderr, "read resumed watch history for %s: %v\n", worktreeID, err)
			}
		}
	}

	b.mu.Lock()
	idx, ok := b.worktreeIndex[worktreeID]
	if !ok || !b.worktrees[idx].Active || b.worktreeStates[worktreeID] != s {
		b.mu.Unlock()
		s.finishUpdate()
		return nil, 0, nil
	}
	return s, idx, prefix
}

// archiveWorkingSetLocked returns the persisted session id that was open
// (0 if none) and whether there was anything to archive. The caller holds
// the update slot and b.mu, then releases b.mu before persisting the close.
func (b *broker) archiveWorkingSetLocked(worktreeID string, s *worktreeState, commitHistory []vcs.CommitSummary, prefix []store.SnapshotRecord) (dbSessionID int64, hadHistory bool) {
	if len(s.history) > 0 {
		archivedSnapshots := make([]protocol.GraphSnapshot, 0, len(prefix)+len(s.history))
		for _, snapshot := range prefix {
			b.nextID++
			archivedSnapshots = append(archivedSnapshots, protocol.GraphSnapshot{
				ID:         b.nextID,
				WorktreeID: worktreeID,
				Timestamp:  snapshot.CreatedAt,
				DOT:        snapshot.Source,
			})
		}
		archivedSnapshots = append(archivedSnapshots, s.history...)
		b.nextCycleID++
		s.archivedCycles = append(s.archivedCycles, protocol.SnapshotCollection{
			ID:            b.nextCycleID,
			WorktreeID:    worktreeID,
			Timestamp:     time.Now().UTC(),
			Snapshots:     archivedSnapshots,
			CommitHistory: toProtocolCommitHistory(commitHistory),
			SessionID:     s.dbSessionID,
		})
		dbSessionID = s.dbSessionID
		hadHistory = true
	}

	s.history = nil
	s.pendingSnapshots = nil
	s.dbSessionID = 0
	s.dbSnapshotPos = 0
	s.resumeNextPosition = 0
	s.hasState = true
	return dbSessionID, hadHistory
}

func (b *broker) clearWorkingSet(worktreeID string) {
	s, _ := b.lockActiveWorktreeUpdate(worktreeID)
	if s == nil {
		return
	}
	defer s.finishUpdate()
	if len(s.history) == 0 && s.hasState {
		b.mu.Unlock()
		return
	}

	hadHistory := len(s.history) > 0

	s.history = nil
	s.hasState = true
	b.broadcastLocked()
	dbStore, runID := b.dbStore, b.runID
	b.mu.Unlock()

	b.flushSnapshotWrites(dbStore, s, runID)
	dbSessionID := s.dbSessionID
	s.pendingSnapshots = nil
	s.dbSessionID = 0
	s.dbSnapshotPos = 0
	s.resumeNextPosition = 0
	if hadHistory && dbStore != nil && dbSessionID != 0 {
		if err := store.CloseSessionDiscarded(dbStore, dbSessionID); err != nil {
			fmt.Fprintf(os.Stderr, "persist session close (discarded) for %s: %v\n", worktreeID, err)
		}
	}
}

func (b *broker) reconcileCleanSessions(worktreeID, path string) {
	s, _ := b.lockActiveWorktreeUpdate(worktreeID)
	if s == nil {
		return
	}
	defer s.finishUpdate()
	dbStore, runID := b.dbStore, b.runID
	b.mu.Unlock()
	if dbStore == nil || s.priorSessionsReconciled {
		return
	}

	state, err := git.GetRepositoryState(path)
	if err != nil || state.Status != "" {
		return
	}
	committed, err := recoverOfflineCommit(dbStore, worktreeID, path, runID, state.HEAD)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return
	}
	changed, err := store.ClosePreviousOpenSessions(dbStore, worktreeID, runID)
	if committed || changed {
		b.invalidateSessionList()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return
	}
	s.priorSessionsReconciled = true
}

func recoverOfflineCommit(db *sql.DB, worktreeID, path string, runID int64, head git.HEADState) (bool, error) {
	sessionID, evidence, err := store.PreviousOpenSessionEvidence(db, worktreeID, runID)
	if err != nil {
		return false, err
	}
	if evidence.Fingerprint == "" {
		return false, nil
	}
	if head.Commit == "" {
		head, err = git.GetHEADState(path)
		if err != nil {
			return false, err
		}
	}
	if head.Ref == "" || head.Ref != evidence.Ref || head.Commit == evidence.BaseCommit {
		return false, nil
	}
	fingerprint, err := git.DirectCommitChangeFingerprint(path, evidence.BaseCommit, head.Commit)
	if err != nil || fingerprint != evidence.Fingerprint {
		return false, nil
	}
	commits, err := git.GetCommitHistory(path, evidence.BaseCommit, head.Commit)
	if err != nil || len(commits) != 1 || commits[0].Hash != head.Commit {
		return false, nil
	}
	err = store.CloseSessionCommitted(db, sessionID, []store.CommitRecord{{Hash: head.Commit, Subject: commits[0].Subject}})
	return err == nil, err
}

func (b *broker) invalidateSessionList() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sessionListRevision++
	b.broadcastLocked()
}

func (b *broker) broadcastLocked() {
	payload, ok := b.currentPayloadLocked()
	if !ok {
		return
	}
	for ch := range b.clients {
		pushLatestPayload(ch, payload)
	}
}

func (b *broker) currentPayloadLocked() (protocol.GraphStreamPayload, bool) {
	anyHasState := false
	for _, s := range b.worktreeStates {
		if s.hasState {
			anyHasState = true
			break
		}
	}
	if !anyHasState && len(b.worktrees) == 0 {
		return protocol.GraphStreamPayload{}, false
	}

	worktrees := make([]protocol.WorktreeDescriptor, len(b.worktrees))
	copy(worktrees, b.worktrees)

	working := b.collectWorkingLocked()
	past := b.collectPastLocked()

	var latestWorkingID int64
	for _, snap := range working {
		if snap.ID > latestWorkingID {
			latestWorkingID = snap.ID
		}
	}
	var latestPastID int64
	for _, coll := range past {
		if coll.ID > latestPastID {
			latestPastID = coll.ID
		}
	}

	return protocol.GraphStreamPayload{
		StreamID:               b.streamID,
		SessionListRevision:    b.sessionListRevision,
		Worktrees:              worktrees,
		Format:                 b.format,
		WorkingSnapshots:       working,
		PastCollections:        past,
		LatestWorkingID:        latestWorkingID,
		LatestPastCollectionID: latestPastID,
	}, true
}

// collectWorkingLocked returns a flat, deterministic list of working
// snapshots across every worktree: outer order follows worktree registration
// order; inner order preserves per-worktree history order.
func (b *broker) collectWorkingLocked() []protocol.GraphSnapshot {
	worktreeIDs := b.orderedWorktreeIDsLocked()
	working := []protocol.GraphSnapshot{}
	for _, id := range worktreeIDs {
		s := b.worktreeStates[id]
		if s == nil {
			continue
		}
		working = append(working, s.history...)
	}
	return working
}

func (b *broker) collectPastLocked() []protocol.SnapshotCollection {
	worktreeIDs := b.orderedWorktreeIDsLocked()
	past := []protocol.SnapshotCollection{}
	for _, id := range worktreeIDs {
		s := b.worktreeStates[id]
		if s == nil {
			continue
		}
		for _, cycle := range s.archivedCycles {
			snapshots := make([]protocol.GraphSnapshot, len(cycle.Snapshots))
			copy(snapshots, cycle.Snapshots)
			past = append(past, protocol.SnapshotCollection{
				ID:            cycle.ID,
				WorktreeID:    cycle.WorktreeID,
				Timestamp:     cycle.Timestamp,
				Snapshots:     snapshots,
				CommitHistory: copyCommitHistory(cycle.CommitHistory),
				SessionID:     cycle.SessionID,
			})
		}
	}
	return past
}

func toProtocolCommitHistory(commits []vcs.CommitSummary) []protocol.CommitSummary {
	if len(commits) == 0 {
		return nil
	}
	history := make([]protocol.CommitSummary, 0, len(commits))
	for _, commit := range commits {
		history = append(history, protocol.CommitSummary{
			Hash:      commit.Hash,
			ShortHash: commit.ShortHash,
			Subject:   commit.Subject,
			Author:    commit.Author,
			Email:     commit.Email,
			Timestamp: commit.Timestamp,
		})
	}
	return history
}

func copyCommitHistory(commits []protocol.CommitSummary) []protocol.CommitSummary {
	if len(commits) == 0 {
		return nil
	}
	copied := make([]protocol.CommitSummary, len(commits))
	copy(copied, commits)
	return copied
}

// orderedWorktreeIDsLocked returns worktree IDs in registration order, then
// any orphan worktree states (registered via publish without
// registerWorktree) sorted alphabetically for determinism in tests.
func (b *broker) orderedWorktreeIDsLocked() []string {
	ids := make([]string, 0, len(b.worktreeStates))
	seen := make(map[string]bool, len(b.worktrees))
	for _, r := range b.worktrees {
		ids = append(ids, r.ID)
		seen[r.ID] = true
	}
	var orphans []string
	for id := range b.worktreeStates {
		if !seen[id] {
			orphans = append(orphans, id)
		}
	}
	sort.Strings(orphans)
	return append(ids, orphans...)
}

func pushLatestPayload(ch chan protocol.GraphStreamPayload, payload protocol.GraphStreamPayload) {
	select {
	case ch <- payload:
		return
	default:
	}

	select {
	case <-ch:
	default:
	}

	select {
	case ch <- payload:
	default:
	}
}

func newServer(b *broker, port int, worktreePath string) *http.Server {
	mux := http.NewServeMux()

	// Serve index.html with page title injection
	mux.HandleFunc(protocol.RouteIndex, handleIndex(buildWatchPageTitle(worktreePath)))

	// Serve all static assets from embedded dist directory
	distFS, err := getDistFS()
	if err != nil {
		panic(fmt.Sprintf("failed to get dist FS: %v", err))
	}
	mux.Handle("/assets/", http.FileServer(http.FS(distFS)))

	// Serve SSE endpoint (unchanged)
	mux.HandleFunc(protocol.RouteEvents, handleSSE(b))

	// Client→server: close a finished worktree tab.
	mux.HandleFunc(protocol.RouteCloseWorktree, handleCloseWorktree(b))

	// Client→server: browse persisted session history.
	mux.HandleFunc(protocol.RouteListSessions, handleListSessions(b))
	mux.HandleFunc(protocol.RouteGetSession, handleGetSession(b))

	return &http.Server{
		Addr:    fmt.Sprintf(":%d", port),
		Handler: mux,
	}
}

func buildWatchPageTitle(worktreePath string) string {
	worktreeName := strings.TrimSpace(filepath.Base(filepath.Clean(worktreePath)))
	if worktreeName == "" || worktreeName == "." || worktreeName == string(filepath.Separator) {
		return watchPageTitleSuffix
	}

	return fmt.Sprintf("%s • %s", worktreeName, watchPageTitleSuffix)
}

func handleIndex(pageTitle string) http.HandlerFunc {
	view := struct {
		PageTitle string
	}{
		PageTitle: pageTitle,
	}

	return func(w http.ResponseWriter, _ *http.Request) {
		// Read index.html from embedded dist directory
		distFS, err := getDistFS()
		if err != nil {
			http.Error(w, "failed to load assets", http.StatusInternalServerError)
			return
		}

		indexFile, err := distFS.Open("index.html")
		if err != nil {
			http.Error(w, "failed to load index.html", http.StatusInternalServerError)
			return
		}
		defer indexFile.Close()

		indexContent, err := io.ReadAll(indexFile)
		if err != nil {
			http.Error(w, "failed to read index.html", http.StatusInternalServerError)
			return
		}

		// Execute template to inject page title
		tmpl, err := template.New("index").Parse(string(indexContent))
		if err != nil {
			http.Error(w, "failed to parse template", http.StatusInternalServerError)
			return
		}

		var rendered bytes.Buffer
		if err := tmpl.Execute(&rendered, view); err != nil {
			http.Error(w, "failed to render page", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if _, err := w.Write(rendered.Bytes()); err != nil {
			http.Error(w, "failed to write response", http.StatusInternalServerError)
		}
	}
}

// handleCloseWorktree tears down a finished worktree tab. Active worktrees
// are pinned (409); unknown ids are 404. On success the broker broadcasts
// the updated tab set, so connected clients drop the tab via the normal SSE
// flow.
func handleCloseWorktree(b *broker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		worktreeID := r.PathValue("id")
		switch b.closeWorktree(worktreeID) {
		case closeOK:
			w.WriteHeader(http.StatusNoContent)
		case closeActive:
			http.Error(w, "worktree is still active", http.StatusConflict)
		case closeNotFound:
			http.Error(w, "unknown worktree", http.StatusNotFound)
		}
	}
}

// dbStoreAndProjectLocked returns the broker's persistence handle and
// project id, or ok=false when persistence is disabled for this process
// (see broker.enablePersistence) — the same "no database, no history to
// show" condition every session-history handler below reports as 404.
func (b *broker) dbStoreAndProjectLocked() (dbStore *sql.DB, projectID string, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.dbStore, b.projectID, b.dbStore != nil
}

// handleListSessions returns the metadata-only listing of every persisted
// session across the whole project this process is watching (see
// protocol.RouteListSessions) — no snapshot content, cheap enough for the
// client to fetch unconditionally on attach.
func handleListSessions(b *broker) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		dbStore, projectID, ok := b.dbStoreAndProjectLocked()
		if !ok {
			http.Error(w, "session history persistence disabled", http.StatusNotFound)
			return
		}

		summaries, err := store.ListSessions(dbStore, projectID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "list persisted sessions for project %s: %v\n", projectID, err)
			http.Error(w, "failed to list sessions", http.StatusInternalServerError)
			return
		}

		out := make([]protocol.PersistedSessionSummary, len(summaries))
		for i, s := range summaries {
			out[i] = toPersistedSessionSummary(s)
		}
		writeJSON(w, out)
	}
}

// handleGetSession fetches one persisted session's full content (snapshots
// and commits) on demand — see protocol.RouteGetSession. Only called when
// the user actually clicks into a session; handleListSessions is what gets
// fetched eagerly.
func handleGetSession(b *broker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		dbStore, _, ok := b.dbStoreAndProjectLocked()
		if !ok {
			http.Error(w, "session history persistence disabled", http.StatusNotFound)
			return
		}

		sessionID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.Error(w, "invalid session id", http.StatusBadRequest)
			return
		}

		detail, found, err := store.GetSessionDetail(dbStore, sessionID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "get persisted session %d: %v\n", sessionID, err)
			http.Error(w, "failed to get session", http.StatusInternalServerError)
			return
		}
		if !found {
			http.Error(w, "unknown session", http.StatusNotFound)
			return
		}

		writeJSON(w, toPersistedSessionDetail(detail))
	}
}

func toPersistedSessionSummary(s store.SessionSummary) protocol.PersistedSessionSummary {
	return protocol.PersistedSessionSummary{
		ID:            s.ID,
		WorktreeID:    s.WorktreeID,
		WorktreeLabel: s.WorktreeLabel,
		RunID:         s.RunID,
		Number:        s.Number,
		CreatedAt:     s.CreatedAt,
		ClosedAt:      s.ClosedAt,
		ClosedReason:  s.ClosedReason,
		SnapshotCount: s.SnapshotCount,
		CommitCount:   s.CommitCount,
	}
}

func toPersistedSessionDetail(d store.SessionDetail) protocol.PersistedSessionDetail {
	snapshots := make([]protocol.PersistedSnapshot, len(d.Snapshots))
	for i, s := range d.Snapshots {
		snapshots[i] = protocol.PersistedSnapshot{
			Position:  s.Position,
			Source:    s.Source,
			Format:    s.Format,
			Kind:      s.Kind,
			CreatedAt: s.CreatedAt,
		}
	}
	commits := make([]protocol.PersistedCommit, len(d.Commits))
	for i, c := range d.Commits {
		commits[i] = protocol.PersistedCommit{Position: c.Position, Hash: c.Hash, Subject: c.Subject}
	}
	return protocol.PersistedSessionDetail{
		PersistedSessionSummary: toPersistedSessionSummary(d.SessionSummary),
		Snapshots:               snapshots,
		Commits:                 commits,
	}
}

// writeJSON encodes v as the JSON response body. Failures can only happen
// after headers are already sent (Encode writes incrementally), so there's
// nothing left to do but log — the same posture as every other handler in
// this file toward a response that can't be completed.
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		fmt.Fprintf(os.Stderr, "write JSON response: %v\n", err)
	}
}

func handleSSE(b *broker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")

		ch := b.subscribe()
		defer b.unsubscribe(ch)

		ctx := r.Context()
		for {
			select {
			case <-ctx.Done():
				return
			case payload, ok := <-ch:
				if !ok {
					return
				}
				body, err := json.Marshal(payload)
				if err != nil {
					continue
				}
				fmt.Fprintf(w, "event: %s\n", protocol.SSEEventGraph)
				for _, line := range strings.Split(string(body), "\n") {
					fmt.Fprintf(w, "data: %s\n", line)
				}
				fmt.Fprintf(w, "\n")
				flusher.Flush()
			}
		}
	}
}
