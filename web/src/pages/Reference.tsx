import { useQuery } from "@tanstack/react-query";
import { useAccess } from "../lib/session";
import { Load } from "../ui/base";

interface Operation {
  operationId?: string;
  summary?: string;
  tags?: string[];
  parameters?: { name: string; in: string; required?: boolean; description?: string }[];
}
interface Spec {
  paths: Record<string, Record<string, Operation>>;
}

export function Reference() {
  const { guest, operations } = useAccess();
  const spec = useQuery({
    queryKey: ["spec"],
    queryFn: async () => {
      const r = await fetch("/api/v1/openapi.json");
      if (!r.ok) throw new Error("The API description could not be loaded.");
      return (await r.json()) as Spec;
    },
  });
  return (
    <>
      <div className="head">
        <h1>API reference</h1>
        <p>
          Everything on these pages is available over HTTP. Generate a client from the{" "}
          <a href="/api/v1/openapi.json">OpenAPI description</a>.
        </p>
      </div>
      {guest && <p>You need no key. Guests share a limit on requests.</p>}
      <pre className="secret">
        curl {!guest && '-H "Authorization: Bearer $KEY" '}
        {window.location.origin}/api/v1/routes/routers?address=1.1.1.1
      </pre>
      <Load of={spec}>
        {(s) => {
          const all = Object.entries(s.paths)
            .flatMap(([path, ops]) =>
              Object.entries(ops).map(([method, op]) => ({ path, method, op, tag: op.tags?.[0] ?? "Other" })),
            )
            .filter(({ op }) => operations === undefined || operations.includes(op.operationId ?? ""));
          return [...new Set(all.map((o) => o.tag))].map((tag) => (
            <section key={tag}>
              <h2>{tag}</h2>
              <ul className="operations">
                {all
                  .filter((o) => o.tag === tag)
                  .map(({ path, method, op }) => (
                    <li key={method + path}>
                      <details>
                        <summary>
                          <code>
                            {method.toUpperCase()} {path}
                          </code>{" "}
                          {op.summary}
                        </summary>
                        {op.parameters === undefined || op.parameters.length === 0 ? (
                          <p className="hint">No parameters.</p>
                        ) : (
                          <dl className="facts">
                            {op.parameters.map((p) => (
                              <div className="fact" key={p.name}>
                                <dt>{p.name}</dt>
                                <dd>
                                  {p.description ?? `In the ${p.in}`}
                                  {p.required === true && ". Required"}
                                </dd>
                              </div>
                            ))}
                          </dl>
                        )}
                      </details>
                    </li>
                  ))}
              </ul>
            </section>
          ));
        }}
      </Load>
    </>
  );
}
