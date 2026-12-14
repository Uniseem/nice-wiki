import { useEffect, useSyncExternalStore } from 'react';

export type ThemeChoice = 'light' | 'dark' | 'system';

const STORAGE_KEY = 'nw-theme';
const LEGACY_KEY = 'heroui-theme';
const themeListeners = new Set<() => void>();

function readStoredTheme(fallback: ThemeChoice = 'system'): ThemeChoice {
  try {
    const raw = localStorage.getItem(STORAGE_KEY) ?? localStorage.getItem(LEGACY_KEY);
    if (raw === 'light' || raw === 'dark' || raw === 'system') return raw;
  } catch { /* 存储不可用 */ }
  return fallback;
}

function resolveTheme(choice: ThemeChoice): 'light' | 'dark' {
  if (choice !== 'system') return choice;
  return typeof window !== 'undefined' && window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
}

function applyTheme(choice: ThemeChoice) {
  if (typeof document === 'undefined') return;
  const resolved = resolveTheme(choice);
  const root = document.documentElement;
  root.classList.remove('light', 'dark');
  root.classList.add(resolved);
  root.setAttribute('data-theme', resolved);
  root.style.colorScheme = resolved;
  root.style.backgroundColor = resolved === 'dark' ? '#17191b' : '#e6e6e6';
}

let currentTheme: ThemeChoice = readStoredTheme();

function subscribeTheme(listener: () => void) {
  themeListeners.add(listener);
  return () => { themeListeners.delete(listener); };
}

export function setAppTheme(next: string) {
  const value: ThemeChoice = next === 'light' || next === 'dark' || next === 'system' ? next : 'system';
  currentTheme = value;
  try {
    localStorage.setItem(STORAGE_KEY, value);
    localStorage.setItem(LEGACY_KEY, value);
  } catch { /* 忽略存储异常 */ }
  applyTheme(value);
  themeListeners.forEach((listener) => listener());
}

export function useTheme(defaultScheme?: string) {
  const fallback: ThemeChoice = defaultScheme === 'light' || defaultScheme === 'dark' || defaultScheme === 'system' ? defaultScheme : 'system';
  const stored = useSyncExternalStore(subscribeTheme, () => currentTheme);
  const hasExplicit = (() => { try { return Boolean(localStorage.getItem(STORAGE_KEY) ?? localStorage.getItem(LEGACY_KEY)); } catch { return false; } })();
  const theme = hasExplicit ? stored : fallback;
  useEffect(() => {
    applyTheme(theme);
    const media = window.matchMedia('(prefers-color-scheme: dark)');
    const onChange = () => {
      if (theme === 'system') {
        applyTheme('system');
        themeListeners.forEach((listener) => listener());
      }
    };
    media.addEventListener('change', onChange);
    return () => media.removeEventListener('change', onChange);
  }, [theme]);
  return { theme, resolvedTheme: resolveTheme(theme), setTheme: setAppTheme };
}
