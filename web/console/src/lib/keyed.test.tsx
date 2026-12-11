import { afterEach, describe, expect, it } from 'vitest'
import { act, cleanup, render, screen, waitFor } from '@testing-library/react'
import { EpochContext, useKeyedLoad } from './context'

// useKeyedLoad (spec 0053 phase 5c-9, the coordinator's post-PR review): a read's data and its failure
// only while its key is the one they were read for; a failure stays useLoad's error, so a new sign-in
// (the epoch) reads it again.

afterEach(cleanup)

type Answer = { resolve: (v: string) => void; reject: (e: unknown) => void }

function Probe({ k, read }: { k: string; read: (k: string) => Promise<string> }) {
  const r = useKeyedLoad(k, () => read(k))
  return <span data-testid="out">{r.error !== undefined ? `error:${String(r.error)}` : r.data === undefined ? 'none' : `data:${r.data}`}</span>
}

describe('useKeyedLoad', () => {
  it("answers a key's data and failure only for that key, nothing while the key's read is on its way", async () => {
    const pending = new Map<string, Answer>()
    const read = (k: string) => new Promise<string>((resolve, reject) => { pending.set(k, { resolve, reject }) })
    const out = () => screen.getByTestId('out').textContent
    const { rerender } = render(<Probe k="a" read={read} />)
    expect(out()).toBe('none')
    await act(async () => pending.get('a')!.resolve('A'))
    expect(out()).toBe('data:A')
    rerender(<Probe k="b" read={read} />)
    expect(out()).toBe('none') // a's data, still held, is not b's
    await act(async () => pending.get('b')!.reject('b failed'))
    expect(out()).toBe('error:b failed')
    rerender(<Probe k="c" read={read} />)
    expect(out()).toBe('none') // b's failure, still held, is not c's
    await act(async () => pending.get('c')!.resolve('C'))
    expect(out()).toBe('data:C')
  })

  it('reads a failed key again after a new sign-in, and answers what it reads then', async () => {
    let ok = false
    let reads = 0
    const read = async (k: string) => {
      reads++
      if (!ok) throw new Error(`${k} is away`)
      return k.toUpperCase()
    }
    const at = (epoch: number) => <EpochContext.Provider value={epoch}><Probe k="a" read={read} /></EpochContext.Provider>
    const { rerender } = render(at(0))
    await waitFor(() => expect(screen.getByTestId('out').textContent).toBe('error:Error: a is away'))
    expect(reads).toBe(1)
    ok = true
    rerender(at(1))
    await waitFor(() => expect(screen.getByTestId('out').textContent).toBe('data:A'))
    expect(reads).toBe(2)
    // a read that went through is not read again at the next sign-in
    rerender(at(2))
    await new Promise((r) => setTimeout(r, 0))
    expect(reads).toBe(2)
  })
})
