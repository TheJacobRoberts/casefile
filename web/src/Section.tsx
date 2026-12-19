import type { ReactNode } from "react";
import type { Remote } from "./useApi";

// A titled block that loads, and fails, on its own: a skeleton while loading, a
// dashed box when empty and a tinted alert with the server message on failure.
export function Section<T>({
  title,
  remote,
  isEmpty,
  emptyText,
  loading,
  children,
}: {
  title: string;
  remote: Remote<T>;
  isEmpty: (data: T) => boolean;
  emptyText: string;
  // Shown while loading: a skeleton shaped like the content.
  loading: ReactNode;
  children: (data: T) => ReactNode;
}) {
  return (
    <section className="section-ledger">
      <h3>{title}</h3>
      {remote.state === "loading" && loading}
      {remote.state === "error" && (
        <p role="alert" className="section-error">
          Could not load {title.toLowerCase()}: {remote.message}
        </p>
      )}
      {remote.state === "ok" && (isEmpty(remote.data) ? <p className="section-empty">{emptyText}</p> : children(remote.data))}
    </section>
  );
}
