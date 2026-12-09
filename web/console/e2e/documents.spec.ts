import { expect, test, type Page } from '@playwright/test'

// Spec 0053 phase 5b-2: a document is its writer's, and a report the server's to write. A server
// administrator posts a report about the tenant's own build of hello_acme 1.0 (the catalogue's route,
// with a token from Keycloak by password, sent from the console's origin); the tenant's administrator
// sees it on the release's Reports card, written by the server, its page viewable, and can neither
// hide nor remove it, nor attach a report of its own. e2e/run.sh placed hello_acme 1.0 in prod.

const pw = (name: string) => process.env[`E2E_PW_${name.toUpperCase()}`] ?? ''
const kc = process.env.E2E_KC_URL ?? ''

async function serverToken() {
  const form = new URLSearchParams({ grant_type: 'password', client_id: 'kista-server-console', username: 'root', password: pw('root'), scope: 'openid' })
  const r = await fetch(`${kc}/realms/ops/protocol/openid-connect/token`, { method: 'POST', body: form })
  expect(r.ok).toBe(true)
  return (await r.json()).access_token as string
}

async function signInTenant(page: Page, user: string) {
  await page.goto('/ui/t/acme/')
  await page.getByRole('button', { name: 'Sign in' }).click()
  await page.locator('#username').fill(user)
  await page.locator('#password').fill(pw(user))
  await page.locator('#kc-login').click()
}

test("a report the server wrote is the tenant's to read, not to change", async ({ page }) => {
  const token = await serverToken()
  const title = `Review ${Date.now()}`
  await page.goto('/ui/') // the API's origin, for the requests below
  const release = await page.evaluate(async ({ token, title }) => {
    const h = { Authorization: `Bearer ${token}` }
    const rs = await (await fetch('/api/v1/tenants/acme/channels/prod/extensions/hello_acme/releases', { headers: h })).json()
    const r = rs.releases.find((x: { version: string }) => x.version === '1.0')
    const doc = JSON.stringify({ envelope: 'kista.report.v1', report: 'rep-e2e', issue: 1, issued_at: '2026-12-09T10:00:00Z', depth: 'static',
      subject: { bodies: [{ hash: r.body_hash, read: true }] }, html: '<h1>The server read it</h1>' })
    const q = new URLSearchParams({ body_hash: r.body_hash, kind: 'report' })
    const posted = await fetch(`/api/v1/catalogue/tenant:acme/extensions/hello_acme/attachments?${q}`, { method: 'POST', body: doc,
      headers: { ...h, 'Content-Type': 'application/vnd.kista.report+json', 'Kista-Title': encodeURIComponent(title) } })
    return { id: r.id as string, status: posted.status }
  }, { token, title })
  expect(release.status).toBe(201)

  // the console keeps its session in memory: in-app navigation from here
  await signInTenant(page, 'tom')
  await page.getByRole('link', { name: 'prod' }).click()
  await expect(page.getByRole('heading', { name: 'prod' })).toBeVisible()
  await page.getByRole('link', { name: 'hello_acme' }).click()
  await page.getByRole('table').getByRole('link', { name: '1.0', exact: true }).first().click()
  await expect(page).toHaveURL(new RegExp(`/releases/hello_acme/${release.id}$`))
  await expect(page.getByRole('heading', { name: /^hello_acme / })).toBeVisible()
  const row = page.getByRole('row', { name: new RegExp(title) })
  await expect(row.getByRole('cell', { name: 'the server', exact: true })).toBeVisible()
  await expect(row.getByRole('button', { name: 'Download' })).toBeVisible()
  await expect(row.getByRole('button', { name: 'Remove' })).toHaveCount(0)
  await expect(row.getByRole('button', { name: /readers/ })).toHaveCount(0)
  await row.getByRole('button', { name: 'View page' }).click()
  await expect(page.getByRole('group', { name: "The server's report's page" })).toBeVisible()
  // the tenant attaches documents of its own build, never a report
  await page.getByRole('button', { name: 'Attach' }).click()
  const kinds = await page.getByLabel('Kind').locator('option').allTextContents()
  expect(kinds).toContain('sbom')
  expect(kinds).not.toContain('report')
})
