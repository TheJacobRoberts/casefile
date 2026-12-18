import { useState } from "react";
import { DEV_USERS, setToken } from "./auth";

export function SignIn() {
  const [pasted, setPasted] = useState("");

  return (
    <main>
      <h1>Casefile</h1>
      <p className="banner">
        Development sign-in only. These tokens are public; never use this against a real deployment.
      </p>
      <h2>Sign in</h2>
      <p>Pick a dev user:</p>
      <ul className="plain">
        {DEV_USERS.map((u) => (
          <li key={u.id}>
            <button type="button" onClick={() => setToken(u.token)}>
              Sign in as {u.id}
            </button>
          </li>
        ))}
      </ul>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          if (pasted.trim()) setToken(pasted.trim());
        }}
      >
        <label>
          Or paste a bearer token{" "}
          <input value={pasted} onChange={(e) => setPasted(e.target.value)} autoComplete="off" />
        </label>{" "}
        <button type="submit">Use token</button>
      </form>
    </main>
  );
}
