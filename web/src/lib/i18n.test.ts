import { describe, expect, it } from 'vitest'
import { LANGS, pickForm, t } from './i18n.svelte'
import { tr } from './locales/tr'
import { untranslated } from './locales/untranslated'

const placeholders = (s: string) => new Set([...s.matchAll(/\{(\w+)\}/g)].map((m) => m[1]))

describe('i18n', () => {
  it('falls back to the English text and fills placeholders', () => {
    expect(t('Something nobody translated')).toBe('Something nobody translated')
    expect(t('{v} of {length} machines running', { v: 2, length: 5 })).toBe('2 of 5 machines running')
    expect(t('{a} and {b}', { a: 'x' })).toBe('x and {b}')
    expect(t('{a}', { a: undefined })).toBe('')
  })

  it('Turkish strings use only the placeholders of their key', () => {
    const bad = Object.entries(tr).filter(([k, v]) => [...placeholders(v)].some((p) => !placeholders(k).has(p)))
    expect(bad).toEqual([])
  })

  it('every UI string is translated or listed as staying as it is', () => {
    const sources = import.meta.glob(['./**/*.{svelte,ts}', '!./**/*.test.ts', '!./locales/**', '!./demo/**'], {
      query: '?raw',
      import: 'default',
      eager: true,
    }) as Record<string, string>
    expect(Object.keys(sources).length).toBeGreaterThan(100)
    const missing = new Set<string>()
    for (const [file, code] of Object.entries(sources)) {
      for (const m of code.matchAll(/\bt\(\s*(['"])((?:(?!\1)[^\\]|\\.)*)\1/g)) {
        const key = m[2].replace(/\\(['"\\])/g, '$1')
        if (!(key in tr) && !untranslated.has(key)) missing.add(`${file}: ${key}`)
      }
    }
    expect([...missing]).toEqual([])
  })

  it('keeps no translation and no "stays as it is" entry that the UI no longer uses', () => {
    // Labels can sit in constants and reach t() through a variable, so a key counts as used
    // when its text appears anywhere in the UI's code (demo included: it names UI strings too).
    const sources = import.meta.glob(['./**/*.{svelte,ts}', '!./**/*.test.ts', '!./locales/**'], {
      query: '?raw',
      import: 'default',
      eager: true,
    }) as Record<string, string>
    const code = Object.values(sources).join('\n').replace(/\\(['"\\])/g, '$1')
    // Nearly every key is a t('…'): only the others need a search through all of the code.
    const direct = new Set([...code.matchAll(/\bt\(\s*(['"])(.*?)\1\s*[,)]/g)].map((m) => m[2]))
    const unused = [...Object.keys(tr), ...untranslated].filter((k) => !direct.has(k) && !code.includes(k))
    expect(unused).toEqual([])
  })

  it('Turkish strings are not empty and differ from a blank key', () => {
    expect(Object.entries(tr).filter(([k, v]) => !k.trim() || !v.trim())).toEqual([])
    expect(Object.keys(tr).length).toBeGreaterThan(1000)
  })

  it('Turkish translations are sorted by key with no duplicates', () => {
    const keys = Object.keys(tr)
    expect(keys.length).toBeGreaterThan(1900)
    for (let i = 1; i < keys.length; i++) {
      expect(keys[i].localeCompare(keys[i - 1], 'en')).toBeGreaterThanOrEqual(0)
    }
  })

  // The other languages may be partial, but what they have must be right.
  const others = import.meta.glob(['./locales/*.ts', '!./locales/tr.ts', '!./locales/untranslated.ts'], { eager: true }) as Record<
    string,
    { dict: Record<string, string>; nouns: Record<string, string> }
  >

  it('every language can be chosen and has a dictionary', () => {
    const files = Object.keys(others).map((f) => f.replace(/^.*\/|\.ts$/g, ''))
    expect(['en', 'tr', ...files].sort()).toEqual(LANGS.map((l) => l.id).sort())
  })

  it.each(Object.entries(others))('%s translates only strings of the UI, with their placeholders, sorted', (_, m) => {
    const keys = Object.keys(m.dict)
    expect(keys.length).toBeGreaterThan(500)
    expect(keys.filter((k) => !(k in tr))).toEqual([]) // tr.ts is complete, and free of unused keys
    const marks = (s: string) => [...placeholders(s)].sort().join()
    expect(Object.entries(m.dict).filter(([k, v]) => !v.trim() || marks(v) !== marks(k))).toEqual([])
    expect(keys).toEqual([...keys].sort((a, b) => a.localeCompare(b, 'en')))
    expect(Object.values(m.nouns).filter((v) => v.split('|').length !== (/[а-я]/i.test(m.dict['Machines']) ? 3 : 2))).toEqual([])
  })

  it('nouns follow the number the way the language does', () => {
    const ru = ['машина', 'машины', 'машин']
    expect([1, 3, 5, 11, 21, 22].map((n) => pickForm('ru', n, ru))).toEqual(['машина', 'машины', 'машин', 'машин', 'машина', 'машины'])
    expect([0, 1, 2].map((n) => pickForm('de', n, ['Kern', 'Kerne']))).toEqual(['Kerne', 'Kern', 'Kerne'])
  })
})
