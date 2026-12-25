/// <reference types="vite/client" />
import { describe, it, expect } from 'vitest';
import { normalizeGraphStreamPayload } from '../protocol/viewerProtocol';
import {
  applyLiveSelection,
  applySliderInput,
  applyTimelineStep,
  applySourceSelection,
  formatSnapshotMeta,
  getSourceOptions,
  getViewModel,
  getWorktreeChangeStatus,
  clearUnseenOnEntry,
  groupSourceOptions,
  mergePayload,
  selectPersistedSession,
  applyPersistedSessionDetail,
  setPersistedSessions,
  selectWorktree,
  type SourceOption,
  type ViewerState,
} from './viewerState';
import type {
  Snapshot,
  Collection,
  CommitSummary,
  PersistedSessionSummary,
  PersistedSessionDetail,
} from '../protocol/viewerProtocol';

const TIMESTAMP = "2026-02-12T10:00:00Z";

function snapshot(id: number, dot = `digraph ${id} {}`, worktreeId = "main"): Snapshot {
  return { id, worktreeId, timestamp: TIMESTAMP, dot };
}

function commit(subject: string, hash = "deadbeef"): CommitSummary {
  return {
    hash,
    shortHash: hash.slice(0, 7),
    subject,
    author: "Test User",
    email: "test@example.com",
    timestamp: TIMESTAMP,
  };
}

function collection(id: number, snapshots: Snapshot[], worktreeId = "main", commitHistory: CommitSummary[] = []): Collection {
  return {
    id,
    worktreeId,
    timestamp: TIMESTAMP,
    snapshots,
    commitHistory,
  };
}

function persistedSession(overrides: Partial<PersistedSessionSummary> = {}): PersistedSessionSummary {
  return {
    id: 1,
    worktreeId: "main",
    runId: 1,
    number: 1,
    createdAt: TIMESTAMP,
    closedAt: "2026-02-12T11:00:00Z",
    closedReason: "committed",
    snapshotCount: 1,
    commitCount: 1,
    ...overrides,
  };
}

function persistedDetail(overrides: Partial<PersistedSessionDetail> = {}): PersistedSessionDetail {
  return {
    ...persistedSession(),
    snapshots: [
      { position: 0, source: "digraph{a}", format: "dot", kind: "baseline", createdAt: TIMESTAMP },
    ],
    commits: [{ position: 0, hash: "aaa111", subject: "first" }],
    ...overrides,
  };
}

function baseState(): ViewerState {
  return {
    worktrees: [],
    selectedWorktreeID: "main",
    byWorktree: {},
    seenSnapshotID: {},
    unseenOnEntry: null,
    workingSnapshots: [],
    pastCollections: [],
    selectedCollectionID: null,
    selectedCollectionSnapshotIndex: 0,
    liveSnapshotIndex: null,
    persistedSessions: [],
    selectedPersistedSessionID: null,
    persistedSessionDetail: null,
    persistedSessionLoading: false,
    persistedSessionSnapshotIndex: 0,
    format: "dot",
  };
}

describe('reconnecting the graph stream', () => {
  const fixtures = import.meta.glob<string>('../../../../testdata/protocol/snapshots/reconnect/*.snapshot', {
    eager: true,
    query: '?raw',
    import: 'default',
  });
  const cases = Object.entries(fixtures).map(([path, data]) => ({ name: path.split('/').pop(), data }));
  expect(cases.length).toBeGreaterThan(0);

  const worktrees = [
    { id: 'main', kind: 'main', active: true, changedFiles: 1 },
    { id: 'linked', kind: 'linked', active: true, changedFiles: 1 },
  ];

  it.each(cases)('matches the Buttermilk reconnect model for $name', ({ data }) => {
    const expected = /^  returns (.+)$/m.exec(data)?.[1];
    const restarted = data.startsWith('test reconnectToRestartedBroker');
    const initial = normalizeGraphStreamPayload({
      streamId: 'before',
      worktrees,
      workingSnapshots: [
        snapshot(1, 'digraph g101 {}'),
        snapshot(2, 'digraph g102 {}'),
        snapshot(3, 'digraph g103 {}'),
        snapshot(4, 'digraph g111 {}', 'linked'),
      ],
    });
    let state = mergePayload(baseState(), initial);
    state = selectWorktree(state, 'linked');
    state = selectWorktree(state, 'main');
    state = applySliderInput(state, '1');
    expect(getViewModel(state).renderDot).toBe('digraph g102 {}');
    expect(getWorktreeChangeStatus(state, 'linked')).toBe('seen');

    const next = mergePayload(state, normalizeGraphStreamPayload({
      streamId: restarted ? 'after' : 'before',
      worktrees,
      workingSnapshots: restarted
        ? [
          snapshot(1, 'digraph g201 {}'),
          snapshot(2, 'digraph g202 {}'),
          snapshot(3, 'digraph g203 {}'),
          snapshot(4, 'digraph g211 {}', 'linked'),
        ]
        : [...initial.workingSnapshots, snapshot(5, 'digraph g104 {}')],
    }));
    const graph = /^digraph g(\d+) \{\}$/.exec(getViewModel(next).renderDot ?? '')?.[1];
    const selection = next.liveSnapshotIndex === null ? 'live' : 'pinned';
    const other = getWorktreeChangeStatus(next, 'linked');
    expect(`(graph = ${graph}, selection = ${selection}, other = ${other})`).toBe(expected);
  });

  it('drops an old archive selection when the new stream reuses the collection ID', () => {
    const initial = normalizeGraphStreamPayload({
      streamId: 'before',
      worktrees,
      pastCollections: [collection(1, [snapshot(1, 'digraph old {}')])],
    });
    const state = applySourceSelection(mergePayload(baseState(), initial), 'collection:1');
    expect(state.selectedCollectionID).toBe(1);

    const next = mergePayload(state, normalizeGraphStreamPayload({
      streamId: 'after',
      worktrees,
      workingSnapshots: [snapshot(2, 'digraph current {}')],
      pastCollections: [collection(1, [snapshot(1, 'digraph unrelated {}')])],
    }));
    expect(next.selectedCollectionID).toBeNull();
    expect(getViewModel(next).renderDot).toBe('digraph current {}');
  });
});

describe('mergePayload', () => {
  const fixtures = import.meta.glob<string>('../../../../testdata/protocol/snapshots/timeline/*.snapshot', {
    eager: true,
    query: '?raw',
    import: 'default',
  });
  const cases = Object.entries(fixtures).map(([path, data]) => ({ name: path.split('/').pop(), data }));
  expect(cases.length).toBeGreaterThan(0);

  it.each(cases)('matches the Buttermilk timeline model for $name', ({ name, data }) => {
    const [, call, result] = data.trim().split('\n');
    const args = /^  observe\((.*)\)$/.exec(call ?? '')?.[1];
    const expected = /^  returns (\d+)$/.exec(result ?? '')?.[1];
    if (args === undefined || expected === undefined) {
      throw new Error(`Invalid Buttermilk timeline snapshot: ${name}`);
    }
    const [previous, requestedId, incoming] = JSON.parse(`[${args}]`) as [number[], number, number[]];
    let state = mergePayload(baseState(), {
      workingSnapshots: previous.map((id) => snapshot(id)),
      pastCollections: [],
    });
    if (requestedId !== 0) {
      const index = previous.indexOf(requestedId);
      expect(index).toBeGreaterThanOrEqual(0);
      state = applySliderInput(state, String(index));
    }

    const updated = mergePayload(state, {
      workingSnapshots: incoming.map((id) => snapshot(id)),
      pastCollections: [],
    });
    const expectedId = Number(expected);
    expect(getViewModel(updated, () => '').renderDot).toBe(expectedId === 0 ? null : snapshot(expectedId).dot);
  });

  it('resets live snapshot index when no working snapshots remain', () => {
    const state: ViewerState = {
      ...baseState(),
      workingSnapshots: [snapshot(1), snapshot(2)],
      liveSnapshotIndex: 0,
    };

    const next = mergePayload(state, {
      workingSnapshots: [],
      pastCollections: [],
    });

    expect(next.liveSnapshotIndex).toBe(null);
    expect(next.workingSnapshots).toEqual([]);
  });

  it('falls back to live mode when selected collection disappears', () => {
    const state: ViewerState = {
      ...baseState(),
      selectedCollectionID: 42,
      selectedCollectionSnapshotIndex: 3,
    };

    const next = mergePayload(state, {
      workingSnapshots: [snapshot(7)],
      pastCollections: [collection(1, [snapshot(10)])],
    });

    expect(next.selectedCollectionID).toBe(null);
    expect(next.selectedCollectionSnapshotIndex).toBe(0);
  });
});

describe('applySourceSelection', () => {
  it('returns to live mode for invalid source values', () => {
    const state: ViewerState = {
      ...baseState(),
      selectedCollectionID: 5,
      selectedCollectionSnapshotIndex: 2,
      liveSnapshotIndex: 1,
    };

    const invalid = applySourceSelection(state, "bad-value");
    expect(invalid.selectedCollectionID).toBe(null);
    expect(invalid.selectedCollectionSnapshotIndex).toBe(0);
    expect(invalid.liveSnapshotIndex).toBe(null);

    const nanID = applySourceSelection(state, "collection:abc");
    expect(nanID.selectedCollectionID).toBe(null);
    expect(nanID.selectedCollectionSnapshotIndex).toBe(0);
  });

  it('selects finite collection id and lands on its most recent snapshot', () => {
    const state: ViewerState = {
      ...baseState(),
      selectedCollectionSnapshotIndex: 4,
      pastCollections: [collection(123, [snapshot(1), snapshot(2)])],
    };

    const next = applySourceSelection(state, "collection:123");

    expect(next.selectedCollectionID).toBe(123);
    expect(next.selectedCollectionSnapshotIndex).toBe(1);
  });

  it('lands on the most recent snapshot for an empty collection', () => {
    const state: ViewerState = {
      ...baseState(),
      pastCollections: [collection(123, [])],
    };

    const next = applySourceSelection(state, "collection:123");

    expect(next.selectedCollectionID).toBe(123);
    expect(next.selectedCollectionSnapshotIndex).toBe(0);
  });
});

describe('applySliderInput', () => {
  it('in live mode clamps and maps latest index to null', () => {
    const state: ViewerState = {
      ...baseState(),
      workingSnapshots: [snapshot(1), snapshot(2), snapshot(3)],
    };

    const older = applySliderInput(state, "1");
    expect(older.liveSnapshotIndex).toBe(1);

    const latest = applySliderInput(state, "50");
    expect(latest.liveSnapshotIndex).toBe(null);

    const negative = applySliderInput(state, "-8");
    expect(negative.liveSnapshotIndex).toBe(0);
  });

  it('in collection mode clamps snapshot index', () => {
    const state: ViewerState = {
      ...baseState(),
      selectedCollectionID: 9,
      selectedCollectionSnapshotIndex: 1,
      pastCollections: [collection(9, [snapshot(1), snapshot(2), snapshot(3)])],
    };

    const high = applySliderInput(state, "20");
    expect(high.selectedCollectionSnapshotIndex).toBe(2);

    const low = applySliderInput(state, "-1");
    expect(low.selectedCollectionSnapshotIndex).toBe(0);
  });
});

describe('applyTimelineStep', () => {
  it('steps through live snapshots and maps the latest index back to live mode', () => {
    const state: ViewerState = {
      ...baseState(),
      workingSnapshots: [snapshot(1), snapshot(2), snapshot(3)],
    };

    const older = applyTimelineStep(state, -1);
    expect(older.liveSnapshotIndex).toBe(1);

    const oldest = applyTimelineStep(older, -1);
    expect(oldest.liveSnapshotIndex).toBe(0);

    const clamped = applyTimelineStep(oldest, -1);
    expect(clamped.liveSnapshotIndex).toBe(0);

    const newer = applyTimelineStep(oldest, 1);
    expect(newer.liveSnapshotIndex).toBe(1);

    const latest = applyTimelineStep(newer, 1);
    expect(latest.liveSnapshotIndex).toBe(null);
  });

  it('steps within selected collections without leaving collection mode', () => {
    const state: ViewerState = {
      ...baseState(),
      selectedCollectionID: 9,
      selectedCollectionSnapshotIndex: 1,
      pastCollections: [collection(9, [snapshot(1), snapshot(2), snapshot(3)])],
    };

    const older = applyTimelineStep(state, -1);
    expect(older.selectedCollectionID).toBe(9);
    expect(older.selectedCollectionSnapshotIndex).toBe(0);

    const clamped = applyTimelineStep(older, -1);
    expect(clamped.selectedCollectionSnapshotIndex).toBe(0);

    const newer = applyTimelineStep(older, 1);
    expect(newer.selectedCollectionSnapshotIndex).toBe(1);
  });
});

describe('getViewModel', () => {
  it('returns waiting state metadata for empty live snapshots', () => {
    const vm = getViewModel(baseState(), () => "10:00:00");
    expect(vm.renderDot).toBe(null);
    expect(vm.timeline.modeText).toBe("Working directory (live)");
    expect(vm.timeline.metaText).toBe("0 working snapshots");
    expect(vm.timeline.sliderDisabled).toBe(true);
    expect(vm.sourceValue).toBe("live");
  });

  it('returns selected live snapshot dot and metadata', () => {
    const state: ViewerState = {
      ...baseState(),
      workingSnapshots: [snapshot(1, "digraph one {}"), snapshot(2, "digraph two {}")],
      liveSnapshotIndex: 0,
    };

    const vm = getViewModel(state, () => "10:00:00");
    expect(vm.renderDot).toBe("digraph one {}");
    expect(vm.timeline.modeText).toBe("Working directory snapshot");
    expect(vm.timeline.metaText).toBe(
      "2 working snapshots | #1/2 | id 1 | 10:00:00"
    );
  });

  it('exposes the session start index in the live working set', () => {
    const state: ViewerState = {
      ...baseState(),
      workingSnapshots: [
        { ...snapshot(1, "digraph one {}"), sessionStart: true },
        snapshot(2, "digraph two {}"),
      ],
    };

    const vm = getViewModel(state, () => "10:00:00");
    expect(vm.timeline.sessionStartIndex).toBe(0);
  });

  it('reports a null session start index when no snapshot is marked', () => {
    const state: ViewerState = {
      ...baseState(),
      workingSnapshots: [snapshot(1, "digraph one {}"), snapshot(2, "digraph two {}")],
    };

    const vm = getViewModel(state, () => "10:00:00");
    expect(vm.timeline.sessionStartIndex).toBe(null);
  });

  it('exposes the session start index within a selected collection', () => {
    const sessionSnap = { ...snapshot(1, "digraph one {}"), sessionStart: true };
    const state: ViewerState = {
      ...baseState(),
      pastCollections: [collection(10, [sessionSnap, snapshot(2, "digraph two {}")])],
      selectedCollectionID: 10,
    };

    const vm = getViewModel(state, () => "10:00:00");
    expect(vm.timeline.sessionStartIndex).toBe(0);
  });

  it('labels archived source options with the session number and commit subject', () => {
    const state: ViewerState = {
      ...baseState(),
      pastCollections: [collection(10, [snapshot(1), snapshot(2)], "main", [commit("fix flaky test")])],
    };

    const vm = getViewModel(state, () => "10:00:00");
    expect(vm.sourceOptions.find((option) => option.value === "collection:10")?.text).toBe(
      "#1 fix flaky test"
    );
  });

  it('labels a session with several commits using the most recent commit subject', () => {
    const state: ViewerState = {
      ...baseState(),
      pastCollections: [
        collection(10, [snapshot(1), snapshot(2)], "main", [
          commit("add retry logic", "aaaaaaa"),
          commit("fix flaky test", "bbbbbbb"),
        ]),
      ],
    };

    const vm = getViewModel(state, () => "10:00:00");
    expect(vm.sourceOptions.find((option) => option.value === "collection:10")?.text).toBe(
      "#1 fix flaky test"
    );
  });

  it('falls back to a snapshot-count label when a session has no commit history', () => {
    const state: ViewerState = {
      ...baseState(),
      pastCollections: [collection(10, [snapshot(1), snapshot(2)])],
    };

    const vm = getViewModel(state, () => "10:00:00");
    expect(vm.sourceOptions.find((option) => option.value === "collection:10")?.text).toBe(
      "#1 (2 snapshots, 10:00:00)"
    );
  });

  it('numbers multiple sessions sequentially, newest last processed first', () => {
    const state: ViewerState = {
      ...baseState(),
      pastCollections: [
        collection(10, [snapshot(1)], "main", [commit("first commit")]),
        collection(11, [snapshot(2)], "main", [commit("second commit")]),
      ],
    };

    const vm = getViewModel(state, () => "10:00:00");
    expect(vm.sourceOptions.find((option) => option.value === "collection:10")?.text).toBe("#1 first commit");
    expect(vm.sourceOptions.find((option) => option.value === "collection:11")?.text).toBe("#2 second commit");
  });

  it('omits the live source option when the selected worktree is deleted', () => {
    const state = mergePayload(baseState(), {
      worktrees: [
        { id: "main", path: "/p", label: "main", kind: 'main', active: true, changedFiles: 0 },
        { id: "wt-aaaaaaaa", path: "/wt", label: "wt", kind: 'linked', active: false, changedFiles: 0 },
      ],
      workingSnapshots: [snapshot(1, "digraph p {}", "main")],
      pastCollections: [collection(10, [snapshot(2, "digraph w {}", "wt-aaaaaaaa")], "wt-aaaaaaaa")],
    });

    const vm = getViewModel(selectWorktree(state, "wt-aaaaaaaa"), () => "10:00:00");

    expect(vm.sourceValue).toBe("collection:10");
    expect(vm.sourceOptions.map((option) => option.value)).toEqual(["collection:10"]);
    expect(vm.timeline.liveButtonDisabled).toBe(true);
    expect(vm.renderDot).toBe("digraph w {}");
  });

  it('shows the most recent snapshot of the most recent session when the worktree is deleted', () => {
    const state = mergePayload(baseState(), {
      worktrees: [
        { id: "main", path: "/p", label: "main", kind: 'main', active: true, changedFiles: 0 },
        { id: "wt-aaaaaaaa", path: "/wt", label: "wt", kind: 'linked', active: false, changedFiles: 0 },
      ],
      workingSnapshots: [snapshot(1, "digraph p {}", "main")],
      pastCollections: [
        collection(10, [snapshot(2, "digraph old1 {}", "wt-aaaaaaaa"), snapshot(3, "digraph old2 {}", "wt-aaaaaaaa")], "wt-aaaaaaaa"),
        collection(20, [snapshot(4, "digraph new1 {}", "wt-aaaaaaaa"), snapshot(5, "digraph new2 {}", "wt-aaaaaaaa"), snapshot(6, "digraph new3 {}", "wt-aaaaaaaa")], "wt-aaaaaaaa"),
      ],
    });

    const vm = getViewModel(selectWorktree(state, "wt-aaaaaaaa"), () => "10:00:00");

    // Auto-selects the most recent session (collection 20)...
    expect(vm.sourceValue).toBe("collection:20");
    // ...and lands on its most recent (last) snapshot, not the first.
    expect(vm.state.selectedCollectionSnapshotIndex).toBe(2);
    expect(vm.renderDot).toBe("digraph new3 {}");
  });

  it('treats deleted worktree working snapshots as frozen instead of live', () => {
    const state = mergePayload(baseState(), {
      worktrees: [
        { id: "main", path: "/p", label: "main", kind: 'main', active: true, changedFiles: 0 },
        { id: "wt-aaaaaaaa", path: "/wt", label: "wt", kind: 'linked', active: false, changedFiles: 0 },
      ],
      workingSnapshots: [
        snapshot(1, "digraph p {}", "main"),
        snapshot(2, "digraph frozen {}", "wt-aaaaaaaa"),
      ],
      pastCollections: [],
    });

    const vm = getViewModel(selectWorktree(state, "wt-aaaaaaaa"), () => "10:00:00");

    expect(vm.sourceValue).toBe("frozen");
    expect(vm.sourceOptions.map((option) => option.value)).toEqual(["frozen"]);
    expect(vm.sourceOptions[0].text).not.toContain("live");
    expect(vm.timeline.modeText).toBe("Removed working directory snapshot");
    expect(vm.timeline.liveButtonDisabled).toBe(true);
    expect(vm.renderDot).toBe("digraph frozen {}");
  });
});

describe('applyLiveSelection', () => {
  it('resets to live mode baseline', () => {
    const state: ViewerState = {
      ...baseState(),
      selectedCollectionID: 8,
      selectedCollectionSnapshotIndex: 2,
      liveSnapshotIndex: 1,
    };

    const next = applyLiveSelection(state);

    expect(next.selectedCollectionID).toBe(null);
    expect(next.selectedCollectionSnapshotIndex).toBe(0);
    expect(next.liveSnapshotIndex).toBe(null);
  });
});

describe('selectWorktree', () => {
  it('switches the active tab and reprojects working snapshots', () => {
    const state = mergePayload(baseState(), {
      worktrees: [
        { id: "main", path: "/p", label: "main", kind: 'main', active: true, changedFiles: 0 },
        { id: "wt-aaaaaaaa", path: "/wt", label: "wt", kind: 'linked', active: true, changedFiles: 0 },
      ],
      workingSnapshots: [
        snapshot(1, "digraph p {}", "main"),
        snapshot(2, "digraph w {}", "wt-aaaaaaaa"),
      ],
      pastCollections: [],
    });

    expect(state.selectedWorktreeID).toBe("main");
    expect(state.workingSnapshots).toEqual([snapshot(1, "digraph p {}", "main")]);

    const switched = selectWorktree(state, "wt-aaaaaaaa");
    expect(switched.selectedWorktreeID).toBe("wt-aaaaaaaa");
    expect(switched.workingSnapshots).toEqual([snapshot(2, "digraph w {}", "wt-aaaaaaaa")]);
  });

  it('ignores selection for unknown worktree id', () => {
    const state = mergePayload(baseState(), {
      worktrees: [{ id: "main", path: "/p", label: "main", kind: 'main', active: true, changedFiles: 0 }],
      workingSnapshots: [snapshot(1)],
      pastCollections: [],
    });

    const same = selectWorktree(state, "nonexistent");
    expect(same).toBe(state);
  });

  it('falls back to main if the previously selected worktree disappears', () => {
    let state = mergePayload(baseState(), {
      worktrees: [
        { id: "main", path: "/p", label: "main", kind: 'main', active: true, changedFiles: 0 },
        { id: "wt-aaaaaaaa", path: "/wt", label: "wt", kind: 'linked', active: true, changedFiles: 0 },
      ],
      workingSnapshots: [
        snapshot(1, "digraph p {}", "main"),
        snapshot(2, "digraph w {}", "wt-aaaaaaaa"),
      ],
      pastCollections: [],
    });
    state = selectWorktree(state, "wt-aaaaaaaa");
    expect(state.selectedWorktreeID).toBe("wt-aaaaaaaa");

    // Simulate the worktree being removed: payload no longer lists it.
    const next = mergePayload(state, {
      worktrees: [{ id: "main", path: "/p", label: "main", kind: 'main', active: true, changedFiles: 0 }],
      workingSnapshots: [snapshot(1, "digraph p {}", "main")],
      pastCollections: [],
    });
    expect(next.selectedWorktreeID).toBe("main");
    expect(next.workingSnapshots).toEqual([snapshot(1, "digraph p {}", "main")]);
  });

  it('resets timeline selection when switching tabs', () => {
    let state = mergePayload(baseState(), {
      worktrees: [
        { id: "main", path: "/p", label: "main", kind: 'main', active: true, changedFiles: 0 },
        { id: "wt-aaaaaaaa", path: "/wt", label: "wt", kind: 'linked', active: true, changedFiles: 0 },
      ],
      workingSnapshots: [
        snapshot(1, "digraph p1 {}", "main"),
        snapshot(2, "digraph p2 {}", "main"),
        snapshot(3, "digraph w {}", "wt-aaaaaaaa"),
      ],
      pastCollections: [],
    });
    state = applySliderInput(state, "0");
    expect(state.liveSnapshotIndex).toBe(0);

    const switched = selectWorktree(state, "wt-aaaaaaaa");
    expect(switched.liveSnapshotIndex).toBe(null);
    expect(switched.selectedCollectionID).toBe(null);
  });
});

describe('formatSnapshotMeta', () => {
  it('renders snapshot position, id, and time', () => {
    const result = formatSnapshotMeta(snapshot(99), 1, 3, () => "11:11:11");
    expect(result).toBe("#2/3 | id 99 | 11:11:11");
  });
});

describe('persisted session history (CLR-99)', () => {
  const fmt = (ts: string) => ts;

  describe('getSourceOptions — past-run block', () => {
    it('keeps sessions for other open tabs in those tabs', () => {
      const state: ViewerState = {
        ...baseState(),
        worktrees: [
          { id: "main", path: "/repo", label: "main", kind: "main", active: true, changedFiles: 0 },
          { id: "wt-a", path: "/wt-a", label: "feature", kind: "linked", active: true, changedFiles: 0 },
        ],
        persistedSessions: [
          persistedSession({ id: 1, worktreeId: "main" }),
          persistedSession({ id: 2, worktreeId: "wt-a" }),
        ],
      };
      const options = getSourceOptions(state, fmt);
      const sessionValues = options.filter((o) => o.value.startsWith("session:")).map((o) => o.value);
      expect(sessionValues).toEqual(["session:1"]);
    });

    it('keeps same-name removed worktrees distinct from each other and a replacement tab', () => {
      const state: ViewerState = {
        ...baseState(),
        selectedWorktreeID: "wt-replacement",
        worktrees: [{ id: "wt-replacement", path: "/wt", label: "feature", kind: "linked", active: true, changedFiles: 0 }],
        persistedSessions: [
          persistedSession({ id: 1, worktreeId: "wt-original", worktreeLabel: "feature" }),
          persistedSession({ id: 2, worktreeId: "wt-old", worktreeLabel: "feature" }),
          persistedSession({ id: 3, worktreeId: "wt-replacement", worktreeLabel: "feature" }),
          persistedSession({ id: 4, worktreeId: "wt-legacy" }),
        ],
      };
      const groups = new Map(getSourceOptions(state, fmt).map(option => [option.value, option.group]));
      expect(groups.get("session:1")).toBe("Removed worktree · feature (wt-original)");
      expect(groups.get("session:2")).toBe("Removed worktree · feature (wt-old)");
      expect(groups.get("session:3")).toMatch(/^Run started /);
      expect(groups.get("session:4")).toBe("Removed worktree · wt-legacy");
    });

    it('excludes a still-open session — that is the live state, not history', () => {
      const state: ViewerState = {
        ...baseState(),
        persistedSessions: [persistedSession({ id: 1, closedAt: null, closedReason: "" })],
      };
      const options = getSourceOptions(state, fmt);
      expect(options.some((o) => o.value === "session:1")).toBe(false);
    });

    it('excludes a session already visible via pastCollections (same run, already shown)', () => {
      const shown: Collection = { ...collection(5, [snapshot(1)]), sessionId: 1 };
      const state: ViewerState = {
        ...baseState(),
        pastCollections: [shown],
        persistedSessions: [persistedSession({ id: 1 })],
      };
      const options = getSourceOptions(state, fmt);
      expect(options.some((o) => o.value === "session:1")).toBe(false);
    });

    it('groups sessions by run and sorts newest run/session first', () => {
      const state: ViewerState = {
        ...baseState(),
        persistedSessions: [
          persistedSession({ id: 1, runId: 1, number: 1, createdAt: "2026-02-10T00:00:00Z" }),
          persistedSession({ id: 2, runId: 2, number: 1, createdAt: "2026-02-11T00:00:00Z" }),
          persistedSession({ id: 3, runId: 2, number: 2, createdAt: "2026-02-11T01:00:00Z" }),
        ],
      };
      const options = getSourceOptions(state, fmt).filter((o) => o.value.startsWith("session:"));
      expect(options.map((o) => o.value)).toEqual(["session:3", "session:2", "session:1"]);
      // Run 2's two sessions share a group label; run 1's is different.
      expect(options[0]!.group).toBe(options[1]!.group);
      expect(options[2]!.group).not.toBe(options[0]!.group);
    });
  });

  describe('groupSourceOptions', () => {
    it('groups consecutive options sharing a group label', () => {
      const options: SourceOption[] = [
        { value: "live", text: "Live" },
        { value: "session:2", text: "#2", group: "Run A" },
        { value: "session:1", text: "#1", group: "Run A" },
        { value: "session:0", text: "#0", group: "Run B" },
      ];
      const blocks = groupSourceOptions(options);
      expect(blocks).toEqual([
        { group: null, options: [options[0]] },
        { group: "Run A", options: [options[1], options[2]] },
        { group: "Run B", options: [options[3]] },
      ]);
    });
  });

  describe('selectPersistedSession / applyPersistedSessionDetail', () => {
    it('marks a session selected and loading, clearing any other selection', () => {
      const state: ViewerState = { ...baseState(), selectedCollectionID: 5, liveSnapshotIndex: 2 };
      const next = selectPersistedSession(state, 1);
      expect(next.selectedPersistedSessionID).toBe(1);
      expect(next.persistedSessionLoading).toBe(true);
      expect(next.persistedSessionDetail).toBeNull();
      expect(next.selectedCollectionID).toBeNull();
      expect(next.liveSnapshotIndex).toBeNull();
    });

    it('applies a resolved detail, landing on the most recent snapshot', () => {
      const selected = selectPersistedSession(baseState(), 1);
      const detail = persistedDetail({
        snapshots: [
          { position: 0, source: "digraph{a}", format: "dot", kind: "baseline", createdAt: TIMESTAMP },
          { position: 1, source: "digraph{a;b}", format: "dot", kind: "incremental", createdAt: TIMESTAMP },
        ],
      });
      const next = applyPersistedSessionDetail(selected, 1, detail);
      expect(next.persistedSessionLoading).toBe(false);
      expect(next.persistedSessionDetail).toEqual(detail);
      expect(next.persistedSessionSnapshotIndex).toBe(1);
    });

    it('ignores a stale response for a selection the user already moved on from', () => {
      const selected = selectPersistedSession(baseState(), 1);
      const movedOn = selectPersistedSession(selected, 2);
      const next = applyPersistedSessionDetail(movedOn, 1, persistedDetail());
      expect(next).toBe(movedOn);
      expect(next.selectedPersistedSessionID).toBe(2);
    });

    it('clears the loading flag on a failed fetch without crashing', () => {
      const selected = selectPersistedSession(baseState(), 1);
      const next = applyPersistedSessionDetail(selected, 1, null);
      expect(next.persistedSessionLoading).toBe(false);
      expect(next.persistedSessionDetail).toBeNull();
    });
  });

  describe('applySourceSelection — session:<id>', () => {
    it('selects a persisted session optimistically', () => {
      const next = applySourceSelection(baseState(), "session:3");
      expect(next.selectedPersistedSessionID).toBe(3);
      expect(next.persistedSessionLoading).toBe(true);
    });

    it('falls back to live for a malformed session id', () => {
      const next = applySourceSelection(baseState(), "session:not-a-number");
      expect(next.selectedPersistedSessionID).toBeNull();
      expect(next.selectedCollectionID).toBeNull();
    });

    it('selecting live/frozen/collection clears a persisted-session selection', () => {
      const state: ViewerState = { ...baseState(), ...selectPersistedSession(baseState(), 1) };

      const live = applySourceSelection(state, "live");
      expect(live.selectedPersistedSessionID).toBeNull();

      const frozen = applySourceSelection(state, "frozen");
      expect(frozen.selectedPersistedSessionID).toBeNull();

      const withCollection: ViewerState = { ...state, pastCollections: [collection(5, [snapshot(1)])] };
      const coll = applySourceSelection(withCollection, "collection:5");
      expect(coll.selectedPersistedSessionID).toBeNull();
    });
  });

  describe('applySliderInput / applyTimelineStep in persisted-session mode', () => {
    function loadedState(): ViewerState {
      const selected = selectPersistedSession(baseState(), 1);
      return applyPersistedSessionDetail(selected, 1, persistedDetail({
        snapshots: [
          { position: 0, source: "digraph{a}", format: "dot", kind: "baseline", createdAt: TIMESTAMP },
          { position: 1, source: "digraph{a;b}", format: "dot", kind: "incremental", createdAt: TIMESTAMP },
          { position: 2, source: "digraph{a;b;c}", format: "dot", kind: "incremental", createdAt: TIMESTAMP },
        ],
      }));
    }

    it('scrubs within the loaded session via the slider', () => {
      const next = applySliderInput(loadedState(), "0");
      expect(next.persistedSessionSnapshotIndex).toBe(0);
    });

    it('clamps out-of-range slider input', () => {
      const next = applySliderInput(loadedState(), "99");
      expect(next.persistedSessionSnapshotIndex).toBe(2);
    });

    it('steps forward and backward', () => {
      const start = applySliderInput(loadedState(), "1");
      expect(applyTimelineStep(start, 1).persistedSessionSnapshotIndex).toBe(2);
      expect(applyTimelineStep(start, -1).persistedSessionSnapshotIndex).toBe(0);
    });

    it('is a no-op while still loading (no snapshots yet)', () => {
      const loading = selectPersistedSession(baseState(), 1);
      expect(applySliderInput(loading, "0").persistedSessionSnapshotIndex).toBe(0);
      expect(applyTimelineStep(loading, 1).persistedSessionSnapshotIndex).toBe(0);
    });
  });

  describe('getViewModel — persisted-session mode', () => {
    it('renders a loading placeholder while the fetch is in flight', () => {
      const state = selectPersistedSession(baseState(), 1);
      const vm = getViewModel(state, fmt);
      expect(vm.sourceValue).toBe("session:1");
      expect(vm.renderDot).toBeNull();
      expect(vm.timeline.sliderDisabled).toBe(true);
      expect(vm.timeline.modeText).toBe("Loading session…");
    });

    it('renders the selected snapshot once loaded', () => {
      const selected = selectPersistedSession(baseState(), 1);
      const state = applyPersistedSessionDetail(selected, 1, persistedDetail());
      const vm = getViewModel(state, fmt);
      expect(vm.renderDot).toBe("digraph{a}");
      expect(vm.renderFormat).toBe("dot");
      expect(vm.timeline.metaText).toContain("1 snapshots");
    });

    it('renders an empty-session message when the session has no snapshots', () => {
      const selected = selectPersistedSession(baseState(), 1);
      const state = applyPersistedSessionDetail(selected, 1, persistedDetail({ snapshots: [] }));
      const vm = getViewModel(state, fmt);
      expect(vm.renderDot).toBeNull();
      expect(vm.timeline.metaText).toBe("Session is empty");
    });
  });

  describe('setPersistedSessions', () => {
    it('replaces the listing without touching the current selection', () => {
      const state: ViewerState = {
        ...baseState(),
        pastCollections: [collection(5, [snapshot(1)])],
        selectedCollectionID: 5,
      };
      const next = setPersistedSessions(state, [persistedSession()]);
      expect(next.persistedSessions).toHaveLength(1);
      expect(next.selectedCollectionID).toBe(5);
    });
  });
});

describe('getWorktreeChangeStatus', () => {
  const main = { id: "main", path: "/p", label: "main", kind: 'main' as const, active: true, changedFiles: 2 };
  const feat = { id: "wt-feat", path: "/wt", label: "feat", kind: 'linked' as const, active: true, changedFiles: 3 };

  function payload(worktrees = [main, feat], workingSnapshots = [snapshot(1, "digraph{}", "main"), snapshot(2, "digraph{}", "wt-feat")]) {
    return { worktrees, workingSnapshots, pastCollections: [] };
  }

  it('treats the worktree on screen as seen and the others as unseen', () => {
    const state = mergePayload(baseState(), payload());
    expect(getWorktreeChangeStatus(state, "main")).toBe("seen");
    expect(getWorktreeChangeStatus(state, "wt-feat")).toBe("unseen");
  });

  it('keeps a just-opened worktree looking unseen until the user moves on', () => {
    const opened = selectWorktree(mergePayload(baseState(), payload()), "wt-feat");
    expect(getWorktreeChangeStatus(opened, "wt-feat")).toBe("unseen");

    const left = selectWorktree(opened, "main");
    expect(getWorktreeChangeStatus(left, "wt-feat")).toBe("seen");
  });

  it('counts a just-opened worktree as read once the user has stayed on it', () => {
    const opened = selectWorktree(mergePayload(baseState(), payload()), "wt-feat");
    expect(getWorktreeChangeStatus(opened, "wt-feat")).toBe("unseen");

    const stayed = clearUnseenOnEntry(opened, "wt-feat");
    expect(getWorktreeChangeStatus(stayed, "wt-feat")).toBe("seen");
  });

  it('ignores a dwell that fires after the user already moved on', () => {
    const opened = selectWorktree(mergePayload(baseState(), payload()), "wt-feat");
    const movedOn = selectWorktree(opened, "main");
    expect(clearUnseenOnEntry(movedOn, "wt-feat")).toBe(movedOn);
  });

  it('does not make a seen worktree look unseen when it is opened', () => {
    let state = selectWorktree(mergePayload(baseState(), payload()), "wt-feat");
    state = selectWorktree(state, "main");
    state = selectWorktree(state, "wt-feat");
    expect(getWorktreeChangeStatus(state, "wt-feat")).toBe("seen");
  });

  it('turns a seen worktree unseen again when newer changes arrive while it is off screen', () => {
    let state = selectWorktree(mergePayload(baseState(), payload()), "wt-feat");
    state = selectWorktree(state, "main");
    expect(getWorktreeChangeStatus(state, "wt-feat")).toBe("seen");

    state = mergePayload(state, payload([main, { ...feat, changedFiles: 5 }], [
      snapshot(1, "digraph{}", "main"),
      snapshot(2, "digraph{}", "wt-feat"),
      snapshot(3, "digraph{a}", "wt-feat"),
    ]));
    expect(getWorktreeChangeStatus(state, "wt-feat")).toBe("unseen");
  });

  it('keeps the selected worktree seen as new snapshots arrive', () => {
    let state = mergePayload(baseState(), payload());
    state = mergePayload(state, payload([main, feat], [
      snapshot(1, "digraph{}", "main"),
      snapshot(4, "digraph{b}", "main"),
      snapshot(2, "digraph{}", "wt-feat"),
    ]));
    expect(getWorktreeChangeStatus(state, "main")).toBe("seen");
  });

  it('has no status for a clean worktree', () => {
    const state = mergePayload(baseState(), payload([main, { ...feat, changedFiles: 0 }]));
    expect(getWorktreeChangeStatus(state, "wt-feat")).toBe("none");
  });

  it('has no status for a removed worktree', () => {
    const state = mergePayload(baseState(), payload([main, { ...feat, active: false }]));
    expect(getWorktreeChangeStatus(state, "wt-feat")).toBe("none");
  });

  it('has no status for an unknown worktree', () => {
    expect(getWorktreeChangeStatus(mergePayload(baseState(), payload()), "nope")).toBe("none");
  });
});
