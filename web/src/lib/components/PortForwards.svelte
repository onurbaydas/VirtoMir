<script lang="ts">
  // Ports of the host that go to machines on a NAT or routed network (#62).
  import ArrowRightLeft from '@lucide/svelte/icons/arrow-right-left'
  import { errorText } from '../api'
  import { live } from '../live.svelte'
  import { t } from '../i18n.svelte'
  import { netx, portsOK, type PortForward } from '../netextras'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import Dialog from './Dialog.svelte'

  let { network, machines }: { network: string; machines: string[] } = $props()
  let all = $state<PortForward[] | null>(null)
  let hostAddresses = $state<string[]>([])
  let doms = $derived(live.snapshot?.domains ?? [])
  let error = $state('')
  let mine = $derived((all ?? []).filter((f) => f.network === network))

  async function load() {
    try {
      const r = await netx.forwards()
      all = r.forwards
      hostAddresses = r.hostAddresses
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void network
    void load()
    const iv = setInterval(() => void load(), 15_000)
    return () => clearInterval(iv)
  })
  const nameOf = (f: PortForward) => (f.machine ? (doms.find((d) => d.uuid === f.machine)?.name ?? t('a machine that is gone')) : f.address)

  let open = $state(false)
  let busy = $state(false)
  let formErr = $state('')
  let f = $state({ id: '', protocol: 'tcp' as 'tcp' | 'udp', hostPort: '', hostAddress: '', machine: '', address: '', port: '', from: '', comment: '' })
  // The machines that are on this network.
  let choices = $derived(doms.filter((d) => machines.includes(d.name)))
  function edit(x?: PortForward) {
    f = {
      id: x?.id ?? '', protocol: x?.protocol ?? 'tcp', hostPort: x?.hostPort ?? '', hostAddress: x?.hostAddress ?? '', machine: x?.machine ?? (x?.address ? '' : (choices[0]?.uuid ?? '')),
      address: x?.address ?? '', port: x?.port ? String(x.port) : '', from: (x?.from ?? []).join(', '), comment: x?.comment ?? '',
    }
    formErr = ''
    open = true
  }
  const USUAL: [string, 'tcp' | 'udp', string, string][] = [['SSH', 'tcp', '2222', '22'], ['HTTP', 'tcp', '8080', '80'], ['HTTPS', 'tcp', '8443', '443'], ['RDP', 'tcp', '3389', '3389']]
  let range = $derived(f.hostPort.includes('-'))
  let problem = $derived.by(() => {
    if (!f.hostPort) return t('Give the port of the host.')
    if (!portsOK(f.hostPort)) return t('Write a port (8080) or a range (30000-30100).')
    if (!f.machine && !f.address.trim()) return t('Choose the machine it goes to.')
    if (!range && f.port && !portsOK(f.port)) return t('The machine\'s port is 1 to 65535.')
    const [a, b = a] = f.hostPort.split('-').map(Number)
    const other = (all ?? []).find((o) => {
      const [c, d = c] = o.hostPort.split('-').map(Number)
      return o.id !== f.id && o.protocol === f.protocol && a <= d && c <= b && (!o.hostAddress || !f.hostAddress || o.hostAddress === f.hostAddress)
    })
    return other ? t('Host port {port} goes to {name} already.', { port: other.hostPort, name: nameOf(other) ?? '' }) : ''
  })
  async function save(e: SubmitEvent) {
    e.preventDefault()
    if (problem) return
    busy = true
    formErr = ''
    try {
      const r = await netx.saveForward({
        id: f.id || undefined, network, protocol: f.protocol, hostPort: f.hostPort.trim(), hostAddress: f.hostAddress || undefined, machine: f.machine || undefined,
        address: f.machine ? undefined : f.address.trim(), port: range || !f.port ? undefined : Number(f.port), from: f.from.split(/[\s,]+/).filter(Boolean), comment: f.comment.trim() || undefined,
      })
      toasts.push({ kind: r.problem ? 'warn' : 'info', title: t('Port {port} forwarded', { port: r.hostPort }), detail: r.problem })
      open = false
      await load()
    } catch (err) {
      formErr = errorText(err)
    } finally {
      busy = false
    }
  }
</script>

<div class="block">
  <div class="head">
    <h3>{t('Port forwards')}</h3>
    <button class="ui-btn sm ghost" disabled={!session.can('admin')} title={session.why('admin')} onclick={() => edit()}><ArrowRightLeft size={14} /> {t('Forward a port')}</button>
  </div>
  {#if error}
    <div class="ui-error-box">{error}</div>
  {:else if !mine.length}
    <p class="muted">{t('None. Forward a port of this host to reach a machine from outside.')}</p>
  {:else}
    <div class="rows" role="table">
      {#each mine as x (x.id)}
        <div class="row" role="row">
          <span class="mono" role="cell">{x.protocol.toUpperCase()} {x.hostAddress ? `${x.hostAddress}:` : ''}{x.hostPort}</span>
          <span role="cell">→ {nameOf(x)}{#if x.port && String(x.port) !== x.hostPort} <span class="mono">:{x.port}</span>{/if}{#if x.to && x.machine} <span class="mono muted">{x.to}</span>{/if}
            {#if x.from?.length}<span class="muted">{t('only from {list}', { list: x.from.join(', ') })}</span>{/if}
            {#if x.comment}<span class="muted">{x.comment}</span>{/if}
            {#if x.problem}<span class="warn">{x.problem}</span>{/if}</span>
          <span class="acts" role="cell" inert={!session.can('admin')}>
            <button class="ui-btn sm ghost" onclick={() => edit(x)}>{t('Edit')}</button>
            <ConfirmButton label={t('Remove')} confirm={t('Remove?')} failure={t('Could not remove the port forward')} run={async () => { await netx.deleteForward(x.id); await load() }} />
          </span>
        </div>
      {/each}
    </div>
  {/if}
</div>

<Dialog {open} title={f.id ? t('Port forward') : t('Forward a port of this host')} onclose={() => (open = false)}>
  <form id="fwd-form" class="form" onsubmit={save}>
    {#if !f.id}
      <div class="usual">{#each USUAL as [label, proto, host, port] (label)}<button type="button" class="ui-btn sm ghost" onclick={() => { f.protocol = proto; f.hostPort = host; f.port = port }}>{label}</button>{/each}</div>
    {/if}
    <div class="two">
      <label class="ui-field"><span class="label">{t('Port of the host')}</span><input class="ui-input mono" bind:value={f.hostPort} placeholder="8080" /></label>
      <label class="ui-field"><span class="label">{t('Protocol')}</span><select class="ui-input" bind:value={f.protocol}><option value="tcp">TCP</option><option value="udp">UDP</option></select></label>
      <label class="ui-field"><span class="label">{t('Machine')}</span>
        <select class="ui-input" bind:value={f.machine}>
          {#each choices as d (d.uuid)}<option value={d.uuid}>{d.name}</option>{/each}
          <option value="">{t('Another address…')}</option>
        </select></label>
      {#if !f.machine}
        <label class="ui-field"><span class="label">{t('Address')}</span><input class="ui-input mono" bind:value={f.address} /></label>
      {/if}
      <label class="ui-field"><span class="label">{t('Port of the machine')}</span><input class="ui-input mono" bind:value={f.port} placeholder={f.hostPort || '80'} disabled={range} /></label>
    </div>
    <span class="hint">{t('It follows the machine when its address changes.')}</span>
    <details>
      <summary>{t('More')}</summary>
      <div class="two">
        <label class="ui-field"><span class="label">{t('Only on this address of the host')}</span>
          <select class="ui-input" bind:value={f.hostAddress}><option value="">{t('All addresses')}</option>{#each hostAddresses as a (a)}<option value={a}>{a}</option>{/each}</select></label>
        <label class="ui-field"><span class="label">{t('Only from these networks')}</span><input class="ui-input mono" bind:value={f.from} placeholder="192.168.1.0/24" /></label>
        <label class="ui-field"><span class="label">{t('Note')}</span><input class="ui-input" bind:value={f.comment} maxlength="100" /></label>
      </div>
    </details>
    {#if formErr}<div class="ui-error-box">{formErr}</div>{/if}
  </form>
  {#snippet footer()}
    {#if problem}<span class="hint">{problem}</span>{/if}
    <button class="ui-btn ghost" onclick={() => (open = false)}>{t('Cancel')}</button>
    <button class="ui-btn primary" form="fwd-form" disabled={busy || !!problem}>{busy ? t('Saving…') : t('Save')}</button>
  {/snippet}
</Dialog>

<style>
  .head { display: flex; justify-content: space-between; align-items: center; }
  h3 { margin: 0; font-size: 13px; }
  .muted { margin: 0; color: var(--text-3); font-size: 13px; }
  .warn { color: var(--warn); }
  .rows { display: flex; flex-direction: column; }
  .row { display: grid; grid-template-columns: minmax(120px, 1fr) 3fr auto; gap: 10px; align-items: center; padding: 6px 0; border-bottom: 1px solid var(--border); font-size: 13px; }
  .acts { display: flex; gap: 4px; }
  .form { display: flex; flex-direction: column; gap: 12px; }
  .two { display: grid; grid-template-columns: repeat(auto-fit, minmax(190px, 1fr)); gap: 12px; }
  .usual { display: flex; flex-wrap: wrap; gap: 6px; }
  .hint { color: var(--text-3); font-size: 12.5px; }
  details .two { margin-top: 10px; }
</style>
