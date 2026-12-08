import { expect, test, type Page } from '@playwright/test'

// Spec 0053 phase 4c: the console's surfaces for phases 4a and 4b. A follow made manual and made
// auto in its row; an upstream with its own DuckDB versions, then the server's; a passthrough channel
// created following that existing DuckDB core upstream, its one follow shown and never changed, and
// once the upstream is removed, following nothing and offered to follow one again. Phase 4d: an
// upstream made in no channel, connected by a channel's follow, and its page naming the channels
// following it.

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
  await expect(versions.getByText(/The server’s release versions/)).toBeVisible()

  // a passthrough channel created following the existing upstream: its one follow, auto, unchangeable
  await newChannel(page, 'autoload', 'passthrough', 'corebundle')
  await page.getByRole('button', { name: 'Sources' }).click()
  const follows = page.locator('section', { has: page.getByRole('heading', { name: 'Follows' }) })
  const row = follows.getByRole('row', { name: /upstream:corebundle/ })
  await expect(row.getByText('auto', { exact: true })).toBeVisible()
  await expect(follows.getByRole('button', { name: /Unfollow|Make/ })).toHaveCount(0)
  await expect(follows.getByLabel('Follow a source')).toHaveCount(0)

  // removed: every channel stops following it; the passthrough channel then follows nothing, and may
  // follow a fit upstream again from its Sources tab
  await nav(page, 'Upstreams').click()
  await page.getByRole('link', { name: 'corebundle', exact: true }).click()
  await page.getByRole('group', { name: 'upstream actions' }).getByRole('button', { name: 'Remove…' }).click()
  await confirm(page, 'Remove')
  await expect(page.getByRole('heading', { name: 'Upstreams' })).toBeVisible()
  await nav(page, 'Channels').click()
  await page.getByRole('link', { name: 'autoload', exact: true }).click()
  await page.getByRole('button', { name: 'Sources' }).click()
  const after = page.locator('section', { has: page.getByRole('heading', { name: 'Follows' }) })
  await expect(after.getByText('Follows no source.')).toBeVisible()
  await expect(after.getByLabel('Follow a source')).toBeVisible()
})

test('an upstream connected by a follow: made in no channel, followed from a channel, its page naming it', async ({ page }) => {
  await signIn(page, '/ui/t/acme/', 'tom')
  // a lazy mirror: it fetches nothing until a channel follows it
  await nav(page, 'Upstreams').click()
  await page.getByRole('button', { name: 'New upstream' }).click()
  await page.getByLabel('Name', { exact: true }).fill('linked')
  await page.getByLabel('Fetch', { exact: true }).selectOption('lazy')
  await page.getByLabel('Extensions').fill('json')
  await page.getByRole('button', { name: 'Add', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'linked' })).toBeVisible()
  const followedBy = page.getByRole('definition').filter({ hasText: /follows? it|fetches nothing/ })
  await expect(followedBy.getByText('no channel follows it', { exact: true })).toBeVisible()
  await expect(followedBy.getByText(/A lazy mirror, it fetches nothing until a channel follows it/)).toBeVisible()

  // prod follows it from its Sources tab, the upstream among the suggestions (manual: nothing placed by itself)
  await nav(page, 'Channels').click()
  await page.getByRole('link', { name: 'prod', exact: true }).click()
  await page.getByRole('button', { name: 'Sources' }).click()
  const follows = page.locator('section', { has: page.getByRole('heading', { name: 'Follows' }) })
  await expect(follows.locator('datalist#follow-choices option[value="upstream:linked"]')).toHaveCount(1)
  await follows.getByLabel('Follow a source').fill('upstream:linked')
  await follows.getByLabel('Follow mode').selectOption('manual')
  await follows.getByRole('button', { name: 'Follow', exact: true }).click()
  await expect(follows.getByRole('row', { name: /upstream:linked/ })).toBeVisible()

  // the upstream's page names prod, linked to its follows
  await nav(page, 'Upstreams').click()
  await page.getByRole('link', { name: 'linked', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'linked' })).toBeVisible()
  const prod = page.getByRole('definition').getByRole('link', { name: 'prod', exact: true })
  await expect(prod).toBeVisible()
  await expect(prod).toHaveAttribute('href', /\/channels\/prod\?tab=sources$/)
  await expect(page.getByText('no channel follows it', { exact: true })).toHaveCount(0)

  // removed: prod stops following it (other tests' prod is as run.sh made it)
  await page.getByRole('group', { name: 'upstream actions' }).getByRole('button', { name: 'Remove…' }).click()
  await confirm(page, 'Remove')
  await expect(page.getByRole('heading', { name: 'Upstreams' })).toBeVisible()
  await nav(page, 'Channels').click()
  await page.getByRole('link', { name: 'prod', exact: true }).click()
  await page.getByRole('button', { name: 'Sources' }).click()
  const after = page.locator('section', { has: page.getByRole('heading', { name: 'Follows' }) })
  await expect(after.getByRole('table').or(after.getByText('Follows no source.')).first()).toBeVisible() // the follows, read
  await expect(after.getByRole('row', { name: /upstream:linked/ })).toHaveCount(0)
})
