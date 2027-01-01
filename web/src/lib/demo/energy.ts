// The demo's electricity: two hosts with a BMC, one that is worked out from its load.
import type { EnergySettings, HostEnergy } from '../energy'
import * as w from './world'

const json = (v: unknown, status = 200) => ({ status, body: JSON.stringify(v), type: 'application/json' })
// A few of the values in internal/energy/carbon.json.
const countries = [
  { code: 'FRA', name: 'France', year: 2025, grams: 41 },
  { code: 'DEU', name: 'Germany', year: 2025, grams: 330 },
  { code: 'TUR', name: 'Türkiye', year: 2025, grams: 475 },
]
let settings: EnergySettings = { pricePerKWh: 0.21, currency: 'EUR', country: 'TUR', gramsPerKWh: 0, overhead: 1.3, hosts: { [w.HOSTS[2].id]: { idle: 70, full: 240 } } }
const view = () => ({ ...settings, grams: settings.gramsPerKWh || (countries.find((c) => c.code === settings.country)?.grams ?? 0), countries })

const IDLE = [140, 150, 70]
const monthOf = (d: Date) => `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}`

function month(host: string, key: string): HostEnergy {
  const i = Math.max(0, w.HOSTS.findIndex((h) => h.id === host))
  const h = w.HOSTS[i]
  const now = new Date()
  const current = key === monthOf(now)
  const [y, m] = key.split('-').map(Number)
  const last = current ? now.getDate() : new Date(y, m, 0).getDate()
  const running = w.onHost(h.id).filter((x) => x.state === 'running')
  const load = running.reduce((a, x) => a + x.vcpus * 6, 0)
  const days = Array.from({ length: last }, (_, d) => {
    const hours = current && d === last - 1 ? Math.max(0.2, now.getHours() + now.getMinutes() / 60) : 24
    const watts = IDLE[i] + load * (0.8 + 0.25 * Math.sin(d * 1.7 + i))
    return { date: `${key}-${String(d + 1).padStart(2, '0')}`, kWh: (watts * hours) / 1000, lowW: IDLE[i], highW: watts * 1.3, hours }
  })
  const kWh = days.reduce((a, d) => a + d.kWh, 0)
  const watts = IDLE[i] + load * 0.9
  const mem = h.info.memoryKiB / 1024
  const machines = running
    .map((x) => {
      const part = (IDLE[i] * (x.memoryMiB / mem) + x.vcpus * 6 * 0.9) / watts
      return { uuid: x.uuid, name: x.name, watts: watts * part, kWh: kWh * part }
    })
    .sort((a, b) => b.kWh - a.kWh)
  const source = i === 2 ? 'estimate' : 'bmc'
  const before = new Date(now.getFullYear(), now.getMonth() - 1, 1)
  return { host: h.name, hostId: h.id, watts: current ? watts : 0, source, whole: true, month: key, months: [monthOf(now), monthOf(before)], kWh, hours: days.reduce((a, d) => a + d.hours, 0), sources: [source], days, machines }
}

export function demoEnergy(method: string, parts: string[], q: URLSearchParams, body: any, host: string) {
  if (parts[2] === 'settings') {
    if (method === 'PUT') {
      if (!(body?.pricePerKWh >= 0) || !(body?.overhead >= 1 && body.overhead <= 5)) return json({ error: "the room's overhead is a factor from 1 to 5" }, 422)
      for (const h of Object.values<{ idle: number; full: number }>(body.hosts ?? {}))
        if ((h.idle || h.full) && (h.idle < 1 || h.full < h.idle)) return json({ error: 'a host draws some watts with nothing to do, and at least as many under full load' }, 422)
      settings = body
    }
    return json(view())
  }
  const key = q.get('month') || monthOf(new Date())
  if (!/^\d{4}-(0[1-9]|1[0-2])$/.test(key)) return json({ error: 'a month is written like 2027-01' }, 422)
  return json(month(host, key))
}
