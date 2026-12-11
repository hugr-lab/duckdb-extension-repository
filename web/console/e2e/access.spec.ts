import { expect, test, type Page } from '@playwright/test'

// Access and identity forms (spec 0015 phase 2a): e2e/run.sh set up the extension group platform
// (tresor), administered by role:kc|platform-team (gina).

const pw = (name: string) => process.env[`E2E_PW_${name.toUpperCase()}`] ?? ''
const kc = process.env.E2E_KC_URL ?? ''

async function signIn(page: Page, user: string) {
  await page.goto('/ui/t/acme/')
  await page.getByRole('button', { name: 'Sign in' }).click()
  await page.locator('#username').fill(user)
  await page.locator('#password').fill(pw(user))
  await page.locator('#kc-login').click()
}

const nav = (page: Page, name: string) => page.getByRole('navigation').getByRole('link', { name, exact: true })

test('a group, a grant on it, and who may use an extension through it', async ({ page }) => {
  await signIn(page, 'tom')
  await nav(page, 'Groups').click()
  await page.getByRole('link', { name: 'platform', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'platform' })).toBeVisible()

  // a member added by name
  await page.getByLabel('Add extensions by name').fill('hello_acme')
  await page.getByRole('button', { name: /^Add/ }).click()
  await expect(page.getByRole('status')).toHaveText('Added hello_acme.')
  await expect(page.getByRole('rowheader', { name: 'hello_acme', exact: true })).toBeVisible()

  // a grant on the group, to a role
  await page.getByRole('button', { name: 'Grant on this group' }).click()
  await page.getByLabel('Principal').fill('role:kc|analysts')
  await page.getByRole('button', { name: 'Grant', exact: true }).click()
  await expect(page.getByRole('rowheader', { name: /role:kc\|analysts/ })).toBeVisible()

  // a granted group is not deleted: the page says why
  await page.getByRole('button', { name: 'Delete…' }).click()
  await page.getByRole('dialog').getByRole('button', { name: 'Delete' }).click()
  await expect(page.getByText('Grants name this group: revoke them first')).toBeVisible()

  // the extension's page: the role reaches hello_acme through the group, revoked elsewhere
  await nav(page, 'Channels').click()
  await page.getByRole('link', { name: 'prod', exact: true }).click()
  await page.getByRole('link', { name: 'hello_acme', exact: true }).click()
  const row = page.getByRole('row', { name: /role:kc\|analysts/ })
  await expect(row.getByText('through the group')).toBeVisible()
  await expect(row.getByText('install', { exact: true })).toBeVisible()

  // Access: the principal, its grant, revoked
  // (hello_acme stays in platform: each run starts from run.sh's fresh store)
  await nav(page, 'Access').click()
  await page.getByLabel('Find a principal').fill('role:kc|ana')
  await expect(page.getByRole('button', { name: /role:kc\|tenant-admin/ })).toHaveCount(0)
  await page.getByRole('button', { name: /role:kc\|analysts/ }).click()
  await expect(page.getByText('a role', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Revoke…' }).click()
  await page.getByRole('dialog').getByRole('button', { name: 'Revoke' }).click()
  await expect(page.getByText('Nothing granted.')).toBeVisible()
})

test("a group's administrator reads the group without its forms", async ({ page }) => {
  await signIn(page, 'gina')
  await expect(nav(page, 'Groups')).toBeVisible()
  await expect(nav(page, 'Access')).toHaveCount(0)
  await nav(page, 'Groups').click()
  await page.getByRole('link', { name: 'platform', exact: true }).click()
  await expect(page.getByRole('rowheader', { name: 'tresor', exact: true })).toBeVisible()
  await expect(page.getByText('Add extensions by name')).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Delete…' })).toHaveCount(0)
})

test("a publisher key of the tenant's, and an issuer record, added and removed", async ({ page }) => {
  await signIn(page, 'tom')
  await nav(page, 'Publisher keys').click()
  await expect(page.getByRole('heading', { name: 'Publisher keys', exact: true })).toBeVisible()
  // spec 0053 phase 5a-3: the tenant's keys (run.sh registered ci's); what they sign publishes as the tenant
  const keys = page.locator('section', { has: page.getByRole('heading', { name: 'Keys' }) })
  await expect(keys.getByRole('row')).toHaveCount(2) // the header and ci's key
  // spec 0023: the public half of the key CI signs with (internal/auth/testdata/sshsig/ed25519.pub)
  await keys.getByRole('button', { name: '+ Key' }).click()
  await keys.getByLabel('Public key').fill('ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIIvmAKxjbOkVN7MhsYLLHONcPMZXvhAR+JPGbBHEmWgz ci ed25519')
  await keys.getByRole('button', { name: 'Add', exact: true }).click()
  const added = keys.getByRole('row').filter({ hasText: 'SHA256:Sgy25DwrRTLAkDguhRRaw8GtZlp30845vrGw55YFC/U' })
  await expect(added).toBeVisible()
  // removed, taking back what it published since a time (spec 0053 phase 5b-1; none: it published nothing)
  await added.getByRole('button', { name: 'Remove…' }).click()
  await page.getByRole('dialog').getByLabel(/Take back what it published since/).fill('2026-01-01T00:00')
  await page.getByRole('dialog').getByRole('button', { name: 'Remove' }).click()
  await expect(page.getByRole('status').getByText('Took back 0 versions the key published.')).toBeVisible()
  await expect(added).toHaveCount(0)
  await expect(keys.getByRole('row')).toHaveCount(2)

  await nav(page, 'Identity').click()
  await page.getByRole('button', { name: 'Add an issuer' }).click()
  await page.getByLabel('Name').fill('ops2')
  await page.getByLabel('Issuer URL').fill(`${kc}/realms/ops`)
  await page.getByLabel('Required claims').fill('azp=kista-server-console')
  await page.getByRole('button', { name: 'Add', exact: true }).click()
  const card = page.locator('section', { has: page.getByRole('heading', { name: 'ops2' }) })
  await expect(card).toBeVisible()
  await card.getByRole('button', { name: 'Remove…' }).click()
  await page.getByRole('dialog').getByRole('button', { name: 'Remove' }).click()
  await expect(page.getByRole('heading', { name: 'ops2' })).toHaveCount(0)
})
