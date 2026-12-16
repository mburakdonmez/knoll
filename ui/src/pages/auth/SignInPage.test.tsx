import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { ApiClient } from '../../api/client'
import { RelayApi } from '../../api/relay'
import type { RelayInfo } from '../../api/types'
import { json, mockFetch } from '../../test/helpers'
import { SignInPage } from './SignInPage'

const info = (over: Partial<RelayInfo> = {}): RelayInfo => ({
  name: 'Relay',
  version: '0.2.27',
  signup: 'closed',
  plans: {} as RelayInfo['plans'],
  email_login: false,
  device_login: true,
  ...over,
})

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
})

describe('SignInPage on a relay without owner', () => {
  it('asks for the owner setup code and sends it with the first signup', async () => {
    const calls = mockFetch({
      'POST /api/v1/auth/signup': () => json(200, { token: 'ws_x', user: { id: 'u1', email: 'o@example.com' } }),
    })
    const onSignedIn = vi.fn()
    const relay = new RelayApi(new ApiClient({ getToken: () => null }), '')
    render(<SignInPage relay={relay} info={info({ owner_setup: true })} onSignedIn={onSignedIn} />)
    fireEvent.change(screen.getByLabelText('Email'), { target: { value: 'o@example.com' } })
    fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'password123' } })
    fireEvent.change(screen.getByLabelText('Password again'), { target: { value: 'password123' } })
    fireEvent.change(screen.getByLabelText(/Owner setup code/), { target: { value: ' ABCD-EFGH-JKMN-PQRS ' } })
    fireEvent.click(screen.getByRole('button', { name: 'Create account' }))
    await waitFor(() => expect(onSignedIn).toHaveBeenCalled())
    expect(calls.find((c) => c.path === '/api/v1/auth/signup')?.body).toMatchObject({ setup_code: 'ABCD-EFGH-JKMN-PQRS' })
  })

  it('takes an optional setup code while the owner email has no account', async () => {
    const calls = mockFetch({
      'POST /api/v1/auth/signup': () => json(200, { token: 'ws_x', user: { id: 'u1', email: 'o@example.com' } }),
    })
    const onSignedIn = vi.fn()
    const relay = new RelayApi(new ApiClient({ getToken: () => null }), '')
    render(
      <SignInPage
        relay={relay}
        info={info({ signup: 'open', owner_setup_email: true })}
        onSignedIn={onSignedIn}
        initialMode="signup"
      />,
    )
    const field = screen.getByLabelText(/Owner setup code/)
    expect((field as HTMLInputElement).required).toBe(false)
    fireEvent.change(screen.getByLabelText('Email'), { target: { value: 'o@example.com' } })
    fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'password123' } })
    fireEvent.change(screen.getByLabelText('Password again'), { target: { value: 'password123' } })
    fireEvent.change(field, { target: { value: 'ABCD-EFGH-JKMN-PQRS' } })
    fireEvent.click(screen.getByRole('button', { name: 'Create account' }))
    await waitFor(() => expect(onSignedIn).toHaveBeenCalled())
    expect(calls.find((c) => c.path === '/api/v1/auth/signup')?.body).toMatchObject({ setup_code: 'ABCD-EFGH-JKMN-PQRS' })
  })

  it('shows no setup code field on a relay with an owner', () => {
    const relay = new RelayApi(new ApiClient({ getToken: () => null }), '')
    render(<SignInPage relay={relay} info={info({ signup: 'open' })} onSignedIn={() => {}} initialMode="signup" />)
    expect(screen.queryByLabelText(/Owner setup code/)).toBeNull()
  })
})
