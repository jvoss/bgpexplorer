import { MutationCache, QueryCache, QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { RouterProvider } from "@tanstack/react-router";
import { useEffect } from "react";
import { ApiError } from "./lib/api";
import { meQuery, useSignIn } from "./lib/session";
import { themeQuery, wear } from "./lib/theme";
import { Login } from "./pages/Login";
import { makeRouter } from "./router";
import { Load } from "./ui/base";

export function makeClient(): QueryClient {
  // A session can end, and access can change, while the page is open. Any
  // refusal asks again who this is, which brings back sign-in when needed.
  const onError = (e: unknown) => {
    if (e instanceof ApiError && (e.status === 401 || e.status === 403))
      void client.invalidateQueries({ queryKey: ["me"] });
  };
  const client = new QueryClient({
    queryCache: new QueryCache({ onError: (e, q) => q.queryKey[0] !== "me" && onError(e) }),
    mutationCache: new MutationCache({ onError }),
    defaultOptions: {
      queries: { retry: (n, e) => n < 2 && (!(e instanceof ApiError) || e.status >= 500), staleTime: 5_000 },
    },
  });
  return client;
}

/** Keeps the page in the colors of the site, at sign-in too. */
function Colors() {
  const { data } = useQuery(themeQuery);
  useEffect(() => {
    if (data !== undefined) wear(data.colors);
  }, [data]);
  return null;
}

function Gate({ router }: { router: ReturnType<typeof makeRouter> }) {
  const me = useQuery(meQuery);
  const signIn = useSignIn();
  if (me.error instanceof ApiError && me.error.status === 401) return <Login />;
  if (me.data?.role === "guest" && signIn !== null) return <Login />;
  return <Load of={me}>{() => <RouterProvider router={router} />}</Load>;
}

export function App({ router, client }: { router: ReturnType<typeof makeRouter>; client: QueryClient }) {
  return (
    <QueryClientProvider client={client}>
      <Colors />
      <Gate router={router} />
    </QueryClientProvider>
  );
}
