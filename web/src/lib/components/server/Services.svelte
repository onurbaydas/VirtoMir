<script lang="ts">
  import { session } from '../../session.svelte'
  import Plus from '@lucide/svelte/icons/plus'
  import Trash from '@lucide/svelte/icons/trash'
  import { formatBytes } from '../../format'
  import { t } from '../../i18n.svelte'
  import { list } from '../../reply'
  import { router } from '../../router.svelte'
  import { Ask, type Srv, type Unit, type UnitDetail } from '../../servers.svelte'
  import ConfirmButton from '../ConfirmButton.svelte'
  import Dialog from '../Dialog.svelte'
  import Wait from './Wait.svelte'
  let { s, open }: { s: Srv; open: string } = $props()
  const TYPES: Record<string, string> = { service: t('Services'), timer: t('Timers'), socket: t('Sockets'), mount: t('Mounts'), path: t('Paths'), target: t('Targets') }
  let type = $state('service')
  let q = $state('')
  let only = $state('')
  const units = new Ask(async () => list((await s.get<{ units: Unit[] }>(`/units?type=${type}`)).units))
  $effect(() => {
    void type
    void units.load()
  })
  let shown = $derived((units.data ?? []).filter((u) => (!q || (u.name + ' ' + u.description).toLowerCase().includes(q.toLowerCase())) && (!only || (only === 'enabled' ? u.startup === 'enabled' : u.active === only))))
  const detail = new Ask(() => s.get<UnitDetail>(`/units/${encodeURIComponent(open)}`))
  let shownOf = $state('')
  $effect(() => {
    if (open && operates && open !== shownOf) {
      shownOf = open
      detail.data = null
      void detail.load()
    }
  })
  let operates = $derived(session.operatesServer(s.id))
  let busy = $state('')
  async function act(name: string, action: string) {
    busy = name
    await s.change(() => s.post(`/units/${encodeURIComponent(name)}/actions/${action}`), t('{name}: done', { name }))
    busy = ''
    void units.load()
    if (open === name) void detail.load()
  }
  const color = (a: string) => (a === 'active' ? '' : a === 'failed' ? 'drop' : a.endsWith('ing') ? 'warn' : 'off')
  const go = (u: string) => router.navigate(s.href('services' + (u ? '/' + u : '')))
  const when = (d?: string) => (d && !d.startsWith('0001') ? new Date(d).toLocaleString() : '–')

  let edit = $state<{ name: string; text: string; override: boolean; fresh: boolean } | null>(null)
  const TEMPLATE = '[Unit]\nDescription=My program\nAfter=network-online.target\nWants=network-online.target\n\n[Service]\nExecStart=/usr/local/bin/my-program\nRestart=on-failure\nUser=nobody\n\n[Install]\nWantedBy=multi-user.target\n'
  async function save() {
    const e = edit!
    const name = /\.\w+$/.test(e.name) ? e.name : e.name + '.service'
    if (await s.change(() => s.put(`/units/${encodeURIComponent(name)}`, { text: e.text, override: e.override }), t('Saved'))) {
      edit = null
      void units.load()
      if (open === name) void detail.load()
      else go(name)
    }
  }
  let timer = $state<{ name: string; command: string; calendar: string; user: string; about: string; missed: boolean } | null>(null)
  async function saveTimer() {
    if (await s.change(() => s.put('/timers', timer), t('Saved'))) {
      timer = null
      type = 'timer'
      void units.load()
    }
  }
</script>

<div class="bar">
  <div class="right">
    <input class="ui-input" type="search" bind:value={q} placeholder={t('Search…')} aria-label={t('Search')} />
    {#if !s.windows}<select class="ui-input" bind:value={type} aria-label={t('Type')}>{#each Object.entries(TYPES) as [k, v] (k)}<option value={k}>{v}</option>{/each}</select>{/if}
    <select class="ui-input" bind:value={only} aria-label={t('State')}><option value="">{t('All')}</option><option value="active">{t('Running')}</option><option value="failed">{t('Failed')}</option><option value="inactive">{t('Stopped')}</option><option value="enabled">{t('Starts by itself')}</option></select>
  </div>
  {#if !s.windows}
    <div class="right">
      {#if session.can('admin')}
      <button class="ui-btn sm" onclick={() => (edit = { name: '', text: TEMPLATE, override: false, fresh: true })}><Plus size={13} /> {t('New service')}</button>
      <button class="ui-btn sm" onclick={() => (timer = { name: '', command: '', calendar: 'daily', user: 'root', about: '', missed: true })}><Plus size={13} /> {t('New timer')}</button>{/if}
    </div>
  {/if}
</div>

<Wait ask={units}>
  {#snippet children()}
    <div class="ui-panel"><table class="t">
      <thead><tr><th>{t('Name')}</th><th>{t('State')}</th><th>{t('At start')}</th><th></th></tr></thead>
      <tbody>
        {#each shown.slice(0, 400) as u (u.name)}
          <tr>
            <td>{#if operates}<a href={s.href('services/' + u.name)} onclick={router.link}><strong>{u.name}</strong></a>{:else}<strong>{u.name}</strong>{/if}<br /><span class="small muted">{u.description}</span></td>
            <td><span class="pill {color(u.active)}">{u.sub || u.active}</span></td>
            <td class="small">{(s.windows && { enabled: t('automatic'), disabled: t('manual'), masked: t('off') }[u.startup ?? '']) || u.startup || ''}</td>
            <td class="right-cell">
              {#if !operates}<!-- only looks -->
              {:else if type === 'service' || type === 'timer' || type === 'socket'}
                {#if u.active === 'active'}
                  <button class="ui-btn sm" disabled={busy === u.name} onclick={() => act(u.name, 'restart')}>{t('Restart')}</button>
                  {#if !u.carrier}<ConfirmButton label={t('Stop')} confirm={t('Stop {name}', { name: u.name })} run={() => act(u.name, 'stop')} />{/if}
                {:else}<button class="ui-btn sm" disabled={busy === u.name} onclick={() => act(u.name, 'start')}>{t('Start')}</button>{/if}
              {/if}
            </td>
          </tr>
        {:else}<tr><td colspan="4" class="muted">{t('Nothing found')}</td></tr>{/each}
      </tbody>
    </table></div>
  {/snippet}
</Wait>

<Dialog open={!!open && operates} title={open} subtitle={detail.data?.description} width={860} onclose={() => go('')}>
  <div class="deck">
    <Wait ask={detail}>
      {#snippet children(d)}
        <div class="right">
          <span class="pill {color(d.active)}">{d.active} {d.sub}</span>
          {#each d.active === 'active' ? (s.windows ? ['restart'] : ['restart', 'reload']) : ['start'] as a (a)}<button class="ui-btn sm" disabled={!!busy} onclick={() => act(d.name, a)}>{{ restart: t('Restart'), reload: t('Reload'), start: t('Start') }[a]}</button>{/each}
          {#if d.active === 'active' && !d.carrier}<ConfirmButton label={t('Stop')} confirm={t('Stop {name}', { name: d.name })} run={() => act(d.name, 'stop')} />{/if}
          {#if session.can('admin')}{#if d.startup === 'enabled'}{#if !d.carrier}<button class="ui-btn sm" onclick={() => act(d.name, 'disable')}>{t('Do not start by itself')}</button>{/if}
          {:else if d.startup === 'disabled'}<button class="ui-btn sm" onclick={() => act(d.name, 'enable')}>{t('Start by itself')}</button>{/if}
          {#if d.startup === 'masked'}<button class="ui-btn sm" onclick={() => act(d.name, 'unmask')}>{t('Unblock')}</button>{:else if !d.carrier}<ConfirmButton label={t('Block')} confirm={t('Nothing can start it then')} run={() => act(d.name, 'mask')} />{/if}{/if}
        </div>
        <dl>
          {#if d.command}<dt>{t('Command')}</dt><dd class="mono small">{d.command}</dd>{/if}
          {#if d.user}<dt>{t('User')}</dt><dd>{d.user}</dd>{/if}
          {#if d.pid}<dt>PID</dt><dd class="mono">{d.pid}</dd>{/if}
          {#if d.memoryBytes}<dt>{t('Memory')}</dt><dd>{formatBytes(d.memoryBytes)}</dd>{/if}
          {#if d.since && !d.since.startsWith('0001')}<dt>{t('Since')}</dt><dd>{when(d.since)}</dd>{/if}
          {#if d.type === 'timer'}<dt>{t('Next run')}</dt><dd>{when(d.next)}</dd><dt>{t('Last run')}</dt><dd>{when(d.last)}</dd>{/if}
          {#if d.restarts}<dt>{t('Restarts')}</dt><dd>{d.restarts}</dd>{/if}
          {#if d.result && d.result !== 'success'}<dt>{t('Result')}</dt><dd>{d.result}</dd>{/if}
          {#each [[t('Needs'), d.requires], [t('Needed by'), d.neededBy], [t('Triggers'), d.triggers]] as [k, l] (k)}
            {#if list(l as string[]).length}<dt>{k}</dt><dd class="small">{#each l as string[] as u (u)}<a class="mono" href={s.href('services/' + u)} onclick={router.link}>{u}</a>{' '}{/each}</dd>{/if}
          {/each}
          {#if d.path}<dt>{t('File')}</dt><dd class="mono small">{d.path}</dd>{/if}
        </dl>
        {#if !s.windows}
          <div class="right">
            <a class="ui-btn sm" href={s.href('logs/' + d.name)} onclick={router.link}>{t('Log')}</a>
            {#if !session.can('admin')}<!-- the files stay with administrators -->
            {:else if d.own}<button class="ui-btn sm" onclick={() => (edit = { name: d.name, text: d.text, override: false, fresh: false })}>{t('Edit file')}</button>
              <ConfirmButton label={t('Delete')} icon={Trash} confirm={t('Delete {name}', { name: d.name })} run={async () => (await s.change(() => s.del(`/units/${encodeURIComponent(d.name)}`), t('Deleted'))) && (go(''), void units.load())} />
            {:else}<button class="ui-btn sm" onclick={() => (edit = { name: d.name, text: d.override || '[Service]\n', override: true, fresh: false })}>{t('Change settings')}</button>{/if}
          </div>
          <pre class="code">{d.text}</pre>
          {#if d.override}<h4>{t('Your changes')}</h4><pre class="code">{d.override}</pre>{/if}
        {/if}
      {/snippet}
    </Wait>
  </div>
</Dialog>

<Dialog open={!!edit} title={edit?.fresh ? t('New service') : (edit?.name ?? '')} subtitle={edit?.override ? t('These lines are added to the file of the package, which stays as it is.') : undefined} width={760} onclose={() => (edit = null)}>
  {#if edit}
    <div class="deck-form">
      {#if edit.fresh}<label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input mono" bind:value={edit.name} placeholder="my-program.service" /></label>{/if}
      <textarea class="ui-input mono" rows="20" spellcheck="false" bind:value={edit.text} aria-label={t('File')}></textarea>
      <p class="hint">{t('systemd checks it before it is saved.')}</p>
    </div>
  {/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (edit = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!edit?.name.trim()} onclick={save}>{t('Save')}</button>{/snippet}
</Dialog>
<Dialog open={!!timer} title={t('New timer')} subtitle={t('Runs a command again and again, with its own log.')} onclose={() => (timer = null)}>
  {#if timer}
    <div class="deck-form">
      <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={timer.name} placeholder="nightly-cleanup" /></label>
      <label class="ui-field"><span class="label">{t('Command')}</span><input class="ui-input mono" bind:value={timer.command} placeholder="/usr/local/bin/cleanup.sh" /></label>
      <div class="row">
        <label class="ui-field"><span class="label">{t('When')}</span><input class="ui-input mono" list="whens" bind:value={timer.calendar} /></label>
        <label class="ui-field"><span class="label">{t('User')}</span><input class="ui-input" bind:value={timer.user} /></label>
      </div>
      <datalist id="whens">{#each ['hourly', 'daily', 'weekly', 'monthly', '*-*-* 03:00:00', 'Mon..Fri 08:30', '*:0/15'] as w (w)}<option value={w}></option>{/each}</datalist>
      <p class="hint">{t('daily, or a time such as Mon..Fri 08:30, or *:0/15 for every 15 minutes.')}</p>
    </div>
  {/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (timer = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!timer?.name || !timer.command} onclick={saveTimer}>{t('Create')}</button>{/snippet}
</Dialog>
