// The console's frame (spec 0015 phase 1b): the sections a screen offers go to the standalone
// sidebar, or to tabs above the content when a host's shell holds the console.
import { createContext, useContext, useEffect, useMemo, useState, type ReactNode } from 'react'
import type { LucideIcon } from 'lucide-react'

export interface NavItem {
  to: string
  label: string
  icon: LucideIcon
  /** The section's stable id (spec 0047: a tenant's sections, `catalogue`, `channels`, …): never
   * renamed nor given to another section; not a path, not a text. */
  id?: string
  /** Active on this path only, not below it. */
  end?: boolean
  /** The section the item is in, within its group ("Organisation", "Audit"): a heading above each
   * run of items in the same section. */
  section?: string
  /** That section's stable id (spec 0047 names it the item's group: `organisation`, `audit`). */
  sectionId?: string
  /** A count beside the label (spec 0041: the decisions that wait); none for 0. */
  badge?: number
}

/** A group's items in runs: each run of one section, with its heading; items without a section run
 * without one. The frame renders a run with a heading as a group the heading names. */
export function sectionRuns(items: NavItem[]) {
  const runs: { section?: string; items: NavItem[] }[] = []
  items.forEach((it, i) => {
    const last = runs[runs.length - 1]
    if (i > 0 && last.section === it.section) last.items.push(it)
    else runs.push({ section: it.section, items: [it] })
  })
  return runs
}

export interface NavGroup {
  /** A heading above the items ("Tenant acme"); none: no heading. */
  label?: ReactNode
  items: NavItem[]
}

/** Sections by the screen that offers them; the frame shows them in this order. */
const order = ['server', 'tenant']

interface Frame {
  embedded: boolean
  groups: NavGroup[]
  setGroup: (key: string, g: NavGroup | null) => void
}

const FrameContext = createContext<Frame>({ embedded: false, groups: [], setGroup: () => {} })

export function FrameProvider({ embedded, children }: { embedded: boolean; children: ReactNode }) {
  const [byKey, setByKey] = useState<Record<string, NavGroup>>({})
  const value = useMemo<Frame>(
    () => ({
      embedded,
      groups: order.flatMap((k) => (byKey[k] ? [byKey[k]] : [])),
      setGroup: (key, g) =>
        setByKey((m) => {
          const next = { ...m }
          if (g) next[key] = g
          else delete next[key]
          return next
        }),
    }),
    [embedded, byKey],
  )
  return <FrameContext.Provider value={value}>{children}</FrameContext.Provider>
}

export function useFrame() {
  return useContext(FrameContext)
}

/** Offers a screen's sections to the frame while it is shown. sig names the group's content, so
 * an equal group is not offered again. */
export function useSections(key: string, group: NavGroup | null, sig: string) {
  const { setGroup } = useFrame()
  useEffect(() => {
    setGroup(key, group)
    return () => setGroup(key, null)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, sig])
}
