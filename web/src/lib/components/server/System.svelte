<script lang="ts">
  import { session } from '../../session.svelte'
  import Power from '@lucide/svelte/icons/power'
  import RotateCw from '@lucide/svelte/icons/rotate-cw'
  import { ApiError, errorText } from '../../api'
  import { formatBytes } from '../../format'
  import { t } from '../../i18n.svelte'
  import { list } from '../../reply'
  import { Ask, span, type Srv } from '../../servers.svelte'
  import { toasts } from '../../toast.svelte'
  import ConfirmButton from '../ConfirmButton.svelte'
  import Dialog from '../Dialog.svelte'
  let { s, reload }: { s: Srv; reload: () => void } = $props()
  let y = $derived(s.system!)
  const pct = (a: number, b: number) => (b ? Math.round((a / b) * 100) : 0)
  const level = (p: number) => (p > 92 ? 'danger' : p > 80 ? 'warn' : '')

  async function power(action: 'reboot' | 'poweroff', force = false) {
    try {
      await s.post(`/power/${action}${force ? '?force=true' : ''}`)
      toasts.push({ kind: 'info', title: action === 'reboot' ? t('{name} restarts', { name: s.name }) : t('{name} switches off', { name: s.name }) })
      asked = null
    } catch (e) {
      if (e instanceof ApiError && e.code === 'machines') asked = { action, why: e.message }
      else toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
  }
  let asked = $state<{ action: 'reboot' | 'poweroff'; why: string } | null>(null)

  let form = $state<{ hostname: string; timezone: string; locale: string; ntp: boolean } | null>(null)
  const zones = new Ask(() => s.get<{ zones: string[]; locales: string[] }>('/zones'))
  const edit = () => {
    form = { hostname: y.hostname, timezone: y.timezone, locale: y.locale, ntp: y.ntp }
    void zones.load()
  }
  async function save() {
    const f = form!
    const b: Record<string, unknown> = {}
    if (f.hostname !== y.hostname) b.hostname = f.hostname.trim()
    if (f.timezone !== y.timezone) b.timezone = f.timezone
    if (f.locale !== y.locale) b.locale = f.locale
    if (f.ntp !== y.ntp) b.ntp = f.ntp
    if (!Object.keys(b).length || (await s.change(() => s.put('/system', b), t('Saved')))) {
      form = null
      reload()
    }
  }

  // ---- kernel ---------------------------------------------------------------------------
  let kernel = $state(false)
  let q = $state('net.ipv4.ip_forward')
  const sysctl = new Ask(async () => list((await s.get<{ settings: { key: string; value: string; kept: boolean }[] }>(`/sysctl?q=${encodeURIComponent(q)}`)).settings))
  const modules = new Ask(async () => list((await s.get<{ modules: { name: string; sizeBytes: number; usedBy: string[]; kept: boolean }[] }>('/modules')).modules))
  let module = $state('')
  let edits = $state<Record<string, string>>({})
  const setKey = async (key: string) => (await s.change(() => s.put('/sysctl', { key, value: edits[key] }), t('Saved, for the next starts too'))) && (delete edits[key], sysctl.load())
  const setModule = async (name: string, load: boolean) => (await s.change(() => s.put('/modules', { name, load, keep: load }), t('Done'))) && ((module = ''), modules.load())
</script>

{#if y.rebootRequired}<div class="ui-panel card warnbox"><strong>{t('A restart is due')}</strong><p class="small muted">{t('Updates were installed that count only after a restart.')}</p></div>{/if}
{#if list(y.failedUnits).length}
  <div class="ui-panel card warnbox"><strong>{t('Failed services')}</strong><p class="small">{#each y.failedUnits as u (u)}<a class="mono" href={s.href('services/' + u)}>{u}</a>{' '}{/each}</p></div>
{/if}

<div class="grid">
  <section class="ui-panel card">
    <div class="card-head"><h3>{t('System')}</h3>{#if !s.windows && session.can('admin')}<button class="ui-btn sm" onclick={edit}>{t('Edit')}</button>{/if}</div>
    <dl>
      <dt>{t('Host name')}</dt><dd class="mono">{y.hostname}</dd>
      <dt>{t('System')}</dt><dd>{y.os}</dd>
      <dt>{t('Kernel')}</dt><dd class="mono">{y.kernel} {y.arch}</dd>
      <dt>{t('Processor')}</dt><dd>{y.cpus} × {y.cpuModel}</dd>
      <dt>{t('Running for')}</dt><dd>{span((Date.parse(y.now) - Date.parse(y.boot)) / 1000)}</dd>
      <dt>{t('Time zone')}</dt><dd>{y.timezone} {#if !s.windows}<span class="pill {y.synced ? '' : 'warn'}">{y.synced ? t('clock in step') : t('clock not in step')}</span>{/if}</dd>
      {#if y.locale}<dt>{t('Language')}</dt><dd class="mono">{y.locale}</dd>{/if}
      <dt>{t('Addresses')}</dt><dd class="mono small">{list(y.addresses).join(', ') || '–'}</dd>
      {#if y.selinux}<dt>SELinux</dt><dd>{y.selinux}</dd>{/if}
    </dl>
    {#if session.can('admin')}<div class="right">
      <ConfirmButton label={t('Restart')} icon={RotateCw} confirm={t('Restart {name}', { name: s.name })} run={() => power('reboot')} />
      <ConfirmButton label={t('Switch off')} icon={Power} confirm={t('Switch {name} off', { name: s.name })} run={() => power('poweroff')} />
    </div>{/if}
  </section>
  <section class="ui-panel card">
    <h3>{t('Load')}</h3>
    {#if !s.windows}
      <p class="big">{y.load[0].toFixed(2)} <span class="small muted">{y.load[1].toFixed(2)} · {y.load[2].toFixed(2)}</span></p>
      <div class="meter {level(pct(y.load[0], y.cpus))}"><span style:width="{Math.min(100, pct(y.load[0], y.cpus))}%"></span></div>
    {/if}
    <p class="small">{t('Memory')}: {formatBytes(y.memoryUsedBytes)} / {formatBytes(y.memoryBytes)}</p>
    <div class="meter {level(pct(y.memoryUsedBytes, y.memoryBytes))}"><span style:width="{pct(y.memoryUsedBytes, y.memoryBytes)}%"></span></div>
    {#if y.swapBytes}
      <p class="small">Swap: {formatBytes(y.swapUsedBytes)} / {formatBytes(y.swapBytes)}</p>
      <div class="meter {level(pct(y.swapUsedBytes, y.swapBytes))}"><span style:width="{pct(y.swapUsedBytes, y.swapBytes)}%"></span></div>
    {/if}
    {#if list(y.sessions).length}<h4>{t('Signed in')}</h4><pre class="code small">{y.sessions.join('\n')}</pre>{/if}
  </section>
  <section class="ui-panel card">
    <h3>{t('File systems')}</h3>
    {#each list(y.disks) as d (d.path)}
      {@const p = pct(d.usedBytes, d.totalBytes)}
      <p class="small"><span class="mono">{d.path}</span> <span class="muted">{d.type}</span> · {formatBytes(d.usedBytes)} / {formatBytes(d.totalBytes)}</p>
      <div class="meter {level(p)}"><span style:width="{p}%"></span></div>
    {:else}<p class="muted">–</p>{/each}
  </section>
</div>

{#if !s.windows && session.can('admin')}
  <details class="ui-panel card" bind:open={kernel} ontoggle={() => kernel && modules.data === null && (void sysctl.load(), void modules.load())}>
    <summary>{t('Kernel settings and modules')}</summary>
    <div class="grid">
      <div>
        <h4>{t('Settings (sysctl)')}</h4>
        <form class="right" onsubmit={(e) => (e.preventDefault(), void sysctl.load())}><input class="ui-input" bind:value={q} aria-label={t('Search')} /><button class="ui-btn sm">{t('Search')}</button></form>
        {#if sysctl.error}<p class="problem">{sysctl.error}</p>{/if}
        <table class="t"><tbody>
          {#each (sysctl.data ?? []).slice(0, 100) as k (k.key)}
            <tr><td class="mono small">{k.key} {#if k.kept}<span class="tag">{t('kept')}</span>{/if}</td>
              <td><input class="ui-input mono" value={edits[k.key] ?? k.value} oninput={(e) => (edits[k.key] = e.currentTarget.value)} aria-label={k.key} /></td>
              <td>{#if k.key in edits && edits[k.key] !== k.value}<button class="ui-btn sm primary" onclick={() => setKey(k.key)}>{t('Save')}</button>{/if}</td></tr>
          {/each}
        </tbody></table>
      </div>
      <div>
        <h4>{t('Modules')}</h4>
        <form class="right" onsubmit={(e) => (e.preventDefault(), void setModule(module.trim(), true))}><input class="ui-input" bind:value={module} placeholder="br_netfilter" aria-label={t('Module')} /><button class="ui-btn sm" disabled={!module.trim()}>{t('Load')}</button></form>
        {#if modules.error}<p class="problem">{modules.error}</p>{/if}
        <div class="scroll"><table class="t"><tbody>
          {#each modules.data ?? [] as m (m.name)}
            <tr><td class="mono small">{m.name} {#if m.kept}<span class="tag">{t('kept')}</span>{/if}</td><td class="small muted">{list(m.usedBy).join(', ')}</td>
              <td class="right-cell">{#if !list(m.usedBy).length}<ConfirmButton label={t('Unload')} confirm={t('Unload {name}', { name: m.name })} run={() => setModule(m.name, false)} />{/if}</td></tr>
          {/each}
        </tbody></table></div>
      </div>
    </div>
  </details>
{/if}

<Dialog open={!!form} title={t('General settings')} onclose={() => (form = null)}>
  {#if form}
    <div class="deck-form">
      <label class="ui-field"><span class="label">{t('Host name')}</span><input class="ui-input" bind:value={form.hostname} /></label>
      <label class="ui-field"><span class="label">{t('Time zone')}</span><input class="ui-input" list="zones" bind:value={form.timezone} /></label>
      <datalist id="zones">{#each list(zones.data?.zones) as z (z)}<option value={z}></option>{/each}</datalist>
      <label class="ui-field"><span class="label">{t('Language')}</span><select class="ui-input" bind:value={form.locale}>{#each [...new Set([form.locale, ...list(zones.data?.locales)])] as l (l)}<option>{l}</option>{/each}</select></label>
      <label><input type="checkbox" bind:checked={form.ntp} /> {t('Set the clock over the network')}</label>
    </div>
  {/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (form = null)}>{t('Cancel')}</button><button class="ui-btn primary" onclick={save}>{t('Save')}</button>{/snippet}
</Dialog>
<Dialog open={!!asked} title={t('Machines run here')} onclose={() => (asked = null)}>
  <p>{asked?.why}</p>
  {#snippet footer()}<button class="ui-btn" onclick={() => (asked = null)}>{t('Cancel')}</button><button class="ui-btn danger" onclick={() => power(asked!.action, true)}>{t('Do it anyway')}</button>{/snippet}
</Dialog>

<style>
  .warnbox { border-left: 4px solid var(--warn); }
  .scroll { max-height: 420px; overflow: auto; }
  summary { cursor: pointer; font-weight: 600; }
</style>
