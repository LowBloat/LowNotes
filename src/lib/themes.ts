import type { TKey } from './i18n';
import type { AppTheme, ThemeColors, ThemePalette } from './types';

/**
 * Built-in palettes ship in code so new defaults can be added in any release.
 * Only user-created palettes are persisted in appdata settings.
 *
 * Every LowBloat app has the same design system in the colors of its own logo.
 * LowNotes' colors mirror the static `:root` / `:root[data-theme="dark"]`
 * blocks in app.css, which act as the pre-JS fallback and as the exact
 * rendering path while they are active.
 */

export const DEFAULT_PALETTE_ID = 'lownotes';

/** The yellow tile, the ink and the paper of static/favicon.svg; the other
 * surfaces and texts are mixes of the three. */
const LOWNOTES_PALETTE: ThemePalette = {
  id: 'lownotes',
  name: 'LowNotes',
  light: {
    bg_main: '#f1f3ee', bg_sidebar: '#e8e7db', bg_card: '#fcfcfb',
    bg_hover: '#e7e3ce', bg_active: '#f1e0a6', border: '#d7d6c8',
    text_main: '#171a17', text_muted: '#525551', text_dim: '#5f625e',
    accent: '#f2c230', accent_light: '#6b5300', accent_contrast: '#171a17',
    success: '#1f6e40', danger: '#b42318',
  },
  dark: {
    bg_main: '#171a17', bg_sidebar: '#111411', bg_card: '#232623',
    bg_hover: '#31322a', bg_active: '#433c1c', border: '#43453e',
    text_main: '#fcfcfb', text_muted: '#b8bbb6', text_dim: '#a6a8a4',
    accent: '#f2c230', accent_light: '#f7dc87', accent_contrast: '#171a17',
    success: '#7ac394', danger: '#f28f84',
  },
};

const LOWBLOAT_PALETTE: ThemePalette = {
  id: 'lowbloat',
  name: 'LowBloat',
  light: {
    bg_main: '#f1f3ee', bg_sidebar: '#e8ebe3', bg_card: '#fbfcf8',
    bg_hover: '#e8ebe3', bg_active: '#e2edcc', border: '#d4d9d0',
    text_main: '#171a17', text_muted: '#4f584f', text_dim: '#606b60',
    accent: '#b8f238', accent_light: '#4d7100', accent_contrast: '#1a2700',
    success: '#247a48', danger: '#b42318',
  },
  dark: {
    bg_main: '#171a17', bg_sidebar: '#111510', bg_card: '#222821',
    bg_hover: '#2c332a', bg_active: '#34402a', border: '#41473e',
    text_main: '#fbfcf8', text_muted: '#b8c0b0', text_dim: '#a9b1a5',
    accent: '#b8f238', accent_light: '#d4fc8a', accent_contrast: '#1a2700',
    success: '#7ac394', danger: '#f28f84',
  },
};

const MEGUMIN_PALETTE: ThemePalette = {
  id: 'megumin',
  name: 'Megumin',
  dark: {
    bg_main: '#241d24', bg_sidebar: '#1c181e', bg_card: '#30252c',
    bg_hover: '#3d3038', bg_active: '#6b586b', border: '#644e51',
    text_main: '#fff5e6', text_muted: '#d0b9b4', text_dim: '#ae9293',
    accent: '#f7c65d', accent_light: '#ffe09a', accent_contrast: '#251a20',
    success: '#b9c978', danger: '#dc694a',
  },
  light: {
    bg_main: '#fbf5ed', bg_sidebar: '#f1e6dd', bg_card: '#fffaf4',
    bg_hover: '#ead8cf', bg_active: '#f5d5bd', border: '#cbb8ae',
    text_main: '#32242c', text_muted: '#644e51', text_dim: '#6b586b',
    accent: '#f7c65d', accent_light: '#9b3239', accent_contrast: '#251a20',
    success: '#59764c', danger: '#bd493d',
  },
};

const RIMURU_PALETTE: ThemePalette = {
  id: 'rimuru',
  name: 'Rimuru Tempest',
  dark: {
    bg_main: '#1a2432', bg_sidebar: '#121b26', bg_card: '#213042',
    bg_hover: '#2a3c52', bg_active: '#33506f', border: '#3a5f8a',
    text_main: '#f7fcfc', text_muted: '#a9c6e2', text_dim: '#7e9cba',
    accent: '#93b9e8', accent_light: '#cce9f6', accent_contrast: '#12202f',
    success: '#84cfa9', danger: '#e2837e',
  },
  light: {
    bg_main: '#f7fcfc', bg_sidebar: '#e9f4fa', bg_card: '#ffffff',
    bg_hover: '#dbeef8', bg_active: '#cce9f6', border: '#a8c8e0',
    text_main: '#1c2b3a', text_muted: '#3a71a4', text_dim: '#6288ab',
    accent: '#93b9e8', accent_light: '#3a71a4', accent_contrast: '#12202f',
    success: '#4c8a63', danger: '#c05650',
  },
};

export const BUILTIN_PALETTES: ThemePalette[] = [LOWNOTES_PALETTE, LOWBLOAT_PALETTE, MEGUMIN_PALETTE, RIMURU_PALETTE];

export type ThemeToken = keyof ThemeColors;

/** Picker groups with i18n keys for group and token labels. */
export const TOKEN_GROUPS: { group: TKey; tokens: { token: ThemeToken; labelKey: TKey }[] }[] = [
  {
    group: 'settings.groupBackgrounds',
    tokens: [
      { token: 'bg_main', labelKey: 'settings.tokenBgMain' },
      { token: 'bg_sidebar', labelKey: 'settings.tokenBgSidebar' },
      { token: 'bg_card', labelKey: 'settings.tokenBgCard' },
      { token: 'bg_hover', labelKey: 'settings.tokenBgHover' },
      { token: 'bg_active', labelKey: 'settings.tokenBgActive' },
      { token: 'border', labelKey: 'settings.tokenBorder' },
    ],
  },
  {
    group: 'settings.groupText',
    tokens: [
      { token: 'text_main', labelKey: 'settings.tokenTextMain' },
      { token: 'text_muted', labelKey: 'settings.tokenTextMuted' },
      { token: 'text_dim', labelKey: 'settings.tokenTextDim' },
    ],
  },
  {
    group: 'settings.groupAccents',
    tokens: [
      { token: 'accent', labelKey: 'settings.tokenAccent' },
      { token: 'accent_light', labelKey: 'settings.tokenAccentLight' },
      { token: 'accent_contrast', labelKey: 'settings.tokenAccentContrast' },
    ],
  },
  {
    group: 'settings.groupStatus',
    tokens: [
      { token: 'success', labelKey: 'settings.tokenSuccess' },
      { token: 'danger', labelKey: 'settings.tokenDanger' },
    ],
  },
];

const PALETTE_VARS: Record<ThemeToken, string> = {
  bg_main: '--bg-main',
  bg_sidebar: '--bg-sidebar',
  bg_card: '--bg-card',
  bg_hover: '--bg-hover',
  bg_active: '--bg-active',
  border: '--border',
  text_main: '--text-main',
  text_muted: '--text-muted',
  text_dim: '--text-dim',
  accent: '--accent',
  accent_light: '--accent-light',
  accent_contrast: '--accent-contrast',
  success: '--success',
  danger: '--danger',
};

const DERIVED_VARS = ['--accent-glow', '--accent-hover', '--selection', '--line-highlight'];

export function isHexColor(value: string): boolean {
  return /^#[0-9a-fA-F]{6}$/.test(value);
}

function hexToRgb(hex: string): [number, number, number] {
  const clean = hex.replace('#', '');
  const full = clean.length === 3 ? clean.split('').map((c) => c + c).join('') : clean;
  if (!/^[0-9a-fA-F]{6}$/.test(full)) return [0, 0, 0];
  const num = parseInt(full, 16);
  return [(num >> 16) & 255, (num >> 8) & 255, num & 255];
}

export function withAlpha(hex: string, alpha: number): string {
  const [r, g, b] = hexToRgb(hex);
  return `rgba(${r}, ${g}, ${b}, ${alpha})`;
}

export function lighten(hex: string, amount: number): string {
  const [r, g, b] = hexToRgb(hex);
  const mix = (c: number) => Math.round(c + (255 - c) * amount);
  return `#${[mix(r), mix(g), mix(b)].map((c) => c.toString(16).padStart(2, '0')).join('')}`;
}

/** Full CSS variable string (base + derived tokens) for scoped previews. */
export function themeVarsStyle(colors: ThemeColors, mode: AppTheme): string {
  const parts: string[] = [`color-scheme: ${mode}`];
  for (const [token, cssVar] of Object.entries(PALETTE_VARS)) {
    parts.push(`${cssVar}: ${colors[token as ThemeToken]}`);
  }
  parts.push(`--accent-glow: ${withAlpha(colors.accent, 0.17)}`);
  parts.push(`--accent-hover: ${lighten(colors.accent, 0.25)}`);
  parts.push(`--selection: ${withAlpha(colors.accent, 0.3)}`);
  parts.push(`--line-highlight: ${mode === 'dark' ? 'rgba(255,255,255,0.02)' : 'rgba(0,0,0,0.045)'}`);
  return parts.map((part) => `${part};`).join(' ');
}

export function resolvePalette(id: string, customs: ThemePalette[]): ThemePalette {
  return BUILTIN_PALETTES.find((palette) => palette.id === id)
    ?? customs.find((palette) => palette.id === id)
    ?? LOWNOTES_PALETTE;
}

function clearThemeOverrides(): void {
  const root = document.documentElement;
  for (const cssVar of Object.values(PALETTE_VARS)) root.style.removeProperty(cssVar);
  for (const cssVar of DERIVED_VARS) root.style.removeProperty(cssVar);
}

function applyThemeColors(colors: ThemeColors, mode: AppTheme): void {
  const root = document.documentElement;
  for (const [token, cssVar] of Object.entries(PALETTE_VARS)) {
    root.style.setProperty(cssVar, colors[token as ThemeToken]);
  }
  root.style.setProperty('--accent-glow', withAlpha(colors.accent, 0.17));
  root.style.setProperty('--accent-hover', lighten(colors.accent, 0.25));
  root.style.setProperty('--selection', withAlpha(colors.accent, 0.3));
  root.style.setProperty('--line-highlight', mode === 'dark' ? 'rgba(255,255,255,0.02)' : 'rgba(0,0,0,0.045)');
}

/**
 * Applies mode + palette to the document. The default one renders through the static
 * stylesheet (pixel-exact fallback); other palettes are applied as inline
 * custom properties that override it.
 */
export function applyTheme(paletteId: string, mode: AppTheme, customs: ThemePalette[]): void {
  document.documentElement.dataset.theme = mode;
  if (paletteId === DEFAULT_PALETTE_ID) {
    clearThemeOverrides();
    return;
  }
  const palette = resolvePalette(paletteId, customs);
  applyThemeColors(palette[mode], mode);
}

/** Starting point for a new user palette: a copy of `base` with a fresh id. */
export function newCustomPalette(base: ThemePalette): ThemePalette {
  return {
    id: `custom_${crypto.randomUUID()}`,
    name: '',
    dark: { ...base.dark },
    light: { ...base.light },
  };
}
