<script lang="ts">
  // What the cloud lets in to one machine.
  import Trash from '@lucide/svelte/icons/trash'
  import type { CloudRule, HvDetail } from '../hypervisors'
  import { t } from '../i18n.svelte'
  import ConfirmButton from './ConfirmButton.svelte'

  let { firewall, admin, busy, onallow, onrevoke }: { firewall: NonNullable<HvDetail['firewall']>; admin: boolean; busy: boolean; onallow: (r: Omit<CloudRule, 'id'>) => Promise<boolean>; onrevoke: (id: string) => Promise<unknown> } = $props()

  const COMMON = [{ label: 'HTTPS', protocol: 'tcp', ports: '443' }, { label: 'HTTP', protocol: 'tcp', ports: '80' }, { label: 'SSH', protocol: 'tcp', ports: '22' }, { label: 'RDP', protocol: 'tcp', ports: '3389' }, { label: 'WireGuard', protocol: 'udp', ports: '51820' }, { label: 'Ping', protocol: 'icmp', ports: '' }]
  let protocol = $state('tcp')
  let ports = $state('443')
  let source = $state('')
  let problem = $derived.by(() => {
    if (protocol === 'tcp' || protocol === 'udp') {
      const [a, b = a] = ports.split('-').map((x) => Number(x.trim()))
      if (ports.trim() && !(Number.isInteger(a) && Number.isInteger(b) && a >= 1 && a <= b && b <= 65535)) return t('Ports are one number or a range like 8000-8100.')
    }
    return source.trim() && !/^[0-9a-f.:]+(\/\d{1,3})?$/i.test(source.trim()) ? t('The source is an address or a network like 203.0.113.0/24.') : ''
  })
  async function add() {
    if (problem || busy) return
    if (await onallow({ protocol, ports: protocol === 'icmp' || protocol === 'any' ? '' : ports.trim(), source: source.trim() })) source = ''
  }
  const everyone = (s: string) => s === '0.0.0.0/0' || s === '::/0'
</script>

<section class="ui-panel card">
  <h3>{t('Firewall of the cloud')}</h3>
  {#if !firewall.on}<p class="hint">{t('Nothing is blocked yet. The first rule switches a firewall on: SSH, ping and what you add stay open, everything else is closed.')}</p>{/if}
  {#if firewall.on}
    <table class="t">
      <thead><tr><th>{t('Lets in')}</th><th>{t('Ports')}</th><th>{t('From')}</th><th></th></tr></thead>
      <tbody>
        {#each firewall.rules as r (r.id)}
          <tr>
            <td>{r.protocol === 'any' ? t('everything') : r.protocol.toUpperCase()}{#if r.note}<br /><span class="small muted">{r.note}</span>{/if}</td>
            <td class="mono small">{r.ports || t('all')}</td>
            <td class="mono small">{r.source}{#if everyone(r.source)} <span class="muted">({t('everybody')})</span>{/if}</td>
            <td class="right-cell">
              {#if r.shared}<span class="small muted" title={t('Other machines use this rule too; change it in the cloud’s own console.')}>{t('shared')}</span>
              {:else if admin}<ConfirmButton label={t('Remove')} icon={Trash} disabled={busy} confirm={r.ports === '22' ? t('Close SSH; you may lock yourself out') : t('Close it')} run={async () => void (await onrevoke(r.id))} />{/if}
            </td>
          </tr>
        {:else}<tr><td colspan="4" class="muted">{t('Nothing gets in.')}</td></tr>{/each}
      </tbody>
    </table>
  {/if}
  {#if admin}
    <form class="add" onsubmit={(e) => (e.preventDefault(), void add())}>
      <div class="common">{#each COMMON as c (c.label)}<button type="button" class="ui-btn sm" onclick={() => ((protocol = c.protocol), (ports = c.ports))}>{c.label}</button>{/each}</div>
      <label class="ui-field"><span class="label">{t('Protocol')}</span><select class="ui-input" bind:value={protocol}><option value="tcp">TCP</option><option value="udp">UDP</option><option value="icmp">ICMP</option><option value="any">{t('everything')}</option></select></label>
      {#if protocol === 'tcp' || protocol === 'udp'}<label class="ui-field"><span class="label">{t('Ports')}</span><input class="ui-input mono" bind:value={ports} placeholder={t('all')} /></label>{/if}
      <label class="ui-field"><span class="label">{t('From')}</span><input class="ui-input mono" bind:value={source} placeholder={t('everybody')} autocapitalize="off" spellcheck="false" /></label>
      <button class="ui-btn" disabled={busy || !!problem} title={problem}>{busy ? t('Working…') : t('Let in')}</button>
    </form>
    {#if problem}<p class="hint">{problem}</p>{/if}
  {/if}
</section>

<style>
  .add {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-end;
    gap: 10px;
    margin-top: 12px;
  }
  .add .ui-field {
    flex: 1 1 120px;
  }
  .common {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
    width: 100%;
  }
</style>
