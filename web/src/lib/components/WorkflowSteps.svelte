<script lang="ts">
  // The steps of a workflow in the editor: add, fill in, put in order, take away.
  import ArrowDown from '@lucide/svelte/icons/arrow-down'
  import ArrowUp from '@lucide/svelte/icons/arrow-up'
  import X from '@lucide/svelte/icons/x'
  import { t } from '../i18n.svelte'
  import { live } from '../live.svelte'
  import { ACTION_NAMES, CHECK_NAMES, needsMachine, newStep, STEP_NAMES, TRIGGER, type Step, type StepKind } from '../workflows'

  let { steps = $bindable(), alert, label }: { steps: Step[]; alert: boolean; label: string } = $props()
  let machines = $derived((live.snapshot?.domains ?? []).filter((d) => !d.template).map((d) => ({ uuid: d.uuid, name: d.name })).sort((a, b) => a.name.localeCompare(b.name)))
  const KINDS = Object.keys(STEP_NAMES) as StepKind[]
  function add(kind: StepKind) {
    const s = newStep(kind)
    // Most workflows stay with one machine: the next step starts with the one before it.
    const before = steps.findLast((x) => x.machines?.length)?.machines
    if (s.machines && before) s.machines = [...before]
    steps.push(s)
  }
  const swap = (i: number, j: number) => ([steps[i], steps[j]] = [steps[j], steps[i]])
  // A machine of another host, or one that is gone, stays visible.
  const unknown = (s: Step) => (s.machines ?? []).filter((m) => m !== TRIGGER && !machines.some((x) => x.uuid === m))
</script>

<ol>
  {#each steps as s, i (s)}
    <li class="ui-panel">
      <div class="head">
        <strong>{i + 1}. {STEP_NAMES[s.kind]}</strong>
        <span class="move">
          <button type="button" class="ui-btn sm ghost" disabled={i === 0} aria-label={t('Up')} onclick={() => swap(i, i - 1)}><ArrowUp size={14} /></button>
          <button type="button" class="ui-btn sm ghost" disabled={i === steps.length - 1} aria-label={t('Down')} onclick={() => swap(i, i + 1)}><ArrowDown size={14} /></button>
          <button type="button" class="ui-btn sm ghost" aria-label={t('Take it away')} onclick={() => steps.splice(i, 1)}><X size={14} /></button>
        </span>
      </div>
      {#if needsMachine(s.kind)}
        <div class="machines">
          {#if alert}<label><input type="checkbox" value={TRIGGER} bind:group={s.machines} /> {t("the alert's machine")}</label>{/if}
          {#each machines as m (m.uuid)}<label><input type="checkbox" value={m.uuid} bind:group={s.machines} /> {m.name}</label>{/each}
          {#each unknown(s) as m (m)}<label><input type="checkbox" value={m} bind:group={s.machines} /> <span class="mono">{m.slice(0, 8)}</span> {t('(not on this host)')}</label>{/each}
        </div>
      {/if}
      {#if s.kind === 'command'}<textarea class="ui-input mono" rows="4" bind:value={s.script} aria-label={t('Command')} spellcheck="false"></textarea><p class="hint">{t('Runs as root with /bin/sh, through the guest agent. Anything but exit code 0 is a failure.')}</p>{/if}
      {#if s.kind === 'tell' || s.kind === 'ask'}<textarea class="ui-input" rows="2" bind:value={s.text} aria-label={t('Message')}></textarea><p class="hint">{t('{workflow}, {alert} and {error} are filled in.', { workflow: '{workflow}', alert: '{alert}', error: '{error}' })}</p>{/if}
      {#if s.kind === 'call'}<input class="ui-input" bind:value={s.url} aria-label={t('Address')} placeholder="https://example.com/hook" spellcheck="false" /><p class="hint">{t('Gets a POST with JSON. An answer other than 2xx is a failure.')}</p>{/if}
      <div class="row">
        {#if s.kind === 'power'}<label class="ui-field"><span>{t('What')}</span><select class="ui-input" bind:value={s.action}>{#each Object.entries(ACTION_NAMES) as [k, n] (k)}<option value={k}>{n}</option>{/each}</select></label>{/if}
        {#if s.kind === 'until'}<label class="ui-field"><span>{t('Until')}</span><select class="ui-input" bind:value={s.check}>{#each Object.entries(CHECK_NAMES) as [k, n] (k)}<option value={k}>{n}</option>{/each}</select></label>{/if}
        {#if s.kind === 'until' && s.check === 'port'}<label class="ui-field"><span>{t('Port')}</span><input class="ui-input" type="number" min="1" max="65535" bind:value={s.port} /></label>{/if}
        {#if s.kind === 'snapshot'}<label class="ui-field"><span>{t('Keep the newest')}</span><input class="ui-input" type="number" min="1" max="50" bind:value={s.keep} /></label>{/if}
        {#if s.seconds !== undefined}<label class="ui-field"><span>{s.kind === 'wait' ? t('Seconds') : t('Failed after (seconds)')}</span><input class="ui-input" type="number" min="1" max="86400" bind:value={s.seconds} /></label>{/if}
      </div>
      <label class="ui-switch"><input type="checkbox" bind:checked={s.goOn} /> {t('Go on even if this fails')}</label>
    </li>
  {/each}
</ol>
<select class="ui-input" aria-label={label} value="" onchange={(e) => { const k = e.currentTarget.value as StepKind; e.currentTarget.value = ''; if (k) add(k) }}>
  <option value="">{label}</option>
  {#each KINDS as k (k)}<option value={k}>{STEP_NAMES[k]}</option>{/each}
</select>

<style>
  ol {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 10px;
  }
  li {
    display: grid;
    gap: 8px;
    padding: 10px 12px;
  }
  .head {
    display: flex;
    justify-content: space-between;
    align-items: center;
  }
  .move {
    display: flex;
    gap: 2px;
  }
  .machines {
    display: flex;
    flex-wrap: wrap;
    gap: 4px 14px;
    max-height: 110px;
    overflow-y: auto;
  }
</style>
