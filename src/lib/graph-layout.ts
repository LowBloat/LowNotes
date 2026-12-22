import type { LinkEdge, VaultItem } from './types';

/** Where the notes go in the map: linked notes attract each other, all notes push
 * each other away, and the notes of a folder stay together, apart from the others.
 * One unit is one pixel at the natural size. */

export interface GraphNode {
  path: string;
  title: string;
  /** The folder it is drawn with, or '' when it has none. */
  group: string;
  degree: number;
  r: number;
  x: number; y: number;
  vx: number; vy: number;
  /** Put there by the user. */
  pinned: boolean;
}
export interface GraphLink { source: GraphNode; target: GraphNode; edge: LinkEdge }
export interface Point { x: number; y: number }

const GOLDEN_ANGLE = Math.PI * (3 - Math.sqrt(5));
const REPULSION = 520;
const FAR = 0.81; // (0.9)²: a square of notes this small from here acts as one
const NEAREST = 100;

/** The folder that says most about each note: the first one in which they differ. */
export function groupsOf(notes: VaultItem[]): Map<string, string> {
  const folders = notes.map((note) => note.path.split('/').slice(0, -1));
  let depth = 0;
  const inFolders = folders.filter((folder) => folder.length > 0);
  while (inFolders.length > 0 && inFolders.every((folder) => folder.length > depth + 1 && folder[depth] === inFolders[0][depth])) depth++;
  return new Map(notes.map((note, i) => [note.path, folders[i].slice(0, depth + 1).join('/')]));
}

export class GraphLayout {
  nodes: GraphNode[] = [];
  links: GraphLink[] = [];
  /** Folders with notes, by name. */
  groups: string[] = [];
  /** How much still moves, from 1 to 0. */
  alpha = 0;
  byPath = new Map<string, GraphNode>();
  neighbors = new Map<GraphNode, Set<GraphNode>>();
  private members: GraphNode[][] = [];
  private tree = new Quadtree();
  private signature = '';

  /** Takes in the notes and links as they are now. Those already in the map stay
   * where they are; returns whether anything else changed. */
  update(notes: VaultItem[], edges: LinkEdge[], pins: Record<string, Point>): boolean {
    const before = this.byPath;
    const groups = groupsOf(notes);
    this.groups = [...new Set(groups.values())].filter(Boolean).sort((a, b) => a.localeCompare(b));
    this.byPath = new Map(notes.map((note) => {
      const node = before.get(note.path);
      const next: GraphNode = { path: note.path, title: note.title || note.name, group: groups.get(note.path)!, degree: 0, r: 0,
        x: node?.x ?? NaN, y: node?.y ?? NaN, vx: 0, vy: 0, pinned: false };
      return [note.path, next];
    }));
    this.nodes = [...this.byPath.values()];
    const pairs = new Set<string>();
    this.links = [];
    this.neighbors = new Map(this.nodes.map((node) => [node, new Set()]));
    for (const edge of edges) {
      const source = this.byPath.get(edge.source), target = this.byPath.get(edge.target);
      if (!source || !target || source === target) continue;
      const pair = JSON.stringify([edge.source, edge.target].sort());
      if (pairs.has(pair)) continue; // both ways is one line
      pairs.add(pair);
      this.links.push({ source, target, edge });
      this.neighbors.get(source)!.add(target);
      this.neighbors.get(target)!.add(source);
    }
    for (const node of this.nodes) {
      node.degree = this.neighbors.get(node)!.size;
      node.r = 5 + Math.min(Math.sqrt(node.degree) * 2.2, 13);
    }
    this.members = this.groups.map((group) => this.nodes.filter((node) => node.group === group));
    this.place();
    for (const node of this.nodes) {
      const pin = pins[node.path];
      if (pin) { node.x = pin.x; node.y = pin.y; node.pinned = true; }
    }
    const signature = [...pairs].sort().join();
    const changed = signature !== this.signature || before.size !== this.byPath.size || this.nodes.some((node) => !before.has(node.path));
    this.signature = signature;
    // A few new notes only make room for themselves.
    if (changed) this.alpha = Math.max(this.alpha, before.size === 0 ? 1 : 0.3);
    return changed;
  }

  /** Gives a place to the notes that have none: next to a linked note, or else with
   * their folder. The same notes always begin in the same places. */
  private place() {
    const ring = 60 * Math.sqrt(this.nodes.length) + 60;
    const spiral = (center: Point, i: number) => {
      const distance = 26 * Math.sqrt(i + 0.5);
      return { x: center.x + distance * Math.cos(i * GOLDEN_ANGLE), y: center.y + distance * Math.sin(i * GOLDEN_ANGLE) };
    };
    const centers = new Map(this.groups.map((group, g) => {
      const angle = (2 * Math.PI * g) / this.groups.length - Math.PI / 2;
      const placed = this.members[g].filter((node) => !Number.isNaN(node.x));
      return [group, placed.length ? centroid(placed) : this.groups.length === 1 ? { x: 0, y: 0 } : { x: ring * 1.25 * Math.cos(angle), y: ring * 0.8 * Math.sin(angle) }];
    }));
    centers.set('', { x: 0, y: 0 });
    const known = new Set(this.nodes.filter((node) => !Number.isNaN(node.x)));
    const count = new Map<string, number>();
    for (const node of this.nodes) {
      if (known.has(node)) continue;
      const i = (count.get(node.group) ?? 0);
      count.set(node.group, i + 1);
      const friend = [...this.neighbors.get(node)!].find((other) => known.has(other));
      Object.assign(node, spiral(friend ?? centers.get(node.group)!, i + (friend ? 2 : 0)));
    }
  }

  /** One step. Returns whether there is another. */
  step(held: GraphNode | null = null): boolean {
    if (this.alpha < 0.004) { this.alpha = 0; return false; }
    const { alpha, nodes } = this;
    this.alpha *= 0.977;

    this.tree.build(nodes);
    for (const node of nodes) this.tree.push(node, alpha);

    for (const { source, target } of this.links) {
      const together = source.group === target.group;
      const dx = target.x + target.vx - source.x - source.vx, dy = target.y + target.vy - source.y - source.vy;
      const distance = Math.hypot(dx, dy) || 1;
      const strength = (together ? 0.55 : 0.05) / Math.min(source.degree, target.degree);
      const pull = ((distance - (together ? 38 : 120) - source.r - target.r) / distance) * strength * alpha;
      const share = source.degree / (source.degree + target.degree);
      target.vx -= dx * pull * share; target.vy -= dy * pull * share;
      source.vx += dx * pull * (1 - share); source.vy += dy * pull * (1 - share);
    }

    // Folders: the notes of each stay together, and away from the other folders.
    const discs = this.members.map((members) => {
      const center = centroid(members);
      for (const node of members) {
        node.vx += (center.x - node.x) * 0.09 * alpha;
        node.vy += (center.y - node.y) * 0.09 * alpha;
      }
      const spread = members.reduce((sum, node) => sum + (node.x - center.x) ** 2 + (node.y - center.y) ** 2, 0) / members.length;
      return { ...center, r: Math.sqrt(spread) * 1.45 + 45 };
    });
    for (let a = 0; a < discs.length; a++) for (let b = a + 1; b < discs.length; b++) {
      const dx = discs[b].x - discs[a].x, dy = discs[b].y - discs[a].y;
      const distance = Math.hypot(dx, dy) || 1;
      const overlap = discs[a].r + discs[b].r - distance;
      if (overlap <= 0) continue;
      const push = (overlap / distance) * 0.22 * Math.max(alpha, 0.1);
      const share = this.members[b].length / (this.members[a].length + this.members[b].length);
      for (const node of this.members[a]) { node.vx -= dx * push * share; node.vy -= dy * push * share; }
      for (const node of this.members[b]) { node.vx += dx * push * (1 - share); node.vy += dy * push * (1 - share); }
    }

    this.separate();
    for (const node of nodes) {
      // Wider than high, as windows are.
      node.vx = (node.vx - node.x * 0.013 * alpha) * 0.6;
      node.vy = (node.vy - node.y * 0.024 * alpha) * 0.6;
      if (node.pinned || node === held) { node.vx = node.vy = 0; continue; }
      node.x += node.vx;
      node.y += node.vy;
    }
    return true;
  }

  /** Notes never cover each other, and leave some room for the names. */
  private separate() {
    const size = 60;
    const cells = new Map<number, GraphNode[]>();
    const cell = (x: number, y: number) => (Math.floor(x / size) + 32768) * 65536 + Math.floor(y / size) + 32768;
    for (const node of this.nodes) {
      const key = cell(node.x, node.y);
      const others = cells.get(key);
      if (others) others.push(node); else cells.set(key, [node]);
    }
    for (const node of this.nodes) {
      for (let i = -1; i <= 1; i++) for (let j = -1; j <= 1; j++) {
        for (const other of cells.get(cell(node.x + i * size, node.y + j * size)) ?? []) {
          if (other.path <= node.path) continue;
          const dx = other.x + other.vx - node.x - node.vx, dy = other.y + other.vy - node.y - node.vy;
          const distance = Math.hypot(dx, dy) || 0.01;
          const overlap = node.r + other.r + 10 - distance;
          if (overlap <= 0) continue;
          const push = (overlap / distance) * 0.4;
          node.vx -= dx * push; node.vy -= dy * push;
          other.vx += dx * push; other.vy += dy * push;
        }
      }
    }
  }
}

export function centroid(nodes: Point[]): Point {
  let x = 0, y = 0;
  for (const node of nodes) { x += node.x; y += node.y; }
  return { x: x / nodes.length, y: y / nodes.length };
}

/** Barnes–Hut: far away notes push as one, so thousands of them remain fast. */
class Quadtree {
  // For each square: its mass, center of mass, side and first of four children,
  // which is 0 for a leaf.
  private mass: number[] = [];
  private cx: number[] = [];
  private cy: number[] = [];
  private side: number[] = [];
  private child: number[] = [];
  private stack: number[] = [];

  build(nodes: GraphNode[]) {
    let minX = Infinity, minY = Infinity, maxX = -Infinity, maxY = -Infinity;
    for (const { x, y } of nodes) {
      minX = Math.min(minX, x); maxX = Math.max(maxX, x); minY = Math.min(minY, y); maxY = Math.max(maxY, y);
    }
    this.mass.length = this.cx.length = this.cy.length = this.side.length = this.child.length = 0;
    this.add(Math.max(maxX - minX, maxY - minY, 1));
    this.fill(0, nodes, minX, minY, 0);
  }

  private add(side: number): number {
    this.mass.push(0); this.cx.push(0); this.cy.push(0); this.child.push(0);
    return this.side.push(side) - 1;
  }

  private fill(square: number, nodes: GraphNode[], left: number, top: number, depth: number) {
    const center = nodes.length ? centroid(nodes) : { x: 0, y: 0 };
    this.mass[square] = nodes.length; this.cx[square] = center.x; this.cy[square] = center.y;
    if (nodes.length < 2 || depth > 24) return;
    const half = this.side[square] / 2;
    const parts: GraphNode[][] = [[], [], [], []];
    for (const node of nodes) parts[(node.x >= left + half ? 1 : 0) + (node.y >= top + half ? 2 : 0)].push(node);
    const first = this.add(half); this.add(half); this.add(half); this.add(half);
    this.child[square] = first;
    parts.forEach((part, i) => this.fill(first + i, part, left + (i & 1 ? half : 0), top + (i & 2 ? half : 0), depth + 1));
  }

  push(node: GraphNode, alpha: number) {
    const { stack } = this;
    stack.push(0);
    while (stack.length) {
      const square = stack.pop()!;
      const mass = this.mass[square];
      if (!mass) continue;
      const dx = node.x - this.cx[square], dy = node.y - this.cy[square];
      const squared = dx * dx + dy * dy;
      const first = this.child[square];
      if (first && this.side[square] ** 2 > FAR * squared) {
        stack.push(first, first + 1, first + 2, first + 3);
        continue;
      }
      if (squared === 0) continue; // itself
      const force = (REPULSION * mass * alpha) / Math.max(squared, NEAREST);
      node.vx += dx * force / 10;
      node.vy += dy * force / 10;
    }
  }
}

/** The outline of a folder: a soft shape around its notes, without the ones that
 * the user or their links took far away. */
export function outline(nodes: GraphNode[], margin: number): Point[] {
  if (nodes.length < 3) return [];
  const center = centroid(nodes);
  const distances = nodes.map((node) => Math.hypot(node.x - center.x, node.y - center.y));
  const usual = Math.sqrt(distances.reduce((sum, distance) => sum + distance * distance, 0) / nodes.length);
  const points: Point[] = [];
  nodes.forEach((node, i) => {
    if (distances[i] > usual * 2.2) return;
    for (let k = 0; k < 12; k++) {
      const angle = (k * Math.PI) / 6;
      points.push({ x: node.x + (node.r + margin) * Math.cos(angle), y: node.y + (node.r + margin) * Math.sin(angle) });
    }
  });
  points.sort((a, b) => a.x - b.x || a.y - b.y);
  const half = (list: Point[]) => {
    const hull: Point[] = [];
    for (const point of list) {
      while (hull.length > 1) {
        const a = hull[hull.length - 2], b = hull[hull.length - 1];
        if ((b.x - a.x) * (point.y - a.y) - (b.y - a.y) * (point.x - a.x) > 0) break;
        hull.pop();
      }
      hull.push(point);
    }
    return hull.slice(0, -1);
  };
  return [...half(points), ...half(points.reverse())];
}
