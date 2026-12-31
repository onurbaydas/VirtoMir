<script lang="ts">
  // Adds a public cloud account of this host, or changes one. The secret stays on the host.
  import { errorText } from '../api'
  import { SECRET } from '../archives'
  import { t } from '../i18n.svelte'
  import { type Cloud, type CloudKind, CLOUD_NAMES, imports } from '../imports'

  /** kinds: what can be chosen; was: the account to change; copying: machines are copied with it. */
  let { kinds, was, have, copying = false, onsaved, oncancel }: { kinds: CloudKind[]; was?: Cloud; have: Cloud[]; copying?: boolean; onsaved: (all: Cloud[], name: string) => void; oncancel?: () => void } = $props()

  const DOCS = 'https://github.com/onurbaydas/VirtoMir/blob/main/docs/clouds.md'
  const fresh = (k: CloudKind, name = ''): Cloud => ({ name: name || (have.some((x) => x.name === CLOUD_NAMES[k]) ? '' : CLOUD_NAMES[k]), kind: k, region: '', secret: '' })
  // svelte-ignore state_referenced_locally
  let draft = $state<Cloud>(was ? { ...was } : fresh(kinds[0]))
  let busy = $state(false)
  let error = $state('')

  type Key = 'region' | 'id' | 'tenant' | 'project' | 'group' | 'bucket' | 'fingerprint'
  interface Field {
    key: Key
    label: string
    example?: string
    optional?: boolean
  }
  const bucket = $derived<Field>({ key: 'bucket', label: t('Bucket the files pass through'), example: 'virtomir-transfer', optional: !copying })
  const fields = $derived<Record<CloudKind, Field[]>>({
    aws: [{ key: 'region', label: t('Region'), example: 'eu-central-1' }, { key: 'id', label: t('Access key ID'), example: 'AKIA…' }],
    azure: [
      { key: 'region', label: t('Region'), example: 'westeurope' }, { key: 'tenant', label: t('Directory (tenant) ID') }, { key: 'id', label: t('Application (client) ID') },
      { key: 'project', label: t('Subscription ID') }, { key: 'group', label: t('Resource group for new machines and disks'), example: 'virtomir' },
    ],
    gcp: [bucket],
    oci: [
      { key: 'region', label: t('Region'), example: 'eu-frankfurt-1' }, { key: 'tenant', label: t('Tenancy OCID'), example: 'ocid1.tenancy.oc1..' }, { key: 'id', label: t('User OCID'), example: 'ocid1.user.oc1..' },
      { key: 'fingerprint', label: t('Fingerprint of the API key'), example: '12:34:…' }, { key: 'project', label: t('Compartment OCID'), example: 'ocid1.compartment.oc1..' }, bucket,
    ],
    hetzner: [],
    digitalocean: [],
    vultr: [],
    linode: [],
    scaleway: [{ key: 'project', label: t('Project ID') }],
  })
  const secretLabel = $derived(({ aws: t('Secret access key'), azure: t('Client secret'), gcp: t('Service account key (JSON)'), oci: t('Private API key (PEM)'), scaleway: t('Secret key') } as Partial<Record<CloudKind, string>>)[draft.kind] ?? t('API token'))
  /** Where the cloud hands them out. */
  const WHERE: Partial<Record<CloudKind, string>> = {
    hetzner: 'https://console.hetzner.com/', digitalocean: 'https://cloud.digitalocean.com/account/api/tokens', vultr: 'https://my.vultr.com/settings/#settingsapi', linode: 'https://cloud.linode.com/profile/tokens', scaleway: 'https://console.scaleway.com/iam/api-keys',
  }
  const isFile = $derived(draft.kind === 'gcp' || draft.kind === 'oci')
  let missing = $derived([!draft.name.trim() && t('Name here'), ...fields[draft.kind].map((f) => !f.optional && !draft[f.key]?.trim() && f.label), !draft.secret.trim() && secretLabel].filter(Boolean))
  let problem = $derived(missing.length ? t('Still missing: {what}', { what: missing.join(', ') }) : '')

  async function save() {
    if (problem || busy) return
    busy = true
    error = ''
    try {
      const c: Cloud = { name: draft.name.trim(), kind: draft.kind, region: draft.region, secret: draft.secret }
      for (const f of fields[draft.kind]) c[f.key] = draft[f.key]?.trim() ?? ''
      onsaved(await imports.saveCloud(c), c.name)
    } catch (e) {
      error = errorText(e)
    } finally {
      busy = false
    }
  }
</script>

<!-- Not a form element: it is used inside other forms. -->
<div class="deck-form">
  {#if kinds.length > 1 && !was}
    <label class="ui-field"><span class="label">{t('Cloud')}</span>
      <select class="ui-input" value={draft.kind} onchange={(e) => (draft = fresh(e.currentTarget.value as CloudKind, draft.name === CLOUD_NAMES[draft.kind] ? '' : draft.name))}>
        {#each kinds as k (k)}<option value={k}>{CLOUD_NAMES[k]}</option>{/each}
      </select></label>
  {/if}
  <label class="ui-field"><span class="label">{t('Name here')}</span><input class="ui-input" bind:value={draft.name} disabled={!!was} /></label>
  {#each fields[draft.kind] as f (f.key)}
    <label class="ui-field"><span class="label">{f.label}{#if f.optional} <span class="muted">{t('(optional)')}</span>{/if}</span><input class="ui-input mono" bind:value={draft[f.key]} placeholder={f.example} autocapitalize="off" autocomplete="off" spellcheck="false" />
      {#if f.key === 'bucket' && f.optional}<span class="hint">{t('Only for copying machines between here and there.')}</span>{/if}</label>
  {/each}
  <label class="ui-field"><span class="label">{secretLabel}</span>
    {#if isFile && draft.secret !== SECRET}
      <textarea class="ui-input mono" rows="4" bind:value={draft.secret} autocomplete="off" spellcheck="false"></textarea>
      <input type="file" aria-label={secretLabel} onchange={async (e) => (draft.secret = (await e.currentTarget.files?.[0]?.text()) ?? draft.secret)} />
    {:else}
      <input class="ui-input mono" type="password" bind:value={draft.secret} onfocus={() => draft.secret === SECRET && (draft.secret = '')} autocomplete="off" />
    {/if}
    <span class="hint">{t('It is kept encrypted on this host only.')} <a href={DOCS} target="_blank" rel="noopener">{t('Which rights it needs')}</a>{#if WHERE[draft.kind]} · <a href={WHERE[draft.kind]} target="_blank" rel="noopener">{t('Make one there')}</a>{/if}</span></label>
  {#if problem}<p class="hint">{problem}</p>{/if}
  {#if error}<div class="ui-error-box">{error}</div>{/if}
  <div class="row">
    <button type="button" class="ui-btn primary" disabled={busy || !!problem} title={problem} onclick={save}>{busy ? t('Signing in…') : t('Save and sign in')}</button>
    {#if oncancel}<button type="button" class="ui-btn ghost" onclick={oncancel}>{t('Cancel')}</button>{/if}
  </div>
</div>

<style>
  .row {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
  }
</style>
