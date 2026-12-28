import { createContext, useContext } from 'react'
import type { MicrophoneState } from '../../lib/microphone'
import type { OutputDevice as Device } from '../../lib/speaker'

/** The microphone of the user for the den of a page. MicrophoneProvider has it. */
export interface MicrophoneControls {
  state: MicrophoneState
  /** null: the system default. */
  device: Device | null
  select: (device: Device | null) => void
  /** Only the handler of a click calls it. */
  turnOn: () => void
  turnOff: () => void
}

export const MicrophoneContext = createContext<MicrophoneControls | null>(null)

export function useMicrophone(): MicrophoneControls {
  const m = useContext(MicrophoneContext)
  if (!m) throw new Error('useMicrophone needs a MicrophoneProvider')
  return m
}
