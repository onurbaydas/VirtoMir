<script lang="ts">
  // What a backup can do without being restored: start at once, or prove itself.
  import Database from '@lucide/svelte/icons/database'
  import Play from '@lucide/svelte/icons/play'
  import FlaskConical from '@lucide/svelte/icons/flask-conical'
  import { api, errorText, type BackupInfo, type Pool } from '../api'
  import { cluster } from '../cluster.svelte'
  import { formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { instant, instantName, type BackupLook } from '../instant'
  import { track } from '../jobs'
  import { machineHref, router } from '../router.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import BackupDatabases from './BackupDatabases.svelte'
  import Dialog from './Dialog.svelte'

  /** host: the cluster member the backup is on, when it is not necessarily the one shown. */
  let { backup, host, onchange }: { backup: BackupInfo; host?: string; onchange?: () => void } = $props()

  // Archives of containers and of other platforms have to be unpacked first.
  let able = $derived(!(backup as { kind?: string }).kind && !backup.foreign)

  let open = $state(false)
  let name = $state('')
  let pool = $state('')
  let pools = $state<Pool[]>([])
  let network = $state('off')
  let force = $state(false)
  let risky = $state('')
  let busy = $state(false)
  let error = $state('')

  async function ask() {
    name = instantName(backup.domain)
    network = 'off'
    force = false
    risky = error = ''
    open = true
    try {
      pools = (await (host ? api.poolsOn(host) : api.pools())).filter((p) => p.active && ['dir', 'netfs', 'fs'].includes(p.type)).sort((a, b) => b.availableBytes - a.availableBytes)
      if (!pools.some((p) => p.name === pool)) pool = pools[0]?.name ?? ''
    } catch (e) {
      error = errorText(e)
    }
  }
  async function start(e: SubmitEvent) {
    e.preventDefault()
    if (busy) return
    busy = true
    error = risky = ''
    try {
      const job = await instant.start({ backup: backup.id, name, pool, network, force }, host)
      const m = host ? cluster.members.find((x) => x.id === host) : undefined
      open = false
      track(job, {
        success: t('{name} runs from the backup', { name }),
        host,
        onSuccess: (j) => {
          onchange?.()
          if (j.result) m ? router.go(m.self ? null : m.id, `/machines/${j.result}`) : router.navigate(machineHref(j.result))
        },
        onFailure: (j) => {
          if (/start it anyway/i.test(j.message ?? '')) {
            risky = j.message ?? ''
            open = true
          }
        },
      })
    } catch (err) {
      error = errorText(err)
    } finally {
      busy = false
    }
  }
  async function prove() {
    try {
      track(await instant.prove(backup.id, host), { success: t('{name}: the backup was proven', { name: backup.domain }), host, onSuccess: onchange, onFailure: onchange })
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Could not start'), detail: errorText(e) })
    }
  }
  let look = $state<BackupLook | null>(null)
  let looking = $state(false)
  async function databases() {
    looking = true
    try {
      track(await instant.look(backup.id, host), {
        success: t('The databases of {name} are ready', { name: backup.domain }),
        host,
        onSuccess: async (j) => {
          looking = false
          look = (await instant.overview(host)).looks.find((x) => x.id === j.result) ?? null
          onchange?.()
        },
        onFailure: () => (looking = false),
      })
    } catch (e) {
      looking = false
      toasts.push({ kind: 'error', title: t('Could not start'), detail: errorText(e) })
    }
  }
  let missing = $derived(!pools.length ? t('There is no started directory or NFS pool. Create one under Storage first.') : !/^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$/.test(name) ? t('Give the machine a name (letters, digits, . _ + -).') : risky && !force ? t('Confirm the risk first.') : '')
</script>

{#if able}
  <button class="ui-btn sm ghost" disabled={!session.can('admin')} title={session.why('admin') || t('Start the backup in a network that leads nowhere, look whether it comes up, and delete the copy again')} onclick={prove}>
    <FlaskConical size={14} /> {t('Prove')}
  </button>
  <button class="ui-btn sm" disabled={!session.can('admin')} title={session.why('admin') || t('Run a machine straight from this backup, without copying it first')} onclick={ask}>
    <Play size={14} /> {t('Start now…')}
  </button>
  <button class="ui-btn sm ghost" disabled={!session.can('admin') || looking} title={session.why('admin') || t('Take a database or a single table out of this backup')} onclick={databases}>
    <Database size={14} /> {looking ? t('Starting it…') : t('Databases…')}
  </button>
{/if}

{#if look}<BackupDatabases {look} {host} onclose={() => { look = null; onchange?.() }} />{/if}

<Dialog {open} title={t('Start from the backup')} subtitle={`${backup.domain}, ${new Date(backup.created).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })}`} onclose={() => (open = false)}>
  <form id="instant-form" class="form" onsubmit={start}>
    <p class="text">{t('A new machine starts within seconds and reads from the backup, which is never written to. Move it to its pool afterwards while it runs, or throw it away.')} <span class="exp">{t('experimental')}</span></p>
    <label class="ui-field">
      <span class="label">{t('Name of the new machine')}</span>
      <input class="ui-input" bind:value={name} required maxlength="64" />
    </label>
    <label class="ui-field">
      <span class="label">{t('Keep what it writes in')}</span>
      <select class="ui-input" bind:value={pool}>
        {#each pools as p (p.name)}<option value={p.name}>{p.name} ({formatBytes(p.availableBytes)})</option>{/each}
      </select>
    </label>
    <label class="ui-field">
      <span class="label">{t('Network')}</span>
      <select class="ui-input" bind:value={network}>
        <option value="off">{t('Unplugged: its network cards are there, without a link')}</option>
        <option value="backup">{t('The networks it had: the original has to be off')}</option>
      </select>
      <span class="hint">{t('The system inside has the same addresses as the original.')}</span>
    </label>
    {#if risky}
      <div class="ui-error-box">{risky}</div>
      <label class="check"><input type="checkbox" bind:checked={force} /> {t('I accept that')}</label>
    {/if}
    {#if error}<div class="ui-error-box">{error}</div>{/if}
  </form>
  {#snippet footer()}
    {#if missing}<span class="missing">{missing}</span>{/if}
    <button class="ui-btn ghost" onclick={() => (open = false)}>{t('Cancel')}</button>
    <button class="ui-btn primary" form="instant-form" disabled={busy || !!missing}><Play size={14} /> {t('Start')}</button>
  {/snippet}
</Dialog>

<style>
  .form {
    display: flex;
    flex-direction: column;
    gap: 14px;
  }
  .text {
    margin: 0;
    color: var(--text-2);
    font-size: 13px;
  }
  .exp {
    color: var(--warn);
    font-size: 11px;
    font-weight: 600;
  }
  .check {
    display: flex;
    gap: 8px;
    align-items: center;
    font-size: 13px;
  }
  .missing {
    flex: 1;
    align-self: center;
    color: var(--on-metal-head);
    font-size: 12px;
  }
</style>
