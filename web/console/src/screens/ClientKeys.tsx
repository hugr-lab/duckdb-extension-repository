import { useState } from 'react'
import { Badge, Button, Card, Confirm, ErrorBox, Field, Loading, Mono, Note, Table, when } from '../components/ui'
import { useLoad, useTenant } from '../lib/context'
import { ApiError, seg } from '../lib/http'
import type { ClientKey } from './types'

/** The tenant's client keys (spec 0049): the keys that identify it to the source of a private
 * upstream. Its administrators read them here and copy a key's public key, to register it at the
 * source, and retire one; a server administrator (the server scope) registers one by its signer
 * reference. The Upstreams section is the tenant administrators': an auditor reads the keys through
 * the API, and if it opens this screen by its address it gets the list read-only. To a caller who
 * may not read them, nothing. */
export function ClientKeys() {
  const { client, api, perms } = useTenant()
  const [signer, setSigner] = useState('')
  const [shown, setShown] = useState<string | null>(null)
  const [copied, setCopied] = useState<'no' | 'yes' | 'failed'>('no')
  const [retiring, setRetiring] = useState<ClientKey | null>(null)
  const [busy, setBusy] = useState(false)
  const [failure, setFailure] = useState<unknown>(null)
  const { data, error, loading, reload } = useLoad(() => client.get<{ client_keys: ClientKey[]; next?: string }>(`${api}/client-keys?limit=500`), [api])
  if (error instanceof ApiError && error.status === 404) return null
  const keys = data?.data.client_keys ?? []
  const act = async (fn: () => Promise<unknown>) => {
    if (busy) return
    setBusy(true)
    setFailure(null)
    try {
      await fn()
    } catch (e) {
      setFailure(e instanceof ApiError && e.status === 412 ? new Error('The key changed meanwhile: it was read again.') : e)
    }
    setBusy(false)
    reload()
  }
  const retire = () => {
    const k = retiring!
    setRetiring(null)
    act(() => client.post(`${api}/client-keys/${seg(k.id)}/retire`, { ifMatch: k.etag }))
  }
  const copy = async (k: ClientKey) => {
    try {
      await navigator.clipboard.writeText(k.public_key)
      setCopied('yes')
    } catch {
      setCopied('failed') // no clipboard here (not a secure origin, or the browser refused): said below
    }
  }
  const open = keys.find((k) => k.id === shown)
  return (
    <Card title="Client keys" actions={<Button onClick={reload}>Refresh</Button>}>
      <p className="mb-4 mt-0 text-[13px] text-ink-muted">
        A client key identifies this tenant to the source of a private upstream: the source registers the key's public key, and kista proves
        it holds the key when it asks the source for a token. The private key stays in the server's key source.
      </p>
      {loading && !data ? <Loading /> : error ? <ErrorBox error={error} /> : keys.length === 0 ? (
        <Note>{perms.server
          ? 'This tenant has no client key. Make an RSA-2048 key in one of the server\'s key sources, as for a channel key, and register it below.'
          : 'This tenant has no client key, so nothing can sign for it yet. Registering one points kista at a key in the server\'s key sources: a server administrator does it, in the server\'s console (Tenants, this tenant, Upstreams) or with kista admin client-key add.'}</Note>
      ) : (
        <Table
          rows={keys}
          rowKey={(k) => k.id}
          columns={[
            ['Fingerprint', (k) => <Mono>{k.fingerprint}</Mono>],
            ['State', (k) => <Badge>{k.retired ? 'retired' : 'live'}</Badge>],
            ['Registered', (k) => when(k.created_at)],
            ...(perms.server ? [
              ['Signer', (k: ClientKey) => <Mono>{k.signer_ref ?? ''}</Mono>] as [string, (k: ClientKey) => JSX.Element],
              ['Protection', (k: ClientKey) => <span>{k.protection || '-'}</span>] as [string, (k: ClientKey) => JSX.Element],
            ] : []),
            ['', (k) => (
              <span className="flex gap-2">
                <Button tone="outline" expanded={shown === k.id} controls="client-key-public" label={`${shown === k.id ? 'Hide' : 'Show'} the public key of ${k.fingerprint}`}
                  onClick={() => { setCopied('no'); setShown(shown === k.id ? null : k.id) }}>{shown === k.id ? 'Hide public key' : 'Public key'}</Button>
                {!k.retired && perms.tenantAdmin && <Button tone="danger-outline" disabled={busy} label={`Retire the key ${k.fingerprint}`} onClick={() => setRetiring(k)}>Retire…</Button>}
              </span>
            )],
          ]}
        />
      )}
      {data?.data.next && <p className="mt-2 text-[13px] text-ink-muted">The oldest 500 keys are listed; the API lists the rest.</p>}
      {open && (
        <div className="mt-4 space-y-2">
          <div className="flex items-center gap-3 text-[13px]">
            <span>The public key of <Mono>{open.fingerprint}</Mono>: register it at the source, exactly as it is.</span>
            <Button tone="outline" onClick={() => copy(open)}>Copy</Button>
            {copied === 'yes' && <span role="status" className="text-success">Copied</span>}
          </div>
          {copied === 'failed' && (
            <p role="alert" className="m-0 text-[13px] text-danger">The browser did not copy it. Select the whole block below, from the BEGIN line to the END line, and copy it by hand.</p>
          )}
          <pre id="client-key-public" role="group" tabIndex={0} aria-label="public key" className="m-0 overflow-x-auto rounded-md bg-surface-soft p-3 font-mono text-[12px]">{open.public_key}</pre>
        </div>
      )}
      {failure != null && <div className="mt-3"><ErrorBox error={failure} /></div>}
      {perms.server && (
        <form className="mt-4 flex flex-wrap items-end gap-2 border-t border-line pt-4" onSubmit={(e) => { e.preventDefault(); act(() => client.post(`${api}/client-keys`, { body: { signer_ref: signer } }).then(() => setSigner(''))) }}>
          <Field label="Register a client key" hint="a signer reference (vault:…, kms:…, file:…) to a key made for this purpose: never a channel or an attestation key">
            <input className="field w-[28rem] font-mono" required value={signer} onChange={(e) => setSigner(e.target.value)} />
          </Field>
          <Button type="submit" disabled={busy}>Register key</Button>
        </form>
      )}
      <Confirm open={retiring !== null} title="Retire this client key?" confirm="Retire" danger onConfirm={retire} onClose={() => setRetiring(null)}>
        <p><Mono>{retiring?.fingerprint ?? ''}</Mono></p>
        <p>A retired key signs nothing and never comes back. Remove its public key at every source it was registered at; the key itself stays in the server's key source until the server's operator removes it.</p>
      </Confirm>
    </Card>
  )
}
