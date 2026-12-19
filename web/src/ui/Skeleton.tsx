// A placeholder shape sized by the caller (via CSS) to match the final layout.
// The wrapper announces loading once; the shapes are hidden from assistive
// technology.
export function Skeleton({ lines = 1, label = "Loading" }: { lines?: number; label?: string }) {
  return (
    <div role="status" aria-label={label} className="skeleton-group">
      {Array.from({ length: lines }, (_, i) => (
        <span key={i} className="skeleton" aria-hidden="true" />
      ))}
    </div>
  );
}
