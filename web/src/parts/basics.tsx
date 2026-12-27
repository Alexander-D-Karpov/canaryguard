import { type ReactNode, useEffect, useId, useRef, useState } from 'react'
import { errorText } from '../lib/api.ts'
import { ago, full } from '../lib/format.ts'
import { Icon, type IconName } from './icon.tsx'

export function Button({
  icon,
  kind = '',
  children,
  type = 'button',
  ...rest
}: { icon?: IconName; kind?: string; children?: ReactNode } & React.ButtonHTMLAttributes<HTMLButtonElement>) {
  return (
    // oxlint-disable-next-line react/button-has-type
    <button className={`btn ${kind}`.trim()} type={type} {...rest}>
      {icon && <Icon name={icon} size={kind.includes('icon') ? 20 : 18} />}
      {children}
    </button>
  )
}

export function Segments<T extends string | number>({ label, value, options, onChange }: { label: string; value: T; options: [T, string][]; onChange: (v: T) => void }) {
  return (
    <div className="seg" role="group" aria-label={label}>
      {options.map(([v, name]) => (
        <button key={v} type="button" aria-pressed={v === value} onClick={() => onChange(v)}>
          {name}
        </button>
      ))}
    </div>
  )
}

export function Field({
  label,
  hint,
  error,
  mono,
  children,
}: {
  label: string
  hint?: ReactNode
  error?: string | undefined
  mono?: boolean
  children: (props: { id: string; 'aria-invalid': boolean; 'aria-describedby': string | undefined }) => ReactNode
}) {
  const id = useId()
  const described = error || hint ? `${id}-note` : undefined
  return (
    <div className={mono ? 'field m' : 'field'}>
      <label htmlFor={id}>{label}</label>
      {children({ id, 'aria-invalid': Boolean(error), 'aria-describedby': described })}
      {(error || hint) && (
        <small id={described} className={error ? 'bad' : 'muted'}>
          {error ?? hint}
        </small>
      )}
    </div>
  )
}

export function TextField({
  label,
  hint,
  error,
  mono,
  ...input
}: { label: string; hint?: ReactNode; error?: string | undefined; mono?: boolean } & React.InputHTMLAttributes<HTMLInputElement>) {
  return (
    <Field label={label} hint={hint} error={error} mono={mono ?? false}>
      {(p) => <input type="text" spellCheck={false} autoComplete="off" {...input} {...p} />}
    </Field>
  )
}

export function Loading() {
  // Быстрый ответ не должен мигать словом «Loading».
  const [late, setLate] = useState(false)
  useEffect(() => {
    const t = setTimeout(() => setLate(true), 400)
    return () => clearTimeout(t)
  }, [])
  return (
    <p className="muted" role="status">
      {late ? 'Loading' : ''}
    </p>
  )
}

export function Problem({ error, retry }: { error: unknown; retry?: (() => unknown) | undefined }) {
  return (
    <div className="note bad row" role="alert">
      <span>{errorText(error)}</span>
      {retry && (
        <Button kind="quiet" onClick={() => retry()}>
          Try again
        </Button>
      )}
    </div>
  )
}

/** Показывает загрузку, ошибку или содержимое. Уже показанное при ошибке не
 * прячет: старые числа полезнее пустого места. */
export function Answer<T>({
  query,
  children,
}: {
  query: { data: T | undefined; error: unknown; refetch: () => unknown }
  children: (data: T) => ReactNode
}) {
  return (
    <>
      {query.error !== null && <Problem error={query.error} retry={query.refetch} />}
      {query.data !== undefined ? children(query.data) : query.error === null && <Loading />}
    </>
  )
}

export function Empty({ children }: { children: ReactNode }) {
  return <div className="empty muted">{children}</div>
}

export function Ago({ at, now }: { at: number; now: number }) {
  return (
    <time dateTime={new Date(at).toISOString()} title={full(at)}>
      {ago(at, now)}
    </time>
  )
}

export function Dialog({ title, onClose, children }: { title: string; onClose: () => void; children: ReactNode }) {
  const ref = useRef<HTMLDialogElement>(null)
  const id = useId()
  useEffect(() => {
    const dialog = ref.current
    dialog?.showModal()
    return () => dialog?.close()
  }, [])
  return (
    <dialog
      ref={ref}
      aria-labelledby={id}
      onCancel={(e) => {
        e.preventDefault()
        onClose()
      }}
    >
      <div className="stack">
        <h2 id={id}>{title}</h2>
        {children}
      </div>
    </dialog>
  )
}

export function Confirm({
  title,
  text,
  action,
  onConfirm,
  onClose,
}: {
  title: string
  text: string
  action: string
  onConfirm: () => Promise<unknown>
  onClose: () => void
}) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const confirm = async () => {
    setBusy(true)
    setError(null)
    try {
      await onConfirm()
      onClose()
    } catch (e) {
      setError(e)
      setBusy(false)
    }
  }
  return (
    <Dialog title={title} onClose={onClose}>
      <p className="muted">{text}</p>
      {error !== null && <Problem error={error} />}
      <div className="row">
        <Button onClick={onClose}>Cancel</Button>
        <Button kind="danger" disabled={busy} onClick={() => void confirm()}>
          {action}
        </Button>
      </div>
    </Dialog>
  )
}

export function CopyButton({ text, label = 'Copy' }: { text: string; label?: string }) {
  const [done, setDone] = useState(false)
  useEffect(() => {
    if (!done) return undefined
    const t = setTimeout(() => setDone(false), 2000)
    return () => clearTimeout(t)
  }, [done])
  return (
    <Button
      icon="copy"
      onClick={() => {
        void navigator.clipboard.writeText(text).then(() => setDone(true))
      }}
    >
      <span role="status">{done ? 'Copied' : label}</span>
    </Button>
  )
}
