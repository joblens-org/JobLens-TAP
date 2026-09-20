import { afterEach, expect, it, vi } from 'vitest'

afterEach(() => { vi.unstubAllGlobals(); vi.resetModules() })

it.each(['external_ticket', 'legacy_compat', 'passwd', 'oidc'])('initializes CSRF for %s sessions', async (mode) => {
  const browser = { __csrfToken: null, addEventListener: vi.fn() }
  vi.stubGlobal('window', browser)
  vi.stubGlobal('fetch', vi.fn(async (url: string) => new Response(JSON.stringify(
    url.endsWith('/mode') ? { auth_mode: mode } :
    url.endsWith('/csrf') ? { csrf_token: 'csrf-from-server' } :
    { username: 'alice', is_admin: false, permissions: [], groups: [], identity: [] }
  ), { status: 200 })))
  const { useAuth } = await import('./useAuth')
  await useAuth().initialize()
  expect(browser.__csrfToken).toBe('csrf-from-server')
})
