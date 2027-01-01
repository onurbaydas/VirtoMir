<script lang="ts">
  // Try a change on a copy of a machine before it is made on the real one.
  import { errorText, type Domain, type Job } from '../api'
  import { envs, parseChecks, type Change, type Environment } from '../envs'
  import { t } from '../i18n.svelte'
  import Dialog from './Dialog.svelte'

  let { machines, environments, onclose, onstarted }: { machines: Domain[]; environments: Environment[]; onclose: () => void; onstarted: (j: Job, name: string) => void } = $props()

  let machine = $state('')
  let environment = $state('')
  let change = $state<Change>({ kind: 'packages', restart: true })
  let checks = $state('')
  let own = $state('')
  let hours = $state(24)
  let busy = $state(false)
  let error = $state('')
  let choices = $derived(machines.filter((m) => m.kind !== 'container' && !m.template))
  let around = $derived(environments.filter((e) => e.members.some((m) => m.machine === machine.toLowerCase())))
  const KINDS = { packages: t('Install all updates'), 'os-upgrade': t('Go to the next release of the system'), script: t('Run a script'), size: t('Change CPUs and memory') }

  function choose() {
    environment = ''
    const d = choices.find((m) => m.uuid === machine)
    if (d) Object.assign(change, { vcpus: d.vcpus, memoryMiB: Math.round(d.maxMemoryKiB / 1024) })
  }
  let problem = $derived(
    !machine ? t('Choose the machine.')
    : change.kind === 'script' && !change.script?.trim() ? t('Write the script.')
    : change.kind === 'size' && !(change.vcpus! >= 1 && change.memoryMiB! >= 128) ? t('Give the new number of CPUs and the new memory.')
    : parseChecks(checks) === null ? t('The checks are not understood.')
    : !(hours >= 1 && hours <= 168) ? t('The copy is kept between 1 and 168 hours.') : '')

  async function go(ev: SubmitEvent) {
    ev.preventDefault()
    busy = true
    error = ''
    const c: Change = { kind: change.kind, restart: change.restart }
    if (c.kind === 'size') Object.assign(c, { vcpus: change.vcpus, memoryMiB: change.memoryMiB })
    if (c.kind === 'script') c.script = change.script
    if (c.kind === 'os-upgrade' && change.release?.trim()) c.release = change.release.trim()
    try {
      const r = await envs.try({ machine, environment, change: c, hours, linked: true, checks: [...parseChecks(checks)!, ...(own.trim() ? [{ kind: 'script' as const, script: own }] : [])] })
      onstarted(r.job, r.trial.machineName)
    } catch (e) {
      error = errorText(e)
    } finally {
      busy = false
    }
  }
</script>

<Dialog open title={t('Try a change on a copy')} subtitle={t('The real machine is not touched. You see the result first and decide then.')} width={620} {onclose}>
  <form id="env-trial" class="deck-form" onsubmit={go}>
    <div class="row">
      <label class="ui-field"><span>{t('Machine')}</span><select class="ui-input" bind:value={machine} onchange={choose}><option value="">{t('Choose…')}</option>{#each choices as m (m.uuid)}<option value={m.uuid}>{m.name}</option>{/each}</select></label>
      {#if around.length}<label class="ui-field"><span>{t('Copy with it')}</span><select class="ui-input" bind:value={environment}><option value="">{t('Nothing, only this machine')}</option>{#each around as e (e.id)}<option value={e.id}>{e.name}</option>{/each}</select></label>{/if}
    </div>
    <label class="ui-field"><span>{t('Change')}</span><select class="ui-input" bind:value={change.kind}>{#each Object.entries(KINDS) as [k, label] (k)}<option value={k}>{label}</option>{/each}</select></label>
    {#if change.kind === 'size'}
      <div class="row">
        <label class="ui-field"><span>{t('vCPUs')}</span><input class="ui-input" type="number" min="1" max="512" bind:value={change.vcpus} /></label>
        <label class="ui-field"><span>{t('Memory (MiB)')}</span><input class="ui-input" type="number" min="128" step="128" bind:value={change.memoryMiB} /></label>
      </div>
      <p class="hint">{t('The machine is shut down and started again for this.')}</p>
    {:else}
      {#if change.kind === 'script'}<label class="ui-field"><span>{t('Script')}</span><textarea class="ui-input mono" rows="5" bind:value={change.script}></textarea></label>{/if}
      {#if change.kind === 'os-upgrade'}
        <label class="ui-field"><span>{t('New release')}</span><input class="ui-input" bind:value={change.release} placeholder="trixie" /></label>
        <p class="hint">{t('Debian needs its codename. Ubuntu goes to its next release by itself. Other systems: use a script of your own.')}</p>
      {:else}<label><input type="checkbox" bind:checked={change.restart} /> {t('Restart the machine afterwards')}</label>{/if}
      <p class="hint">{t('This runs as root through the guest agent, which has to be installed in the machine.')}</p>
    {/if}
    <label class="ui-field"><span>{t('What has to work afterwards')}</span><input class="ui-input" bind:value={checks} placeholder="80, http 443, service nginx" /></label>
    <label class="ui-field"><span>{t('Own check: a script that ends with 0 when all is well (optional)')}</span><textarea class="ui-input mono" rows="2" bind:value={own}></textarea></label>
    <label class="ui-field"><span>{t('Keep the copy for (hours)')}</span><input class="ui-input" type="number" min="1" max="168" bind:value={hours} /></label>
    {#if error}<div class="ui-error-box">{error}</div>{/if}
  </form>
  {#snippet footer()}
    {#if problem}<span class="muted small">{problem}</span>{/if}
    <button class="ui-btn" onclick={onclose}>{t('Cancel')}</button>
    <button class="ui-btn primary" form="env-trial" disabled={busy || !!problem}>{t('Try it on a copy')}</button>
  {/snippet}
</Dialog>
