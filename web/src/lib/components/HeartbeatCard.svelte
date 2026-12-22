<script lang="ts">
  import { t } from '../i18n.svelte'
  // Heartbeat: an outside uptime service hears from this host every minute, so it notices
  // when the host is dead even if nothing can reach it from there.
  import HeartPulse from '@lucide/svelte/icons/heart-pulse'
  import { api, errorText, type Heartbeat } from '../api'
  import { ago } from '../format'
  import { toasts } from '../toast.svelte'

  let h = $state<Heartbeat | null>(null)
  let error = $state('')
  let saving = $state(false)
  let missing = $derived(h?.enabled && !/^https?:\/\/[^/]+/.test(h.url.trim()))

  $effect(() => {
    api
      .heartbeat()
      .then((r) => (h = r))
      .catch((e) => (error = errorText(e)))
  })

  async function save() {
    if (!h) return
    saving = true
    error = ''
    try {
      h = await api.saveHeartbeat({ enabled: h.enabled, url: h.url.trim() })
      toasts.push({ kind: 'info', title: h.enabled ? t('Heartbeat on: the first ping arrived') : t('Heartbeat off') })
    } catch (e) {
      error = errorText(e)
    } finally {
      saving = false
    }
  }
</script>

<section class="ui-panel card">
  <h2><HeartPulse size={16} /> {t('Heartbeat')}</h2>
  <p class="hint">
    {t('This host tells an uptime service every minute that it works. When the pings stop, the service alerts you, even if the whole host is dead. Works with Healthchecks.io, Better Stack and Uptime Kuma (push monitor).')}
  </p>
  {#if h}
    <form onsubmit={(e) => (e.preventDefault(), save())}>
      <label class="ui-switch"><input type="checkbox" bind:checked={h.enabled} /> <span>{t('Send a heartbeat')}</span></label>
      <label class="ui-field">
        <span class="label">{t('Ping address')}</span>
        <input class="ui-input mono" bind:value={h.url} placeholder="https://hc-ping.com/…" />
        {#if missing}<span class="hint">{t('Copy it from the check in your uptime service.')}</span>{/if}
      </label>
      {#if h.lastError}<div class="ui-error-box">{h.lastError}</div>
      {:else if h.enabled && h.lastPing}<p class="hint">{t('Last ping: {ago}', { ago: ago(Date.now() - Date.parse(h.lastPing)) })}</p>{/if}
      <button class="ui-btn primary sm" disabled={saving || missing}>{saving ? t('Saving…') : t('Save')}</button>
    </form>
  {/if}
  {#if error}<div class="ui-error-box">{error}</div>{/if}
  <p class="hint">{t('To check from outside instead, ask {url}: it answers 200 when this host is ready and needs no sign-in.', { url: `${location.origin}/readyz` })}</p>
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
