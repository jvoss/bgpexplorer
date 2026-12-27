import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type SubmitEvent, useState } from "react";
import { ApiError, call, client } from "../lib/api";
import { askToSignIn, useSignIn } from "../lib/session";
import { Logo } from "../ui/Logo";
import { errorText, Notice, TextField } from "../ui/base";

/** Why single sign-on sent somebody back. */
const REASONS: Record<string, string> = {
  failed: "Single sign-on did not work. Try again. If it keeps failing, the server log has the reason.",
  denied: "Your account has no access here. Ask an administrator to add one of your groups to an access rule.",
  taken: "An account with your name already exists here. Ask an administrator to rename or remove it.",
  busy: "Too many attempts. Wait a minute, then try again.",
  unavailable: "The identity provider cannot be reached right now. Try again shortly.",
};

export function Login() {
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [own, setOwn] = useState(false);
  const queries = useQueryClient();
  const why = useSignIn();
  const options = useQuery({
    queryKey: ["auth-options"],
    queryFn: () => call(client.GET("/api/v1/auth/options")),
    staleTime: 60_000,
  });
  const login = useMutation({
    mutationFn: () => call(client.POST("/api/v1/auth/login", { body: { username, password } })),
    onSuccess: (me) => {
      askToSignIn(null);
      queries.setQueryData(["me"], me);
    },
  });
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    login.mutate();
  };
  const refused = login.error instanceof ApiError && login.error.status === 401;
  const reason = REASONS[why ?? ""];
  const sso = options.data?.sso;
  const local = options.data?.password !== false;
  // While the provider is down, a password is the way in.
  const asked = own || sso === undefined || why === "unavailable" || why === "failed";
  return (
    <main className="login">
      <div className="door">
        <header>
          <Logo size={48} />
          <h1>BGP Explorer</h1>
          <p>Sign in to see how your routers route.</p>
        </header>
        {login.error !== null ? (
          <Notice tone="critical">
            {refused ? "That username and password do not match an account." : errorText(login.error)}
          </Notice>
        ) : (
          reason !== undefined && <Notice tone="critical">{reason}</Notice>
        )}
        {sso !== undefined && (
          <a className="button primary" href="/api/v1/auth/sso/start">
            Sign in with {sso}
          </a>
        )}
        {local && asked && (
          <form onSubmit={submit}>
            {sso !== undefined && <p className="or">or with an account of this site</p>}
            <TextField label="Username" value={username} onChange={setUsername} autoComplete="username" required />
            <TextField
              label="Password"
              type="password"
              value={password}
              onChange={setPassword}
              autoComplete="current-password"
              required
            />
            <button type="submit" className={sso === undefined ? "primary" : undefined} disabled={login.isPending}>
              Sign in
            </button>
          </form>
        )}
        {((local && !asked) || options.data?.public === true) && (
          <footer>
            {local && !asked && (
              <button type="button" className="link" onClick={() => setOwn(true)}>
                Use an account of this site
              </button>
            )}
            {options.data?.public === true && (
              <button type="button" className="link" onClick={() => askToSignIn(null)}>
                Continue without signing in
              </button>
            )}
          </footer>
        )}
      </div>
    </main>
  );
}
