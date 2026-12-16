import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { ApiClient } from '../api/client'
import { bootstrapToken, currentToken } from '../api/token'
import { installBridge } from './bridge'
import { NotchApp } from './NotchApp'
import { installPointer } from './pointer'
import './notch.css'

// Before render: the native app may call set() at once.
installBridge()
installPointer()
bootstrapToken()

const client = new ApiClient({ getToken: currentToken })

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <NotchApp client={client} />
  </StrictMode>,
)
