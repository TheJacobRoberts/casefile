import { Monitor, Moon, Sun, type LucideIcon } from "lucide-react";
import { Icon } from "./Icon";
import { setTheme, useTheme, type Theme } from "./theme";

const OPTIONS: ReadonlyArray<{ value: Theme; label: string; icon: LucideIcon }> = [
  { value: "system", label: "System", icon: Monitor },
  { value: "light", label: "Light", icon: Sun },
  { value: "dark", label: "Dark", icon: Moon },
];

export function ThemeToggle() {
  const current = useTheme();
  return (
    <div role="group" aria-label="Theme" className="segmented">
      {OPTIONS.map((o) => (
        <button
          key={o.value}
          type="button"
          aria-pressed={current === o.value}
          title={`${o.label} theme`}
          onClick={() => setTheme(o.value)}
        >
          <Icon icon={o.icon} />
          <span className="sr-only">{o.label}</span>
        </button>
      ))}
    </div>
  );
}
