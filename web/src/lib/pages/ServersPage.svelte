<script lang="ts">
  // Every operating system that can be managed from here: this host, its machines, and servers
  // over SSH (ADR-0087). Several at once: updates, services, a command, a file.
  import { session } from '../session.svelte'
  import '../deck.css'
  import Plus from '@lucide/svelte/icons/plus'
  import { api, errorText, type Job } from '../api'
  import AddOverSSH from '../components/server/AddOverSSH.svelte'
  import ConfirmButton from '../components/ConfirmButton.svelte'
  import Dialog from '../components/Dialog.svelte'
  import { formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { list } from '../reply'
  import { router } from '../router.svelte'
  import { Ask, serverHref, serverPath, servers, type ServerRow, type TextFile } from '../servers.svelte'
  import { toasts } from '../toast.svelte'

  const all = new Ask(servers.list)
  // Servers that nobody watches are looked at once when the list opens, a few at a time.
  let looked = $state<Record<string, ServerRow['seen'] | null>>({})
  const seen = (s: ServerRow) => s.seen ?? looked[s.id] ?? undefined
  let looking = 0
  $effect(() => {
    for (const s of all.data?.servers ?? []) {
      if (s.seen || s.id in looked || !up(s) || looking >= 4) continue
      looked[s.id] = null
      looking++
      api.get<NonNullable<ServerRow['seen']>['system']>(serverPath(s.id, '/system'))
        .then((system) => (looked[s.id] = { at: new Date().toISOString(), system } as ServerRow['seen']))
        .catch((e) => (looked[s.id] = { at: new Date().toISOString(), error: errorText(e) } as ServerRow['seen']))
        .finally(() => {
          looking--
          looked = { ...looked }
        })
    }
  })
  $effect(() => {
    void router.host
    void all.load()
    const id = setInterval(() => !document.hidden && void all.load(), 15000)
    return () => clearInterval(id)
  })
  let q = $state('')
  let rows = $derived((all.data?.servers ?? []).filter((s) => !q || `${s.name} ${s.address ?? ''} ${seen(s)?.system?.os ?? ''}`.toLowerCase().includes(q.toLowerCase())))
  const up = (s: ServerRow) => !!s.way && (s.kind !== 'machine' || s.state === 'running')
  let marked = $state<string[]>([])
  let chosen = $derived((all.data?.servers ?? []).filter((s) => marked.includes(s.id) && up(s)))
  let ssh = $state<{ vm: string; name: string; address: string } | null>(null)
  const HINT: Record<string, string> = { 'no-exec': t('The guest agent may not run programs here; SSH works') }

  async function watch(s: ServerRow, on: boolean) {
    try {
      await api.put(serverPath(s.id, '/watch'), { on })
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
    void all.load()
  }
  async function forget(s: ServerRow) {
    try {
      await servers.remove(s.entry!)
      toasts.push({ kind: 'info', title: t('{name} removed', { name: s.name }) })
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
    void all.load()
  }
  const fullest = (s: ServerRow) => Math.max(0, ...list(seen(s)?.system?.disks).map((d) => (d.totalBytes ? (100 * d.usedBytes) / d.totalBytes : 0)))

  // Several at once.
  let many = $state<{ what: 'command' | 'service' | 'file'; command: string; unit: string; action: string; from: string; path: string } | null>(null)
  let results = $state<{ id: string; name: string; state: 'busy' | 'ok' | 'bad'; text: string }[] | null>(null)
  let done = $state('')
  async function each(title: string, fn: (s: ServerRow) => Promise<string>) {
    many = null
    done = title
    const targets = [...chosen]
    results = targets.map((s) => ({ id: s.id, name: s.name, state: 'busy', text: '' }))
    const queue = targets.map((s, i) => [s, i] as const)
    // Five at a time.
    await Promise.all(Array.from({ length: 5 }, async () => {
      for (let n = queue.shift(); n; n = queue.shift()) {
        const [s, i] = n
        try {
          const text = await fn(s)
          if (results?.[i]) Object.assign(results[i], { state: 'ok', text })
        } catch (e) {
          if (results?.[i]) Object.assign(results[i], { state: 'bad', text: errorText(e) })
        }
      }
    }))
    void all.load()
  }
  async function finished(j: Job): Promise<string> {
    for (;;) {
      await new Promise((r) => setTimeout(r, 1500))
      const now = await api.job(j.id)
      if (now.state === 'succeeded') return t('Done')
      if (now.state === 'failed') throw new Error(now.message || t('Not done'))
    }
  }
  const update = (action: 'upgrade' | 'security') => each(action === 'security' ? t('Security updates') : t('All updates'), async (s) => finished(await api.post<Job>(serverPath(s.id, `/packages/${action}`), { names: [] })))
  async function start() {
    const m = $state.snapshot(many)!
    if (m.what === 'command')
      return each(m.command, async (s) => {
        const r = await api.post<{ output: string; code: number }>(serverPath(s.id, '/run'), { command: m.command })
        if (r.code) throw new Error(`${r.output}\n[${r.code}]`)
        return r.output
      })
    if (m.what === 'service') {
      const u = /\.\w+$/.test(m.unit) ? m.unit : m.unit + '.service'
      return each(`${u}: ${m.action}`, async (s) => (await api.post(serverPath(s.id, `/units/${encodeURIComponent(u)}/actions/${m.action}`), {}), t('Done')))
    }
    let src: TextFile
    try {
      src = await api.get<TextFile>(serverPath(m.from, `/text?path=${encodeURIComponent(m.path)}`))
      if (!src.exists) throw new Error(t('{path} is not there', { path: m.path }))
    } catch (e) {
      return void toasts.push({ kind: 'error', title: t('Not read'), detail: errorText(e) })
    }
    return each(m.path, async (s) => {
      if (s.id === m.from) return t('It is from here')
      const there = await api.get<TextFile>(serverPath(s.id, `/text?path=${encodeURIComponent(m.path)}`))
      if (there.exists && there.content === src.content) return t('The same already')
      await api.put(serverPath(s.id, '/text'), { path: m.path, content: src.content, hash: there.hash })
      return t('Copied; the old one is kept')
    })
  }
  const open = (what: 'command' | 'service' | 'file') => (many = { what, command: '', unit: '', action: 'restart', from: chosen[0].id, path: '' })
</script>

<svelte:head><title>{t('Operating systems')} · VirtoMir</title></svelte:head>
<div class="deck">
  <header class="page-head"><div><h1>{t('Operating systems')}</h1><p class="lead">{t('Services, packages, users, disks, files and containers inside this host, its machines and other servers. Nothing is installed in them.')}</p></div>
    {#if all.data && !all.data.off && session.can('admin')}<button class="ui-btn primary" onclick={() => (ssh = { vm: '', name: '', address: '' })}><Plus size={14} /> {t('Add a server over SSH')}</button>{/if}</header>
  {#if all.error}<div class="ui-error-box">{all.error}</div>{/if}
  {#if all.data?.off}<div class="ui-panel card"><p>{t('Managing operating systems is turned off on this host.')} <code>-server-admin=false</code></p></div>
  {:else if all.data}
    <div class="bar"><input class="ui-input" type="search" bind:value={q} placeholder={t('Search…')} aria-label={t('Search')} />
      {#if chosen.length && session.can('admin')}<div class="right"><span class="small">{t('{n} chosen', { n: chosen.length })}</span>
        <ConfirmButton label={t('Security updates')} confirm={t('Install them on {n} servers', { n: chosen.length })} run={() => update('security')} /><ConfirmButton label={t('All updates')} confirm={t('Install them on {n} servers', { n: chosen.length })} run={() => update('upgrade')} />
        <button class="ui-btn sm" onclick={() => open('service')}>{t('Service')}</button><button class="ui-btn sm" onclick={() => open('command')}>{t('Command')}</button><button class="ui-btn sm" onclick={() => open('file')}>{t('Copy a file')}</button></div>{/if}</div>
    <div class="ui-panel"><table class="t">
      <thead><tr><th><input type="checkbox" aria-label={t('All')} checked={!!chosen.length && rows.filter(up).every((s) => marked.includes(s.id))} onchange={(e) => (marked = e.currentTarget.checked ? rows.filter(up).map((s) => s.id) : [])} /></th><th>{t('Name')}</th><th>{t('System')}</th><th>{t('State')}</th><th>{t('Watch')}</th><th></th></tr></thead>
      <tbody>
        {#each rows as s (s.id)}
          {@const y = seen(s)?.system}
          <tr class:disabled={!up(s)}>
            <td><input type="checkbox" bind:group={marked} value={s.id} disabled={!up(s)} aria-label={s.name} /></td>
            <td>{#if s.way}<a href={router.scoped(serverHref(s.id))} onclick={router.link}><strong>{s.name}</strong></a>{:else}<strong>{s.name}</strong>{/if}<br /><span class="small muted">{s.kind === 'host' ? t('this host') : s.kind === 'machine' ? t('machine') : t('server')} · {s.way === 'ssh' ? `SSH ${s.user}@${s.address}` : s.way === 'agent' ? t('guest agent') : s.way === 'local' ? t('here') : (HINT[s.hint ?? ''] ?? '')}</span></td>
            <td class="small">{y?.os ?? ''}{#if y?.memoryBytes}<br /><span class="muted">{t('Load')} {list(y.load)[0]?.toFixed(2) ?? '–'} · {formatBytes(y.memoryUsedBytes)} / {formatBytes(y.memoryBytes)}</span>{/if}</td>
            <td>{#if s.kind === 'machine' && s.state !== 'running'}<span class="pill off">{t('not running')}</span>
              {:else if seen(s)?.error}<span class="pill drop" title={seen(s)?.error}>{t('no answer')}</span>
              {:else if seen(s)}
                {#if list(y?.failedUnits).length}<a class="pill drop" href={router.scoped(serverHref(s.id, 'services'))} onclick={router.link}>{t('{n} services failed', { n: y!.failedUnits.length })}</a>{/if}
                {#if fullest(s) >= 85}<a class="pill warn" href={router.scoped(serverHref(s.id, 'storage'))} onclick={router.link}>{t('disk {n}% full', { n: Math.round(fullest(s)) })}</a>{/if}
                {#if seen(s)?.securityUpdates}<a class="pill warn" href={router.scoped(serverHref(s.id, 'packages'))} onclick={router.link}>{t('{n} security updates', { n: seen(s)?.securityUpdates })}</a>{/if}
                {#if y?.rebootRequired}<span class="pill warn">{t('wants a restart')}</span>{/if}
                {#if !list(y?.failedUnits).length && fullest(s) < 85 && !seen(s)?.securityUpdates && !y?.rebootRequired}<span class="pill">{t('no problem')}</span>{/if}
              {/if}</td>
            <td><input type="checkbox" checked={s.watched} disabled={!s.way || !session.can('admin')} onchange={(e) => watch(s, e.currentTarget.checked)} aria-label={t('Watch {name}', { name: s.name })} title={t('Look at it every few minutes and raise alerts')} /></td>
            <td class="right-cell">{#if session.can('admin') && s.kind === 'machine' && s.way !== 'ssh' && s.state === 'running'}<button class="ui-btn sm" onclick={() => (ssh = { vm: s.id.slice(3), name: s.name, address: '' })}>{t('Use SSH')}</button>{/if}
              {#if s.entry}<ConfirmButton label={s.kind === 'machine' ? t('Stop using SSH') : t('Remove')} confirm={t('Forget how to sign in there')} run={() => forget(s)} />{/if}</td>
          </tr>
        {/each}
      </tbody>
    </table></div>
    <p class="hint" style="margin-top: 14px">{t('Watched servers are looked at every few minutes: failed services, full disks, certificates and updates become alerts.')}</p>
  {:else if !all.error}<p class="muted">{t('Loading…')}</p>{/if}
</div>

{#if ssh}<AddOverSSH {...ssh} onclose={() => (ssh = null)} onadded={(id) => ((ssh = null), router.navigate(serverHref(id)))} />{/if}
<Dialog open={!!many} title={many?.what === 'command' ? t('Run a command on {n} servers', { n: chosen.length }) : many?.what === 'service' ? t('A service on {n} servers', { n: chosen.length }) : t('Copy a file to {n} servers', { n: chosen.length })} onclose={() => (many = null)}>
  {#if many}<div class="deck-form">
    {#if many.what === 'command'}<textarea class="ui-input mono" rows="4" spellcheck="false" bind:value={many.command} aria-label={t('Command')}></textarea>
    {:else if many.what === 'service'}<label class="ui-field"><span class="label">{t('Service')}</span><input class="ui-input mono" bind:value={many.unit} placeholder="nginx" /></label>
      <label class="ui-field"><span class="label">{t('What')}</span><select class="ui-input" bind:value={many.action}><option value="restart">{t('Restart')}</option><option value="reload">{t('Reload')}</option><option value="start">{t('Start')}</option><option value="stop">{t('Stop')}</option><option value="enable">{t('Start at boot')}</option><option value="disable">{t('Not at boot')}</option></select></label>
    {:else}<label class="ui-field"><span class="label">{t('From')}</span><select class="ui-input" bind:value={many.from}>{#each (all.data?.servers ?? []).filter(up) as s (s.id)}<option value={s.id}>{s.name}</option>{/each}</select></label>
      <label class="ui-field"><span class="label">{t('File')}</span><input class="ui-input mono" bind:value={many.path} placeholder="/etc/chrony.conf" /></label><p class="hint">{t('A text file. Each server checks it first and keeps the old one.')}</p>{/if}
  </div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (many = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!many || (many.what === 'command' ? !many.command.trim() : many.what === 'service' ? !many.unit.trim() : !many.path.startsWith('/'))} onclick={start}>{t('Do it')}</button>{/snippet}
</Dialog>
<Dialog open={!!results} title={done} width={760} onclose={() => (results = null)}>
  <div class="deck">{#each results ?? [] as r (r.id)}<p><span class="pill {r.state === 'bad' ? 'drop' : r.state === 'busy' ? 'off' : ''}">{r.state === 'busy' ? t('working') : r.state === 'bad' ? t('failed') : t('done')}</span> <strong>{r.name}</strong></p>{#if r.text}<pre class="code">{r.text}</pre>{/if}{/each}</div>
</Dialog>
