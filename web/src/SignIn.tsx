import { TriangleAlert } from "lucide-react";
import { useState } from "react";
import { DEV_USERS, setToken } from "./auth";
import { useTitle } from "./useTitle";
import { Button } from "./ui/Button";
import { Field } from "./ui/Field";
import { Icon } from "./ui/Icon";
import { ThemeToggle } from "./ui/ThemeToggle";

export function SignIn() {
  const [pasted, setPasted] = useState("");
  useTitle("Sign in");

  return (
    <main className="signin">
      <section className="panel signin-panel">
        <div className="signin-head">
          <h1 className="brand">Casefile</h1>
          <ThemeToggle />
        </div>
        <p className="notice notice-warn">
          <Icon icon={TriangleAlert} />
          <span>Development sign-in only. These tokens are public; never use this against a real deployment.</span>
        </p>
        <h2>Sign in</h2>
        <p className="hint">Pick a dev user:</p>
        <ul className="rows">
          {DEV_USERS.map((u) => (
            <li key={u.id} className="row">
              <span className="row-main">
                <span>{u.name}</span>
                <span className="mono muted">{u.id}</span>
              </span>
              <span className="role">{u.role}</span>
              <Button aria-label={`Sign in as ${u.id}`} onClick={() => setToken(u.token)}>
                Sign in
              </Button>
            </li>
          ))}
        </ul>
        <form
          className="token-form"
          onSubmit={(e) => {
            e.preventDefault();
            if (pasted.trim()) setToken(pasted.trim());
          }}
        >
          <Field
            label="Or paste a bearer token"
            mono
            value={pasted}
            onChange={(e) => setPasted(e.target.value)}
            autoComplete="off"
          />
          <Button type="submit" variant="primary">
            Use token
          </Button>
        </form>
      </section>
    </main>
  );
}
