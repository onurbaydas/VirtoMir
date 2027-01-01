// Sites of the demo's high availability (ADR-0104): the same arithmetic as internal/ha/sites.go.
import type { HASite, HAStatus, Simulation } from '../enterprise'

type Labels = Record<string, Record<string, string>>

export function withSites(st: HAStatus, labels: Labels): HAStatus {
  const nodes = st.nodes.map((n) => ({ ...n, site: labels[n.id]?.site }))
  const names = [...new Set(nodes.map((n) => n.site).filter((s): s is string => !!s))].sort()
  const { witness, witnessSite, watchdog } = st.config
  const lease = !!witness?.startsWith('lease://')
  const sites = names.map((name): HASite => {
    const here = nodes.filter((n) => n.site === name)
    const witnessHere = !!witness && witnessSite === name
    const totalVotes = nodes.length + (witness ? 1 : 0)
    const required = Math.floor(totalVotes / 2) + 1
    const votes = nodes.length - here.length + (witness && !witnessHere ? 1 : 0)
    const quorate = votes >= required
    const split = quorate && here.length + (witness && (witnessHere || !lease) ? 1 : 0) >= required
    return {
      name, witnessHere, votes, totalVotes, required, quorate, split,
      nodes: here.map((n) => n.id),
      machines: here.reduce((a, n) => a + n.machines, 0),
      byHand: here.filter((n) => n.machines > 0 && (!watchdog || split)).map((n) => n.id),
    }
  })
  return { ...st, nodes, sites: names.length > 1 ? sites : [] }
}

export function simulateSite(st: HAStatus, name: string): Simulation | null {
  const site = st.sites?.find((s) => s.name === name)
  if (!site) return null
  const left = st.nodes.filter((n) => !site.nodes.includes(n.id))
  const gone = st.machines.filter((m) => m.owner && site.nodes.includes(m.owner))
  return {
    node: { id: '', name: '' },
    site: name,
    hosts: st.nodes.filter((n) => site.nodes.includes(n.id)).map((n) => n.name),
    quorate: site.quorate,
    fencing: site.byHand.length ? 'an admin must confirm that its hosts are off' : `wait for its hardware watchdog (${st.config.watchdogTimeoutSec}s)`,
    canRecover: site.quorate && !site.byHand.length,
    steps: gone.map((m, i) => ({
      order: i + 1, uuid: m.uuid, name: m.name, priority: m.priority, delaySec: m.restartDelaySec,
      target: (left.find((n) => n.id === m.targetNode) ?? left[i % left.length])?.name,
    })),
  }
}
