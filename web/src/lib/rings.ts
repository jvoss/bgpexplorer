/**
 * Rings around what has the focus are for people who move with the keyboard.
 * Browsers also draw them after a click, as soon as any key is pressed, and then
 * around a whole table. So they wait until somebody moves with Tab.
 */
export function watchRings(root: HTMLElement): () => void {
  const click = () => root.setAttribute("data-pointer", "");
  const key = (e: KeyboardEvent) => {
    if (e.key === "Tab") root.removeAttribute("data-pointer");
  };
  window.addEventListener("pointerdown", click, true);
  window.addEventListener("keydown", key, true);
  return () => {
    window.removeEventListener("pointerdown", click, true);
    window.removeEventListener("keydown", key, true);
  };
}
