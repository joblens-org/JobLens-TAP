import { describe, expect, it } from 'vitest'

import { getFriendlyStatusMessage, isBusinessErrorStatus } from '../errors'

describe('JobLens status messages', () => {
  it('maps J07 to a retryable scheduler hint', () => {
    expect(getFriendlyStatusMessage('J07')).toContain('temporarily unavailable')
  })

  it('keeps J01 as a business error distinct from J07', () => {
    expect(isBusinessErrorStatus('J01')).toBe(true)
    expect(getFriendlyStatusMessage('J01')).toContain('no longer exists')
  })

  it('prefers the known friendly message over a raw backend msg', () => {
    expect(getFriendlyStatusMessage('J07', 'Get "http://internal": connection refused')).not.toContain('internal')
  })
})
