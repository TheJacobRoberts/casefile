import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it } from "vitest";
import { ThemeToggle } from "./ThemeToggle";
import { getTheme, initTheme, setTheme } from "./theme";

afterEach(() => {
  localStorage.clear();
  delete document.documentElement.dataset.theme;
});

describe("theme", () => {
  it("follows the system until the user picks one, then persists the choice", async () => {
    render(<ThemeToggle />);
    expect(screen.getByRole("button", { name: "System" })).toHaveAttribute("aria-pressed", "true");
    expect(document.documentElement.dataset.theme).toBeUndefined();

    await userEvent.click(screen.getByRole("button", { name: "Dark" }));
    expect(screen.getByRole("button", { name: "Dark" })).toHaveAttribute("aria-pressed", "true");
    expect(document.documentElement.dataset.theme).toBe("dark");
    expect(localStorage.getItem("casefile.theme")).toBe("dark");
  });

  it("applies the stored override on start and clears it for System", async () => {
    localStorage.setItem("casefile.theme", "light");
    initTheme();
    expect(document.documentElement.dataset.theme).toBe("light");
    render(<ThemeToggle />);
    expect(screen.getByRole("button", { name: "Light" })).toHaveAttribute("aria-pressed", "true");

    await userEvent.click(screen.getByRole("button", { name: "System" }));
    expect(document.documentElement.dataset.theme).toBeUndefined();
    expect(getTheme()).toBe("system");
    expect(localStorage.getItem("casefile.theme")).toBeNull();
  });

  it("ignores an unknown stored value", () => {
    localStorage.setItem("casefile.theme", "purple");
    expect(getTheme()).toBe("system");
    setTheme("system");
  });
});
