/**
 * groupDimensions - 组维度纯 helpers（Task2，Spec 2026-11-04「前端」节）。
 *
 * 契约红线（与 Task1 后端对齐，docs/contracts/http-api.md #47）：
 * - 行级单元格只读所选维度自己的 scheduler_groups 字段，缺失/空白 → '—'，
 *   绝不跨维度 fallback（Slurm 组名缺失不回退 account/GID，Condor RealGroup
 *   缺失不借用 AcctGroup，反之亦然）；
 * - GID 是可选非负整数：0 有效（显示 '0'），缺失/非法（bool/负数/小数）→ '—'；
 * - 默认维度来自后端 default_group_dimension（整张授权快照选择），不从 live
 *   截断行推断；用户选择只在当前集群响应的维度集合内生效（切簇由 composable
 *   重置选择），旧响应（无 group_dimensions 新键）→ null，由展示层标注 legacy。
 */
import type { ClusterOverview, GroupDimensionId, GroupDistribution, SchedulerGroupMetadata } from '@/api/joblens'

/** 缺失维度字段的占位符（与 jobsTableRows EMPTY_CELL 同值） */
export const DIMENSION_EMPTY_CELL = '—'

/**
 * 维度 id 固定五值（Spec wire 契约，与 api/types GroupDimensionId 编译期同步）。
 * 运行时校验用：后端异常响应中的非法 id 不进选择器、不参与生效维度回退。
 */
const GROUP_DIMENSION_IDS = [
  'condor_real_group',
  'condor_acct_group',
  'slurm_account',
  'slurm_unix_group',
  'slurm_unix_gid',
] as const satisfies readonly GroupDimensionId[]

/** 运行时维度 id 校验（wire 实际值不信任编译期类型） */
export function isValidGroupDimensionId(value: unknown): value is GroupDimensionId {
  return typeof value === 'string' && (GROUP_DIMENSION_IDS as readonly string[]).includes(value)
}

/** 维度 id → scheduler_groups 源字段读取器（只读本维度字段，无跨字段回退） */
const DIMENSION_FIELD_READERS: Record<GroupDimensionId, (groups: SchedulerGroupMetadata) => string | undefined> = {
  condor_real_group: (groups) => groups.condor_real_group,
  condor_acct_group: (groups) => groups.condor_acct_group,
  slurm_account: (groups) => groups.slurm_account,
  slurm_unix_group: (groups) => groups.slurm_group_name,
  slurm_unix_gid: (groups) => {
    // GID 0 有效；bool/负数/小数/非有限值一律视为缺失（后端保证 wire 合法，此处自守）
    const gid = groups.slurm_group_id
    if (typeof gid !== 'number' || !Number.isFinite(gid) || !Number.isInteger(gid) || gid < 0) return undefined
    return String(gid)
  },
}

function nonBlank(value: string | undefined): string | undefined {
  return value !== undefined && value.trim() !== '' ? value : undefined
}

/**
 * 行级组字段单元格：给定 live 行的 scheduler_groups 与所选维度，返回展示值。
 * 缺元数据对象、维度字段缺失/空白/非法 → '—'（不回退旧 group、不跨维度补值）。
 */
export function groupCell(groups: SchedulerGroupMetadata | undefined, dimension: GroupDimensionId): string {
  if (!groups) return DIMENSION_EMPTY_CELL
  const reader = DIMENSION_FIELD_READERS[dimension]
  if (!reader) return DIMENSION_EMPTY_CELL
  return nonBlank(reader(groups)) ?? DIMENSION_EMPTY_CELL
}

/**
 * 生效维度：用户选择（仍在当前响应的合法维度集合内）优先，否则后端 default；
 * default 缺失/非法时显式回退集合首个合法维度（fix1 F2：标题/选择器/图表/表格
 * 按同一维度一致消费，不静默回落 legacy by_group）；无任何可用维度 → null
 * （展示层显式标「不可用」，不用旧数据冒充）。旧响应/未加载 → null。
 */
export function effectiveGroupDimension(
  overview: ClusterOverview | null,
  selected: GroupDimensionId | null,
): GroupDimensionId | null {
  const dims = overview?.group_dimensions
  if (!dims || dims.length === 0) return null
  const validIds = dims.map((d) => d.id).filter(isValidGroupDimensionId)
  if (validIds.length === 0) return null
  if (selected && validIds.includes(selected)) return selected
  const fallback = overview?.default_group_dimension
  if (fallback !== undefined && validIds.includes(fallback)) return fallback
  return validIds[0]
}

/**
 * 旧响应判定：已加载（非 null）但无 group_dimensions 新键（或空数组）。
 * true 时旧 group/by_group 继续渲染，但必须标「旧版兼容」，不得伪称新维度。
 */
export function isLegacyGroupOverview(overview: ClusterOverview | null): boolean {
  if (overview === null) return false
  const dims = overview.group_dimensions
  return !Array.isArray(dims) || dims.length === 0
}

/** 当前生效维度对应的 GroupDistribution 对象（无维度/旧响应 → null） */
export function selectedGroupDistribution(
  overview: ClusterOverview | null,
  dimension: GroupDimensionId | null,
): GroupDistribution | null {
  if (!dimension) return null
  return overview?.group_dimensions?.find((d) => d.id === dimension) ?? null
}

/** 维度选择器选项：label 标明源字段（如「计费组（AcctGroup）」）；非法 id 维度过滤
 * （fix1 F2：异常响应不产生死选项）；旧响应/未加载 → [] */
export function groupDimensionOptions(
  overview: ClusterOverview | null,
): Array<{ value: GroupDimensionId; label: string }> {
  return (overview?.group_dimensions ?? [])
    .filter((d) => isValidGroupDimensionId(d.id))
    .map((d) => ({
      value: d.id,
      label: `${d.label}（${d.source}）`,
    }))
}

/**
 * 事件侧维度值校验（fix1 F3）：只放行当前 options 内的合法 id，非法值拒绝。
 * typed emit 的运行时守卫——不依赖 as 强转，options 来源变化时静默放行不可能。
 */
export function selectableDimensionValue(
  value: unknown,
  options: ReadonlyArray<{ value: GroupDimensionId }>,
): GroupDimensionId | null {
  if (typeof value !== 'string') return null
  const matched = options.find((option) => option.value === value)
  return matched ? matched.value : null
}
