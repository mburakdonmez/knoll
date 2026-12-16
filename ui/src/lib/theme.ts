export type ThemeChoice = 'system' | 'light' | 'dark'

const KEY = 'knoll.theme'

export function storedTheme(): ThemeChoice {
  const v = localStorage.getItem(KEY)
  return v === 'light' || v === 'dark' ? v : 'system'
}

export function applyTheme(choice: ThemeChoice): void {
  if (choice === 'system') {
    delete document.documentElement.dataset.theme
    localStorage.removeItem(KEY)
  } else {
    document.documentElement.dataset.theme = choice
    localStorage.setItem(KEY, choice)
  }
}

export function applyStoredTheme(): void {
  applyTheme(storedTheme())
}

export function isDark(): boolean {
  const t = document.documentElement.dataset.theme
  if (t) return t === 'dark'
  return window.matchMedia?.('(prefers-color-scheme: dark)').matches ?? false
}
