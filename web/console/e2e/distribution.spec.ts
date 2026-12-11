import { expect, test, type Page } from '@playwright/test'

// Distribution forms (spec 0015 phase 2b): upstreams, blocks, channels and their DuckDB versions,
// keys, tenants and DuckDB versions. e2e/run.sh made the key file b.pem for a server administrator
// to add.

const pw = (name: string) => process.env[`E2E_PW_${name.toUpperCase()}`] ?? ''

async function signIn(page: Page, path: string, user: string) {
  await page.goto(path)
  await page.getByRole('button', { name: 'Sign in' }).click()
  await page.locator('#username').fill(user)
  await page.locator('#password').fill(pw(user))
  await page.locator('#kc-login').click()
}

// Each test stands alone: none reads what another made (the server's test makes its own channel).

/** The server's Upstreams page (spec 0053 phase 5b-6: an upstream is the server's). */
async function upstreams(page: Page) {
  await signIn(page, '/ui/server/', 'root')
  await nav(page, 'Upstreams').click()
}

const nav = (page: Page, name: string) => page.getByRole('navigation').getByRole('link', { name, exact: true })
const confirm = (page: Page, name: string) => page.getByRole('dialog').getByRole('button', { name, exact: true }).click()

test('an upstream: added, an allowlist entry, a dry run requested, removed', async ({ page }) => {
  await upstreams(page)
  await page.getByRole('button', { name: 'New upstream' }).click()
  await page.getByLabel('Name', { exact: true }).fill('core')
  await page.getByLabel('Extensions').fill('json')
  await page.getByRole('button', { name: 'Add', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'core' })).toBeVisible()
  await expect(page.getByRole('rowheader', { name: 'json', exact: true })).toBeVisible()

  const allow = page.locator('section', { has: page.getByRole('heading', { name: 'Allowlist' }) })
  await allow.getByLabel('Name', { exact: true }).fill('parquet')
  await allow.getByRole('button', { name: 'Add', exact: true }).click()
  await expect(page.getByRole('rowheader', { name: 'parquet', exact: true })).toBeVisible()
  await page.getByLabel('Find an entry').fill('par')
  await expect(page.getByRole('rowheader', { name: 'json', exact: true })).toHaveCount(0)
  await expect(page.getByRole('rowheader', { name: 'parquet', exact: true })).toBeVisible()

  // a dry run is requested; a running kista serve takes it (and, offline, fails it fast)
  const actions = page.getByRole('group', { name: 'upstream actions' })
  await actions.getByRole('button', { name: 'Dry run' }).click()
  await confirm(page, 'Run')
  await expect(page.getByText('a dry run is requested').or(page.getByText('running', { exact: true })).or(page.locator('.chip', { hasText: 'dry run' })).first()).toBeVisible()

  await actions.getByRole('button', { name: 'Remove…' }).click()
  await confirm(page, 'Remove')
  await expect(page.getByRole('heading', { name: 'Upstreams' })).toBeVisible()
  await expect(page.getByRole('link', { name: 'core', exact: true })).toHaveCount(0)
})

test('a lazy mirror (spec 0032): an eager entry, the cells not asked for, made eager and lazy again', async ({ page }) => {
  await upstreams(page)
  await page.getByRole('button', { name: 'New upstream' }).click()
  await page.getByLabel('Name', { exact: true }).fill('lazycore')
  await page.getByLabel('Fetch', { exact: true }).selectOption('lazy')
  await page.getByLabel('Extensions').fill('json')
  await page.getByRole('button', { name: 'Add', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'lazycore' })).toBeVisible()
  await expect(page.getByRole('definition').filter({ hasText: /^mirror, lazy$/ })).toBeVisible()

  const allow = page.locator('section', { has: page.getByRole('heading', { name: 'Allowlist' }) })
  await allow.getByLabel('Name', { exact: true }).fill('parquet')
  await allow.getByLabel(/eager \(a lazy mirror/).check()
  await allow.getByRole('button', { name: 'Add', exact: true }).click()
  await expect(allow.getByRole('cell', { name: 'eagerly' })).toBeVisible()
  await expect(allow.getByRole('cell', { name: 'when asked for' })).toBeVisible()

  // json's cells nobody asked for: offered, not fetched
  const cells = page.locator('section', { has: page.getByRole('heading', { name: 'Cells' }) })
  await cells.getByRole('button', { name: 'not asked yet' }).click()
  await expect(cells.getByRole('rowheader', { name: 'json', exact: true }).first()).toBeVisible()

  const actions = page.getByRole('group', { name: 'upstream actions' })
  await expect(actions.getByRole('button', { name: 'Fetch now' })).toBeVisible()
  await actions.getByRole('button', { name: 'Make eager' }).click()
  await confirm(page, 'Make eager')
  await expect(page.getByRole('definition').filter({ hasText: /^mirror$/ })).toBeVisible()
  await expect(actions.getByRole('button', { name: 'Sync now' })).toBeVisible()
  await actions.getByRole('button', { name: 'Make lazy' }).click()
  await confirm(page, 'Make lazy')
  await expect(page.getByRole('definition').filter({ hasText: /^mirror, lazy$/ })).toBeVisible()

  await actions.getByRole('button', { name: 'Remove…' }).click()
  await confirm(page, 'Remove')
  await expect(page.getByRole('heading', { name: 'Upstreams' })).toBeVisible()
})

test("no revocations (spec 0053 phase 5b-1): a remote's are never read or applied; a cell refused as taken back is listed", async ({ page }) => {
  await upstreams(page)
  await page.getByRole('button', { name: 'New upstream' }).click()
  await page.getByLabel('Name', { exact: true }).fill('air')
  await page.getByLabel('Mode').selectOption('bundle')
  await page.getByLabel('Extensions').fill('json')
  await expect(page.getByLabel(/revocations/)).toHaveCount(0) // no switch to set
  await page.getByRole('button', { name: 'Add', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'air' })).toBeVisible()

  await expect(page.getByRole('heading', { name: 'Revocations' })).toHaveCount(0)
  const cells = page.locator('section', { has: page.getByRole('heading', { name: 'Cells' }) })
  await cells.getByRole('button', { name: 'taken back', exact: true }).click()
  await expect(cells.getByText('No cells taken back.')).toBeVisible()

  await page.getByRole('group', { name: 'upstream actions' }).getByRole('button', { name: 'Remove…' }).click()
  await confirm(page, 'Remove')
  await expect(page.getByRole('heading', { name: 'Upstreams' })).toBeVisible()
})

test("an upstream's channels (spec 0053 phase 5c-8): a channel following it listed, opening its Sources tab; the removal's confirmation counts it", async ({ page }) => {
  await upstreams(page)
  await page.getByRole('button', { name: 'New upstream' }).click()
  await page.getByLabel('Name', { exact: true }).fill('takers')
  await page.getByLabel('Mode').selectOption('bundle') // nothing runs
  await page.getByLabel('Extensions').fill('json')
  await page.getByRole('button', { name: 'Add', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'takers' })).toBeVisible()
  const card = page.locator('section', { has: page.getByRole('heading', { name: 'Channels', exact: true }) })
  await expect(card.getByText(/^No channel takes it/)).toBeVisible()

  // acme's epsilon, this test's own channel, follows it from its Sources tab
  await nav(page, 'Tenants').click()
  await page.getByRole('link', { name: 'acme', exact: true }).click()
  await page.getByRole('link', { name: 'Channels' }).first().click()
  await page.getByRole('button', { name: 'New channel' }).click()
  await page.getByLabel('Name', { exact: true }).fill('epsilon')
  await page.getByRole('button', { name: 'Create' }).click()
  await expect(page.getByRole('heading', { name: 'epsilon' })).toBeVisible()
  await page.getByRole('button', { name: 'Sources' }).click()
  const follows = page.locator('section', { has: page.getByRole('heading', { name: 'Follows' }) })
  await follows.getByLabel('Follow a source').fill('upstream:takers')
  await follows.getByRole('button', { name: 'Follow', exact: true }).click()
  await expect(follows.getByRole('row', { name: /upstream:takers/ })).toBeVisible()

  // the upstream's page lists it, with its follow, and opens it on its Sources tab in acme
  await nav(page, 'Upstreams').click()
  await page.getByRole('link', { name: 'takers', exact: true }).click()
  const row = card.getByRole('row').filter({ has: page.getByRole('rowheader', { name: 'acme', exact: true }) })
  await expect(row.getByRole('link', { name: 'epsilon', exact: true })).toBeVisible()
  await expect(row.getByText('auto', { exact: true })).toBeVisible()
  await row.getByRole('link', { name: 'epsilon', exact: true }).click()
  await expect(page).toHaveURL(/\/tenants\/acme\/channels\/epsilon\?tab=sources$/)
  await expect(follows.getByRole('row', { name: /upstream:takers/ })).toBeVisible()

  // the removal's confirmation counts the channels taking it; the follow ends with it
  await nav(page, 'Upstreams').click()
  await page.getByRole('link', { name: 'takers', exact: true }).click()
  await page.getByRole('group', { name: 'upstream actions' }).getByRole('button', { name: 'Remove…' }).click()
  await expect(page.getByRole('dialog').getByText('Taken by 1 channel of 1 tenant: 1 follows it.')).toBeVisible()
  await confirm(page, 'Remove')
  await expect(page.getByRole('heading', { name: 'Upstreams' })).toBeVisible()
  await expect(page.getByRole('link', { name: 'takers', exact: true })).toHaveCount(0)
})

test('a body blocked and unblocked; a channel created with a DuckDB version', async ({ page }) => {
  await signIn(page, '/ui/t/acme/', 'tom')
  await nav(page, 'Blocks').click()
  const hash = 'ab'.repeat(32)
  await page.getByLabel('Body hash').fill(hash)
  await page.getByLabel('Reason').fill('e2e')
  await page.getByRole('button', { name: 'Block…' }).click()
  await confirm(page, 'Block')
  await expect(page.getByRole('rowheader', { name: hash })).toBeVisible()
  await page.getByRole('button', { name: 'Unblock…' }).click()
  await confirm(page, 'Unblock')
  await expect(page.getByText('Nothing blocked.')).toBeVisible()

  await nav(page, 'Channels').click()
  await page.getByRole('button', { name: 'New channel' }).click()
  await page.getByLabel('Name').fill('beta')
  await page.getByRole('button', { name: 'Create' }).click()
  await expect(page.getByRole('heading', { name: 'beta' })).toBeVisible()
  await page.getByLabel('DuckDB version to serve').selectOption('v2.0.0')
  await page.getByRole('button', { name: 'Add', exact: true }).click()
  await expect(page.getByRole('button', { name: 'stop serving v2.0.0' })).toBeVisible()
})

test("a tenant's limits, read only (spec 0038)", async ({ page }) => {
  await signIn(page, '/ui/t/acme/', 'tom')
  await nav(page, 'Limits').click()
  // spec 0053 phase 5a-2: channels is the one limit; its default at the ceiling
  await expect(page.getByRole('rowheader', { name: 'Channels', exact: true })).toBeVisible()
  await expect(page.getByRole('rowheader', { name: 'Bytes', exact: true })).toHaveCount(0)
  await expect(page.getByRole('row', { name: /Channels/ }).getByText('1000')).toBeVisible()
})

test("a name's source in a channel: shown, cleared, switched back (specs 0031, 0033)", async ({ page }) => {
  await signIn(page, '/ui/t/acme/', 'tom')
  await nav(page, 'Channels').click()
  await page.getByRole('link', { name: 'prod', exact: true }).click()
  await page.getByRole('button', { name: 'Sources' }).click()
  const row = page.getByRole('row').filter({ has: page.getByRole('rowheader', { name: 'hello_acme', exact: true }) })
  const source = row.getByRole('cell').nth(0)
  await expect(source).toHaveText('tenant:acme') // spec 0053 phase 5a-3: the tenant's own source, by its name
  const actions = page.getByRole('group', { name: 'hello_acme source actions' })
  await actions.getByRole('button', { name: 'Clear…' }).click()
  await confirm(page, 'Clear')
  await expect(row.getByText('none: nothing is served')).toBeVisible()
  await actions.getByRole('button', { name: 'Change…' }).click()
  // a source that does not exist is refused, as the API words it (spec 0053 phase 5b-5: any tenant's
  // source resolves)
  await page.getByRole('dialog').getByLabel('Source').fill('upstream:nope')
  await confirm(page, 'Save')
  await expect(page.getByText(/"upstream:nope" is no source/)).toBeVisible()
  await expect(source).toHaveText('none: nothing is served')
  await actions.getByRole('button', { name: 'Change…' }).click()
  await page.getByRole('dialog').getByLabel('Source').fill('tenant:acme')
  await confirm(page, 'Save')
  await expect(source).toHaveText('tenant:acme')
  // the release list says whose each release is
  await page.getByRole('button', { name: 'All releases' }).click()
  await expect(page.getByRole('row').filter({ hasText: 'hello_acme' }).getByText('tenant:acme', { exact: true }).first()).toBeVisible()
})

test('a server administrator: a tenant created, suspended and resumed; a version; a key added and activated', async ({ page }) => {
  await signIn(page, '/ui/server/', 'root')
  await page.getByRole('button', { name: 'New tenant' }).click()
  await page.getByLabel('Name', { exact: true }).fill('gamma')
  await page.getByRole('button', { name: 'Create' }).click()
  await expect(page.getByRole('heading', { name: 'gamma' })).toBeVisible()
  await page.getByRole('button', { name: 'Suspend…' }).click()
  await confirm(page, 'Suspend')
  await expect(page.getByText('suspended', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Resume…' }).click()
  await confirm(page, 'Resume')
  await expect(page.getByText('active', { exact: true }).first()).toBeVisible()

  await nav(page, 'DuckDB versions').click()
  await page.getByLabel('Version').fill('v2.1.0')
  await page.getByLabel('Maximum C APIs').fill('v1.5.6')
  await expect(page.getByLabel('Core extensions')).toHaveCount(0) // spec 0052: a version takes no names
  await page.getByRole('button', { name: 'Add', exact: true }).click()
  await expect(page.getByRole('rowheader', { name: 'v2.1.0' })).toBeVisible()

  // a channel of its own in acme, delta, serving v2.0.0: a key added by signer reference, then
  // activated (moved to by links: a reload would drop the session, which lives in memory only)
  await nav(page, 'Tenants').click()
  await page.getByRole('link', { name: 'acme', exact: true }).click()
  await page.getByRole('link', { name: 'Channels' }).first().click()
  await page.getByRole('button', { name: 'New channel' }).click()
  await page.getByLabel('Name', { exact: true }).fill('delta')
  await page.getByRole('button', { name: 'Create' }).click()
  await expect(page.getByRole('heading', { name: 'delta' })).toBeVisible()
  await page.getByLabel('DuckDB version to serve').selectOption('v2.0.0')
  await page.getByRole('button', { name: 'Add', exact: true }).click()
  await expect(page.getByRole('button', { name: 'stop serving v2.0.0' })).toBeVisible()
  await page.getByRole('button', { name: 'Keys' }).click()
  // a channel's first key may be active at once (K4); here it starts trusted, to be activated
  await page.getByLabel("Add the channel's first key").fill('file:b.pem')
  await page.getByLabel('active at once').uncheck()
  await page.getByRole('button', { name: 'Add key' }).click()
  await expect(page.getByText('trusted', { exact: true })).toBeVisible()
  // a key trusted for less than a week is refused, as the API words it; a server administrator forces
  await page.getByRole('button', { name: 'Activate…' }).click()
  await confirm(page, 'Activate')
  await expect(page.getByText(/too soon/)).toBeVisible()
  await page.getByRole('button', { name: 'Activate…' }).click()
  await page.getByRole('dialog').getByLabel(/force/).check()
  await confirm(page, 'Activate')
  await expect(page.getByRole('cell', { name: 'active', exact: true })).toBeVisible()

  // K4: vault 1.0 (the key's publication, checked) promoted from prod to delta, which now signs and serves v2.0.0
  await page.getByRole('link', { name: 'Channels' }).first().click()
  await page.getByRole('link', { name: 'prod', exact: true }).click()
  await page.getByRole('link', { name: 'vault', exact: true }).click()
  await page.getByRole('button', { name: 'Promote…' }).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByLabel('To channel').selectOption('delta')
  await expect(dialog.getByLabel('Version', { exact: true })).toHaveValue('1.0')
  await confirm(page, 'Promote')
  await expect(page.getByRole('status').getByText('1.0 promoted to delta')).toBeVisible()
})
