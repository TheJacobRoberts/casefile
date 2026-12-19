// A one-of-many control built from toggle buttons: aria-pressed carries the
// selection, and the pressed option is also drawn with an underline bar, so
// colour is not the only signal.
export function Segmented({
  label,
  options,
  value,
  onChange,
}: {
  label: string;
  options: ReadonlyArray<{ value: string; label: string }>;
  value: string;
  onChange: (value: string) => void;
}) {
  return (
    <div role="group" aria-label={label} className="segmented segmented-text">
      {options.map((o) => (
        <button key={o.label} type="button" aria-pressed={o.value === value} onClick={() => onChange(o.value)}>
          {o.label}
        </button>
      ))}
    </div>
  );
}
