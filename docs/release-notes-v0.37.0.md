# Clarity v0.37.0

Watch responds to filesystem and Git events and uses a periodic check to
recover from missed notifications. Clarity also batches selected Git reads
for historical graphs.

## Watch performance and cleanup

- Watch checks branch, commit, and file status in a single Git call in the
  common case. It shares Git metadata notifications across worktrees and
  staggers periodic checks to reduce background Git activity.
- Nested linked worktrees have their own watcher coverage. Watch releases
  macOS file watcher descriptors when it shuts down.
- When Git marks a linked worktree as prunable and its `.git` pointer is
  missing, Watch finishes the tab and preserves its graph history. The
  checkout files and Git's worktree registry are left intact.

## Historical Git reads

- Clarity batches selected committed source reads for `clarity show` and
  historical reads for deleted or renamed files in `clarity watch`. On
  older Git versions without `cat-file -Z`, Clarity uses individual reads.
- Custom builds with libgit2 can opt into `--x-native-git` to compare
  libgit2 with batched Git. Batched Git supplies the graph, and any
  comparison warning omits repository paths, commit IDs, and file contents.
  Standard release binaries use batched Git.
