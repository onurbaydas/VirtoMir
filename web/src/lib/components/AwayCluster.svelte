<script lang="ts">
  // What runs in a Kubernetes cluster, and the everyday changes to it.
  import Plus from '@lucide/svelte/icons/plus'
  import { away, awayHref, envLines, nameFrom, type ClusterOverview, type ClusterThings, type DeployWish, type Pod, type Workload } from '../away'
  import { ago } from '../format'
  import { t } from '../i18n.svelte'
  import { errorText } from '../reply'
  import { router } from '../router.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import ContainerShell from './ContainerShell.svelte'
  import Dialog from './Dialog.svelte'

  let { id, tab = '' }: { id: string; tab?: string } = $props()
  const TABS = [
    { key: '', label: t('Applications') },
    { key: 'pods', label: t('Pods') },
    { key: 'entries', label: t('Reached at') },
    { key: 'nodes', label: t('Nodes') },
    { key: 'warnings', label: t('Warnings') },
  ]
  let view = $derived(TABS.some((x) => x.key === tab) ? tab : '')
  const KIND = { deployments: 'Deployment', statefulsets: 'StatefulSet', daemonsets: 'DaemonSet' }

  let o = $state<ClusterOverview | null>(null)
  let things = $state<ClusterThings | null>(null)
  let error = $state('')
  let namespace = $state('')
  let own = $state(true)
  let round = 0
  async function load() {
    const mine = ++round
    try {
      const [a, b] = await Promise.all([away.overview(id), away.things(id, namespace)])
      if (mine !== round) return
      o = a
      things = b
      error = ''
    } catch (e) {
      if (mine === round) error = errorText(e)
    }
  }
  $effect(() => {
    void id
    void namespace
    void load()
    const poll = setInterval(() => !document.hidden && void load(), 10_000)
    return () => {
      clearInterval(poll)
      round++
    }
  })
  const shown = <T extends { system?: boolean }>(l: T[]) => (own && !namespace ? l.filter((x) => !x.system) : l)
  let hidden = $derived([...new Set([...(o?.hidden ?? []), ...(things?.hidden ?? [])])])
  let bad = $derived(shown(things?.pods ?? []).filter((p) => !p.ok).length)
  const age = (s: string) => ago(Date.now() - Date.parse(s))
  const gib = (s: string) => (/Ki$/.test(s) ? `${(parseInt(s) / 1048576).toFixed(1)} GiB` : s)
  const ready = (w: Workload) => w.ready >= w.want

  const act = async (fn: () => Promise<unknown>, done: string) => {
    try {
      await fn()
      toasts.push({ kind: 'info', title: done })
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
    await load()
  }

  let busy = $state(false)
  let formError = $state('')
  let deploy = $state<(Omit<DeployWish, 'env'> & { env: string; named: boolean }) | null>(null)
  let yaml = $state<{ text: string; result: { object: string; error?: string }[]; tried: boolean } | null>(null)
  let change = $state<{ w: Workload; replicas: number; container: string; image: string } | null>(null)
  let pod = $state<{ p: Pod; container: string; what: 'logs' | 'shell'; log: string } | null>(null)
  let target = $derived(namespace || (o?.namespaces.includes('default') ? 'default' : (o?.namespaces[0] ?? 'default')))
  async function send(e: Event, fn: () => Promise<void>) {
    e.preventDefault()
    busy = true
    formError = ''
    try {
      await fn()
    } catch (x) {
      formError = errorText(x)
    } finally {
      busy = false
      void load()
    }
  }
  const saveDeploy = async () => {
    const { named: _named, env, ...d } = $state.snapshot(deploy!)
    await away.deploy(id, { ...d, env: envLines(env) })
    toasts.push({ kind: 'info', title: t('{name} is being started', { name: d.name }) })
    deploy = null
  }
  const saveYAML = (only: boolean) => async () => {
    yaml!.result = await away.apply(id, yaml!.text, target, only)
    yaml!.tried = only
    if (!only && yaml!.result.every((r) => !r.error)) {
      toasts.push({ kind: 'info', title: t('Applied') })
      yaml = null
    }
  }
  const saveChange = async () => {
    const { w, replicas, container, image } = change!
    if (w.kind !== 'daemonsets' && replicas !== w.want) await away.change(id, w, { replicas })
    if (image.trim() !== w.containers.find((c) => c.name === container)?.image) await away.change(id, w, { image: image.trim(), container })
    toasts.push({ kind: 'info', title: t('Saved') })
    change = null
  }
  async function look(p: Pod, what: 'logs' | 'shell', container = p.containers[0]?.name ?? '') {
    const mine = { p, container, what, log: '' }
    pod = mine
    if (what !== 'logs') return
    let log: string
    try {
      log = (await away.logs(id, p, container)) || t('Nothing was written yet.')
    } catch (e) {
      log = errorText(e)
    }
    if (pod && pod.p === p && pod.container === container && pod.what === 'logs') pod.log = log
  }
</script>

{#if error}<div class="ui-error-box">{error}</div>{/if}
{#if o && things}
  <div class="bar filter">
    <span class="right"><select class="ui-input" bind:value={namespace} aria-label={t('Namespace')}><option value="">{t('All namespaces')}</option>{#each o.namespaces as n (n)}<option value={n}>{n}</option>{/each}</select>
      {#if !namespace}<label class="small"><input type="checkbox" bind:checked={own} /> {t('hide what belongs to the cluster itself')}</label>{/if}
      <span class="small muted">Kubernetes {o.version}</span></span>
    <span class="right"><button class="ui-btn" onclick={() => { formError = ''; yaml = { text: '', result: [], tried: false } }}>{t('Apply YAML')}</button>
      <button class="ui-btn primary" onclick={() => { formError = ''; deploy = { namespace: target, name: '', image: '', replicas: 1, port: 80, env: '', reach: '', named: false } }}><Plus size={14} /> {t('New application')}</button></span>
  </div>
  {#if hidden.length}<p class="small muted">{t('This sign-in may not see: {what}', { what: hidden.join(', ') })}</p>{/if}
  <nav class="tabs" aria-label={o.name}>{#each TABS as x (x.key)}<button class:on={view === x.key} aria-current={view === x.key ? 'page' : undefined} onclick={() => router.navigate(awayHref(id, x.key), { replace: true })}>{x.label}{#if x.key === 'pods' && bad} <span class="pill drop">{bad}</span>{/if}</button>{/each}</nav>

  <section class="ui-panel card scroll">
    {#if view === ''}
      <table class="t"><thead><tr><th>{t('Name')}</th><th>{t('Running')}</th><th>{t('Image')}</th><th></th></tr></thead><tbody>
        {#each shown(things.workloads) as w (w.kind + w.namespace + w.name)}<tr>
          <td><strong>{w.name}</strong><br /><span class="small muted">{w.namespace} · {KIND[w.kind]}</span></td>
          <td><span class="dot" class:up={ready(w)} class:warn={!ready(w) && w.ready > 0}></span>{w.ready} / {w.want}</td>
          <td class="mono small">{#each w.containers as c (c.name)}<div>{c.image}</div>{/each}</td>
          <td class="right-cell">{#if !w.system}<button class="ui-btn sm" onclick={() => { formError = ''; change = { w, replicas: w.want, container: w.containers[0]?.name ?? '', image: w.containers[0]?.image ?? '' } }}>{t('Change')}</button>{/if}
            <ConfirmButton label={t('Restart')} confirm={t('Replace its pods one by one?')} run={() => act(() => away.change(id, w, { restart: true }), t('{name} is restarted', { name: w.name }))} />
            {#if !w.system}<ConfirmButton label={t('Delete')} confirm={t('Delete it with its pods?')} run={() => act(() => away.removeObject(id, w), t('{name} is deleted', { name: w.name }))} />{/if}</td>
        </tr>{:else}<tr><td colspan="4" class="muted">{t('Nothing runs here yet. New application starts one from an image.')}</td></tr>{/each}</tbody></table>
    {:else if view === 'pods'}
      <table class="t"><thead><tr><th>{t('Name')}</th><th>{t('State')}</th><th>{t('Node')}</th><th>{t('Started')}</th><th></th></tr></thead><tbody>
        {#each shown(things.pods) as p (p.namespace + p.name)}<tr>
          <td><strong>{p.name}</strong><br /><span class="small muted">{p.namespace}</span></td>
          <td><span class="dot" class:up={p.ok}></span>{p.state}{#if p.restarts} <span class="small muted">{t('{n} restarts', { n: p.restarts })}</span>{/if}{#if p.why}<br /><span class="small">{p.why}</span>{/if}</td>
          <td class="small">{p.node || '–'}<br /><span class="mono muted">{p.address}</span></td><td class="small">{age(p.created)}</td>
          <td class="right-cell"><button class="ui-btn sm" onclick={() => look(p, 'logs')}>{t('Log')}</button> <button class="ui-btn sm" disabled={p.state !== 'Running'} onclick={() => look(p, 'shell')}>{t('Shell')}</button>
            <ConfirmButton label={t('Delete')} confirm={t('Delete it? Its application starts a new one')} run={() => act(() => away.removeObject(id, { ...p, kind: 'pods' }), t('{name} is deleted', { name: p.name }))} /></td>
        </tr>{:else}<tr><td colspan="5" class="muted">{t('No pods.')}</td></tr>{/each}</tbody></table>
    {:else if view === 'entries'}
      <table class="t"><thead><tr><th>{t('Name')}</th><th>{t('Kind')}</th><th>{t('Address')}</th><th>{t('Ports')}</th><th></th></tr></thead><tbody>
        {#each shown(things.entries) as e (e.kind + e.namespace + e.name)}<tr><td><strong>{e.name}</strong><br /><span class="small muted">{e.namespace}</span></td><td>{e.type}</td><td class="mono small">{#each e.addresses as a (a)}<div>{a}</div>{/each}</td><td class="mono small">{e.ports.join(', ')}</td>
          <td class="right-cell">{#if !e.system}<ConfirmButton label={t('Delete')} confirm={t('Delete it? Nobody reaches the application through it then')} run={() => act(() => away.removeObject(id, e), t('{name} is deleted', { name: e.name }))} />{/if}</td></tr>
        {:else}<tr><td colspan="5" class="muted">{t('Nothing can be reached from outside its pods yet.')}</td></tr>{/each}</tbody></table>
    {:else if view === 'nodes'}
      <table class="t"><thead><tr><th>{t('Name')}</th><th>{t('State')}</th><th>{t('CPUs')}</th><th>{t('Memory')}</th><th>{t('System')}</th><th>{t('Version')}</th></tr></thead><tbody>
        {#each o.nodes as n (n.name)}<tr><td><strong>{n.name}</strong></td><td><span class="dot" class:up={n.ready}></span>{n.ready ? t('ready') : t('not ready')}{#if n.closed} <span class="pill warn">{t('takes no new pods')}</span>{/if}</td><td>{n.cpus}</td><td>{gib(n.memory)}</td><td>{n.system}</td><td class="mono small">{n.version}</td></tr>
        {:else}<tr><td colspan="6" class="muted">{t('No nodes.')}</td></tr>{/each}</tbody></table>
    {:else}
      <table class="t"><thead><tr><th>{t('When')}</th><th>{t('About')}</th><th>{t('What')}</th></tr></thead><tbody>
        {#each things.warnings as e, i (i)}<tr><td class="small">{age(e.at)}</td><td class="small">{e.about}<br /><span class="muted">{e.namespace}</span></td><td class="small"><strong>{e.reason}</strong>{#if e.count > 1} ×{e.count}{/if}<br />{e.message}</td></tr>
        {:else}<tr><td colspan="3" class="muted">{t('No warnings.')}</td></tr>{/each}</tbody></table>
    {/if}
  </section>
{:else if !error}<p class="muted">{t('Loading…')}</p>{/if}

<Dialog open={!!deploy} title={t('New application')} width={600} onclose={() => (deploy = null)}>
  {#if deploy && o}<form class="deck-form" id="away-deploy" onsubmit={(e) => send(e, saveDeploy)}>
    <label>{t('Image')}<input class="ui-input mono" bind:value={deploy.image} oninput={() => deploy && !deploy.named && (deploy.name = nameFrom(deploy.image))} placeholder="nginx" required spellcheck="false" autocapitalize="off" /><span class="hint">{t('A registry you signed in to under Containers elsewhere is used for private images.')}</span></label>
    <div class="row"><label>{t('Name')}<input class="ui-input" bind:value={deploy.name} oninput={() => (deploy!.named = true)} pattern="[a-z]([a-z0-9-]*[a-z0-9])?" maxlength="50" required /></label>
      <label>{t('Namespace')}<select class="ui-input" bind:value={deploy.namespace}>{#each o.namespaces.filter((n) => !n.startsWith('kube-')) as n (n)}<option value={n}>{n}</option>{/each}</select></label></div>
    <div class="row"><label>{t('Copies')}<input class="ui-input" type="number" min="1" max="1000" bind:value={deploy.replicas} required /></label>
      <label>{t('Port it listens on')}<input class="ui-input" type="number" min="0" max="65535" bind:value={deploy.port} required /><span class="hint">{t('0: none')}</span></label>
      <label>{t('Reached')}<select class="ui-input" bind:value={deploy.reach}><option value="">{t('inside the cluster only')}</option><option value="node">{t('on a port of every node')}</option><option value="public">{t('publicly, through a load balancer')}</option></select></label></div>
    {#if deploy.reach === 'public'}<p class="hint">{t('In a cloud a load balancer costs money.')}</p>{/if}
    <label>{t('Environment variables')}<textarea class="ui-input mono" rows="3" bind:value={deploy.env} placeholder="NAME=value" spellcheck="false"></textarea></label>
    {#if formError}<div class="ui-error-box">{formError}</div>{/if}
  </form>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (deploy = null)}>{t('Cancel')}</button><button class="ui-btn primary" type="submit" form="away-deploy" disabled={busy}>{t('Start')}</button>{/snippet}
</Dialog>

<Dialog open={!!yaml} title={t('Apply YAML')} width={760} onclose={() => (yaml = null)}>
  {#if yaml}<form class="deck-form" id="away-yaml" onsubmit={(e) => send(e, saveYAML(false))}>
    <textarea class="ui-input mono" rows="16" bind:value={yaml.text} oninput={() => (yaml!.result = [])} required spellcheck="false" aria-label="YAML" placeholder="apiVersion: v1&#10;kind: ConfigMap"></textarea>
    <p class="hint">{t('What exists is changed, what does not is made. Objects without a namespace go to {name}.', { name: target })}</p>
    {#each yaml.result as r, i (i)}<p class="small"><span class="dot" class:up={!r.error}></span>{r.object} {r.error ?? (yaml.tried ? t('would be taken') : t('applied'))}</p>{/each}
    {#if formError}<div class="ui-error-box">{formError}</div>{/if}
  </form>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (yaml = null)}>{t('Cancel')}</button><button class="ui-btn" disabled={busy || !yaml?.text.trim()} onclick={(e) => send(e, saveYAML(true))}>{t('Only check')}</button><button class="ui-btn primary" type="submit" form="away-yaml" disabled={busy || !yaml?.text.trim()}>{t('Apply')}</button>{/snippet}
</Dialog>

<Dialog open={!!change} title={change?.w.name ?? ''} onclose={() => (change = null)}>
  {#if change}<form class="deck-form" id="away-workload" onsubmit={(e) => send(e, saveChange)}>
    {#if change.w.kind !== 'daemonsets'}<label>{t('Copies')}<input class="ui-input" type="number" min="0" max="1000" bind:value={change.replicas} required /></label>{/if}
    {#if change.w.containers.length > 1}<label>{t('Container')}<select class="ui-input" bind:value={change.container} onchange={() => (change!.image = change!.w.containers.find((c) => c.name === change!.container)?.image ?? '')}>{#each change.w.containers as c (c.name)}<option value={c.name}>{c.name}</option>{/each}</select></label>{/if}
    <label>{t('Image')}<input class="ui-input mono" bind:value={change.image} required spellcheck="false" /></label>
    {#if formError}<div class="ui-error-box">{formError}</div>{/if}
  </form>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (change = null)}>{t('Cancel')}</button><button class="ui-btn primary" type="submit" form="away-workload" disabled={busy}>{t('Save')}</button>{/snippet}
</Dialog>

<Dialog open={!!pod} title={pod?.p.name ?? ''} width={900} onclose={() => (pod = null)}>
  {#if pod}
    {#if pod.p.containers.length > 1}<label class="small">{t('Container')} <select class="ui-input" value={pod.container} onchange={(e) => look(pod!.p, pod!.what, e.currentTarget.value)}>{#each pod.p.containers as c (c.name)}<option value={c.name}>{c.name}</option>{/each}</select></label>{/if}
    {#if pod.what === 'logs'}<pre class="log">{pod.log || t('Loading…')}</pre>
    {:else}{#key pod.container}<ContainerShell path={away.shellPath(id, pod.p, pod.container)} />{/key}{/if}
  {/if}
  {#snippet footer()}{#if pod?.what === 'logs'}<button class="ui-btn" onclick={() => look(pod!.p, 'logs', pod!.container)}>{t('Look again')}</button>{/if}<button class="ui-btn primary" onclick={() => (pod = null)}>{t('Close')}</button>{/snippet}
</Dialog>

<style>
  .filter {
    flex-wrap: wrap;
  }
  .scroll {
    overflow-x: auto;
  }
  .log {
    max-height: 60vh;
    overflow: auto;
    margin: 0;
    padding: 10px;
    background: var(--surface-2);
    font: 12px/1.5 var(--font-mono);
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }
</style>
