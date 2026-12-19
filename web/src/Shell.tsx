import { ChevronDown, ListChecks, LogOut, ShieldCheck, TriangleAlert } from "lucide-react";
import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { setToken } from "./auth";
import type { Me } from "./types";
import { Button } from "./ui/Button";
import { Icon } from "./ui/Icon";
import { ThemeToggle } from "./ui/ThemeToggle";

export type Section = "queue" | "approvals";

// The signed-in frame: a slim rail on the left (navigation and theme), a thin
// development strip and a top strip with the identity menu above the page.
export function Shell({
  section,
  user,
  showApprovals,
  go,
  children,
}: {
  section: Section;
  user: Me | undefined;
  showApprovals: boolean;
  go: (hash: string) => void;
  children: ReactNode;
}) {
  return (
    <div className="shell">
      <a
        href="#main"
        className="skip-link"
        onClick={(e) => {
          // The address is the router (#/...), so a fragment link must not change it.
          e.preventDefault();
          document.getElementById("main")?.focus();
        }}
      >
        Skip to content
      </a>
      <header className="rail">
        <h1 className="brand rail-brand">Casefile</h1>
        <nav aria-label="Main" className="rail-nav">
          <RailLink href="#/" label="Queue" icon={ListChecks} active={section === "queue"} go={go} />
          {showApprovals && (
            <RailLink href="#/approvals" label="Approvals" icon={ShieldCheck} active={section === "approvals"} go={go} />
          )}
        </nav>
        <ThemeToggle />
      </header>
      <div className="shell-main">
        <section aria-label="Session">
          <p className="dev-strip">
            <Icon icon={TriangleAlert} />
            <span>Development sign-in</span>
          </p>
          <div className="topbar">
            <IdentityMenu user={user} />
          </div>
        </section>
        <main id="main" tabIndex={-1}>
          {children}
        </main>
      </div>
    </div>
  );
}

function RailLink({
  href,
  label,
  icon,
  active,
  go,
}: {
  href: string;
  label: string;
  icon: Parameters<typeof Icon>[0]["icon"];
  active: boolean;
  go: (hash: string) => void;
}) {
  return (
    <a
      href={href}
      className="rail-link"
      aria-current={active ? "page" : undefined}
      onClick={(e) => {
        e.preventDefault();
        go(href);
      }}
    >
      <Icon icon={icon} />
      <span>{label}</span>
    </a>
  );
}

// A disclosure button: Enter or Space opens it, Escape or a click outside
// closes it, and Escape returns focus to the button.
function IdentityMenu({ user }: { user: Me | undefined }) {
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const menuId = useId();

  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        setOpen(false);
        trigger.current?.focus();
      }
    };
    const onDown = (e: MouseEvent) => {
      if (!root.current?.contains(e.target as Node)) setOpen(false);
    };
    const onFocusOut = (e: FocusEvent) => {
      if (e.relatedTarget && !root.current?.contains(e.relatedTarget as Node)) setOpen(false);
    };
    const el = root.current;
    document.addEventListener("keydown", onKey);
    document.addEventListener("mousedown", onDown);
    el?.addEventListener("focusout", onFocusOut);
    return () => {
      document.removeEventListener("keydown", onKey);
      document.removeEventListener("mousedown", onDown);
      el?.removeEventListener("focusout", onFocusOut);
    };
  }, [open]);

  // Without a profile (the identity lookup failed) the menu still opens, so
  // there is always a way to sign out.
  const name = user ? user.display_name || user.id : "Account";
  return (
    <div className="identity" ref={root}>
      <button
        ref={trigger}
        type="button"
        className="identity-trigger"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        onClick={() => setOpen(!open)}
      >
        <span>{name}</span> {user && <span className="role">{user.role}</span>}
        <Icon icon={ChevronDown} />
      </button>
      {open && (
        <div id={menuId} role="group" aria-label="Account" className="identity-menu">
          {user && (
            <p className="identity-who">
              <span>{name}</span>
              <span className="role">{user.role}</span>
              <span className="mono muted">{user.id}</span>
            </p>
          )}
          <Button onClick={() => setToken(null)}>
            <Icon icon={LogOut} />
            Sign out
          </Button>
        </div>
      )}
    </div>
  );
}
