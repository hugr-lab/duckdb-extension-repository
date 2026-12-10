import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { readFileSync } from 'node:fs'
import { ApiError } from '../lib/http'
import { anotherTenant, base64Of, codePoints, EntryLinks, EntrySummary, foreignUpstream, iconBlob, linkOf, linkProblem, type MetaAnswer, MetaDialog, type MetaLimits, mayEditMeta, mayTake, metaBody } from './Catalogue'

// Spec 0036: an entry's icon and summary in the console. Spec 0050: its links and licence text, and
// the bounds read from the API.

/** The server's metadata settings as the API answers them (here the defaults). */
const limits: MetaLimits = { summary_max: 160, license_max: 100, url_max: 400, icon_max_size: 256 << 10, icon_min_side: 64, icon_max_side: 512 }
const none = { docs: '', homepage: '', repository: '', license: '' }
const noText = { docs: null, homepage: null, repository: null, license: null }

afterEach(cleanup)

describe('entry metadata', () => {
  it('shows an icon only as the allow-listed type, whatever the bytes came with', () => {
    expect(iconBlob(new Blob(['<svg onload=alert(1)>'], { type: 'image/svg+xml' })).type).toBe('image/png')
    expect(iconBlob(new Blob(['<html>'], { type: 'text/html' })).type).toBe('image/png')
    expect(iconBlob(new Blob(['x'])).type).toBe('image/png')
  })
  it('sends the whole metadata: a summary-only edit keeps the icon by its hash', () => {
    expect(metaBody({ ...none, summary: ' Geometry ' }, { keep: 'ab'.repeat(32) })).toEqual({ ...noText, summary: 'Geometry', icon: { sha256: 'ab'.repeat(32) } })
    expect(metaBody({ ...none, summary: '' }, null)).toEqual({ ...noText, summary: null, icon: null })
    expect(metaBody({ ...none, summary: 'x' }, { file: new Uint8Array([137, 80, 78, 71]) }))
      .toEqual({ ...noText, summary: 'x', icon: { content_type: 'image/png', data: 'iVBORw==' } })
  })
  it('sends the links and the licence text with it, trimmed, and null for none: the write replaces the whole metadata', () => {
    expect(metaBody({ summary: 'x', docs: ' https://docs.example/geo ', homepage: '  ', repository: 'https://github.com/acme/geo', license: ' MIT ' }, null))
      .toEqual({ summary: 'x', icon: null, docs: 'https://docs.example/geo', homepage: null, repository: 'https://github.com/acme/geo', license: 'MIT' })
  })
  it('reads a link as its address and its host in ASCII form, and nothing that is not an https link', () => {
    expect(linkOf('https://docs.example/geo?x=1#top')).toEqual({ href: 'https://docs.example/geo?x=1#top', host: 'docs.example' })
    // the port is shown with the host when the link names one (the default one is none)
    expect(linkOf('https://Docs.Example:8443/Geo')).toEqual({ href: 'https://docs.example:8443/Geo', host: 'docs.example:8443' })
    expect(linkOf('https://docs.example:443/')?.host).toBe('docs.example')
    // an internationalised or look-alike host is shown as what the browser opens
    expect(linkOf('https://b\u00FCcher.example/')?.host).toBe('xn--bcher-kva.example')
    expect(linkOf('https://ex\u0430mple.com/')?.host).toBe('xn--exmple-4nf.com')
    expect(linkOf('https://xn--bcher-kva.example/')?.host).toBe('xn--bcher-kva.example')
    // and so is a number a browser reads as an address (the server refuses to store one)
    expect(linkOf('https://2130706433/')?.host).toBe('127.0.0.1')
    for (const v of [undefined, '', 'docs.example/geo', '/geo', 'http://docs.example', 'javascript:alert(1)', 'data:text/html,x', 'ftp://docs.example',
      'https://user@docs.example/', 'https://user:pw@docs.example/', 'https://', 'not a url']) {
      expect(linkOf(v), String(v)).toBeNull()
    }
  })
  it('shows each link with rel="noopener noreferrer", a name that says whose it is and that it opens a tab, and its host; the licence as text', () => {
    const { container } = render(<EntryLinks name="geo" source="tenant" entry={{ docs: 'https://docs.example/geo', homepage: 'https://b\u00FCcher.example:8443/',
      repository: 'javascript:alert(1)', license: '<b>MIT</b>' }} />)
    const links = [...container.querySelectorAll('a')]
    expect(links.map((a) => [a.textContent, a.getAttribute('href'), a.getAttribute('rel'), a.getAttribute('target'), a.getAttribute('aria-label')])).toEqual([
      ['Docs', 'https://docs.example/geo', 'noopener noreferrer', '_blank', 'Docs of geo from tenant (opens in a new tab)'],
      ['Homepage', 'https://xn--bcher-kva.example:8443/', 'noopener noreferrer', '_blank', 'Homepage of geo from tenant (opens in a new tab)'],
    ]) // what is no https link is not rendered
    expect(container.textContent).toContain('docs.example')
    expect(container.textContent).toContain('xn--bcher-kva.example:8443')
    expect(container.textContent).toContain('Licence text: <b>MIT</b>')
    expect(container.querySelector('b')).toBeNull()
    expect(render(<EntryLinks name="geo" source="tenant" entry={{}} />).container.textContent).toBe('')
  })
  it('wraps a long host and a long licence text instead of widening the page', () => {
    const host = 'a'.repeat(380) + '.example'
    const { container } = render(<EntryLinks name="geo" source="tenant" entry={{ docs: `https://${host}/`, license: 'x'.repeat(1000) }} />)
    const shown = [...container.querySelectorAll('span')].find((e) => e.textContent === host)!
    expect(shown.className).toContain('break-all')
    expect(container.querySelector('bdi')!.className).toContain('[overflow-wrap:anywhere]')
    expect(shown.parentElement!.className).toContain('min-w-0')
  })
  it("refuses what the server refuses: the table release.CheckURL is tested against", () => {
    // one table for both (internal/release/testdata/links.json): the dialog says before the request
    // what the API would answer 400 to
    const table = JSON.parse(readFileSync('../../internal/release/testdata/links.json', 'utf8')) as { cases: { url: string; ok: boolean; why?: string }[] }
    expect(table.cases.length).toBeGreaterThan(80)
    for (const c of table.cases) {
      const problem = linkProblem(c.url, limits)
      if (c.ok) expect(problem, c.url).toBe('')
      else expect(problem, `${c.why}: ${c.url}`).toMatch(/https:\/\/ URL/)
    }
  })
  it("says why a link is not sent, by the API's bounds", () => {
    expect(linkProblem('', limits)).toBe('')
    expect(linkProblem(' https://docs.example/geo ', limits)).toBe('')
    expect(linkProblem('https://docs.example/' + 'p'.repeat(380), limits)).toMatch(/At most 400 bytes/)
    expect(linkProblem('https://docs.example/geo', { ...limits, url_max: 16 })).toMatch(/At most 16 bytes/)
  })
  it('encodes large files in base64', () => {
    const big = new Uint8Array(200_000).fill(65)
    expect(atob(base64Of(big)).length).toBe(200_000)
  })
  it("never offers to edit a removed source's entry, nor to a caller who is no tenant administrator", () => {
    const own = ['tenant:acme', 'upstream:core']
    expect(mayEditMeta({ source: 'tenant:acme' }, true, own)).toBe(true)
    expect(mayEditMeta({ source: 'tenant:acme' }, false, own)).toBe(false)
    expect(mayEditMeta({ source: 'upstream:(removed)' }, true, own)).toBe(false)
    expect(mayEditMeta({ source: 'upstream:core' }, true, own)).toBe(true)
    // spec 0053 phase 5b-5: another tenant's own source and its upstream are read, not written (the
    // owner's, 2026-12-10: an upstream not among the tenant's own is another tenant's)
    expect(mayEditMeta({ source: 'tenant:beta' }, true, own)).toBe(false)
    expect(mayEditMeta({ source: 'upstream:theirs' }, true, own)).toBe(false)
    expect(mayEditMeta(undefined, true, own)).toBe(false)
  })
  it("takes another tenant's own source, not its upstream, until upstreams are the server's", () => {
    const own = ['tenant:acme', 'upstream:core']
    expect(anotherTenant('tenant:beta', own)).toBe(true)
    expect(anotherTenant('upstream:theirs', own)).toBe(true)
    expect(anotherTenant('upstream:core', own)).toBe(false)
    expect(anotherTenant('upstream:(removed)', own)).toBe(false)
    expect(foreignUpstream('tenant:beta', own)).toBe(false)
    expect(foreignUpstream('upstream:theirs', own)).toBe(true)
    expect(foreignUpstream('upstream:core', own)).toBe(false)
    expect(foreignUpstream('upstream:(removed)', own)).toBe(false)
    // the own sources unknown: hidden while read (undefined), offered to a caller who reads no list (null)
    expect(mayTake('upstream:core', own)).toBe(true)
    expect(mayTake('upstream:theirs', own)).toBe(false)
    expect(mayTake('tenant:beta', undefined)).toBe(false)
    expect(mayTake('upstream:theirs', null)).toBe(true)
  })
  it('counts a summary as the server does: code points after NFC', () => {
    expect(codePoints('Cafe' + String.fromCharCode(0x301))).toBe(4)
    expect(codePoints('\u{1F30D}'.repeat(160))).toBe(160)
  })
  it('renders a summary as text, never as markup', () => {
    const { container } = render(<EntrySummary summary={'<b>bold</b> <a href="https://evil.example">x</a>'} />)
    expect(container.querySelector('b')).toBeNull()
    expect(container.querySelector('a')).toBeNull()
    expect(container.textContent).toContain('<b>bold</b>')
    expect(container.querySelector('bdi')).not.toBeNull() // its direction isolated
  })
})

/** The metadata as GET …/meta answers it. */
const answer = (m: Partial<MetaAnswer> = {}, l: MetaLimits | undefined = limits): MetaAnswer => ({ summary: null, icon: null, docs: null, homepage: null,
  repository: null, license: null, limits: l, ...m })
const saveButton = () => screen.getByText('Save') as HTMLButtonElement

/** Opens the dialog as the page does: closed, then open, the metadata arriving after. */
function open(meta: MetaAnswer | undefined, onSave = vi.fn(async () => null as unknown), onRead = vi.fn()) {
  const show = (m: MetaAnswer | undefined, isOpen = true, error?: unknown) =>
    <MetaDialog open={isOpen} name="geo" meta={m} error={error} onSave={onSave} onRead={onRead} onClose={() => {}} />
  const r = render(show(undefined, false))
  r.rerender(show(undefined))
  if (meta) r.rerender(show(meta))
  return { onSave, onRead, show, rerender: r.rerender }
}

describe('the Edit dialog', () => {
  it('saves a changed summary with the icon kept by its hash, and a removed icon as none', async () => {
    const icon = { sha256: 'cd'.repeat(32), width: 64, height: 64 }
    const { onSave } = open(answer({ summary: 'Old', icon }))
    fireEvent.change(screen.getByDisplayValue('Old'), { target: { value: 'New' } })
    fireEvent.click(saveButton())
    await waitFor(() => expect(onSave).toHaveBeenCalledWith({ ...noText, summary: 'New', icon: { sha256: icon.sha256 } }))
    fireEvent.click(screen.getByLabelText(/remove the icon/))
    fireEvent.click(saveButton())
    await waitFor(() => expect(onSave).toHaveBeenLastCalledWith({ ...noText, summary: 'New', icon: null }))
  })
  it('edits the links and the licence text, and sends back the ones it did not change', async () => {
    const { onSave } = open(answer({ summary: 'Geo', docs: 'https://docs.example/geo', repository: 'https://github.com/acme/geo', license: 'MIT' }))
    fireEvent.change(screen.getByLabelText('Homepage'), { target: { value: 'https://geo.example' } })
    fireEvent.change(screen.getByLabelText('Licence text'), { target: { value: 'Apache-2.0' } })
    fireEvent.change(screen.getByLabelText('Repository'), { target: { value: '' } })
    fireEvent.click(saveButton())
    await waitFor(() => expect(onSave).toHaveBeenCalledWith({ summary: 'Geo', icon: null, docs: 'https://docs.example/geo',
      homepage: 'https://geo.example', repository: null, license: 'Apache-2.0' }))
    // a link the server would refuse is not sent
    fireEvent.change(screen.getByLabelText('Docs'), { target: { value: 'https://docs.example/a|b' } })
    expect(saveButton().disabled).toBe(true)
    expect(screen.getByText(/https:\/\/ URL/)).toBeTruthy()
  })
  it("starts from the metadata the API answers when it opens, not from the page's copy, and takes nothing before", async () => {
    // the page read the entry long ago; someone else has set docs and the licence text since
    const { onSave, show, rerender } = open(undefined)
    for (const label of ['Summary', 'Docs', 'Homepage', 'Repository', 'Licence text', 'Icon']) {
      expect((screen.getByLabelText(label) as HTMLInputElement).disabled, label).toBe(true)
    }
    expect(saveButton().disabled).toBe(true)
    rerender(show(answer({ summary: 'Geo', docs: 'https://docs.example/geo', license: 'MIT' })))
    expect((screen.getByLabelText('Docs') as HTMLInputElement).value).toBe('https://docs.example/geo')
    expect((screen.getByLabelText('Docs') as HTMLInputElement).disabled).toBe(false)
    fireEvent.change(screen.getByLabelText('Summary'), { target: { value: 'Geometry' } })
    fireEvent.click(saveButton())
    // the other writer's members are sent back, not cleared
    await waitFor(() => expect(onSave).toHaveBeenCalledWith({ summary: 'Geometry', icon: null, docs: 'https://docs.example/geo', homepage: null,
      repository: null, license: 'MIT' }))
    // the next opening starts from the next read
    rerender(show(undefined, false))
    rerender(show(undefined))
    expect((screen.getByLabelText('Summary') as HTMLInputElement).value).toBe('')
    rerender(show(answer({ summary: 'Later' })))
    expect((screen.getByLabelText('Summary') as HTMLInputElement).value).toBe('Later')
  })
  it('stays open with what was typed when the API refuses the write, and says why', async () => {
    const onSave = vi.fn(async () => new ApiError(400, 'docs is an absolute https URL without credentials: its host is a DNS name in ASCII') as unknown)
    open(answer({ summary: 'Geo' }), onSave)
    fireEvent.change(screen.getByLabelText('Licence text'), { target: { value: 'MIT' } })
    fireEvent.click(saveButton())
    expect((await screen.findByRole('alert', { hidden: true })).textContent).toContain('its host is a DNS name')
    expect((screen.getByLabelText('Licence text') as HTMLInputElement).value).toBe('MIT')
    expect((screen.getByLabelText('Summary') as HTMLInputElement).value).toBe('Geo')
    expect(saveButton().disabled).toBe(false)
  })
  it('on a 409 reads the metadata again, keeps what was typed, and the same Save goes through with the new icon', async () => {
    const old = { sha256: 'aa'.repeat(32), width: 64, height: 64 }
    const now = { sha256: 'bb'.repeat(32), width: 64, height: 64 }
    let refused = true
    const onSave = vi.fn(async () => (refused ? new ApiError(409, 'the icon changed; read the metadata again') : null) as unknown)
    const { onRead, show, rerender } = open(answer({ summary: 'Geo', icon: old }), onSave)
    fireEvent.change(screen.getByLabelText('Licence text'), { target: { value: 'MIT' } })
    fireEvent.click(saveButton())
    await waitFor(() => expect(onRead).toHaveBeenCalledTimes(1))
    expect((await screen.findByRole('alert', { hidden: true })).textContent).toContain('changed meanwhile')
    expect(onSave).toHaveBeenLastCalledWith({ ...noText, summary: 'Geo', license: 'MIT', icon: { sha256: old.sha256 } })
    // the read arrives: the icon's hash is the new one, the typed text stays (another summary too)
    refused = false
    rerender(show(answer({ summary: 'Changed by another', icon: now })))
    expect((screen.getByLabelText('Licence text') as HTMLInputElement).value).toBe('MIT')
    expect((screen.getByLabelText('Summary') as HTMLInputElement).value).toBe('Geo')
    fireEvent.click(saveButton())
    await waitFor(() => expect(onSave).toHaveBeenLastCalledWith({ ...noText, summary: 'Geo', license: 'MIT', icon: { sha256: now.sha256 } }))
  })
  it('takes its bounds from the API, not from constants', async () => {
    const wide: MetaLimits = { summary_max: 300, license_max: 5, url_max: 400, icon_max_size: 1 << 20, icon_min_side: 32, icon_max_side: 1024 }
    const { onSave, show, rerender } = open(answer({}, wide))
    expect(screen.getByText(/32 to 1024 pixels a side, at most 1 MiB/)).toBeTruthy()
    // 200 characters pass under a server that takes 300, and are refused under the default 160
    fireEvent.change(screen.getByLabelText('Summary'), { target: { value: 'x'.repeat(200) } })
    expect(saveButton().disabled).toBe(false)
    rerender(show(answer()))
    expect(saveButton().disabled).toBe(true)
    expect(screen.getByText('At most 160 characters.')).toBeTruthy()
    expect(screen.getByText(/64 to 512 pixels a side, at most 256 KiB/)).toBeTruthy()
    // the licence text's length is the server's too
    rerender(show(answer({}, wide)))
    fireEvent.change(screen.getByLabelText('Licence text'), { target: { value: 'Apache-2.0' } })
    expect(screen.getByText('At most 5 characters.')).toBeTruthy()
    expect(saveButton().disabled).toBe(true)
    // an icon over the server's size is not sent
    fireEvent.change(screen.getByLabelText('Licence text'), { target: { value: 'MIT' } })
    rerender(show(answer({}, { ...wide, icon_max_size: 3 })))
    fireEvent.change(screen.getByLabelText('Icon'), { target: { files: [new File([new Uint8Array(4)], 'icon.png', { type: 'image/png' })] } })
    fireEvent.click(saveButton())
    expect((await screen.findByRole('alert', { hidden: true })).textContent).toContain('The icon is at most 3 B.')
    expect(onSave).not.toHaveBeenCalled()
  })
  it('says so when the metadata cannot be read, or is answered without bounds, and saves nothing', () => {
    const { show, rerender } = open(undefined)
    rerender(show(undefined, true, new ApiError(503, 'the store is not reachable')))
    expect(screen.getByRole('alert', { hidden: true }).textContent).toContain('the store is not reachable')
    expect(saveButton().disabled).toBe(true)
    expect((screen.getByLabelText('Summary') as HTMLInputElement).disabled).toBe(true)
    // a console newer than its kista: the answer has no limits
    rerender(show({ summary: 'Geo', icon: null }))
    expect(screen.getByText(/does not answer the metadata's bounds/)).toBeTruthy()
    expect(saveButton().disabled).toBe(true)
    expect((screen.getByLabelText('Summary') as HTMLInputElement).disabled).toBe(true)
  })
})
