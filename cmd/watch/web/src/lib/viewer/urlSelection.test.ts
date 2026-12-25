import { describe, it, expect } from 'vitest';
import { parseSelectionFromSearch, buildSearchFromState } from './urlSelection';
import { normalizeState } from './viewerState';

const timestamp = '2026-02-12T10:00:00Z';
const snapshot = (id: number) => ({ id, worktreeId: 'main', timestamp, dot: 'digraph {}' });

describe('parseSelectionFromSearch', () => {
  it('returns an empty selection for no query string', () => {
    expect(parseSelectionFromSearch('')).toEqual({});
  });

  it('parses a worktree and a stream-scoped snapshot', () => {
    expect(parseSelectionFromSearch('?worktree=wt-abc&stream=run-1&snapshotId=42')).toEqual({
      worktree: 'wt-abc',
      bookmark: { streamId: 'run-1', snapshotID: 42 },
    });
  });

  it('preserves the worktree in a legacy link whose graph cannot be identified', () => {
    expect(parseSelectionFromSearch('?worktree=wt-abc&session=3&snapshot=2')).toEqual({ worktree: 'wt-abc' });
  });

  it.each([
    '?worktree=',
    '?snapshot=1',
    '?snapshotId=42',
    '?stream=run-1',
    '?stream=run-1&snapshotId=abc',
    '?stream=run-1&snapshotId=-1',
    '?stream=run-1&snapshotId=1.5',
    '?stream=run-1&snapshotId=9007199254740993',
  ])('ignores an incomplete or invalid selection in %s', (search) => {
    expect(parseSelectionFromSearch(search)).toEqual({});
  });
});

describe('buildSearchFromState', () => {
  it('produces an empty string while following the latest graph', () => {
    expect(buildSearchFromState(normalizeState({
      streamId: 'run-1',
      workingSnapshots: [snapshot(1), snapshot(2)],
    }))).toBe('');
  });

  it('encodes a working pin by snapshot ID', () => {
    const state = normalizeState({
      streamId: 'run-1',
      workingSnapshots: [snapshot(41), snapshot(42), snapshot(43)],
      liveSnapshotIndex: 1,
    });
    expect(buildSearchFromState(state)).toBe('?stream=run-1&snapshotId=42');
  });

  it('encodes an archive snapshot without using its collection number or index', () => {
    const state = normalizeState({
      streamId: 'run-1',
      selectedWorktreeID: 'wt-abc',
      pastCollections: [{
        id: 7,
        worktreeId: 'wt-abc',
        timestamp,
        snapshots: [snapshot(41), snapshot(42)],
        commitHistory: [],
      }],
      selectedCollectionID: 7,
      selectedCollectionSnapshotIndex: 1,
    });
    const search = buildSearchFromState(state);
    expect(search).toBe('?worktree=wt-abc&stream=run-1&snapshotId=42');
    expect(parseSelectionFromSearch(search)).toEqual({
      worktree: 'wt-abc',
      bookmark: { streamId: 'run-1', snapshotID: 42 },
    });
  });

  it('encodes only the worktree when a legacy stream has no run ID', () => {
    const state = normalizeState({
      selectedWorktreeID: 'wt-abc',
      workingSnapshots: [snapshot(1), snapshot(2)],
      liveSnapshotIndex: 0,
    });
    expect(buildSearchFromState(state)).toBe('?worktree=wt-abc');
  });
});
