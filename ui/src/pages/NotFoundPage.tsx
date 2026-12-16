import { Link } from 'wouter'

export function NotFoundPage() {
  return (
    <div className="page">
      <h1>Page not found</h1>
      <p className="muted">
        This address does not exist. <Link href="/dens">Go to your dens</Link>.
      </p>
    </div>
  )
}
