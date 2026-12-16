export function Logo({ size = 28 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 32 32" aria-hidden="true" focusable="false" className="logo">
      <path d="M2 28C2 15 8.5 6 16 6s14 9 14 22z" fill="var(--logo-hill)" />
      <path d="M10 28v-6a6 6 0 0 1 12 0v6z" fill="var(--logo-hole)" />
      <path
        d="M13.2 18.5c-.9-3.2-.7-6 .5-6.4 1.2-.3 2 2.7 2 5.7zM18.8 18.5c.9-3.2.7-6-.5-6.4-1.2-.3-2 2.7-2 5.7z"
        fill="var(--logo-ears)"
      />
    </svg>
  )
}
