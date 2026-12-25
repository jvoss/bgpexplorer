/** What has to be there. A test that finds nothing fails here, with a clear reason. */
export function some<T>(v: T | null | undefined): T {
  if (v === null || v === undefined) throw new Error("nothing found");
  return v;
}
