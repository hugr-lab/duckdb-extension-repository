import { useState } from 'react'
import { Button, Card, Confirm, Empty, ErrorBox, Field, Loading, Mono, Note, PageTitle, Table, when } from '../components/ui'
import { useAction } from '../lib/action'
import { useLoad, useTenant, useTenantKeys } from '../lib/context'
import { ownSource, seg } from '../lib/http'

// A tenant's publisher keys (spec 0023; spec 0053 phase 5a-3: the tenant's, no publisher's): the SSH
// keys its CI signs requests with, from any forge. A request one signs publishes as the tenant, into
// its own source (tenant:<name>); a key holds no grant and never signs in here.

export interface PublisherKey {
  id: string
  type: string
  fingerprint: string
  title: string
  public_key: string
  expires_at?: string
  created_at: string
  created_by: string
  last_used_at?: string
}

/** A version a key's removal took back (spec 0053 phase 5b-1). */
export interface TakenBackVersion {
  package_type?: string
  name: string
  version: string
}

/** The route of a key's removal: with a time (RFC 3339), every version of the tenant's own source it
 * published since then is taken back too (spec 0053 phase 5b-1: a stolen key). */
export function removePath(api: string, id: string, since = '') {
  return `${api}/publisher-keys/${seg(id)}${since ? `?${new URLSearchParams({ take_back_since: since })}` : ''}`
}

/** A datetime-local field's value (the browser's local time) as RFC 3339 in UTC without fractions;
 * '' for none or one that does not parse. */
export function sinceOf(local: string): string {
  if (!local) return ''
  const t = new Date(local)
  return Number.isNaN(t.getTime()) ? '' : t.toISOString().replace(/\.\d+Z$/, 'Z')
}

/** The body of POST …/publisher-keys: the public key's line, and its expiry in whole days (0: never),
 * as RFC 3339 without fractions. */
export function keyBody(line: string, days: number, now = Date.now()) {
  const body: { public_key: string; expires_at?: string } = { public_key: line.trim() }
  if (days > 0) body.expires_at = new Date(now + days * 86_400_000).toISOString().replace(/\.\d+Z$/, 'Z')
  return body
}

export function PublisherKeys() {
  const { client, api, tenant } = useTenant()
  const path = `${api}/publisher-keys`
  const list = useLoad(() => client.get<{ keys: PublisherKey[] }>(path), [path])
  // spec 0053 phase 5b-1: with publishers.tenant_keys off only a server administrator adds and removes keys
  const tenantKeys = useTenantKeys()
  const mine = tenantKeys === true
  const { busy, failure, act } = useAction('The keys', list.reload)
  const [adding, setAdding] = useState(false)
  const [line, setLine] = useState('')
  const [days, setDays] = useState(365)
  const [removing, setRemoving] = useState<PublisherKey | null>(null)
  const [since, setSince] = useState('')
  const [takenBack, setTakenBack] = useState<TakenBackVersion[] | null>(null)
  const keys = list.data?.data.keys ?? []
  const add = (e: React.FormEvent) => {
    e.preventDefault()
    act(() => client.post(path, { body: keyBody(line, days) })).then((ok) => {
      if (ok) {
        setAdding(false)
        setLine('')
      }
      list.reload()
    })
  }
  const remove = () => {
    const k = removing!
    const from = sinceOf(since)
    setRemoving(null)
    setTakenBack(null)
    act(async () => {
      const r = await client.del<{ taken_back: TakenBackVersion[] }>(removePath(api, k.id, from))
      if (from) setTakenBack(r.data.taken_back ?? [])
    }).then(() => list.reload())
  }
  return (
    <>
      <PageTitle title="Publisher keys">
        <span className="pb-1 text-ink-muted">Keys CI signs its requests with: they publish as the tenant, into <Mono>{ownSource(tenant)}</Mono>. They never sign in here.</span>
      </PageTitle>
      <Card title="Keys" actions={mine && <Button tone="outline" onClick={() => setAdding(!adding)}>{adding ? 'Close' : '+ Key'}</Button>}>
        <div className="flex flex-col gap-4">
          {adding && mine && (
            <form className="flex flex-col gap-4" onSubmit={add}>
              <Note>The public half of the SSH key CI signs its requests with: the line of its .pub file. Make one with
                <Mono>ssh-keygen -t ed25519 -N '' -C ci -f publisher_key</Mono>; the private half stays a CI secret.</Note>
              <Field label="Public key" hint="ssh-ed25519 AAAA… comment, or ecdsa-sha2-nistp256">
                <textarea className="field font-mono" required rows={2} value={line} onChange={(e) => setLine(e.target.value)} />
              </Field>
              <label className="flex items-center gap-2 text-[13px] text-ink-muted"
                title="Within the server's limit on a key's lifetime (limits.ceilings.publisher_key_lifetime, a year by default)">expires
                <select className="field py-1 text-[13px]" value={days} onChange={(e) => setDays(Number(e.target.value))}>
                  {[90, 180, 365].map((d) => <option key={d} value={d}>in {d} days</option>)}
                  <option value={0}>never</option>
                </select>
              </label>
              <div><Button type="submit" tone="brand" disabled={busy}>Add</Button></div>
            </form>
          )}
          <Note>A key holds no grant: it publishes any name into the catalogue as the tenant's own source, writes the metadata of its own entries
            and attaches their documents, and does nothing else. The channels whose rules or follows take <Mono>{ownSource(tenant)}</Mono>, the
            tenant's and any other tenant's, place what it publishes.</Note>
          {tenantKeys === false && <Note>The server keeps tenant keys to its administrators (publishers.tenant_keys is off): a server
            administrator adds and removes this tenant's keys.</Note>}
          {failure != null && <ErrorBox error={failure} />}
          {takenBack && <TakenBackResult versions={takenBack} />}
          {list.error ? <ErrorBox error={list.error} /> : !list.data ? <Loading /> : keys.length === 0 ? <Empty>No key publishes as the tenant.</Empty> : (
            <Table
              rows={keys}
              rowKey={(k) => k.id}
              columns={[
                ['Key', (k) => <span className="flex flex-col"><Mono>{k.fingerprint}</Mono><span className="text-[13px] text-ink-muted">{k.type}{k.title && ` · ${k.title}`}</span></span>],
                ['Expires', (k) => (k.expires_at ? when(k.expires_at) : <span className="text-ink-muted">never</span>)],
                ['Last used', (k) => (k.last_used_at ? when(k.last_used_at) : <span className="text-ink-muted">never</span>)],
                ['Added', (k) => <span className="text-[13px]">{when(k.created_at)} <span className="text-ink-muted">by <Mono>{k.created_by}</Mono></span></span>],
                ['', (k) => (mine ? <Button tone="danger-outline" disabled={busy} onClick={() => { setSince(''); setRemoving(k) }}>Remove…</Button> : '')],
              ]}
            />
          )}
        </div>
      </Card>
      <Confirm open={removing !== null} title="Remove this key?" confirm="Remove" danger onConfirm={remove} onClose={() => setRemoving(null)}>
        <p>{removing && <Mono>{removing.fingerprint}</Mono>} stops working at once: CI signing with it can no longer publish.</p>
        <Field label="Take back what it published since" hint="optional, for a stolen key: every version it published from then on is taken back">
          <input className="field" type="datetime-local" value={since} onChange={(e) => setSince(e.target.value)} />
        </Field>
        <p className="text-[13px] text-ink-muted">A taken-back version is served and placed nowhere, in any channel, and never published again;
          only a server administrator lifts a take-back.</p>
      </Confirm>
    </>
  )
}

/** The versions a key's removal took back. */
function TakenBackResult({ versions }: { versions: TakenBackVersion[] }) {
  return (
    <div role="status" className="flex flex-col gap-2">
      <p className="m-0">Took back {versions.length} {versions.length === 1 ? 'version' : 'versions'} the key published.</p>
      {versions.length > 0 && (
        <Table rows={versions} rowKey={(v) => `${v.package_type ?? ''} ${v.name} ${v.version}`} columns={[
          ['Extension', (v) => <Mono>{v.name}</Mono>],
          ['Version', (v) => <Mono>{v.version}</Mono>],
        ]} />
      )}
    </div>
  )
}
