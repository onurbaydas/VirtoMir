import { describe, expect, it, vi } from 'vitest'

vi.stubGlobal('location', { pathname: '/', search: '', hash: '', origin: 'http://x' })
vi.stubGlobal('window', { addEventListener: () => {} })
const { freeName, parseOthers } = await import('./nvmeexports')

describe('offered disks', () => {
  it('finds a free name', () => {
    expect(freeName([])).toBe('disk-1')
    expect(freeName(['disk-1', 'disk-2', 'x'])).toBe('disk-3')
  })
  it('reads NVMe names as people paste them', () => {
    const r = parseOthers('nas nqn.2014-08.org.nvmexpress:uuid:1\n\nnqn.2014-08.org.nvmexpress:uuid:2, hello')
    expect(r.others).toEqual([{ nqn: 'nqn.2014-08.org.nvmexpress:uuid:1', name: 'nas' }, { nqn: 'nqn.2014-08.org.nvmexpress:uuid:2', name: undefined }])
    expect(r.wrong).toEqual(['hello'])
  })
})
