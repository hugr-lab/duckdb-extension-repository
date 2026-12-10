import { useState } from 'react'
import { Button, Card, Confirm, Empty, ErrorBox, Field, Loading, Mono, Note, PageTitle, Pager, Table, when } from '../components/ui'
import { usePaged, useTenant } from '../lib/context'
import { seg } from '../lib/http'

// Blocks (spec 0008; console phase 2b): bodies the tenant refuses, by hash. Blocking yanks their
// releases in every channel; publication and upstream intake refuse them from then on.

/** A catalogue build with a blocked body (spec 0041: what the body is). */
export interface BlockedBuild {
  source: string
  name: string
  version: string
  platform: string
  slot: string
  package_type?: string
}

interface Block {
  body_hash: string
  reason: string
  created_at: string
  created_by: string
  builds?: BlockedBuild[]
}

/** What a blocked body is, in words: its first build in the catalogue (every source's, spec 0053 phase
 * 5b-5) and how many more; nothing the catalogue holds (blocked ahead of time, or collected since). */
export function whatItIs(bs: BlockedBuild[] | undefined) {
  if (!bs || bs.length === 0) return ''
  const b = bs[0]
  return `${b.name} ${b.version}, ${b.platform}, ${b.source}${bs.length > 1 ? ` (+${bs.length - 1})` : ''}`
}

export function Blocks() {
  const { client, api } = useTenant()
  const [hash, setHash] = useState('')
  const [reason, setReason] = useState('')
  const [confirming, setConfirming] = useState(false)
  const [unblocking, setUnblocking] = useState('')
  const [busy, setBusy] = useState(false)
  const [failure, setFailure] = useState<unknown>(null)
  const list = usePaged<Block>(async (cursor, limit) => {
    const q = new URLSearchParams({ limit: String(limit) })
    if (cursor) q.set('cursor', cursor)
    const r = await client.get<{ blocks: Block[]; next?: string }>(`${api}/blocks?${q}`)
    return { items: r.data.blocks, next: r.data.next }
  }, [api])
  const act = async (fn: () => Promise<unknown>) => {
    if (busy) return
    setBusy(true)
    setFailure(null)
    try {
      await fn()
      setHash('')
      setReason('')
    } catch (e) {
      setFailure(e)
    }
    setBusy(false)
    list.reload()
  }
  return (
    <>
      <PageTitle title="Blocks">
        <span className="pb-1 text-ink-muted">Bodies this tenant refuses, by their hash.</span>
      </PageTitle>
      <Card title="Block a body">
        <form className="flex flex-col gap-4" onSubmit={(e) => { e.preventDefault(); setConfirming(true) }}>
          <div className="grid grid-cols-[1fr_1fr] gap-4">
            <Field label="Body hash" hint="a release's body hash, from its page"><input className="field font-mono" required pattern="[0-9a-f]{64}" title="64 lowercase hex characters" value={hash} onChange={(e) => setHash(e.target.value.trim())} /></Field>
            <Field label="Reason"><input className="field" required maxLength={400} value={reason} onChange={(e) => setReason(e.target.value)} /></Field>
          </div>
          <Note>Blocking yanks every release with this body, in every channel, and keeps it out of the tenant's channels from every source (the tenant's own publications, another tenant's, the server's upstreams) from then on.</Note>
          {failure != null && <ErrorBox error={failure} />}
          <div><Button type="submit" tone="danger" disabled={busy}>Block…</Button></div>
        </form>
      </Card>
      {list.error ? <ErrorBox error={list.error} /> : list.loading && !list.data ? <Loading /> : list.items.length === 0 ? <Empty>Nothing blocked.</Empty> : (
        <Table rows={list.items} rowKey={(b) => b.body_hash} columns={[
          ['Body hash', (b) => <Mono>{b.body_hash}</Mono>],
          ['What it is', (b) => (whatItIs(b.builds) ? <span className="text-[13px]" title={(b.builds ?? []).map((x) => `${x.source} ${x.name} ${x.version} ${x.platform}`).join('\n')}>{whatItIs(b.builds)}</span>
            : <span className="text-[13px] text-ink-muted">nothing in the catalogue</span>)],
          ['Reason', (b) => b.reason],
          ['Blocked', (b) => <span className="text-[13px] text-ink-muted">{when(b.created_at)} by {b.created_by}</span>],
          ['', (b) => <Button tone="outline" disabled={busy} onClick={() => setUnblocking(b.body_hash)}>Unblock…</Button>],
        ]} />
      )}
      <Pager page={list.page} size={list.size} count={list.items.length} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} onSize={list.setSize} />
      <Confirm open={confirming} title="Block this body?" confirm="Block" danger
        onConfirm={() => { setConfirming(false); act(() => client.post(`${api}/blocks`, { body: { body_hash: hash, reason } })) }} onClose={() => setConfirming(false)}>
        <p><Mono>{hash}</Mono></p>
        <p>Its releases are yanked in every channel; yanking cannot be undone, even by unblocking.</p>
      </Confirm>
      <Confirm open={unblocking !== ''} title="Unblock this body?" confirm="Unblock"
        onConfirm={() => { const h = unblocking; setUnblocking(''); act(() => client.del(`${api}/blocks/${seg(h)}`)) }} onClose={() => setUnblocking('')}>
        <p><Mono>{unblocking}</Mono></p>
        <p>It may be published or mirrored again. Releases already yanked stay yanked.</p>
      </Confirm>
    </>
  )
}
