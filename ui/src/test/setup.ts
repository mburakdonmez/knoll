import { afterEach } from 'vitest'
import { cleanup, configure } from '@testing-library/react'

// findBy and waitFor wait up to 1 s by default. On a busy machine (a release
// build, indexing) a render can take longer, and the suite failed at random.
configure({ asyncUtilTimeout: 5000 })

afterEach(() => {
  cleanup()
  sessionStorage.clear()
  localStorage.clear()
})
