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
