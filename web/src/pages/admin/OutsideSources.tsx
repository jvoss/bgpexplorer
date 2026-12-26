import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type SubmitEvent, useState } from "react";
import { call, client, type Sources } from "../../lib/api";
import { stamp } from "../../lib/format";
import { sourcesQuery } from "../../lib/queries";
import { useCan } from "../../lib/session";
import { errorText, Field, Load, Notice } from "../../ui/base";

type Policy = Pick<Sources["policy"], "allow_private" | "ranges" | "enabled">;

function useSave(done?: () => void) {
  const queries = useQueryClient();
  return useMutation({
    // Only what can be set. The answer also tells who changed it last, which the server does not take back.
    mutationFn: ({ allow_private, ranges, enabled }: Policy) =>
      call(client.PUT("/api/v1/sources", { body: { allow_private, ranges, enabled } })),
    onSuccess: async () => {
      await queries.invalidateQueries();
      done?.();
    },
  });
}

function Ranges({ policy }: { policy: Policy }) {
  const admin = useCan("admin");
  const [text, setText] = useState(policy.ranges.join("\n"));
  const save = useSave();
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    save.mutate({ ...policy, ranges: text.split(/[\s,]+/).filter(Boolean) });
  };
  return (
    <form onSubmit={submit} className="ranges">
      {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
      {save.isSuccess && <Notice tone="good">Ranges saved.</Notice>}
      <Field label="Ask only about these ranges" hint="One prefix per line. Empty means every public address">
        {(id, describedBy) => (
          <textarea
            id={id}
            aria-describedby={describedBy}
            rows={6}
            className="addr"
            value={text}
            disabled={!admin}
            placeholder={"8.8.8.0/24\n2606:4700::/32"}
            onChange={(e) => setText(e.target.value)}
          />
        )}
      </Field>
      {admin && (
        <div className="actions start">
          <button type="submit" className="primary" disabled={save.isPending}>
            Save ranges
          </button>
        </div>
      )}
    </form>
  );
}

export function OutsideSources() {
  const admin = useCan("admin");
  const found = useQuery(sourcesQuery);
  const save = useSave();
  return (
    <>
      <div className="head">
        <h2>Outside sources</h2>
        <p>How the internet sees your routes. All of them are off until you turn them on.</p>
      </div>
      <p>
        Look up a public address, and its page compares your routes with theirs under Seen from outside. PeeringDB adds
        peering candidates to Insights. RIS Live feeds monitors of the kind Your prefixes on the internet.
      </p>
      {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
      <Load of={found}>
        {({ sources, policy }) => (
          <>
            <section>
              <fieldset className="switches" disabled={!admin || save.isPending}>
                <legend>Sources</legend>
                {sources.map((s) => (
                  <label key={s.name}>
                    <input
                      type="checkbox"
                      role="switch"
                      checked={policy.enabled.includes(s.name)}
                      onChange={(e) =>
                        save.mutate({
                          ...policy,
                          enabled: e.target.checked
                            ? [...policy.enabled, s.name]
                            : policy.enabled.filter((x) => x !== s.name),
                        })
                      }
                    />
                    <span>
                      {s.title}
                      <span className="hint">{s.about}</span>
                      <span className="hint">Asks {s.host}</span>
                    </span>
                  </label>
                ))}
              </fieldset>
            </section>
            <section>
              <h3>What may be asked</h3>
              <fieldset className="switches" disabled={!admin || save.isPending}>
                <legend>Private addresses</legend>
                <label>
                  <input
                    type="checkbox"
                    role="switch"
                    checked={policy.allow_private}
                    onChange={(e) => save.mutate({ ...policy, allow_private: e.target.checked })}
                  />
                  <span>
                    Also ask about private and reserved addresses and AS numbers
                    <span className="hint">
                      Off keeps 10.0.0.0/8, 192.168.0.0/16, fc00::/7 and the like inside, even if a range below covers
                      them
                    </span>
                  </span>
                </label>
              </fieldset>
              <Ranges key={policy.ranges.join()} policy={policy} />
              <p className="hint">
                Questions carry at most a /24 or a /48, never a single host, and never a VRF, a router or a user.
                {policy.updated_at !== undefined &&
                  ` Last changed ${stamp(policy.updated_at)} by ${policy.updated_by ?? "someone"}.`}
              </p>
            </section>
          </>
        )}
      </Load>
    </>
  );
}
