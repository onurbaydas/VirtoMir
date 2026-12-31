<script lang="ts">
  // Edits a file of a server: what changes is shown before it is saved, older versions can be
  // brought back, and the software's own check decides (ADR-0087).
  import { ApiError, errorText } from '../../api'
  import { t } from '../../i18n.svelte'
  import { list } from '../../reply'
  import { Ask, changedLines, type Srv, type TextFile } from '../../servers.svelte'
  import { toasts } from '../../toast.svelte'
  import Dialog from '../Dialog.svelte'
  let { s, path, onclose, save }: { s: Srv; path: string; onclose: (saved: boolean) => void; save?: (text: string, hash: string) => Promise<unknown> } = $props()
  let text = $state('')
  let problem = $state('')
  let review = $state(false)
  let busy = $state(false)
  const file = new Ask(async () => {
    const f = await s.get<TextFile>(`/text?path=${encodeURIComponent(path)}`)
    text = f.content
    problem = ''
    return f
  })
  $effect(() => {
    void path
    void file.load()
  })
  let lines = $derived(review && file.data ? changedLines(file.data.content, text) : [])
  let dirty = $derived(!!file.data && text !== file.data.content)
  async function store() {
    busy = true
    try {
      if (save) await save(text, file.data!.hash)
      else await s.put('/text', { path, content: text, hash: file.data!.hash })
      toasts.push({ kind: 'info', title: t('Saved') })
      const units = list(file.data!.units)
      review = false
      await file.load()
      if (units.length && !save) offer = units
      else onclose(true)
    } catch (e) {
      problem = errorText(e)
      if (e instanceof ApiError && e.code === 'changed') problem += ' ' + t('Copy your changes, then open the file again.')
      review = false
    } finally {
      busy = false
    }
  }
  let offer = $state<string[]>([])
  async function reload() {
    // Only one of the names exists on a distribution.
    for (const u of offer) {
      try {
        await s.post(`/units/${encodeURIComponent(u)}/actions/reload`)
        toasts.push({ kind: 'info', title: t('{name} reloaded', { name: u }) })
        return onclose(true)
      } catch (e) {
        if (!(e instanceof ApiError && e.status === 404) && u === offer.at(-1)) toasts.push({ kind: 'error', title: t('Not reloaded'), detail: errorText(e) })
      }
    }
    onclose(true)
  }
  async function old(v: string) {
    if (!v) return
    try {
      text = (await s.get<{ text: string }>(`/text/version?${new URLSearchParams({ path, version: v })}`)).text
      review = true
    } catch (e) {
      problem = errorText(e)
    }
  }
  const stamp = (v: string) => `${v.slice(0, 4)}-${v.slice(4, 6)}-${v.slice(6, 8)} ${v.slice(9, 11)}:${v.slice(11, 13)}:${v.slice(13)}`
</script>

<Dialog open title={path} subtitle={file.data ? (file.data.exists ? `${file.data.mode} ${file.data.owner}` : t('A new file')) : ''} width={980} onclose={() => onclose(false)}>
  <div class="deck">
    {#if file.error}<div class="ui-error-box">{file.error}</div>{/if}
    {#if problem}<div class="ui-error-box pre">{problem}</div>{/if}
    {#if offer.length}
      <p>{t('Saved. The service uses the new file after a reload.')}</p>
    {:else if review}
      <p class="small muted">{t('What changes:')}</p>
      <div class="diff">{#each lines as l, i (i)}<div class={l.kind === '+' ? 'add' : 'del'}>{l.kind} {l.text}</div>{:else}<p class="muted">{t('Nothing')}</p>{/each}</div>
    {:else if file.data}
      <textarea class="ui-input mono" spellcheck="false" bind:value={text} aria-label={path} onkeydown={(e) => (e.ctrlKey || e.metaKey) && e.key === 's' && (e.preventDefault(), dirty && (review = true))}></textarea>
      <div class="bar small">
        <span class="muted">{file.data.check ? t('Checked with {check} before it counts', { check: file.data.check }) : ''}</span>
        {#if list(file.data.versions).length}<select class="ui-input ver" onchange={(e) => (void old(e.currentTarget.value), (e.currentTarget.value = ''))} aria-label={t('Older versions')}><option value="">{t('Older versions ({n})', { n: file.data.versions.length })}</option>{#each file.data.versions as v (v)}<option value={v}>{stamp(v)}</option>{/each}</select>{/if}
      </div>
    {:else if !file.error}<p class="muted">{t('Loading…')}</p>{/if}
  </div>
  {#snippet footer()}
    {#if offer.length}<button class="ui-btn" onclick={() => onclose(true)}>{t('Later')}</button><button class="ui-btn primary" onclick={reload}>{t('Reload the service')}</button>
    {:else if review}<button class="ui-btn" onclick={() => (review = false)}>{t('Back')}</button><button class="ui-btn primary" disabled={busy || !dirty} onclick={store}>{busy ? t('Saving…') : t('Save')}</button>
    {:else}<button class="ui-btn" onclick={() => onclose(false)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!dirty} onclick={() => (review = true)}>{t('Look over and save')}</button>{/if}
  {/snippet}
</Dialog>

<style>
  textarea { width: 100%; height: 56vh; white-space: pre; overflow: auto; font-size: 12.5px; }
  .diff { max-height: 56vh; overflow: auto; font: 12px/1.6 var(--font-mono); white-space: pre; border: var(--frame) solid var(--ink); }
  .add { background: color-mix(in srgb, var(--ok) 16%, transparent); }
  .del { background: color-mix(in srgb, var(--danger) 16%, transparent); }
  .pre { white-space: pre-wrap; }
  .ver { max-width: 260px; }
</style>
