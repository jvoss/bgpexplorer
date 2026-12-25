import { MutationCache, QueryCache, QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { RouterProvider } from "@tanstack/react-router";
import { ApiError } from "./lib/api";
import { meQuery } from "./lib/session";
import { Login } from "./pages/Login";
import { makeRouter } from "./router";
import { Load } from "./ui/base";

export function makeClient(): QueryClient {
  // A session can end while the page is open. Any refusal brings back sign-in.
  const onError = (e: unknown) => {
    if (e instanceof ApiError && e.status === 401) void client.resetQueries({ queryKey: ["me"] });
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

function Gate({ router }: { router: ReturnType<typeof makeRouter> }) {
  const me = useQuery(meQuery);
  if (me.error instanceof ApiError && me.error.status === 401) return <Login />;
  return <Load of={me}>{() => <RouterProvider router={router} />}</Load>;
}

export function App({ router, client }: { router: ReturnType<typeof makeRouter>; client: QueryClient }) {
  return (
    <QueryClientProvider client={client}>
      <Gate router={router} />
    </QueryClientProvider>
  );
}
