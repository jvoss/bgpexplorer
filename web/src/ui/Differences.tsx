import type { Field } from "../lib/versions";
import { PathCell } from "./PathCell";
import { Community } from "./route";

/** Fields that differ between two versions of a route, before and after. */
export function Differences({ of, before, after }: { of: Field[]; before: string; after: string }) {
  return (
    <table className="differences">
      <thead>
        <tr>
          <th scope="col">Field</th>
          <th scope="col">{before}</th>
          <th scope="col">{after}</th>
        </tr>
      </thead>
      <tbody>
        {of.map((f) => (
          <tr key={f.name}>
            <th scope="row">{f.name}</th>
            {f.gone !== undefined && f.came !== undefined ? (
              <>
                <td>
                  <Some of={f.gone} word="Removed" />
                </td>
                <td>
                  <Some of={f.came} word="Added" />
                </td>
              </>
            ) : (
              <>
                <td className="was">
                  <Value name={f.name} of={f.from} />
                </td>
                <td>
                  <Value name={f.name} of={f.to} />
                </td>
              </>
            )}
          </tr>
        ))}
      </tbody>
    </table>
  );
}

const Value = ({ name, of }: { name: string; of: string }) =>
  name === "AS path" ? (
    <PathCell path={of === "none" ? "" : of} />
  ) : (
    <span className={of === "none" ? "quiet" : "addr"}>{of === "none" ? "None" : of}</span>
  );

function Some({ of, word }: { of: string[]; word: string }) {
  if (of.length === 0) return null;
  return (
    <>
      <span className="hint">{word}</span>
      <ul className={word === "Added" ? "came" : "gone"}>
        {of.map((x) => (
          <li key={x} className="addr">
            {/^\d+(:\d+)+$/.test(x) ? <Community of={x} /> : x}
          </li>
        ))}
      </ul>
    </>
  );
}
