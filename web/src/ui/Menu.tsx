import { type KeyboardEvent, type ReactNode, useEffect, useEffectEvent, useId, useRef, useState } from "react";
import { Icon, type IconName } from "./Icon";

export interface MenuItem {
  name: string;
  icon?: IconName;
  /** Set for one choice out of several. */
  checked?: boolean;
  /** Set when several can be chosen. The menu then stays open. */
  many?: boolean;
  act: () => void;
}

interface MenuProps {
  /** Says what the button is for. */
  label: string;
  /** What the menu is called, when that is not the label. */
  title?: string;
  /** What the button shows. */
  face: ReactNode;
  className?: string;
  items: MenuItem[];
  /** Stands below the items, for example a form. It gets a way to close the menu. */
  children?: (close: () => void) => ReactNode;
  /** Which edge of the button the menu keeps to, and whether it opens upward. */
  place?: "start" | "end" | "above";
}

/** A button that opens a few choices. Arrow keys move, Escape closes. */
export function Menu({ label, title = label, face, className, items, children, place = "end" }: MenuProps) {
  const [open, setOpen] = useState(false);
  const button = useRef<HTMLButtonElement>(null);
  const box = useRef<HTMLDivElement>(null);
  const id = useId();

  const leave = useEffectEvent((e: Event) => {
    if (e.target instanceof Node && box.current?.contains(e.target) === false && !button.current?.contains(e.target))
      setOpen(false);
  });
  useEffect(() => {
    if (!open) return;
    const opener = button.current;
    const all = [...(box.current?.querySelectorAll<HTMLElement>("[role^=menuitem]") ?? [])];
    (all.find((x) => x.ariaChecked === "true" || x.getAttribute("aria-checked") === "true") ?? all[0])?.focus();
    document.addEventListener("pointerdown", leave);
    document.addEventListener("focusin", leave);
    return () => {
      document.removeEventListener("pointerdown", leave);
      document.removeEventListener("focusin", leave);
      // What had the focus in the menu is gone.
      if (document.activeElement === document.body) opener?.focus();
    };
  }, [open]);

  const close = () => setOpen(false);
  const key = (e: KeyboardEvent) => {
    if (e.key === "Escape") {
      // Not the dialog around it, if there is one.
      e.stopPropagation();
      close();
      return;
    }
    const all = [...(box.current?.querySelectorAll<HTMLElement>("[role^=menuitem]") ?? [])];
    const at = all.findIndex((x) => x === document.activeElement);
    if (at < 0) return; // Somebody types into a field of the menu.
    const to = { ArrowDown: at + 1, ArrowUp: at - 1, Home: 0, End: all.length - 1 }[e.key];
    if (to === undefined) return;
    e.preventDefault();
    all[(to + all.length) % all.length]?.focus();
  };
  return (
    <div className="menu-of">
      <button
        ref={button}
        type="button"
        className={className}
        aria-label={label}
        title={label}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? id : undefined}
        onClick={() => setOpen(!open)}
      >
        {face}
      </button>
      {open && (
        // eslint-disable-next-line jsx-a11y/no-static-element-interactions -- the keys belong to the items in it
        <div className={`popup ${place}`} ref={box} onKeyDown={key}>
          <div role="menu" id={id} aria-label={title}>
            {items.map((i) => (
              <button
                key={i.name}
                type="button"
                role={i.checked === undefined ? "menuitem" : i.many === true ? "menuitemcheckbox" : "menuitemradio"}
                aria-checked={i.checked}
                tabIndex={-1}
                onClick={() => {
                  if (i.many !== true) close();
                  i.act();
                }}
              >
                {i.icon !== undefined && <Icon name={i.icon} />}
                <span>{i.name}</span>
                {i.checked === true && <Icon name="check" />}
              </button>
            ))}
          </div>
          {children?.(close)}
        </div>
      )}
    </div>
  );
}
