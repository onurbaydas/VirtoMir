<script lang="ts">
  // Pools of desktops: what admins set up, and everybody's own desktops above it.
  import '../deck.css'
  import { desktops, shortName, type DesktopPool, type PoolWish } from '../desktops'
  import ConfirmButton from '../components/ConfirmButton.svelte'
  import Dialog from '../components/Dialog.svelte'
  import MyDesktops from '../components/MyDesktops.svelte'
  import PermissionsPanel from '../components/PermissionsPanel.svelte'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { live } from '../live.svelte'
  import { errorText } from '../reply'
  import { router } from '../router.svelte'
  import { session } from '../session.svelte'
  import Plus from '@lucide/svelte/icons/plus'

  let pools = $state<DesktopPool[] | null>(null)
  let error = $state('')
  let form = $state<(PoolWish & { isNew: boolean }) | null>(null)
  let formError = $state('')
  let busy = $state(false)
  let people = $state<DesktopPool | null>(null)
  let mine = $state(0)
  let templates = $derived((live.snapshot?.domains ?? []).filter((d) => d.template).sort((a, b) => a.name.localeCompare(b.name)))
  const admin = $derived(session.can('admin'))

  async function load() {
    try {
      pools = await desktops.pools()
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void router.host
    void load()
    const poll = setInterval(() => !document.hidden && void load(), 5000)
    return () => clearInterval(poll)
  })

  const fresh = () => {
    formError = ''
    form = { isNew: true, id: '', name: '', kind: 'personal', template: templates[0]?.uuid ?? '', max: 5, ready: 1, vcpus: 0, memoryMiB: 0, idleMinutes: 60 }
  }
  const edit = ({ id, name, kind, template, max, ready, vcpus, memoryMiB, idleMinutes }: DesktopPool) => {
    formError = ''
    form = { isNew: false, id, name, kind, template, max, ready, vcpus, memoryMiB, idleMinutes }
  }
  async function save(e: SubmitEvent) {
    e.preventDefault()
    if (!form) return
    const { isNew, ...wish } = form
    if (isNew) wish.id = shortName(wish.name)
    busy = true
    try {
      await (isNew ? desktops.add(wish) : desktops.change(wish))
      form = null
      await load()
      if (isNew) people = pools?.find((p) => p.id === wish.id) ?? null // the next thing to say is who
    } catch (x) {
      formError = errorText(x)
    } finally {
      busy = false
    }
  }
  const remove = async (p: DesktopPool) => track(await desktops.remove(p.id), { success: t('{name} and its desktops are deleted', { name: p.name }), onSuccess: () => void load() })
  const when = (s?: string) => (s && !s.startsWith('0001') ? new Date(s).toLocaleString() : '')
</script>

<svelte:head><title>{t('Desktops')} · VirtoMir</title></svelte:head>

<div class="deck">
  <header class="page-head"><div><h1>{t('Desktops')}</h1><p class="lead"><span class="pill warn">{t('experimental')}</span> {t('Desktops made from a template, ready when somebody needs one, and opened in the browser.')}</p></div>
    {#if admin}<button class="ui-btn primary" disabled={!templates.length} title={templates.length ? '' : t('Make a template first: set up a machine the way everybody should get it, and turn it into a template on its page.')} onclick={fresh}><Plus size={14} /> {t('New pool')}</button>{/if}</header>
  <MyDesktops onloaded={(n) => (mine = n)} />
  {#if error}<div class="ui-error-box">{error}</div>{/if}
  {#each pools ?? [] as p (p.id)}
    <section class="ui-panel card">
      <div class="bar"><div><strong>{p.name}</strong> <span class="pill">{p.kind === 'fresh' ? t('as new every time') : t('personal')}</span><br />
          <span class="small muted">{t('{used} in use, {ready} ready, at most {max}, from {template}', { used: p.desktops.filter((d) => d.user).length, ready: p.desktops.filter((d) => !d.user && !d.gone && d.uuid).length, max: p.max, template: p.templateName || '?' })}</span></div>
        {#if admin}<span class="acts"><button class="ui-btn sm" onclick={() => (people = p)}>{t('Who may use it')}</button><button class="ui-btn sm" onclick={() => edit(p)}>{t('Change')}</button>
          <ConfirmButton label={t('Delete')} confirm={t('Delete it with all desktops and what is on them?')} failure={t('Not done')} run={() => remove(p)} /></span>{/if}</div>
      {#if p.problem}<div class="ui-error-box">{t('No desktop could be made: {why}', { why: p.problem })}</div>{/if}
      {#if p.desktops.length}<table class="t"><thead><tr><th>{t('Desktop')}</th><th>{t('User')}</th><th>{t('Last open')}</th><th></th></tr></thead><tbody>
        {#each p.desktops as d (d.name)}<tr>
          <td>{#if live.snapshot?.domains?.some((x) => x.uuid === d.uuid)}<a href="/machines/{d.uuid}" onclick={router.link}>{d.name}</a>{:else}{d.name}{/if}</td>
          <td>{#if d.gone}<span class="muted">{t('being deleted')}</span>{:else if !d.uuid}<span class="muted">{t('being made')}</span>{:else if d.user}{d.user}{:else}<span class="muted">{t('ready')}</span>{/if}</td>
          <td class="small">{when(d.seen)}</td>
          <td class="right-cell">{#if admin && d.uuid && !d.gone}<ConfirmButton label={t('Delete')} confirm={d.user ? t('Delete the desktop of {name} and what is on it?', { name: d.user }) : t('Delete it? The pool makes a new one')} failure={t('Not done')} run={async () => { await desktops.take(d.uuid); await load() }} />{/if}</td></tr>{/each}
      </tbody></table>{/if}
    </section>
  {:else}{#if pools && !mine}<div class="ui-panel card"><p>{admin ? (templates.length ? t('No pools yet. A pool makes desktops from a template and keeps some ready; you choose who may use them.') : t('Make a template first: set up a machine the way everybody should get it, and turn it into a template on its page.')) : t('No desktops have been set up on this host.')}</p></div>{/if}{/each}
</div>

<Dialog open={!!form} title={form?.isNew ? t('New pool') : t('Change the pool')} onclose={() => (form = null)}>
  {#if form}<form class="deck-form" id="deskpool" onsubmit={save}>
    <label>{t('Name')}<input class="ui-input" bind:value={form.name} placeholder={t('Office')} maxlength="80" required />{#if form.isNew && shortName(form.name)}<span class="hint">{t('Its machines are called {name}.', { name: `${shortName(form.name)}-1, -2…` })}</span>{/if}</label>
    <label>{t('Template')}<select class="ui-input" bind:value={form.template} required>{#each templates as x (x.uuid)}<option value={x.uuid}>{x.name}</option>{/each}</select>{#if !form.isNew}<span class="hint">{t('Another template replaces the desktops nobody has. Those in use stay as they are.')}</span>{/if}</label>
    <label>{t('A desktop')}<select class="ui-input" bind:value={form.kind}><option value="personal">{t('belongs to one person, who finds it as they left it')}</option><option value="fresh">{t('is deleted after use, the next one is as new')}</option></select></label>
    <div class="row"><label>{t('Desktops at most')}<input class="ui-input" type="number" min="1" max="500" bind:value={form.max} required /></label>
      <label>{t('Always ready')}<input class="ui-input" type="number" min="0" max={form.max} bind:value={form.ready} required /></label></div>
    <label>{t('Minutes after its screen was closed')}<input class="ui-input" type="number" min="0" bind:value={form.idleMinutes} required /><span class="hint">{form.kind === 'fresh' ? t('Then it is given back and deleted. 0: never by itself. Only screens opened in VirtoMir count, not remote desktop programs.') : t('Then it is shut down, and starts again when its user comes back. 0: never by itself. Only screens opened in VirtoMir count, not remote desktop programs.')}</span></label>
    <details><summary>{t('More')}</summary><div class="row"><label>{t('CPUs (0: as the template)')}<input class="ui-input" type="number" min="0" max="256" bind:value={form.vcpus} required /></label>
      <label>{t('Memory (MiB, 0: as the template)')}<input class="ui-input" type="number" min="0" step="256" bind:value={form.memoryMiB} required /></label></div></details>
    {#if formError}<div class="ui-error-box">{formError}</div>{/if}
  </form>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (form = null)}>{t('Cancel')}</button><button class="ui-btn primary" type="submit" form="deskpool" disabled={busy || !form?.template || (form.isNew && shortName(form.name).length < 2)}>{form?.isNew ? t('Create') : t('Save')}</button>{/snippet}
</Dialog>

<Dialog open={!!people} title={t('Who may use {name}', { name: people?.name ?? '' })} onclose={() => (people = null)}>
  {#if people}<p class="small muted">{t('“See” lets somebody take a desktop of this pool, and open the one they have. They can sign in to VirtoMir with it and see nothing else.')}</p><PermissionsPanel object={people.object} />{/if}
</Dialog>

<style>
  .acts {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
  }
  section.card {
    margin-bottom: 16px;
  }
</style>
