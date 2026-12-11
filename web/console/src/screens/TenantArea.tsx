import { Navigate, Route, Routes } from 'react-router-dom'
import { Ban, BarChart3, Boxes, Fingerprint, Gauge, Inbox, KeyRound, Library, List, Package, Send, ShieldCheck } from 'lucide-react'
import { type Perms, useLoad, useTenant } from '../lib/context'
import { useSections, type NavItem } from '../lib/frame'
import { HomeProvider, useHome } from '../lib/home'
import { Empty } from '../components/ui'
import { Access } from './Access'
import { Blocks } from './Blocks'
import { Catalogue, CatalogueNamePage } from './Catalogue'
import { Channel, Extension } from './Channel'
import { Channels } from './Channels'
import { Decisions } from './Decisions'
import { Events } from './Events'
import { GroupPage, Groups } from './Groups'
import { Identity } from './Identity'
import { Licenses } from './Licenses'
import { Limits } from './Limits'
import { PublisherKeys } from './PublisherKeys'
import { Release } from './Release'
import { Stats } from './Stats'

/** A tenant's sections, for whatever the caller's grants allow; they go to the frame's sidebar
 * (standalone) or tabs (embedded). A tenant administrator's pages share the home's reads (spec
 * 0041: the catalogue's matrix, the decision queue and its count). */
export function TenantArea({ label }: { label?: React.ReactNode }) {
  const { perms } = useTenant()
  if (perms.tenantAdmin) return <HomeProvider><Area label={label} /></HomeProvider>
  return <Area label={label} />
}

function Area({ label }: { label?: React.ReactNode }) {
  const { perms, client, api, base } = useTenant()
  const waiting = useHome()?.items.length ?? 0
  const keys = useKeysListed()
  const tabs = tenantSections(perms, base, waiting, keys)
  useSections('tenant', perms.anything ? { label, items: tabs } : null, `${base}|${tabs.map((t) => `${t.to}:${t.badge ?? ''}`).join(',')}`)
  if (!perms.anything) return <Empty>Nothing to administer here.</Empty>
  return (
    <Routes>
      <Route index element={<Navigate to={tabs[0]?.to ?? `${base}/events`} replace />} />
      <Route path="channels" element={<Channels />} />
      <Route path="channels/:c" element={<Channel />} />
      <Route path="channels/:c/extensions/:ext" element={<Extension />} />
      <Route path="channels/:c/releases/:ext/:id" element={<Release />} />
      <Route path="catalogue" element={<Catalogue />} />
      <Route path="catalogue/:name" element={<CatalogueNamePage />} />
      <Route path="catalogue/:source/:name" element={<CatalogueNamePage />} />
      <Route path="decisions" element={<Decisions />} />
      <Route path="blocks" element={<Blocks />} />
      <Route path="licenses" element={<Licenses />} />
      <Route path="limits" element={<Limits />} />
      <Route path="groups" element={<Groups />} />
      <Route path="groups/:g" element={<GroupPage />} />
      <Route path="access" element={<Access />} />
      <Route path="identity" element={<Identity />} />
      <Route path="publisher-keys" element={<PublisherKeys />} />
      <Route path="events" element={<Events key={api} client={client} path={`${api}/events`} title="Events" />} />
      <Route path="stats" element={<Stats />} />
      <Route path="*" element={<Empty>Not found.</Empty>} />
    </Routes>
  )
}

/** A tenant's sections' ids and their groups' (spec 0047; spec 0053 phase 5c-9, P44, the owner's:
 * twelve, the publisher keys their own section): an id names one section for good, never renamed nor
 * given to another; a section may stop being listed and new ones may come. Not paths: a route's first
 * segment is the id today, which is no rule. */
export const sectionIds = {
  catalogue: 'catalogue',
  decisions: 'decisions',
  channels: 'channels',
  groups: 'groups',
  access: 'access',
  identity: 'identity',
  publisherKeys: 'publisher-keys',
  blocks: 'blocks',
  licenses: 'licenses',
  limits: 'limits',
  events: 'events',
  stats: 'stats',
} as const

/** The groups' ids (spec 0047): the headings a run of sections stands under. */
export const groupIds = { Organisation: 'organisation', Audit: 'audit' } as const

/** Whether the tenant's Publisher keys section is listed (spec 0053 phase 5c-9, P44): to its
 * administrators, while the server's publishers.tenant_keys is on (the tenant's answer's tenant_keys;
 * a server administrator's view always, who adds a tenant's keys whatever the setting, as useTenantKeys
 * says) or the tenant holds a key (its keys' list, read only with the setting off). Not listed while
 * this is read; a failed read hides nothing (the page shows the failure; the API decides). */
export function useKeysListed(): boolean {
  const { client, api, perms } = useTenant()
  const listed = useLoad(async () => {
    if (!perms.tenantAdmin) return false
    if (perms.server) return true
    const on = await client.get<{ tenant_keys?: boolean }>(api).then((r) => r.data.tenant_keys !== false, () => true)
    if (on) return true
    return client.get<{ keys: unknown[] }>(`${api}/publisher-keys`).then((r) => (r.data.keys ?? []).length > 0, () => true)
  }, [api, perms.tenantAdmin, perms.server])
  return listed.data === true
}

/** The sections a caller's grants show in a tenant (the API decides what each answers), each with its
 * id (sectionIds) and its group's (groupIds); the first is its home: a tenant administrator's the
 * catalogue, with the decisions that wait under it (spec 0041), anyone else's its channels. keys: the
 * Publisher keys section is listed (useKeysListed). */
export function tenantSections(perms: Perms, base: string, waiting = 0, keys = false): NavItem[] {
  const admin = perms.server || perms.grants.some((g) => g.verbs.includes('admin'))
  const tabs: NavItem[] = []
  const item = (id: string, path: string, label: string, icon: NavItem['icon'], section?: keyof typeof groupIds): NavItem =>
    ({ id, to: `${base}/${path}`, label, icon, ...(section ? { section, sectionId: groupIds[section] } : {}) })
  // spec 0015 phases 2a, 2b: a group's administrators read their groups; the rest is a tenant administrator's
  if (perms.tenantAdmin) {
    // spec 0033: the tenant's administrators' home; a channel's administrators read the catalogue too
    // (spec 0053 phase 5c-3, P34: their channels' rules, by an entry's URL), their home staying
    // Channels, the + Rule of its Sources tab theirs (spec 0041; phase 5c-9)
    tabs.push(item(sectionIds.catalogue, 'catalogue', 'Catalogue', Library))
    tabs.push({ ...item(sectionIds.decisions, 'decisions', 'Needs a decision', Inbox), badge: waiting })
  }
  if (admin) tabs.push(item(sectionIds.channels, 'channels', 'Channels', Package))
  // the organisation: who may do what, and what the tenant holds besides its channels
  if (perms.tenantAdmin || perms.groups.length > 0) tabs.push(item(sectionIds.groups, 'groups', 'Groups', Boxes, 'Organisation'))
  if (perms.tenantAdmin) {
    tabs.push(item(sectionIds.access, 'access', 'Access', ShieldCheck, 'Organisation'))
    tabs.push(item(sectionIds.identity, 'identity', 'Identity', Fingerprint, 'Organisation'))
    if (keys) tabs.push(item(sectionIds.publisherKeys, 'publisher-keys', 'Publisher keys', Send, 'Organisation'))
    tabs.push(item(sectionIds.blocks, 'blocks', 'Blocks', Ban, 'Organisation'))
    tabs.push(item(sectionIds.licenses, 'licenses', 'Licences', KeyRound, 'Organisation'))
    tabs.push(item(sectionIds.limits, 'limits', 'Limits', Gauge, 'Organisation')) // spec 0038: read only, channels only (spec 0053 P45)
  }
  // the record: the tenant's events and its statistics
  if (perms.canAudit) tabs.push(item(sectionIds.events, 'events', 'Events', List, 'Audit'))
  if (admin || perms.canAudit) tabs.push(item(sectionIds.stats, 'stats', 'Statistics', BarChart3, 'Audit')) // the API scopes them to the caller's grants
  return tabs
}
