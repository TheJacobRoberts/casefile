import type { ComponentProps } from "react";

type Variant = "secondary" | "primary" | "danger";

export function Button({
  variant = "secondary",
  type = "button",
  className,
  ...rest
}: ComponentProps<"button"> & { variant?: Variant }) {
  return <button type={type} className={`btn btn-${variant}${className ? ` ${className}` : ""}`} {...rest} />;
}
