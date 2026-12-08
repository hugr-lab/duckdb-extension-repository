import { useState, type ReactNode } from 'react'
import { Button, ErrorBox } from '../components/ui'
import { useTenant } from '../lib/context'
import { useAction } from '../lib/action'
import { holdInput, holdWords } from './Sources'

// A channel's hold (spec 0033): its delay, which its automatic placements wait for after a build's
// arrival (spec 0053: the one delay; phase 4d: a source's hold is gone). The form PUTs
// {"hold": "24h"} to the channel's …/hold route ("0" clears it; days are sent as hours).

export interface HoldFormProps {
  /** the …/hold route */
  path: string
  /** the form's accessible name ("channel hold") */
  label: string
  /** the hold as the API answers it (omitted for none); null while it is read */
  current?: string | null
  /** the words before the hold ("Hold", "Channel hold") */
  caption?: string
  /** a sentence after the hold, in the form's line */
  inline?: ReactNode
  onChanged: () => void
}

export function HoldForm(p: HoldFormProps) {
  const { client } = useTenant()
  const [value, setValue] = useState('')
  const { busy, failure, act } = useAction('The hold', p.onChanged)
  return (
    <div className="flex flex-col gap-2">
      <form role="group" aria-label={p.label} className="flex flex-wrap items-center gap-2 text-[13px]"
        onSubmit={(e) => {
          e.preventDefault()
          act(() => client.put(p.path, { body: { hold: holdInput(value) } })).then((ok) => {
            if (ok) {
              setValue('')
              p.onChanged()
            }
          })
        }}>
        <span className="text-ink-muted">{p.caption ?? 'Hold'}</span>
        <b>{p.current === null ? '…' : holdWords(p.current)}</b>
        {p.inline && <span className="text-ink-muted">{p.inline}</span>}
        <input aria-label="new hold" className="field w-32 py-1 font-mono text-[13px]" placeholder="24h, 2d, 0" required value={value}
          onChange={(e) => setValue(e.target.value)} />
        <Button type="submit" disabled={busy}>Set hold</Button>
      </form>
      {failure != null && <ErrorBox error={failure} />}
    </div>
  )
}
