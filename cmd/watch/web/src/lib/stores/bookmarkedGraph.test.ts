/// <reference types="vite/client" />
import { get } from 'svelte/store';
import { afterEach, expect, it, vi } from 'vitest';
import { normalizeGraphStreamPayload } from '../protocol/viewerProtocol';

const fixtures = import.meta.glob<string>('../../../../testdata/protocol/snapshots/bookmarked_graph/*.snapshot', {
  eager: true,
  query: '?raw',
  import: 'default',
});
const cases = Object.entries(fixtures).map(([path, data]) => ({ name: path.split('/').pop(), data }));
expect(cases.length).toBeGreaterThan(0);

const timestamp = '2026-02-12T10:00:00Z';
const graph = (id: number, value: number) => ({ id, timestamp, worktreeId: 'main', dot: `digraph g${value} {}` });
type Collection = { id: number; snapshots: ReturnType<typeof graph>[]; worktreeId: string; timestamp: string };
const collection = (id: number, snapshots: ReturnType<typeof graph>[]): Collection => ({
  id, snapshots, worktreeId: 'main', timestamp,
});

function payload(run: number, workingSnapshots: ReturnType<typeof graph>[], pastCollections: Collection[] = []) {
  return normalizeGraphStreamPayload({
    streamId: `run-${run}`,
    worktrees: [{ id: 'main', kind: 'main', active: true }],
    workingSnapshots,
    pastCollections,
  });
}

async function openViewer(location: URL) {
  vi.stubGlobal('window', { location });
  vi.stubGlobal('history', {
    state: null,
    replaceState: (_state: unknown, _title: string, pathname: string) => {
      location.href = new URL(pathname, location).href;
    },
  });
  vi.stubGlobal('fetch', vi.fn(async () => Response.json([])));
  vi.resetModules();
  return await import('./graphStore');
}

afterEach(() => vi.unstubAllGlobals());

it.each(cases)('reopens the graph predicted by Buttermilk for $name', async ({ name, data }) => {
  const bookmark = /restore\(\(run = (\d+), snapshot = (\d+)\), (\d+),/.exec(data);
  const expected = /^  returns (\d+)$/m.exec(data)?.[1];
  if (bookmark === null || expected === undefined) {
    throw new Error(`Invalid Buttermilk bookmark snapshot: ${data}`);
  }
  const previousRun = Number(bookmark[1]);
  const snapshotID = Number(bookmark[2]);
  const nextRun = Number(bookmark[3]);
  const archived = name === 'reloadRetainedArchive.snapshot' || name === 'reloadReusedArchiveID.snapshot';
  const original = await openViewer(new URL('http://watch.test/#graph'));
  const history = [graph(1, 101), graph(2, 102)];
  original.graphStore.mergePayload(archived
    ? payload(previousRun, [graph(3, 103)], [collection(1, history)])
    : payload(previousRun, [...history, graph(3, 103)]));
  if (archived) {
    original.graphStore.onSourceChange('collection:1');
  }
  original.graphStore.onSliderInput(String(snapshotID - 1));
  expect(get(original.viewModel).renderDot).toBe(`digraph g10${snapshotID} {}`);
  const link = new URL(window.location.href);
  expect(link.search).not.toBe('');
  expect(link.hash).toBe('#graph');

  const reopened = await openViewer(link);
  const working: ReturnType<typeof graph>[] = [];
  const archive: ReturnType<typeof graph>[] = [];
  for (const row of data.matchAll(/\(collection = (\d+), id = (\d+), graph = (\d+)\)/g)) {
    const snapshot = graph(Number(row[2]), Number(row[3]));
    (row[1] === '0' ? working : archive).push(snapshot);
  }
  reopened.graphStore.mergePayload(payload(nextRun, working, archive.length ? [collection(1, archive)] : []));
  expect(get(reopened.viewModel).renderDot).toBe(`digraph g${expected} {}`);
});

it.each([
  'session=1&snapshot=0',
  'stream=run-1&snapshotId=1',
])('keeps the linked worktree when the URL cannot identify one of its graphs (%s)', async (selection) => {
  const location = new URL(`http://watch.test/?worktree=linked&${selection}`);
  const viewer = await openViewer(location);
  viewer.graphStore.mergePayload(normalizeGraphStreamPayload({
    streamId: 'run-1',
    worktrees: [
      { id: 'main', kind: 'main', active: true },
      { id: 'linked', kind: 'linked', active: true },
    ],
    workingSnapshots: [graph(1, 101), { ...graph(2, 102), worktreeId: 'linked' }],
    pastCollections: [],
  }));
  expect(get(viewer.graphStore).selectedWorktreeID).toBe('linked');
  expect(get(viewer.viewModel).renderDot).toBe('digraph g102 {}');
  expect(location.search).toBe('?worktree=linked');
});
