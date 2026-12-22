<script lang="ts">
  // Brings in a machine exported by VirtoMir: from this computer, from a pool, or from an
  // address. The start of the file says what is in it before anything is copied.
  import Archive from '@lucide/svelte/icons/archive'
  import { errorText } from '../api'
  import { archiveProblem, archives, ARCHIVE_EXT, freeName, importResult, matchNetwork, type ArchiveCheck, type ArchiveOptions, type ArchiveSource, type ArchiveTargets } from '../archives'
  import { formatBytes, plural } from '../format'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { machineHref, router } from '../router.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import ArchiveOptionsForm from './ArchiveOptions.svelte'

  let admin = $derived(session.can('admin'))
  let where = $state<ArchiveTargets | null>(null)
  let from = $state<'file' | 'pool' | 'url'>('file')
  let file = $state<File | null>(null)
  let stored = $state('')
  let url = $state('')
  let error = $state('')
  let check = $state<ArchiveCheck | null>(null)
  let checking = $state(false)
  let options = $state<ArchiveOptions>({ name: '', pool: '', networks: {}, keepIdentity: false })
  let progress = $state<number | null>(null)
  let abort: AbortController | null = null

  $effect(() => {
    if (!admin) return
    archives
      .targets()
      .then((w) => {
        where = w
        if (w.archives[0]) stored = `${w.archives[0].pool}/${w.archives[0].volume}`
      })
      .catch((e) => (error = errorText(e)))
  })

  let source = $derived<ArchiveSource | null>(
    from === 'pool' ? (stored ? { pool: stored.slice(0, stored.indexOf('/')), volume: stored.slice(stored.indexOf('/') + 1) } : null) : from === 'url' && /^https?:\/\/\S+$/.test(url.trim()) ? { url: url.trim() } : null,
  )
  function reset() {
    check = null
    error = ''
  }
  async function look() {
    const src = source
    if (checking || !where || (from === 'file' ? !file : !src)) return
    checking = true
    reset()
    try {
      const c = from === 'file' ? await archives.checkFile(file!) : await archives.check(src!)
      options = {
        name: freeName(c.name, where.machines),
        pool: (where.pools.find((p) => p.name === 'default') ?? where.pools[0])?.name ?? '',
        networks: Object.fromEntries(c.networks.map((n) => [n, matchNetwork(n, where!.networks)])),
        keepIdentity: false,
      }
      check = c
    } catch (e) {
      error = errorText(e)
    } finally {
      checking = false
    }
  }
  let need = $derived((check?.disks ?? []).reduce((n, d) => n + d.dataBytes, 0))
  let problem = $derived(check && where ? archiveProblem(options, where, need, t) : '')

  function finished(uuid: string, notes: string) {
    toasts.push({ kind: 'info', title: t('{name} imported. Check its settings, then start it.', { name: options.name }), detail: notes })
    if (router.route.name === 'import' && uuid) router.navigate(machineHref(uuid))
  }
  async function start(e: SubmitEvent) {
    e.preventDefault()
    if (!check || problem || progress !== null) return
    error = ''
    try {
      if (from === 'file') {
        progress = 0
        abort = new AbortController()
        const r = await archives.upload(file!, $state.snapshot(options), (f) => (progress = f), abort.signal)
        finished(r.uuid, (r.notes ?? []).join(' '))
      } else {
        const name = options.name
        track(await archives.import(source!, $state.snapshot(options)), {
          success: t('Machine imported'),
          onSuccess: (j) => {
            const r = importResult(j.result)
            options.name = name
            finished(r.uuid, r.notes)
          },
        })
      }
      check = null
    } catch (err) {
      error = errorText(err)
    } finally {
      progress = null
      abort = null
    }
  }
</script>

<section class="ui-panel card">
  <h2><Archive size={16} /> {t('VirtoMir archive')}</h2>
  <p class="hint">{t('A')} <span class="mono">{ARCHIVE_EXT}</span> {t('file exported by VirtoMir: disks, firmware settings, TPM and definition in one.')}</p>
  <div class="tabs" role="group" aria-label={t('Where the archive is')}>
    <button type="button" class="ui-btn sm" class:primary={from === 'file'} onclick={() => ((from = 'file'), reset())}>{t('This computer')}</button>
    <button type="button" class="ui-btn sm" class:primary={from === 'pool'} disabled={!where?.archives.length} title={where?.archives.length ? '' : t('No storage pool holds an archive.')} onclick={() => ((from = 'pool'), reset(), void look())}>{t('Storage pool')}</button>
    <button type="button" class="ui-btn sm" class:primary={from === 'url'} onclick={() => ((from = 'url'), reset())}>{t('Web address')}</button>
  </div>
  <form class="form" onsubmit={start}>
    {#if from === 'file'}
      <label class="ui-field"><span class="label">{t('File')}</span>
        <input class="ui-input" type="file" accept=".zst" disabled={!admin || progress !== null} onchange={(e) => ((file = e.currentTarget.files?.[0] ?? null), reset(), void look())} /></label>
    {:else if from === 'pool'}
      <label class="ui-field"><span class="label">{t('File')}</span>
        <select class="ui-input" bind:value={stored} onchange={() => look()}>
          {#each where?.archives ?? [] as a (a.pool + '/' + a.volume)}<option value={a.pool + '/' + a.volume}>{a.pool} / {a.volume} · {formatBytes(a.sizeBytes)}</option>{/each}
        </select></label>
    {:else}
      <label class="ui-field"><span class="label">{t('Address')}</span>
        <input class="ui-input mono" type="url" bind:value={url} oninput={reset} placeholder="https://files.example.com/web{ARCHIVE_EXT}" /></label>
      {#if !check}<div class="actions"><button type="button" class="ui-btn" disabled={!admin || !source || checking} onclick={look}>{t('Look inside')}</button></div>{/if}
    {/if}
    {#if checking}<span class="hint">{t('Reading…')}</span>{/if}
    {#if check && where}
      <p class="what"><strong>{check.name}</strong> · {plural(check.vcpus, 'CPU')} · {formatBytes(check.memoryMiB * 1024 * 1024)} · {plural(check.disks.length, 'disk')} · {new Date(check.created).toLocaleString()}</p>
      {#if check.live}<p class="hint">{t('It was running when it was exported: it starts as after a power cut.')}</p>{/if}
      {#each check.notes as n (n)}<p class="hint">{n}</p>{/each}
      <ArchiveOptionsForm bind:options {where} networks={check.networks} {need} />
      {#if problem}<p class="hint">{problem}</p>{/if}
    {/if}
    {#if progress !== null}
      <div class="bar" title={t('Uploading')}><span style:width="{progress * 100}%"></span></div>
      <span class="hint">{progress < 1 ? t('Uploading… {pct} %', { pct: Math.round(progress * 100) }) : t('Writing the disks…')}</span>
    {/if}
    {#if error}<div class="ui-error-box">{error}</div>{/if}
    <div class="actions">
      {#if progress !== null}<button type="button" class="ui-btn ghost" onclick={() => abort?.abort()}>{t('Cancel')}</button>{/if}
      <button class="ui-btn primary" disabled={!admin || !check || !!problem || progress !== null} title={problem || (check ? '' : t('Pick the archive first.'))}>{t('Import')}</button>
    </div>
  </form>
</section>

<style>
  .card {
    display: flex;
    flex-direction: column;
    gap: 10px;
    padding: 16px 18px;
  }
  h2 {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0;
    font-size: 15px;
  }
  h2 :global(svg) {
    color: var(--accent);
  }
  .form {
    display: flex;
    flex-direction: column;
    flex: 1;
    gap: 10px;
  }
  .tabs {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }
  .hint,
  .what {
    margin: 0;
    font-size: 12.5px;
  }
  .hint {
    color: var(--text-3);
  }
  .actions {
    display: flex;
    justify-content: flex-end;
    gap: 8px;
    margin-top: auto;
  }
  .bar {
    height: 6px;
    border-radius: var(--radius-sm);
    background: var(--surface-2);
    overflow: hidden;
  }
  .bar span {
    display: block;
    height: 100%;
    background: var(--accent);
    transition: width 0.3s;
  }
</style>
