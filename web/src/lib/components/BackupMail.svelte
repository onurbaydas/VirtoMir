<script lang="ts">
  // Mailboxes inside a backup: search, and take one message or all of them (docs/instant.md).
  import Download from '@lucide/svelte/icons/download'
  import { errorText } from '../api'
  import { formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { instant, type BackupLook, type InsideMail } from '../instant'

  let { look, host }: { look: BackupLook; host?: string } = $props()

  let path = $state('')
  let box = $derived(look.mailboxes.find((m) => m.path === path) ?? look.mailboxes[0])
  let search = $state('')
  let found = $state<InsideMail | null>(null)
  let error = $state('')
  let turn = 0

  async function load(p: string, words: string) {
    const mine = ++turn
    found = null
    error = ''
    try {
      const got = await instant.messages(look.id, p, words, host)
      if (mine === turn) found = got
    } catch (e) {
      if (mine === turn) error = errorText(e)
    }
  }
  $effect(() => {
    if (!box) return
    const p = box.path
    search = ''
    void load(p, '')
  })
  const when = (s: string) => (s.startsWith('0001') ? '' : new Date(s).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' }))
</script>

{#if box}
  <form class="bar" onsubmit={(e) => { e.preventDefault(); void load(box.path, search) }}>
    <select class="ui-input" aria-label={t('Mailbox')} value={box.path} onchange={(e) => (path = e.currentTarget.value)}>
      {#each look.mailboxes as m (m.path)}<option value={m.path}>{m.who} · {m.folder || t('Inbox')} ({m.messages})</option>{/each}
    </select>
    <input class="ui-input" type="search" placeholder={t('Sender, receiver or subject')} aria-label={t('Search')} bind:value={search} />
    <button class="ui-btn sm">{t('Search')}</button>
    <a class="ui-btn sm" href={instant.messageURL(look.id, box.path, '', host)} download title={box.path}><Download size={14} /> {t('All of it')} ({formatBytes(box.sizeBytes)})</a>
  </form>
  {#if error}<div class="ui-error-box">{error}</div>{/if}
  <div class="list">
    {#if found}
      {#each found.messages as m (m.id)}
        <div class="row">
          <div class="name">
            <strong>{m.subject || t('(no subject)')}</strong>
            <span class="muted">{[m.to ? `${m.from} → ${m.to}` : m.from, when(m.date), formatBytes(m.sizeBytes)].filter(Boolean).join(' · ')}</span>
          </div>
          <a class="ui-btn sm ghost" href={instant.messageURL(look.id, box.path, m.id, host)} download aria-label={t('Download {name}', { name: m.subject || t('(no subject)') })}><Download size={14} /></a>
        </div>
      {:else}<p class="muted">{t('Nothing here.')}</p>{/each}
    {:else if !error}<p class="muted">{t('Loading…')}</p>{/if}
  </div>
  {#if found && (found.more || found.messages.length >= 300)}<p class="muted">{t('The newest {n} are shown, out of the newest {m} that were searched. Narrow the search to see others.', { n: found.messages.length, m: found.searched })}</p>{/if}
{/if}

<style>
  .bar {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    margin-bottom: 8px;
  }
  .bar .ui-input {
    flex: 1 1 200px;
    min-width: 0;
  }
  .list {
    max-height: 46vh;
    overflow: auto;
  }
  .row {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 6px 0;
    border-top: 1px solid var(--border);
  }
  .name {
    display: grid;
    flex: 1;
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .name .muted {
    font-size: 12px;
  }
  .muted {
    color: var(--text-2);
  }
</style>
