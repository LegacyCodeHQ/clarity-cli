/// <reference types="vite/client" />
import { get } from 'svelte/store';
import { afterEach, expect, it, vi } from 'vitest';
import { normalizeGraphStreamPayload } from '../protocol/viewerProtocol';
import { graphStore, viewModel } from './graphStore';

const model = import.meta.glob<string>('../../../../testdata/protocol/snapshots/reconnect_history/*.snapshot', {
  eager: true,
  query: '?raw',
  import: 'default',
});
const timestamp = '2026-02-12T10:00:00Z';
const openSession = { id: 1, worktreeId: 'main', runId: 1, number: 1, createdAt: timestamp };
const savedSession = { ...openSession, closedAt: timestamp, closedReason: 'committed', commitCount: 1 };
const savedGraph = 'digraph { saved; }';
const snapshot = { id: 1, worktreeId: 'main', timestamp, dot: savedGraph };
const graphEvent = (streamId: string, archived = false, sessionListRevision = 0) => normalizeGraphStreamPayload({
  streamId,
  sessionListRevision,
  worktrees: [{ id: 'main', kind: 'main', active: true }],
  workingSnapshots: archived || streamId !== 'before' ? [] : [snapshot],
  pastCollections: archived
    ? [{ id: 1, worktreeId: 'main', timestamp, snapshots: [snapshot], sessionId: 1 }]
    : [],
});

function expectHistory(scenario: string) {
  const path = `../../../../testdata/protocol/snapshots/reconnect_history/${scenario}.snapshot`;
  const expected = /^  returns (.+)$/m.exec(model[path] ?? '')?.[1];
  const options = get(viewModel).sourceOptions.filter(option => option.value !== 'live');
  const source = options[0]?.value.split(':')[0] ?? 'hidden';
  expect(`(entries = ${options.length}, source = ${source})`).toBe(expected);
}

afterEach(() => {
  graphStore.reset();
  vi.unstubAllGlobals();
});

it('keeps a saved session selectable after a restart of the graph stream', async () => {
  const fetch = vi.fn()
    .mockResolvedValueOnce(Response.json([openSession]))
    .mockResolvedValueOnce(Response.json([savedSession]))
    .mockResolvedValueOnce(Response.json({
      ...savedSession,
      snapshots: [{ position: 0, source: savedGraph, format: 'dot', kind: 'baseline', createdAt: timestamp }],
    }));
  vi.stubGlobal('fetch', fetch);

  graphStore.mergePayload(graphEvent('before'));
  await vi.waitFor(() => expect(get(graphStore).persistedSessions).toHaveLength(1));
  expectHistory('openSessionIsHidden');

  graphStore.mergePayload(graphEvent('before', true));
  graphStore.mergePayload(graphEvent('before', true));
  expectHistory('archiveAppearsInLiveStream');
  expect(fetch).toHaveBeenCalledTimes(1);

  graphStore.mergePayload(graphEvent('after'));
  await vi.waitFor(() => expectHistory('archiveRemainsSelectableAfterRestart'));
  expect(fetch.mock.calls).toEqual([['/sessions'], ['/sessions']]);
  graphStore.onSourceChange('session:1');
  await vi.waitFor(() => expect(get(viewModel).renderDot).toBe(savedGraph));
  expect(fetch).toHaveBeenLastCalledWith('/sessions/1');
});

it('shows an archive once when both the stream and the session list include it', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(Response.json([savedSession])));
  graphStore.mergePayload(graphEvent('before', true));
  await vi.waitFor(() => expect(get(graphStore).persistedSessions).toHaveLength(1));
  expectHistory('archiveAndCatalogShowOneEntry');
});

it('ignores a session list response from before the restart', async () => {
  let finishOldRequest!: (response: Response) => void;
  const oldRequest = new Promise<Response>(resolve => { finishOldRequest = resolve; });
  const fetch = vi.fn().mockReturnValueOnce(oldRequest)
    .mockResolvedValueOnce(Response.json([savedSession]));
  vi.stubGlobal('fetch', fetch);

  graphStore.mergePayload(graphEvent('before'));
  graphStore.mergePayload(graphEvent('after'));
  await vi.waitFor(() => expectHistory('archiveRemainsSelectableAfterRestart'));

  const staleResponse = Response.json([openSession]);
  const readStaleList = vi.spyOn(staleResponse, 'json').mockResolvedValue([openSession]);
  finishOldRequest(staleResponse);
  await vi.waitFor(() => expect(readStaleList).toHaveBeenCalledOnce());
  expectHistory('archiveRemainsSelectableAfterRestart');
});

it('refreshes saved history when a clean startup recovers an open session', async () => {
  const staleSession = { ...openSession, closedAt: timestamp, closedReason: 'stale' };
  const fetch = vi.fn()
    .mockResolvedValueOnce(Response.json([openSession]))
    .mockResolvedValueOnce(Response.json([staleSession]));
  vi.stubGlobal('fetch', fetch);

  graphStore.mergePayload(graphEvent('after'));
  await vi.waitFor(() => expect(get(graphStore).persistedSessions).toHaveLength(1));
  expectHistory('openSessionIsHidden');

  graphStore.mergePayload(graphEvent('after', false, 1));
  await vi.waitFor(() => expectHistory('archiveRemainsSelectableAfterRestart'));
  graphStore.mergePayload(graphEvent('after', false, 1));
  expect(fetch.mock.calls).toEqual([['/sessions'], ['/sessions']]);
});

it('opens saved graphs from a removed worktree after its tab is closed', async () => {
  const worktree = { ...openSession, worktreeId: 'wt-original', worktreeLabel: 'feature-review' };
  const saved = { ...worktree, closedAt: timestamp, closedReason: 'worktree_removed' };
  const graphs = ['digraph a {}', 'digraph b {}'];
  const fetch = vi.fn()
    .mockResolvedValueOnce(Response.json([worktree]))
    .mockResolvedValueOnce(Response.json([saved]))
    .mockResolvedValueOnce(Response.json({
      ...saved,
      snapshots: graphs.map((source, position) => ({ position, source, format: 'dot', createdAt: timestamp })),
    }));
  vi.stubGlobal('fetch', fetch);

  graphStore.mergePayload(normalizeGraphStreamPayload({
    streamId: 'watch',
    worktrees: [
      { id: 'main', kind: 'main', active: true },
      { id: 'wt-original', kind: 'linked', active: false },
    ],
  }));
  await vi.waitFor(() => expect(get(graphStore).persistedSessions).toHaveLength(1));
  expect(get(viewModel).sourceOptions.map(option => option.value)).toEqual(['live']);

  graphStore.mergePayload(normalizeGraphStreamPayload({
    streamId: 'watch',
    sessionListRevision: 1,
    worktrees: [{ id: 'main', kind: 'main', active: true }],
  }));
  await vi.waitFor(() => {
    const options = get(viewModel).sourceOptions;
    expect(options.map(option => option.value)).toEqual(['live', 'session:1']);
    expect(options[1]?.group).toBe('Removed worktree · feature-review');
  });
  graphStore.onSourceChange('session:1');
  await vi.waitFor(() => expect(get(viewModel).renderDot).toBe(graphs[1]));
  expect(get(viewModel).timeline.modeText).toBe('feature-review · Saved session #1');
  graphStore.onSliderInput('0');
  expect(get(viewModel).renderDot).toBe(graphs[0]);
  expect(get(graphStore).worktrees.map(w => w.id)).toEqual(['main']);
});
