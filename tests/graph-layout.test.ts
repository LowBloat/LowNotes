import { expect, test } from 'bun:test';
import { GraphLayout, centroid, groupsOf, outline } from '../src/lib/graph-layout';
import type { LinkEdge, VaultItem } from '../src/lib/types';

const note = (path: string): VaultItem => ({ path, name: path.split('/').at(-1)!, title: path, is_dir: false, size: 1, modified_ms: 1 });
const link = (source: string, target: string): LinkEdge => ({ source, target, origin: 'wikilink' });

function vault(folders: number, each: number) {
  const notes: VaultItem[] = [note('Start.md')], links: LinkEdge[] = [];
  for (let f = 0; f < folders; f++) for (let i = 0; i < each; i++) {
    notes.push(note(`Folder ${f}/${i}.md`));
    links.push(link(`Folder ${f}/${i}.md`, i ? `Folder ${f}/${Math.floor(i / 3)}.md` : 'Start.md'));
    if (i % 4 === 0) links.push(link(`Folder ${f}/${i}.md`, `Folder ${(f + 1) % folders}/${i}.md`));
  }
  return { notes, links };
}
function settled({ notes, links }: ReturnType<typeof vault>, pins = {}) {
  const layout = new GraphLayout();
  layout.update(notes, links, pins);
  while (layout.step());
  return layout;
}

test('notes do not cover each other and every folder has its own place', () => {
  const layout = settled(vault(8, 18));
  let near = Infinity;
  for (const a of layout.nodes) for (const b of layout.nodes) if (a.path < b.path) near = Math.min(near, Math.hypot(a.x - b.x, a.y - b.y) - a.r - b.r);
  expect(near).toBeGreaterThan(2);
  // Nearly all are closer to the middle of their own folder than to another one.
  const centers = layout.groups.map((group) => ({ group, ...centroid(layout.nodes.filter((node) => node.group === group)) }));
  const strays = layout.nodes.filter((node) => node.group && centers.reduce((best, center) =>
    Math.hypot(center.x - node.x, center.y - node.y) < Math.hypot(best.x - node.x, best.y - node.y) ? center : best).group !== node.group);
  expect(strays.length).toBeLessThan(layout.nodes.length * 0.03);
});

test('the same notes always give the same map, and pinned notes stay', () => {
  const data = vault(3, 9);
  const places = (layout: GraphLayout) => layout.nodes.map(({ x, y }) => [x, y]);
  expect(places(settled(data))).toEqual(places(settled(data)));
  const pinned = settled(data, { 'Folder 1/2.md': { x: 900, y: -900 } }).byPath.get('Folder 1/2.md')!;
  expect([pinned.x, pinned.y]).toEqual([900, -900]);
});

test('a new note does not move the map much, and nothing new does not move it at all', () => {
  const data = vault(4, 12);
  const layout = settled(data);
  const before = new Map(layout.nodes.map(({ path, x, y }) => [path, { x, y }]));
  expect(layout.update([...data.notes], [...data.links], {})).toBe(false);
  expect(layout.step()).toBe(false);
  expect(layout.update([...data.notes, note('Folder 0/new.md')], [...data.links, link('Folder 0/new.md', 'Folder 0/0.md')], {})).toBe(true);
  while (layout.step());
  const moved = layout.nodes.filter(({ path }) => before.has(path)).map(({ path, x, y }) => Math.hypot(x - before.get(path)!.x, y - before.get(path)!.y));
  expect(moved.sort((a, b) => a - b)[Math.floor(moved.length / 2)]).toBeLessThan(40);
});

test('odd vaults: empty, one note, no links, notes in the same place', () => {
  for (const notes of [[], [note('a.md')], Array.from({ length: 40 }, (_, i) => note(`${i}.md`))]) {
    const layout = settled({ notes, links: [link('a.md', 'a.md'), link('a.md', 'gone.md')] });
    expect(layout.links).toEqual([]);
    expect(layout.nodes.every(({ x, y }) => Number.isFinite(x) && Number.isFinite(y))).toBe(true);
  }
  const same = new GraphLayout();
  same.update([note('a.md'), note('b.md'), note('c.md')], [link('a.md', 'b.md'), link('b.md', 'a.md')], {});
  for (const node of same.nodes) node.x = node.y = 5;
  expect(same.links).toHaveLength(1);
  while (same.step());
  expect(same.nodes.every(({ x, y }) => Number.isFinite(x) && Number.isFinite(y))).toBe(true);
});

test('the groups are the first folders that differ', () => {
  const groups = (...paths: string[]) => [...groupsOf(paths.map(note)).values()];
  expect(groups('a/x.md', 'b/c/y.md', 'z.md')).toEqual(['a', 'b', '']);
  expect(groups('all/a/x.md', 'all/b/y.md', 'z.md')).toEqual(['all/a', 'all/b', '']);
  expect(groups('all/x.md', 'all/b/y.md')).toEqual(['all', 'all']);
});

test('the outline has every note of a folder, except one taken far away', () => {
  const layout = settled(vault(1, 20));
  const nodes = layout.nodes.filter((node) => node.group);
  const inside = (x: number, y: number, shape: { x: number; y: number }[]) => shape.every((a, i) => {
    const b = shape[(i + 1) % shape.length];
    return (b.x - a.x) * (y - a.y) - (b.y - a.y) * (x - a.x) >= 0;
  });
  nodes[3].x += 5000;
  const shape = outline(nodes, 20);
  expect(nodes.map((node) => inside(node.x, node.y, shape))).toEqual(nodes.map((_, i) => i !== 3));
});

test('thousands of notes take a short step', () => {
  const layout = new GraphLayout();
  const data = vault(20, 150);
  layout.update(data.notes, data.links, {});
  layout.step();
  const started = performance.now();
  for (let i = 0; i < 5; i++) layout.step();
  expect((performance.now() - started) / 5).toBeLessThan(150);
});
