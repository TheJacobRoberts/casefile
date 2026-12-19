import type { ButtonHTMLAttributes } from "react";

// A small toggle for filters; aria-pressed carries the state, not only colour.
export function Chip({
  pressed,
  className,
  ...rest
}: { pressed: boolean } & Omit<ButtonHTMLAttributes<HTMLButtonElement>, "aria-pressed">) {
  return <button type="button" aria-pressed={pressed} className={`chip${className ? ` ${className}` : ""}`} {...rest} />;
}
