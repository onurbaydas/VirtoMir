// UI language (ADR-0047). The English text is the key (gettext style): t('Start') looks it up
// in the active language and falls back to the English text, so an untranslated string is
// never blank. {name} placeholders are filled from vars. Changing the language reloads the
// page, so labels computed once in scripts follow too.

export type Lang = 'en' | 'tr' | 'de' | 'es' | 'fr' | 'pt-BR' | 'ru'
export const LANGS: { id: Lang; label: string }[] = [
  { id: 'en', label: 'English' },
  { id: 'tr', label: 'Türkçe' },
  { id: 'de', label: 'Deutsch' },
  { id: 'es', label: 'Español' },
  { id: 'fr', label: 'Français' },
  { id: 'pt-BR', label: 'Português (Brasil)' },
  { id: 'ru', label: 'Русский' },
]

const KEY = 'virtomir.lang'

/** A language: English text → its text, and the forms of nouns after a number (plural()). */
interface Dict {
  dict: Record<string, string>
  nouns?: Record<string, string>
}

// Only the chosen language is downloaded.
const LOAD: Record<Exclude<Lang, 'en'>, () => Promise<Dict>> = {
  tr: () => import('./locales/tr').then((m) => ({ dict: m.tr })),
  de: () => import('./locales/de'),
  es: () => import('./locales/es'),
  fr: () => import('./locales/fr'),
  'pt-BR': () => import('./locales/pt-BR'),
  ru: () => import('./locales/ru'),
}

function initial(): Lang {
  try {
    const saved = localStorage.getItem(KEY)
    const known = LANGS.find((l) => l.id === saved)
    if (known) return known.id
  } catch {
    /* storage blocked: follow the browser */
  }
  // Turkish is complete, so a Turkish browser gets it unasked; the others are chosen by hand,
  // because pages they do not cover yet show English.
  // Only in a browser: Node (tests) also has a navigator, with the machine's locale, and some
  // tests stub window for the router, so look for a document.
  return typeof document !== 'undefined' && navigator.language?.toLowerCase().startsWith('tr') ? 'tr' : 'en'
}

export const lang: Lang = initial()
if (typeof document !== 'undefined') document.documentElement.lang = lang

// Modules that import t() wait for this, so labels computed once in scripts are translated too.
const active: Dict = lang === 'en' ? { dict: {} } : await LOAD[lang]().catch(() => ({ dict: {} }))

export function setLang(l: Lang) {
  try {
    localStorage.setItem(KEY, l)
  } catch {
    /* not remembered; still switch for this page */
  }
  location.reload()
}

/** Translate an English UI string; {name} placeholders come from vars. */
export function t(s: string, vars?: Record<string, unknown>): string {
  let out = active.dict[s] ?? s
  if (vars) out = out.replace(/\{(\w+)\}/g, (m, k) => (k in vars ? String(vars[k] ?? "") : m))
  return out
}

/** The noun that goes after n in the active language, or undefined when it has none for it. */
export function nounAfter(n: number, one: string): string | undefined {
  const forms = active.nouns?.[one]?.split('|')
  return forms && pickForm(lang, n, forms)
}

/** forms: one | more, or one | few | many (Russian). */
export function pickForm(l: string, n: number, forms: string[]): string {
  const rule = new Intl.PluralRules(l).select(n)
  if (rule === 'one') return forms[0]
  return rule === 'few' && forms.length > 2 ? forms[1] : forms[forms.length - 1]
}
