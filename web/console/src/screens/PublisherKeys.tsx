import { useState } from 'react'
import { Button, Card, Confirm, Empty, ErrorBox, Field, Loading, Mono, Note, PageTitle, Table, when } from '../components/ui'
import { useAction } from '../lib/action'
import { useLoad, useTenant } from '../lib/context'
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

/** An entry a key's removal with purge_held purged or kept (spec 0053). */
export interface PurgedEntry {
  build: string
  name: string
  version: string
  platform: string
  slot: string
  /** a kept entry's: how many of the tenant's channels hold a release of it */
  channels?: number
}

/** What a key's removal with purge_held did: the builds it published that no release held, purged,
 * and those placed, kept and revoked (still served until their bodies are blocked). */
export interface Purge {
  purged: PurgedEntry[]
  kept: PurgedEntry[]
}

/** The route of a key's removal: with purge_held, the builds it published that no release holds go
 * too (a stolen key). */
export function removePath(api: string, id: string, purge: boolean) {
  return `${api}/publisher-keys/${seg(id)}${purge ? '?purge_held=true' : ''}`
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
  const { busy, failure, act } = useAction('The keys', list.reload)
  const [adding, setAdding] = useState(false)
  const [line, setLine] = useState('')
  const [days, setDays] = useState(365)
  const [removing, setRemoving] = useState<PublisherKey | null>(null)
  const [purge, setPurge] = useState(false)
  const [purged, setPurged] = useState<Purge | null>(null)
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
    const withPurge = purge
    setRemoving(null)
    setPurged(null)
    act(async () => {
      const r = await client.del<Purge>(removePath(api, k.id, withPurge))
      if (withPurge) setPurged(r.data)
    }).then(() => list.reload())
  }
  return (
    <>
      <PageTitle title="Publisher keys">
        <span className="pb-1 text-ink-muted">Keys CI signs its requests with: they publish as the tenant, into <Mono>{ownSource(tenant)}</Mono>. They never sign in here.</span>
      </PageTitle>
      <Card title="Keys" actions={<Button tone="outline" onClick={() => setAdding(!adding)}>{adding ? 'Close' : '+ Key'}</Button>}>
        <div className="flex flex-col gap-4">
          {adding && (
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
          <Note>A key holds no grant: it publishes any name into the tenant's catalogue, writes the metadata of its own entries and attaches
            their documents, and does nothing else. The channels whose rules or follows take <Mono>{ownSource(tenant)}</Mono> place what it
            publishes.</Note>
          {failure != null && <ErrorBox error={failure} />}
          {purged && <PurgeResult purge={purged} />}
          {list.error ? <ErrorBox error={list.error} /> : !list.data ? <Loading /> : keys.length === 0 ? <Empty>No key publishes as the tenant.</Empty> : (
            <Table
              rows={keys}
              rowKey={(k) => k.id}
              columns={[
                ['Key', (k) => <span className="flex flex-col"><Mono>{k.fingerprint}</Mono><span className="text-[13px] text-ink-muted">{k.type}{k.title && ` · ${k.title}`}</span></span>],
                ['Expires', (k) => (k.expires_at ? when(k.expires_at) : <span className="text-ink-muted">never</span>)],
                ['Last used', (k) => (k.last_used_at ? when(k.last_used_at) : <span className="text-ink-muted">never</span>)],
                ['Added', (k) => <span className="text-[13px]">{when(k.created_at)} <span className="text-ink-muted">by <Mono>{k.created_by}</Mono></span></span>],
                ['', (k) => <Button tone="danger-outline" disabled={busy} onClick={() => { setPurge(false); setRemoving(k) }}>Remove…</Button>],
              ]}
            />
          )}
        </div>
      </Card>
      <Confirm open={removing !== null} title="Remove this key?" confirm="Remove" danger onConfirm={remove} onClose={() => setRemoving(null)}>
        <p>{removing && <Mono>{removing.fingerprint}</Mono>} stops working at once: CI signing with it can no longer publish.</p>
        <label className="flex items-center gap-2 text-[13px]">
          <input type="checkbox" checked={purge} onChange={(e) => setPurge(e.target.checked)} />
          Also purge the builds it published that no release holds (a stolen key)
        </label>
        <p className="text-[13px] text-ink-muted">Those placed in channels stay there, revoked: still served until their bodies are blocked.</p>
      </Confirm>
    </>
  )
}

/** What a removal with purge_held purged, and the entries it kept, revoked. */
function PurgeResult({ purge }: { purge: Purge }) {
  return (
    <div role="status" className="flex flex-col gap-2">
      <p className="m-0">Purged {purge.purged.length} {purge.purged.length === 1 ? 'build' : 'builds'} no release held.</p>
      {purge.kept.length > 0 && (
        <>
          <p className="m-0">Kept, revoked and still served (block their bodies to stop that):</p>
          <Table rows={purge.kept} rowKey={(k) => k.build} columns={[
            ['Extension', (k) => <Mono>{k.name}</Mono>],
            ['Version', (k) => <Mono>{k.version}</Mono>],
            ['Platform', (k) => <Mono>{k.platform}</Mono>],
            ['Channels', (k) => String(k.channels ?? 0)],
          ]} />
        </>
      )}
    </div>
  )
}
