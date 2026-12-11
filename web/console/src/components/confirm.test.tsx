import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { Confirm } from './ui'

// Spec 0053 phase 5c-8 (the coordinator's post-PR review): a confirmation closes as any dialog does,
// but while busy (its call in flight) it is not closed: Cancel and Escape abort the call (onAbort;
// without one Cancel is disabled and Escape ignored), and a close the browser forces opens it again.

beforeAll(() => {
  // jsdom has no modal dialogs: open and close as the attribute
  const proto = HTMLDialogElement.prototype as { showModal?: () => void; close: () => void }
  proto.showModal ??= function (this: HTMLDialogElement) {
    this.setAttribute('open', '')
  }
  proto.close = function (this: HTMLDialogElement) {
    this.removeAttribute('open')
  }
})

afterEach(cleanup)

type Props = { open?: boolean; busy?: boolean; onAbort?: () => void; onClose?: () => void }

function dialog(p: Props = {}) {
  const onClose = p.onClose ?? vi.fn()
  const ui = (q: Props) => (
    <Confirm open={q.open ?? true} title="Do it?" confirm="Do" busy={q.busy} onAbort={q.onAbort} onConfirm={() => {}} onClose={onClose}>
      <p>what it does</p>
    </Confirm>
  )
  const r = render(ui(p))
  return { onClose, d: screen.getByRole('dialog') as HTMLDialogElement, rerender: (q: Props) => r.rerender(ui({ ...p, ...q })) }
}

/** Escape on the dialog: its cancel event, cancelable, then (unless prevented) its close. */
function escape(d: HTMLDialogElement) {
  const e = new Event('cancel', { cancelable: true })
  d.dispatchEvent(e)
  if (!e.defaultPrevented) {
    d.close()
    d.dispatchEvent(new Event('close'))
  }
  return e
}

/** A close the browser makes whatever the page says. */
function forcedClose(d: HTMLDialogElement) {
  d.close()
  d.dispatchEvent(new Event('close'))
}

describe('a confirmation', () => {
  it('closes as any dialog does when not busy', () => {
    const { d, onClose } = dialog()
    expect(escape(d).defaultPrevented).toBe(false)
    expect(onClose).toHaveBeenCalledTimes(1)
    expect(d.hasAttribute('open')).toBe(false)
    cleanup()
    const second = dialog()
    forcedClose(second.d)
    expect(second.onClose).toHaveBeenCalledTimes(1)
    expect(second.d.hasAttribute('open')).toBe(false)
    cleanup()
    const third = dialog()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(third.onClose).toHaveBeenCalledTimes(1)
  })

  it('stays open while busy without an abort: Cancel disabled, Escape ignored, a forced close shown again', () => {
    const { d, onClose } = dialog({ busy: true })
    expect((screen.getByRole('button', { name: 'Cancel' }) as HTMLButtonElement).disabled).toBe(true)
    expect(escape(d).defaultPrevented).toBe(true)
    forcedClose(d)
    expect(d.hasAttribute('open')).toBe(true)
    expect(onClose).not.toHaveBeenCalled()
  })

  it('aborts the call in flight on Cancel and on Escape while busy, and closes nothing', () => {
    const onAbort = vi.fn()
    const { d, onClose } = dialog({ busy: true, onAbort })
    const cancel = screen.getByRole('button', { name: 'Cancel' }) as HTMLButtonElement
    expect(cancel.disabled).toBe(false)
    fireEvent.click(cancel)
    expect(escape(d).defaultPrevented).toBe(true)
    expect(onAbort).toHaveBeenCalledTimes(2)
    expect(onClose).not.toHaveBeenCalled()
    expect(d.hasAttribute('open')).toBe(true)
  })

  it('closes when the page closes it, busy or not', () => {
    const { d, onClose, rerender } = dialog({ busy: true })
    rerender({ open: false })
    d.dispatchEvent(new Event('close')) // the close its own close() fires
    expect(d.hasAttribute('open')).toBe(false)
    expect(onClose).toHaveBeenCalledTimes(1)
  })
})
