/**
 * Svelte store wrapper for viewer state management.
 * Provides reactive state updates and view model derivation.
 */

import { writable, derived } from 'svelte/store';
import {
  normalizeState,
  mergePayload,
  applySliderInput,
  applyTimelineStep,
  applyLiveSelection,
  applySourceSelection,
  selectWorktree,
  clearUnseenOnEntry,
  UNSEEN_DWELL_MS,
  setPersistedSessions,
  applyPersistedSessionDetail,
  getViewModel,
  DEFAULT_WORKTREE_ID,
  type ViewerState,
  type ViewModel,
} from '../viewer/viewerState';
import { parseSelectionFromSearch, buildSearchFromState, restoreBookmarkedGraph, type URLSelection } from '../viewer/urlSelection';
import {
  normalizePersistedSessionDetail,
  normalizePersistedSessionList,
  type GraphStreamPayload,
} from '../protocol/viewerProtocol';

// Fetches one persisted session's full content on demand (CLR-98/99) —
// never called eagerly, only once the user selects a `session:<id>`
// option. Returns null on any failure (network error, non-2xx, malformed
// body); the caller treats that the same as "couldn't load."
async function fetchPersistedSessionDetail(id: number) {
  try {
    const res = await fetch(`/sessions/${id}`);
    if (!res.ok) {
      return null;
    }
    return normalizePersistedSessionDetail(await res.json());
  } catch (err) {
    console.error('Failed to fetch session detail:', err);
    return null;
  }
}

function createGraphStore() {
  // Restore the URL selection against the first stream payload, once the
  // broker ID and the available worktree snapshots are known.
  let pendingSelection: URLSelection | null =
    typeof window !== 'undefined' ? parseSelectionFromSearch(window.location.search) : null;
  if (pendingSelection && Object.keys(pendingSelection).length === 0) {
    pendingSelection = null;
  }

  const initialState: ViewerState = normalizeState({
    worktrees: [],
    selectedWorktreeID: pendingSelection?.worktree ?? DEFAULT_WORKTREE_ID,
    byWorktree: {},
    workingSnapshots: [],
    pastCollections: [],
    selectedCollectionID: null,
    selectedCollectionSnapshotIndex: 0,
    liveSnapshotIndex: null,
  });

  const { subscribe, update } = writable<ViewerState>(initialState);
  let dwellTimer: ReturnType<typeof setTimeout> | null = null;
  let sessionListRequest: symbol | null = null;
  let sessionListRevision = 0;

  async function refreshPersistedSessions() {
    const request = Symbol();
    sessionListRequest = request;
    try {
      const response = await fetch('/sessions');
      // A 404 means the current broker has persistence disabled.
      if (!response.ok && response.status !== 404) {
        return;
      }
      const sessions = response.ok ? normalizePersistedSessionList(await response.json()) : [];
      if (sessionListRequest === request) {
        update(state => setPersistedSessions(state, sessions));
      }
    } catch (err) {
      if (sessionListRequest === request) {
        console.error('Failed to fetch persisted sessions:', err);
      }
    }
  }

  // Reflects the current selection into the URL (via replaceState, so
  // scrubbing/switching sessions doesn't spam the back-button history) each
  // time it changes, so a later refresh can restore it.
  function syncURL(state: ViewerState) {
    if (typeof window === 'undefined' || typeof history === 'undefined') {
      return;
    }
    const search = buildSearchFromState(state);
    if (search === window.location.search) {
      return;
    }
    history.replaceState(history.state, '', `${window.location.pathname}${search}${window.location.hash}`);
  }

  function applyAndSync(fn: (state: ViewerState) => ViewerState) {
    update((state) => {
      const next = fn(state);
      syncURL(next);
      return next;
    });
  }

  return {
    subscribe,

    mergePayload: (payload: GraphStreamPayload) => {
      const revision = payload.sessionListRevision ?? 0;
      let refreshSessions = sessionListRequest === null || revision !== sessionListRevision;
      sessionListRevision = revision;
      applyAndSync((state) => {
        // After a restart, archives from the old stream are only in the database.
        refreshSessions ||= payload.streamId !== undefined
          && state.streamId !== payload.streamId;
        if (!pendingSelection) {
          return mergePayload(state, payload);
        }
        const projected = mergePayload(
          {
            ...state,
            selectedWorktreeID: pendingSelection.worktree ?? state.selectedWorktreeID,
          },
          payload,
        );
        const restored = restoreBookmarkedGraph(projected, pendingSelection.bookmark);
        pendingSelection = null;
        return restored;
      });
      if (refreshSessions) {
        void refreshPersistedSessions();
      }
    },

    onSliderInput: (rawValue: string) => {
      applyAndSync(state => applySliderInput(state, rawValue));
    },

    onTimelineStep: (delta: number) => {
      applyAndSync(state => applyTimelineStep(state, delta));
    },

    onJumpToLatest: () => {
      applyAndSync(state => applyLiveSelection(state));
    },

    onSourceChange: (selected: string) => {
      // applySourceSelection's `session:<id>` branch only does the
      // optimistic half (marks it selected + loading) — it can't fetch
      // itself and stay pure. Kick off the fetch here and feed the result
      // back through applyPersistedSessionDetail once it resolves.
      applyAndSync(state => applySourceSelection(state, selected));
      if (selected.startsWith('session:')) {
        const id = Number(selected.split(':')[1]);
        if (Number.isFinite(id)) {
          fetchPersistedSessionDetail(id).then((detail) => {
            applyAndSync(state => applyPersistedSessionDetail(state, id, detail));
          });
        }
      }
    },

    onSelectWorktree: (worktreeID: string) => {
      applyAndSync(state => selectWorktree(state, worktreeID));
      // A tab opened with unseen changes counts as read once the user has
      // stayed on it for a moment. Moving on first needs no timer: the next
      // selection replaces the marker.
      if (dwellTimer) {
        clearTimeout(dwellTimer);
      }
      dwellTimer = setTimeout(() => {
        update(state => clearUnseenOnEntry(state, worktreeID));
      }, UNSEEN_DWELL_MS);
    },

    reset: () => {
      sessionListRequest = null;
      sessionListRevision = 0;
      update(() => initialState);
    },
  };
}

export const graphStore = createGraphStore();

/**
 * Derived store that computes the view model from the current state
 */
export const viewModel = derived<typeof graphStore, ViewModel>(
  graphStore,
  ($state) => getViewModel($state)
);
