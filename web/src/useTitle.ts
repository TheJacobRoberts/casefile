import { useEffect } from "react";

// The tab title names the page (WCAG 2.4.2); the title in index.html is the fallback before the app runs.
export function useTitle(title: string): void {
  useEffect(() => {
    document.title = `${title} - Casefile`;
  }, [title]);
}
