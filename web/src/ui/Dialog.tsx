import { useEffect, useId, useRef, type ReactNode } from "react";

// A modal on the native <dialog>: focus is trapped and Escape closes it natively
// (reported through onClose), a click on the backdrop calls onClose, and the
// title names it. `open` is controlled; the parent closes it in onClose. Focus
// goes back to the element that had it when the dialog opened, if that element
// is still on the page (browsers do this too; doing it here keeps it the same
// everywhere and testable).
export function Dialog({
  open,
  title,
  onClose,
  children,
}: {
  open: boolean;
  title: string;
  onClose: () => void;
  children: ReactNode;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  const titleId = useId();
  const opener = useRef<HTMLElement | null>(null);

  function restoreFocus() {
    if (opener.current?.isConnected) opener.current.focus();
    opener.current = null;
  }

  useEffect(() => {
    const d = ref.current;
    if (!d) return;
    if (open && !d.open) {
      opener.current = document.activeElement instanceof HTMLElement ? document.activeElement : null;
      d.showModal();
    }
    if (!open && d.open) {
      d.close();
      restoreFocus();
    }
  }, [open]);

  return (
    <dialog
      ref={ref}
      className="dialog"
      aria-labelledby={titleId}
      onClose={() => {
        // Closed from inside (Escape): the parent has not hidden it yet.
        if (open) restoreFocus();
        onClose();
      }}
      onClick={(e) => {
        if (e.target === ref.current) onClose();
      }}
    >
      {open && (
        <div className="dialog-body">
          <h2 id={titleId}>{title}</h2>
          {children}
        </div>
      )}
    </dialog>
  );
}
