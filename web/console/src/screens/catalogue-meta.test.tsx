import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { base64Of, codePoints, EntryLinks, EntrySummary, iconBlob, linkOf, linkProblem, MetaDialog, type MetaLimits, mayEditMeta, metaBody } from './Catalogue'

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
    expect(linkOf('https://Docs.Example:8443/Geo')).toEqual({ href: 'https://docs.example:8443/Geo', host: 'docs.example' })
    // an internationalised or look-alike host is shown as what the browser opens
    expect(linkOf('https://b\u00FCcher.example/')?.host).toBe('xn--bcher-kva.example')
    expect(linkOf('https://ex\u0430mple.com/')?.host).toBe('xn--exmple-4nf.com')
    expect(linkOf('https://xn--bcher-kva.example/')?.host).toBe('xn--bcher-kva.example')
    for (const v of [undefined, '', 'docs.example/geo', '/geo', 'http://docs.example', 'javascript:alert(1)', 'data:text/html,x', 'ftp://docs.example',
      'https://user@docs.example/', 'https://user:pw@docs.example/', 'https://', 'not a url']) {
      expect(linkOf(v), String(v)).toBeNull()
    }
  })
  it('shows each link with rel="noopener noreferrer" and its host, the licence as text', () => {
    const { container } = render(<EntryLinks entry={{ docs: 'https://docs.example/geo', homepage: 'https://b\u00FCcher.example/',
      repository: 'javascript:alert(1)', license: '<b>MIT</b>' }} />)
    const links = [...container.querySelectorAll('a')]
    expect(links.map((a) => [a.textContent, a.getAttribute('href'), a.getAttribute('rel'), a.getAttribute('target')])).toEqual([
      ['Docs', 'https://docs.example/geo', 'noopener noreferrer', '_blank'],
      ['Homepage', 'https://xn--bcher-kva.example/', 'noopener noreferrer', '_blank'],
    ]) // what is no https link is not rendered
    expect(container.textContent).toContain('docs.example')
    expect(container.textContent).toContain('xn--bcher-kva.example')
    expect(container.textContent).toContain('Licence: <b>MIT</b>')
    expect(container.querySelector('b')).toBeNull()
    expect(render(<EntryLinks entry={{}} />).container.textContent).toBe('')
  })
  it("says why a link is not sent, by the API's bounds", () => {
    expect(linkProblem('', limits)).toBe('')
    expect(linkProblem(' https://docs.example/geo ', limits)).toBe('')
    expect(linkProblem('https://docs.example/' + 'p'.repeat(380), limits)).toMatch(/At most 400 bytes/)
    expect(linkProblem('https://docs.example/geo', { ...limits, url_max: 16 })).toMatch(/At most 16 bytes/)
    for (const v of ['http://docs.example', 'docs.example', 'https://user@docs.example/', 'https://b\u00FCcher.example/', 'https://docs.example/a b']) {
      expect(linkProblem(v, limits), v).toMatch(/https:\/\/ URL/)
    }
  })
  it('encodes large files in base64', () => {
    const big = new Uint8Array(200_000).fill(65)
    expect(atob(base64Of(big)).length).toBe(200_000)
  })
  it("never offers to edit a distributor's entry, nor to a caller who is no tenant administrator", () => {
    expect(mayEditMeta({ source: 'publisher:ci' }, true)).toBe(true)
    expect(mayEditMeta({ source: 'publisher:enterest-ci', distributor: 'enterest' }, true)).toBe(false)
    expect(mayEditMeta({ source: 'publisher:ci' }, false)).toBe(false)
    expect(mayEditMeta({ source: 'upstream:(removed)' }, true)).toBe(false)
    expect(mayEditMeta(undefined, true)).toBe(false)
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
  it('saves a changed summary with the icon kept by its hash, and a removed icon as none', async () => {
    const onSave = vi.fn()
    const icon = { sha256: 'cd'.repeat(32), width: 64, height: 64 }
    const entry = { summary: 'Old', icon }
    const { rerender } = render(<MetaDialog open={false} name="geo" entry={entry} limits={limits} onSave={onSave} onClose={() => {}} />)
    rerender(<MetaDialog open name="geo" entry={entry} limits={limits} onSave={onSave} onClose={() => {}} />)
    fireEvent.change(screen.getByDisplayValue('Old'), { target: { value: 'New' } })
    fireEvent.click(screen.getByText('Save'))
    await waitFor(() => expect(onSave).toHaveBeenCalledWith({ ...noText, summary: 'New', icon: { sha256: icon.sha256 } }))
    fireEvent.click(screen.getByLabelText(/remove the icon/))
    fireEvent.click(screen.getByText('Save'))
    await waitFor(() => expect(onSave).toHaveBeenLastCalledWith({ ...noText, summary: 'New', icon: null }))
  })
  it('edits the links and the licence text, and sends back the ones it did not change', async () => {
    const onSave = vi.fn()
    const entry = { summary: 'Geo', docs: 'https://docs.example/geo', repository: 'https://github.com/acme/geo', license: 'MIT' }
    const { rerender } = render(<MetaDialog open={false} name="geo" entry={entry} limits={limits} onSave={onSave} onClose={() => {}} />)
    rerender(<MetaDialog open name="geo" entry={entry} limits={limits} onSave={onSave} onClose={() => {}} />)
    fireEvent.change(screen.getByLabelText('Homepage'), { target: { value: 'https://geo.example' } })
    fireEvent.change(screen.getByLabelText('Licence'), { target: { value: 'Apache-2.0' } })
    fireEvent.change(screen.getByLabelText('Repository'), { target: { value: '' } })
    fireEvent.click(screen.getByText('Save'))
    await waitFor(() => expect(onSave).toHaveBeenCalledWith({ summary: 'Geo', icon: null, docs: 'https://docs.example/geo',
      homepage: 'https://geo.example', repository: null, license: 'Apache-2.0' }))
    // a link the server would refuse is not sent
    fireEvent.change(screen.getByLabelText('Docs'), { target: { value: 'http://docs.example' } })
    expect((screen.getByText('Save') as HTMLButtonElement).disabled).toBe(true)
    expect(screen.getByText(/https:\/\/ URL/)).toBeTruthy()
  })
  it('takes its bounds from the API, not from constants', async () => {
    const onSave = vi.fn()
    const wide: MetaLimits = { summary_max: 300, license_max: 5, url_max: 400, icon_max_size: 1 << 20, icon_min_side: 32, icon_max_side: 1024 }
    const show = (l: MetaLimits | undefined, open: boolean) => <MetaDialog open={open} name="geo" entry={{}} limits={l} onSave={onSave} onClose={() => {}} />
    const { rerender } = render(show(wide, false))
    rerender(show(wide, true))
    expect(screen.getByText(/32 to 1024 pixels a side, at most 1 MiB/)).toBeTruthy()
    // 200 characters pass under a server that takes 300, and are refused under the default 160
    fireEvent.change(screen.getByLabelText('Summary'), { target: { value: 'x'.repeat(200) } })
    expect((screen.getByText('Save') as HTMLButtonElement).disabled).toBe(false)
    rerender(show(limits, true))
    expect((screen.getByText('Save') as HTMLButtonElement).disabled).toBe(true)
    expect(screen.getByText('At most 160 characters.')).toBeTruthy()
    expect(screen.getByText(/64 to 512 pixels a side, at most 256 KiB/)).toBeTruthy()
    // the licence text's length is the server's too
    rerender(show(wide, true))
    fireEvent.change(screen.getByLabelText('Licence'), { target: { value: 'Apache-2.0' } })
    expect(screen.getByText('At most 5 characters.')).toBeTruthy()
    expect((screen.getByText('Save') as HTMLButtonElement).disabled).toBe(true)
    // an icon over the server's size is not sent
    fireEvent.change(screen.getByLabelText('Licence'), { target: { value: 'MIT' } })
    const small: MetaLimits = { ...wide, icon_max_size: 3 }
    rerender(show(small, true))
    fireEvent.change(screen.getByLabelText('Icon'), { target: { files: [new File([new Uint8Array(4)], 'icon.png', { type: 'image/png' })] } })
    fireEvent.click(screen.getByText('Save'))
    await waitFor(() => expect(screen.getByText('The icon is at most 3 B.')).toBeTruthy())
    expect(onSave).not.toHaveBeenCalled()
    // until the bounds are read, nothing is saved
    rerender(show(undefined, true))
    expect((screen.getByText('Save') as HTMLButtonElement).disabled).toBe(true)
  })
})
