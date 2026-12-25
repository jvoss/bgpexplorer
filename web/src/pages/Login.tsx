import { useMutation, useQueryClient } from "@tanstack/react-query";
import { type SubmitEvent, useState } from "react";
import { ApiError, call, client } from "../lib/api";
import { Mascot } from "../ui/Mascot";
import { errorText, Notice, TextField } from "../ui/base";

export function Login() {
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const queries = useQueryClient();
  const login = useMutation({
    mutationFn: () => call(client.POST("/api/v1/auth/login", { body: { username, password } })),
    onSuccess: (me) => queries.setQueryData(["me"], me),
  });
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    login.mutate();
  };
  const refused = login.error instanceof ApiError && login.error.status === 401;
  return (
    <main className="login">
      <form onSubmit={submit}>
        <Mascot size={72} />
        <h1>BGP Explorer</h1>
        <p>Sign in to see how your routers route.</p>
        {login.error !== null && (
          <Notice tone="critical">
            {refused ? "That username and password do not match an account." : errorText(login.error)}
          </Notice>
        )}
        <TextField label="Username" value={username} onChange={setUsername} autoComplete="username" required />
        <TextField
          label="Password"
          type="password"
          value={password}
          onChange={setPassword}
          autoComplete="current-password"
          required
        />
        <button type="submit" className="primary" disabled={login.isPending}>
          Sign in
        </button>
      </form>
    </main>
  );
}
