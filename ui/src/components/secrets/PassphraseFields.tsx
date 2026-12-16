import { useId } from 'react'
import { MIN_PASSPHRASE, passphraseStrength } from '../../lib/secretsStore'

const STRENGTH_CLASS = { 'too short': 'warn-text', weak: 'warn-text', fair: '', strong: 'ok-text' } as const

/** A new passphrase typed two times, with a strength hint. The parent keeps the values only while its form is open. */
export function PassphraseFields({
  value,
  repeat,
  onValue,
  onRepeat,
  label = 'New passphrase',
}: {
  value: string
  repeat: string
  onValue: (v: string) => void
  onRepeat: (v: string) => void
  label?: string
}) {
  const id = useId()
  const strength = passphraseStrength(value)
  return (
    <>
      <div className="field">
        <label className="label" htmlFor={`${id}-new`}>
          {label}
        </label>
        <input
          id={`${id}-new`}
          type="password"
          value={value}
          onChange={(e) => onValue(e.target.value)}
          autoComplete="new-password"
          spellCheck={false}
          minLength={MIN_PASSPHRASE}
          required
          aria-describedby={`${id}-strength`}
        />
        <span id={`${id}-strength`} className="help" aria-live="polite">
          {value && (
            <>
              Strength: <span className={STRENGTH_CLASS[strength]}>{strength}</span>.{' '}
            </>
          )}
          {MIN_PASSPHRASE} or more characters. Long passphrases with mixed characters are stronger.
        </span>
      </div>
      <div className="field">
        <label className="label" htmlFor={`${id}-repeat`}>
          Type the passphrase again
        </label>
        <input
          id={`${id}-repeat`}
          type="password"
          value={repeat}
          onChange={(e) => onRepeat(e.target.value)}
          autoComplete="new-password"
          spellCheck={false}
          required
        />
        {repeat && repeat !== value && <span className="help warn-text">The passphrases are not the same yet.</span>}
      </div>
    </>
  )
}
