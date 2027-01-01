<script lang="ts">
  // Containers that do not run on servers VirtoMir signs in to: engines of other hosts over
  // TLS, Kubernetes clusters, services of clouds, and the sign-ins to image registries.
  import '../deck.css'
  import Plus from '@lucide/svelte/icons/plus'
  import RefreshCw from '@lucide/svelte/icons/refresh-cw'
  import { away, awayHref, envLines, nameFrom, type AwayPlace, type AwayRegistry, type CloudApp, type NewApp, type PlaceWish } from '../away'
  import ConfirmButton from '../components/ConfirmButton.svelte'
  import Dialog from '../components/Dialog.svelte'
  import { t } from '../i18n.svelte'
  import { errorText } from '../reply'
  import { router } from '../router.svelte'
  import { toasts } from '../toast.svelte'

  let { tab = '' }: { tab?: string } = $props()
  const TABS = [
    { key: '', label: t('Hosts and clusters') },
    { key: 'services', label: t('Cloud Run and ECS') },
    { key: 'registries', label: t('Registries') },
  ]
  let view = $derived(TABS.some((x) => x.key === tab) ? tab : '')
  const go = (k: string) => router.navigate(`/away${k ? '#' + k : ''}`, { replace: true })
  const KINDS = { docker: 'Docker', podman: 'Podman', kubernetes: 'Kubernetes' }

  let places = $state<AwayPlace[] | null>(null)
  let registries = $state<AwayRegistry[]>([])
  let clusters = $state<AwayPlace[] | null>(null)
  let apps = $state<CloudApp[] | null>(null)
  let accounts = $state<string[]>([])
  let errors = $state<Record<string, string>>({})
  let error = $state('')
  let looking = $state(false)

  async function load(fresh = false) {
    const at = view
    looking = true
    try {
      const s = await away.state()
      places = s.places
      registries = s.registries
      error = ''
      if (at === '') {
        const r = await away.clusters(fresh)
        clusters = r.clusters
        errors = r.errors
      } else if (at === 'services') {
        const r = await away.apps(fresh)
        apps = r.services
        accounts = r.accounts
        errors = r.errors
      } else errors = {}
    } catch (e) {
      error = errorText(e)
    } finally {
      looking = false
    }
  }
  $effect(() => {
    void router.host
    void view
    void load()
  })

  let place = $state<PlaceWish | null>(null)
  let registry = $state<(AwayRegistry & { secret: string; known: boolean }) | null>(null)
  let app = $state<(Omit<NewApp, 'env'> & { env: string; named: boolean }) | null>(null)
  let change = $state<{ app: CloudApp; min: number; max: number; want: number; container: string; image: string } | null>(null)
  let busy = $state(false)
  let formError = $state('')
  const fresh = (kind: PlaceWish['kind']): PlaceWish => ({ id: '', name: '', kind, address: '', ca: '', cert: '', key: '', kubeconfig: '' })
  const open = (fn: () => void) => {
    formError = ''
    fn()
  }
  async function send(e: SubmitEvent, fn: () => Promise<unknown>, done: string) {
    e.preventDefault()
    busy = true
    try {
      await fn()
      place = registry = app = change = null
      toasts.push({ kind: 'info', title: done })
      await load()
    } catch (x) {
      formError = errorText(x)
    } finally {
      busy = false
    }
  }
  const act = async (fn: () => Promise<unknown>, done: string) => {
    try {
      await fn()
      toasts.push({ kind: 'info', title: done })
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
    await load()
  }
  /** What a cert.pem, key.pem or kubeconfig was dropped on. */
  async function fill(e: Event & { currentTarget: HTMLInputElement }) {
    for (const f of e.currentTarget.files ?? []) {
      const text = await f.text()
      if (!place) return
      if (/PRIVATE KEY/.test(text)) place.key = text
      else if (/^ca/i.test(f.name)) place.ca = text
      else if (/BEGIN CERTIFICATE/.test(text)) place.cert = text
      else place.kubeconfig = text
    }
  }
  const soon = (p: AwayPlace) => !!p.until && Date.parse(p.until) - Date.now() < 30 * 86_400_000
  const startChange = (a: CloudApp) => open(() => (change = { app: a, min: a.min, max: a.max || 100, want: a.want, container: a.containers[0]?.name ?? '', image: a.containers[0]?.image ?? '' }))
  function saveChange() {
    const { app: a, min, max, want, container, image } = change!
    const c: Parameters<typeof away.changeApp>[1] = {}
    if (a.kind === 'run') {
      if (min !== a.min) c.min = min
      if (max !== (a.max || 100)) c.max = max
    } else if (!a.daemon && want !== a.want) c.want = want
    if (image.trim() !== (a.containers.find((x) => x.name === container)?.image ?? '')) Object.assign(c, { image: image.trim(), container })
    return Object.keys(c).length ? away.changeApp(a.id, c) : Promise.resolve()
  }
  const STATE = { ready: t('running'), changing: t('changing'), failed: t('failed') }
</script>

<svelte:head><title>{t('Containers elsewhere')} · VirtoMir</title></svelte:head>

<div class="deck">
  <header class="page-head"><div><h1>{t('Containers elsewhere')}</h1><p class="lead"><span class="pill warn">{t('experimental')}</span> {t('Docker and Podman of other hosts, Kubernetes clusters, Cloud Run and ECS, and the registries images come from.')}</p></div>
    <span class="right">
      {#if view !== 'registries'}<button class="ui-btn ghost" disabled={looking} title={t('Ask the cloud accounts again')} onclick={() => load(true)}><RefreshCw size={14} /> {looking ? t('Looking…') : t('Look again')}</button>{/if}
      {#if view === ''}<button class="ui-btn" onclick={() => open(() => (place = fresh('docker')))}><Plus size={14} /> {t('Docker or Podman')}</button><button class="ui-btn primary" onclick={() => open(() => (place = fresh('kubernetes')))}><Plus size={14} /> {t('Cluster')}</button>
      {:else if view === 'services'}<button class="ui-btn primary" disabled={!accounts.length} title={accounts.length ? '' : t('Needs an account of Google Cloud')} onclick={() => open(() => (app = { account: accounts[0], region: 'europe-west3', name: '', image: '', port: 8080, env: '', max: 3, public: false, named: false }))}><Plus size={14} /> {t('New Cloud Run service')}</button>
      {:else}<button class="ui-btn primary" onclick={() => open(() => (registry = { host: 'docker.io', user: '', secret: '', known: false }))}><Plus size={14} /> {t('Sign in to a registry')}</button>{/if}
    </span></header>
  <nav class="tabs" aria-label={t('Containers elsewhere')}>{#each TABS as x (x.key)}<button class:on={view === x.key} aria-current={view === x.key ? 'page' : undefined} onclick={() => go(x.key)}>{x.label}</button>{/each}</nav>
  {#if error}<div class="ui-error-box">{error}</div>{/if}
  {#each Object.entries(errors) as [name, why] (name)}<div class="ui-error-box">{t('{name} did not answer: {why}', { name, why })}</div>{/each}

  {#if view === ''}
    {#if places}
      <section class="ui-panel card wide-table">
        <h3>{t('Added here')}</h3>
        {#if places.length}<table class="t"><thead><tr><th>{t('Name')}</th><th>{t('Kind')}</th><th>{t('Address')}</th><th></th></tr></thead><tbody>
          {#each places as p (p.id)}<tr>
            <td><a href={router.scoped(awayHref(p.id))} onclick={router.link}><strong>{p.name}</strong></a>{#if soon(p)}<br /><span class="pill warn">{t('certificate ends {when}', { when: new Date(p.until!).toLocaleDateString() })}</span>{/if}</td>
            <td>{KINDS[p.kind]}</td><td class="mono small">{p.address}</td>
            <td class="right-cell"><button class="ui-btn sm ghost" onclick={() => open(() => (place = { ...fresh(p.kind === 'kubernetes' ? 'kubernetes' : 'docker'), id: p.id, name: p.name, address: p.address }))}>{t('Change')}</button><ConfirmButton label={t('Forget')} confirm={t('Forget it? Nothing changes there')} run={() => act(() => away.remove(p.id), t('{name} is no longer listed', { name: p.name }))} /></td>
          </tr>{/each}</tbody></table>
        {:else}<p class="muted">{t('Nothing yet. Add the Docker or Podman of another host by its address and certificates, or a Kubernetes cluster by its kubeconfig.')}</p>{/if}
      </section>
      <section class="ui-panel card wide-table">
        <h3>{t('Found in your cloud accounts')}</h3>
        {#if clusters === null}<p class="muted">{t('Looking…')}</p>
        {:else if clusters.length}<table class="t"><thead><tr><th>{t('Name')}</th><th>{t('Kind')}</th><th>{t('Region')}</th><th>{t('Version')}</th><th>{t('State')}</th></tr></thead><tbody>
          {#each clusters as c (c.id)}<tr><td><a href={router.scoped(awayHref(c.id))} onclick={router.link}><strong>{c.name}</strong></a></td><td>{c.cloud} <span class="muted">{c.account}</span></td><td>{c.region}</td><td class="mono small">{c.version}</td><td>{c.state}</td></tr>{/each}</tbody></table>
        {:else}<p class="muted">{t('EKS, GKE and AKS clusters of the accounts under Servers and platforms show up here by themselves. None was found.')} <a href="/hypervisors" onclick={router.link}>{t('Cloud accounts')}</a></p>{/if}
      </section>
    {/if}
  {:else if view === 'services'}
    {#if apps === null}{#if !error}<p class="muted">{t('Looking…')}</p>{/if}
    {:else}
      {#each apps as a (a.id)}<section class="ui-panel card">
        <div class="bar"><div><strong>{a.name}</strong> <span class="pill {a.state === 'ready' ? '' : a.state === 'failed' ? 'drop' : 'warn'}">{STATE[a.state]}</span> <span class="small muted">{a.kind === 'run' ? 'Cloud Run' : `ECS · ${a.cluster}`} · {a.region} · {a.account}</span><br />
            <span class="small">{#if a.kind === 'run'}{t('{min} to {max} copies, as they are needed', { min: a.min, max: a.max || 100 })}{:else if a.daemon}{t('one on every machine')}{:else}{t('{n} of {total} running', { n: a.running, total: a.want })}{/if}</span>{#if a.url}{' '}<a class="small" href={a.url} target="_blank" rel="noopener noreferrer">{a.url}</a>{/if}</div>
          <span class="right"><button class="ui-btn sm" onclick={() => startChange(a)}>{t('Change')}</button>
            <ConfirmButton label={t('Roll out again')} confirm={t('Replace the copies that run?')} run={() => act(() => away.changeApp(a.id, { again: true }), t('{name} is rolled out again', { name: a.name }))} />
            <ConfirmButton label={t('Delete')} confirm={t('Delete it for good?')} run={() => act(() => away.removeApp(a.id), t('{name} is deleted', { name: a.name }))} /></span></div>
        {#each a.containers as c (c.name)}<p class="mono small muted">{c.image}</p>{/each}
        {#if a.why}<p class="small">{a.why}</p>{/if}
      </section>{:else}<section class="ui-panel card"><p class="muted">{t('Services of Cloud Run and ECS in your cloud accounts show up here by themselves. None was found.')} <a href="/hypervisors" onclick={router.link}>{t('Cloud accounts')}</a></p></section>{/each}
    {/if}
  {:else if places}
    <section class="ui-panel card wide-table">
      <p class="small muted">{t('Used whenever an image is downloaded: on this host, on servers and hosts elsewhere, for containers from images, and for clusters you deploy to from here. ECR, Artifact Registry and Azure registries of your cloud accounts need no sign-in.')}</p>
      {#if registries.length}<table class="t"><thead><tr><th>{t('Registry')}</th><th>{t('User')}</th><th></th></tr></thead><tbody>
        {#each registries as r (r.host)}<tr><td class="mono">{r.host === 'docker.io' ? 'Docker Hub' : r.host}</td><td>{r.user}</td><td class="right-cell"><button class="ui-btn sm ghost" onclick={() => open(() => (registry = { ...r, secret: '', known: true }))}>{t('Change')}</button><ConfirmButton label={t('Forget')} confirm={t('Forget this sign-in?')} run={() => act(() => away.removeRegistry(r.host), t('Signed out of {name}', { name: r.host }))} /></td></tr>{/each}</tbody></table>
      {:else}<p>{t('No registry is signed in to. Public images need none.')}</p>{/if}
    </section>
  {/if}
</div>

<Dialog open={!!place} title={place?.kind === 'kubernetes' ? t('Kubernetes cluster') : t('Docker or Podman of another host')} width={620} onclose={() => (place = null)}>
  {#if place}<form class="deck-form" id="away-place" onsubmit={(e) => send(e, () => away.save($state.snapshot(place!)), t('Connected'))}>
    <label>{t('Name')}<input class="ui-input" bind:value={place.name} maxlength="60" placeholder={place.kind === 'kubernetes' ? t('Production') : t('the address')} /></label>
    {#if place.kind === 'kubernetes'}
      <label>kubeconfig<textarea class="ui-input mono" rows="9" bind:value={place.kubeconfig} required={!place.id} spellcheck="false" placeholder="apiVersion: v1&#10;kind: Config"></textarea><span class="hint">{place.id ? t('Empty: the one that is kept.') : t('With the certificates inside: kubectl config view --raw --flatten --minify')}</span></label>
      <label>{t('Or choose the file')}<input class="ui-input" type="file" onchange={fill} /></label>
    {:else}
      <label>{t('Address')}<input class="ui-input mono" bind:value={place.address} placeholder="docker.example.com:2376" required spellcheck="false" autocapitalize="off" /></label>
      <label>{t('Certificates')}<input class="ui-input" type="file" multiple accept=".pem,.crt,.key" onchange={fill} /><span class="hint">{t('Choose ca.pem, cert.pem and key.pem together, the files DOCKER_CERT_PATH points to. They are kept encrypted.')}</span></label>
      <details open={!!(place.ca || place.cert || place.key)}><summary>{t('Or paste them')}</summary>
        {#each [['ca', 'ca.pem'], ['cert', 'cert.pem'], ['key', 'key.pem']] as const as [k, label] (k)}<label>{label}<textarea class="ui-input mono" rows="3" bind:value={place[k]} spellcheck="false"></textarea></label>{/each}
      </details>
      {#if place.id}<p class="hint">{t('Certificates left empty stay as they are, as long as the address does.')}</p>{/if}
      <p class="hint">{t('For a host you can sign in to over SSH there is nothing to set up: add it under Operating systems.')}</p>
    {/if}
    {#if formError}<div class="ui-error-box">{formError}</div>{/if}
  </form>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (place = null)}>{t('Cancel')}</button><button class="ui-btn primary" type="submit" form="away-place" disabled={busy}>{busy ? t('Connecting…') : t('Connect')}</button>{/snippet}
</Dialog>

<Dialog open={!!registry} title={t('Sign in to a registry')} onclose={() => (registry = null)}>
  {#if registry}<form class="deck-form" id="away-registry" onsubmit={(e) => send(e, () => away.saveRegistry({ host: registry!.host, user: registry!.user, secret: registry!.secret }), t('Signed in'))}>
    <label>{t('Registry')}<input class="ui-input mono" list="away-hosts" bind:value={registry.host} required disabled={registry.known} spellcheck="false" autocapitalize="off" /><datalist id="away-hosts"><option value="docker.io"></option><option value="ghcr.io"></option><option value="quay.io"></option><option value="registry.gitlab.com"></option></datalist></label>
    <label>{t('User')}<input class="ui-input" bind:value={registry.user} required autocomplete="off" spellcheck="false" autocapitalize="off" /></label>
    <label>{t('Password or access token')}<input class="ui-input" type="password" bind:value={registry.secret} required autocomplete="new-password" /><span class="hint">{t('A token that may only read images is enough, and can be taken back.')}</span></label>
    {#if formError}<div class="ui-error-box">{formError}</div>{/if}
  </form>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (registry = null)}>{t('Cancel')}</button><button class="ui-btn primary" type="submit" form="away-registry" disabled={busy}>{busy ? t('Signing in…') : t('Sign in')}</button>{/snippet}
</Dialog>

<Dialog open={!!app} title={t('New Cloud Run service')} width={600} onclose={() => (app = null)}>
  {#if app}<form class="deck-form" id="away-app" onsubmit={(e) => send(e, () => { const { named: _named, env, ...a } = $state.snapshot(app!); return away.createApp({ ...a, env: envLines(env) }) }, t('{name} is being made', { name: app!.name }))}>
    <label>{t('Image')}<input class="ui-input mono" bind:value={app.image} oninput={() => app && !app.named && (app.name = nameFrom(app.image))} placeholder="nginx" required spellcheck="false" autocapitalize="off" /></label>
    <div class="row"><label>{t('Name')}<input class="ui-input" bind:value={app.name} oninput={() => (app!.named = true)} pattern="[a-z]([a-z0-9-]*[a-z0-9])?" maxlength="49" required /></label>
      <label>{t('Port it listens on')}<input class="ui-input" type="number" min="1" max="65535" bind:value={app.port} required /></label></div>
    <div class="row"><label>{t('Cloud account')}<select class="ui-input" bind:value={app.account}>{#each accounts as a (a)}<option value={a}>{a}</option>{/each}</select></label>
      <label>{t('Region')}<input class="ui-input" list="run-regions" bind:value={app.region} required /><datalist id="run-regions">{#each ['europe-west3', 'europe-west1', 'europe-west4', 'europe-north1', 'us-central1', 'us-east1', 'asia-northeast1', 'me-central1'] as r (r)}<option value={r}></option>{/each}</datalist></label>
      <label>{t('Copies at most')}<input class="ui-input" type="number" min="1" max="1000" bind:value={app.max} required /></label></div>
    <label>{t('Environment variables')}<textarea class="ui-input mono" rows="2" bind:value={app.env} placeholder="NAME=value" spellcheck="false"></textarea></label>
    <label class="check"><input type="checkbox" bind:checked={app.public} /> {t('Everybody may call it. Otherwise only who Google lets in')}</label>
    <p class="hint">{t('Google charges for the time its copies work; without calls none runs.')}</p>
    {#if formError}<div class="ui-error-box">{formError}</div>{/if}
  </form>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (app = null)}>{t('Cancel')}</button><button class="ui-btn primary" type="submit" form="away-app" disabled={busy}>{t('Create')}</button>{/snippet}
</Dialog>

<Dialog open={!!change} title={change?.app.name ?? ''} onclose={() => (change = null)}>
  {#if change}<form class="deck-form" id="away-change" onsubmit={(e) => send(e, saveChange, t('Saved'))}>
    {#if change.app.kind === 'run'}<div class="row"><label>{t('Copies at least')}<input class="ui-input" type="number" min="0" max="1000" bind:value={change.min} required /></label><label>{t('Copies at most')}<input class="ui-input" type="number" min="1" max="1000" bind:value={change.max} required /></label></div><p class="hint">{t('Copies that always run are always paid for.')}</p>
    {:else if !change.app.daemon}<label>{t('Copies')}<input class="ui-input" type="number" min="0" max="1000" bind:value={change.want} required /></label>{/if}
    {#if change.app.containers.length > 1}<label>{t('Container')}<select class="ui-input" bind:value={change.container} onchange={() => (change!.image = change!.app.containers.find((x) => x.name === change!.container)?.image ?? '')}>{#each change.app.containers as c (c.name)}<option value={c.name}>{c.name}</option>{/each}</select></label>{/if}
    <label>{t('Image')}<input class="ui-input mono" bind:value={change.image} required spellcheck="false" /></label>
    {#if formError}<div class="ui-error-box">{formError}</div>{/if}
  </form>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (change = null)}>{t('Cancel')}</button><button class="ui-btn primary" type="submit" form="away-change" disabled={busy}>{t('Save')}</button>{/snippet}
</Dialog>

<style>
  .wide-table {
    overflow-x: auto;
  }
</style>
