<script lang="ts">
  import { t } from '../../i18n.svelte'
  import type { Srv } from '../../servers.svelte'
  let { s }: { s: Srv } = $props()
  let command = $state('')
  let out = $state<{ command: string; output: string; code: number }[]>([])
  let busy = $state(false)
  async function run() {
    const c = command.trim()
    if (!c || busy) return
    busy = true
    if (await s.change(async () => (out = [...out, { command: c, ...(await s.post<{ output: string; code: number }>('/run', { command: c })) }].slice(-50)))) command = ''
    busy = false
  }
</script>

<section class="ui-panel card">
  <h3>{t('Run a command')}</h3>
  {#each out as o, i (i)}<pre class="code">{s.windows ? '>' : '#'} {o.command}{'\n'}{o.output}{o.code ? `\n[${o.code}]` : ''}</pre>{/each}
  <form class="right" onsubmit={(e) => (e.preventDefault(), void run())}><input class="ui-input mono" bind:value={command} spellcheck="false" autocapitalize="off" placeholder={s.windows ? 'Get-Service' : 'uptime'} aria-label={t('Command')} /><button class="ui-btn sm primary" disabled={!command.trim() || busy}>{busy ? t('Running…') : t('Run')}</button></form>
</section>
