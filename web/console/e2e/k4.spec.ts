import { expect, test, type Page } from '@playwright/test'

// Console gaps (K4): the tenant's publisher keys and an upstream with no hold (spec 0053 phase 4d: a
// channel's is the one delay; phase 5b-6: an upstream is the server's, in the server area only); a
// build added to the catalogue, its footer read in the browser; the server's
// credentials (run.sh configures one), and a credential row added, checked, changed and removed (spec
// 0053 phase 5c-7); a new channel's first key, active at once; a tenant's navigation in sections and
// the scope switch. The promotion dialog is distribution.spec.ts's (it
// needs a channel's active key).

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

test("no source's hold; the tenant's sections and the switch", async ({ page }) => {
  await signIn(page, '/ui/t/acme/', 'tom')
  const main = page.getByRole('navigation', { name: 'Main' })
  await expect(main.getByRole('group', { name: 'Organisation' }).getByRole('link', { name: 'Publisher keys' })).toBeVisible()
  await expect(main.getByRole('group', { name: 'Audit' }).getByRole('link', { name: 'Events' })).toBeVisible()
  await expect(main.getByRole('link', { name: 'Switch' })).toHaveAttribute('href', '/ui/')
  await nav(page, 'Publisher keys').click()
  await expect(page.getByRole('heading', { name: 'Publisher keys', exact: true })).toBeVisible()
  await expect(page.getByRole('group', { name: 'publisher hold' })).toHaveCount(0)
  // spec 0053 phase 5b-6 (P28): no Upstreams in a tenant's navigation, the server's
  await expect(nav(page, 'Upstreams')).toHaveCount(0)
})

test("a server administrator: an upstream with no hold, credentials, a build added to the catalogue", async ({ page }) => {
  await signIn(page, '/ui/server/', 'root')
  // a mirror made in no channel, fetching eagerly: no hold on its page
  await nav(page, 'Upstreams').click()
  await page.getByRole('button', { name: 'New upstream' }).click()
  await page.getByLabel('Name', { exact: true }).fill('k4mirror')
  await expect(page.getByLabel('Home channel')).toHaveCount(0)
  await page.getByLabel('Extensions').fill('json')
  await page.getByRole('button', { name: 'Add', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'k4mirror' })).toBeVisible()
  await expect(page.getByRole('group', { name: 'upstream hold' })).toHaveCount(0)
  await page.getByRole('group', { name: 'upstream actions' }).getByRole('button', { name: 'Remove…' }).click()
  await confirm(page, 'Remove')
  await expect(page.getByRole('heading', { name: 'Upstreams' })).toBeVisible()

  await expect(nav(page, 'Reserved names')).toHaveCount(0) // spec 0052
  await nav(page, 'Credentials').click()
  await expect(page.getByRole('heading', { name: 'Upstream credentials' })).toBeVisible()
  const cred = page.getByRole('row').filter({ has: page.getByRole('rowheader', { name: 'k4-cred', exact: true }) })
  await expect(cred.getByText('token_file')).toBeVisible()
  await expect(cred.getByText('https://ext.example/acme/')).toBeVisible()
  await expect(cred.getByText('the file')).toBeVisible()
  await expect(page.getByText('e2e-only')).toHaveCount(0)
  // spec 0053 phase 5b-4: the server's client key (upstreams.client_key), its public key to copy
  await expect(page.getByRole('group', { name: 'public key' })).toContainText('-----BEGIN PUBLIC KEY-----')
  await expect(page.getByText(/^sha256:[0-9a-f]{64}$/)).toBeVisible()
  // spec 0053 phase 5c-7: a credential row, signed by run.sh's client key; its token endpoint is
  // Keycloak's (http on loopback, the dev profile), where no client of the name is registered
  await page.getByRole('button', { name: '+ Credential' }).click()
  const add = page.getByRole('form', { name: 'New credential row' })
  await add.getByLabel('Name', { exact: true }).fill('k4-row')
  await add.getByLabel('Prefix', { exact: true }).fill('https://rows.example/acme')
  await add.getByLabel('Token URL').fill(`${process.env.E2E_KC_URL}/realms/ops/protocol/openid-connect/token`)
  await add.getByLabel('Client id').fill('k4-mirror')
  await add.getByRole('button', { name: 'Add', exact: true }).click()
  const row = page.getByRole('row').filter({ has: page.getByRole('rowheader', { name: 'k4-row', exact: true }) })
  await expect(row.getByText('a row')).toBeVisible()
  // checked once added: the endpoint refuses the client
  await expect(row.getByText(/^The token endpoint refuses the client \(it answered 4\d\d (invalid|unauthorized)_client\)/)).toBeVisible()
  await expect(row.getByText(/^Checked /)).toBeVisible()
  // checked again within the endpoint's 30 seconds: the same answer, not asked again, and said so
  await row.getByRole('button', { name: 'Check now' }).click()
  await expect(row.getByText(/^Not asked now: the answer of the request of /)).toBeVisible()
  await row.getByRole('button', { name: 'Change…' }).click()
  const change = page.getByRole('form', { name: 'Change k4-row' })
  await change.getByLabel('Scope').fill('openid')
  await change.getByRole('button', { name: 'Save' }).click()
  await expect(change).toHaveCount(0)
  await row.getByRole('button', { name: 'Remove…' }).click()
  await confirm(page, 'Remove')
  await expect(row).toHaveCount(0)

  // a new channel's first key, active at once by default
  await nav(page, 'Tenants').click()
  await page.getByRole('link', { name: 'acme', exact: true }).click()
  await page.getByRole('link', { name: 'Channels' }).first().click()
  await page.getByRole('button', { name: 'New channel' }).click()
  await page.getByLabel('Name', { exact: true }).fill('k4keys')
  await page.getByRole('button', { name: 'Create' }).click()
  await expect(page.getByRole('heading', { name: 'k4keys' })).toBeVisible()
  await page.getByRole('button', { name: 'Keys' }).click()
  await page.getByLabel("Add the channel's first key").fill('file:k.pem')
  await expect(page.getByLabel('active at once')).toBeChecked()
  await page.getByRole('button', { name: 'Add key' }).click()
  await expect(page.getByRole('cell', { name: 'active', exact: true })).toBeVisible()
  await expect(page.getByText('Active: none')).toHaveCount(0)

  // the footer fills the version and platform, the file name the name
  await nav(page, 'Catalogue').click()
  await page.getByRole('button', { name: 'Add a build…' }).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByLabel('Extension file').setInputFiles(process.env.E2E_EXT ?? '')
  await expect(dialog.getByLabel('Name')).toHaveValue('k4_tool')
  await expect(dialog.getByLabel('Version')).toHaveValue('0.4')
  await expect(dialog.getByLabel('Platform')).toHaveValue('linux_amd64')
  await confirm(page, 'Add')
  await expect(page.getByRole('status').getByText('k4_tool 0.4 (linux_amd64) added')).toBeVisible()
  await expect(page.getByRole('link', { name: 'k4_tool' })).toBeVisible()
})
