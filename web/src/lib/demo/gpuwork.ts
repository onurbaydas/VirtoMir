// The demo's model server and GPU jobs, kept in the page per host.
import type { GPUJob, GPUJobWish, ModelState, WorkCard } from '../gpuwork'
import * as w from './world'

const json = (v: unknown, status = 200) => ({ status, body: JSON.stringify(v), type: 'application/json' })
const ago = (min: number) => new Date(Date.now() - min * 60_000).toISOString()
type Kept = Pick<ModelState, 'on' | 'cards' | 'keepMinutes' | 'yield' | 'models'>
const states = new Map<string, { m: Kept; jobs: GPUJob[] }>()
const LIBRARY: [string, ModelState['suggestions'][number]['for'], number][] = [
  ['llama3.2:3b', 'chat', 2], ['gemma3:4b', 'pictures', 3.3], ['qwen2.5-coder:7b', 'code', 4.7], ['qwen3:8b', 'chat', 5.2], ['gpt-oss:20b', 'chat', 14], ['gpt-oss:120b', 'chat', 65], ['nomic-embed-text', 'search', 0.27],
]
const asked = { minCardMiB: 0, memoryMiB: 0, cpus: 0, maxMinutes: 0, urgent: false, env: [] as string[] }

const gpusOf = (host: string) => (host === w.SELF.id ? w.gpus : (w.memberGPUs[host] ?? []))
function of(host: string) {
  let s = states.get(host)
  if (!s) {
    const first = gpusOf(host).find((g) => g.driver === 'nvidia' && g.mig !== 'enabled')?.address
    s = {
      m: { on: !!first, cards: first ? [first] : [], keepMinutes: 5, yield: true, models: first ? [{ name: 'qwen3:8b', bytes: 5.2e9, params: '8.2B', can: ['completion', 'tools'], fits: 'card', loaded: true, onCard: 1 }, { name: 'nomic-embed-text:latest', bytes: 2.7e8, params: '137M', can: ['embedding'], fits: 'card' }] : [] },
      jobs: first ? [
        { ...asked, id: 'a1', name: 'train-classifier', image: 'docker.io/pytorch/pytorch:latest', command: ['python', '/data/train.py'], gpus: 1, folder: 'training', by: 'ayse', created: ago(900), state: 'done', cards: [first], started: ago(890), finished: ago(640) },
        { ...asked, id: 'a2', name: 'render-intro', image: 'docker.io/linuxserver/blender:latest', command: ['blender', '-b', '/data/intro.blend', '-a'], gpus: 1, folder: 'render', by: 'demo', created: ago(1500), state: 'failed', cards: [first], started: ago(1490), finished: ago(1489), exitCode: 1 },
      ] : [],
    }
    states.set(host, s)
  }
  return s
}
function cards(host: string): WorkCard[] {
  const s = of(host)
  return gpusOf(host).map((g) => {
    const why = g.usedBy?.length ? 'a machine has it' : g.driver === 'vfio-pci' ? 'it is set aside for machines' : g.mig === 'enabled' ? 'it is split into parts (MIG)' : undefined
    return { address: g.address, name: g.name ?? g.vendor, vendor: g.vendor, memTotalMiB: g.memTotalMiB ?? 46068, memUsedMiB: g.memUsedMiB ?? 0, usable: !why, why, machine: g.usedBy?.[0], job: s.jobs.find((j) => j.state === 'running' && j.cards.includes(g.address))?.name, models: s.m.on && s.m.cards.includes(g.address) }
  })
}
function state(host: string): ModelState {
  const s = of(host)
  const all = cards(host)
  const busy = s.m.on && all.some((c) => c.models && c.job)
  return { ...s.m, models: busy || !s.m.on ? [] : s.m.models, state: !s.m.on ? 'off' : busy ? 'stepped-aside' : 'running', version: '0.40.26', hostCards: all, suggestions: LIBRARY.map(([name, what, size]) => ({ name, for: what, bytes: size * 1e9, fits: size > 50 ? 'no' : s.m.cards.length ? 'card' : 'processor' })) }
}
/** One round of the queue: what runs ends after a while, the next starts. */
function turn(host: string) {
  const s = of(host)
  for (const j of s.jobs) if (j.state === 'running' && Date.now() - Date.parse(j.started!) > 40_000) Object.assign(j, { state: 'done', finished: new Date().toISOString() })
  for (const j of [...s.jobs].reverse()) {
    if (j.state !== 'waiting') continue
    const free = cards(host).filter((c) => c.usable && !c.job && (!c.models || s.m.yield))
    if (free.length < j.gpus) return
    Object.assign(j, { state: 'running', started: new Date().toISOString(), cards: free.slice(0, j.gpus).map((c) => c.address), message: undefined })
  }
}

export function gpuWorkDemo(host: string, method: string, parts: string[], body: any, job: (kind: string, title: string, ms: number, done?: () => string | void) => unknown) {
  const s = of(host)
  if (parts[0] === 'models') {
    if (parts[1] === 'settings') {
      if (body.cards.some((a: string) => !cards(host).find((c) => c.address === a)?.usable)) return json({ error: 'this GPU cannot be used' }, 409)
      return json(job('models', body.on ? 'Set up the model server' : 'Switch the model server off', 2000, () => void Object.assign(s.m, body)), 202)
    }
    if (parts[1] === 'update') return json(job('models', 'Update the model server', 2000), 202)
    if (parts[1] === 'fetch') {
      const size = LIBRARY.find((x) => x[0] === body.name)?.[2] ?? 4
      return json(job('models', `Download ${body.name}`, 3000, () => void s.m.models.push({ name: body.name, bytes: size * 1e9, can: [body.name.includes('embed') ? 'embedding' : 'completion'], fits: 'card' })), 202)
    }
    if (parts[1] === 'items') {
      s.m.models = s.m.models.filter((x) => x.name !== decodeURIComponent(parts.slice(2).join('/')))
      return { status: 204, body: '', type: 'application/json' }
    }
    if (parts[1] === 'v1') return method === 'GET' ? json({ object: 'list', data: s.m.models.map((x) => ({ id: x.name, object: 'model', created: 0, owned_by: 'virtomir' })) }) : json({ choices: [{ message: { role: 'assistant', content: 'This is the demo: no model runs here. On your own host the answer comes from your own card.' } }] })
    return json(state(host))
  }
  turn(host)
  const id = parts[2]
  if (!id) {
    if (method === 'GET') return json({ jobs: s.jobs, cards: cards(host) })
    const b = body as GPUJobWish
    if (!b.image?.trim()) return json({ error: '"" is not an image name (like nginx or ghcr.io/owner/app:1.2)' }, 422)
    const suits = cards(host).filter((c) => (c.usable || c.machine) && c.memTotalMiB >= b.minCardMiB)
    if (suits.length < b.gpus) return json({ error: `the job asks for ${b.gpus} GPUs and this host has ${suits.length} that suit it` }, 422)
    const j: GPUJob = { ...b, id: Math.random().toString(16).slice(2, 10), name: b.name || b.image.replace(/^.*\//, '').replace(/:.*$/, ''), by: 'demo', created: new Date().toISOString(), state: 'waiting', cards: [] }
    s.jobs.unshift(j)
    turn(host)
    return json(j, 201)
  }
  const j = s.jobs.find((x) => x.id === id)
  if (!j) return json({ error: 'no such job' }, 404)
  if (parts[3] === 'logs') return { status: 200, body: j.state === 'failed' ? 'Error: Cannot read file "/data/intro.blend": No such file or directory\n' : 'epoch 1/10  loss 0.91\nepoch 2/10  loss 0.64\nepoch 3/10  loss 0.48\n', type: 'text/plain' }
  if (j.state === 'waiting' || j.state === 'running') Object.assign(j, { state: 'cancelled', finished: new Date().toISOString() })
  else s.jobs = s.jobs.filter((x) => x !== j)
  return { status: 204, body: '', type: 'application/json' }
}
