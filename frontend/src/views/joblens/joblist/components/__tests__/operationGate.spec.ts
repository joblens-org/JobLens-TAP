import { describe, expect, it } from 'vitest'

import { serviceGate } from '../operationGate'

const hostOf = (nodeList: string) => nodeList.split('@').pop()!.split('.')[0]!

function runningRow(overrides: Record<string, unknown> = {}) {
  return { jobStatus: 'RUNNING', JobNodeList: 'slot1@node01.example.com', ...overrides }
}

describe('serviceGate（服务健康门四态判定）', () => {
  it('服务列表就绪且节点在范围内 → pass（进入监视状态判定）', () => {
    expect(serviceGate(runningRow(), 'ready', new Set(['node01']), hostOf)).toBe('pass')
  })

  it('就绪但节点不在范围 → out（不可采集，既有禁用语义）', () => {
    expect(serviceGate(runningRow(), 'ready', new Set(['node02']), hostOf)).toBe('out')
  })

  it('列表加载中 → checking（与 out 区分，不误导为超出范围）', () => {
    expect(serviceGate(runningRow(), 'pending', new Set(), hostOf)).toBe('checking')
  })

  it('列表加载失败 → unavailable（可重试的依赖故障，非超出范围）', () => {
    expect(serviceGate(runningRow(), 'error', new Set(['node01']), hostOf)).toBe('unavailable')
  })

  it('非 RUNNING 或无节点 → out（不经服务门，保持既有恒禁用语义）', () => {
    expect(serviceGate(runningRow({ jobStatus: 'IDLE' }), 'pending', new Set(), hostOf)).toBe('out')
    expect(serviceGate(runningRow({ JobNodeList: '' }), 'pending', new Set(), hostOf)).toBe('out')
    expect(serviceGate(runningRow({ jobStatus: 'IDLE' }), 'ready', new Set(['node01']), hostOf)).toBe('out')
  })

  it('pending 时即使范围集合恰好非空也必须 checking（旧实现空集合误判 out 的根源）', () => {
    expect(serviceGate(runningRow(), 'pending', new Set(['node01']), hostOf)).toBe('checking')
  })
})
