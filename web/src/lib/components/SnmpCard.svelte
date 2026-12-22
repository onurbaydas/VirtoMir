<script lang="ts">
  // SNMP: network monitoring (LibreNMS, PRTG, SolarWinds…) reads this host through its snmpd.
  import Radar from '@lucide/svelte/icons/radar'
  import { api, errorText, type SNMPSettings } from '../api'
  import { t } from '../i18n.svelte'
  import { toasts } from '../toast.svelte'
  import InstallFeature from './InstallFeature.svelte'

  let v = $state<SNMPSettings | null>(null)
  let error = $state('')
  let saving = $state(false)
  let missing = $derived(v?.enabled && v.community.trim() && !/^[0-9a-fA-F.:]+(\/\d+)?$/.test(v.from.trim()))

  const load = () =>
    api
      .snmp()
      .then((r) => (v = r))
      .catch((e) => (error = errorText(e)))
  $effect(() => {
    void load()
  })

  async function save() {
    if (!v) return
    saving = true
    error = ''
    try {
      v = await api.saveSNMP({ enabled: v.enabled, community: v.community.trim(), from: v.from.trim() })
      toasts.push({ kind: 'info', title: v.enabled ? t('SNMP is on') : t('SNMP is off') })
    } catch (e) {
      error = errorText(e)
    } finally {
      saving = false
    }
  }
</script>

<section class="ui-panel card">
  <h2><Radar size={16} /> {t('SNMP')}</h2>
  <p class="hint">{t('For monitoring that polls SNMP, like LibreNMS, PRTG or SolarWinds: the host, its machines, storage pools and cluster members. Alerts go out as traps from the Alerts page.')}</p>
  {#if v}
    {#if !v.installed}
      <InstallFeature feature="snmp" missing={t('SNMP needs snmpd, the usual agent of Linux.')} everywhere={false} oninstalled={load} />
    {:else}
      <form onsubmit={(e) => (e.preventDefault(), save())}>
        <label class="ui-switch"><input type="checkbox" bind:checked={v.enabled} /> <span>{t('Answer SNMP')}</span></label>
        {#if v.enabled}
          <label class="ui-field">
            <span class="label">{t('Community')}</span>
            <input class="ui-input mono" bind:value={v.community} autocomplete="off" />
            <span class="hint">{t('Works like a password, but travels unencrypted. Empty: only the access rules snmpd has already.')}</span>
          </label>
          {#if v.community.trim()}
            <label class="ui-field">
              <span class="label">{t('Who may ask')}</span>
              <input class="ui-input mono" bind:value={v.from} placeholder="10.0.0.5" />
              {#if missing}<span class="hint">{t('The address or network of your monitoring server, like 10.0.0.0/24.')}</span>{/if}
            </label>
          {/if}
        {/if}
        <button class="ui-btn primary sm" disabled={saving || !!missing}>{saving ? t('Saving…') : t('Save')}</button>
      </form>
      {#if v.enabled}
        {#if v.connected}
          <p class="hint">{t('Working. VirtoMir\'s values are below {oid}; the MIB file is in contrib/snmp.', { oid: v.root })}{#if v.listen}&nbsp;{t('Ask {address}, UDP port 161.', { address: v.listen })}{/if}</p>
        {:else if v.error}<div class="ui-error-box">{v.error}</div>{/if}
      {/if}
    {/if}
  {/if}
  {#if error}<div class="ui-error-box">{error}</div>{/if}
</section>

<style>
  .card {
    padding: 16px 18px;
    margin-bottom: 16px;
  }
  h2 {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0 0 4px;
    font-size: 15px;
    font-weight: 600;
  }
  .hint {
    margin: 0 0 12px;
    color: var(--text-3);
    font-size: 13px;
    overflow-wrap: anywhere;
  }
  form {
    display: grid;
    gap: 12px;
    justify-items: start;
    max-width: 560px;
    margin-bottom: 12px;
  }
  .ui-field {
    width: 100%;
  }
  form .hint {
    margin: 0;
  }
</style>
