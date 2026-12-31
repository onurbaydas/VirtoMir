<script lang="ts">
  import { formatBytes } from '../../format'
  import { t } from '../../i18n.svelte'
  import { list } from '../../reply'
  import { Ask, type Srv } from '../../servers.svelte'
  import ConfirmButton from '../ConfirmButton.svelte'
  import Dialog from '../Dialog.svelte'
  import Wait from './Wait.svelte'
  interface Block { path: string; kind: string; sizeBytes: number; fs?: string; label?: string; model?: string; serial?: string; table?: string; rotates: boolean; readOnly: boolean; mounts: string[]; children: Block[]; freeBytes?: number }
  interface Mount { source: string; path: string; type: string; options: string; mounted: boolean; boot: boolean; totalBytes?: number; usedBytes?: number }
  interface Volume { name: string; path: string; sizeBytes: number; origin?: string; attr: string }
  interface Group { name: string; sizeBytes: number; freeBytes: number; disks: string[]; volumes: Volume[] }
  interface Raid { name: string; level: string; state: string; members: string[]; failed: string[]; health: string; sync?: string }
  interface Smart { disk: string; passed: boolean; known: boolean; celsius?: number; hours?: number; wornPercent?: number; badSectors?: number }
  interface Storage { blocks: Block[]; mounts: Mount[]; swap: Mount[]; groups: Group[]; arrays: Raid[]; smart: Smart[]; iscsi: string[]; tools: string[] }
  interface Quota { user: string; path: string; usedMiB: number; softMiB: number; hardMiB: number }
  let { s }: { s: Srv } = $props()
  const all = new Ask(() => s.get<Storage>('/storage'))
  const quotas = new Ask(async () => list((await s.get<{ quotas: Quota[] }>('/quotas')).quotas))
  $effect(() => {
    void all.load()
    void quotas.load()
  })
  const FS = ['ext4', 'xfs', 'btrfs', 'vfat', 'swap']

  type Form = { action: string; title: string; device: string; devices: string[]; path: string; fs: string; label: string; options: string; name: string; group: string; level: string; gib: number; user: string; password: string; boot: boolean; erase: boolean }
  let f = $state<Form | null>(null)
  const start = (action: string, title: string, more: Partial<Form> = {}) =>
    (f = { action, title, device: '', devices: [], path: '', fs: '', label: '', options: '', name: '', group: '', level: 'raid1', gib: 0, user: '', password: '', boot: true, erase: false, ...more })
  // Fields a form of each action has.
  const FIELDS: Record<string, string[]> = {
    format: ['fs', 'label', 'erase'], table: ['erase'], partition: ['size0'], unpartition: ['erase'], mount: ['path', 'options', 'boot'], net: ['fs-net', 'source', 'path', 'login', 'options', 'boot'],
    swapfile: ['path', 'size'], vgcreate: ['group', 'devices', 'erase'], vgextend: ['devices', 'erase'], lvcreate: ['name', 'size0', 'fs-any'], lvgrow: ['size0'], lvsnapshot: ['name', 'size'], lvremove: ['erase'],
    mdcreate: ['level', 'devices', 'erase'], mdadd: ['devices', 'erase'], mdstop: ['erase'], iscsi: ['address'],
  }
  const has = (x: string) => FIELDS[f?.action ?? '']?.includes(x) ?? false
  const body = (x: Partial<Form>) => ({ action: x.action === 'net' ? 'mount' : x.action, device: x.device, devices: x.devices, path: x.path, fs: x.fs, label: x.label, options: x.options, name: x.name, group: x.group, level: has('level') ? x.level : '', sizeMiB: Math.round((x.gib ?? 0) * 1024), user: x.user, password: x.password, boot: x.boot, erase: x.erase })
  const work = (x: Partial<Form>, done = t('Done')) => s.job('/storage', body(x), done, () => void all.load())
  const send = async () => (await work(f!)) && (f = null)
  const LEAST: Record<string, number> = { raid0: 2, raid1: 2, raid5: 3, raid6: 4, raid10: 4 }
  // What is still missing, said next to the button.
  let missing = $derived.by(() => {
    if (!f) return ''
    if (has('path') && !f.path.startsWith('/')) return t('Give a folder, like /data')
    if (has('source') && !f.device.trim()) return t('Give the share')
    if (has('address') && !f.name.trim()) return t('Give the address')
    if (has('group') && !f.group.trim()) return t('Give a name')
    if (has('name') && !f.name.trim()) return t('Give a name')
    if (has('devices') && f.devices.length < (has('level') ? LEAST[f.level] : 1)) return t('Choose {n} disks or more', { n: has('level') ? LEAST[f.level] : 1 })
    if (has('size') && !(f.gib > 0)) return t('Give a size')
    if (has('erase') && !f.erase) return t('Confirm that the data goes')
    return ''
  })
  const flat = (l: Block[]): Block[] => l.flatMap((b) => [b, ...flat(list(b.children))])
  const SYSTEM = ['/', '/boot', '/boot/efi', '/usr', '/var', '/etc']
  let free = $derived(flat(list(all.data?.blocks)).filter((b) => (b.kind === 'disk' || b.kind === 'part') && !list(b.mounts).length && !list(b.children).length && !b.readOnly && b.sizeBytes > 1 << 20))
  let smart = $derived(new Map(list(all.data?.smart).map((x) => [x.disk, x])))
  let q = $state<Quota | null>(null)
</script>

{#snippet block(b: Block, depth: number)}
  {@const sm = smart.get(b.path)}
  {@const idle = !list(b.mounts).length && !list(b.children).length && !b.readOnly}
  <tr>
    <td style:padding-left="{8 + depth * 20}px"><strong class="mono">{b.path.replace('/dev/', '')}</strong> <span class="small muted">{b.kind === 'disk' ? [b.model, b.rotates ? t('hard disk') : 'SSD'].filter(Boolean).join(' · ') : b.kind}</span>
      {#if sm?.known}<br /><span class="small {sm.passed ? 'muted' : 'err'}">{sm.passed ? t('Healthy') : t('This disk is failing')}{sm.celsius ? ` · ${sm.celsius} °C` : ''}{sm.hours ? ' · ' + t('{n} h on', { n: sm.hours }) : ''}{sm.wornPercent ? ' · ' + t('{n}% worn', { n: sm.wornPercent }) : ''}{sm.badSectors ? ' · ' + t('{n} bad sectors', { n: sm.badSectors }) : ''}</span>{/if}</td>
    <td class="mono small">{formatBytes(b.sizeBytes)}{#if b.freeBytes}<br /><span class="muted">{t('{size} free', { size: formatBytes(b.freeBytes) })}</span>{/if}</td>
    <td class="small">{b.fs ?? ''} {b.label ?? ''}</td><td class="small mono">{list(b.mounts).join(', ')}</td>
    <td class="right-cell">
      {#if b.kind === 'disk' && !b.readOnly && (b.freeBytes || (idle && !b.fs))}<button class="ui-btn sm" onclick={() => start('partition', t('New partition on {name}', { name: b.path }), { device: b.path })}>{t('New partition')}</button>{/if}
      {#if idle && b.kind !== 'rom'}
        {#if b.fs === 'swap'}<button class="ui-btn sm" onclick={() => work({ action: 'swapon', device: b.path })}>{t('Use as swap')}</button>
        {:else if b.fs && !b.fs.includes('_') && b.fs !== 'LVM2_member'}<button class="ui-btn sm" onclick={() => start('mount', t('Mount {name}', { name: b.path }), { device: b.path })}>{t('Mount')}</button>{/if}
        <button class="ui-btn sm" onclick={() => start('format', t('Format {name}', { name: b.path }), { device: b.path, fs: 'ext4' })}>{t('Format')}</button>
        {#if b.kind === 'disk' && b.fs}<button class="ui-btn sm" onclick={() => start('table', t('Empty {name}', { name: b.path }), { device: b.path })}>{t('Empty')}</button>{/if}
        {#if b.kind === 'part'}<button class="ui-btn sm" onclick={() => start('unpartition', t('Delete the partition {name}', { name: b.path }), { device: b.path })}>{t('Delete')}</button>{/if}
      {/if}
      {#if b.kind === 'part' && b.fs}<ConfirmButton label={t('Grow')} confirm={t('Take all free room behind it')} run={() => work({ action: 'grow', device: b.path })} />{/if}
      {#if b.kind === 'disk' && list(all.data?.tools).includes('smartctl') && sm?.known}<button class="ui-btn sm" onclick={() => work({ action: 'smarttest', device: b.path }, t('The self-test runs in the disk'))}>{t('Self-test')}</button>{/if}
    </td>
  </tr>
  {#each list(b.children) as c (c.path)}{@render block(c, depth + 1)}{/each}
{/snippet}

<Wait ask={all}>
  {#snippet children(d)}
    <section class="ui-panel card">
      <h3>{t('Disks and partitions')}</h3>
      {#if !list(d.tools).includes('lsblk')}<p>{t('This server has no lsblk, the program that lists disks.')} <button class="ui-btn sm" onclick={() => s.job('/packages/install', { names: ['lsblk'] }, t('Done'), () => void all.load())}>{t('Install')}</button></p>{/if}
      <table class="t"><thead><tr><th>{t('Device')}</th><th>{t('Size')}</th><th>{t('File system')}</th><th>{t('Mounted on')}</th><th></th></tr></thead><tbody>{#each list(d.blocks) as b (b.path)}{@render block(b, 0)}{/each}</tbody></table>
    </section>
    <section class="ui-panel card">
      <div class="card-head"><h3>{t('Mounted folders')}</h3><button class="ui-btn sm" onclick={() => start('net', t('Mount a network folder'), { fs: 'nfs' })}>{t('Mount a network folder')}</button></div>
      <table class="t"><tbody>
        {#each list(d.mounts) as m (m.path + m.source)}
          <tr><td><strong class="mono">{m.path}</strong><br /><span class="small muted mono">{m.source} · {m.type}</span></td>
            <td class="small">{#if m.totalBytes}<div class="meter" title={`${formatBytes(m.usedBytes ?? 0)} / ${formatBytes(m.totalBytes)}`}><span style:width="{(100 * (m.usedBytes ?? 0)) / m.totalBytes}%"></span></div>{formatBytes(m.usedBytes ?? 0)} / {formatBytes(m.totalBytes)}{/if}</td>
            <td>{#if !m.mounted}<span class="pill off">{t('not mounted')}</span>{/if}{#if m.boot}<span class="tag">{t('at boot')}</span>{/if}</td>
            <td class="right-cell">{#if !SYSTEM.includes(m.path)}<ConfirmButton label={t('Unmount')} confirm={t('Unmount and take it out of fstab')} run={() => work({ action: 'unmount', path: m.path, boot: false })} />{/if}</td></tr>
        {/each}
      </tbody></table>
    </section>
    <section class="ui-panel card">
      <div class="card-head"><h3>{t('Swap')}</h3><button class="ui-btn sm" onclick={() => start('swapfile', t('New swap file'), { path: '/swapfile', gib: 2 })}>{t('New swap file')}</button></div>
      <table class="t"><tbody>{#each list(d.swap) as m (m.source)}<tr><td class="mono">{m.source}</td><td class="small">{formatBytes(m.usedBytes ?? 0)} / {formatBytes(m.totalBytes ?? 0)}</td><td class="right-cell"><ConfirmButton label={t('Remove')} confirm={t('Stop using it, now and at boot')} run={() => work({ action: 'swapoff', device: m.source })} /></td></tr>{:else}<tr><td class="muted">{t('No swap')}</td></tr>{/each}</tbody></table>
    </section>
    {#if list(d.tools).includes('lvm')}
      <section class="ui-panel card">
        <div class="card-head"><h3>{t('Volume groups (LVM)')}</h3><button class="ui-btn sm" disabled={!free.length} title={free.length ? '' : t('No disk is free')} onclick={() => start('vgcreate', t('New volume group'))}>{t('New volume group')}</button></div>
        {#each list(d.groups) as g (g.name)}
          <div class="bar"><p><strong>{g.name}</strong> <span class="small muted">{t('{free} free of {size}', { free: formatBytes(g.freeBytes), size: formatBytes(g.sizeBytes) })} · {list(g.disks).join(', ')}</span></p>
            <div class="right"><button class="ui-btn sm" disabled={!g.freeBytes} onclick={() => start('lvcreate', t('New volume in {name}', { name: g.name }), { group: g.name, fs: 'ext4' })}>{t('New volume')}</button><button class="ui-btn sm" disabled={!free.length} onclick={() => start('vgextend', t('Add a disk to {name}', { name: g.name }), { group: g.name })}>{t('Add a disk')}</button>
              {#if !list(g.volumes).length}<ConfirmButton label={t('Delete')} confirm={t('Delete {name}', { name: g.name })} run={() => work({ action: 'vgremove', group: g.name })} />{/if}</div></div>
          <table class="t"><tbody>{#each list(g.volumes) as v (v.path)}<tr><td><strong>{v.name}</strong>{#if v.origin} <span class="tag">{t('snapshot of {name}', { name: v.origin })}</span>{/if}</td><td class="mono small">{formatBytes(v.sizeBytes)}</td>
            <td class="right-cell">{#if v.origin}<ConfirmButton label={t('Go back to it')} confirm={t('{name} becomes as it was', { name: v.origin })} run={() => work({ action: 'lvrevert', device: v.path })} />{:else}<button class="ui-btn sm" disabled={!g.freeBytes} onclick={() => start('lvgrow', t('Grow {name}', { name: v.name }), { device: v.path })}>{t('Grow')}</button><button class="ui-btn sm" disabled={!g.freeBytes} onclick={() => start('lvsnapshot', t('Snapshot of {name}', { name: v.name }), { device: v.path, name: v.name + '-snap', gib: 1 })}>{t('Snapshot')}</button>{/if}
              <button class="ui-btn sm" onclick={() => start('lvremove', t('Delete {name}', { name: v.name }), { device: v.path })}>{t('Delete')}</button></td></tr>{/each}</tbody></table>
        {/each}
      </section>
    {/if}
    {#if list(d.tools).includes('mdadm') || list(d.arrays).length}
      <section class="ui-panel card">
        <div class="card-head"><h3>RAID</h3><button class="ui-btn sm" disabled={free.length < 2} title={free.length < 2 ? t('Two free disks are needed') : ''} onclick={() => start('mdcreate', t('New RAID'))}>{t('New RAID')}</button></div>
        <table class="t"><tbody>
          {#each list(d.arrays) as a (a.name)}
            {@const dev = '/dev/' + a.name.replace('/dev/', '')}
            <tr><td><strong>{a.name}</strong> {a.level} <span class="mono">{a.health}</span> {#if a.health.includes('_')}<span class="pill drop">{t('a disk is missing')}</span>{/if}<br /><span class="small muted">{list(a.members).join(', ')} {a.sync ?? ''}</span></td>
              <td class="right-cell"><button class="ui-btn sm" disabled={!free.length} onclick={() => start('mdadd', t('Add a disk to {name}', { name: a.name }), { device: dev })}>{t('Add a disk')}</button>
                {#each list(a.failed) as x (x)}<ConfirmButton label={t('Take out {name}', { name: x })} confirm={t('Take this disk out')} run={() => work({ action: 'mdremove', device: dev, devices: [x.startsWith('/') ? x : '/dev/' + x] })} />{/each}
                <button class="ui-btn sm" onclick={() => work({ action: 'scrub', device: dev }, t('Checking'))}>{t('Check')}</button><button class="ui-btn sm" onclick={() => start('mdstop', t('Delete {name}', { name: a.name }), { device: dev })}>{t('Delete')}</button></td></tr>
          {/each}
        </tbody></table>
      </section>
    {/if}
    <section class="ui-panel card">
      <div class="card-head"><h3>iSCSI</h3><button class="ui-btn sm" onclick={() => start('iscsi', t('Connect to an iSCSI server'))}>{t('Connect')}</button></div>
      <table class="t"><tbody>{#each list(d.iscsi) as x (x)}<tr><td class="mono small">{x}</td><td class="right-cell"><ConfirmButton label={t('Disconnect')} confirm={t('Its disks go away')} run={() => work({ action: 'iscsi-logout', name: x.match(/(iqn|eui|naa)\.\S+/)?.[0] ?? x })} /></td></tr>{:else}<tr><td class="muted">{t('Not connected')}</td></tr>{/each}</tbody></table>
    </section>
    {#if quotas.data?.length}
      <section class="ui-panel card"><h3>{t('Quotas')}</h3><table class="t"><tbody>{#each quotas.data as x (x.user + x.path)}<tr><td><strong>{x.user}</strong> <span class="mono small">{x.path}</span></td><td class="small">{x.usedMiB} / {x.hardMiB || '∞'} MiB</td><td class="right-cell"><button class="ui-btn sm" onclick={() => (q = { ...x })}>{t('Edit')}</button></td></tr>{/each}</tbody></table></section>
    {/if}
  {/snippet}
</Wait>

<Dialog open={!!f} title={f?.title ?? ''} onclose={() => (f = null)}>
  {#if f}
    <div class="deck-form">
      {#if has('level')}<label class="ui-field"><span class="label">{t('Level')}</span><select class="ui-input" bind:value={f.level}><option value="raid1">{t('RAID 1: every disk holds everything')}</option><option value="raid5">{t('RAID 5: one disk may fail')}</option><option value="raid6">{t('RAID 6: two disks may fail')}</option><option value="raid10">{t('RAID 10: fast, one of each pair may fail')}</option><option value="raid0">{t('RAID 0: fast, no disk may fail')}</option></select></label>{/if}
      {#if has('group')}<label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={f.group} placeholder="data" /></label>{/if}
      {#if has('name')}<label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={f.name} /></label>{/if}
      {#if has('address')}<label class="ui-field"><span class="label">{t('Address of the server')}</span><input class="ui-input" bind:value={f.name} placeholder="192.168.1.20" /></label>{/if}
      {#if has('devices')}<fieldset><legend class="label">{t('Disks')}</legend>{#each free as b (b.path)}<label><input type="checkbox" bind:group={f.devices} value={b.path} /> <span class="mono">{b.path}</span> {formatBytes(b.sizeBytes)} {b.model ?? ''}{b.fs ? ` · ${b.fs}` : ''}</label><br />{/each}</fieldset>{/if}
      {#if has('fs') || has('fs-any')}<label class="ui-field"><span class="label">{t('File system')}</span><select class="ui-input" bind:value={f.fs}>{#if has('fs-any')}<option value="">{t('None')}</option>{/if}{#each FS as x (x)}<option>{x}</option>{/each}</select></label>{/if}
      {#if has('fs-net')}<label class="ui-field"><span class="label">{t('Kind')}</span><select class="ui-input" bind:value={f.fs}><option value="nfs">NFS</option><option value="cifs">Samba / Windows</option></select></label>{/if}
      {#if has('source')}<label class="ui-field"><span class="label">{t('Share')}</span><input class="ui-input mono" bind:value={f.device} placeholder={f.fs === 'cifs' ? '//192.168.1.20/share' : '192.168.1.20:/folder'} /></label>{/if}
      {#if has('login') && f.fs === 'cifs'}<label class="ui-field"><span class="label">{t('User (empty: guest)')}</span><input class="ui-input" bind:value={f.user} autocomplete="off" /></label><label class="ui-field"><span class="label">{t('Password')}</span><input class="ui-input" type="password" bind:value={f.password} autocomplete="new-password" /></label>{/if}
      {#if has('path')}<label class="ui-field"><span class="label">{f.action === 'swapfile' ? t('File') : t('Folder')}</span><input class="ui-input mono" bind:value={f.path} placeholder="/data" /></label>{/if}
      {#if has('size') || has('size0')}<label class="ui-field"><span class="label">{has('size0') ? t('Size in GiB (0: all that is free)') : t('Size in GiB')}</span><input class="ui-input" type="number" min="0" step="any" bind:value={f.gib} /></label>{/if}
      {#if has('label')}<label class="ui-field"><span class="label">{t('Label (optional)')}</span><input class="ui-input" bind:value={f.label} maxlength="12" /></label>{/if}
      {#if has('options')}<label class="ui-field"><span class="label">{t('Options (optional)')}</span><input class="ui-input mono" bind:value={f.options} placeholder="noatime" /></label>{/if}
      {#if has('boot')}<label><input type="checkbox" bind:checked={f.boot} /> {t('At every boot')}</label>{/if}
      {#if has('erase')}<label class="err"><input type="checkbox" bind:checked={f.erase} /> {t('Everything on it is erased for good')}</label>{/if}
    </div>
  {/if}
  {#snippet footer()}<span class="small muted">{missing}</span><button class="ui-btn" onclick={() => (f = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!!missing} onclick={send}>{t('Do it')}</button>{/snippet}
</Dialog>
<Dialog open={!!q} title={t('Quota of {name}', { name: q?.user })} subtitle={q?.path} onclose={() => (q = null)}>
  {#if q}<div class="deck-form"><label class="ui-field"><span class="label">{t('Warn at (MiB, 0: never)')}</span><input class="ui-input" type="number" min="0" bind:value={q.softMiB} /></label><label class="ui-field"><span class="label">{t('Stop at (MiB, 0: never)')}</span><input class="ui-input" type="number" min="0" bind:value={q.hardMiB} /></label></div>{/if}
  {#snippet footer()}<button class="ui-btn primary" onclick={async () => (await s.change(() => s.put('/quotas', q), t('Saved'))) && ((q = null), void quotas.load())}>{t('Save')}</button>{/snippet}
</Dialog>

<style>
  .err { color: var(--danger); }
  fieldset { border: 0; padding: 0; margin: 0; }
</style>
