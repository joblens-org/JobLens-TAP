import { describe, expect, it } from 'vitest'
import {
  commitInterval,
  contains,
  evict,
  intersect,
  isEqual,
  merge,
  missingIntervals,
  normalize,
  planQuery,
  requeryFloor,
  subtract,
  type Interval,
} from '../coverage'

/**
 * v2 语义决策（DECISION）：
 * 成功但空的响应会把其查询区间标记为"已完整覆盖"（commitInterval(…, ok=true)），
 * 数据层据此清除该区间内的旧数据——即"空结果清除旧数据"。
 * 这有意取代旧版"增量响应为空时保留历史"的行为（见 detailSession.spec.ts:48
 * 'retains history when a successful incremental response is empty'，该断言由 todo #11 按新契约显式改写）。
 * 失败/取消/截断（ok=false）则保留旧数据且不推进覆盖。
 */

/** 深度冻结输入，用于证明纯函数不修改入参（严格模式下写入冻结对象会抛错）。 */
function freeze(intervals: readonly Interval[]): readonly Interval[] {
  return Object.freeze(intervals.map(iv => Object.freeze({ ...iv })))
}

/**
 * 独立超集判定：不调用被测的 subtract，而是按起点贪心扫描 sup，逐段验证能
 * 连续覆盖 sub（避免"用被测函数证明自身"的自证式断言）。
 */
function isSupersetOf(sup: readonly Interval[], sub: readonly Interval[]): boolean {
  const sorted = [...sup].map(iv => ({ start: iv.start, end: iv.end })).sort((a, b) => a.start - b.start)
  return sub.every(target => {
    let cursor = target.start
    for (const iv of sorted) {
      if (iv.end <= cursor) continue
      if (iv.start > cursor) return false
      cursor = Math.max(cursor, iv.end)
      if (cursor >= target.end) break
    }
    return cursor >= target.end
  })
}

/** 断言集合 sup 是集合 sub 的超集（独立判定，不依赖 subtract 实现）。 */
function expectSupersetOf(sup: Interval[], sub: Interval[]) {
  expect(isSupersetOf(freeze([...sup]), freeze([...sub]))).toBe(true)
}

/** 独立实现自检：确保超集判定本身在反例上会返回 false（防止判定恒真）。 */
function expectNotSupersetOf(sup: Interval[], sub: Interval[]) {
  expect(isSupersetOf(freeze([...sup]), freeze([...sub]))).toBe(false)
}

const T0 = 1_776_600_000_000 // 任意固定 epoch 毫秒基准（2026-04-19 附近）

describe('区间代数：normalize / merge', () => {
  it('容忍乱序、重叠、相邻、零长度与倒置输入，输出排序合并结果', () => {
    const input = freeze([
      { start: 300, end: 500 },
      { start: 0, end: 0 },
      { start: 100, end: 60 },
      { start: 0, end: 120 },
      { start: 110, end: 200 },
    ])
    expect(normalize(input)).toEqual([{ start: 0, end: 200 }, { start: 300, end: 500 }])
    expect(merge(input)).toEqual([{ start: 0, end: 200 }, { start: 300, end: 500 }])
    // 原数组未被修改
    expect(input).toHaveLength(5)
  })

  it('相邻区间合并为一段（[1,3)+[3,5) → [1,5)），空输入返回空数组', () => {
    expect(merge([{ start: 1, end: 3 }, { start: 3, end: 5 }])).toEqual([{ start: 1, end: 5 }])
    expect(normalize([])).toEqual([])
    expect(merge([{ start: 7, end: 7 }])).toEqual([])
  })

  it('幂等：normalize(normalize(x)) 与 normalize(x) 相同', () => {
    const input = [{ start: 90, end: 95 }, { start: 0, end: 10 }, { start: 5, end: 8 }]
    const once = normalize(input)
    expect(normalize(once)).toEqual(once)
    expect(isEqual(normalize(once), once)).toBe(true)
  })

  it('非有限数值的区间被丢弃而不是产出 NaN', () => {
    expect(normalize([{ start: Number.NaN, end: 10 }, { start: 0, end: 10 }, { start: 10, end: Number.POSITIVE_INFINITY }])).toEqual([{ start: 0, end: 10 }])
  })
})

describe('区间代数：subtract', () => {
  it('中间挖洞', () => {
    expect(subtract(freeze([{ start: 0, end: 100 }]), freeze([{ start: 40, end: 60 }]))).toEqual([
      { start: 0, end: 40 },
      { start: 60, end: 100 },
    ])
  })

  it('完全包含的减数把区间切成两段；减数覆盖全部则得空集', () => {
    expect(subtract([{ start: 0, end: 100 }], [{ start: 10, end: 20 }])).toEqual([{ start: 0, end: 10 }, { start: 20, end: 100 }])
    expect(subtract([{ start: 0, end: 100 }], [{ start: -10, end: 200 }])).toEqual([])
  })

  it('不重叠的减数不影响被减数；减数乱序也能正确计算', () => {
    expect(subtract([{ start: 0, end: 100 }], [{ start: 200, end: 300 }])).toEqual([{ start: 0, end: 100 }])
    expect(subtract([{ start: 0, end: 100 }], [{ start: 70, end: 80 }, { start: 10, end: 20 }])).toEqual([
      { start: 0, end: 10 },
      { start: 20, end: 70 },
      { start: 80, end: 100 },
    ])
  })
})

describe('区间代数：intersect', () => {
  it('返回两两交集且保持归一化', () => {
    expect(intersect(freeze([{ start: 0, end: 100 }]), freeze([{ start: 50, end: 150 }]))).toEqual([{ start: 50, end: 100 }])
    expect(intersect([{ start: 0, end: 10 }, { start: 20, end: 40 }], [{ start: 5, end: 25 }])).toEqual([{ start: 5, end: 10 }, { start: 20, end: 25 }])
  })

  it('无交集时返回空数组', () => {
    expect(intersect([{ start: 0, end: 10 }], [{ start: 10, end: 20 }])).toEqual([])
  })
})

describe('区间代数：contains / isEqual', () => {
  it('contains 为半开语义：含起点、不含终点', () => {
    const set = [{ start: 10, end: 20 }]
    expect(contains(set, 10)).toBe(true)
    expect(contains(set, 19.999)).toBe(true)
    expect(contains(set, 20)).toBe(false)
    expect(contains(set, 9)).toBe(false)
    expect(contains([], 5)).toBe(false)
  })

  it('isEqual 在规范化后比较，乱序与重复表示不构成差异', () => {
    expect(isEqual([{ start: 0, end: 10 }], [{ start: 0, end: 4 }, { start: 4, end: 10 }])).toBe(true)
    expect(isEqual([{ start: 0, end: 10 }], [{ start: 0, end: 11 }])).toBe(false)
    expect(isEqual([], [{ start: 5, end: 5 }])).toBe(true)
  })
})

describe('missingIntervals：缺口计算', () => {
  it('中间洞 + 尾部部分覆盖', () => {
    const window = { start: 0, end: 1000 }
    const covered = [{ start: 100, end: 200 }, { start: 800, end: 900 }]
    expect(missingIntervals(window, freeze([...covered]))).toEqual([
      { start: 0, end: 100 },
      { start: 200, end: 800 },
      { start: 900, end: 1000 },
    ])
  })

  it('全覆盖返回空；窗口外的覆盖被忽略', () => {
    expect(missingIntervals({ start: 0, end: 100 }, [{ start: -50, end: 150 }])).toEqual([])
    expect(missingIntervals({ start: 0, end: 100 }, [{ start: 200, end: 300 }])).toEqual([{ start: 0, end: 100 }])
  })
})

describe('requeryFloor：回查跨度下限', () => {
  it('raw 模式（null）固定 60 秒', () => {
    expect(requeryFloor(T0, null)).toBe(60_000)
  })

  it.each([
    { width: 1_000, expected: 60_000 },
    { width: 30_000, expected: 60_000 },
    { width: 31_000, expected: 62_000 },
    { width: 60_000, expected: 120_000 },
    { width: 120_000, expected: 240_000 },
  ])('宽度 $width → $expected', ({ width, expected }) => {
    expect(requeryFloor(T0, width)).toBe(expected)
  })

  it('非正桶宽按 raw 下限兜底而不抛错（malformed 输入防御）', () => {
    expect(requeryFloor(T0, 0)).toBe(60_000)
    expect(requeryFloor(T0, -5_000)).toBe(60_000)
  })
})

describe('planQuery：补查规划', () => {
  it('无缺口时仅返回回查跨度，分桶模式起点对齐到桶边界', () => {
    const now = T0 + 123_456 // 未对齐的当前时刻
    const window = { start: T0, end: now }
    const covered = [{ start: T0, end: now - 1 }]
    const plan = planQuery(window, freeze([...covered]), [], 60_000, now)
    expect(plan).toHaveLength(1)
    expect(plan[0].start % 60_000).toBe(0)
    expect(plan[0].start).toBeLessThanOrEqual(now - 120_000)
    expect(plan[0].end).toBe(now)
  })

  it('raw 模式回查跨度固定 60 秒且不做桶对齐', () => {
    const now = T0 + 123_456
    const plan = planQuery({ start: T0, end: now }, [{ start: T0, end: now - 1 }], [], null, now)
    expect(plan).toEqual([{ start: now - 60_000, end: now }])
  })

  it('缺失缺口与回查跨度合并去重后一次返回', () => {
    const now = T0 + 600_000
    const window = { start: T0, end: now }
    const covered = [{ start: T0, end: T0 + 100_000 }]
    const plan = planQuery(window, freeze([...covered]), [], null, now)
    // 缺口 [T0+100k, now) 与回查 [now-60k, now) 的并集 = [T0+100k, now)
    expect(plan).toEqual([{ start: T0 + 100_000, end: now }])
  })

  it('在途区间被排除；部分重叠的在途区间截断补查结果', () => {
    const now = T0 + 600_000
    const window = { start: T0, end: now }
    const covered = [{ start: T0, end: T0 + 100_000 }]
    const fullyInflight = planQuery(window, [...covered], [{ start: T0 + 100_000, end: now }], null, now)
    expect(fullyInflight).toEqual([])
    const partial = planQuery(window, [...covered], [{ start: T0 + 150_000, end: now }], null, now)
    expect(partial).toEqual([{ start: T0 + 100_000, end: T0 + 150_000 }])
  })

  it('桶宽为 0 等畸形输入不产生 NaN（malformed 输入防御）', () => {
    const now = T0 + 123_456
    const plan = planQuery({ start: T0, end: now }, [{ start: T0, end: T0 + 10 }], [], 0, now)
    for (const iv of plan) {
      expect(Number.isFinite(iv.start)).toBe(true)
      expect(Number.isFinite(iv.end)).toBe(true)
      expect(iv.end).toBeGreaterThan(iv.start)
    }
  })
})

describe('planQuery：尾桶不变式（回查范围 ⊇ [covered_until, now)）', () => {
  // 不变式定义在"查询意图集"上：扣除 inflight 之前，missing ∪ 回查跨度必须覆盖后端返回的
  // covered_until 到 now 的每一毫秒；被 inflight 扣除的部分视为已在途补查，不违反不变式。
  // coveredUntil 取对齐（桶边界）与非对齐时刻，宽度覆盖 raw(null)、1s、60s。
  const now = T0 + 3_600_000
  const window = { start: T0, end: now }
  const widths: Array<number | null> = [null, 1_000, 60_000]
  const horizons = [
    T0 + 2_400_000,             // 对齐：60_000 的整数倍
    T0 + 2_399_123,             // 非对齐：任意时刻
  ]

  for (const width of widths) {
    for (const coveredUntil of horizons) {
      it(`width=${width} coveredUntil 偏移=${coveredUntil - T0} 时 [coveredUntil, now) 全部在意图集内`, () => {
        const covered = [{ start: T0, end: coveredUntil }]
        const intent = subtract(
          planQuery(window, freeze([...covered]), [], width, now),
          [],
        )
        expectSupersetOf(intent, [{ start: coveredUntil, end: now }])
        // 逐毫秒抽查验证（首、尾、中点）与 contains 语义一致
        for (const t of [coveredUntil, Math.floor((coveredUntil + now) / 2), now - 1]) {
          expect(contains(intent, t)).toBe(true)
        }
      })
    }
  }

  it('已有历史多段覆盖时不变式同样成立', () => {
    const coveredUntil = T0 + 2_399_123
    const covered = [{ start: T0, end: T0 + 500_000 }, { start: T0 + 600_000, end: coveredUntil }]
    const intent = planQuery(window, freeze([...covered]), [], 60_000, now)
    expectSupersetOf(intent, [{ start: coveredUntil, end: now }])
  })
})

describe('commitInterval：提交语义', () => {
  it('ok=true 时把区间并入覆盖，重叠提交合并且不重复', () => {
    const covered = [{ start: 0, end: 100 }]
    const next = commitInterval(freeze([...covered]), { start: 80, end: 200 }, true)
    expect(next).toEqual([{ start: 0, end: 200 }])
    // 再次提交子区间保持幂等
    expect(commitInterval(next, { start: 10, end: 20 }, true)).toEqual([{ start: 0, end: 200 }])
  })

  it('ok=true 时相邻区间并入覆盖，后续缺口计算不再重复已覆盖部分', () => {
    // commitInterval 的契约只关乎覆盖推进，与响应是否含数据无关：
    // "空结果清除该区间旧数据"的语义在数据层（useDetailStream）验证。
    const covered = [{ start: 0, end: 100 }]
    const next = commitInterval(freeze([...covered]), { start: 100, end: 200 }, true)
    expect(next).toEqual([{ start: 0, end: 200 }])
    // 已覆盖区间在后续规划中不再进入 missing
    expect(missingIntervals({ start: 0, end: 300 }, next)).toEqual([{ start: 200, end: 300 }])
  })

  it('ok=false（失败/取消/截断）时覆盖保持不变，返回内容相等的新数组', () => {
    const covered = [{ start: 0, end: 100 }]
    const next = commitInterval(freeze([...covered]), { start: 100, end: 200 }, false)
    expect(next).toEqual(covered)
    expect(next).not.toBe(covered)
    expect(missingIntervals({ start: 0, end: 300 }, next)).toEqual([{ start: 100, end: 300 }])
  })

  it('倒置/零长度提交不污染覆盖也不抛错', () => {
    const covered = [{ start: 0, end: 100 }]
    expect(commitInterval(freeze([...covered]), { start: 200, end: 100 }, true)).toEqual(covered)
    expect(commitInterval(freeze([...covered]), { start: 150, end: 150 }, true)).toEqual(covered)
  })
})

describe('evict：淘汰联动', () => {
  it('只保留窗口内的覆盖并保持归一化', () => {
    const covered = [{ start: 0, end: 100 }, { start: 200, end: 300 }]
    expect(evict(freeze([...covered]), { start: 50, end: 250 })).toEqual([
      { start: 50, end: 100 },
      { start: 200, end: 250 },
    ])
    // 归一化保持：淘汰后相邻段不残留重叠表示
    const adjacent = [{ start: 0, end: 150 }, { start: 150, end: 300 }]
    expect(evict(adjacent, { start: 50, end: 250 })).toEqual([{ start: 50, end: 250 }])
  })

  it('淘汰不得留下被逐出数据上的陈旧覆盖（stale_state 防御）', () => {
    const covered = [{ start: 0, end: 100 }, { start: 200, end: 300 }]
    const evicted = evict(freeze([...covered]), { start: 210, end: 290 })
    // 窗口外的每一毫秒都不再被声称覆盖
    expect(contains(evicted, 0)).toBe(false)
    expect(contains(evicted, 99)).toBe(false)
    expect(contains(evicted, 200)).toBe(false)
    expect(contains(evicted, 289)).toBe(true)
    expect(contains(evicted, 290)).toBe(false)
    // 与窗口无交集时覆盖清空
    expect(evict(covered, { start: 1000, end: 2000 })).toEqual([])
  })
})

describe('独立超集判定自检', () => {
  it('真超集通过、缺失尾段的假超集被拒绝（防止判定恒真）', () => {
    expectSupersetOf([{ start: 0, end: 20 }], [{ start: 5, end: 15 }])
    expectNotSupersetOf([{ start: 0, end: 10 }], [{ start: 5, end: 15 }])
    expectNotSupersetOf([{ start: 0, end: 4 }, { start: 8, end: 12 }], [{ start: 0, end: 12 }])
  })
})
