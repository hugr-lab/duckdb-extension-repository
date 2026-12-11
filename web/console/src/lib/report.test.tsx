import { readFileSync } from 'node:fs'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { Perms, TenantContext } from './context'
import { Client } from './http'
import {
  attentionText, downloadable, orderReports, policyURL, reportBehind, reportFile, reportHTML, reportPageLabel, reportParts, reportPolicy, reportSrcdoc, reportText,
  rowLines, staleScanOf, vulnerabilitiesText,
} from './report'
import { RowReports, buildsOf, versionsCache } from '../screens/Decisions'
import { ReportFrame, ReportLines, ReportPage } from '../screens/ReportPage'
import { Reports, seenBy, summaryText } from '../screens/Reports'
import type { Attachment } from '../screens/types'

// On Node 26 Response.blob() makes jsdom's Blob in this environment, which has no text() (a browser's
// has); jsdom's FileReader reads it
beforeAll(() => {
  if (typeof Blob.prototype.text === 'function') return
  Blob.prototype.text = function (this: Blob) {
    return new Promise<string>((resolve, reject) => {
      const r = new FileReader()
      r.onload = () => resolve(r.result as string)
      r.onerror = () => reject(r.error)
      r.readAsText(this)
    })
  }
})

// kista's report stylesheet, as the build inlines it into a download (vitest empties a css import)
const reportCss = readFileSync('src/report.css', 'utf8')

// Spec 0045 in the console: the frame's document and the download, the row's texts, the
// vulnerabilities rules. A report's html and every member of its summary are hostile input.

beforeAll(() => {
  // jsdom has no modal dialogs: open and close as the attribute
  const proto = HTMLDialogElement.prototype as { showModal?: () => void; close: () => void }
  proto.showModal ??= function (this: HTMLDialogElement) {
    this.setAttribute('open', '')
  }
  proto.close = function (this: HTMLDialogElement) {
    this.removeAttribute('open')
  }
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

const sheet = 'https://kista.example/ui/assets/report-abc123.css'
const hostile = '<h1>Report</h1><script>alert(1)</script><style>*{display:none}</style><img src="https://evil.example/x.png">' +
  '<meta http-equiv="refresh" content="0;url=https://evil.example/"><form action="https://evil.example/"><button>go</button></form></html><!--'

describe('the report frame', () => {
  it('is a fixed prefix followed by the html, unparsed', () => {
    const doc = reportSrcdoc(hostile, sheet)
    const prefix = '<!doctype html><html data-kista-theme="light"><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src \'none\'; ' +
      `style-src ${sheet}; img-src data:; form-action 'none'; base-uri 'none'"><link rel="stylesheet" href="${sheet}">`
    expect(doc).toBe(prefix + hostile)
    expect(reportSrcdoc('', sheet)).toBe(prefix)
    // the console's theme is the only thing that varies in the prefix: one of two fixed words
    expect(reportSrcdoc(hostile, sheet, 'dark')).toBe(prefix.replace('data-kista-theme="light"', 'data-kista-theme="dark"') + hostile)
    expect(reportSrcdoc('', sheet, '"><script>' as never)).toBe(prefix)
    expect(reportPolicy(sheet)).toBe(`default-src 'none'; style-src ${sheet}; img-src data:; form-action 'none'; base-uri 'none'`)
  })
  it('is not built for a stylesheet URL that cannot be named in a policy', () => {
    for (const bad of ['', 'report.css', '/ui/report.css', 'javascript:alert(1)', "https://k.example/a.css; script-src 'unsafe-inline'", 'https://k.example/a b.css',
      'https://k.example/a.css"><script>', "https://k.example/'x'.css", 'https://k.example/a.css,https://evil.example/']) {
      expect(policyURL(bad), bad).toBe(false)
      expect(reportSrcdoc('<p>x</p>', bad), bad).toBe('')
    }
    expect(policyURL(sheet)).toBe(true)
  })
  it('has an empty sandbox and a border that names who attached it from the record', () => {
    render(<ReportFrame a={{ written_by: 'server', source: 'tenant:acme', attached_by: 'ops|root' }} html={hostile} />)
    const frame = screen.getByTitle("The server's report's page") as HTMLIFrameElement
    expect(frame.tagName).toBe('IFRAME')
    expect(frame.getAttribute('sandbox')).toBe('') // present and empty: no allow-scripts, no allow-same-origin, nothing
    expect(frame.hasAttribute('src')).toBe(false)
    expect(frame.hasAttribute('allow')).toBe(false)
    expect(frame.getAttribute('referrerpolicy')).toBe('no-referrer')
    const doc = frame.getAttribute('srcdoc') ?? ''
    expect(doc.endsWith(hostile)).toBe(true)
    expect(doc.startsWith('<!doctype html><html data-kista-theme="light"><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src \'none\'; style-src http')).toBe(true)
    expect(screen.getByRole('group', { name: "The server's report's page" })).toBeTruthy()
    // the page itself is in no element of the console's document
    expect(document.querySelector('script')).toBeNull()
    expect(document.body.textContent).not.toContain('alert(1)')
  })
  it("follows the console's theme, which its prefix carries", async () => {
    document.documentElement.dataset.kistaTheme = 'dark'
    render(<ReportFrame a={{ written_by: 'server', source: 'tenant:acme' }} html="<p>x</p>" />)
    const frame = screen.getByTitle("The server's report's page")
    expect(frame.getAttribute('srcdoc')).toContain('<html data-kista-theme="dark">')
    document.documentElement.dataset.kistaTheme = 'light'
    await waitFor(() => expect(frame.getAttribute('srcdoc')).toContain('<html data-kista-theme="light">'))
    expect(frame.getAttribute('sandbox')).toBe('')
    delete document.documentElement.dataset.kistaTheme
  })
  it('builds the frame anew on "Show the page again", after a link left the browser\'s blocked page in it', () => {
    render(<ReportFrame a={{ written_by: 'server', source: 'tenant:acme' }} html="<p>x</p>" />)
    const before = screen.getByTitle("The server's report's page")
    fireEvent.click(screen.getByRole('button', { name: 'Show the page again' }))
    const after = screen.getByTitle("The server's report's page")
    expect(after).not.toBe(before) // another element: the browser loads its srcdoc again
    expect(after.getAttribute('sandbox')).toBe('')
    expect(after.getAttribute('srcdoc')).toBe(before.getAttribute('srcdoc'))
  })
  it('reads the theme from the shadow host when embedded, on its first render', () => {
    document.documentElement.dataset.kistaTheme = 'light'
    const host = document.createElement('div')
    host.dataset.kistaTheme = 'dark'
    document.body.appendChild(host)
    const root = host.attachShadow({ mode: 'open' })
    const container = root.appendChild(document.createElement('div'))
    const seen: string[] = []
    const record = new MutationObserver((ms) => ms.forEach((m) => m.addedNodes.forEach((n) => {
      if (n instanceof HTMLIFrameElement) seen.push(n.getAttribute('srcdoc') ?? '')
    })))
    record.observe(container, { childList: true, subtree: true })
    render(<ReportFrame a={{ written_by: 'server', source: 'tenant:acme' }} html="<p>x</p>" />, { container })
    const frame = container.querySelector('iframe')!
    expect(frame.getAttribute('srcdoc')).toContain('<html data-kista-theme="dark">')
    expect(frame.getAttribute('sandbox')).toBe('')
    record.disconnect()
    host.remove()
    delete document.documentElement.dataset.kistaTheme
  })
  it('names the writer: the server, or the source itself', () => {
    expect(reportPageLabel({ written_by: 'server', source: 'tenant:acme', attached_by: 'ops|root' })).toBe("The server's report's page")
    expect(reportPageLabel({ written_by: 'source', source: 'upstream:enterest' })).toBe("The page of upstream:enterest's own report")
  })
})

describe('the download', () => {
  it('is the same prefix with the stylesheet inlined', () => {
    const page = hostile.replace(/<meta http-equiv[^>]*>/, '')
    const file = reportFile(page, 'body{color:red}')
    expect(file).toBe('<!doctype html><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src \'none\'; ' +
      "style-src 'unsafe-inline'; img-src data:; form-action 'none'; base-uri 'none'\"><style>body{color:red}</style>" + page)
    expect(reportFile('<p>x</p>', 'a{}</STYLE><script>x</script>')).not.toContain('<script>x')
  })
  it('is not built for a page whose html contains http-equiv, anywhere, in any letter case', () => {
    for (const html of [
      hostile, // a meta refresh
      '<META HTTP-EQUIV="refresh" content="0;url=https://evil.example/">',
      '<meta Http-Equiv=refresh content=0>',
      '<p title="http-equiv">inside an attribute</p>',
      '<p>The page sets no http-equiv header.</p>', // in prose: refused too, the html is not parsed
      '<meta\nhttp-equiv\n=\n"refresh">',
      // a nested frame's document is an attribute value, where entities are decoded: it can carry
      // the instruction without the bytes
      '<iframe srcdoc="&lt;meta http&#45;equiv=refresh content=&quot;0;url=https://evil.example/&quot;&gt;"></iframe>',
      '<IFRAME SrcDoc="x"></IFRAME>',
      '<p>about srcdoc</p>',
    ]) {
      expect(downloadable(html), html).toBe(false)
      expect(reportFile(html, 'body{}'), html).toBeUndefined()
    }
    for (const html of ['', '<h1>Report</h1><p>Nothing of the kind.</p>', '<p>http equiv, httpequiv, http_equiv, src doc</p>', '<meta name="refresh" content="0">',
      '<iframe src="x"></iframe>']) {
      expect(downloadable(html), html).toBe(true)
      expect(reportFile(html, 'body{}'), html).toContain(html)
    }
  })
  it("uses kista's stylesheet, which loads nothing and cannot end its own element", () => {
    expect(reportCss).toContain(":root[data-kista-theme='dark']")
    expect(reportCss).toContain('prefers-color-scheme: dark') // a downloaded file follows its reader's system
    expect(reportCss).not.toMatch(/url\(|@import|<\/style/i)
    expect(reportFile('', reportCss)).toContain('prefers-color-scheme: dark')
    expect(reportFile('', reportCss)).not.toContain('<html data-kista-theme')
  })
  it('takes html only as a string member of the document', () => {
    expect(reportHTML('{"html":"<p>x</p>","envelope":"kista.report.v1"}')).toBe('<p>x</p>')
    expect(reportHTML('{"html":""}')).toBe('')
    for (const bad of ['{"html":["<p>"]}', '{"html":null}', '{"HTML":"x"}', '[{"html":"x"}]', '"x"', 'not json', '{}', 'null']) {
      expect(reportHTML(bad), bad).toBeUndefined()
    }
  })
})

const summary = {
  envelope: 'kista.report.v1', report: 'rep-1', issue: 2, issued_at: '2026-11-16T09:00:00Z', depth: 'static_v1', bodies: 2, read: true, kinds_evaluated: 12,
  attention: [{ kind: 'network', count: 3 }, { kind: 'native_code', count: 0 }, { kind: 'process', count: 1 }],
  sections: [{ name: 'imports', status: 'analysed' }, { name: 'strings', status: 'skipped' }],
}

describe("a report's row texts", () => {
  it('begins with who stands behind the report, from the record', () => {
    expect(reportBehind({ written_by: 'server', source: 'tenant:acme' })).toBe("The server's report")
    expect(reportBehind({ written_by: 'server', source: 'tenant:acme', attached_by: 'ops|root' })).toBe("The server's report, attached by ops|root")
    expect(reportBehind({ written_by: 'server', source: 'tenant:acme', attached_by: 'server' })).toBe("The server's report") // masked
    // the source's own is never the server's (an upstream's, as an index brings it)
    expect(reportBehind({ written_by: 'source', source: 'upstream:enterest' })).toBe("upstream:enterest's own report")
  })
  it('says issue, date, depth, attention, open sections and whether the build was read, open strings quoted', () => {
    expect(reportText(summary)).toBe('issue 2 · 2026-11-16T09:00:00Z · depth "static_v1" · attention: "network" 3, "process" 1 · ' +
      'sections not analysed: "strings" ("skipped") · this build was read')
    expect(reportParts({ ...summary, read: false })).toContain('this build was not read')
    expect(reportParts(summary, { held: 1, read: 1, builds: 3 })).toContain('report held for 1 of 3 builds; 1 read')
    expect(reportParts(summary, { held: 3, read: 2, builds: 3 })).toContain('report held for 3 of 3 builds; 2 read')
    expect(summaryText('report', summary)).toBe(reportText(summary))
  })
  it('never reads no attention as "no points of attention" when nothing was evaluated', () => {
    expect(attentionText({ attention: [], kinds_evaluated: 0 })).toBe('points of attention: not evaluated')
    expect(attentionText({ attention: [] })).toBe('points of attention: not evaluated')
    expect(attentionText({ attention: [{ kind: 'network', count: 0 }] })).toBe('points of attention: not evaluated')
    expect(attentionText({ attention: [], kinds_evaluated: 7 })).toBe('no points of attention (7 kinds evaluated)')
    expect(attentionText({ attention: [{ kind: 'network', count: 2 }], kinds_evaluated: 0 })).toBe('attention: "network" 2')
    expect(attentionText({ kinds_evaluated: 7 })).toBe('') // dropped at intake: the summary is incomplete
  })
  it('says a summary is incomplete, and shows nothing of a list that was left out', () => {
    const text = reportText({ ...summary, attention: undefined, incomplete: true })
    expect(text).toContain('summary incomplete: open the report')
    expect(text).not.toContain('attention')
  })
  it('shows a summary of other shapes as nothing more than text', () => {
    expect(reportText({ issue: '<b>', depth: 7, attention: 'x', sections: [null, 'x', { name: 1 }] } as Record<string, unknown>)).toBe(
      'issue 0 · sections not analysed: "" ("") · this build was not read')
  })
})

describe('a vulnerabilities summary', () => {
  it('never says "no findings" while a component is unchecked or unmarked', () => {
    expect(vulnerabilitiesText({ findings: 0, components: 40, checked: 40, not_checked: 0 })).toBe('no findings')
    expect(vulnerabilitiesText({ findings: 0, components: 40, checked: 31, not_checked: 4 })).toBe('31 of 40 components checked; 4 marked not checked')
    expect(vulnerabilitiesText({ findings: 0, components: 40, checked: 0, not_checked: 0 })).toBe('0 of 40 components checked')
    expect(vulnerabilitiesText({ findings: 0, components: 0, checked: 0, not_checked: 0 })).toBe('0 of 0 components checked')
    expect(vulnerabilitiesText({ findings: 2, high: 1, low: 1, components: 40, checked: 39, not_checked: 0 })).toBe('2 findings: 1 high, 1 low; 39 of 40 components checked')
    expect(vulnerabilitiesText({ findings: 2, high: 1, low: 1, components: 40, checked: 40, not_checked: 0 })).toBe('2 findings: 1 high, 1 low')
    // a format without components (OpenVEX, SARIF, osv-scanner), or a summary computed before the counts
    expect(vulnerabilitiesText({ findings: 0 })).toBe('no findings')
    expect(vulnerabilitiesText({ findings: 3, critical: 1, low: 2, not_affected: 1 })).toBe('3 findings: 1 critical, 2 low; 1 not affected')
  })
  it('counts informational advisories apart, and says "at least" at the list bound', () => {
    expect(vulnerabilitiesText({ findings: 1, low: 1, informational: 5 })).toBe('1 findings: 1 low; 5 informational')
    expect(vulnerabilitiesText({ findings: 0, informational: 2, components: 3, checked: 3 })).toBe('no findings; 2 informational')
    expect(vulnerabilitiesText({ findings: 99990, unknown: 99990, not_affected: 10 })).toBe('at least 99990 findings: 99990 unknown; 10 not affected')
    expect(vulnerabilitiesText({ findings: 0, components: 100000, checked: 99999 })).toBe('99999 of at least 100000 components checked')
    // 100,001 components, the first 100,000 checked: kista counted to its bound and no further
    expect(vulnerabilitiesText({ findings: 0, components: 100000, checked: 100000 })).toBe('100000 of at least 100000 components checked')
    expect(vulnerabilitiesText({ findings: 1, high: 1, components: 100000, checked: 100000 })).toBe('1 findings: 1 high; 100000 of at least 100000 components checked')
    expect(summaryText('vulnerabilities', { findings: 0, components: 2, checked: 1 })).toBe('1 of 2 components checked')
  })
  it('is stale after 30 days', () => {
    const now = Date.parse('2026-06-01T00:00:00Z')
    const a = { kind: 'vulnerabilities', summary: { scanned_at: '2026-01-01T00:00:00Z' }, issued_at: '2026-01-01T00:00:00Z' }
    expect(staleScanOf(a, now)).toBe(true)
    expect(staleScanOf({ ...a, summary: { scanned_at: '2026-05-20T00:00:00Z' } }, now)).toBe(false)
    expect(staleScanOf({ ...a, kind: 'report' }, now)).toBe(false)
  })
})

const held = (over: Partial<Attachment>): Attachment => ({
  id: 'd1', body_hash: 'a'.repeat(64), kind: 'report', media_type: 'application/vnd.kista.report+json', title: 'Report', size: 1, summary,
  source: 'tenant:acme', written_by: 'server', issued_at: '2026-11-16T09:00:00Z', head: true, ...over,
})

describe('the row of a waiting version', () => {
  it("keeps the server's and the source's own reports on separate lines, each report once, the highest issue first", () => {
    const lines = rowLines([
      held({ id: 'd1' }),
      held({ id: 'd2', body_hash: 'b'.repeat(64), summary: { ...summary, read: false } }), // the same report, about the version's other build
      held({ id: 'd3', summary: { ...summary, issue: 1 } }), // a head its producer did not chain
      held({ id: 'd4', source: 'upstream:enterest', written_by: 'source', summary: { ...summary, report: 'own', issue: 7 } }),
      held({ id: 'd6', head: false, summary: { ...summary, issue: 8 } }),
      held({ id: 'v1', kind: 'vulnerabilities', summary: { findings: 0, components: 10, checked: 4 }, issued_at: '2026-11-15T00:00:00Z' }),
    ])
    expect(lines.reports.map((l) => l.behind)).toEqual(["The server's report", "The server's report", "upstream:enterest's own report"])
    expect(lines.reports[0].text).toContain('issue 2 ·')
    expect(lines.reports[0].text).toContain('report held for 2 of 2 builds; 1 read')
    expect(lines.reports[1].text).toContain('issue 1 ·')
    expect(lines.reports[2].text).toContain('issue 7 ·')
    expect(lines.vulnerabilities).toEqual([{ key: 'v1', behind: "The server's vulnerabilities document", text: '4 of 10 components checked' }])
    expect(rowLines([]).reports).toEqual([])
  })
  it("counts a report's coverage against the version's builds", () => {
    // the version has three builds; the report is held for one of them
    const one = rowLines([held({ id: 'd1' })], (iso) => iso, 3)
    expect(one.reports[0].text).toContain('report held for 1 of 3 builds; 1 read')
    expect(rowLines([held({ id: 'd1' })], (iso) => iso, 1).reports[0].text).toContain('this build was read')
    const v = rowLines([held({ id: 'v1', kind: 'vulnerabilities', summary: { findings: 0 } })])
    expect(v.vulnerabilities[0].text).toBe('no findings')
    // the server's report is its own line, never the source's
    const p = rowLines([held({ id: 'd1', written_by: 'server' }), held({ id: 'd2', source: 'upstream:enterest', written_by: 'source' })])
    expect(p.reports.map((l) => l.behind)).toEqual(["The server's report", "upstream:enterest's own report"])
  })
  it("orders a body's unchained report heads by issue in the Reports block, and moves nothing else", () => {
    const row = (id: string, kind: string, body: string, issue: number, head = true) => ({ id, kind, body_hash: body, head, summary: { issue } })
    const rows = [row('n1', 'notes', 'a', 0), row('p1', 'report', 'a', 1), row('p0', 'report', 'a', 9, false), row('p3', 'report', 'a', 3), row('p2', 'report', 'a', 2),
      row('s1', 'sbom', 'a', 0), row('q1', 'report', 'b', 1), row('q5', 'report', 'b', 5)]
    expect(orderReports(rows).map((r) => r.id)).toEqual(['n1', 'p3', 'p2', 'p1', 'p0', 's1', 'q5', 'q1'])
  })
})

type Call = { path: string; search: string; method: string; body?: unknown; headers?: Record<string, string> }

function api(answer: (c: Call) => Response) {
  const calls: Call[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const u = new URL(input)
    const c = { path: u.pathname, search: u.search, method: init?.method ?? 'GET', body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined,
      headers: (init?.headers ?? {}) as Record<string, string> }
    calls.push(c)
    return answer(c)
  }))
  return calls
}

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

/** ui in acme's context; the server's view of a tenant reads with the server scope's client (prefix /). */
function tenant(ui: React.ReactNode, perms = new Perms(true), prefix = '/tenants/') {
  const client = new Client({ base: 'https://k.example/api/v1', prefix, getToken: async () => 'tok' })
  return render(
    <MemoryRouter>
      <TenantContext.Provider value={{ client, tenant: 'acme', perms, api: '/tenants/acme', base: '/t/acme' }}>{ui}</TenantContext.Provider>
    </MemoryRouter>)
}

describe('the Reports card (spec 0053 phase 5b-2)', () => {
  const docs = [
    held({ id: 'own', kind: 'notes', media_type: 'text/markdown', title: 'Our notes', source: 'tenant:acme', written_by: 'source', attached_by: 'acme/kc|tom',
      summary: { first_line: 'checked' }, visibility: 'administrators' }),
    held({ id: 'srv', title: 'The review', visibility: 'readers' }),
    held({ id: 'up', title: "A mirror's report", source: 'upstream:core', written_by: 'source', visibility: 'readers' }),
  ]
  const tom = new Perms(false, [{ principal: 'role:admin', verbs: ['admin'] }])
  it("names each document's writer and offers to change only the tenant's own", async () => {
    const calls = api(() => json({ attachments: docs }))
    tenant(<Reports ext="geo" body={'a'.repeat(64)} source="tenant:acme" />, tom)
    await waitFor(() => expect(screen.getByText('Our notes')).toBeTruthy())
    expect(screen.getByText('tenant:acme itself (acme/kc|tom)')).toBeTruthy()
    expect(screen.getByText('the server')).toBeTruthy()
    expect(screen.queryByText("A mirror's report")).toBeNull() // another source's body
    expect(screen.getAllByRole('button', { name: 'Remove' })).toHaveLength(1)
    expect(screen.getAllByRole('button', { name: /^(Show to|Hide from) readers$/ })).toHaveLength(1)
    expect(screen.getByRole('button', { name: 'Attach' })).toBeTruthy()
    // the list's pages, 200 rows each (every()'s default; an upstream's channels count 500)
    expect(Object.fromEntries(new URLSearchParams(calls[0].search))).toEqual({ body_hash: 'a'.repeat(64), limit: '200' })
  })
  it("offers no attaching on another source's body, and no report among the kinds", async () => {
    api(() => json({ attachments: docs }))
    tenant(<Reports ext="geo" body={'a'.repeat(64)} source="upstream:core" />, tom)
    await waitFor(() => expect(screen.getByText("A mirror's report")).toBeTruthy())
    expect(screen.queryByRole('button', { name: 'Attach' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Remove' })).toBeNull()
    cleanup()
    api(() => json({ attachments: [] }))
    tenant(<Reports ext="geo" body={'a'.repeat(64)} source="tenant:acme" />, tom)
    fireEvent.click(await waitFor(() => screen.getByRole('button', { name: 'Attach' })))
    const kinds = [...(screen.getByLabelText('Kind') as HTMLSelectElement).options].map((o) => o.value)
    expect(kinds).not.toContain('report')
  })
  it('lets a server administrator change any document (moderation) and attach a report', async () => {
    api(() => json({ attachments: docs }))
    tenant(<Reports ext="geo" body={'a'.repeat(64)} source="tenant:acme" />)
    await waitFor(() => expect(screen.getByText('Our notes')).toBeTruthy())
    expect(screen.getAllByRole('button', { name: 'Remove' })).toHaveLength(2)
    fireEvent.click(screen.getByRole('button', { name: 'Attach' }))
    const kinds = [...(screen.getByLabelText('Kind') as HTMLSelectElement).options].map((o) => o.value)
    expect(kinds).toContain('report')
  })
  // spec 0053 phase 5c-8 (P42): on another source's release, in the server's view of a tenant, on the
  // server's route; the tenant sees another source's documents through a visibility row only
  const attachReport = async (listed: boolean) => {
    let reads = 0
    const calls = api((c) => {
      if (c.method === 'POST') return json({ ...held({ id: 'new', source: 'upstream:core' }), title: 'Our review' }, 201)
      return json({ attachments: reads++ > 0 && listed ? [...docs, held({ id: 'new', source: 'upstream:core', title: 'Our review' })] : docs })
    })
    tenant(<Reports ext="geo" body={'a'.repeat(64)} source="upstream:core" />, new Perms(true), '/')
    await waitFor(() => expect(screen.getByText("A mirror's report")).toBeTruthy())
    // whatever the card's status says from the attach on: the read after it decides, never the list before it
    expect(screen.queryByRole('status')).toBeNull() // no status until it has something to say
    const said: string[] = []
    const card = screen.getByRole('heading', { name: 'Reports' }).closest('section')!
    new MutationObserver(() => said.push(...[...card.querySelectorAll('[role=status]')].map((e) => e.textContent ?? '')))
      .observe(card, { childList: true, subtree: true, characterData: true })
    fireEvent.click(screen.getByRole('button', { name: 'Attach' }))
    fireEvent.change(screen.getByLabelText('Kind'), { target: { value: 'report' } })
    expect(screen.getByText(/A document about/).textContent).toBe('A document about upstream:core’s build, written by the server, administrators-only. It is on '
      + "upstream:core's entry for the whole server, seen by every tenant shown upstream:core's documents of geo; this tenant sees it only through its own "
      + 'visibility row.')
    fireEvent.change(screen.getByLabelText('Title'), { target: { value: 'Our review' } })
    fireEvent.change(screen.getByLabelText('Document'), { target: { files: [new File(['{}'], 'r.json')] } })
    // jsdom's own file list stays empty, so its validation of the required file would stop a click: the form is submitted
    fireEvent.submit(screen.getAllByRole('button', { name: 'Attach' }).at(-1)!.closest('form')!)
    await waitFor(() => expect(calls.filter((c) => c.method === 'GET')).toHaveLength(2))
    const post = calls.find((c) => c.method === 'POST')!
    expect([post.path, Object.fromEntries(new URLSearchParams(post.search)), post.headers?.['Content-Type']]).toEqual([
      '/api/v1/catalogue/upstream:core/extensions/geo/attachments', { body_hash: 'a'.repeat(64), kind: 'report' }, 'application/vnd.kista.report+json'])
    return said
  }
  it("lets a server administrator attach a report on another source's release, on the server's route, and says the tenant does not see it", async () => {
    await attachReport(false)
    const status = await screen.findByRole('status')
    await waitFor(() => expect(status.textContent).toBe('Attached as the server, about upstream:core’s build. It is on upstream:core\'s entry for the whole '
      + "server, seen by every tenant shown upstream:core's documents of geo. acme sees it only through its own visibility row, which it has not, so it is "
      + 'not listed here (Show its documents on the entry’s page, or kista admin documents set acme upstream:core geo, writes one).'))
    // another attach starts without it
    fireEvent.click(screen.getByRole('button', { name: 'Attach' }))
    expect(screen.queryByRole('status')).toBeNull()
  })
  it("attaches on the tenant's own source's release on the tenant's route, with the own note and no status", async () => {
    let reads = 0
    const calls = api((c) => (c.method === 'POST' ? json({ ...held({ id: 'new' }), title: 'Ours' }, 201)
      : json({ attachments: reads++ > 0 ? [...docs, held({ id: 'new', title: 'Ours' })] : docs })))
    tenant(<Reports ext="geo" body={'a'.repeat(64)} source="tenant:acme" />, new Perms(true), '/')
    await waitFor(() => expect(screen.getByText('Our notes')).toBeTruthy())
    fireEvent.click(screen.getByRole('button', { name: 'Attach' }))
    expect(screen.getByText(/^A document of the tenant's own build/)).toBeTruthy()
    expect(screen.queryByText(/A document about/)).toBeNull()
    fireEvent.change(screen.getByLabelText('Title'), { target: { value: 'Ours' } })
    fireEvent.change(screen.getByLabelText('Document'), { target: { files: [new File(['{}'], 'r.json')] } })
    fireEvent.submit(screen.getAllByRole('button', { name: 'Attach' }).at(-1)!.closest('form')!)
    expect(await screen.findByText('Ours')).toBeTruthy()
    expect(calls.find((c) => c.method === 'POST')?.path).toBe('/api/v1/tenants/acme/extensions/geo/attachments')
    expect(screen.queryByRole('status')).toBeNull()
  })
  it("names a tenant's source's own tenant among who sees it", () => {
    expect(seenBy('tenant:beta', 'geo')).toBe("It is on tenant:beta's entry for the whole server, seen by beta, the source's own tenant (while it lives), "
      + "and by every tenant shown tenant:beta's documents of geo")
    expect(seenBy('upstream-id:u9', 'geo')).toBe("It is on upstream-id:u9's entry for the whole server, seen by every tenant shown upstream-id:u9's documents of geo")
  })
  it('says nothing more once the read after it lists it', async () => {
    const said = await attachReport(true)
    expect(await screen.findByText('Our review')).toBeTruthy()
    expect(screen.getByRole('status').textContent).toBe('')
    expect(said.filter(Boolean)).toEqual([]) // not even while the read after it ran
  })
})

describe('the row, read', () => {
  it('reads the heads of the source\'s version once and shows the lines', async () => {
    const calls = api(() => json({ attachments: [held({})] }))
    tenant(<ReportLines name="geo" source="upstream:core" version="1.2.0" />)
    await waitFor(() => expect(screen.getByText("The server's report")).toBeTruthy())
    expect(calls).toHaveLength(1)
    expect(calls[0].path).toBe('/api/v1/tenants/acme/extensions/geo/attachments')
    const q = new URLSearchParams(calls[0].search)
    expect([q.get('source'), q.get('version'), q.get('head')]).toEqual(['upstream:core', '1.2.0', 'true'])
  })
  it('says "No report held" only after a successful empty read', async () => {
    api(() => json({ attachments: [] }))
    tenant(<ReportLines name="geo" source="upstream:core" version="1.2.0" />)
    await waitFor(() => expect(screen.getByText('No report held.')).toBeTruthy())
    cleanup()
    api(() => json({ title: 'down' }, 500))
    tenant(<ReportLines name="geo" source="upstream:core" version="1.2.0" />)
    await new Promise((r) => setTimeout(r, 20))
    expect(screen.queryByText(/No report held/)).toBeNull()
  })
  it('shows no line, and sends no request, for a caller who cannot read documents', async () => {
    const calls = api(() => json({ attachments: [held({})] }))
    const { container } = tenant(<ReportLines name="geo" source="upstream:core" version="1.2.0" />, new Perms(false, []))
    await new Promise((r) => setTimeout(r, 20))
    expect(calls).toHaveLength(0)
    expect(container.textContent).toBe('')
  })
})

describe("a report's page, read", () => {
  it('frames the html of the document it downloads', async () => {
    const page = hostile.replace(/<meta http-equiv[^>]*>/, '') // everything else an issuer might try
    api(() => new Response(JSON.stringify({ envelope: 'kista.report.v1', html: page }), { status: 200, headers: { 'Content-Type': 'application/vnd.kista.report+json' } }))
    tenant(<ReportPage a={held({})} base="/tenants/acme/extensions/geo/attachments" onClose={() => {}} />)
    const frame = await waitFor(() => screen.getByTitle("The server's report's page")) as HTMLIFrameElement
    expect(frame.getAttribute('sandbox')).toBe('')
    expect((frame.getAttribute('srcdoc') ?? '').endsWith(page)).toBe(true)
    expect(screen.getByText(/To print it, download the page/)).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Download the page' })).toBeTruthy()
  })
  it('offers no download of a page that carries http-equiv, and still frames it', async () => {
    api(() => new Response(JSON.stringify({ html: '<h1>Report</h1><META HTTP-EQUIV="refresh" content="0;url=https://evil.example/">' }), { status: 200 }))
    tenant(<ReportPage a={held({})} base="/tenants/acme/extensions/geo/attachments" onClose={() => {}} />)
    const frame = await waitFor(() => screen.getByTitle("The server's report's page")) as HTMLIFrameElement
    expect(frame.getAttribute('sandbox')).toBe('')
    expect(screen.queryByRole('button', { name: 'Download the page' })).toBeNull()
    expect(screen.getByText(/This page cannot be downloaded: it carries an/).textContent).toContain('http-equiv or srcdoc instruction')
    expect(screen.queryByText(/To print it, download the page/)).toBeNull()
  })
  it('frames nothing of a document without a string html', async () => {
    api(() => new Response(JSON.stringify({ html: ['<p>'] }), { status: 200 }))
    tenant(<ReportPage a={held({})} base="/tenants/acme/extensions/geo/attachments" onClose={() => {}} />)
    await waitFor(() => expect(screen.getByText(/holds no page/)).toBeTruthy())
    expect(document.querySelector('iframe')).toBeNull()
  })
})

describe("a waiting version's reads", () => {
  it('reads an entry\'s versions once, and again after a read that failed', async () => {
    let n = 0
    const versionsOf = versionsCache(async () => {
      if (++n === 1) throw new Error('down')
      return { versions: [] }
    })
    await expect(versionsOf('/x')).rejects.toThrow('down')
    await expect(versionsOf('/x')).resolves.toEqual({ versions: [] }) // not the rejection, kept
    await versionsOf('/x')
    expect(n).toBe(2)
  })
  it('reads no versions for a row whose caller may not read documents', async () => {
    let reads = 0
    const versionsOf = async () => {
      reads++
      return { versions: [] }
    }
    const calls = api(() => json({ attachments: [] }))
    const { container } = tenant(<RowReports item={{ group: 'manual', channel: 'prod', source: 'upstream:core', name: 'geo', waiting: '1.2.0' }} version="1.2.0"
      versionsOf={versionsOf} />, new Perms(false, []))
    await new Promise((r) => setTimeout(r, 20))
    expect([reads, calls.length, container.textContent]).toEqual([0, 0, ''])
  })
  it('says what to do by case when the page cannot be framed', () => {
    render(<ReportFrame a={{ written_by: 'server', source: 'tenant:acme' }} html="<p>x</p>" stylesheet="not a url" />)
    expect(screen.getByText('The page cannot be shown here: download it instead.')).toBeTruthy()
    expect(document.querySelector('iframe')).toBeNull()
    cleanup()
    render(<ReportFrame a={{ written_by: 'server', source: 'tenant:acme' }} html={'<meta http-equiv="refresh" content="0">'} stylesheet="not a url" />)
    expect(screen.getByText('The page cannot be shown here, and it cannot be downloaded either: it carries an http-equiv or srcdoc instruction, which a downloaded file would follow.')).toBeTruthy()
    expect(screen.queryByText(/download it instead/)).toBeNull()
  })
  it("counts the version's builds the catalogue holds, withdrawn ones aside", () => {
    const b = (state: string) => ({ state }) as never
    const v = { versions: [{ version: '1.2.0', builds: [b('available'), b('held'), b('withdrawn')] }, { version: '1.1.0', builds: [b('available')] }] }
    expect(buildsOf(v, '1.2.0')).toBe(2)
    expect(buildsOf(v, '9.9.9')).toBe(0)
  })
})
