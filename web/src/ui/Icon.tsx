import type { LucideIcon } from "lucide-react";

// Lucide icons; size and stroke come from tokens through the .icon class. Functional only: pass a
// label when the icon is the sole content of a control, otherwise it is hidden
// from assistive technology.
export function Icon({ icon: Glyph, label }: { icon: LucideIcon; label?: string }) {
  return (
    <Glyph
      className="icon"
      aria-hidden={label ? undefined : true}
      aria-label={label}
      role={label ? "img" : undefined}
    />
  );
}
