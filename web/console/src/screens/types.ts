export interface Release {
  id: string
  name: string
  version: string
  platform: string
  slot: string
  abi: string
  build_duckdb_version?: string
  build_c_api?: string
  state: string
  visibility: string
  seq: number
  body_hash: string
  created_at: string
  created_by?: string
  state_changed_at?: string
  state_changed_by?: string
  origin: string
  provenance?: unknown
  /** whose release it is, and whether it is the channel's source of the name (spec 0031): only those are served */
  source: string
  selected: boolean
  /** its build was taken back (spec 0053 phase 5b-1; spec 0033 phase B's withdrawal): served nowhere */
  withdrawn?: boolean
  /** a taken-back build's reason, shown with the mark (spec 0053 phase 5b-1) */
  withdrawn_reason?: string
  /** a retired release's state before and when it was retired (spec 0042): served nowhere, restorable */
  retired_from?: string
  retired_at?: string
  etag: string
}

export interface Key {
  id: string
  fingerprint: string
  state: string
  trusted_since?: string
  state_changed_at: string
  state_changed_by: string
  created_at: string
  created_by: string
  etag: string
}

/** A tenant's client key (spec 0049). */
export interface ClientKey {
  id: string
  fingerprint: string
  retired: boolean
  /** One PKIX PEM block, as the source of a private upstream takes it. */
  public_key: string
  credentials: string[]
  signer_ref?: string // server administrators only
  protection?: string // server administrators only
  created_at: string
  retired_at?: string
  etag: string
}

export interface KeyView {
  keys: Key[]
  serving_key?: string
  active_key?: string
  unsigned_by_active?: number
  resigner?: { working: boolean; last_held_at: string; holder?: string }
}

export interface Event {
  id: string
  at: string
  kind: string
  outcome: string
  actor: string
  actor_name?: string
  subject: string
  data: unknown
  client?: string
  request: string
}

/** A document about a body (spec 0011), as the management API shows it. */
export interface Attachment {
  id: string
  body_hash: string
  kind: string
  media_type: string
  title: string
  size: number
  summary: Record<string, unknown>
  origin: string // tenant or publisher
  issued_at: string
  attached_by?: string
  supersedes?: string
  head?: boolean
  visibility?: string
  etag?: string
}
