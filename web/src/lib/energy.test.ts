import { describe, expect, it } from 'vitest'

;(globalThis as any).location = { pathname: '/', hash: '', search: '', origin: 'http://localhost' }
;(globalThis as any).window ??= { addEventListener() {}, matchMedia: () => ({ matches: false, addEventListener() {} }) }

const { together } = await import('./energy')
type HostEnergy = import('./energy').HostEnergy

const host = (name: string, machines: HostEnergy['machines'], days: [string, number][]): HostEnergy => ({
  host: name, hostId: name, watts: 100, source: 'bmc', whole: true, month: '2027-01', months: [], kWh: 5, hours: 1, sources: ['bmc'], machines,
  days: days.map(([date, k]) => ({ date, kWh: k, lowW: 1, highW: 2, hours: 1 })),
})

describe('energy of several hosts', () => {
  it('counts a machine that moved once, at its new host', () => {
    const all = together([
      host('a', [{ uuid: '1', name: 'web', gone: true, watts: 0, kWh: 2 }, { uuid: '2', name: 'db', watts: 5, kWh: 4 }], [['2027-01-02', 1], ['2027-01-01', 2]]),
      host('b', [{ uuid: '1', name: 'web-new', watts: 9, kWh: 3 }], [['2027-01-02', 3]]),
    ])
    expect(all.machines.map((m) => [m.name, m.host, m.kWh, m.watts, !!m.gone])).toEqual([['web-new', 'b', 5, 9, false], ['db', 'a', 4, 5, false]])
    expect(all.days).toEqual([{ date: '2027-01-01', kWh: 2 }, { date: '2027-01-02', kWh: 4 }])
    expect([all.watts, all.kWh]).toEqual([200, 10])
  })
})
