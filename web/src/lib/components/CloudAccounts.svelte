<script lang="ts">
  // Picks a public cloud account of this host, or adds one. The secret stays on the host.
  import { errorText } from '../api'
  import { SECRET } from '../archives'
  import { t } from '../i18n.svelte'
  import { type Cloud, type CloudKind, CLOUD_NAMES, imports } from '../imports'
  import ConfirmButton from './ConfirmButton.svelte'

  /** kind: only accounts of this cloud. */
  let { kind, account = $bindable('') }: { kind?: CloudKind; account?: string } = $props()

  const DOCS = 'https://github.com/onurbaydas/VirtoMir/blob/main/docs/clouds.md'
  let all = $state<Cloud[] | null>(null)
  let clouds = $derived((all ?? []).filter((c) => !kind || c.kind === kind))
  let editing = $state(false)
  let busy = $state(false)
  let error = $state('')
  let draft = $state<Cloud>({ name: '', kind: 'aws', region: '', secret: '' })
  let current = $derived(clouds.find((c) => c.name === account))

  function show(list: Cloud[], want = account) {
    all = list
    account = (clouds.find((c) => c.name === want) ?? clouds[0])?.name ?? ''
    if (!clouds.length) edit()
  }
  $effect(() => {
    imports.clouds().then((c) => show(c)).catch((e) => (error = errorText(e)))
  })
  function edit(c?: Cloud) {
    const k = c?.kind ?? kind ?? 'aws'
    draft = c ? { ...c } : { name: all?.some((x) => x.name === CLOUD_NAMES[k]) ? '' : CLOUD_NAMES[k], kind: k, region: '', secret: '' }
    error = ''
    editing = true
  }

  type Key = 'region' | 'id' | 'tenant' | 'project' | 'group' | 'bucket' | 'fingerprint'
  interface Field {
    key: Key
    label: string
    example?: string
  }
  const fields = $derived<Record<CloudKind, Field[]>>({
    aws: [{ key: 'region', label: t('Region'), example: 'eu-central-1' }, { key: 'id', label: t('Access key ID'), example: 'AKIA…' }],
    azure: [
      { key: 'region', label: t('Region'), example: 'westeurope' }, { key: 'tenant', label: t('Directory (tenant) ID') }, { key: 'id', label: t('Application (client) ID') },
      { key: 'project', label: t('Subscription ID') }, { key: 'group', label: t('Resource group for new disks'), example: 'virtomir' },
    ],
    gcp: [{ key: 'bucket', label: t('Bucket the files pass through'), example: 'virtomir-transfer' }],
    oci: [
      { key: 'region', label: t('Region'), example: 'eu-frankfurt-1' }, { key: 'tenant', label: t('Tenancy OCID'), example: 'ocid1.tenancy.oc1..' }, { key: 'id', label: t('User OCID'), example: 'ocid1.user.oc1..' },
      { key: 'fingerprint', label: t('Fingerprint of the API key'), example: '12:34:…' }, { key: 'project', label: t('Compartment OCID'), example: 'ocid1.compartment.oc1..' }, { key: 'bucket', label: t('Bucket the files pass through'), example: 'virtomir-transfer' },
    ],
  })
  const secretLabel = $derived({ aws: t('Secret access key'), azure: t('Client secret'), gcp: t('Service account key (JSON)'), oci: t('Private API key (PEM)') }[draft.kind])
  const isFile = $derived(draft.kind === 'gcp' || draft.kind === 'oci')
  let problem = $derived(!draft.name.trim() || !draft.secret.trim() || fields[draft.kind].some((f) => !draft[f.key]?.trim()) ? t('Fill in every field.') : '')

  async function run(fn: () => Promise<void>) {
    busy = true
    error = ''
    try {
      await fn()
    } catch (e) {
      error = errorText(e)
    } finally {
      busy = false
    }
  }
  const save = () =>
    run(async () => {
      const c: Cloud = { name: draft.name.trim(), kind: draft.kind, region: draft.region, secret: draft.secret }
      for (const f of fields[draft.kind]) c[f.key] = draft[f.key]?.trim() ?? ''
      const list = await imports.saveCloud(c)
      editing = false
      show(list, c.name)
    })
  const forget = () =>
    run(async () => {
      await imports.removeCloud(account)
      show((all ?? []).filter((c) => c.name !== account), '')
    })
</script>

{#if editing}
  <div class="form">
    {#if !kind}
      <label class="ui-field"><span class="label">{t('Cloud')}</span>
        <select class="ui-input" value={draft.kind} onchange={(e) => { const k = e.currentTarget.value as CloudKind; const old = CLOUD_NAMES[draft.kind]; draft = { name: draft.name === old || !draft.name ? CLOUD_NAMES[k] : draft.name, kind: k, region: '', secret: '' } }}>
          {#each Object.entries(CLOUD_NAMES) as [k, n] (k)}<option value={k}>{n}</option>{/each}
        </select></label>
    {/if}
    <label class="ui-field"><span class="label">{t('Name here')}</span><input class="ui-input" bind:value={draft.name} /></label>
    {#each fields[draft.kind] as f (f.key)}
      <label class="ui-field"><span class="label">{f.label}</span><input class="ui-input mono" bind:value={draft[f.key]} placeholder={f.example} autocapitalize="off" autocomplete="off" spellcheck="false" /></label>
    {/each}
    <label class="ui-field"><span class="label">{secretLabel}</span>
      {#if isFile && draft.secret !== SECRET}
        <textarea class="ui-input mono" rows="4" bind:value={draft.secret} autocomplete="off" spellcheck="false"></textarea>
        <input type="file" aria-label={secretLabel} onchange={async (e) => (draft.secret = (await e.currentTarget.files?.[0]?.text()) ?? draft.secret)} />
      {:else}
        <input class="ui-input mono" type="password" bind:value={draft.secret} onfocus={() => draft.secret === SECRET && (draft.secret = '')} autocomplete="off" />
      {/if}
      <span class="hint">{t('It is kept encrypted on this host only.')} <a href={DOCS} target="_blank" rel="noopener">{t('Which rights it needs')}</a></span></label>
    <div class="row">
      <button type="button" class="ui-btn" disabled={busy || !!problem} title={problem} onclick={save}>{busy ? t('Signing in…') : t('Save and sign in')}</button>
      {#if clouds.length}<button type="button" class="ui-btn ghost" onclick={() => ((editing = false), (error = ''))}>{t('Cancel')}</button>{/if}
    </div>
  </div>
{:else if all}
  <div class="row pick">
    <label class="ui-field"><span class="label">{t('Account')}</span>
      <select class="ui-input" bind:value={account}>
        {#each clouds as c (c.name)}<option value={c.name}>{c.name}{kind ? '' : ` · ${CLOUD_NAMES[c.kind]}`}{c.region ? ` · ${c.region}` : ''}</option>{/each}
      </select></label>
    <button type="button" class="ui-btn" disabled={busy} onclick={() => edit(current)}>{t('Edit')}</button>
    <button type="button" class="ui-btn" disabled={busy} onclick={() => edit()}>{t('Add another')}</button>
    {#if account}<ConfirmButton label={t('Forget')} confirm={t('Forget {name}?', { name: account })} size="md" run={forget} />{/if}
  </div>
{/if}
{#if error}<div class="ui-error-box">{error}</div>{/if}

<style>
  .form {
    display: flex;
    flex-direction: column;
    gap: 12px;
  }
  .row {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
  }
  .pick {
    align-items: flex-end;
  }
  .pick .ui-field {
    flex: 1;
    min-width: 200px;
  }
  .hint {
    font-size: 12px;
    color: var(--text-3);
  }
</style>
