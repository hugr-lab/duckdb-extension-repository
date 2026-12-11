import { useEffect, useRef, useState } from 'react'
import { Badge, Button, Card, Confirm, Empty, ErrorBox, Field, Loading, Mono, Note, PageTitle, Table, when } from '../components/ui'
import { useAction } from '../lib/action'
import { useLoad } from '../lib/context'
import { ApiError, type Client, seg } from '../lib/http'
import { credentialGrammar } from '../lib/paste'

// The server's credentials (server administrators; spec 0049, simplified by spec 0053 phase 5b-4):
// the configuration file's entries and the credential rows, one name space, whose secrets are never
// shown. Spec 0053 phase 5c-7 (spec 0049's PR 3): a row is added, changed, removed and checked here;
// a file entry is the file's, and offers none. The check shown is this session's: no stored one.

/** A credential the configuration file names (upstreams.credentials). */
interface FileCredential {
  name: string
  origin: 'file'
  kind: string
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
  /** the upstreams that name it (spec 0053 phase 5b-6: the server's) */
  used_by: { upstream: string }[]
  created_at: string
  changed_at: string
  etag: string
}

export type Credential = FileCredential | CredentialRow

/** The server's client key (upstreams.client_key): one PKIX PEM block, as a token endpoint takes it. */
interface ClientKey {
  public_key: string
  fingerprint: string
  protection?: string
}

/** What a check answers (POST /credentials/{name}/check, spec 0049's "Check now"): the outcome of the
 * last token request for the row, made for this check unless retry_after_seconds is given. */
export interface CheckResult {
  outcome: string
  status?: number
  error?: string
  /** clock: positive when this server's clock is ahead */
  clock_skew_seconds?: number
  /** key: missing or changed */
  key_state?: string
  /** egress-host: the token endpoint's host */
  host?: string
  checked_at?: string
  retry_after_seconds?: number
}

/** A credential row's members as a form states them. */
interface RowForm {
  name: string
  prefix: string
  token_url: string
  client_id: string
  scope: string
  audience: string
  allow_public: boolean
}

/** The body of POST /credentials and of PUT /credentials/{name}: every member, as a PUT states them
 * (one left empty is cleared). */
export function rowBody(f: RowForm) {
  return { name: f.name.trim(), prefix: f.prefix.trim(), token_url: f.token_url.trim(), client_id: f.client_id.trim(), scope: f.scope.trim(),
    audience: f.audience.trim(), allow_public: f.allow_public }
}

/** A credential's route. */
export const credentialPath = (name: string) => `/credentials/${seg(name)}`

/** The endpoint's answer in a few words: "401 invalid_client"; '' without one. */
function answerOf(r: CheckResult) {
  return [r.status ? String(r.status) : '', r.error ?? ''].filter(Boolean).join(' ')
}

/** A check's outcome in words (spec 0049's "Check now"): what happened and what to do. */
export function outcomeText(r: CheckResult): string {
  const answer = answerOf(r)
  const answered = answer ? ` (it answered ${answer})` : ''
  switch (r.outcome) {
    case 'ok':
      return 'A token came: the credential works.'
    case 'client':
      return `The token endpoint refuses the client${answered}: register the server's client key's public key there for this client, or correct the client id.`
    case 'clock': {
      const s = r.clock_skew_seconds ?? 0
      return `The token endpoint refuses the client${answered}, and this server's clock is ${Math.abs(s)} seconds ${s > 0 ? 'ahead of' : 'behind'} the endpoint's: set this server's clock.`
    }
    case 'denied':
      return `The token endpoint knows the client and gives it no token${answered}: at the source, give the client the channels it is to read.`
    case 'egress-host':
      return `The token endpoint's host${r.host ? ` ${r.host}` : ''} is not on egress.hosts: the server's operator lists it.`
    case 'unreachable':
      return 'The token endpoint could not be reached (no connection, TLS, a timeout, or an address egress refuses): check its address, or egress.allow.'
    case 'no-token':
      return r.checked_at ? `The token endpoint gave no token${answered}.`
        : 'Nothing was asked: the credentials’ token requests are over their budget. Check again later.'
    case 'key':
      return r.key_state === 'changed'
        ? 'The server’s client key changed at its key source since kista opened it: no token is asked for. The server’s operator restores the key, and restarts.'
        : 'The server’s client key is missing (no upstreams.client_key, the key gone from its source or refused by it, or its source failing since the start): no token is asked for. A key whose source is back opens with no restart; otherwise the server’s operator sets or restores the key, and restarts.'
  }
  return `Outcome ${r.outcome}${answered}.`
}

/** When a check's answer is from, in words: asked now, or an earlier request's answer given again
 * (retry_after_seconds: the endpoint is asked again after so many seconds, whatever was written to
 * the row meanwhile). */
export function checkedText(r: CheckResult): string {
  if (r.retry_after_seconds != null) {
    const again = `a check asks the endpoint again after ${r.retry_after_seconds} seconds`
    return r.checked_at ? `Not asked now: the answer of the request of ${when(r.checked_at)}; ${again}.` : `Not asked: ${again}.`
  }
  return r.checked_at ? `Checked ${when(r.checked_at)}.` : ''
}

/** A check's answer, or the failure of its call. */
export type Checked = CheckResult | { failed: unknown }

/** A check's outcome where it was asked: one status that stays, its content what is known (empty
 * before a check, pending while it runs, then the outcome or the call's failure). */
export function CheckOutcome({ result, pending }: { result?: Checked; pending?: string }) {
  return (
    <span role="status" className="flex flex-col gap-0.5 text-[13px]">
      {!result ? (pending ? <span className="text-ink-muted">{pending}</span> : null)
        : 'failed' in result ? <span className="text-danger">The check could not be made: {result.failed instanceof Error ? result.failed.message : String(result.failed)}</span>
          : <>
            <span className={result.outcome === 'ok' ? 'text-success' : 'text-danger'}>{outcomeText(result)}</span>
            {checkedText(result) && <span className="text-ink-muted">{checkedText(result)}</span>}
          </>}
    </span>
  )
}

export function Credentials({ client }: { client: Client }) {
  const list = useLoad(() => client.get<{ credentials: Credential[] }>('/credentials'), [])
  const key = useLoad(() => client.get<ClientKey>('/credentials/client-key'), [])
  const noKey = key.error instanceof ApiError && key.error.status === 404
  const { busy, failure, act } = useAction('The credential', list.reload)
  const [adding, setAdding] = useState(false)
  // the row changed, by name: read from the list, so a reload (a 412 among them) gives its new members and ETag
  const [changing, setChanging] = useState('')
  // the row removed, by name: read from the list at the confirmation, as the change's is
  const [removing, setRemoving] = useState('')
  // this session's checks, by name: no check is stored (spec 0053 P53)
  const [checks, setChecks] = useState<ReadonlyMap<string, Checked>>(new Map())
  const check = async (name: string) => {
    let r: Checked
    try {
      r = (await client.post<CheckResult>(`${credentialPath(name)}/check`)).data
    } catch (e) {
      r = { failed: e }
    }
    setChecks((c) => new Map(c).set(name, r))
  }
  // a saved row is checked at once (spec 0049, "Check now": the console runs it when a credential is saved)
  const save = async (f: RowForm, row: CredentialRow | null) => {
    const ok = await act(async () => {
      if (!row) return client.post('/credentials', { body: rowBody(f) })
      try {
        return await client.put(credentialPath(row.name), { ifMatch: row.etag, body: rowBody(f) })
      } catch (e) {
        if (!(e instanceof ApiError && e.status === 412)) throw e
        list.reload() // the form is keyed by the row's ETag: it shows the row as it is now
        throw new Error('The credential changed meanwhile: your changes were not saved; the form shows the row as it is now.')
      }
    })
    if (!ok) return
    setAdding(false)
    setChanging('')
    list.reload()
    await check(f.name.trim())
  }
  const rows = list.data?.data.credentials ?? []
  const rowOf = (name: string) => rows.find((c): c is CredentialRow => c.origin === 'row' && c.name === name)
  const changed = rowOf(changing)
  const removed = rowOf(removing)
  const remove = async () => {
    const row = removed
    setRemoving('')
    if (!row) return
    if (await act(() => client.del(credentialPath(row.name), { ifMatch: row.etag }))) {
      setChecks((c) => {
        const next = new Map(c)
        next.delete(row.name)
        return next
      })
    }
    list.reload()
  }
  return (
    <>
      <PageTitle title="Upstream credentials">
        <span className="pb-1 text-ink-muted">The server's: the configuration file's (credentials:) and the rows written here, over the API or with the CLI,
          one name space. Never a secret: names, where each is sent, and who uses it.</span>
      </PageTitle>
      <Card title="Credentials" actions={!noKey && <Button tone="brand" onClick={() => { setChanging(''); setAdding(!adding) }}>{adding ? 'Close' : '+ Credential'}</Button>}>
        <div className="flex flex-col gap-4">
          {noKey && <Note>No row can be added without the server's client key (the Client key card below): a row's token requests are signed with it.</Note>}
          {adding && !noKey && <RowFields key="new" busy={busy} onSave={(f) => save(f, null)} />}
          {changed && <RowFields key={changed.etag} row={changed} busy={busy} onSave={(f) => save(f, changed)} onCancel={() => setChanging('')} />}
          {failure != null && <ErrorBox error={failure} />}
          {list.error ? <ErrorBox error={list.error} /> : !list.data ? <Loading /> : rows.length === 0 ? <Empty>No credentials.</Empty> : (
            <Table
              rows={rows}
              rowKey={(c) => c.name}
              columns={[
                ['Name', (c) => <Mono>{c.name}</Mono>],
                ['Defined in', (c) => <Badge>{c.origin === 'row' ? 'a row' : 'the file'}</Badge>],
                ['Kind', (c) => <Badge>{c.kind}</Badge>],
                ['Prefixes', (c) => <span className="flex flex-col">{(c.origin === 'row' ? [c.prefix] : c.prefixes).map((p) => <Mono key={p}>{p}</Mono>)}</span>],
                ['Public releases', (c) => (c.allow_public ? 'allowed' : 'no')],
                ['Used by', (c) => (c.origin !== 'row' ? <span className="text-ink-muted">-</span> : c.used_by.length === 0 ? <span className="text-ink-muted">none</span>
                  : <span className="flex flex-col">{c.used_by.map((u) => <Mono key={u.upstream}>{u.upstream}</Mono>)}</span>)],
                ['Check', (c) => (c.origin === 'row' ? <CheckOutcome result={checks.get(c.name)} /> : '')],
                ['', (c) => (c.origin !== 'row' ? '' : (
                  <span role="group" aria-label={`${c.name} actions`} className="flex flex-wrap gap-2">
                    <Button tone="outline" disabled={busy} onClick={() => act(() => check(c.name))}>Check now</Button>
                    <Button tone="outline" disabled={busy} onClick={() => { setAdding(false); setChanging(c.name) }}>Change…</Button>
                    <Button tone="danger-outline" disabled={busy} onClick={() => setRemoving(c.name)}>Remove…</Button>
                  </span>
                ))],
              ]}
            />
          )}
          <Note>A credential is sent only to its prefixes; a repository upstream, the server's, names it. A file entry is changed in the server's
            configuration, and its secret stays there; a row's assertion is signed by the server's client key. A check asks the row's token
            endpoint for a token now (a token it brings is kept for use); within 30 seconds of the last request it gives that request's answer
            again. The checks shown are this page's.</Note>
        </div>
      </Card>
      <ServerClientKey keyLoad={key} none={noKey} />
      <Confirm open={removing !== ''} title={`Remove the credential row ${removing}?`} confirm="Remove" danger onConfirm={remove}
        onClose={() => setRemoving('')}>
        {removed && removed.used_by.length > 0
          ? <p>The upstreams {removed.used_by.map((u) => u.upstream).join(', ')} name it: it is not removed until each names another credential or none.</p>
          : <p>No upstream names it. A row of the name added later does not make public what came through this one.</p>}
      </Confirm>
    </>
  )
}

/** A row's members: a new row's every member; a row's change, its name and prefix fixed (another
 * prefix is another credential). */
function RowFields({ row, busy, onSave, onCancel }: { row?: CredentialRow; busy: boolean; onSave: (f: RowForm) => void; onCancel?: () => void }) {
  const [f, setF] = useState<RowForm>(row
    ? { name: row.name, prefix: row.prefix, token_url: row.token_url, client_id: row.client_id, scope: row.scope ?? '', audience: row.audience ?? '', allow_public: row.allow_public }
    : { name: '', prefix: '', token_url: '', client_id: '', scope: '', audience: '', allow_public: false })
  const set = (k: keyof RowForm) => (e: React.ChangeEvent<HTMLInputElement>) => setF({ ...f, [k]: e.target.value })
  // the form's first field takes the focus when it opens
  const first = useRef<HTMLInputElement>(null)
  useEffect(() => first.current?.focus(), [])
  return (
    <form aria-label={row ? `Change ${row.name}` : 'New credential row'} className="flex flex-col gap-4 rounded-md border border-line p-4"
      onSubmit={(e) => { e.preventDefault(); onSave(f) }}>
      {row && <p className="m-0 text-[13px] font-semibold">Change <Mono>{row.name}</Mono>, for <Mono>{row.prefix}</Mono>: its prefix never changes (remove the row and add
        another).</p>}
      <div className="grid grid-cols-2 gap-4">
        {!row && <Field label="Name" hint={`what an upstream names: ${credentialGrammar}`}>
          <input ref={first} className="field font-mono" required pattern="[a-z][a-z0-9\-]{0,31}" value={f.name} onChange={set('name')} /></Field>}
        {!row && <Field label="Prefix" hint="https://…: its token is sent only to upstreams under it; never changed">
          <input className="field font-mono" required value={f.prefix} onChange={set('prefix')} /></Field>}
        <Field label="Token URL" hint="the token endpoint, as its provider gives it (the assertion's audience)">
          <input ref={row ? first : undefined} className="field font-mono" required value={f.token_url} onChange={set('token_url')} /></Field>
        <Field label="Client id" hint="the client the endpoint registered the server's client key for">
          <input className="field font-mono" required value={f.client_id} onChange={set('client_id')} /></Field>
        <Field label="Scope" hint="optional, as the endpoint wants"><input className="field font-mono" value={f.scope} onChange={set('scope')} /></Field>
        <Field label="Audience" hint="optional, as the endpoint wants"><input className="field font-mono" value={f.audience} onChange={set('audience')} /></Field>
      </div>
      <label className="flex items-center gap-2 text-[13px]">
        <input type="checkbox" checked={f.allow_public} onChange={(e) => setF({ ...f, allow_public: e.target.checked })} /> Allow public releases
        <span className="text-ink-muted">(what it brings may be made public, while its upstream is public)</span>
      </label>
      <div className="flex gap-2">
        <Button type="submit" tone="brand" disabled={busy}>{row ? 'Save' : 'Add'}</Button>
        {onCancel && <Button onClick={onCancel}>Cancel</Button>}
      </div>
    </form>
  )
}

/** The server's client key (spec 0053 phase 5b-4): its public key to copy, which a token endpoint
 * registers for the client of a credential row. A setting, upstreams.client_key: never changed here. */
function ServerClientKey({ keyLoad: key, none }: { keyLoad: { data?: { data: ClientKey }; error?: unknown }; none: boolean }) {
  const [copied, setCopied] = useState<'no' | 'yes' | 'failed'>('no')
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
