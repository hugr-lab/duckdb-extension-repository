import { Badge, Empty, ErrorBox, Loading, Mono, Note, PageTitle, Table } from '../components/ui'
import { useLoad } from '../lib/context'
import { type Client } from '../lib/http'

// The server's lists (server administrators): the upstream credentials configured on the server
// (spec 0009), whose settings are never shown.

export interface Credential {
  name: string
  kind: string
  tenants: string[]
  prefixes: string[]
  allow_public: boolean
  forwards_usage: { tenant: string; upstream: string }[]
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
            ['Forwards usage', (c) => (c.forwards_usage.length === 0 ? '' : c.forwards_usage.map((f) => `${f.tenant}/${f.upstream}`).join(', '))],
          ]}
        />
      )}
      <Note>A credential is sent only to its prefixes, for the tenants it lists; a repository upstream names it. Its secret stays in the
        server's configuration.</Note>
    </>
  )
}
