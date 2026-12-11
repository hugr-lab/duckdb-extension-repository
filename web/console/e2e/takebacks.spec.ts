import { expect, test, type Page } from '@playwright/test'

// Spec 0053 phase 5c-8: the server's Take-backs page. e2e/run.sh added compass 1.0 to the catalogue
// as the tenant's own (tenant:acme), which no other spec reads: a server administrator takes it back
// on the page and lifts it, and the tenant's administrator sees the mark come, with its reason, and go.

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

/** compass's entry page, read again from the catalogue (the session lives in memory: moved to by links). */
async function compass(page: Page) {
  await nav(page, 'Catalogue').click()
  await page.getByRole('row').filter({ hasText: 'tenant:acme' }).getByRole('link', { name: 'compass', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'compass', exact: true })).toBeVisible()
}

test("a server administrator takes a version back and lifts it; the tenant's mark comes and goes", async ({ page, browser }) => {
  const reason = `e2e take-back ${Date.now()}`
  // the tenant's administrator, in a session of its own
  const tom = await (await browser.newContext()).newPage()
  await signIn(tom, '/ui/t/acme/', 'tom')
  await compass(tom)
  await expect(version(tom, '1.0').getByText('available', { exact: true }).first()).toBeVisible()

  await signIn(page, '/ui/server/', 'root')
  await nav(page, 'Take-backs').click()
  await expect(page.getByRole('heading', { name: 'Take-backs', exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Take back…' }).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByLabel('Source').fill('tenant:acme')
  await dialog.getByLabel('Extension').fill('compass')
  await dialog.getByLabel('Version').fill('1.0')
  await dialog.getByLabel('Reason').fill(reason)
  await confirm(page, 'Take back')
  await expect(page.getByRole('status').getByText('compass 1.0 of tenant:acme taken back: 1 build served and placed nowhere.')).toBeVisible()

  // narrowed to it: the version's rows (its build's and its own) as one line
  const filter = page.locator('form').filter({ has: page.getByRole('button', { name: 'Show', exact: true }) })
  await filter.getByLabel('Source').fill('tenant:acme')
  await filter.getByLabel('Extension').fill('compass')
  await filter.getByRole('button', { name: 'Show', exact: true }).click()
  const line = page.getByRole('row').filter({ has: page.getByRole('group', { name: 'tenant:acme compass 1.0 actions' }) })
  await expect(line).toHaveCount(1)
  await expect(line.getByText(reason)).toBeVisible()
  await expect(line.getByText('1 build:')).toBeVisible()

  // the tenant's administrator: the mark, with the reason
  await compass(tom)
  await expect(version(tom, '1.0').getByText('taken back', { exact: true }).first()).toBeVisible()
  await expect(version(tom, '1.0').getByText(reason).first()).toBeVisible()
  await expect(version(tom, '1.0').getByText('a server administrator lifts it')).toBeVisible()

  // lifted: its line gone, served again
  await line.getByRole('button', { name: 'Lift…' }).click()
  await expect(dialog.getByText('Builds of the version may be published into the catalogue again.')).toBeVisible()
  await confirm(page, 'Lift')
  await expect(page.getByRole('status').getByText('The take-back of compass 1.0 of tenant:acme is lifted: 1 build served again.')).toBeVisible()
  await expect(page.getByText('No take-backs of that source and extension.')).toBeVisible()

  await compass(tom)
  await expect(version(tom, '1.0').getByText('available', { exact: true }).first()).toBeVisible()
  await expect(tom.getByText(reason)).toHaveCount(0)
  await expect(version(tom, '1.0').getByText('taken back', { exact: true })).toHaveCount(0)
})
