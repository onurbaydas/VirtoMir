import { describe, expect, it, vi } from 'vitest'
vi.mock('./router.svelte', () => ({ router: {} }))
import type { Job } from './api'
import { gitopsDemo } from './demo/gitops'
import { keyOf, needsYou, sourceProblem, todo, type SourceView } from './gitops'

describe('machines from Git', () => {
  it('says what is missing', () => {
    expect(sourceProblem({ url: '', folder: '' }, '')).not.toBe('')
    expect(sourceProblem({ url: 'git@github.com:a/b.git', folder: '' }, '')).not.toBe('')
    expect(sourceProblem({ url: 'https://u:p@example.com/a', folder: '' }, '')).not.toBe('')
    expect(sourceProblem({ url: 'http://example.com/a.git', folder: '' }, 'tok')).not.toBe('')
    expect(sourceProblem({ url: 'https://example.com/a.git', folder: '../b' }, '')).not.toBe('')
    expect(sourceProblem({ url: 'https://example.com/a.git', folder: 'hosts' }, 'tok')).toBe('')
  })

  it('applies the plan of the demo once', () => {
    const now = (_k: string, title: string, _ms: number, done?: () => string | void): Job => {
      done?.()
      return { id: 'j', kind: 'gitops', title, state: 'succeeded', started: '' }
    }
    const read = () => JSON.parse(gitopsDemo('GET', ['sources'], null, now).body).sources[0] as SourceView
    const v = read()
    expect(todo(v.plan).length).toBeGreaterThan(1)
    const ask = needsYou(v.plan).map(keyOf)
    const body = { plan: v.plan!.id, confirm: ask }
    expect(gitopsDemo('POST', ['sources', v.id, 'apply'], body, now).status).toBe(202)
    expect(todo(read().plan)).toEqual([])
    expect(needsYou(read().plan)).toEqual([])
    expect(gitopsDemo('POST', ['sources', v.id, 'apply'], body, now).status).toBe(409)
    expect(gitopsDemo('POST', ['plan'], {}, now).status).toBe(422)
  })
})
