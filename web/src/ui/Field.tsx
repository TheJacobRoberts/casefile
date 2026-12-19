import { useId, type InputHTMLAttributes, type ReactNode } from "react";

// A label tied to its input, with optional help text read with the input.
export function Field({
  label,
  help,
  mono,
  ...input
}: { label: ReactNode; help?: ReactNode; mono?: boolean } & InputHTMLAttributes<HTMLInputElement>) {
  const id = useId();
  const helpId = `${id}-help`;
  return (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      <input id={id} className={mono ? "mono" : undefined} aria-describedby={help ? helpId : undefined} {...input} />
      {help && (
        <p id={helpId} className="help">
          {help}
        </p>
      )}
    </div>
  );
}
