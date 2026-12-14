import { encode } from 'uqr'

/** A QR code of text as an SVG, drawn from the module grid (dark modules on white, with a quiet zone). */
export function QrCode({ text, size = 180, label }: { text: string; size?: number; label: string }) {
  const { data } = encode(text, { ecc: 'M', border: 2 })
  const n = data.length
  let d = ''
  data.forEach((row, y) =>
    row.forEach((on, x) => {
      if (on) d += `M${x} ${y}h1v1h-1z`
    }),
  )
  return (
    <svg width={size} height={size} viewBox={`0 0 ${n} ${n}`} role="img" aria-label={label} shapeRendering="crispEdges" style={{ background: '#fff', borderRadius: 4 }}>
      <path d={d} fill="#000" />
    </svg>
  )
}
