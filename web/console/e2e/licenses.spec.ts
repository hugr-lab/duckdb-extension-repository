import { expect, test, type Page } from '@playwright/test'

// Licences and usage in the console (spec 0012 phase 1d). e2e/run.sh published vault with a key
// block declaring the licence vectors' test-only key, as the publisher vault-ci (spec 0021), and
// vault 1.1 with the same key into the catalogue as the publisher vault-dist (spec 0035: two entries
// declaring it), signed a 20-day licence for vault (E2E_LICENSE), and serves another repository's
// .well-known (E2E_REPO_URL, its key E2E_REPO_KEY). plain-ci is the tenant's own publisher, its
// builds declaring no key. run.sh stored the licence in vault-dist's entry.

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

/** Picks the licence file and, among the entries its key is live for, one. */
async function pickInto(page: Page, entry: string) {
  await page.getByLabel('licence file').setInputFiles(process.env.E2E_LICENSE ?? '')
  await page.getByRole('radiogroup', { name: 'entry' }).getByRole('radio', { name: entry }).check()
}

test('a licence: imported from a file into an entry, its claims read, made public, removed', async ({ page }) => {
  await signIn(page, '/ui/t/acme/', 'tom')
  await nav(page, 'Licences').click()
  await expect(page.getByText('No upstream relays licences.')).toBeVisible()
  const inEntry = (entry: string) => page.getByRole('row').filter({ has: page.getByRole('cell', { name: entry, exact: true }) })
  await expect(page.getByRole('row', { name: /^vault pro/ })).toHaveCount(1)
  // spec 0035: the key, live for two entries
  const keys = page.locator('section', { has: page.getByRole('heading', { name: 'Licence keys' }) })
  const vaultKey = keys.getByRole('row', { name: /vault/ })
  await expect(vaultKey.getByText(/publisher vault-ci \(1 build\)/)).toBeVisible()
  await expect(vaultKey.getByText(/publisher vault-dist \(1 build\)/)).toBeVisible()

  // the dialog lists both entries, each with its kind, and preselects neither
  await page.getByLabel('licence file').setInputFiles(process.env.E2E_LICENSE ?? '')
  await expect(page.getByText('plan pro, held by Acme Test')).toBeVisible()
  const entries = page.getByRole('radiogroup', { name: 'entry' })
  await expect(entries.getByText('several declare its key, choose one')).toBeVisible()
  await expect(entries.getByRole('radio', { name: 'publisher:vault-ci' })).not.toBeChecked()
  await expect(entries.getByRole('radio', { name: 'publisher:vault-dist' })).not.toBeChecked()
  await expect(page.getByRole('button', { name: 'Import', exact: true })).toBeDisabled()
  // an entry whose builds do not declare the key: sent, and kista's refusal shown
  await entries.getByRole('radio', { name: 'another entry' }).check()
  await entries.getByRole('textbox', { name: 'other entry' }).fill('publisher:plain-ci')
  const sent = page.waitForRequest((r) => r.method() === 'POST' && r.url().includes('/licenses?source=publisher%3Aplain-ci'))
  await page.getByRole('button', { name: 'Import', exact: true }).click()
  await sent
  await expect(page.getByRole('alert')).toContainText('kid_untrusted')
  await expect(page.getByRole('row', { name: /^vault pro/ })).toHaveCount(1)

  // into vault-ci's entry: ?source= sent
  await entries.getByRole('radio', { name: 'publisher:vault-ci' }).check()
  const into = page.waitForRequest((r) => r.method() === 'POST' && r.url().includes('/licenses?source=publisher%3Avault-ci'))
  await page.getByRole('button', { name: 'Import', exact: true }).click()
  await into
  const row = inEntry('publisher:vault-ci')
  await expect(row.getByText('expires in 20 days')).toBeVisible()
  await expect(row.getByText('valid', { exact: true })).toBeVisible()
  await expect(row.getByRole('cell', { name: 'publisher:vault-ci', exact: true })).toBeVisible()
  await expect(page.getByRole('columnheader', { name: 'Entry' })).toBeVisible()
  await expect(page.getByRole('columnheader', { name: 'Of' })).toHaveCount(0)
  await expect(row.getByText('no live build of its entry declares its key')).toHaveCount(0)

  // opened on import: its claims and limits
  await expect(page.getByRole('cell', { name: 'max_attached_sources' })).toBeVisible()
  await expect(page.getByText('lic-e2e')).toBeVisible()
  await expect(page.getByText(/accepts a licence only when its own key block holds the key/)).toBeVisible()

  // the same file again, into the same entry, replaces it after a confirmation
  await pickInto(page, 'publisher:vault-ci')
  await expect(page.getByText('It replaces the licence stored for vault in publisher:vault-ci (imported).')).toBeVisible()
  await page.getByRole('button', { name: 'Replace…' }).click()
  await confirm(page, 'Replace')
  await expect(page.getByLabel('licence file')).toHaveValue('')
  await expect(page.getByRole('button', { name: 'Import', exact: true })).toBeDisabled()

  // no entry lists the key of a licence for tresor: named by hand, sent, and kista's refusal shown
  await page.getByLabel('licence file').setInputFiles(process.env.E2E_LICENSE_NOKEY ?? '')
  await expect(page.getByText("No entry's live builds declare this licence's key")).toBeVisible()
  await page.getByLabel('Into the entry').fill('publisher:vault-ci')
  await page.getByRole('button', { name: 'Import', exact: true }).click()
  await expect(page.getByRole('alert')).toContainText('kid_untrusted')
  await page.getByLabel('licence file').setInputFiles([])

  // tom makes vault-ci's licence public
  await page.getByRole('button', { name: 'Make public' }).click()
  await confirm(page, 'Make public')
  await expect(row.getByText('public', { exact: true })).toBeVisible()
  await expect(page.getByText(/and can copy it/)).toBeVisible()

  await page.getByRole('button', { name: 'Remove…' }).click()
  await confirm(page, 'Remove')
  await expect(row).toHaveCount(0)
  await expect(page.getByRole('row', { name: /^vault pro/ })).toHaveCount(1) // vault-dist's stays
})

test('a repository upstream added and removed; the Usage tab', async ({ page }) => {
  await signIn(page, '/ui/t/acme/', 'tom')
  await nav(page, 'Upstreams').click()
  await page.getByRole('button', { name: 'New upstream' }).click()
  await page.getByRole('group', { name: 'source' }).getByRole('button', { name: 'Another repository' }).click()
  await page.getByLabel('Name', { exact: true }).fill('org')
  await page.getByLabel('Into channel').selectOption('prod')
  await page.getByLabel('Mode').selectOption('pull-through')
  await page.getByLabel('Repository prefix').fill(process.env.E2E_REPO_URL ?? '')
  await page.getByLabel('Pinned keys').fill(process.env.E2E_REPO_KEY ?? '')
  await page.getByLabel('Extensions').fill('hello_org')
  await page.getByRole('button', { name: 'Add', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'org' })).toBeVisible()

  await page.getByRole('group', { name: 'upstream actions' }).getByRole('button', { name: 'Remove…' }).click()
  await confirm(page, 'Remove')
  await expect(page.getByRole('heading', { name: 'Upstreams' })).toBeVisible()

  await nav(page, 'Statistics').click()
  await page.getByRole('group', { name: 'statistics' }).getByRole('button', { name: 'Usage' }).click()
  await expect(page.getByText('No usage reported in this range.')).toBeVisible()
  await expect(page.getByText(/Without a licence: reported with any status but valid or grace/)).toBeVisible()
})
