import { expect, test, type Page } from '@playwright/test'

// Spec 0053 phase 4c: the console's surfaces for phases 4a and 4b. A follow made manual and made
// auto in its row; an upstream with its own DuckDB versions, then the server's; a passthrough channel
// created following that existing DuckDB core upstream, its one follow shown and never changed; a
// version placed by hand from an extension's page.

const pw = (name: string) => process.env[`E2E_PW_${name.toUpperCase()}`] ?? ''

async function signIn(page: Page, path: string, user: string) {
  await page.goto(path)
  await page.getByRole('button', { name: 'Sign in' }).click()
  await page.locator('#username').fill(user)
  await page.locator('#password').fill(pw(user))
  await page.locator('#kc-login').click()
}

test.describe.configure({ mode: 'serial' })

const nav = (page: Page, name: string) => page.getByRole('navigation').getByRole('link', { name, exact: true })
const confirm = (page: Page, name: string) => page.getByRole('dialog').getByRole('button', { name, exact: true }).click()

async function newChannel(page: Page, name: string, kind = 'signed', upstream = '') {
  await nav(page, 'Channels').click()
  await page.getByRole('button', { name: 'New channel' }).click()
  await page.getByLabel('Name').fill(name)
  await page.getByLabel('Kind').selectOption(kind)
  if (upstream) await page.getByLabel('Follows upstream').selectOption(upstream)
  await page.getByRole('button', { name: 'Create' }).click()
  await expect(page.getByRole('heading', { name })).toBeVisible()
}

test("a follow's mode: chosen when following, changed in its row", async ({ page }) => {
  await signIn(page, '/ui/t/acme/', 'tom')
  await newChannel(page, 'modes')
  await page.getByRole('button', { name: 'Sources' }).click()
  const follows = page.locator('section', { has: page.getByRole('heading', { name: 'Follows' }) })
  await follows.getByLabel('Follow a source').fill('publisher:vault-dist')
  await follows.getByLabel('Follow mode').selectOption('manual')
  await follows.getByRole('button', { name: 'Follow', exact: true }).click()
  const row = follows.getByRole('row', { name: /publisher:vault-dist/ })
  await expect(row.getByText('manual', { exact: true })).toBeVisible()
  await row.getByRole('button', { name: 'Make auto…' }).click()
  await confirm(page, 'Make auto')
  await expect(row.getByText('auto', { exact: true })).toBeVisible()
  await row.getByRole('button', { name: 'Unfollow…' }).click()
  await confirm(page, 'Unfollow')
  await expect(follows.getByText('Follows no source.')).toBeVisible()
})

test("an upstream's own DuckDB versions; a passthrough channel following it", async ({ page }) => {
  await signIn(page, '/ui/t/acme/', 'tom')
  await nav(page, 'Upstreams').click()
  await page.getByRole('button', { name: 'New upstream' }).click()
  await page.getByLabel('Name', { exact: true }).fill('corebundle')
  await page.getByLabel('Home channel').selectOption('prod')
  await page.getByLabel('Mode').selectOption('bundle')
  await page.getByLabel('New releases are').selectOption('public')
  await page.getByRole('group', { name: 'DuckDB versions' }).getByText('v2.0.0', { exact: true }).click()
  await page.getByLabel('Extensions').fill('json')
  await page.getByRole('button', { name: 'Add', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'corebundle' })).toBeVisible()
  const versions = page.locator('section', { has: page.getByRole('heading', { name: 'DuckDB versions' }) })
  await expect(versions.getByText('Its own list:')).toBeVisible()
  await versions.getByRole('button', { name: 'The server’s' }).click()
  await versions.getByRole('button', { name: 'Save' }).click()
  await expect(versions.getByText(/The server’s registered versions/)).toBeVisible()

  // a passthrough channel created following the existing upstream: its one follow, auto, unchangeable
  await newChannel(page, 'autoload', 'passthrough', 'corebundle')
  await page.getByRole('button', { name: 'Sources' }).click()
  const follows = page.locator('section', { has: page.getByRole('heading', { name: 'Follows' }) })
  const row = follows.getByRole('row', { name: /upstream:corebundle/ })
  await expect(row.getByText('auto', { exact: true })).toBeVisible()
  await expect(follows.getByRole('button', { name: /Unfollow|Make/ })).toHaveCount(0)
  await expect(follows.getByLabel('Follow a source')).toHaveCount(0)

  // removed: every channel stops following it, the passthrough channel then serves nothing
  await nav(page, 'Upstreams').click()
  await page.getByRole('link', { name: 'corebundle', exact: true }).click()
  await page.getByRole('group', { name: 'upstream actions' }).getByRole('button', { name: 'Remove…' }).click()
  await confirm(page, 'Remove')
  await expect(page.getByRole('heading', { name: 'Upstreams' })).toBeVisible()
})

test("a version placed by hand from an extension's page", async ({ page }) => {
  // relay 1.0, the tenant's, placed into nightly by run.sh: placing it again says so
  await signIn(page, '/ui/server/', 'root')
  await nav(page, 'Tenants').click()
  await page.getByRole('link', { name: 'acme', exact: true }).click()
  await page.getByRole('link', { name: 'nightly', exact: true }).click()
  await page.getByRole('link', { name: 'relay', exact: true }).click()
  await page.getByRole('button', { name: 'Place…' }).click()
  const dialog = page.getByRole('dialog')
  await expect(dialog.getByLabel('Source', { exact: true })).toHaveValue('tenant')
  await dialog.getByLabel('Version', { exact: true }).fill('1.0')
  await confirm(page, 'Place')
  await expect(page.getByRole('status').getByText('1.0 is placed already')).toBeVisible()
})
