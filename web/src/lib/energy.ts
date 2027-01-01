// Electricity of the hosts and their machines. Mirrors internal/energy and internal/api/resilience_energy.go.
import { api } from './api'
import { list } from './reply'

export type PowerSource = '' | 'bmc' | 'meter' | 'platform' | 'parts' | 'estimate'
export interface EnergyMachine { uuid: string; name: string; gone?: boolean; watts: number; kWh: number }
export interface EnergyDay { date: string; kWh: number; lowW: number; highW: number; hours: number }
export interface HostEnergy {
  host: string
  hostId: string
  watts: number
  source: PowerSource
  whole: boolean
  month: string
  months: string[]
  kWh: number
  hours: number
  sources: PowerSource[]
  days: EnergyDay[]
  machines: EnergyMachine[]
}
export interface EnergySettings {
  pricePerKWh: number
  currency: string
  country?: string
  gramsPerKWh: number
  overhead: number
  hosts: Record<string, { idle: number; full: number }>
}
export interface Country { code: string; name: string; year: number; grams: number }
export interface EnergySettingsView extends EnergySettings { grams: number; countries: Country[] }

const base = '/api/v1/resilience/energy'
const at = (host?: string) => (host ? `/api/v1/hosts/${encodeURIComponent(host)}${base.slice('/api/v1'.length)}` : base)

export const energy = {
  month: async (month: string, host?: string): Promise<HostEnergy> => {
    const e = await api.get<HostEnergy>(`${at(host)}?month=${encodeURIComponent(month)}`)
    return { ...e, months: list(e.months), sources: list(e.sources), days: list(e.days), machines: list(e.machines) }
  },
  settings: async () => view(await api.get<EnergySettingsView>(`${base}/settings`)),
  save: async (s: EnergySettings) => view(await api.put<EnergySettingsView>(`${base}/settings`, s)),
}
const view = (s: EnergySettingsView): EnergySettingsView => ({ ...s, countries: list(s.countries), hosts: s.hosts ?? {} })

/** The same machine on several hosts (it moved) is one row; days of all hosts are added up. */
export function together(hosts: HostEnergy[]) {
  const machines = new Map<string, EnergyMachine & { host: string }>()
  const days = new Map<string, number>()
  for (const h of hosts) {
    for (const d of h.days) days.set(d.date, (days.get(d.date) ?? 0) + d.kWh)
    for (const m of h.machines) {
      const x = machines.get(m.uuid)
      if (!x) machines.set(m.uuid, { ...m, host: h.host })
      else
        machines.set(m.uuid, { ...x, kWh: x.kWh + m.kWh, watts: x.watts + m.watts, gone: x.gone && m.gone, ...(x.gone && !m.gone ? { host: h.host, name: m.name } : {}) })
    }
  }
  return {
    watts: hosts.reduce((a, h) => a + h.watts, 0),
    kWh: hosts.reduce((a, h) => a + h.kWh, 0),
    machines: [...machines.values()].sort((a, b) => b.kWh - a.kWh || a.name.localeCompare(b.name)),
    days: [...days].sort(([a], [b]) => (a < b ? -1 : 1)).map(([date, kWh]) => ({ date, kWh })),
  }
}

const num = (v: number) => v.toLocaleString(undefined, { maximumFractionDigits: v < 10 ? 2 : v < 100 ? 1 : 0 })
export const kWh = (v: number) => `${num(v)} kWh`
export const cost = (v: number, s: EnergySettings) => `${v.toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 })} ${s.currency}`
export const co2 = (v: number, s: { grams: number; overhead: number }) => `${num((v * s.overhead * s.grams) / 1000)} kg`
