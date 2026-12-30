<script lang="ts">
  import { t } from '../i18n.svelte'
  // The machine page's Backups tab: back up now, the machine's backups, its schedules.
  import Archive from '@lucide/svelte/icons/archive'
  import { api, errorText, type BackupInfo } from '../api'
  import { hypervisors } from '../hypervisors'
  import { track } from '../jobs'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import BackupList from './BackupList.svelte'
  import SchedulesCard from './SchedulesCard.svelte'

  /** platform: a machine on another platform (its uuid is hypervisor:id), which writes the backup itself. */
  let { uuid, name, active, container = false, platform, snapshots = true }: { uuid: string; name: string; active: boolean; container?: boolean; platform?: { hypervisor: string; id: string }; snapshots?: boolean } = $props()

  let backups = $state<BackupInfo[] | null>(null)
  let dir = $state('')
  let error = $state('')
  let incremental = $state(true)

  async function load() {
    try {
      const r = await api.backups(uuid)
      backups = r.backups
      dir = r.dir
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void load()
  })

  let starting = $state(false)
  async function backupNow() {
    if (starting) return
    starting = true
    try {
      const job = platform ? await hypervisors.backup(platform) : await api.backupNow(uuid, incremental)
      track(job, { success: t('{name} backed up', { name }), onSuccess: () => void load() })
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Backup not started'), detail: errorText(e) })
    } finally {
      starting = false
    }
  }
</script>

<SchedulesCard {uuid} platform={!!platform} {snapshots} />

<section class="ui-panel card">
  <header class="head">
    <div>
      <h2><Archive size={16} /> {t('Backups')}</h2>
      <p class="muted">
        {t('Stored in')} <span class="mono">{dir || '…'}</span>.
        {platform ? t('The platform exports the whole machine. A restored backup becomes a KVM machine on this host.') : container ? (active ? t('Its files are packed into one archive. The container is paused meanwhile, or only for a moment where its folder is on btrfs or ZFS.') : t('Its files are packed into one archive.')) : active ? 'Backing up a running machine does not stop it.' : t('The machine is off: its disks are copied as they are.')}
      </p>
    </div>
    <div class="now">
      <button class="ui-btn primary" disabled={!session.can('operator') || starting} title={session.why('operator')} onclick={backupNow}>
        <Archive size={15} /> {t('Back up now')}
      </button>
      {#if !container && !platform}
      <label class="ui-switch" title={t('A running machine with qcow2 disks copies only what changed since its previous backup; otherwise the backup is full.')}>
        <input type="checkbox" bind:checked={incremental} /> {t('Only what changed')}
      </label>
      {/if}
    </div>
  </header>
  {#if error}
    <div class="ui-error-box">{error}</div>
  {:else if backups === null}
    <p class="muted">{t('Loading…')}</p>
  {:else if backups.length === 0}
    <p class="empty">{t('No backups yet. Back up now, or turn on automatic backups above.')}</p>
  {:else}
    <BackupList {backups} onchange={load} />
  {/if}
</section>

<style>
  .card {
    padding: 16px 18px;
  }
  .head {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 12px;
    margin-bottom: 10px;
    flex-wrap: wrap;
  }
  h2 {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0 0 4px;
    font-size: 14.5px;
    font-weight: 600;
  }
  .now {
    display: flex;
    flex-direction: column;
    align-items: flex-end;
    gap: 6px;
  }
  .muted {
    margin: 0;
    color: var(--text-3);
    font-size: 12.5px;
  }
  .empty {
    margin: 8px 0 4px;
    color: var(--text-3);
    font-size: 13px;
  }
</style>
