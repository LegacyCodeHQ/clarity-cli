/**
 * Stores a worktree and the identity of a selected graph in the page URL.
 * The browser wiring lives in graphStore.ts.
 */

import { DEFAULT_WORKTREE_ID, getSelectedCollection, normalizeState, type ViewerState } from './viewerState';

export interface URLSelection {
  worktree?: string;
  bookmark?: { streamId: string; snapshotID: number };
}

export function parseSelectionFromSearch(search: string): URLSelection {
  const params = new URLSearchParams(search);
  const result: URLSelection = {};

  const worktree = params.get('worktree');
  if (worktree) {
    result.worktree = worktree;
  }

  // Older links only identify a slider index or a broker-local collection.
  // They cannot establish the identity of a graph after the timeline changes.
  const streamId = params.get('stream');
  const snapshotID = Number(params.get('snapshotId'));
  if (streamId && Number.isSafeInteger(snapshotID) && snapshotID > 0) {
    result.bookmark = { streamId, snapshotID };
  }

  return result;
}

export function buildSearchFromState(state: ViewerState): string {
  const params = new URLSearchParams();

  if (state.selectedWorktreeID && state.selectedWorktreeID !== DEFAULT_WORKTREE_ID) {
    params.set('worktree', state.selectedWorktreeID);
  }

  const collection = getSelectedCollection(state);
  const snapshots = collection?.snapshots ?? state.workingSnapshots;
  const index = collection ? state.selectedCollectionSnapshotIndex : state.liveSnapshotIndex;
  const snapshot = index === null ? undefined : snapshots[index];
  if (state.streamId && snapshot) {
    params.set('stream', state.streamId);
    params.set('snapshotId', String(snapshot.id));
  }

  const serialized = params.toString();
  return serialized ? `?${serialized}` : '';
}

export function restoreBookmarkedGraph(state: ViewerState, bookmark: URLSelection['bookmark']): ViewerState {
  if (!bookmark || bookmark.streamId !== state.streamId) {
    return state;
  }

  const workingIndex = state.workingSnapshots.findIndex(snapshot => snapshot.id === bookmark.snapshotID);
  if (workingIndex !== -1) {
    return normalizeState({ ...state, liveSnapshotIndex: workingIndex });
  }

  // The broker retains snapshot IDs when a commit moves them into a collection.
  for (const collection of state.pastCollections) {
    const index = collection.snapshots.findIndex(snapshot => snapshot.id === bookmark.snapshotID);
    if (index !== -1) {
      return normalizeState({ ...state, selectedCollectionID: collection.id, selectedCollectionSnapshotIndex: index });
    }
  }
  return state;
}
