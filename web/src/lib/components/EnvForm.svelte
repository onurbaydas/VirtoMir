<script lang="ts">
  // An environment: its machines, the order they start in, its limits and its webhook.
  import { untrack } from 'svelte'
  import { api, errorText, type Domain } from '../api'
  import { checksText, envProblem, envs, maxHours, parseChecks, type Check, type Environment } from '../envs'
  import { t } from '../i18n.svelte'
  import { profiles } from '../profiles'
  import { list } from '../reply'
  import { toasts } from '../toast.svelte'
  import Dialog from './Dialog.svelte'

  let { env, machines, onclose, onsaved }: { env: Environment; machines: Domain[]; onclose: () => void; onsaved: () => void } = $props()

  const start = untrack(() => $state.snapshot(env) as Environment)
  let e = $state<Environment>({ ...start, hook: start.hook ?? { enabled: false, provider: 'github', repo: '', branches: '', hours: 24, linked: true, internet: false } })
  let hook = $derived(e.hook!)
  let checks = $state<Record<string, string>>(Object.fromEntries(start.members.map((m) => [m.machine, checksText(m.checks)])))
  let projects = $state<{ id: string; name: string }[]>([])
  let sets = $state<{ id: string; name: string }[]>([])
  let busy = $state(false)
  let error = $state('')
  $effect(() => {
    api.get<{ projects?: { id: string; name: string }[] | null }>('/api/v1/projects').then((r) => (projects = list(r.projects)), () => {})
    profiles.list().then((p) => (sets = p), () => {})
  })
  let choices = $derived(machines.filter((m) => m.kind !== 'container'))
  const member = (id: string) => e.members.find((m) => m.machine === id.toLowerCase())
  const toggle = (d: Domain) => {
    const id = d.uuid.toLowerCase()
    e.members = member(id) ? e.members.filter((m) => m.machine !== id) : [...e.members, { machine: id, name: d.name, group: 0 }]
  }
  const PROBLEMS = {
    name: t('Give the environment a name.'),
    machines: t('Choose machines, a project or a profile.'),
    repo: t('Name the repository as owner/name.'),
    hours: t('The hours are between 1 and the longest life of a copy.'),
    machine: t('Choose the machine the script runs in.'),
  }
  let badChecks = $derived(e.members.find((m) => parseChecks(checks[m.machine] ?? '') === null))
  let problem = $derived.by(() => {
    const p = envProblem(e)
    return p ? PROBLEMS[p] : badChecks ? t('The checks of {name} are not understood.', { name: badChecks.name }) : ''
  })

  // What the line cannot show (a path, a status, a time limit, scripts) stays as it was.
  const kept = (was: Check[] | undefined, now: Check[]) => [
    ...now.map((c) => list(was).find((o) => o.kind === c.kind && o.port === c.port && o.service === c.service) ?? c),
    ...list(was).filter((c) => c.kind === 'script'),
  ]

  async function save(ev: SubmitEvent) {
    ev.preventDefault()
    busy = true
    error = ''
    const out = $state.snapshot(e) as Environment
    out.members = out.members.map((m) => ({ ...m, checks: kept(m.checks, parseChecks(checks[m.machine] ?? '') ?? []) }))
    if (!out.hook!.repo) delete out.hook
    try {
      await envs.save(out)
      toasts.push({ kind: 'info', title: t('{name} saved', { name: out.name }) })
      onsaved()
    } catch (x) {
      error = errorText(x)
    } finally {
      busy = false
    }
  }
</script>

<Dialog open title={e.id ? t('Edit {name}', { name: start.name }) : t('New environment')} subtitle={t('Machines that belong together. They are copied as one, at the same moment.')} width={720} {onclose}>
  <form id="env-form" class="deck-form" onsubmit={save}>
    <div class="row">
      <label class="ui-field"><span>{t('Name')}</span><input class="ui-input" bind:value={e.name} maxlength="80" /></label>
      <label class="ui-field"><span>{t('Description')}</span><input class="ui-input" bind:value={e.description} maxlength="500" /></label>
    </div>
    <fieldset>
      <legend>{t('Machines')}</legend>
      {#each choices as d (d.uuid)}
        {@const m = member(d.uuid)}
        <div class="m">
          <label class="pick"><input type="checkbox" checked={!!m} onchange={() => toggle(d)} /> {d.name}</label>
          {#if m}
            <label class="small">{t('Start group')} <input class="ui-input n" type="number" min="0" max="99" bind:value={m.group} /></label>
            <input class="ui-input" bind:value={checks[m.machine]} placeholder={t('Checks: 80, http 443, service nginx')} aria-label={t('Checks of {name}', { name: d.name })} />
          {/if}
        </div>
      {:else}<p class="hint">{t('There is no virtual machine on this host yet.')}</p>{/each}
      {#each e.members.filter((m) => !choices.some((d) => d.uuid.toLowerCase() === m.machine)) as m (m.machine)}
        <label><input type="checkbox" checked onchange={() => (e.members = e.members.filter((x) => x.machine !== m.machine))} /> {m.name} <span class="muted small">{t('not on this host')}</span></label>
      {/each}
      <p class="hint">{t('Group 0 starts first. The next group waits until the checks of the one before pass.')}</p>
    </fieldset>
    {#if projects.length || sets.length}
      <div class="row">
        {#if projects.length}<label class="ui-field"><span>{t('And every machine of the project')}</span><select class="ui-input" bind:value={e.project}><option value={undefined}>{t('None')}</option>{#each projects as p (p.id)}<option value={p.id}>{p.name}</option>{/each}</select></label>{/if}
        {#if sets.length}<label class="ui-field"><span>{t('And every machine with the profile')}</span><select class="ui-input" bind:value={e.profile}><option value={undefined}>{t('None')}</option>{#each sets as p (p.id)}<option value={p.id}>{p.name}</option>{/each}</select></label>{/if}
      </div>
    {/if}
    <div class="row">
      <label class="ui-field"><span>{t('Copies at the same time')}</span><input class="ui-input" type="number" min="0" max="50" bind:value={e.limits.maxCopies} placeholder="3" /></label>
      <label class="ui-field"><span>{t('Copies per person (0 = no limit)')}</span><input class="ui-input" type="number" min="0" max="50" bind:value={e.limits.perUser} /></label>
      <label class="ui-field"><span>{t('Longest life in hours')}</span><input class="ui-input" type="number" min="0" max="8760" bind:value={e.limits.maxHours} placeholder="168" /></label>
    </div>
    <label><input type="checkbox" bind:checked={e.operators} /> {t('Operators may make copies too')}</label>
    <label><input type="checkbox" bind:checked={hook.enabled} /> {t('A copy for every Git branch that is pushed')}</label>
    {#if hook.enabled}
      <div class="row">
        <label class="ui-field"><span>{t('From')}</span><select class="ui-input" bind:value={hook.provider}><option value="github">GitHub</option><option value="gitlab">GitLab</option></select></label>
        <label class="ui-field"><span>{t('Repository')}</span><input class="ui-input" bind:value={hook.repo} placeholder="owner/name" /></label>
        <label class="ui-field"><span>{t('Branches')}</span><input class="ui-input" bind:value={hook.branches} placeholder="feature/*" /></label>
        <label class="ui-field"><span>{t('Hours after the last push')}</span><input class="ui-input" type="number" min="1" max={maxHours(e)} bind:value={hook.hours} /></label>
      </div>
      <label><input type="checkbox" bind:checked={hook.internet} /> {t('Let the copy fetch from the internet through a proxy')}</label>
      <label class="ui-field"><span>{t('Script that puts the branch into the copy (optional)')}</span><textarea class="ui-input mono" rows="4" bind:value={hook.script} placeholder="cd /srv/app && git fetch && git checkout $VIRTOMIR_COMMIT"></textarea></label>
      {#if hook.script?.trim()}
        <label class="ui-field"><span>{t('Runs in')}</span><select class="ui-input" bind:value={hook.machine}><option value={undefined}>{t('Choose…')}</option>{#each e.members as m (m.machine)}<option value={m.machine}>{m.name}</option>{/each}</select></label>
      {/if}
      <p class="hint">{t('After saving, make the webhook secret on the card of the environment and enter it at GitHub or GitLab.')}</p>
    {/if}
    {#if error}<div class="ui-error-box">{error}</div>{/if}
  </form>
  {#snippet footer()}
    {#if problem}<span class="muted small">{problem}</span>{/if}
    <button class="ui-btn" onclick={onclose}>{t('Cancel')}</button>
    <button class="ui-btn primary" form="env-form" disabled={busy || !!problem}>{t('Save')}</button>
  {/snippet}
</Dialog>

<style>
  fieldset { border: 1px solid var(--border); border-radius: var(--radius, 8px); padding: 8px 12px; max-height: 260px; overflow: auto; }
  .m { display: flex; gap: 10px; align-items: center; padding: 4px 0; flex-wrap: wrap; }
  .pick { min-width: 160px; }
  .n { width: 64px; display: inline-block; }
  .m > input { flex: 1; min-width: 180px; }
</style>
