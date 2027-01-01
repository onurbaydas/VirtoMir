<script lang="ts">
  // The desktops somebody may use. Nothing is shown to those who have none.
  import '../deck.css'
  import { desktops, rdpFile, type MyDesktop } from '../desktops'
  import { t } from '../i18n.svelte'
  import { errorText } from '../reply'
  import { router } from '../router.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import MonitorPlay from '@lucide/svelte/icons/monitor-play'

  let { onloaded }: { onloaded?: (n: number) => void } = $props()
  let mine = $state<MyDesktop[]>([])
  let busy = $state('')
  const key = (d: MyDesktop) => `${d.hostId ?? ''}/${d.pool}`

  async function load() {
    try {
      mine = await desktops.mine()
      onloaded?.(mine.length)
    } catch {
      /* the next round asks again */
    }
  }
  $effect(() => {
    void load()
    const poll = setInterval(() => !document.hidden && void load(), 10_000)
    return () => clearInterval(poll)
  })

  async function open(d: MyDesktop) {
    // Opened at the click, or the browser takes it for a pop-up.
    const tab = window.open('', '_blank')
    busy = key(d)
    try {
      const got = await desktops.claim(d)
      const to = router.hostHref(d.hostId ?? null, `/console/${got.uuid}`)
      if (tab) tab.location.href = to
      else location.href = to
    } catch (e) {
      tab?.close()
      toasts.push({ kind: 'error', title: d.name, detail: errorText(e) })
    } finally {
      busy = ''
      await load()
    }
  }
  function rdp(d: MyDesktop) {
    const a = document.createElement('a')
    a.href = URL.createObjectURL(new Blob([rdpFile(d.addresses[0])], { type: 'application/x-rdp' }))
    a.download = `${d.pool}.rdp`
    a.click()
    setTimeout(() => URL.revokeObjectURL(a.href), 1000)
  }
</script>

{#if mine.length}
  <section class="ui-panel desks">
    <h2>{t('My desktops')}</h2>
    {#each mine as d (key(d))}
      <div class="desk">
        <div><strong>{d.name}</strong>{#if d.host} <span class="small muted">{d.host}</span>{/if}<br />
          <span class="small muted">{d.kind === 'fresh' ? t('As new every time: save your files somewhere else before you give it back.') : t('Yours alone: it stays as you leave it.')}{#if d.kind === 'fresh' && d.idleMinutes}{' '}{t('Given back {n} minutes after you close it.', { n: d.idleMinutes })}{/if}</span></div>
        <span class="acts">
          {#if d.uuid && d.addresses.length}<button class="ui-btn sm" title={t('For the remote desktop program of your computer. Remote desktop has to be switched on inside.')} onclick={() => rdp(d)}>{t('RDP file')}</button>{/if}
          {#if d.uuid && d.running}<ConfirmButton label={t('Restart')} confirm={t('Restart? What is not saved is lost')} failure={t('Not done')} run={() => desktops.restart(d)} />{/if}
          {#if d.uuid && d.kind === 'fresh'}<ConfirmButton label={t('Give back')} confirm={t('Delete what is on it?')} failure={t('Not done')} run={async () => { await desktops.giveBack(d); await load() }} />{/if}
          <button class="ui-btn primary sm" disabled={busy !== '' || (!d.uuid && d.full)} title={!d.uuid && d.full ? t('All desktops are in use') : ''} onclick={() => open(d)}><MonitorPlay size={14} /> {busy === key(d) ? t('Getting it ready…') : t('Open')}</button>
        </span>
      </div>
    {/each}
  </section>
{/if}

<style>
  .desks {
    margin-bottom: 16px;
  }
  h2 {
    padding: 14px 16px 6px;
    margin: 0;
    font-size: 15px;
  }
  .desk {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 10px 14px;
    padding: 12px 16px;
    border-top: 1px solid var(--border);
  }
  .desk > div {
    flex: 1 1 260px;
  }
  .acts {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
  }
</style>
