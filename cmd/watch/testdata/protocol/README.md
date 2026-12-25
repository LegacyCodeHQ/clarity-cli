# Watch protocol lifecycle model

The Buttermilk model follows one linked worktree alongside an active main
worktree with one snapshot. A trace can publish distinct working snapshots,
finish the linked worktree, and close its tab. The final subscription observes
the tab phase and the working and archived snapshot counts. The model bounds
the linked history at three snapshots to check the lifecycle contracts over
all modeled states. The traces stay within that bound.

Run these from the repository root.

```sh
buttermilk check cmd/watch/testdata/protocol/lifecycle.bm
buttermilk test cmd/watch/testdata/protocol/lifecycle.bm
go test ./cmd/watch -run '^TestWatchProtocolLifecycleModel$'
```

The Go test replays the operation lists from the checked-in Buttermilk
snapshots and compares the broker's final payload with the model. A subscriber
that leaves its queue unread throughout the trace must receive the same payload
as a new subscriber. Go tests can use the checked-in snapshots without the
Buttermilk CLI. After changing the model, use `buttermilk test --update` with
the model path and review the snapshot changes.

## Working timeline selection

`timeline.bm` models selection across two payloads for one worktree. The
inputs are the previous snapshot IDs, the pinned ID (zero for live mode), and
the incoming snapshot IDs. The result is the displayed snapshot ID (zero for
an empty timeline). The model covers rollover in a small window, including
when the pinned snapshot is still available and when it has expired. The
viewer test replays those payloads and compares the rendered graph.

```sh
buttermilk check cmd/watch/testdata/protocol/timeline.bm
buttermilk test cmd/watch/testdata/protocol/timeline.bm
npm --prefix cmd/watch/web test -- src/lib/viewer/viewerState.test.ts
```

## Filesystem overflow recovery

`overflow.bm` models disk revisions, pending recovery, and the graph visible to
a new subscriber. The Go replay uses real edits in a temporary Git repository,
injects watcher notifications into the production loop, and advances Go's test
clock. It checks the published graph and whether a directory whose create
notification was lost gets watched after the tree goes quiet.

```sh
buttermilk check cmd/watch/testdata/protocol/overflow.bm
buttermilk test cmd/watch/testdata/protocol/overflow.bm
go test ./cmd/watch -run '^TestWatchOverflowModel$'
```

## Commit boundaries

`commit_boundary.bm` models a working snapshot as Git HEAD advances. The Go
replay makes a real commit in a temporary repository and uses a controlled
clock to exercise both timer orderings. It checks that the archive contains
the original snapshot and commit hash exactly once, that a clean tree without
a commit discards its working graph, and that an edit after the commit belongs
to the next working set. It also checks that switching branches or entering
detached HEAD preserves dirty history, and that a subsequent commit in the
observed checkout archives that history under the new commit only. In the
switch-then-commit traces, the watcher observes the new checkout before the
commit happens.

```sh
buttermilk check cmd/watch/testdata/protocol/commit_boundary.bm
buttermilk test cmd/watch/testdata/protocol/commit_boundary.bm
go test ./cmd/watch -run '^TestWatchCommitBoundaryModel$'
```

## Archive persistence

`persisted_archive.bm` models snapshots that reach the viewer before their
SQLite writes complete. The Go replay reserves the database's only connection
to pause a write while removal, commit, or discard is requested. After the
operations finish, it reopens the database and checks the saved snapshots,
their order, the session close reason, and the archived collection's session ID.

```sh
buttermilk check cmd/watch/testdata/protocol/persisted_archive.bm
buttermilk test cmd/watch/testdata/protocol/persisted_archive.bm
go test ./cmd/watch -run '^TestWatchPersistedArchiveModel$'
```

## Watcher restart

`watcher_restart.bm` models an existing worktree whose watcher exits, and a
worktree that is removed from disk. The Go replay injects watcher exits in a
real Git repository and runs supervisor reconciliation. It checks that one
replacement watcher preserves the existing timeline, picks up an edit made
while watching was stopped, and handles later writes. A removed worktree
keeps its archived timeline and is never restarted by reconciliation.

```sh
buttermilk check cmd/watch/testdata/protocol/watcher_restart.bm
buttermilk test cmd/watch/testdata/protocol/watcher_restart.bm
go test ./cmd/watch -run '^TestWatchSupervisorRestartModel$'
```

## Worktree replacement

`worktree_replacement.bm` models removing a linked worktree and creating a new
one at the same path, both with and without a scan in between. The Go replay
holds a publication from the old watcher until the replacement is live. It
checks that the first tab and SQLite session freeze with their original graph
and that the replacement has its own active tab and SQLite session. Switching
branches in place keeps the original tab and timeline.

Linked worktree IDs include a token in Git's per-worktree directory. Clarity
keeps legacy path-only sessions in SQLite under their original IDs, available
through the persisted session API. A new ID starts its own history.

```sh
buttermilk check cmd/watch/testdata/protocol/worktree_replacement.bm
buttermilk test cmd/watch/testdata/protocol/worktree_replacement.bm
go test ./cmd/watch -run '^TestWatchWorktreeReplacementModel$'
```

## Silently missed writes

`missed_write.bm` models edits that change the bytes of a tracked or untracked
source file while Git status stays the same. The Go replay omits filesystem
notifications and advances the periodic poll and debounce. It checks the
published graph and counts rebuilds, including same-size writes with a restored
modification time and runs where polling sees unchanged bytes.

```sh
buttermilk check cmd/watch/testdata/protocol/missed_write.bm
buttermilk test cmd/watch/testdata/protocol/missed_write.bm
go test ./cmd/watch -run '^TestWatchMissedWriteModel$'
go test ./cmd/watch -run '^$' -bench '^BenchmarkFingerprintDirtySources$'
```
