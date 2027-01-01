<script lang="ts">
  // Segments: only what is listed reaches the machines of a tag. A segment watches first and
  // shows what it would block; putting it in force is a trial.
  import Plus from '@lucide/svelte/icons/plus'
  import Trash from '@lucide/svelte/icons/trash'
  import { api, type Project } from '../api'
  import { plural } from '../format'
  import { allowProblem, allowText, partyName, service, traffic, wouldBlock, type Allow, type Blocked, type Overview, type Segment, type Skipped, type TrafficTag } from '../flows'
  import { t } from '../i18n.svelte'
  import { slugOf } from '../netextras'
  import { errorText, list } from '../reply'
  import { session } from '../session.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import Dialog from './Dialog.svelte'

  let { o, onchange, reload }: { o: Overview; onchange: (o: Overview) => void; reload: () => Promise<void> } = $props()
  let admin = $derived(session.can('admin'))
  let names = $derived(Object.fromEntries(o.machines.map((m) => [m.id, m.name])))
  const tagName = (id: string) => o.tags.find((x) => x.id === id)?.name ?? id
  let free = $derived(o.tags.filter((x) => !o.segments.some((s) => s.tag === x.id)))
  let busy = $state(false)
  let error = $state('')

  // ---- Tags
  let tag = $state<(Omit<TrafficTag, 'members'> & { isNew: boolean }) | null>(null)
  let projects = $state<Project[]>([])
  let profiles = $derived([...new Set(o.machines.flatMap((m) => list(m.profiles)))].sort())
  $effect(() => {
    api.get<{ projects: Project[] }>('/api/v1/projects').then((r) => (projects = list(r.projects))).catch(() => (projects = []))
  })
  function editTag(x?: TrafficTag) {
    tag = x ? { id: x.id, name: x.name, machines: [...x.machines], profiles: [...list(x.profiles)], projects: [...list(x.projects)], prefix: x.prefix ?? '', isNew: false } : { id: '', name: '', machines: [], profiles: [], projects: [], prefix: '', isNew: true }
    error = ''
  }
  const flip = (l: string[] | undefined, v: string) => (list(l).includes(v) ? list(l).filter((x) => x !== v) : [...list(l), v])
  let tagProblem = $derived(!tag ? '' : !tag.name.trim() ? t('Give it a name.') : !tag.machines.length && !tag.profiles?.length && !tag.projects?.length && !tag.prefix?.trim() ? t('Choose machines, or how machines get the tag.') : tag.prefix && tag.prefix.trim().length < 2 ? t('The beginning of a name has at least 2 characters.') : '')
  async function saveTag() {
    if (!tag || tagProblem) return
    const { isNew, ...x } = $state.snapshot(tag)
    if (isNew) x.id = slugOf(x.name, o.tags.map((y) => y.id)).slice(0, 30).replace(/-+$/, '')
    await run(async () => {
      onchange(await traffic.saveTag({ ...x, name: x.name.trim(), prefix: x.prefix?.trim() || undefined }))
      tag = null
    })
  }

  // ---- Segments
  let seg = $state<{ tag: string; allow: Allow[]; ping: boolean; kinds: string[]; isNew: boolean; inForce: boolean; skipped: Skipped[]; warnings: string[] } | null>(null)
  const kindOf = (a: Allow) => (a.from.startsWith('tag:') || a.from === 'any' ? a.from : 'net')
  function editSegment(s: Segment) {
    seg = { tag: s.tag, allow: s.allow.map((a) => ({ ...a })), ping: s.ping, kinds: s.allow.map(kindOf), isNew: false, inForce: s.mode === 'enforce', skipped: [], warnings: [] }
    error = ''
  }
  async function newSegment(id: string) {
    await run(async () => {
      const d = await traffic.draft(id, 28)
      seg = { tag: id, allow: d.segment.allow, ping: d.segment.ping, kinds: d.segment.allow.map(kindOf), isNew: true, inForce: false, skipped: d.skipped, warnings: d.warnings }
    })
  }
  let segProblem = $derived(seg ? (seg.allow.map(allowProblem).find(Boolean) ?? '') : '')
  function addAllow() {
    if (!seg) return
    const first = o.tags.find((x) => x.id !== seg!.tag)
    seg.allow.push({ from: first ? 'tag:' + first.id : 'any', protocol: 'tcp', ports: '' })
    seg.kinds.push(first ? 'tag:' + first.id : 'any')
  }
  function dropAllow(i: number) {
    seg?.allow.splice(i, 1)
    seg?.kinds.splice(i, 1)
  }
  async function saveSegment() {
    if (!seg || segProblem) return
    const x = $state.snapshot(seg)
    const allow = x.allow.map((a) => ({ ...a, ports: a.protocol === 'tcp' || a.protocol === 'udp' ? a.ports || undefined : undefined, comment: a.comment || undefined }))
    const send = (confirmed: boolean): Promise<void> => guarded(x.tag, () => traffic.saveSegment(x.tag, allow, x.ping, confirmed), () => send(true))
    await send(false)
  }

  // ---- What would be blocked, shown before it is
  let preview = $state<{ tag: string; blocked: Blocked[]; go?: () => Promise<void> } | null>(null)
  async function guarded(id: string, fn: () => Promise<Overview>, again: () => Promise<void>) {
    busy = true
    try {
      onchange(await fn())
      seg = preview = null
      error = ''
    } catch (e) {
      const bs = wouldBlock(e)
      if (bs) {
        seg = null
        preview = { tag: id, blocked: bs, go: again }
        error = ''
      } else error = errorText(e)
    } finally {
      busy = false
    }
  }
  const enforce = (id: string, confirmed = false): Promise<void> => guarded(id, () => traffic.enforce(id, confirmed), () => enforce(id, true))
  async function show(id: string) {
    await run(async () => {
      preview = { tag: id, blocked: await traffic.blocked(id) }
    })
  }
  async function run(fn: () => Promise<void>) {
    busy = true
    try {
      await fn()
      error = ''
    } catch (e) {
      error = errorText(e)
    } finally {
      busy = false
    }
  }
  let wait = $derived(!admin ? session.why('admin') : o.trial ? t('Keep or undo the change that waits first.') : '')
</script>

{#if error && !tag && !seg && !preview}<div class="ui-error-box">{error}</div>{/if}

<section class="ui-panel card">
  <div class="card-head"><div><h3>{t('Segments')}</h3><p class="muted">{t('Only what a segment lists reaches the machines of its tag. It watches first and shows what it would block.')}</p></div></div>
  {#each o.segments as s (s.tag)}
    <div class="row">
      <div class="what">
        <strong>{tagName(s.tag)}</strong>
        <span class="pill" class:off={s.mode === 'watch'}>{s.mode === 'watch' ? t('Watching') : t('In force')}</span>
        {#if s.problem}<span class="pill drop">{t('Problem')}</span>{/if}
        <p class="muted">{s.allow.length ? s.allow.map((a) => allowText(a, o.tags)).join(' · ') : t('Nothing is allowed in.')}</p>
        {#if s.problem}<p class="bad">{s.problem}</p>{/if}
        {#if s.waiting?.length}<p class="muted small">{t('No address known yet, so not let in: {names}', { names: s.waiting.join(', ') })}</p>{/if}
      </div>
      <div class="right">
        <button class="ui-btn sm" disabled={busy} onclick={() => show(s.tag)}>{s.blocks ? t('Would block {n}', { n: s.blocks }) : t('Blocks nothing seen')}</button>
        <button class="ui-btn sm" disabled={busy || !admin} title={session.why('admin')} onclick={() => editSegment(s)}>{t('Edit')}</button>
        {#if s.mode === 'watch'}
          <button class="ui-btn sm primary" disabled={busy || !!wait} title={wait} onclick={() => enforce(s.tag)}>{t('Put in force')}</button>
        {:else}
          <button class="ui-btn sm" disabled={busy || !!wait} title={wait} onclick={() => run(async () => onchange(await traffic.watch(s.tag)))}>{t('Only watch')}</button>
        {/if}
        <ConfirmButton icon={Trash} label={t('Delete')} confirm={t('Delete?')} disabled={!!wait} title={wait} run={async () => { await traffic.deleteSegment(s.tag); await reload() }} />
      </div>
    </div>
  {:else}<p class="muted">{t('No segments yet.')}</p>{/each}
  {#if free.length}
    <div class="right add">{#each free as x (x.id)}<button class="ui-btn sm" disabled={busy || !admin} title={session.why('admin')} onclick={() => newSegment(x.id)}><Plus size={13} /> {t('Protect {name}', { name: x.name })}</button>{/each}</div>
  {:else if !o.tags.length}<p class="muted">{t('Make a tag first.')}</p>{/if}
</section>

<section class="ui-panel card">
  <div class="card-head"><div><h3>{t('Tags')}</h3><p class="muted">{t('A tag groups machines. New machines get it by themselves through a profile, a project or their name.')}</p></div>
    <button class="ui-btn sm" disabled={!admin} title={session.why('admin')} onclick={() => editTag()}><Plus size={13} /> {t('New tag')}</button></div>
  {#each o.tags as x (x.id)}
    <div class="row">
      <div class="what"><strong>{x.name}</strong><p class="muted">{x.members.length ? x.members.map((u) => names[u] ?? u.slice(0, 8)).join(', ') : t('no machine yet')}</p></div>
      <div class="right">
        <button class="ui-btn sm" disabled={!admin} title={session.why('admin')} onclick={() => editTag(x)}>{t('Edit')}</button>
        <ConfirmButton icon={Trash} label={t('Delete')} confirm={t('Delete?')} disabled={!admin} title={session.why('admin')} run={async () => { await traffic.deleteTag(x.id); await reload() }} />
      </div>
    </div>
  {/each}
</section>

<Dialog open={!!tag} title={tag?.isNew ? t('New tag') : (tag?.name ?? '')} onclose={() => (tag = null)} width={640}>
  {#if tag}
    <div class="form">
      <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={tag.name} maxlength="60" placeholder={t('Web servers')} /></label>
      <fieldset><legend>{t('Machines')}</legend>{#each o.machines as m (m.id)}<label class="ui-switch"><input type="checkbox" checked={tag.machines.includes(m.id)} onchange={() => (tag!.machines = flip(tag!.machines, m.id))} /> {m.name}{#if m.host}{' '}<span class="muted small">{m.host}</span>{/if}</label>{/each}</fieldset>
      <label class="ui-field"><span class="label">{t('Every machine whose name begins with')}</span><input class="ui-input" bind:value={tag.prefix} maxlength="60" placeholder="web-" /></label>
      {#if profiles.length}<fieldset><legend>{t('Every machine with the profile')}</legend>{#each profiles as x (x)}<label class="ui-switch"><input type="checkbox" checked={tag.profiles?.includes(x)} onchange={() => (tag!.profiles = flip(tag!.profiles, x))} /> {x}</label>{/each}</fieldset>{/if}
      {#if projects.length}<fieldset><legend>{t('Every machine of the project')}</legend>{#each projects as x (x.id)}<label class="ui-switch"><input type="checkbox" checked={tag.projects?.includes(x.id)} onchange={() => (tag!.projects = flip(tag!.projects, x.id))} /> {x.name}</label>{/each}</fieldset>{/if}
      {#if error}<div class="ui-error-box">{error}</div>{/if}
    </div>
  {/if}
  {#snippet footer()}
    <span class="muted small">{tagProblem}</span>
    <button class="ui-btn ghost" onclick={() => (tag = null)}>{t('Cancel')}</button>
    <button class="ui-btn primary" disabled={busy || !!tagProblem} title={tagProblem} onclick={() => void saveTag()}>{t('Save')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!seg} title={seg ? t('Who may reach {name}', { name: tagName(seg.tag) }) : ''} subtitle={seg?.isNew ? t('Filled in from what was seen in the last 28 days. Saving changes no firewall yet.') : undefined} onclose={() => (seg = null)} width={820}>
  {#if seg}
    <div class="form">
      {#each seg.warnings as x (x)}<p class="warn">{x}</p>{/each}
      {#each seg.allow as a, i (i)}
        <div class="allow">
          <select class="ui-input" bind:value={seg.kinds[i]} aria-label={t('From')} onchange={() => (a.from = seg!.kinds[i] === 'net' ? '' : seg!.kinds[i])}>
            {#each o.tags as x (x.id)}<option value={'tag:' + x.id}>{t('tag {name}', { name: x.name })}</option>{/each}
            <option value="any">{t('anyone')}</option><option value="net">{t('an address or network')}</option>
          </select>
          {#if seg.kinds[i] === 'net'}<input class="ui-input" bind:value={a.from} placeholder="192.168.1.0/24" aria-label={t('Address or network')} />{/if}
          <select class="ui-input" bind:value={a.protocol} aria-label={t('Protocol')}><option value="tcp">tcp</option><option value="udp">udp</option><option value="icmp">icmp</option><option value="all">{t('everything')}</option></select>
          {#if a.protocol === 'tcp' || a.protocol === 'udp'}<input class="ui-input ports" bind:value={a.ports} placeholder={t('every port')} aria-label={t('Ports')} />{/if}
          {#if a.comment}<span class="muted small">{a.comment}</span>{/if}
          <button class="ui-btn sm ghost" aria-label={t('Remove')} onclick={() => dropAllow(i)}><Trash size={13} /></button>
        </div>
      {:else}<p class="muted">{t('Nothing is allowed in.')}</p>{/each}
      <div><button class="ui-btn sm" onclick={addAllow}><Plus size={13} /> {t('Allow something')}</button></div>
      <label class="ui-switch"><input type="checkbox" bind:checked={seg.ping} /> {t('Pings and network errors from everywhere')}</label>
      {#if seg.skipped.length}<details><summary class="muted">{t('Seen but not proposed')} · {plural(seg.skipped.length, 'entry', 'entries')}</summary><table class="t"><tbody>{#each seg.skipped.slice(0, 50) as f, i (i)}<tr><td>{partyName(f.from, names)}</td><td>{partyName(f.to, names)}</td><td>{service(f)}</td><td class="muted">{f.reason}</td></tr>{/each}</tbody></table></details>{/if}
      {#if error}<div class="ui-error-box">{error}</div>{/if}
    </div>
  {/if}
  {#snippet footer()}
    <span class="muted small">{segProblem || (seg?.inForce ? t('This segment is in force: the change is tried for two minutes.') : '')}</span>
    <button class="ui-btn ghost" onclick={() => (seg = null)}>{t('Cancel')}</button>
    <button class="ui-btn primary" disabled={busy || !!segProblem || (seg?.inForce && !!o.trial)} title={segProblem} onclick={() => void saveSegment()}>{seg?.inForce ? t('Try it') : seg?.isNew ? t('Start watching') : t('Save')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!preview} title={preview ? t('What the segment {name} would block', { name: tagName(preview.tag) }) : ''} subtitle={t('Seen in the last 14 days')} onclose={() => (preview = null)} width={760}>
  {#if preview}
    <table class="t">
      <thead><tr><th>{t('From')}</th><th>{t('To')}</th><th>{t('Service')}</th><th class="right-cell">{t('Connections')}</th><th>{t('Last seen')}</th></tr></thead>
      <tbody>{#each preview.blocked as f, i (i)}<tr><td>{partyName(f.from, names)}</td><td>{partyName(f.to, names)}</td><td>{service(f)}</td><td class="right-cell">{f.conns}{#if f.unanswered && f.unanswered >= f.conns}<span class="tag">{t('unanswered')}</span>{/if}{#if f.own}<span class="tag" title={t('A rule of the machine itself blocks it already.')}>{t('blocked already')}</span>{/if}</td><td>{new Date(f.last).toLocaleString()}</td></tr>
        {:else}<tr><td colspan="5" class="muted">{t('Nothing that was seen would be blocked.')}</td></tr>{/each}</tbody>
    </table>
    {#if error}<div class="ui-error-box">{error}</div>{/if}
  {/if}
  {#snippet footer()}
    <button class="ui-btn ghost" onclick={() => (preview = null)}>{t('Close')}</button>
    {#if preview?.go}<button class="ui-btn primary" disabled={busy} onclick={() => void preview?.go?.()}>{t('Block these and try it')}</button>{/if}
  {/snippet}
</Dialog>

<style>
  .row { display: flex; justify-content: space-between; align-items: center; gap: 14px; padding: 10px 0; border-bottom: 1px solid var(--border); flex-wrap: wrap; }
  .what { flex: 1 1 260px; font-size: 13.5px; }
  .what p { margin: 4px 0 0; }
  .bad { color: var(--danger); font-size: 13px; }
  .warn { color: var(--warn); font-size: 13px; margin: 0; }
  .add { margin-top: 12px; }
  .form { display: flex; flex-direction: column; gap: 12px; }
  .allow { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
  .allow .ui-input { width: auto; }
  .allow .ports { width: 130px; }
  fieldset { border: 1px solid var(--border); border-radius: var(--radius); padding: 10px 14px; display: flex; flex-wrap: wrap; gap: 8px 18px; margin: 0; }
  legend { font-size: 12.5px; color: var(--text-2); padding: 0 6px; }
  summary { cursor: pointer; font-size: 13px; }
</style>
