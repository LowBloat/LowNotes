import { spawnSync } from 'node:child_process';
import { copyFileSync, existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('../', import.meta.url));
const source = join(root, 'assets/brand/lownotes.svg');
const output = mkdtempSync(join(tmpdir(), 'lownotes-icons-'));

function generate() {
  const result = spawnSync('bunx', ['@tauri-apps/cli@2.11.5', 'icon', source, '--output', output], {
    cwd: root,
    stdio: 'inherit',
  });
  if (result.error) throw result.error;
  if (result.status !== 0) throw new Error(`Tauri icon generation failed (${result.status})`);
}

function update(generated, destination) {
  let bytes = readFileSync(join(output, generated));
  if (generated === 'icon.icns') {
    // The ICNS encoder emits its image chunks in random map order.
    // Sorting those chunks keeps the generated file reproducible.
    const chunks = [];
    for (let offset = 8; offset < bytes.length;) {
      const length = bytes.readUInt32BE(offset + 4);
      if (length < 8 || offset + length > bytes.length) throw new Error('Invalid generated ICNS chunk');
      chunks.push(bytes.subarray(offset, offset + length));
      offset += length;
    }
    chunks.sort((a, b) => Buffer.compare(a.subarray(0, 4), b.subarray(0, 4)));
    bytes = Buffer.concat([bytes.subarray(0, 8), ...chunks]);
  }
  const path = join(root, destination);
  // Keep unchanged files' timestamps so nothing is built again for them.
  if (!existsSync(path) || !readFileSync(path).equals(bytes)) writeFileSync(path, bytes);
}

try {
  generate();
  update('32x32.png', 'packaging/linux/icons/32.png');
  update('64x64.png', 'packaging/linux/icons/64.png');
  update('128x128.png', 'packaging/linux/icons/128.png');
  update('128x128@2x.png', 'packaging/linux/icons/256.png');
  update('icon.icns', 'packaging/macos/icon.icns');
  update('icon.ico', 'packaging/wails/icon.ico');
  update('icon.png', 'assets/brand/lownotes_logo.png');
  copyFileSync(source, join(root, 'static/favicon.svg'));
  console.log('App, installer, tray and favicon icons generated from assets/brand/lownotes.svg.');
} finally {
  rmSync(output, { recursive: true, force: true });
}
