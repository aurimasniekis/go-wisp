/** The Wisp mark: a small flame around a light. */
export function Logo({ size = 18 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" aria-hidden="true">
      <defs>
        <linearGradient id="wisp-logo" x1="6" y1="3" x2="18" y2="19" gradientUnits="userSpaceOnUse">
          <stop stopColor="#6366F1" />
          <stop offset="1" stopColor="#818CF8" />
        </linearGradient>
      </defs>
      <path d="M12 3c-4 3-6 6-6 9.5A6 6 0 0 0 18 12.5C18 9 16 6 12 3Z" stroke="url(#wisp-logo)" strokeWidth="1.8" />
      <circle cx="12" cy="13" r="2.5" fill="var(--mantine-primary-color-filled)" />
    </svg>
  )
}
