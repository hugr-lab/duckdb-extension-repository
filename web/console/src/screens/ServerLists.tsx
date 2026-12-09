import { useState } from 'react'
import { Badge, Button, Card, Confirm, Empty, ErrorBox, Field, Loading, Mono, Note, PageTitle, Table, when } from '../components/ui'
import { useAction } from '../lib/action'
import { useLoad } from '../lib/context'
import { ApiError, type Client, seg } from '../lib/http'
import type { License } from './Licenses'

// The server's lists (server administrators): the server's credentials (spec 0009; spec 0053 phase
// 5b-4: the configuration file's entries and the credential rows, one name space), whose settings
// and secrets are never shown, and the server's licence rows (spec 0053 phase 5b-3).

/** A credential the configuration file names (upstreams.credentials). */
export interface FileCredential {
  name: string
  origin: 'file'
  kind: string
  tenants: string[]
  prefixes: string[]
  allow_public: boolean
}

/** A credential row a server administrator writes (spec 0053 phase 5b-4): client credentials with
 * private_key_jwt, signed by the server's client key; nothing in it is a secret. */
export interface CredentialRow {
  name: string
  origin: 'row'
  kind: string
  token_url: string
  client_id: string
  scope?: string
  audience?: string
  prefix: string
  allow_public: boolean
  used_by: { tenant: string; upstream: string }[]
  created_at: string
  changed_at: string
  etag: string
}

export type Credential = FileCredential | CredentialRow

/** The server's client key (upstreams.client_key): one PKIX PEM block, as a token endpoint takes it. */
export interface ClientKey {
  public_key: string
  fingerprint: string
  protection?: string
}

export function Credentials({ client }: { client: Client }) {
  const list = useLoad(() => client.get<{ credentials: Credential[] }>('/credentials'), [])
  return (
    <>
      <PageTitle title="Upstream credentials">
        <span className="pb-1 text-ink-muted">The server's: the configuration file's (credentials:) and the rows written through the API, one name
          space. Never a setting or a secret: names, where each is sent, and who uses it.</span>
      </PageTitle>
      {list.error ? <ErrorBox error={list.error} /> : !list.data ? <Loading /> : list.data.data.credentials.length === 0 ? <Empty>No credentials.</Empty> : (
        <Table
          rows={list.data.data.credentials}
          rowKey={(c) => c.name}
          columns={[
            ['Name', (c) => <Mono>{c.name}</Mono>],
            ['Defined in', (c) => <Badge>{c.origin === 'row' ? 'a row' : 'the file'}</Badge>],
            ['Kind', (c) => <Badge>{c.kind}</Badge>],
            ['Tenants', (c) => (c.origin === 'row' ? <span className="text-ink-muted">named by a server administrator</span>
              : c.tenants.includes('*') ? <span className="text-ink-muted">every tenant</span> : c.tenants.join(', '))],
            ['Prefixes', (c) => <span className="flex flex-col">{(c.origin === 'row' ? [c.prefix] : c.prefixes).map((p) => <Mono key={p}>{p}</Mono>)}</span>],
            ['Public releases', (c) => (c.allow_public ? 'allowed' : 'no')],
            ['Used by', (c) => (c.origin !== 'row' ? <span className="text-ink-muted">-</span> : c.used_by.length === 0 ? <span className="text-ink-muted">none</span>
              : <span className="flex flex-col">{c.used_by.map((u) => <Mono key={`${u.tenant}/${u.upstream}`}>{`${u.tenant}/${u.upstream}`}</Mono>)}</span>)],
          ]}
        />
      )}
      <Note>A credential is sent only to its prefixes; a repository upstream names it. A file entry is used by the tenants it lists and its secret
        stays in the server's configuration; a row is named only on a server administrator's request, and its assertion is signed by the
        server's client key.</Note>
      <ServerClientKey client={client} />
    </>
  )
}

/** The server's client key (spec 0053 phase 5b-4): its public key to copy, which a token endpoint
 * registers for the client of a credential row. A setting, upstreams.client_key: never changed here. */
function ServerClientKey({ client }: { client: Client }) {
  const key = useLoad(() => client.get<ClientKey>('/credentials/client-key'), [])
  const [copied, setCopied] = useState<'no' | 'yes' | 'failed'>('no')
  const none = key.error instanceof ApiError && key.error.status === 404
  const copy = async (k: ClientKey) => {
    try {
      await navigator.clipboard.writeText(k.public_key)
      setCopied('yes')
    } catch {
      setCopied('failed') // no clipboard here (not a secure origin, or the browser refused): said below
    }
  }
  const k = key.data?.data
  return (
    <Card title="Client key">
      <p className="mb-4 mt-0 text-[13px] text-ink-muted">
        The server's client key signs every credential row's assertion: the token endpoint registers its public key, and kista proves it holds
        the key when it asks for a token. The private key stays in the server's key source.
      </p>
      {none ? <Note>No client key: the setting upstreams.client_key names one (a key made for this purpose, never a channel key), and no
        credential row is written without it.</Note>
        : key.error ? <ErrorBox error={key.error} /> : !k ? <Loading /> : (
        <div className="space-y-2">
          <div className="flex items-center gap-3 text-[13px]">
            <span>The public key of <Mono>{k.fingerprint}</Mono>{k.protection ? <> ({k.protection})</> : null}: register it at the token endpoint, exactly as it is.</span>
            <Button tone="outline" onClick={() => copy(k)}>Copy</Button>
            {copied === 'yes' && <span role="status" className="text-success">Copied</span>}
          </div>
          {copied === 'failed' && (
            <p role="alert" className="m-0 text-[13px] text-danger">The browser did not copy it. Select the whole block below, from the BEGIN line to the END line, and copy it by hand.</p>
          )}
          <pre role="group" tabIndex={0} aria-label="public key" className="m-0 overflow-x-auto rounded-md bg-surface-soft p-3 font-mono text-[12px]">{k.public_key}</pre>
        </div>
      )}
    </Card>
  )
}

/** A server row's route (spec 0053 phase 5b-3): /licenses/{name}, or one of its actions, its entry
 * (as the server's routes name it: upstream:<name>, a removed upstream's upstream-id:<id>; phase
 * 5b-5) and its type (when it is not the default) in the query. */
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
