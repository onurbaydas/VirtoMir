import { describe, expect, it } from 'vitest'

;(globalThis as any).location = { pathname: '/', hash: '', search: '', origin: 'http://localhost' }
;(globalThis as any).window ??= { addEventListener() {} }
const { guessNetwork, importName, networksOf } = await import('./imports')

describe('imports', () => {
  it('makes a name VirtoMir takes', () => {
    expect(importName('web', [])).toBe('web')
    expect(importName('Müşteri Sunucu (eski)', [])).toBe('Musteri-Sunucu-eski')
    expect(importName('-x', ['x'])).toBe('x-2')
    expect(importName('дом', [])).toBe('machine')
  })
  it('maps networks', () => {
    const c = ['network:default', 'bridge:vmbr0']
    expect(guessNetwork('vmbr0 (VLAN 20)', c)).toBe('bridge:vmbr0')
    expect(guessNetwork('LAN', c)).toBe('network:default')
    expect(guessNetwork('LAN', [])).toBe('none')
    expect(networksOf([{ nics: [{ network: 'b' }, { network: 'a' }] }, { nics: [{ network: 'b' }] }] as never)).toEqual(['a', 'b'])
  })
})
