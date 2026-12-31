<script lang="ts">
  // Adds a server of any supported platform: its address is enough to find out what runs there,
  // then a user and password, then a look at its certificate or SSH key (ADR-0086).
  import Radar from '@lucide/svelte/icons/radar'
  import Search from '@lucide/svelte/icons/search'
  import { errorText } from '../api'
  import { CLOUD_KINDS, experimental, hostNameFor, hypervisors, KIND_NAMES, REMOTE_KINDS, SSH_KINDS, USUAL_USER, type Confirm, type Found, type HypervisorKind, type Hypervisor } from '../hypervisors'
  import { t } from '../i18n.svelte'
  import { imports, type Cloud } from '../imports'
  import { track } from '../jobs'
  import { router } from '../router.svelte'
  import { toasts } from '../toast.svelte'
  import CloudForm from './CloudForm.svelte'
  import Dialog from './Dialog.svelte'

  let { have, first = '', onclose, onadded }: { have: Hypervisor[]; first?: HypervisorKind | ''; onclose: () => void; onadded: () => void } = $props()

  let address = $state('')
  // svelte-ignore state_referenced_locally
  let kind = $state<HypervisorKind | ''>(first)
  let user = $state('')
  let password = $state('')
  let token = $state('')
  let region = $state('')
  let typedName = $state('')
  let install = $state(true)

  // An account of a public cloud instead of a server.
  let clouds = $state<Cloud[] | null>(null)
  let inCloud = $state(false)
  async function chooseCloud() {
    inCloud = true
    error = ''
    try {
      clouds ??= await imports.clouds()
    } catch (e) {
      error = errorText(e)
    }
  }
  function cloudAdded(_: Cloud[], name: string) {
    toasts.push({ kind: 'info', title: t('{name} connected', { name }) })
    onadded()
    onclose()
  }

  let looking = $state(false)
  let scanning = $state(false)
  let found = $state<Found[] | null>(null)
  let scanned = $state<Found[] | null>(null)
  let confirm = $state<Confirm | null>(null)
  let saving = $state(false)
  let error = $state('')

  let ssh = $derived(!!kind && SSH_KINDS.includes(kind))
  let atVirtomir = $derived(found?.some((f) => f.kind === 'virtomir') ?? false)
  let taken = $derived(have.filter((h) => h.id.startsWith(`${kind}@`)).map((h) => h.name))
  let name = $derived(typedName || (address.trim() || kind !== 'incus' ? hostNameFor(address, kind || 'host', taken) : 'incus'))
  let login = $derived(user || (kind ? (USUAL_USER[kind] ?? '') : ''))

  async function look() {
    const a = address.trim()
    if (!a || looking) return
    looking = true
    error = ''
    found = null
    try {
      const got = await hypervisors.detect(a)
      if (a !== address.trim()) return
      found = got
      const best = got.find((f) => f.kind !== 'virtomir' && f.sure) ?? got.find((f) => f.kind !== 'virtomir')
      if (best) take(best)
    } catch (e) {
      error = errorText(e)
    } finally {
      looking = false
    }
  }
  function take(f: Found) {
    if (f.kind === 'virtomir') return
    kind = f.kind
    user = password = ''
  }
  async function scan() {
    scanning = true
    error = ''
    try {
      scanned = await hypervisors.scan()
    } catch (e) {
      error = errorText(e)
    } finally {
      scanning = false
    }
  }
  function pick(f: Found) {
    address = f.address
    found = [f]
    typedName = ''
    take(f)
  }
  function retype() {
    found = null
    confirm = null
    if (!first) kind = ''
  }

  let problem = $derived(
    !address.trim() && kind !== 'incus' ? t('Type its address, or look for it on the network.')
    : !kind ? t('Choose what runs there.')
    : kind === 'incus' && !token.trim() ? t('Paste the token.')
    : kind !== 'incus' && !login ? t('Type the user name.')
    : kind !== 'incus' && !ssh && !password ? t('Type the password.')
    : !/^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/.test(name) ? t('The name takes small letters, digits and dashes.')
    : taken.includes(name) ? t('A host with this name is here already.') : '',
  )

  async function submit() {
    if (problem || saving || !kind) return
    saving = true
    error = ''
    const host = address.trim().replace(/^[^@/]*@/, '')
    const known = { name, password, ...(confirm ?? {}) }
    try {
      if (kind === 'kvm' && install) {
        const job = await hypervisors.install({ ...known, address: `${login}@${host}` })
        if (job.confirm) return void (confirm = job.confirm)
        track(job, { success: t('{name} joined the cluster', { name }), onSuccess: onadded })
      } else {
        const r = await hypervisors.addRemote(
          kind === 'incus' ? { kind, name, address: address.trim(), token: token.trim() }
          : ssh ? { ...known, kind, address: `${login}@${host}` }
          : { ...known, kind, address: address.trim(), username: login, ...(region.trim() ? { region: region.trim() } : {}) },
        )
        if (r.confirm) return void (confirm = { ...confirm, ...r.confirm })
        toasts.push({ kind: 'info', title: t('{name} connected', { name }) })
        onadded()
      }
      onclose()
    } catch (e) {
      error = errorText(e)
      confirm = null
    } finally {
      saving = false
    }
  }
</script>

<Dialog open title={t('Add a server')} subtitle={t('VirtoMir finds out what runs there and manages its machines from here')} width={600} {onclose}>
  {#if !first && !confirm}
    <div class="what" role="group" aria-label={t('What to add')}>
      <button type="button" class="ui-btn" class:ghost={inCloud} aria-pressed={!inCloud} onclick={() => ((inCloud = false), (error = ''))}>{t('A server')}</button>
      <button type="button" class="ui-btn" class:ghost={!inCloud} aria-pressed={inCloud} onclick={() => void chooseCloud()}>{t('A cloud account')}</button>
    </div>
  {/if}
  {#if inCloud}
    <div class="deck-form">
      <p class="hint">{t('Its machines show up here with their prices; you can make, resize and delete them, take snapshots and change their firewall. Clouds are experimental: they were tried against made-up answers, not with real accounts yet.')}</p>
      {#if error}<div class="ui-error-box">{error}</div>{/if}
      {#if clouds}<CloudForm kinds={CLOUD_KINDS} have={clouds} onsaved={cloudAdded} />{/if}
    </div>
  {:else}<form id="hv-add" class="deck-form" onsubmit={(e) => (e.preventDefault(), void (kind || !address.trim() ? submit() : look()))}>
    {#if confirm}
      <p>{t('This is the first connection to {name}. Compare this with what the server itself shows; a different one means that something else is answering.', { name: address.trim() })}</p>
      {#if confirm.fingerprint}<div class="ui-field"><span class="label">{t('Certificate (SHA-256)')}</span><code class="print">{confirm.fingerprint}</code></div>{/if}
      {#if confirm.sshFingerprint}<div class="ui-field"><span class="label">{t('SSH key')}</span><code class="print">{confirm.sshFingerprint}</code>
        <span class="hint">{t('On the server:')} <code>ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub</code></span></div>{/if}
      <p class="hint">{t('VirtoMir remembers it, and refuses to connect when it changes.')}</p>
    {:else}
      <div class="ui-field"><label class="label" for="hv-address">{t('Address')}{#if kind === 'incus'} <span class="muted">{t('(optional)')}</span>{/if}</label>
        <div class="find">
          <input id="hv-address" class="ui-input mono" bind:value={address} oninput={retype} onchange={() => !kind && void look()} placeholder="pve-01.example.com" autocapitalize="off" spellcheck="false" />
          <button type="button" class="ui-btn" disabled={!address.trim() || looking} onclick={() => void look()}><Search size={14} /> {looking ? t('Looking…') : t('Find out')}</button>
          <button type="button" class="ui-btn ghost" disabled={scanning} onclick={() => void scan()}><Radar size={14} /> {scanning ? t('Searching…') : t('Search the network')}</button>
        </div>
        {#if kind === 'incus'}<span class="hint">{t('The token knows it. Fill it in only when this host reaches the other one at another address.')}</span>{/if}
      </div>
      {#if scanned}
        <div class="found" role="list" aria-label={t('Servers on this network')}>
          {#each scanned as f (f.kind + f.address)}
            <div role="listitem"><button type="button" disabled={f.added || f.kind === 'virtomir'} class:on={f.address === address} onclick={() => pick(f)}>
              <span class="mono">{f.address}</span><span>{f.kind === 'virtomir' ? 'VirtoMir' : KIND_NAMES[f.kind]}{f.sure ? '' : ' ?'}{f.name ? ` · ${f.name}` : ''}</span>{#if f.added}<span class="muted">{t('added')}</span>{/if}
            </button></div>
          {:else}<p class="hint">{t('Nothing answered on the networks of this host. Type the address instead.')}</p>{/each}
        </div>
      {/if}
      {#if atVirtomir}<p class="hint">{t('VirtoMir runs there already. Bring it in as a cluster member instead:')} <a href={router.scoped('/cluster')} onclick={router.link}>{t('Cluster')}</a></p>{/if}
      {#if found && !found.length}<p class="hint">{t('Nothing known answered there. Check the address and the firewall, or choose the platform yourself.')}</p>{/if}
      {#if kind || found || error}
        <label class="ui-field"><span class="label">{t('Platform')}</span><select class="ui-input" bind:value={kind}>{#if !kind}<option value="">–</option>{/if}{#each REMOTE_KINDS as k (k)}<option value={k}>{KIND_NAMES[k]}{experimental(k) ? ` (${t('experimental')})` : ''}</option>{/each}</select>
          {#if kind && experimental(kind)}<span class="hint">{t('Not tried against a real one yet. Start with machines you can spare.')}</span>{/if}</label>
      {/if}
      {#if kind === 'incus'}
        <label class="ui-field"><span class="label">{t('Token')}</span><textarea class="ui-input mono" rows="4" bind:value={token} spellcheck="false"></textarea>
          <span class="hint">{t('Run this on the other host and paste what it prints:')} <code>incus config trust add virtomir</code>. {t('It must listen on the network:')} <code>incus config set core.https_address :8443</code></span></label>
      {:else if kind}
        <div class="row">
          <label class="ui-field"><span class="label">{t('User name')}</span><input class="ui-input mono" value={login} oninput={(e) => (user = e.currentTarget.value)} autocomplete="off" autocapitalize="off" spellcheck="false" /></label>
          <label class="ui-field"><span class="label">{t('Password')}{#if ssh} <span class="muted">{t('(optional)')}</span>{/if}</span><input class="ui-input" type="password" bind:value={password} autocomplete="new-password" /></label>
        </div>
        <p class="hint">{ssh ? t('Used once, to leave this host’s SSH key there; the password is not kept. Without one, the key has to be there already.')
          : kind === 'proxmox' ? t('Exchanged for an API token of its own when that user may make one. What is kept is encrypted.')
          : t('Kept encrypted on this host.')}</p>
        {#if kind === 'openstack'}<label class="ui-field"><span class="label">{t('Region')} <span class="muted">{t('(optional)')}</span></span><input class="ui-input mono" bind:value={region} autocapitalize="off" spellcheck="false" /></label>{/if}
        {#if kind === 'kvm'}
          <fieldset class="how">
            <legend class="label">{t('How')}</legend>
            <label><input type="radio" bind:group={install} value={true} /> <span><strong>{t('Install VirtoMir there')}</strong><br /><span class="hint">{t('Everything this host can do, live migration included. It joins this cluster by itself. Needs root and a Debian, Ubuntu, Fedora or RHEL system.')}</span></span></label>
            <label><input type="radio" bind:group={install} value={false} /> <span><strong>{t('Only manage it from here')}</strong><br /><span class="hint">{t('Nothing is installed there. Power, console, snapshots, hardware and backups over SSH.')}</span></span></label>
          </fieldset>
        {/if}
      {/if}
      {#if kind}<label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input mono" value={name} oninput={(e) => (typedName = e.currentTarget.value)} autocapitalize="off" spellcheck="false" /></label>{/if}
      {#if kind && problem}<p class="hint">{problem}</p>{/if}
    {/if}
    {#if error}<div class="ui-error-box">{error}</div>{/if}
  </form>{/if}
  {#snippet footer()}
    {#if confirm}<button class="ui-btn ghost" onclick={() => (confirm = null)}>{t('Back')}</button>{:else}<button class="ui-btn ghost" onclick={onclose}>{t('Cancel')}</button>{/if}
    {#if !inCloud}<button class="ui-btn primary" form="hv-add" disabled={!!problem || saving || looking} title={problem}>{saving ? t('Connecting…') : confirm ? t('It is the same, connect') : t('Connect')}</button>{/if}
  {/snippet}
</Dialog>

<style>
  .what {
    display: flex;
    gap: 8px;
    margin-bottom: 14px;
  }
  .find {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
  }
  .find input {
    flex: 1 1 200px;
  }
  .print {
    overflow-wrap: anywhere;
    font-size: 13px;
  }
  .found {
    max-height: 200px;
    overflow: auto;
    border: 1px solid var(--border);
  }
  .found button {
    display: flex;
    gap: 14px;
    width: 100%;
    padding: 8px 12px;
    border: 0;
    border-bottom: 1px solid var(--border);
    background: none;
    color: var(--text);
    font-size: 13px;
    text-align: left;
    cursor: pointer;
  }
  .found button:hover:not(:disabled),
  .found button.on {
    background: var(--surface-2);
  }
  .found button:disabled {
    color: var(--text-3);
    cursor: default;
  }
  .found p {
    padding: 8px 12px;
    margin: 0;
  }
  .how {
    margin: 0;
    padding: 0;
    border: 0;
    display: grid;
    gap: 8px;
  }
  .how label {
    display: flex;
    gap: 8px;
    align-items: flex-start;
    font-size: 13px;
  }
</style>
