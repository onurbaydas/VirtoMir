<script lang="ts">
  import { gb, gpuwork, whyNot, type Fits, type ModelState, type ModelWish } from '../gpuwork'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { errorText } from '../reply'
  import { scoped } from '../api'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import Dialog from './Dialog.svelte'
  import type { Job } from '../api'

  let { m, reload }: { m: ModelState; reload: () => Promise<void> } = $props()
  let admin = $derived(session.can('admin'))
  let busy = $state(false)
  let set = $state<ModelWish | null>(null)
  let other = $state('')
  let asking = $state(false)
  let q = $state({ model: '', text: '', answer: '', error: '' })
  let key = $state<{ name: string; secret: string } | null>(null)

  const FITS: Record<Fits, [string, string]> = {
    card: [t('fits the card'), ''],
    partly: [t('partly on the processor: slower'), 'warn'],
    processor: [t('on the processor: slow'), 'warn'],
    no: [t('too large for this host'), 'off'],
  }
  const FOR = { chat: t('Chat'), code: t('Programming'), pictures: t('Chat, understands pictures'), search: t('Search in texts (embeddings)') }
  const STATE: Record<ModelState['state'], [string, string]> = {
    off: [t('off'), 'off'],
    starting: [t('starting'), 'warn'],
    running: [t('running'), ''],
    'stepped-aside': [t('a job has its card'), 'warn'],
    failed: [t('failed'), 'drop'],
  }
  let base = $derived(location.origin + scoped('/api/v1/models/v1'))
  let offered = $derived(m.suggestions.filter((s) => !m.models.some((x) => x.name === s.name || x.name === s.name + ':latest')))
  let usable = $derived(m.hostCards.filter((c) => c.usable))

  const open = () => (set = { on: true, cards: m.on ? m.cards : usable.filter((c) => !c.job).slice(0, 1).map((c) => c.address), keepMinutes: m.keepMinutes || 5, yield: m.on ? m.yield : true })
  async function run(f: () => Promise<Job>, success: string) {
    busy = true
    const end = () => ((busy = false), void reload())
    try {
      track(await f(), { success, onSuccess: end, onFailure: end })
    } catch (e) {
      busy = false
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
  }
  function save(ev: SubmitEvent) {
    ev.preventDefault()
    const w = $state.snapshot(set) as ModelWish
    set = null
    void run(() => gpuwork.set(w), t('The model server is ready'))
  }
  const fetchModel = (name: string) => run(() => gpuwork.fetch(name), t('{name} is ready', { name }))
  async function ask(ev: SubmitEvent) {
    ev.preventDefault()
    asking = true
    q.answer = q.error = ''
    try {
      q.answer = await gpuwork.ask(q.model || chat[0].name, q.text)
    } catch (e) {
      q.error = errorText(e)
    }
    asking = false
  }
  async function makeKey(ev: SubmitEvent) {
    ev.preventDefault()
    try {
      key!.secret = await gpuwork.key(key!.name.trim())
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
  }
  let chat = $derived(m.models.filter((x) => !x.can.length || x.can.includes('completion')))
</script>

<section class="ui-panel card">
  <div class="card-head"><div><h3>{t('Model server')} <span class="pill {STATE[m.state][1]}">{STATE[m.state][0]}</span></h3>
      <p class="small muted">{#if m.on}{m.cards.length ? m.hostCards.filter((c) => m.cards.includes(c.address)).map((c) => c.name).join(', ') : t('on the processor')}{m.version ? ` · Ollama ${m.version}` : ''}{:else}{t('Language models that run on this host: no text leaves it. Programs that can use OpenAI’s API can use it, too.')}{/if}</p></div>
    {#if admin}<div class="right">
      {#if m.on}<button class="ui-btn" disabled={busy} onclick={open}>{t('Settings')}</button>
        <button class="ui-btn" disabled={busy} onclick={() => run(gpuwork.update, t('The model server is up to date'))}>{t('Update')}</button>
        <ConfirmButton label={t('Switch off')} confirm={t('Switch off? The models stay')} failure={t('Not done')} run={async () => void run(() => gpuwork.set({ on: false, cards: m.cards, keepMinutes: m.keepMinutes, yield: m.yield }), t('The model server is off'))} />
      {:else}<button class="ui-btn primary" disabled={busy} onclick={open}>{busy ? t('Setting it up…') : t('Set up')}</button>{/if}
    </div>{/if}</div>
  {#if m.problem}<p class="problem">{m.problem}</p>{/if}
  {#if !m.on && !admin}<p class="hint">{session.why('admin')}</p>{/if}
  {#if !m.on && !usable.length}<p class="hint">{t('No GPU here can be used, so it would run on the processor: fine for small models.')}</p>{/if}
</section>

{#if m.on}
  {#if m.models.length}
    <h3>{t('On this host')}</h3>
    <div class="ui-panel"><table class="t"><thead><tr><th>{t('Model')}</th><th>{t('Size')}</th><th>{t('Now')}</th><th></th></tr></thead><tbody>
      {#each m.models as x (x.name)}<tr><td><strong>{x.name}</strong> <span class="small muted">{x.params ?? ''}</span></td><td>{gb(x.bytes)}</td>
        <td>{#if x.loaded}<span class="pill">{t('loaded')}</span> <span class="small muted">{t('{n} % on the card', { n: Math.round((x.onCard ?? 0) * 100) })}</span>{:else}<span class="small muted">{FITS[x.fits][0]}</span>{/if}</td>
        <td class="right-cell">{#if admin}<ConfirmButton label={t('Delete')} confirm={t('Delete the model?')} failure={t('Not done')} run={async () => { await gpuwork.remove(x.name); await reload() }} />{/if}</td></tr>{/each}
    </tbody></table></div>
    <div class="grid two">
      {#if chat.length}<form class="ui-panel card deck-form" onsubmit={ask}>
        <h3>{t('Try it')}</h3>
        <select class="ui-input" aria-label={t('Model')} bind:value={q.model}>{#each chat as x, i (x.name)}<option value={i ? x.name : ''}>{x.name}</option>{/each}</select>
        <textarea class="ui-input" rows="2" aria-label={t('Question')} placeholder={t('Ask something…')} bind:value={q.text} required></textarea>
        <div><button class="ui-btn" disabled={asking || m.state !== 'running' || !session.can('operator')}>{asking ? t('Thinking…') : t('Ask')}</button></div>
        {#if q.error}<p class="problem">{q.error}</p>{/if}
        {#if q.answer}<p class="answer">{q.answer}</p>{/if}
      </form>{/if}
      <section class="ui-panel card">
        <h3>{t('Use it in a program')}</h3>
        <p class="small">{t('Choose “OpenAI compatible” in the program and enter this address and a key:')}</p>
        <pre class="code">{base}</pre>
        {#if session.can('operator')}<button class="ui-btn" onclick={() => (key = { name: '', secret: '' })}>{t('Make a key')}</button>{/if}
        <p class="hint">{t('A key can ask the models and do nothing else. You can take it back under Account.')}</p>
      </section>
    </div>
  {/if}
  {#if admin}
    <h3>{t('Add a model')}</h3>
    <div class="ui-panel"><table class="t"><tbody>
      {#each offered as s (s.name)}<tr class:disabled={s.fits === 'no'}><td><strong>{s.name}</strong></td><td>{FOR[s.for]}</td><td>{gb(s.bytes)}</td><td><span class="pill {FITS[s.fits][1]}">{FITS[s.fits][0]}</span></td>
        <td class="right-cell"><button class="ui-btn sm" disabled={busy || s.fits === 'no' || m.state !== 'running'} onclick={() => fetchModel(s.name)}>{t('Download')}</button></td></tr>{/each}
    </tbody></table></div>
    <form class="bar" onsubmit={(e) => (e.preventDefault(), void fetchModel(other.trim()))}><label class="grow other"><span class="small">{t('Another one of ollama.com/library')}</span><input class="ui-input" bind:value={other} placeholder="qwen3:8b" required /></label><button class="ui-btn" disabled={busy || !other.trim() || m.state !== 'running'}>{t('Download')}</button></form>
  {/if}
{/if}

<Dialog open={!!set} title={t('Model server')} onclose={() => (set = null)}>
  {#if set}<form class="deck-form" id="models" onsubmit={save}>
    <fieldset><legend>{t('Cards it uses')}</legend>
      {#each m.hostCards as c (c.address)}<label class="check"><input type="checkbox" value={c.address} bind:group={set.cards} disabled={!c.usable} /> {c.name} <span class="small muted">{c.usable ? `${(c.memTotalMiB / 1024).toFixed(0)} GiB` : whyNot(c)}</span></label>{/each}
      <p class="hint">{t('Without a card it runs on the processor.')}</p></fieldset>
    <label>{t('Minutes a model stays loaded after the last question')}<input class="ui-input" type="number" min="1" max="1440" bind:value={set.keepMinutes} required /></label>
    {#if set.cards.length}<label class="check"><input type="checkbox" bind:checked={set.yield} /> {t('Make room when a GPU job waits; the models come back afterwards')}</label>{/if}
    {#if !m.on}<p class="hint">{t('VirtoMir downloads Ollama (about 5 GB) and runs it in a container. Nothing is installed on the host, and no port is opened.')}</p>{/if}
  </form>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (set = null)}>{t('Cancel')}</button><button class="ui-btn primary" form="models">{m.on ? t('Save') : t('Set up')}</button>{/snippet}
</Dialog>

<Dialog open={!!key} title={t('Key for a program')} onclose={() => (key = null)}>
  {#if key}<form class="deck-form" id="key" onsubmit={makeKey}>
    {#if key.secret}<p>{t('Copy it now: it is not shown again.')}</p><pre class="code">{key.secret}</pre>
    {:else}<label>{t('What is it for?')}<input class="ui-input" bind:value={key.name} maxlength="64" placeholder="open-webui" required /></label>{/if}
  </form>{/if}
  {#snippet footer()}{#if key?.secret}<button class="ui-btn primary" onclick={() => (key = null)}>{t('Done')}</button>{:else}<button class="ui-btn" onclick={() => (key = null)}>{t('Cancel')}</button><button class="ui-btn primary" form="key">{t('Make a key')}</button>{/if}{/snippet}
</Dialog>

<style>
  .check { display: flex; gap: 8px; align-items: center; }
  .grow { flex: 1; }
  .two { margin-top: 12px; }
  .two .hint { margin-top: 10px; }
  .other { display: flex; flex-direction: column; gap: 4px; }
  .answer { white-space: pre-wrap; overflow-wrap: anywhere; margin: 0; }
  form.bar { margin-top: 10px; align-items: flex-end; }
  h3 { margin-top: 14px; }
  fieldset { border: 0; padding: 0; margin: 0; display: flex; flex-direction: column; gap: 6px; }
</style>
