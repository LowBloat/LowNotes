// The title bar marks draggable areas with data-tauri-drag-region. Wails v3
// drags elements whose computed --wails-draggable is "drag"; as Tauri does,
// only the marked element drags, not its children.
if (typeof document !== 'undefined') {
  const style = document.createElement('style');
  style.textContent =
    '[data-tauri-drag-region]{--wails-draggable:drag}' +
    '[data-tauri-drag-region] *:not([data-tauri-drag-region]){--wails-draggable:no-drag}';
  document.head.appendChild(style);
}
export {};
