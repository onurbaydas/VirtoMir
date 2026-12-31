<script lang="ts">
  import { t } from '../../i18n.svelte'
  import { list } from '../../reply'
  import { router } from '../../router.svelte'
  import { Ask, type Srv } from '../../servers.svelte'
  import ConfirmButton from '../ConfirmButton.svelte'
  import Dialog from '../Dialog.svelte'
  import Wait from './Wait.svelte'
  interface Rule { id?: string; allow: boolean; port?: string; proto?: string; service?: string; source?: string; text?: string }
  interface Firewall { tool: string; active: boolean; default?: string; zone?: string; rules: Rule[]; raw: string; ssh: number }
  let { s }: { s: Srv } = $props()
  const fw = new Ask(() => s.get<Firewall>('/firewall'))
  $effect(() => void fw.load())
  const NONE: Rule = { allow: true }
  const change = async (action: string, rule: Rule = NONE) => (await s.risky(() => s.post('/firewall', { action, rule }))) && ((f = null), void fw.load())
  let f = $state<{ allow: boolean; port: string; proto: string; source: string } | null>(null)
</script>

<Wait ask={fw}>
  {#snippet children(d)}
    <section class="ui-panel card">
      <div class="card-head"><h3>{t('Firewall')} {#if d.tool}<span class="tag">{d.tool}</span>{/if} <span class="pill {d.active ? '' : 'off'}">{d.active ? t('on') : t('off')}</span></h3>
        <div class="right">
          {#if d.tool === 'firewalld' || d.tool === 'ufw'}
            {#if d.active}<button class="ui-btn sm primary" onclick={() => (f = { allow: true, port: '', proto: 'tcp', source: '' })}>{t('New rule')}</button><ConfirmButton label={t('Turn off')} confirm={t('Let everything in')} run={() => change('off')} />{:else}<ConfirmButton label={t('Turn on')} confirm={t('Only SSH (port {port}) and the rules get in', { port: d.ssh })} run={() => change('on')} />{/if}
          {:else if d.tool === 'nftables'}<a class="ui-btn sm" href={s.href('files/etc/nftables.conf')} onclick={router.link}>{t('Edit its rules')}</a>{/if}
        </div></div>
      {#if !d.tool}<p>{t('This server has no firewall tool.')} <a href={s.href('software')} onclick={router.link}>{t('Install a firewall')}</a></p>
      {:else}
        <p class="small muted">{d.default ? (d.default === 'allow' || d.default === 'accept' ? t('What no rule names gets in') : t('What no rule names stays out')) : ''} {d.zone ? t('Zone {name}', { name: d.zone }) : ''}</p>
        <table class="t"><tbody>
          {#each list(d.rules) as r, i (i)}
            <tr><td><span class="pill {r.allow ? '' : 'drop'}">{r.allow ? t('let in') : t('keep out')}</span></td><td class="mono">{r.port ? `${r.port}/${r.proto || t('any')}` : (r.service ?? r.text ?? t('everything'))}</td><td class="mono small">{r.source || t('from everywhere')}</td>
              <td class="right-cell"><ConfirmButton label={t('Delete')} confirm={t('Delete this rule')} run={() => change('delete', r)} /></td></tr>
          {:else}<tr><td class="muted">{t('No rules yet')}</td></tr>{/each}
        </tbody></table>
      {/if}
    </section>
    {#if d.raw}<details class="ui-panel card"><summary>{t('All rules as the kernel has them')}</summary><pre class="code">{d.raw}</pre></details>{/if}
  {/snippet}
</Wait>
<Dialog open={!!f} title={t('New rule')} onclose={() => (f = null)}>
  {#if f}<div class="deck-form">
    <label class="ui-field"><span class="label">{t('What')}</span><select class="ui-input" bind:value={f.allow}><option value={true}>{t('let in')}</option><option value={false}>{t('keep out')}</option></select></label>
    <label class="ui-field"><span class="label">{t('Port (80, or 8000-8010; empty: all)')}</span><input class="ui-input mono" bind:value={f.port} /></label>
    <label class="ui-field"><span class="label">{t('Protocol')}</span><select class="ui-input" bind:value={f.proto}><option value="tcp">TCP</option><option value="udp">UDP</option></select></label>
    <label class="ui-field"><span class="label">{t('From (an address or network; empty: everybody)')}</span><input class="ui-input mono" bind:value={f.source} placeholder="192.168.1.0/24" /></label>
    <p class="hint">{t('The change is undone by itself after 90 seconds unless you confirm that the server still answers.')}</p>
  </div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (f = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!f?.port.trim() && !f?.source.trim()} onclick={() => change('add', { allow: f!.allow, port: f!.port.trim(), proto: f!.port.trim() ? f!.proto : '', source: f!.source.trim() })}>{t('Add')}</button>{/snippet}
</Dialog>
