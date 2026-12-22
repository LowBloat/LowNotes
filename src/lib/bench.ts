// Benchmark harness for the v6 runtime comparison (local experiment only).
// Runs only when the backend answers `bench_config` (LOWNOTES_BENCH_OUT set),
// after the first paint, through the same API calls the interface uses.
import { invoke } from '@tauri-apps/api/core';
import * as Y from 'yjs';
import { crdtApplyClientUpdate, listNotes, readNote, saveNote } from './api';

interface BenchConfig {
  runtime: string;
  delay_ms: number;
}

function toBase64(bytes: Uint8Array): string {
  let binary = '';
  for (let i = 0; i < bytes.byteLength; i++) binary += String.fromCharCode(bytes[i]);
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

function fromBase64(base64: string): Uint8Array {
  let clean = base64.replace(/-/g, '+').replace(/_/g, '/');
  while (clean.length % 4 !== 0) clean += '=';
  const binary = atob(clean);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
  return bytes;
}

function stats(samples: number[]) {
  const sorted = [...samples].sort((a, b) => a - b);
  const pick = (q: number) => sorted[Math.min(sorted.length - 1, Math.floor(q * sorted.length))];
  const total = samples.reduce((sum, value) => sum + value, 0);
  return {
    n: samples.length,
    mean_ms: +(total / samples.length).toFixed(3),
    p50_ms: +pick(0.5).toFixed(3),
    p95_ms: +pick(0.95).toFixed(3),
    max_ms: +sorted[sorted.length - 1].toFixed(3),
  };
}

async function measure(count: number, run: (index: number) => Promise<unknown>) {
  const samples: number[] = [];
  for (let i = 0; i < count; i++) {
    const start = performance.now();
    await run(i);
    samples.push(performance.now() - start);
  }
  return stats(samples);
}

export async function runBenchIfEnabled(paintedAt: number): Promise<void> {
  let config: BenchConfig | null = null;
  try {
    config = await invoke<BenchConfig | null>('bench_config');
  } catch {
    return;
  }
  if (!config) return;

  const report: Record<string, unknown> = {
    runtime: config.runtime,
    painted_ms: +paintedAt.toFixed(1),
    painted_epoch_ms: Math.round(performance.timeOrigin + paintedAt),
  };
  try {
    // The external harness samples idle memory and CPU during this delay.
    await new Promise((resolve) => setTimeout(resolve, config.delay_ms));
    report.ipc_roundtrip = await measure(500, () => invoke('take_recovery_notices'));

    const items = await listNotes();
    const notes = items.filter((item) => !item.is_dir).map((item) => item.path);
    report.vault_notes = notes.length;
    report.list_notes = await measure(20, () => listNotes());
    report.read_note = await measure(60, (i) => readNote(notes[(i * 7919) % notes.length]));

    // Incremental CRDT updates, as the editor sends while typing.
    const target = notes[0];
    const first = await readNote(target);
    const doc = new Y.Doc();
    Y.applyUpdate(doc, fromBase64(first.crdt_update_base64));
    const text = doc.getText('content');
    report.crdt_update = await measure(150, async (i) => {
      const before = Y.encodeStateVector(doc);
      text.insert(text.length, i % 40 === 39 ? '\n' : 'x');
      const update = Y.encodeStateAsUpdate(doc, before);
      await crdtApplyClientUpdate(target, toBase64(update), first.note_id ?? null);
    });
    const after = await readNote(target);
    report.crdt_roundtrip_ok = after.content === text.toString();

    // Whole-text saves (assistant edits, external replacements).
    const saveTarget = notes[1];
    const base = (await readNote(saveTarget)).content;
    report.save_note = await measure(50, (i) => saveNote(saveTarget, `${base}\nline ${i}\n`));

    const memory = (performance as unknown as { memory?: { usedJSHeapSize: number } }).memory;
    if (memory) report.js_heap_mb = +(memory.usedJSHeapSize / 1048576).toFixed(1);
  } catch (error) {
    report.error = String(error);
  }
  await invoke('bench_report', { report: JSON.stringify(report) });
}

