<script lang="ts">
  // Which profiles a machine has, and what giving it one would change.
  import { errorText } from '../api'
  import { t } from '../i18n.svelte'
  import { changeText, profiles, profileSummary, type Profile, type ProfileResult } from '../profiles'
  import { router } from '../router.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'

  let { uuid, current, onchange }: { uuid: string; current: string[]; onchange: () => void } = $props()
  let all = $state<Profile[] | null>(null)
  let chosen = $state<string[]>([])
  let plan = $state<ProfileResult | null>(null)
  let error = $state('')
  let busy = $state(false)
  let admin = $derived(session.can('admin'))

  $effect(() => {
    chosen = [...current]
  })
  $effect(() => {
    profiles.list().then((p) => (all = p)).catch((e) => ((error = errorText(e)), (all = [])))
  })
  $effect(() => {
    const ids = [...chosen]
    if (!admin) return
    let stale = false
    profiles.preview(uuid, ids).then((r) => !stale && ((plan = r), (error = ''))).catch((e) => !stale && ((plan = null), (error = errorText(e))))
    return () => (stale = true)
  })
  let same = $derived(chosen.join() === current.join())
  const toggle = (id: string) => (chosen = chosen.includes(id) ? chosen.filter((x) => x !== id) : [...chosen, id])

  async function save() {
    busy = true
    try {
      const r = await profiles.set(uuid, chosen)
      toasts.push({ kind: r.errors?.length ? 'warn' : 'info', title: t('Profiles saved'), detail: r.errors?.join(' ') || (r.appliesOnNextBoot ? t('Part of it counts from its next start.') : undefined) })
      onchange()
      plan = await profiles.preview(uuid, chosen)
    } catch (e) {
      error = errorText(e)
    } finally {
      busy = false
    }
  }
</script>

<section class="ui-panel box">
  <h2>{t('Profiles')}</h2>
  {#if all === null}
    <p class="muted">{t('Loading…')}</p>
  {:else if all.length === 0}
    <p class="muted">{t('There are no profiles yet: sets of settings that many machines share.')} <a href="/profiles" onclick={router.link}>{t('Make one')}</a></p>
  {:else}
    {#each all as p (p.id)}
      <label class="row"><input type="checkbox" checked={chosen.includes(p.id)} disabled={!admin} onchange={() => toggle(p.id)} />
        <span><strong>{p.name}</strong> <span class="muted">{profileSummary(p).join(' · ')}</span></span>
        {#if chosen.length > 1 && chosen.includes(p.id)}<span class="muted">{t('No. {n}', { n: chosen.indexOf(p.id) + 1 })}</span>{/if}</label>
    {/each}
    {#if chosen.length > 1}<p class="muted">{t('Where two set the same thing, the one ticked last wins.')}</p>{/if}
    {#if plan?.changes.length}
      <h3>{t('What changes')}</h3>
      <ul>{#each plan.changes as c, i (i)}<li>{changeText(c)}</li>{/each}</ul>
    {/if}
    {#if error}<div class="ui-error-box">{error}</div>{/if}
    <div><button class="ui-btn primary" disabled={!admin || busy || (same && !plan?.changes.length)} title={session.why('admin')} onclick={() => void save()}>{t('Apply')}</button></div>
  {/if}
</section>

<style>
  .box { display: flex; flex-direction: column; gap: 10px; padding: 16px 18px; font-size: 13.5px; }
  h2 { margin: 0; font-size: 15px; }
  h3 { margin: 4px 0 0; font-size: 13px; }
  .row { display: flex; gap: 8px; align-items: baseline; cursor: pointer; }
  .muted { margin: 0; color: var(--text-3); font-size: 12.5px; }
  ul { margin: 0; padding-left: 18px; }
</style>
