import { GraphLayout, outline, type GraphNode, type Point } from './graph-layout';

/** Draws the map and moves over it. The component around it has the controls. */

/** One color for each of the largest folders, in light and dark. Their order keeps
 * neighbors apart also for color-blind eyes; more folders than these are gray, as
 * colors that repeat would say that two folders are one. The name is always there. */
const FOLDER_COLORS = {
  light: ['#257de0', '#f47230', '#00b894', '#f2a600', '#ee7fac', '#008a17', '#6a4ce2', '#ec4647'],
  dark: ['#338ced', '#e76624', '#00a888', '#d28e05', '#e24d8b', '#0aac23', '#9887ef', '#eb6263'],
};
const MIN_SCALE = 0.08, MAX_SCALE = 4;
const NAME_SIZE = 12;
const FADE_MS = 160;

interface Box { x: number; y: number; w: number; h: number }
interface Ink { background: string; text: string; muted: string; dim: string; accent: string; success: string; font: string; folders: string[] }
export interface CanvasEvents {
  onSelect: (path: string | null) => void;
  onOpen: (path: string) => void;
  /** Zoom, in percent of the whole map in view. */
  onZoom: (percent: number) => void;
  onMoved: (path: string, point: Point) => void;
}

export class GraphCanvas {
  readonly layout = new GraphLayout();
  private context: CanvasRenderingContext2D;
  private view = { x: 0, y: 0, scale: 1 };
  private target: { x: number; y: number; scale: number } | null = null;
  /** The whole map is kept in view until the user moves it. */
  private follow = true;
  private width = 0;
  private height = 0;
  private ink!: Ink;
  private colors = new Map<string, string>();
  private hovered: GraphNode | null = null;
  private selected: string | null = null;
  private matches: Set<string> | null = null;
  private linkSource: string | null = null;
  private linking = false;
  private pointer: Point | null = null;
  private gesture: { id: number; node: GraphNode | null; from: Point; start: Point; moved: boolean } | null = null;
  /** What stands out, and how much: it fades when the pointer moves on. */
  private focus = new Set<GraphNode>();
  private focusCenter: GraphNode | null = null;
  private strength = 0;
  private named = new Map<string, number>();
  private widths = new Map<string, number>();
  private frame = 0;
  private lastFrame = 0;
  private stops: Array<() => void> = [];
  private readonly calm = matchMedia('(prefers-reduced-motion: reduce)').matches;

  constructor(private canvas: HTMLCanvasElement, private events: CanvasEvents) {
    this.context = canvas.getContext('2d')!;
    this.readInk();
    const sizes = new ResizeObserver(() => this.resize());
    sizes.observe(canvas);
    const theme = new MutationObserver(() => { this.readInk(); this.draw(); });
    theme.observe(document.documentElement, { attributes: true });
    const on = <K extends keyof HTMLElementEventMap>(name: K, run: (event: HTMLElementEventMap[K]) => void) => {
      canvas.addEventListener(name, run, { passive: false });
      this.stops.push(() => canvas.removeEventListener(name, run));
    };
    on('pointerdown', (event) => this.down(event));
    on('pointermove', (event) => this.move(event));
    on('pointerup', (event) => this.up(event));
    on('pointercancel', (event) => this.up(event));
    on('pointerleave', () => { this.pointer = null; this.hover(null); });
    on('dblclick', (event) => { const node = this.at(this.local(event)); if (node && !this.linking) this.events.onOpen(node.path); });
    on('wheel', (event) => {
      event.preventDefault();
      const lines = event.deltaMode === WheelEvent.DOM_DELTA_LINE ? 33 : 1;
      this.zoom(Math.exp(-event.deltaY * lines * 0.0016), this.local(event), true);
    });
    on('keydown', (event) => this.key(event));
    void document.fonts?.ready.then(() => { this.widths.clear(); this.draw(); });
    this.stops.push(() => sizes.disconnect(), () => theme.disconnect(), () => cancelAnimationFrame(this.frame));
    this.resize();
  }

  destroy() { for (const stop of this.stops) stop(); }

  update(...[notes, links, pins]: Parameters<GraphLayout['update']>) {
    const first = this.layout.nodes.length === 0;
    const changed = this.layout.update(notes, links, pins);
    this.hovered = this.hovered && (this.layout.byPath.get(this.hovered.path) ?? null);
    if (this.gesture?.node) this.gesture.node = this.layout.byPath.get(this.gesture.node.path) ?? null;
    this.paintFolders();
    this.refocus();
    if (changed) {
      // Most of the way at once, so that the map opens nearly in place.
      const until = performance.now() + (first ? 250 : 0);
      while (this.calm || performance.now() < until) if (!this.layout.step()) break;
    }
    this.draw();
  }

  /** Lets go of every place chosen by the user, and arranges the map again. */
  rearrange(...args: Parameters<GraphLayout['update']>) {
    this.layout.byPath = new Map();
    this.layout.nodes = [];
    this.follow = true;
    this.target = null;
    this.update(...args);
  }

  select(path: string | null) { this.selected = path; this.refocus(); this.draw(); }
  search(paths: Set<string> | null) { this.matches = paths; this.draw(); }
  link(active: boolean, source: string | null) { this.linking = active; this.linkSource = source; this.refocus(); this.draw(); }

  /** Brings a note to the middle, near enough to read the names around it. */
  show(path: string) {
    const node = this.layout.byPath.get(path);
    if (!node) return;
    this.follow = false;
    this.go({ x: node.x, y: node.y, scale: Math.max(this.view.scale, 1.1) });
  }
  showAll() { this.follow = true; this.go(this.whole()); }
  zoom(factor: number, anchor: Point = { x: this.width / 2, y: this.height / 2 }, now = false) {
    const from = this.target && !now ? this.target : this.view;
    const scale = Math.max(MIN_SCALE, Math.min(MAX_SCALE, from.scale * factor));
    const dx = anchor.x - this.width / 2, dy = anchor.y - this.height / 2;
    const to = { x: from.x + dx / from.scale - dx / scale, y: from.y + dy / from.scale - dy / scale, scale };
    this.follow = false;
    if (now) { this.target = null; this.view = to; this.draw(); } else this.go(to);
  }

  // ---- What the user does ----

  private local(event: MouseEvent): Point {
    const box = this.canvas.getBoundingClientRect();
    // The interface may be zoomed, which scales the box and not the inside.
    return { x: (event.clientX - box.left) * (this.width / box.width), y: (event.clientY - box.top) * (this.height / box.height) };
  }
  private toMap(point: Point): Point {
    return { x: (point.x - this.width / 2) / this.view.scale + this.view.x, y: (point.y - this.height / 2) / this.view.scale + this.view.y };
  }
  private toScreen(point: Point): Point {
    return { x: (point.x - this.view.x) * this.view.scale + this.width / 2, y: (point.y - this.view.y) * this.view.scale + this.height / 2 };
  }
  private at(point: Point): GraphNode | null {
    const { x, y } = this.toMap(point);
    let best: GraphNode | null = null, nearest = 7 / this.view.scale; // easier to hit than it looks
    for (const node of this.layout.nodes) {
      const distance = Math.hypot(node.x - x, node.y - y) - this.radius(node);
      if (distance < nearest) { best = node; nearest = distance; }
    }
    return best;
  }

  private down(event: PointerEvent) {
    if (event.button !== 0 || this.gesture) return;
    const from = this.local(event), node = this.at(from);
    this.gesture = { id: event.pointerId, node, from, start: node ? { x: node.x, y: node.y } : { x: this.view.x, y: this.view.y }, moved: false };
    this.canvas.setPointerCapture(event.pointerId);
  }
  private move(event: PointerEvent) {
    const point = this.pointer = this.local(event);
    const { gesture } = this;
    if (!gesture || gesture.id !== event.pointerId) {
      this.hover(this.at(point));
      if (this.linkSource) this.draw();
      return;
    }
    const dx = point.x - gesture.from.x, dy = point.y - gesture.from.y;
    if (!gesture.moved && Math.hypot(dx, dy) < 4) return;
    if (!gesture.moved) { gesture.moved = true; this.follow = false; this.target = null; this.cursor(); }
    if (gesture.node) {
      gesture.node.x = gesture.start.x + dx / this.view.scale;
      gesture.node.y = gesture.start.y + dy / this.view.scale;
      this.layout.alpha = Math.max(this.layout.alpha, 0.12); // the others make room
    } else {
      this.view.x = gesture.start.x - dx / this.view.scale;
      this.view.y = gesture.start.y - dy / this.view.scale;
    }
    this.draw();
  }
  private up(event: PointerEvent) {
    const { gesture } = this;
    if (!gesture || gesture.id !== event.pointerId) return;
    this.gesture = null;
    if (this.canvas.hasPointerCapture(event.pointerId)) this.canvas.releasePointerCapture(event.pointerId);
    this.cursor();
    if (gesture.moved) {
      if (gesture.node) { gesture.node.pinned = true; this.events.onMoved(gesture.node.path, { x: gesture.node.x, y: gesture.node.y }); }
    } else if (event.type === 'pointerup') this.events.onSelect(gesture.node?.path ?? null);
  }
  private key(event: KeyboardEvent) {
    if (event.ctrlKey || event.metaKey || event.altKey) return;
    const step = 60 / this.view.scale;
    const pan = (x: number, y: number) => { this.follow = false; const from = this.target ?? this.view; this.go({ x: from.x + x, y: from.y + y, scale: from.scale }); };
    const actions: Record<string, () => void> = {
      ArrowLeft: () => pan(-step, 0), ArrowRight: () => pan(step, 0), ArrowUp: () => pan(0, -step), ArrowDown: () => pan(0, step),
      '+': () => this.zoom(1.25), '=': () => this.zoom(1.25), '-': () => this.zoom(0.8), '0': () => this.showAll(),
      Enter: () => { if (this.selected) this.events.onOpen(this.selected); },
      Escape: () => this.events.onSelect(null),
    };
    const run = actions[event.key];
    if (run) { event.preventDefault(); run(); }
  }

  private hover(node: GraphNode | null) {
    if (node === this.hovered) return;
    this.hovered = node;
    this.cursor();
    this.refocus();
    this.draw();
  }
  private cursor() {
    this.canvas.style.cursor = this.gesture?.moved ? 'grabbing' : this.hovered ? 'pointer' : this.linking ? 'crosshair' : 'grab';
  }
  private refocus() {
    const { layout } = this;
    const center = this.hovered ?? layout.byPath.get(this.linkSource ?? this.selected ?? '') ?? null;
    if (center) this.focus = new Set([center, ...layout.neighbors.get(center)!]);
    else if (this.focusCenter && !layout.byPath.has(this.focusCenter.path)) this.focus = new Set();
    this.focusCenter = center;
  }

  // ---- Drawing ----

  private readInk() {
    const style = getComputedStyle(document.documentElement);
    const color = (name: string) => style.getPropertyValue(name).trim();
    this.ink = {
      background: color('--bg-main'), text: color('--text-main'), muted: color('--text-muted'), dim: color('--text-dim'),
      accent: color('--accent'), success: color('--success'), font: getComputedStyle(this.canvas).fontFamily,
      folders: FOLDER_COLORS[document.documentElement.dataset.theme === 'dark' ? 'dark' : 'light'],
    };
    this.paintFolders();
  }
  private paintFolders() {
    const { groups, nodes } = this.layout;
    const count = new Map<string, number>();
    for (const node of nodes) count.set(node.group, (count.get(node.group) ?? 0) + 1);
    const largest = new Set([...groups].sort((a, b) => count.get(b)! - count.get(a)! || a.localeCompare(b)).slice(0, this.ink.folders.length));
    // One folder alone needs no color to tell it from others.
    const colored = groups.length > 1 ? groups.filter((group) => largest.has(group)) : [];
    this.colors = new Map(colored.map((group, i) => [group, this.ink.folders[i]]));
  }
  private color(node: GraphNode) { return this.colors.get(node.group) ?? (this.layout.groups.length > 1 ? this.ink.dim : this.ink.accent); }

  private resize() {
    this.width = this.canvas.clientWidth;
    this.height = this.canvas.clientHeight;
    const ratio = window.devicePixelRatio || 1;
    this.canvas.width = Math.round(this.width * ratio);
    this.canvas.height = Math.round(this.height * ratio);
    if (this.width) { cancelAnimationFrame(this.frame); this.frame = 0; this.render(performance.now()); } // no empty frame
  }

  private whole() {
    let minX = Infinity, minY = Infinity, maxX = -Infinity, maxY = -Infinity;
    for (const { x, y, r } of this.layout.nodes) {
      minX = Math.min(minX, x - r); maxX = Math.max(maxX, x + r); minY = Math.min(minY, y - r); maxY = Math.max(maxY, y + r);
    }
    if (minX > maxX) return { x: 0, y: 0, scale: 1 };
    const scale = Math.min((this.width - Math.min(220, this.width / 4)) / (maxX - minX), (this.height - 150) / (maxY - minY), 1.4);
    return { x: (minX + maxX) / 2, y: (minY + maxY) / 2 - 8 / Math.max(scale, MIN_SCALE), scale: Math.max(MIN_SCALE, scale) };
  }
  private go(to: { x: number; y: number; scale: number }) {
    if (this.calm) this.view = to; else this.target = to;
    this.draw();
  }

  private draw() {
    if (!this.frame) this.frame = requestAnimationFrame((now) => { this.frame = 0; this.render(now); });
  }

  /** In the map; from far away a note is still large enough to see. */
  private radius(node: GraphNode) { return Math.max(node.r, 2.6 / this.view.scale); }

  private render(now: number) {
    if (!this.width || !this.height) return;
    const elapsed = Math.min(now - this.lastFrame, 50);
    this.lastFrame = now;
    const { context: c, layout, ink } = this;

    let moving = layout.step(this.gesture?.moved ? this.gesture.node : null);
    if (this.follow && !this.target) {
      this.view = this.whole();
    } else if (this.target) {
      if (this.follow) this.target = this.whole();
      const part = 1 - Math.exp(-elapsed / 70), { target, view } = this;
      view.x += (target.x - view.x) * part; view.y += (target.y - view.y) * part;
      view.scale *= (target.scale / view.scale) ** part;
      if (Math.hypot(target.x - view.x, target.y - view.y) * view.scale < 0.4 && Math.abs(target.scale / view.scale - 1) < 0.002) {
        this.view = target; this.target = null;
      } else moving = true;
    }
    this.events.onZoom(Math.round((this.view.scale / this.whole().scale) * 100));
    const wanted = this.focusCenter ? 1 : 0;
    if (this.strength !== wanted) {
      this.strength = this.calm ? wanted : wanted ? Math.min(1, this.strength + elapsed / FADE_MS) : Math.max(0, this.strength - elapsed / FADE_MS);
      moving = true;
    }

    const { scale } = this.view, ratio = window.devicePixelRatio || 1;
    const faded = (node: GraphNode) => this.matches ? (this.matches.has(node.path) ? 1 : 0.12) : this.focus.has(node) ? 1 : 1 - 0.8 * this.strength;
    c.setTransform(ratio, 0, 0, ratio, 0, 0);
    c.globalAlpha = 1;
    c.fillStyle = ink.background;
    c.fillRect(0, 0, this.width, this.height);
    c.setTransform(ratio * scale, 0, 0, ratio * scale, ratio * (this.width / 2 - this.view.x * scale), ratio * (this.height / 2 - this.view.y * scale));

    // The folders, as soft areas with their name.
    const folders: Array<{ name: string; top: Point; color: string }> = [];
    const quiet = this.matches ? 0.4 : 1 - 0.45 * this.strength;
    if (layout.groups.length > 1) for (const group of layout.groups) {
      const shape = outline(layout.nodes.filter((node) => node.group === group), 20);
      if (!shape.length) continue;
      const color = this.colors.get(group) ?? ink.dim;
      c.beginPath();
      shape.forEach((point, i) => {
        const next = shape[(i + 1) % shape.length], middle = { x: (point.x + next.x) / 2, y: (point.y + next.y) / 2 };
        if (i === 0) { const last = shape[shape.length - 1]; c.moveTo((last.x + point.x) / 2, (last.y + point.y) / 2); }
        c.quadraticCurveTo(point.x, point.y, middle.x, middle.y);
      });
      c.fillStyle = c.strokeStyle = color;
      c.globalAlpha = 0.09 * quiet; c.fill();
      c.globalAlpha = 0.28 * quiet; c.lineWidth = 1 / scale; c.stroke();
      const top = shape.reduce((a, b) => (b.y < a.y ? b : a));
      folders.push({ name: group.split('/').at(-1)!, top, color });
    }

    // The links: those between folders are quieter, or they would be all one sees.
    const line = (a: Point, b: Point, bend: number) => {
      c.beginPath();
      c.moveTo(a.x, a.y);
      c.quadraticCurveTo((a.x + b.x) / 2 - (b.y - a.y) * bend, (a.y + b.y) / 2 + (b.x - a.x) * bend, b.x, b.y);
      c.stroke();
    };
    const near: typeof layout.links = [];
    for (const link of layout.links) {
      const { source, target } = link;
      if (this.focusCenter && (source === this.focusCenter || target === this.focusCenter)) { near.push(link); continue; }
      const together = source.group === target.group;
      c.strokeStyle = together ? this.color(source) : ink.dim;
      c.globalAlpha = (together ? 0.5 : 0.2) * (this.matches ? 0.25 : 1 - 0.75 * this.strength);
      c.lineWidth = Math.max(1.1, 0.7 / scale);
      line(source, target, together ? 0 : 0.12);
    }
    for (const { source, target } of near) {
      c.strokeStyle = ink.text;
      c.globalAlpha = 0.25 + 0.5 * this.strength;
      c.lineWidth = 1.7 / Math.min(1, scale) ** 0.6;
      line(source, target, source.group === target.group ? 0 : 0.12);
    }
    const start = layout.byPath.get(this.linkSource ?? '');
    if (start && this.pointer) {
      c.strokeStyle = ink.success; c.globalAlpha = 1; c.lineWidth = 2 / scale;
      c.setLineDash([6 / scale, 5 / scale]);
      line(start, this.toMap(this.pointer), 0);
      c.setLineDash([]);
    }

    for (const node of layout.nodes) {
      const r = this.radius(node) * (node === this.focusCenter ? 1 + 0.15 * this.strength : 1);
      const chosen = node.path === this.selected || node.path === this.linkSource;
      c.beginPath(); c.arc(node.x, node.y, r + 1.6 / scale, 0, 2 * Math.PI);
      c.globalAlpha = 1; c.fillStyle = ink.background; c.fill(); // the links end before it
      c.beginPath(); c.arc(node.x, node.y, r, 0, 2 * Math.PI);
      c.globalAlpha = faded(node);
      c.fillStyle = node.path === this.linkSource ? ink.success : this.color(node); c.fill();
      // Light colors get their edge from the text color.
      c.strokeStyle = ink.text; c.globalAlpha = 0.3 * faded(node); c.lineWidth = 1 / scale; c.stroke();
      if (chosen) {
        c.beginPath(); c.arc(node.x, node.y, r + 4.5 / scale, 0, 2 * Math.PI);
        c.globalAlpha = 1; c.strokeStyle = node.path === this.linkSource ? ink.success : ink.text; c.lineWidth = 2 / scale; c.stroke();
      }
    }

    c.setTransform(ratio, 0, 0, ratio, 0, 0);
    if (this.names(folders, quiet, faded, elapsed)) moving = true;
    c.globalAlpha = 1;
    if (moving) this.draw();
  }

  /** The names, the most linked notes first: one that would cover another name or a
   * note waits for more zoom. Returns whether some are still fading. */
  private names(folders: Array<{ name: string; top: Point; color: string }>, quiet: number, faded: (node: GraphNode) => number, elapsed: number): boolean {
    const { context: c, layout, ink } = this, { scale } = this.view;
    const taken = new Boxes();
    c.textAlign = 'center'; c.textBaseline = 'middle'; c.lineJoin = 'round';
    const write = (text: string, x: number, y: number, color: string, alpha: number) => {
      c.globalAlpha = alpha;
      c.strokeStyle = ink.background; c.lineWidth = 3.5; c.strokeText(text, x, y);
      c.fillStyle = color; c.fillText(text, x, y);
    };

    const folderFont = `650 13px ${ink.font}`;
    c.font = folderFont;
    for (const { name, top } of folders) {
      const at = this.toScreen(top), w = this.measure(name, folderFont), y = at.y - 10;
      const box = { x: at.x - w / 2 - 4, y: y - 9, w: w + 8, h: 18 };
      if (taken.free(box)) { taken.add(box); write(name, at.x, y, ink.muted, quiet); }
    }

    const onScreen = layout.nodes.map((node) => ({ node, ...this.toScreen(node), r: this.radius(node) * scale }))
      .filter(({ x, y }) => x > -120 && y > -40 && x < this.width + 120 && y < this.height + 40);
    const first = (node: GraphNode) => node === this.focusCenter ? 3 : this.matches?.has(node.path) ? 2 : this.focus.has(node) && this.strength > 0 ? 1 : 0;
    // While notes move, the names that are there stay, instead of taking turns.
    const steady = layout.alpha > 0 && this.named.size > 0;
    const stays = (node: GraphNode) => (steady && this.named.has(node.path) ? 1 : 0);
    onScreen.sort((a, b) => first(b.node) - first(a.node) || stays(b.node) - stays(a.node) || b.node.degree - a.node.degree || (a.node.path < b.node.path ? -1 : 1));

    const font = `500 ${NAME_SIZE}px ${ink.font}`, strong = `650 ${NAME_SIZE + 1}px ${ink.font}`;
    let fading = false;
    const named = new Map<string, number>();
    const cover = (standsOut: boolean) => {
      for (const { node, x, y, r } of onScreen) if (first(node) > 0 === standsOut) taken.add({ x: x - r, y: y - r, w: 2 * r, h: 2 * r });
    };
    cover(true);
    let others = false;
    for (const { node, x, y, r } of onScreen) {
      // The names that stand out may cover the notes that do not.
      if (!others && first(node) === 0) { cover(false); others = true; }
      const main = node === this.focusCenter;
      const text = main || node.title.length <= 30 ? node.title : `${node.title.slice(0, 29).trimEnd()}…`;
      const w = this.measure(text, main ? strong : font) + 6, h = NAME_SIZE + 4;
      const places: Box[] = [{ x: x - w / 2, y: y + r + 3, w, h }, { x: x - w / 2, y: y - r - 3 - h, w, h }, { x: x + r + 3, y: y - h / 2, w, h }, { x: x - r - 3 - w, y: y - h / 2, w, h }];
      const box = places.find((place) => taken.free(place)) ?? (main ? places[0] : null);
      if (!box) continue;
      taken.add(box);
      const shown = this.calm ? 1 : Math.min(1, (this.named.get(node.path) ?? 0) + elapsed / FADE_MS);
      if (shown < 1) fading = true;
      named.set(node.path, shown);
      c.font = main ? strong : font;
      write(text, box.x + w / 2, box.y + h / 2, ink.text, shown * faded(node));
    }
    this.named = named;
    return fading;
  }

  private measure(text: string, font: string): number {
    const key = font + text;
    let width = this.widths.get(key);
    if (width === undefined) {
      this.context.font = font;
      this.widths.set(key, width = this.context.measureText(text).width);
    }
    return width;
  }
}

/** The places that are taken on the screen. */
class Boxes {
  private cells = new Map<number, Box[]>();
  private each(box: Box, run: (key: number) => boolean | void): boolean {
    for (let i = Math.floor(box.x / 64); i <= (box.x + box.w) / 64; i++) for (let j = Math.floor(box.y / 32); j <= (box.y + box.h) / 32; j++) {
      if (run((i + 512) * 4096 + j + 512)) return true;
    }
    return false;
  }
  add(box: Box) { this.each(box, (key) => { const cell = this.cells.get(key); if (cell) cell.push(box); else this.cells.set(key, [box]); }); }
  free(box: Box) {
    return !this.each(box, (key) => (this.cells.get(key) ?? []).some((other) =>
      box.x < other.x + other.w && other.x < box.x + box.w && box.y < other.y + other.h && other.y < box.y + box.h));
  }
}
