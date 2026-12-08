import { Empty, ErrorBox, Loading, Mono, Note, PageTitle, Table } from '../components/ui'
import { useLoad, useTenant } from '../lib/context'

// A tenant's limits (spec 0038), read only: for each, what is set, what applies and what is used. A
// server administrator sets them with the CLI or the API; growth past one is refused (429
// tenant-limit), nothing that exists is removed. Spec 0053 phase 5a-2: channels is the one limit.

/** One limit as GET …/limits answers it: set is "default", "unlimited" or a number; limit is the
 * number in force (an unlimited count is its ceiling). */
export interface Limit {
  set: string | number
  limit: number
  used: number
}

const names: [string, string][] = [['channels', 'Channels']]

/** A limit's value as it reads. */
export function limitText(v: string | number): string {
  return String(v)
}

export function Limits() {
  const { client, api } = useTenant()
  const l = useLoad(() => client.get<{ limits: Record<string, Limit> }>(`${api}/limits`), [api])
  const rows = l.data ? names.flatMap(([n, label]) => (l.data!.data.limits[n] ? [{ n, label, ...l.data!.data.limits[n] }] : [])) : []
  return (
    <>
      <PageTitle title="Limits">
        <span className="pb-1 text-ink-muted">What this tenant may grow to; a server administrator sets them.</span>
      </PageTitle>
      {l.error ? <ErrorBox error={l.error} /> : l.loading && !l.data ? <Loading /> : rows.length === 0 ? <Empty>No limits.</Empty> : (
        <>
          <Table rows={rows} rowKey={(r) => r.n} columns={[
            ['Limit', (r) => r.label],
            ['Used', (r) => <Mono>{limitText(r.used)}</Mono>],
            ['Applies', (r) => (
              <span className={r.used >= r.limit ? 'font-semibold text-danger' : undefined}>
                <Mono>{limitText(r.limit)}</Mono>{r.used >= r.limit ? ' (reached)' : ''}
              </span>
            )],
            ['Set', (r) => <Mono>{limitText(r.set)}</Mono>],
          ]} />
          <Note>A limit reached refuses growth of its kind (a new channel); a lowered limit removes nothing.</Note>
        </>
      )}
    </>
  )
}
