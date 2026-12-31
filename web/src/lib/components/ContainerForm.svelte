<script lang="ts">
  // New container, or one like an existing one. The image is all that must be typed: the name
  // follows it, everything else has a default that works.
  import Plus from '@lucide/svelte/icons/plus'
  import X from '@lucide/svelte/icons/x'
  import { errorText } from '../api'
  import { containersOf, joinCommand, nameFor, specProblem, splitCommand, type Container, type ContainerDetail, type ContainerImage, type ContainerNetwork, type ContainerSpec, type ContainerVolume, type Engine, type EngineID, type Mount, type Port } from '../containers'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { live } from '../live.svelte'
  import { toasts } from '../toast.svelte'
  import Dialog from './Dialog.svelte'

  let { engines, all, like, onclose, oncreated, server = '' }: {
    /** The engines that can take a new container. */
    engines: Engine[]
    all: Container[]
    /** Fill the form from this container. */
    like?: ContainerDetail
    onclose: () => void
    oncreated: () => void
    server?: string
  } = $props()
  // svelte-ignore state_referenced_locally
  const containers = containersOf(server)

  // The form is made once from its props; svelte-ignore keeps it from being reset by a reload.
  // svelte-ignore state_referenced_locally
  const from = like
  // svelte-ignore state_referenced_locally
  let engine = $state<EngineID>(from?.engine ?? engines[0]?.id ?? 'docker')
  let image = $state(from?.image ?? '')
  let typedName = $state('')
  let command = $state('')
  let env = $state(from?.env.join('\n') ?? '')
  let ports = $state<Port[]>(from?.ports.filter((p) => p.hostPort).map((p) => ({ ...p })) ?? [])
  let mounts = $state<Mount[]>(from?.mounts.filter((m) => m.type === 'volume' || m.type === 'bind').map((m) => ({ ...m })) ?? [])
  let network = $state(from?.hostNetwork ? 'host' : (from?.networks[0]?.name ?? ''))
  let restart = $state(from?.restart ?? 'unless-stopped')
  let memoryMiB = $state<number | null>(from?.memoryMiB || null)
  let cpus = $state<number | null>(from?.cpus || null)
  if (from) command = joinCommand(from.arguments)

  let images = $state<ContainerImage[]>([])
  let volumes = $state<ContainerVolume[]>([])
  let networks = $state<ContainerNetwork[]>([])
  $effect(() => {
    // Suggestions only: without them everything can still be typed.
    void containers.images().then((r) => (images = r.items)).catch(() => {})
    void containers.volumes().then((r) => (volumes = r.items)).catch(() => {})
    void containers.networks().then((r) => (networks = r.items)).catch(() => {})
  })
  let myNetworks = $derived(networks.filter((n) => n.engine === engine && n.name !== 'none'))
  $effect(() => {
    if (myNetworks.length && network && !myNetworks.some((n) => n.name === network)) network = ''
  })

  let taken = $derived(all.filter((c) => c.engine === engine).map((c) => c.name))
  let name = $derived(typedName || nameFor(from?.name ?? image, taken))
  let host = $derived({ memoryMiB: Math.floor((live.host?.memoryKiB ?? 0) / 1024), cpus: live.host?.cpus ?? 0 })
  let words = $derived(splitCommand(command))
  let spec = $derived<ContainerSpec>({
    name, image: image.trim(), command: words ?? [], network, restart,
    env: env.split('\n').map((l) => l.trim()).filter(Boolean),
    ports: ports.map((p) => ({ ...p, hostPort: Number(p.hostPort), containerPort: Number(p.containerPort) })),
    mounts: mounts.map((m) => ({ ...m, source: m.source.trim(), target: m.target.trim() })),
    memoryMiB: Number(memoryMiB) || 0, cpus: Number(cpus) || 0,
  })
  let problem = $derived.by(() => {
    if (!words) return t('The command has a quote that is not closed.')
    switch (specProblem(spec, taken, host)) {
      case 'image': return t('Say which image to run, for example nginx.')
      case 'name': return t('The name takes letters, digits, dots, dashes and underscores.')
      case 'taken': return t('A container with this name exists already.')
      case 'memory': return t('The memory limit is between 6 MiB and what this host has ({n} MiB).', { n: host.memoryMiB })
      case 'cpus': return t('This host has {n} CPUs.', { n: host.cpus })
      case 'env': return t('Write each environment variable as NAME=value on its own line.')
      case 'ports': return t('Fill in both ports of each row (1 to 65535).')
      case 'ports-twice': return t('The same host port is listed twice.')
      case 'mounts': return t('Each storage row needs a volume name or a host folder, and a path inside the container like /data.')
    }
    return ''
  })
  let busy = $state(false)
  async function create() {
    if (problem || busy) return
    busy = true
    try {
      const job = await containers.create(engine, spec)
      track(job, { success: t('{name} is running', { name: spec.name }), onSuccess: oncreated, onFailure: oncreated })
      onclose()
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not created'), detail: errorText(e) })
    } finally {
      busy = false
    }
  }
</script>

<Dialog open title={from ? t('New container like {name}', { name: from.name }) : t('New container')} width={680} {onclose}>
  <form id="ct-new" class="deck-form" onsubmit={(e) => (e.preventDefault(), create())}>
    <div class="row">
      <label class="ui-field wide"><span class="label">{t('Image')}</span>
        <!-- svelte-ignore a11y_autofocus -->
        <input class="ui-input mono" list="ct-images" bind:value={image} placeholder="nginx" autofocus required autocapitalize="off" spellcheck="false" />
        <datalist id="ct-images">{#each images.filter((i) => i.engine === engine).flatMap((i) => i.tags) as tag (tag)}<option value={tag}></option>{/each}</datalist>
        <span class="hint">{t('From Docker Hub, or with the registry in front (ghcr.io/owner/app:1.2). It is downloaded if this host does not have it.')}</span>
      </label>
      {#if engines.length > 1}
        <label class="ui-field"><span class="label">{t('Engine')}</span>
          <select class="ui-input" bind:value={engine}>{#each engines as e (e.id)}<option value={e.id}>{e.name}</option>{/each}</select>
        </label>
      {/if}
    </div>
    <div class="row">
      <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input mono" value={name} oninput={(e) => (typedName = e.currentTarget.value)} placeholder="web" /></label>
      <label class="ui-field"><span class="label">{t('Restart')}</span>
        <select class="ui-input" bind:value={restart}>
          <option value="unless-stopped">{t('Always, unless I stop it')}</option>
          <option value="always">{t('Always')}</option>
          <option value="on-failure">{t('Only after a failure')}</option>
          <option value="no">{t('Never')}</option>
        </select>
      </label>
    </div>

    <fieldset class="ui-field">
      <span class="label">{t('Published ports')}</span>
      {#each ports as p, i (i)}
        <div class="line">
          <input class="ui-input" type="number" min="1" max="65535" bind:value={p.hostPort} aria-label={t('Port on this host')} placeholder="8080" />
          <span>→</span>
          <input class="ui-input" type="number" min="1" max="65535" bind:value={p.containerPort} aria-label={t('Port in the container')} placeholder="80" />
          <select class="ui-input" bind:value={p.protocol} aria-label={t('Protocol')}><option value="tcp">TCP</option><option value="udp">UDP</option></select>
          <select class="ui-input" value={p.hostIp ?? ''} onchange={(e) => (p.hostIp = e.currentTarget.value || undefined)} aria-label={t('Reachable from')}>
            <option value="">{t('from the network')}</option><option value="127.0.0.1">{t('from this host only')}</option>
            {#if p.hostIp && p.hostIp !== '127.0.0.1'}<option value={p.hostIp}>{p.hostIp}</option>{/if}
          </select>
          <button type="button" class="ui-btn sm ghost" aria-label={t('Remove')} onclick={() => ports.splice(i, 1)}><X size={14} /></button>
        </div>
      {/each}
      <button type="button" class="ui-btn sm add" onclick={() => ports.push({ hostPort: undefined, containerPort: undefined as unknown as number, protocol: 'tcp' })}><Plus size={13} /> {t('Publish a port')}</button>
    </fieldset>

    <fieldset class="ui-field">
      <span class="label">{t('Storage')}</span>
      {#each mounts as m, i (i)}
        <div class="line">
          <select class="ui-input" bind:value={m.type} aria-label={t('Kind of storage')}><option value="volume">{t('Volume')}</option><option value="bind">{t('Host folder')}</option></select>
          <input class="ui-input mono" bind:value={m.source} list={m.type === 'volume' ? 'ct-volumes' : undefined} aria-label={m.type === 'volume' ? t('Volume') : t('Host folder')} placeholder={m.type === 'volume' ? 'data' : '/srv/data'} />
          <span>→</span>
          <input class="ui-input mono" bind:value={m.target} aria-label={t('Path in the container')} placeholder="/data" />
          <label class="ui-switch"><input type="checkbox" bind:checked={m.readOnly} /> {t('read-only')}</label>
          <button type="button" class="ui-btn sm ghost" aria-label={t('Remove')} onclick={() => mounts.splice(i, 1)}><X size={14} /></button>
        </div>
      {/each}
      <datalist id="ct-volumes">{#each volumes.filter((v) => v.engine === engine) as v (v.name)}<option value={v.name}></option>{/each}</datalist>
      <button type="button" class="ui-btn sm add" onclick={() => mounts.push({ type: 'volume', source: '', target: '' })}><Plus size={13} /> {t('Add storage')}</button>
      <span class="hint">{t('What a container writes elsewhere is gone when it is removed. A volume that does not exist yet is created.')}</span>
    </fieldset>

    <label class="ui-field"><span class="label">{t('Environment variables')} <span class="muted">{t('(optional)')}</span></span>
      <textarea class="ui-input mono" rows="3" bind:value={env} placeholder={'TZ=Europe/Istanbul'} spellcheck="false"></textarea>
    </label>

    <details open={!!(from && (memoryMiB || cpus || command))}>
      <summary>{t('Limits, network and command')}</summary>
      <div class="deck-form">
        <div class="row">
          <label class="ui-field"><span class="label">{t('Memory limit (MiB)')}</span><input class="ui-input" type="number" min="6" max={host.memoryMiB || undefined} bind:value={memoryMiB} placeholder={t('no limit')} /></label>
          <label class="ui-field"><span class="label">{t('CPU limit')}</span><input class="ui-input" type="number" min="0.01" step="any" max={host.cpus || undefined} bind:value={cpus} placeholder={t('no limit')} /></label>
          <label class="ui-field"><span class="label">{t('Network')}</span>
            <select class="ui-input" bind:value={network}>
              <option value="">{t('the default')}</option>
              {#each myNetworks as n (n.id)}<option value={n.name}>{n.name === 'host' ? t('host (no isolation)') : n.name}</option>{/each}
            </select>
          </label>
        </div>
        <label class="ui-field"><span class="label">{t('Command')}</span><input class="ui-input mono" bind:value={command} placeholder={t('what the image starts by itself')} spellcheck="false" />
          {#if from?.engine === 'containerd'}<span class="hint">{t('containerd does not say which part was yours. It runs: {command}', { command: joinCommand(from.command) })}</span>{/if}
        </label>
      </div>
    </details>
    {#if problem && (image || from)}<p class="problem">{problem}</p>{/if}
  </form>
  {#snippet footer()}
    <button class="ui-btn ghost" onclick={onclose}>{t('Cancel')}</button>
    <button class="ui-btn primary" form="ct-new" disabled={!!problem || busy} title={problem}>{t('Create and start')}</button>
  {/snippet}
</Dialog>

<style>
  .row > .wide {
    flex: 2;
  }
  fieldset {
    border: 0;
    margin: 0;
    padding: 0;
    min-width: 0;
  }
  .line {
    display: flex;
    align-items: center;
    gap: 8px;
  }
  .line > .ui-input {
    flex: 1;
    min-width: 0;
  }
  .add {
    align-self: flex-start;
  }
  summary {
    cursor: pointer;
    color: var(--text-2);
    font-size: 13px;
    margin-bottom: 8px;
  }
  @media (max-width: 720px) {
    .line {
      flex-wrap: wrap;
    }
    .line > .ui-input {
      flex: 1 1 110px;
    }
  }
</style>
