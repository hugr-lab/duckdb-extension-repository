import { useState } from 'react'
import { Badge, Button, Confirm, Empty, ErrorBox, Field, Loading, Mono, Note, PageTitle, Table, when } from '../components/ui'
import { useAction } from '../lib/action'
import { useLoad } from '../lib/context'
import { type Client, seg } from '../lib/http'
import type { License } from './Licenses'

// The server's lists (server administrators): the upstream credentials configured on the server
// (spec 0009), whose settings are never shown, and the server's licence rows (spec 0053 phase 5b-3).

export interface Credential {
  name: string
  kind: string
  tenants: string[]
  prefixes: string[]
  allow_public: boolean
}

export function Credentials({ client }: { client: Client }) {
  const list = useLoad(() => client.get<{ credentials: Credential[] }>('/credentials'), [])
  return (
    <>
      <PageTitle title="Upstream credentials">
        <span className="pb-1 text-ink-muted">Configured on the server (credentials:), never shown: names, the tenants that may use each, and the prefixes
          it is sent to.</span>
      </PageTitle>
      {list.error ? <ErrorBox error={list.error} /> : !list.data ? <Loading /> : list.data.data.credentials.length === 0 ? <Empty>No credentials configured.</Empty> : (
        <Table
          rows={list.data.data.credentials}
          rowKey={(c) => c.name}
          columns={[
            ['Name', (c) => <Mono>{c.name}</Mono>],
            ['Kind', (c) => <Badge>{c.kind}</Badge>],
            ['Tenants', (c) => (c.tenants.includes('*') ? <span className="text-ink-muted">every tenant</span> : c.tenants.join(', '))],
            ['Prefixes', (c) => <span className="flex flex-col">{c.prefixes.map((p) => <Mono key={p}>{p}</Mono>)}</span>],
            ['Public releases', (c) => (c.allow_public ? 'allowed' : 'no')],
          ]}
        />
      )}
      <Note>A credential is sent only to its prefixes, for the tenants it lists; a repository upstream names it. Its secret stays in the
        server's configuration.</Note>
    </>
  )
}

/** A server row's route (spec 0053 phase 5b-3): /licenses/{name}, or one of its actions, its entry
 * (upstream:<id>, as the server's routes name an upstream) and its type (when it is not the default)
 * in the query. */
export function serverLicensePath(l: Pick<License, 'name' | 'entry' | 'package_type'>, action?: 'public' | 'private') {
  const q = new URLSearchParams({ source: l.entry })
  if (l.package_type) q.set('type', l.package_type)
  return `/licenses/${seg(l.name)}${action ? `/${action}` : ''}?${q}`
}

/** The server rows' list route, of a package type ('': the default). */
export function serverLicensesPath(type: string) {
  return type.trim() ? `/licenses?${new URLSearchParams({ type: type.trim() })}` : '/licenses'
}

/** The server rows (spec 0053 phase 5b-3): licences an upstream's relay or a bundle's import brought,
 * served by every tenant whose channel serves their entry (a tenant's own licence of the entry winning
 * there while it counts); a server administrator makes one public or private, or removes it. */
export function ServerLicenses({ client }: { client: Client }) {
  const [type, setType] = useState('')
  const [shown, setShown] = useState('')
  const list = useLoad(() => client.get<{ licenses: License[] }>(serverLicensesPath(shown)), [shown])
  const [pending, setPending] = useState<{ l: License; what: 'public' | 'private' | 'remove' } | null>(null)
  const { busy, failure, act } = useAction('The licence', list.reload)
  const run = async () => {
    const p = pending!
    setPending(null)
    const ok = await act(() => (p.what === 'remove'
      ? client.del(serverLicensePath(p.l), { ifMatch: p.l.etag })
      : client.post(serverLicensePath(p.l, p.what), { ifMatch: p.l.etag })))
    if (ok) list.reload()
  }
  return (
    <>
      <PageTitle title="Licences">
        <span className="pb-1 text-ink-muted">The server's: relayed from an upstream or brought by a bundle, served by every tenant whose channel serves
          the entry. A tenant's own licence of the entry wins there while it counts.</span>
      </PageTitle>
      <form className="flex items-end gap-2" onSubmit={(e) => { e.preventDefault(); setShown(type) }}>
        <Field label="Package type"><input className="field font-mono" placeholder="duckdb_extension" value={type} onChange={(e) => setType(e.target.value)} /></Field>
        <Button type="submit">Show</Button>
      </form>
      {failure != null && <ErrorBox error={failure} />}
      {list.error ? <ErrorBox error={list.error} /> : !list.data ? <Loading /> : list.data.data.licenses.length === 0 ? <Empty>No server licences.</Empty> : (
        <Table
          rows={list.data.data.licenses}
          rowKey={(l) => `${l.package_type ?? ''}|${l.name}|${l.entry}`}
          columns={[
            ['Extension', (l) => <><Mono>{l.name}</Mono>{l.package_type && <div className="text-[13px] text-ink-muted">{l.package_type}</div>}</>],
            ['Entry', (l) => <><Mono>{l.entry}</Mono>{l.upstream && <div className="text-[13px] text-ink-muted">upstream {l.upstream}{l.upstream_tenant ? ` of ${l.upstream_tenant}` : ''}</div>}</>],
            ['Plan', (l) => l.plan],
            ['Holder', (l) => l.holder || <Mono>{l.holder_id}</Mono>],
            ['Visibility', (l) => <Badge>{l.visibility}</Badge>],
            ['Expires', (l) => <span className="text-[13px]">{when(l.expires_at)}</span>],
            ['Status', (l) => <Badge>{l.status}</Badge>],
            ['', (l) => (
              <span className="flex gap-2">
                <Button tone="outline" disabled={busy} onClick={() => setPending({ l, what: l.visibility === 'public' ? 'private' : 'public' })}>
                  Make {l.visibility === 'public' ? 'private' : 'public'}</Button>
                <Button tone="danger-outline" disabled={busy} onClick={() => setPending({ l, what: 'remove' })}>Remove…</Button>
              </span>
            )],
          ]}
        />
      )}
      <Note>The relay of the entry's upstream stores a removed licence again at its next run while the upstream still lists it.</Note>
      <Confirm open={pending !== null} title={pending?.what === 'remove' ? `Remove the server's licence for ${pending.l.name} in ${pending.l.entry}?`
        : `Make the server's licence for ${pending?.l.name ?? ''} in ${pending?.l.entry ?? ''} ${pending?.what ?? ''}?`}
        confirm={pending?.what === 'remove' ? 'Remove' : `Make ${pending?.what ?? ''}`} danger={pending?.what !== 'private'} onConfirm={run}
        onClose={() => setPending(null)}>
        <p>{pending?.what === 'remove'
          ? 'Every tenant serving it stops at its extensions’ next load, unless a licence of its own in the entry counts there.'
          : pending?.what === 'public'
            ? 'In every tenant serving it, whoever is served a public release of the extension gets it too, without a token.'
            : 'Only tokens holding install on the extension get it.'}</p>
      </Confirm>
    </>
  )
}
