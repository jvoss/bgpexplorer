import { type ReactNode, useEffect, useRef, useState } from "react";

interface PopoverProps {
  label: string;
  /** What the button shows. */
  face: ReactNode;
  className?: string;
  /** Of the box that opens. */
  look?: string;
  children: (close: () => void) => ReactNode;
}

/** A button that opens a small form below it. Escape and a click elsewhere close it. */
export function Popover({ label, face, className, look = "", children }: PopoverProps) {
  const [open, setOpen] = useState(false);
  const button = useRef<HTMLButtonElement>(null);
  const box = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return;
    const opener = button.current;
    const leave = (e: Event) => {
      if (e.target instanceof Node && box.current?.contains(e.target) === false) setOpen(false);
    };
    const key = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || e.defaultPrevented) return;
      setOpen(false);
    };
    document.addEventListener("pointerdown", leave);
    document.addEventListener("focusin", leave);
    document.addEventListener("keydown", key);
    return () => {
      document.removeEventListener("pointerdown", leave);
      document.removeEventListener("focusin", leave);
      document.removeEventListener("keydown", key);
      // What had the focus in the box is gone.
      if (document.activeElement === document.body) opener?.focus();
    };
  }, [open]);
  return (
    <div className="menu-of" ref={box}>
      <button
        ref={button}
        type="button"
        className={className}
        aria-label={label}
        title={label}
        aria-expanded={open}
        onClick={() => setOpen(!open)}
      >
        {face}
      </button>
      {open && <div className={`popup start ${look}`}>{children(() => setOpen(false))}</div>}
    </div>
  );
}
