import { test, expect, type Page } from '@playwright/test'

const token = {
  username: 'alice', token: 'test-old-token', user_groups: '["ops"]',
  created_at: '2026-01-01T00:00:00Z', expires_at: '2099-01-01T00:00:00Z',
  revoked: 0, last_used_at: null,
}

async function openDialog(page: Page, current: typeof token | null, rotateFails = false) {
  let writes = 0
  await page.route('**/joblens/agent-token', async route => {
    if (route.request().method() === 'POST') {
      writes++
      await route.fulfill({ status: rotateFails ? 500 : 200, json: rotateFails
        ? { error: { code: 'INTERNAL_ERROR', message: 'Rotation failed' } }
        : { data: { ...token, token: 'test-new-token' }, meta: {} } })
    } else await route.fulfill({ json: { data: current, meta: {} } })
  })
  await page.route('**/__share-test', route => route.fulfill({
    contentType: 'text/html',
    body: '<html><body><div id="app"></div><script type="module" src="/joblens/e2e/fixtures/share-dialog.ts"></script></body></html>',
  }))
  await page.goto('/__share-test')
  await page.getByRole('button', { name: 'Open share' }).click()
  return () => writes
}

for (const [name, current] of [
  ['revoked', { ...token, revoked: 1 }],
  ['expired', { ...token, expires_at: '2000-01-01T00:00:00Z' }],
  ['invalid expiry', { ...token, expires_at: 'invalid' }],
] as const) {
  test(`invalid token: ${name}`, async ({ page }) => {
    await openDialog(page, current)
    await expect(page.getByTestId('share-text')).toHaveCount(0)
    await expect(page.getByTestId('rotate-share-token-btn')).toBeVisible()
  })
}

test('absent token can be created explicitly', async ({ page }) => {
  const writes = await openDialog(page, null)
  await page.getByTestId('create-share-token-btn').click()
  await expect(page.getByTestId('share-text')).toHaveValue(/test-new-token/)
  expect(writes()).toBe(1)
})

test('cancel rotation preserves token; confirm replaces all links', async ({ page }) => {
  const writes = await openDialog(page, token)
  await expect(page.getByTestId('share-text')).toHaveValue(/test-old-token/)
  await page.getByTestId('rotate-share-token-btn').click()
  await page.getByRole('button', { name: 'Cancel', exact: true }).click()
  expect(writes()).toBe(0)
  await expect(page.getByTestId('share-text')).toHaveValue(/test-old-token/)
  await page.getByTestId('rotate-share-token-btn').click()
  await page.getByRole('button', { name: 'Rotate', exact: true }).click()
  await expect(page.getByTestId('share-text')).toHaveValue(/test-new-token/)
  await expect(page.getByTestId('share-text')).not.toHaveValue(/test-old-token/)
  expect(writes()).toBe(1)
})

test('failed rotation does not claim a new link and permits retry', async ({ page }) => {
  await openDialog(page, token, true)
  await page.getByTestId('rotate-share-token-btn').click()
  await page.getByRole('button', { name: 'Rotate', exact: true }).click()
  await expect(page.getByTestId('rotate-share-token-btn')).toBeEnabled()
  await expect(page.getByTestId('share-text')).toHaveValue(/test-old-token/)
})

test('share dialog visual states', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 })
  await openDialog(page, token)
  await expect(page.getByTestId('share-text')).toHaveValue(/test-old-token/)
  await expect(page.locator('.el-loading-mask')).toHaveCount(0)
  await expect(page.locator('.el-dialog')).toHaveCSS('opacity', '1')
  await page.waitForFunction(() => !document.querySelector('[class*="-enter-active"], [class*="-leave-active"]'))
  await page.screenshot({ path: '/tmp/opencode/share-dialog-active.png', animations: 'disabled' })
  await page.getByTestId('rotate-share-token-btn').click()
  await expect(page.getByRole('button', { name: 'Rotate', exact: true })).toBeVisible()
  await expect(page.locator('.el-message-box')).toHaveCSS('opacity', '1')
  await page.waitForFunction(() => !document.querySelector('[class*="-enter-active"], [class*="-leave-active"]'))
  await page.screenshot({ path: '/tmp/opencode/share-dialog-confirm.png', animations: 'disabled' })
})
