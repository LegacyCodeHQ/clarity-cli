# Clarity v0.36.1

This release makes `clarity watch` more reliable when files change, worktrees
come and go, or Watch restarts.

## Watch history

- Watch preserves commit boundaries across restarts. When it can verify a
  commit made while Watch was stopped, it keeps subsequent working-tree edits
  in the live session.
- Saved snapshots remain accessible after a worktree closes, and bookmarked
  snapshots reopen at the intended point in the timeline. A worktree recreated
  at the same path gets its own history.
- Watch retries failed snapshot writes in order, preserving the sequence shown
  in the live timeline when storage becomes available again.

## File watching

- Watch rebuilds the graph after a filesystem event queue overflows or polling
  detects a missed edit.
- A transient missing file no longer leaves the graph stuck. Watch retries
  the rebuild, including the initial graph, and restarts watchers that stop.
