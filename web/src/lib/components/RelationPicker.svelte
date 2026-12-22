<script lang="ts">
  import { t } from '../i18n.svelte'
  import { RELATIONS_OF, RELATION_LABEL, relationHint, toggled, type ObjectKind, type Relation } from '../permissions'

  let { kind, value, onchange, disabled = false }: { kind: ObjectKind; value: Relation[]; onchange: (v: Relation[]) => void; disabled?: boolean } = $props()
</script>

<div class="rels">
  {#each RELATIONS_OF[kind] as r (r)}
    <label title={t(relationHint(kind, r))}><input type="checkbox" {disabled} checked={value.includes(r)} onchange={() => onchange(toggled(value, r))} /> {t(RELATION_LABEL[r])}</label>
  {/each}
</div>

<style>
  .rels {
    display: flex;
    flex-wrap: wrap;
    gap: 6px 14px;
  }
  label {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 13px;
  }
</style>
