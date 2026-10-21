import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import {
  clearServiceUnavailable,
  describeApiFeature,
  markServiceAvailable,
  markServiceUnavailable,
  useServiceAvailability,
} from './useServiceAvailability'

describe('useServiceAvailability', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    clearServiceUnavailable()
  })

  afterEach(() => {
    clearServiceUnavailable()
    vi.useRealTimers()
  })

  it('maps API paths to user-facing feature names without exposing internals', () => {
    expect(describeApiFeature('/joblens/query_job?cluster_name=c')).toBe('Job list')
    expect(describeApiFeature('/joblens/job_is_exist')).toBe('Job detail')
    expect(describeApiFeature('/joblens/job_monitor_data/stream')).toBe('Job detail')
    expect(describeApiFeature('/joblens/query_services')).toBe('Service list')
    expect(describeApiFeature('/joblens/admin/overview')).toBe('Admin overview')
    expect(describeApiFeature('/auth/me')).toBe('Sign-in')
    expect(describeApiFeature('/something/unknown')).toBe('Backend service')
  })

  it('shows a generic HTTP 503 message with the affected feature, not the URL', () => {
    markServiceUnavailable('/joblens/query_job', 'http', 503)
    const { unavailable, detail } = useServiceAvailability()
    expect(unavailable.value).toBe(true)
    expect(detail.value).toContain('Job list')
    expect(detail.value).toContain('HTTP 503')
    expect(detail.value).not.toContain('/joblens')
  })

  it('describes network failures without backend details', () => {
    markServiceUnavailable('/joblens/job_is_exist', 'network')
    const { detail } = useServiceAvailability()
    expect(detail.value).toContain('Job detail')
    expect(detail.value).toContain('cannot reach the backend')
    expect(detail.value).not.toContain('http://')
  })

  it('clears when the same request recovers', () => {
    markServiceUnavailable('/joblens/query_job', 'http', 503)
    markServiceAvailable('/joblens/query_job')
    expect(useServiceAvailability().unavailable.value).toBe(false)
  })

  it('does not clear on an unrelated success inside the recovery grace period', () => {
    markServiceUnavailable('/joblens/query_job', 'http', 503)
    vi.advanceTimersByTime(1_000)
    markServiceAvailable('/auth/me')
    expect(useServiceAvailability().unavailable.value).toBe(true)
  })

  it('clears on an unrelated success after the recovery grace period', () => {
    markServiceUnavailable('/joblens/query_job', 'http', 503)
    vi.advanceTimersByTime(5_000)
    markServiceAvailable('/auth/me')
    expect(useServiceAvailability().unavailable.value).toBe(false)
  })

  it('auto clears after 60 seconds without new failures', () => {
    markServiceUnavailable('/joblens/query_job', 'http', 503)
    vi.advanceTimersByTime(59_999)
    expect(useServiceAvailability().unavailable.value).toBe(true)
    vi.advanceTimersByTime(1)
    expect(useServiceAvailability().unavailable.value).toBe(false)
  })

  it('shows a dependency-down message for J07 business status', () => {
    markServiceUnavailable('/joblens/job_is_exist', 'business')
    const { detail } = useServiceAvailability()
    expect(detail.value).toContain('Job detail')
    expect(detail.value).toContain('backend dependency is down')
  })
})
