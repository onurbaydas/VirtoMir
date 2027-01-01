// What the hosts of a cluster started, proven by their TPM, and the proof of a confidential
// machine. Mirrors internal/attest and internal/api/attestation.go.
import { api } from './api'
import { t } from './i18n.svelte'
import { list } from './reply'

export type Trust = 'trusted' | 'changed' | 'other' | 'failed' | 'none' | 'unmeasured' | 'unreachable'
export type Part = 'firmware' | 'keys' | 'loader' | 'kernel'
export interface Line { part: Part; text: string; sum?: string }
export interface HostTrust {
  id: string
  name: string
  state: Trust
  at: string
  good?: string
  why?: string
  parts: Part[]
  new: Line[]
  gone: Line[]
  digest?: string
  tpm?: string
  maker?: string
  secureBoot?: string
}
export interface Attestation { host: string; tpm?: string; maker?: string; noTpm?: string; alone: boolean; hosts: HostTrust[] }
export interface MachineTrust {
  state: 'trusted' | 'changed' | 'failed'
  at: string
  why?: string
  parts: Part[]
  digest?: string
  first?: boolean
  proven?: { kind: string; parts: Partial<Record<Part, string>>; warnings: string[] }
}

const path = '/api/v1/attestation'
const tidy = (a: Attestation): Attestation => ({
  ...a,
  hosts: list(a.hosts).map((h) => ({ ...h, parts: list(h.parts), new: list(h.new), gone: list(h.gone) })),
})
const tidyMachine = (m: MachineTrust): MachineTrust => ({
  ...m,
  parts: list(m.parts),
  proven: m.proven && { ...m.proven, parts: m.proven.parts ?? {}, warnings: list(m.proven.warnings) },
})
const machine = (uuid: string) => `/api/v1/domains/${encodeURIComponent(uuid)}/attestation`

export const attestation = {
  get: async () => tidy(await api.get<Attestation>(path)),
  check: async () => tidy(await api.post<Attestation>(`${path}/check`, {})),
  /** Takes what this host runs now for good, at every member. */
  accept: async (h: HostTrust) => {
    const r = await api.post<{ accepted?: { host: string; error?: string }[] | null; attestation: Attestation }>(
      `${path}/hosts/${encodeURIComponent(h.id)}/accept`, { tpm: h.tpm, digest: h.digest })
    return { failed: list(r.accepted).filter((a) => a.error), attestation: tidy(r.attestation) }
  },
  machine: async (uuid: string) => tidyMachine(await api.post<MachineTrust>(machine(uuid), {})),
  acceptMachine: async (uuid: string, digest: string) => tidyMachine(await api.post<MachineTrust>(`${machine(uuid)}/accept`, { digest })),
}

export const partNames = (parts: Part[]) => {
  const names: Record<Part, string> = { firmware: t('firmware'), keys: t('Secure Boot keys'), loader: t('boot loader'), kernel: t('kernel or its command line') }
  return parts.map((p) => names[p] ?? p).join(', ')
}

/** What differs between two starts: new, gone, and files that kept their name and got other contents. */
export function differences(h: HostTrust) {
  const both = (a: Line, b: Line[]) => b.some((x) => x.part === a.part && x.text === a.text)
  const text = (l: Line) => l.text.replace(/^(kernel|module)_cmdline: /, '')
  return {
    now: h.new.filter((l) => !both(l, h.gone)).map(text),
    before: h.gone.filter((l) => !both(l, h.new)).map(text),
    other: [...new Set(h.new.filter((l) => both(l, h.gone)).map(text))],
  }
}

/** One sentence on a host. */
export function verdict(h: HostTrust): string {
  switch (h.state) {
    case 'trusted': return t('Started what it started before.')
    case 'changed': return t('Genuine TPM, but something else was started: {parts}.', { parts: partNames(h.parts) })
    case 'other': return t('Another TPM answers than before: this is another computer, or its board was replaced.')
    case 'none': return t('No TPM 2.0 that can be used. It can often be switched on in the firmware settings.')
    case 'unmeasured': return t('There is a TPM, but the firmware writes nothing into it. Start the host with UEFI and look for TPM or Trusted Computing in the firmware settings.')
  }
  return h.why ?? ''
}
