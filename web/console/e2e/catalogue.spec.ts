import { expect, test, type Page } from '@playwright/test'

// The catalogue and a channel's rules (spec 0033 phase C). e2e/run.sh set up a publisher key of the
// tenant's, ci, which published geo_tools 0.9 and 1.0 and hello_acme 2.0 into the catalogue as the
// tenant (its own source, tenant:acme; spec 0053 phase 5a-3); the channel nightly, with a day's
// delay, following the tenant's own source, with a manual rule for hello_acme; the tenant's maps 1.0
// and 1.1 added by hand, placed in no channel. Each test stands alone: none reads what another did
// (geo_tools 0.9 is taken back by one test only, and nothing lifts it: a server administrator's).

const pw = (name: string) => process.env[`E2E_PW_${name.toUpperCase()}`] ?? ''

async function signIn(page: Page, path: string, user: string) {
  await page.goto(path)
  await page.getByRole('button', { name: 'Sign in' }).click()
  await page.locator('#username').fill(user)
  await page.locator('#password').fill(pw(user))
  await page.locator('#kc-login').click()
}

const nav = (page: Page, name: string) => page.getByRole('navigation').getByRole('link', { name, exact: true })
const confirm = (page: Page, name: string) => page.getByRole('dialog').getByRole('button', { name, exact: true }).click()
const version = (page: Page, v: string) => page.locator('section').filter({ has: page.getByRole('heading', { name: new RegExp(`^${v.replace('.', '\\.')} `) }) })

test("the catalogue: a version placed by hand within a channel's delay, a build purged", async ({ page }) => {
  // a server administrator, acting as the tenant's administrator: it places (promote) and purges
  await signIn(page, '/ui/server/', 'root')
  await page.getByRole('link', { name: 'acme', exact: true }).click()
  await nav(page, 'Catalogue').click()
  const geo = page.getByRole('row').filter({ has: page.getByRole('link', { name: 'geo_tools', exact: true }) })
  await expect(geo.getByText('tenant:acme')).toBeVisible()
  await expect(geo.getByRole('cell').nth(1).getByText('1.0', { exact: true })).toBeVisible() // its versions, read
  await expect(geo.getByText('held')).toHaveCount(0) // spec 0053 phase 4d: no source's hold
  await geo.getByRole('link', { name: 'geo_tools' }).click()
  await expect(page.getByRole('heading', { name: 'geo_tools', exact: true })).toBeVisible()

  // within nightly's day's delay, which holds automatic placements only: placed by hand at once
  await page.getByRole('group', { name: '1.0 actions' }).getByRole('button', { name: 'Place…' }).click()
  await page.getByRole('dialog').getByLabel('Channel').selectOption('nightly')
  await expect(page.getByRole('dialog').getByLabel(/early/)).toHaveCount(0)
  await confirm(page, 'Place')
  await expect(version(page, '1.0').getByText('nightly', { exact: true })).toBeVisible()

  // the tenant's maps 1.1, placed nowhere: purged
  await nav(page, 'Catalogue').click()
  await page.getByLabel('source').selectOption('tenant:acme')
  await page.getByRole('link', { name: 'maps', exact: true }).click()
  await version(page, '1.1').getByRole('button', { name: 'Purge…' }).click()
  await confirm(page, 'Purge')
  await expect(version(page, '1.1')).toHaveCount(0)
  await expect(version(page, '1.0')).toBeVisible()
})

test("a version of the tenant's own source taken back; a channel's rules: a mode changed, a follow, the hold", async ({ page }) => {
  // a tenant administrator holds no promote here: it places nothing; it takes back its own source's
  // versions, and only a server administrator lifts a take-back (spec 0053 phase 5b-1)
  await signIn(page, '/ui/t/acme/', 'tom')
  await nav(page, 'Catalogue').click()
  const channels = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/v1/tenants/acme/channels' && r.request().method() === 'GET')
  await page.getByRole('row').filter({ hasText: 'tenant:acme' }).getByRole('link', { name: 'geo_tools', exact: true }).click()
  // the entry and the channels read, what the actions are offered by
  await expect(page.getByText('Taken by')).toBeVisible()
  await channels
  await expect(version(page, '1.0')).toBeVisible()
  await expect(page.getByRole('button', { name: 'Place…' })).toHaveCount(0)
  await expect(page.getByRole('group', { name: '1.0 actions' }).getByRole('button', { name: 'Take back…' })).toBeVisible()
  await page.getByRole('group', { name: '0.9 actions' }).getByRole('button', { name: 'Take back…' }).click()
  await expect(page.getByRole('dialog').getByText('Only a server administrator lifts a take-back.')).toBeVisible()
  await page.getByRole('dialog').getByLabel('Reason').fill('CVE-2026-0001')
  await confirm(page, 'Take back')
  // the mark with its reason, and the tenant's own take-backs' rows with who took them back
  await expect(version(page, '0.9').getByText('CVE-2026-0001')).toBeVisible()
  await expect(version(page, '0.9').getByText('a server administrator lifts it')).toBeVisible()
  await expect(version(page, '0.9').getByText('taken back', { exact: true }).first()).toBeVisible()
  const taken = page.getByRole('group', { name: '0.9 actions' })
  await expect(taken.getByRole('button')).toHaveCount(0) // no Take back…, no Place…, no Lift…
  const rows = page.locator('section', { has: page.getByRole('heading', { name: 'Take-backs', exact: true }) })
  await expect(rows.getByRole('row').filter({ hasText: 'CVE-2026-0001' }).first()).toBeVisible()
  await expect(page.getByRole('button', { name: /Lift/ })).toHaveCount(0)

  await nav(page, 'Channels').click()
  await page.getByRole('link', { name: 'nightly', exact: true }).click()
  await page.getByRole('button', { name: 'Sources' }).click()
  const row = page.getByRole('row').filter({ has: page.getByRole('rowheader', { name: 'geo_tools', exact: true }) })
  await expect(row.getByRole('cell').nth(0)).toHaveText('tenant:acme')
  await expect(row.getByText('follow', { exact: true })).toBeVisible() // the follow's rule
  await page.getByRole('group', { name: 'geo_tools source actions' }).getByRole('button', { name: 'Change…' }).click()
  await page.getByRole('dialog').getByLabel('Mode').selectOption('manual')
  await confirm(page, 'Save')
  await expect(row.getByText('manual', { exact: true })).toBeVisible()

  // the follow, unfollowed and followed again (a name it skips is an event, follow.skip: spec 0053
  // phase 4d)
  const follows = page.locator('section', { has: page.getByRole('heading', { name: 'Follows' }) })
  const followed = follows.getByRole('row').filter({ hasText: 'tenant:acme' })
  await expect(followed).toBeVisible()
  await expect(followed.getByText('a rule of the channel names another source')).toHaveCount(0)
  await followed.getByRole('button', { name: 'Unfollow…' }).click()
  await confirm(page, 'Unfollow')
  await expect(follows.getByText('Follows no source.')).toBeVisible()
  await follows.getByLabel('Follow a source').fill('tenant:acme')
  await follows.getByRole('button', { name: 'Follow', exact: true }).click()
  await expect(followed).toBeVisible()

  // the channel's hold (spec 0053: its delay, the one delay), in days as the CLI takes them; back to
  // run.sh's day, which the decision queue's test reads
  const hold = page.getByRole('group', { name: 'channel hold' })
  await expect(hold.getByText('24h', { exact: true })).toBeVisible()
  await hold.getByLabel('new hold').fill('2d')
  await hold.getByRole('button', { name: 'Set hold' }).click()
  await expect(hold.getByText('48h', { exact: true })).toBeVisible()
  await hold.getByLabel('new hold').fill('1d')
  await hold.getByRole('button', { name: 'Set hold' }).click()
  await expect(hold.getByText('24h', { exact: true })).toBeVisible()
})

test("an entry's icon and summary: set by a publisher key, shown; another of the tenant's edited", async ({ page }) => {
  // e2e/run.sh: the key ci set geo_tools' icon and summary with a signed request (spec 0036)
  await signIn(page, '/ui/t/acme/', 'tom')
  await nav(page, 'Catalogue').click()
  const geo = page.getByRole('row').filter({ has: page.getByRole('link', { name: 'geo_tools', exact: true }) })
  await expect(geo.getByText('Geometry tools for maps')).toBeVisible()
  await expect(geo.locator('img')).toHaveAttribute('src', /^blob:/)
  await geo.getByRole('link', { name: 'geo_tools' }).click()
  const geoTitle = page.getByRole('heading', { name: 'geo_tools', exact: true })
  await expect(geoTitle).toBeVisible()
  await expect(page.getByText('Geometry tools for maps')).toBeVisible()
  await expect(geoTitle.locator('img')).toHaveAttribute('width', '64')
  await expect(geoTitle.locator('img')).toHaveAttribute('src', /^blob:/)

  // the tenant's maps, added by hand: a summary and an icon
  await nav(page, 'Catalogue').click()
  await page.getByLabel('source').selectOption('tenant:acme')
  await page.getByRole('link', { name: 'maps', exact: true }).click()
  const mapsIcon = page.getByRole('heading', { name: 'maps', exact: true }).locator('img')
  await page.getByRole('button', { name: 'Edit…' }).click()
  await page.getByRole('dialog').getByLabel('Summary').fill('Maps <b>for</b> the tenant')
  await page.getByRole('dialog').getByLabel('Icon').setInputFiles(process.env.E2E_ICON ?? '')
  await confirm(page, 'Save')
  await expect(page.getByText('Maps <b>for</b> the tenant')).toBeVisible() // text, never markup
  await expect(mapsIcon).toHaveAttribute('src', /^blob:/)
  // the summary alone: the icon stays, sent back by its hash (nothing uploaded)
  await page.getByRole('button', { name: 'Edit…' }).click()
  await page.getByRole('dialog').getByLabel('Summary').fill('Maps for the tenant')
  const put = page.waitForRequest((r) => r.method() === 'PUT' && new URL(r.url()).pathname.endsWith('/extensions/maps/meta'))
  await confirm(page, 'Save')
  const sent = (await put).postDataJSON() as { summary: string; icon: { sha256?: string; data?: string } }
  expect(sent.summary).toBe('Maps for the tenant')
  expect(sent.icon.sha256).toMatch(/^[0-9a-f]{64}$/)
  expect(sent.icon.data).toBeUndefined()
  await expect(page.getByText('Maps for the tenant', { exact: true })).toBeVisible()
  await expect(mapsIcon).toHaveAttribute('src', /^blob:/)
})

// Spec 0053 phase 5c-9 (P46): the home reads the sources the tenant has to do with; the source choice
// offers every source the tenant reads, one the home did not read read on demand: e2e/run.sh's tenant
// orbit holds lens 1.0, which no channel of acme's takes. A channel's Sources tab: the Follow form's
// choices searched, and + Rule… with a source's names. Nothing is saved: no other test sees it.
test('a source the home did not read, chosen and read on demand; a rule offered from it and from a channel', async ({ page }) => {
  await signIn(page, '/ui/t/acme/', 'tom')
  await nav(page, 'Catalogue').click()
  await expect(page.getByText(/as the tenant reads it/)).toBeVisible()
  await expect(page.getByRole('link', { name: 'geo_tools', exact: true }).first()).toBeVisible()
  await expect(page.getByRole('link', { name: 'lens', exact: true })).toHaveCount(0) // not a source the home reads
  const read = page.waitForRequest((r) => new URL(r.url()).pathname === '/api/v1/tenants/acme/catalogue' && new URL(r.url()).searchParams.getAll('source').join() === 'tenant:orbit')
  await page.getByLabel('source').selectOption('tenant:orbit')
  await read
  const row = page.getByRole('row').filter({ has: page.getByRole('link', { name: 'lens', exact: true }) })
  await expect(row.getByText('tenant:orbit')).toBeVisible()
  await expect(page.getByRole('link', { name: 'geo_tools', exact: true })).toHaveCount(0)
  await row.getByRole('button', { name: 'Add a rule for lens in prod' }).click()
  const dialog = page.getByRole('dialog')
  await expect(dialog.getByText('The channel serves lens from tenant:orbit', { exact: false })).toBeVisible()
  await dialog.getByRole('button', { name: 'Cancel' }).click()
  // back to the sources the home reads
  await page.getByLabel('source').selectOption('')
  await expect(page.getByRole('link', { name: 'lens', exact: true })).toHaveCount(0)

  // a channel's Sources tab: the follow choices searched; + Rule… names lens among orbit's names
  await nav(page, 'Channels').click()
  await page.getByRole('link', { name: 'prod', exact: true }).click()
  await page.getByRole('button', { name: 'Sources' }).click()
  const follows = page.locator('section', { has: page.getByRole('heading', { name: 'Follows' }) })
  await follows.getByRole('searchbox', { name: 'Find a source to follow' }).fill('ORB')
  await follows.getByRole('list', { name: 'sources found' }).getByRole('button', { name: 'Follow tenant:orbit: fill the form' }).click()
  await expect(follows.getByLabel('Follow a source')).toHaveValue('tenant:orbit')
  await expect(follows.getByLabel('Follow a source')).toBeFocused()
  await follows.getByLabel('Follow a source').fill('')
  await page.getByRole('button', { name: '+ Rule…' }).click()
  await dialog.getByLabel('Source').selectOption('tenant:orbit')
  await expect(dialog.getByText('1 in the catalogue from tenant:orbit; another may be typed')).toBeVisible()
  await expect(dialog.locator('datalist#rule-names option[value="lens"]')).toHaveCount(1)
  await dialog.getByRole('button', { name: 'Cancel' }).click()
})
