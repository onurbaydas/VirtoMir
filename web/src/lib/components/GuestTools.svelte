<script lang="ts">
  // Runs a command in the machine and copies single files in and out, through its guest agent.
  import { t } from '../i18n.svelte'
  import { api, ApiError, errorText } from '../api'
  import { baseName, pathProblem, shellArgv, uploadTarget } from '../guesttools'
  import { toasts } from '../toast.svelte'

  let { uuid, windows }: { uuid: string; windows: boolean } = $props()

  let line = $state('')
  let running = $state(false)
  let result = $state<{ line: string; exitCode: number; stdout: string; stderr: string } | null>(null)
  let error = $state('')

  let path = $state('')
  let files = $state<FileList | null>(null)
  let copying = $state(false)
  let replace = $state(false)
  let fileError = $state('')

  let file = $derived(files?.[0])
  let target = $derived(file ? uploadTarget(path.trim(), file.name) : path.trim())
  let problem = $derived.by(() => {
    if (!path.trim()) return ''
    const p = pathProblem(target, windows)
    if (p === 'full') return t('Give the full path, for example {path}.', { path: windows ? 'C:\\Users\\Public\\file.txt' : '/etc/hosts' })
    return p === 'folder' ? t('Name the file, not only its folder.') : ''
  })

  async function run(e: SubmitEvent) {
    e.preventDefault()
    running = true
    error = ''
    result = null
    try {
      result = { line, ...(await api.guestExec(uuid, shellArgv(line, windows))) }
    } catch (err) {
      error = errorText(err)
    } finally {
      running = false
    }
  }

  async function copy(work: () => Promise<void>) {
    copying = true
    fileError = ''
    try {
      await work()
    } catch (err) {
      if (err instanceof ApiError && err.code === 'exists') replace = true
      else fileError = errorText(err)
    } finally {
      copying = false
    }
  }

  const download = () =>
    copy(async () => {
      const blob = await api.guestReadFile(uuid, path.trim())
      const a = document.createElement('a')
      a.href = URL.createObjectURL(blob)
      a.download = baseName(path.trim())
      a.click()
      setTimeout(() => URL.revokeObjectURL(a.href), 10_000)
    })

  const upload = (overwrite: boolean) =>
    copy(async () => {
      if (!file) return
      replace = false
      await api.guestWriteFile(uuid, target, file, overwrite)
      toasts.push({ kind: 'info', title: t('{file} is in the machine', { file: target }) })
      files = null
    })
</script>

<details>
  <summary>{t('Run a command or copy a file')}</summary>
  <p class="hint">{t('The guest agent does this as the system’s administrator, without a sign-in. Every command and file is written to the activity log, so keep passwords out of commands.')}</p>

  <form class="row" onsubmit={run}>
    <input class="ui-input mono" bind:value={line} aria-label={t('Command')} placeholder={windows ? 'Get-Service' : 'uname -a'} autocomplete="off" spellcheck="false" />
    <button class="ui-btn sm primary" disabled={running || !line.trim()}>{running ? t('Running…') : t('Run')}</button>
  </form>
  {#if error}<div class="ui-error-box">{error}</div>{/if}
  {#if result}
    <div class="result" aria-live="polite">
      <span class="mono">{result.line}</span>
      <span class="code" class:bad={result.exitCode !== 0}>{t('exit code {code}', { code: result.exitCode })}</span>
      {#if result.stdout}<pre>{result.stdout}</pre>{/if}
      {#if result.stderr}<pre class="bad">{result.stderr}</pre>{/if}
      {#if !result.stdout && !result.stderr}<p class="hint">{t('It printed nothing.')}</p>{/if}
    </div>
  {/if}

  <div class="row">
    <input class="ui-input mono" bind:value={path} oninput={() => (replace = false)} aria-label={t('File in the machine')} placeholder={windows ? 'C:\\Users\\Public\\file.txt' : '/etc/hosts'} autocomplete="off" spellcheck="false" />
    <button class="ui-btn sm" type="button" disabled={copying || !path.trim() || pathProblem(path.trim(), windows) !== ''} onclick={download}>{t('Download')}</button>
  </div>
  <div class="row">
    <input class="ui-input" type="file" bind:files onchange={() => (replace = false)} aria-label={t('File to copy into the machine')} />
    <button class="ui-btn sm" type="button" disabled={copying || !file || !path.trim() || !!problem} title={!path.trim() ? t('Say above where in the machine it goes.') : ''} onclick={() => upload(false)}>{t('Upload')}</button>
  </div>
  {#if problem}<p class="hint">{problem}</p>{/if}
  {#if replace}
    <div class="row warn">
      <span>{t('{file} is already in the machine.', { file: target })}</span>
      <button class="ui-btn sm danger" type="button" disabled={copying} onclick={() => upload(true)}>{t('Replace it')}</button>
    </div>
  {/if}
  {#if copying}<p class="hint">{t('Copying…')}</p>{/if}
  {#if fileError}<div class="ui-error-box">{fileError}</div>{/if}
</details>

<style>
  details {
    margin-top: 12px;
  }
  summary {
    cursor: pointer;
    font-weight: 600;
  }
  .row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 8px;
    margin-top: 8px;
  }
  .row .ui-input {
    flex: 1 1 180px;
    min-width: 0;
  }
  .result {
    margin-top: 8px;
  }
  .code {
    margin-left: 8px;
    color: var(--text-2);
    font-size: 0.85em;
  }
  .bad {
    color: var(--danger);
  }
  pre {
    max-height: 320px;
    overflow: auto;
    margin: 6px 0 0;
    padding: 8px;
    background: var(--surface-2);
    font-size: 0.85em;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }
</style>
