import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { bootstrapToken } from './api/token'
import { bootstrapShell } from './lib/shell'
import { applyStoredTheme } from './lib/theme'
import { App } from './App'
import './styles.css'

bootstrapShell()
bootstrapToken()
applyStoredTheme()

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <App />
  </StrictMode>,
)
