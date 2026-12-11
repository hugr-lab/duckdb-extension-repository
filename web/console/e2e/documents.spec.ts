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

const nav = (page: Page, name: string) => page.getByRole('navigation').getByRole('link', { name, exact: true })

/** lens's entry page, from the catalogue's source choice (orbit's source is read on demand: no channel
 * of acme's takes it), and its group saying whether orbit's documents are shown in acme. */
async function lens(page: Page) {
  await nav(page, 'Catalogue').click()
  await page.getByLabel('source').selectOption('tenant:orbit')
  await page.getByRole('link', { name: 'lens', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'lens', exact: true })).toBeVisible()
  return page.getByRole('group', { name: "tenant:orbit's documents" })
}

// Spec 0053 phase 5c-9 (P43): e2e/run.sh made tenant orbit, whose own source holds lens 1.0, in no
// channel of acme's. The server writes a report about it; a server administrator, in the server's view
// of acme, shows orbit's documents of lens to acme on the entry's page, then hides them; acme's
// administrator, in a session of his own, reads the state there and sees the report only meanwhile.
test("a server administrator shows another source's documents to a tenant, whose administrator reads the state", async ({ page, browser }) => {
  const token = await serverToken()
  const title = `Orbit review ${Date.now()}`
  await page.goto('/ui/')
  const posted = await page.evaluate(async ({ token, title }) => {
    const h = { Authorization: `Bearer ${token}` }
    const e = await (await fetch('/api/v1/tenants/acme/catalogue/tenant:orbit/extensions/lens', { headers: h })).json()
    const hash = e.versions[0].builds[0].body_hash as string
    const doc = JSON.stringify({ envelope: 'kista.report.v1', report: 'rep-orbit', issue: 1, issued_at: '2026-12-11T10:00:00Z', depth: 'static',
      subject: { bodies: [{ hash, read: true }] }, html: '<h1>The server read lens</h1>' })
    const q = new URLSearchParams({ body_hash: hash, kind: 'report' })
    const r = await fetch(`/api/v1/catalogue/tenant:orbit/extensions/lens/attachments?${q}`, { method: 'POST', body: doc,
      headers: { ...h, 'Content-Type': 'application/vnd.kista.report+json', 'Kista-Title': encodeURIComponent(title) } })
    return r.status
  }, { token, title })
  expect(posted).toBe(201)

  // acme's administrator: not shown, no switch, the report not listed
  const tom = await (await browser.newContext()).newPage()
  await signInTenant(tom, 'tom')
  let toms = await lens(tom)
  await expect(toms.getByRole('status')).toHaveText(/^Its documents are not shown in acme/)
  await expect(toms.getByRole('button')).toHaveCount(0)
  // the Reports card read (its empty state) before the report's absence is asserted
  const reportsOf = (p: Page) => p.locator('section', { has: p.getByRole('heading', { name: 'Reports', exact: true }) })
  await expect(reportsOf(tom).getByText('No documents.')).toBeVisible()
  await expect(tom.getByText(title)).toHaveCount(0)

  // the server administrator shows them, from the server's view of acme
  await page.goto('/ui/server/')
  await page.getByRole('button', { name: 'Sign in' }).click()
  await page.locator('#username').fill('root')
  await page.locator('#password').fill(pw('root'))
  await page.locator('#kc-login').click()
  await page.getByRole('link', { name: 'acme', exact: true }).click()
  const roots = await lens(page)
  await expect(roots.getByRole('status')).toHaveText(/^Its documents are not shown in acme/)
  await expect(reportsOf(page).getByText('No documents.')).toBeVisible()
  // Show asks first, naming the tenant and the source; what is read cannot be taken back
  await roots.getByRole('button', { name: 'Show its documents' }).click()
  const dialog = page.getByRole('dialog')
  await expect(dialog.getByRole('heading', { name: "Show tenant:orbit's documents of lens in acme?" })).toBeVisible()
  await expect(dialog.getByText(/cannot take back what was read/)).toBeVisible()
  await dialog.getByRole('button', { name: 'Show', exact: true }).click()
  await expect(roots.getByRole('status')).toHaveText(/^Its documents are shown in acme: set by .+/)
  await expect(roots.getByRole('status')).toBeFocused()
  await expect(roots.getByRole('button', { name: 'Hide its documents' })).toBeVisible()
  // the page's Reports read again: the report is listed now
  await expect(reportsOf(page).getByRole('row', { name: new RegExp(title) })).toBeVisible()

  // acme's administrator reads the state, and the report
  toms = await lens(tom)
  await expect(toms.getByRole('status')).toHaveText(/^Its documents are shown in acme: set by .+/)
  await expect(toms.getByRole('button')).toHaveCount(0)
  await expect(tom.getByRole('row', { name: new RegExp(title) })).toBeVisible()

  // hidden again, at once: as it was
  await roots.getByRole('button', { name: 'Hide its documents' }).click()
  await expect(roots.getByRole('status')).toHaveText(/^Its documents are not shown in acme/)
  await expect(reportsOf(page).getByText('No documents.')).toBeVisible()
  toms = await lens(tom)
  await expect(toms.getByRole('status')).toHaveText(/^Its documents are not shown in acme/)
  await expect(reportsOf(tom).getByText('No documents.')).toBeVisible()
  await expect(tom.getByText(title)).toHaveCount(0)
})
