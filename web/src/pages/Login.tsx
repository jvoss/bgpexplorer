import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type SubmitEvent, useState } from "react";
import { ApiError, call, client } from "../lib/api";
import { askToSignIn, useSignIn } from "../lib/session";
import { Mascot } from "../ui/Mascot";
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
  return (
    <main className="login">
      <form onSubmit={submit}>
        <Mascot size={72} />
        <h1>BGP Explorer</h1>
        <p>Sign in to see how your routers route.</p>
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
        {options.data?.password !== false && (
          <>
            {sso !== undefined && <p className="hint">Or use an account of this site</p>}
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
          </>
        )}
        {options.data?.public === true && (
          <button type="button" className="link" onClick={() => askToSignIn(null)}>
            Continue without signing in
          </button>
        )}
      </form>
    </main>
  );
}
