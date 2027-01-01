<script lang="ts">
  // Machines from Git: repositories with YAML files, what differs from them, and applying it.
  import '../deck.css'
  import Download from '@lucide/svelte/icons/download'
  import Plus from '@lucide/svelte/icons/plus'
  import { errorText } from '../api'
  import { gitops, keyOf, needsYou, sourceProblem, todo, type Action, type Source, type SourceView, type Step } from '../gitops'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { machineHref } from '../router.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from '../components/ConfirmButton.svelte'
  import Dialog from '../components/Dialog.svelte'
  import InstallFeature from '../components/InstallFeature.svelte'

  let sources = $state<SourceView[] | null>(null)
  let hasGit = $state(true)
  let error = $state('')
  let checking = $state('')
  async function load() {
    try {
      const r = await gitops.sources()
      sources = r.sources
      hasGit = r.git
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void load()
    const iv = setInterval(load, 10_000)
    return () => clearInterval(iv)
  })
  const why = (e: unknown) => toasts.push({ kind: 'error', title: t('Could not do it'), detail: errorText(e) })

  async function look(id: string) {
    checking = id
    try {
      await gitops.check(id)
    } catch (e) {
      why(e)
    } finally {
      checking = ''
      void load()
    }
  }
  async function apply(v: SourceView, confirm: string[] = []) {
    const job = await gitops.apply(v.id, v.plan!.id, confirm)
    track(job, { success: t('Applied'), onSuccess: load })
    void load()
  }
  let applying = $state(false)
  async function applyAll(v: SourceView) {
    applying = true
    try {
      await apply(v)
    } catch (e) {
      why(e)
      void load()
    } finally {
      applying = false
    }
  }
  async function saveExport() {
    try {
      const url = URL.createObjectURL(new Blob([await gitops.export()], { type: 'application/yaml' }))
      const a = document.createElement('a')
      a.href = url
      a.download = 'machines.yaml'
      a.click()
      URL.revokeObjectURL(url)
    } catch (e) {
      why(e)
    }
  }

  const ACTION: Record<Action, string> = {
    create: t('will be made'), change: t('will be changed'), same: t('as described'), blocked: t('not possible'), adopt: t('not from here'), gone: t('deleted here'), left: t('no longer in Git'),
  }
  const AGREE: Partial<Record<Action, { label: string; confirm: string }>> = {
    adopt: { label: t('Take it over'), confirm: t('Take over and apply') },
    gone: { label: t('Make it again'), confirm: t('Make it again, empty') },
    left: { label: t('Let it go'), confirm: t('Keep it, stop looking after it') },
  }
  const label = (v: SourceView) => {
    const n = todo(v.plan).length
    if (v.error) return { text: t('could not be read'), tone: 'drop' }
    if (!v.plan) return { text: t('not looked at yet'), tone: '' }
    if (v.plan.problems.length) return { text: t('mistakes in the files'), tone: 'drop' }
    return n ? { text: t('differs: {n}', { n }), tone: 'warn' } : { text: t('as described'), tone: 'ok' }
  }

  // ---- Form --------------------------------------------------------------------------------
  const EMPTY: Source = { id: '', name: '', url: '', branch: 'main', folder: '', user: '', mode: 'show', paused: false, provider: 'github' }
  let form = $state<Source | null>(null)
  let token = $state('')
  let dropToken = $state(false)
  let kept = $state(false)
  let busy = $state(false)
  let formError = $state('')
  let missing = $derived(form ? sourceProblem(form, token) : '')
  function edit(v?: SourceView) {
    const { id, name, url, branch, folder, user, mode, paused, provider } = v ?? EMPTY
    form = { id, name, url, branch, folder, user, mode, paused, provider }
    token = ''
    dropToken = false
    kept = !!v?.hasToken
    formError = ''
  }
  async function save() {
    if (!form) return
    busy = true
    formError = ''
    try {
      const v = await gitops.save($state.snapshot(form), token.trim() ? token.trim() : dropToken ? '' : undefined)
      form = null
      await load()
      void look(v.id)
    } catch (e) {
      formError = errorText(e)
    } finally {
      busy = false
    }
  }

  let secret = $state<{ url: string; secret: string } | null>(null)
  async function webhook(v: SourceView) {
    const r = await gitops.secret(v.id)
    secret = { url: location.origin + r.path, secret: r.secret }
    void load()
  }
</script>

{#snippet stepRow(v: SourceView, s: Step)}
  <tr>
    <td><span class="pill" class:off={s.action === 'left'} class:warn={s.action === 'create' || s.action === 'change' || s.action === 'adopt' || s.action === 'gone'} class:drop={s.action === 'blocked'}>{ACTION[s.action]}</span></td>
    <td>
      {#if s.uuid && s.action !== 'left'}<a href={machineHref(s.uuid)}>{s.name}</a>{:else}<strong>{s.name}</strong>{/if}
      <div class="muted small">{s.kind === 'Network' ? t('Network') : t('Machine')}{s.host ? ` · ${s.host}` : ''}{s.file ? ` · ${s.file}:${s.line}` : ''}</div>
    </td>
    <td>
      {#each s.changes as d (d.field)}<div class="small"><span class="mono">{d.field}</span>: {#if d.from}{d.from} → {/if}{d.to}</div>{/each}
      {#each s.notes as n, i (i)}<div class="muted small">{n}</div>{/each}
    </td>
    <td class="do">
      {#if AGREE[s.action]}<ConfirmButton label={AGREE[s.action]!.label} confirm={AGREE[s.action]!.confirm} disabled={v.busy || !!v.plan?.problems.length} run={() => apply(v, [keyOf(s)])} failure={t('Could not do it')} />{/if}
    </td>
  </tr>
{/snippet}

<div class="deck page">
  <header class="page-head">
    <div>
      <h1>{t('Machines from Git')}</h1>
      <p class="lead">{t('Describe machines and networks in YAML files of a Git repository. VirtoMir compares them with what is there, and makes and changes what differs. It never deletes a machine.')}</p>
    </div>
  </header>
  {#if error}<div class="ui-error-box">{error}</div>{/if}
  {#if !hasGit}<InstallFeature feature="git" everywhere={false} missing={t('Git is not installed on this host; repositories are read with it.')} oninstalled={load} />{/if}

  {#if sources}
    <div class="bar">
      <p class="muted">{sources.length ? '' : t('No repository yet. Save your machines as a file first, put it into a repository, and add that here.')}</p>
      <div class="right">
        <button class="ui-btn sm" onclick={saveExport}><Download size={14} /> {t('Save my machines as YAML')}</button>
        <button class="ui-btn primary sm" disabled={!hasGit} onclick={() => edit()}><Plus size={14} /> {t('Add a repository')}</button>
      </div>
    </div>

    {#each sources as v (v.id)}
      {@const state = label(v)}
      {@const doable = todo(v.plan)}
      {@const open = needsYou(v.plan)}
      {@const same = (v.plan?.steps ?? []).filter((s) => s.action === 'same')}
      <div class="card ui-panel">
        <div class="card-head">
          <div class="who"><strong>{v.name}</strong>
          <span class="pill" class:off={state.tone === ''} class:warn={state.tone === 'warn'} class:drop={state.tone === 'drop'}>{state.text}</span>
          <span class="tag">{v.paused ? t('paused') : v.mode === 'auto' ? t('applies by itself') : t('only shows')}</span></div>
          <div class="right">
            <button class="ui-btn sm" disabled={v.busy || checking === v.id} onclick={() => look(v.id)}>{checking === v.id ? t('Looking…') : t('Look now')}</button>
            <button class="ui-btn sm" onclick={() => edit(v)}>{t('Edit')}</button>
            <ConfirmButton label={t('Remove')} confirm={t('Remove it; the machines stay')} disabled={v.busy} run={async () => { await gitops.remove(v.id); void load() }} failure={t('Could not do it')} />
          </div>
        </div>
        <p class="muted small">
          <span class="mono">{v.url}</span> · {v.branch}{v.folder ? ` · ${v.folder}` : ''}
          {#if v.commit} · <span class="mono">{v.commit.slice(0, 8)}</span> {v.subject}{/if}
          {#if v.checked} · {t('looked at {time}', { time: new Date(v.checked).toLocaleTimeString() })}{/if}
        </p>
        {#if v.error}<div class="ui-error-box">{v.error}</div>{/if}
        {#if v.plan?.problems.length}
          <div class="ui-error-box">{t('Nothing is applied until these are corrected:')}<ul>{#each v.plan.problems as p, i (i)}<li class="mono">{p}</li>{/each}</ul></div>
        {/if}
        {#if doable.length || open.length}
          <table class="t"><tbody>
            {#each [...doable, ...open] as s (keyOf(s) + s.host)}{@render stepRow(v, s)}{/each}
          </tbody></table>
        {/if}
        {#if doable.length && !v.plan?.problems.length}
          <div class="apply"><button class="ui-btn primary" disabled={v.busy || applying} onclick={() => applyAll(v)}>{t('Apply {n}', { n: doable.length })}</button>{#if v.busy}<span class="muted small">{t('Being worked on…')}</span>{/if}</div>
        {/if}
        {#if same.length}
          <details><summary>{t('As described: {n}', { n: same.length })}</summary>
            <table class="t"><tbody>{#each same as s (keyOf(s) + s.host)}{@render stepRow(v, s)}{/each}</tbody></table>
          </details>
        {/if}
        {#if v.runs.length}
          <details><summary>{t('What was applied')}</summary>
            {#each v.runs as r, i (i)}
              <div class="run">
                <div class="small"><span class="pill" class:drop={!r.ok}>{r.ok ? t('done') : t('with errors')}</span> {new Date(r.at).toLocaleString()} · {r.by} · <span class="mono">{r.commit.slice(0, 8)}</span></div>
                <ul class="small">{#each r.lines as l, j (j)}<li class:bad={l.bad}>{l.text}</li>{/each}</ul>
              </div>
            {/each}
          </details>
        {/if}
        <details><summary>{t('Webhook')}</summary>
          <p class="muted small">{t('VirtoMir looks every 3 minutes. With a webhook of GitHub or GitLab it looks right after a push; for that they have to reach this host.')}</p>
          <ConfirmButton label={v.hasSecret ? t('Make a new secret') : t('Set it up')} confirm={v.hasSecret ? t('The old one stops working') : t('Make the secret')} run={() => webhook(v)} failure={t('Could not do it')} />
        </details>
      </div>
    {/each}
  {:else if !error}
    <p class="muted">{t('Loading…')}</p>
  {/if}
</div>

<Dialog open={!!form} title={form?.id ? t('Edit the repository') : t('Add a repository')} subtitle={t('Whoever can push to it can make and change machines here.')} width={560} onclose={() => (form = null)}>
  {#if form}
    <div class="deck-form form">
      <label class="ui-field"><span>{t('Address')}</span><input class="ui-input" bind:value={form.url} placeholder="https://github.com/you/machines.git" spellcheck="false" /></label>
      <div class="row">
        <label class="ui-field"><span>{t('Branch')}</span><input class="ui-input" bind:value={form.branch} spellcheck="false" /></label>
        <label class="ui-field"><span>{t('Folder (empty: all of it)')}</span><input class="ui-input" bind:value={form.folder} spellcheck="false" /></label>
      </div>
      <label class="ui-field"><span>{t('Access token, for a private repository')}</span><input class="ui-input" type="password" autocomplete="new-password" bind:value={token} placeholder={kept ? t('kept; enter one to replace it') : ''} /></label>
      <p class="muted small">{t('Reading is enough for it. It is kept encrypted and sent only to this address.')}</p>
      {#if kept && !token}<label class="ui-switch"><input type="checkbox" bind:checked={dropToken} /> {t('Forget the kept token')}</label>{/if}
      <label class="ui-field"><span>{t('What differs')}</span>
        <select class="ui-input" bind:value={form.mode}><option value="show">{t('Only show it')}</option><option value="auto">{t('Apply it by itself')}</option></select>
      </label>
      <p class="muted small">{form.mode === 'auto' ? t('Machines are made, changed, started and shut down as the files say. Taking over a machine that exists, or making a deleted one again, still asks you.') : t('You look at it here and press Apply. You are told once about each difference.')}</p>
      <div class="row">
        <label class="ui-field"><span>{t('Name')}</span><input class="ui-input" bind:value={form.name} placeholder={t("the repository's name")} /></label>
        <label class="ui-field"><span>{t('Webhook from')}</span><select class="ui-input" bind:value={form.provider}><option value="github">GitHub</option><option value="gitlab">GitLab</option></select></label>
      </div>
      {#if form.id}<label class="ui-switch"><input type="checkbox" bind:checked={form.paused} /> {t('Pause: do not look by itself')}</label>{/if}
      {#if formError}<div class="ui-error-box">{formError}</div>{/if}
    </div>
  {/if}
  {#snippet footer()}
    <span class="muted">{missing}</span>
    <button class="ui-btn primary" disabled={!!missing || busy} onclick={save}>{t('Save')}</button>
  {/snippet}
</Dialog>
{#if secret}
  <Dialog open title={t('Webhook')} subtitle={t('Enter both at GitHub or GitLab. The secret is shown only now.')} width={620} onclose={() => (secret = null)}>
    <div class="deck-form">
      <label class="ui-field"><span>{t('Address')}</span><input class="ui-input mono" readonly value={secret.url} /></label>
      <label class="ui-field"><span>{t('Secret')}</span><input class="ui-input mono" readonly value={secret.secret} /></label>
      <p class="hint">{t('Content type: application/json. Event: push.')}</p>
    </div>
    {#snippet footer()}<button class="ui-btn primary" onclick={() => (secret = null)}>{t('Close')}</button>{/snippet}
  </Dialog>
{/if}

<style>
  .card {
    margin: 12px 0;
  }
  .who {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 8px;
  }
  td {
    vertical-align: top;
  }
  .do {
    text-align: right;
    white-space: nowrap;
  }
  .apply {
    display: flex;
    align-items: center;
    gap: 10px;
    margin-top: 12px;
  }
  details {
    margin-top: 10px;
  }
  summary {
    cursor: pointer;
    color: var(--text-2);
    font-size: 13px;
  }
  .run {
    margin-top: 8px;
  }
  ul {
    margin: 4px 0;
    padding-left: 20px;
  }
  .bad {
    color: var(--danger);
  }
</style>
