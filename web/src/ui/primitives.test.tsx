import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createRef, useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { Button } from "./Button";
import { Chip } from "./Chip";
import { Dialog } from "./Dialog";
import { Field } from "./Field";
import { RelativeTime } from "./RelativeTime";
import { ScoreMeter } from "./ScoreMeter";
import { Segmented } from "./Segmented";
import { severity } from "./severity";
import { Skeleton } from "./Skeleton";
import { ToastHost, useToast } from "./Toast";

afterEach(() => vi.useRealTimers());

function DialogHarness() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        Open it
      </button>
      <Dialog open={open} title="Close this case?" onClose={() => setOpen(false)}>
        <p>This cannot be undone.</p>
        <button type="button" onClick={() => setOpen(false)}>
          Cancel
        </button>
      </Dialog>
    </>
  );
}

describe("Button", () => {
  it("forwards its ref to the button element", () => {
    const ref = createRef<HTMLButtonElement>();
    render(<Button ref={ref}>Go</Button>);
    expect(ref.current).toBe(screen.getByRole("button", { name: "Go" }));
  });
});

describe("Dialog", () => {
  it("opens as a named modal and closes again", async () => {
    render(<DialogHarness />);
    expect(screen.queryByRole("dialog")).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Open it" }));
    const dialog = await screen.findByRole("dialog", { name: "Close this case?" });
    expect(dialog).toHaveTextContent("This cannot be undone.");
    await userEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("closes on Escape", async () => {
    render(<DialogHarness />);
    await userEvent.click(screen.getByRole("button", { name: "Open it" }));
    await screen.findByRole("dialog");
    await userEvent.keyboard("{Escape}");
    expect(screen.queryByRole("dialog")).toBeNull();
    // The parent's state must follow, or it could never be opened again.
    await userEvent.click(screen.getByRole("button", { name: "Open it" }));
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
  });

  it.each([
    ["Escape", () => userEvent.keyboard("{Escape}")],
    ["Cancel", () => userEvent.click(screen.getByRole("button", { name: "Cancel" }))],
  ])("returns focus to the button that opened it on %s", async (_name, dismiss) => {
    render(<DialogHarness />);
    const opener = screen.getByRole("button", { name: "Open it" });
    await userEvent.click(opener);
    await screen.findByRole("dialog");
    screen.getByRole("button", { name: "Cancel" }).focus(); // focus moved inside, as in a browser
    await dismiss();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(opener).toHaveFocus();
  });

  it("closes on a click on the backdrop but not inside the dialog", async () => {
    render(<DialogHarness />);
    await userEvent.click(screen.getByRole("button", { name: "Open it" }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(screen.getByText("This cannot be undone."));
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    await userEvent.click(dialog);
    expect(screen.queryByRole("dialog")).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Open it" }));
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
  });
});

describe("Toast", () => {
  function Trigger() {
    const toast = useToast();
    return (
      <button type="button" onClick={() => toast("Assigned to you")}>
        Go
      </button>
    );
  }

  it("announces a confirmation and removes it after a few seconds", () => {
    vi.useFakeTimers();
    render(
      <ToastHost>
        <Trigger />
      </ToastHost>,
    );
    act(() => screen.getByRole("button", { name: "Go" }).click());
    expect(screen.getByRole("status")).toHaveTextContent("Assigned to you");
    act(() => void vi.advanceTimersByTime(5000));
    expect(screen.getByRole("status")).not.toHaveTextContent("Assigned to you");
  });
});

describe("Field", () => {
  it("ties the label and the help text to the input", () => {
    render(<Field label="Bearer token" help="Paste one." />);
    expect(screen.getByRole("textbox", { name: "Bearer token" })).toHaveAccessibleDescription("Paste one.");
  });
});

describe("Skeleton", () => {
  it("announces loading once", () => {
    render(<Skeleton lines={3} label="Loading queue" />);
    expect(screen.getByRole("status", { name: "Loading queue" })).toBeInTheDocument();
  });
});

describe("Chip", () => {
  it("exposes its pressed state to assistive tech, not only by colour", () => {
    render(
      <>
        <Chip pressed>On</Chip>
        <Chip pressed={false}>Off</Chip>
      </>,
    );
    expect(screen.getByRole("button", { name: "On" })).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByRole("button", { name: "Off" })).toHaveAttribute("aria-pressed", "false");
  });
});

describe("severity", () => {
  it.each([
    [0, "low"],
    [60, "low"],
    [69, "low"],
    [70, "med"],
    [79, "med"],
    [80, "high"],
    [100, "high"],
  ])("score %i is %s", (score, want) => {
    expect(severity(score)).toBe(want);
  });
});

describe("ScoreMeter", () => {
  it.each([
    [60, "Low", 1],
    [75, "Medium", 2],
    [90, "High", 3],
  ])("score %i shows the number, %s severity in words and %i bar segments", (score, word, filled) => {
    const { container } = render(<ScoreMeter score={score} />);
    expect(screen.getByText(String(score))).toBeInTheDocument();
    expect(screen.getByText(`${word} severity`)).toBeInTheDocument();
    expect(container.querySelectorAll(".meter-on")).toHaveLength(filled);
    expect(container.querySelectorAll(".meter-seg")).toHaveLength(3);
  });
});

describe("Segmented", () => {
  it("marks the chosen option pressed and reports a change", async () => {
    const onChange = vi.fn();
    render(
      <Segmented
        label="Status"
        value="b"
        onChange={onChange}
        options={[
          { value: "a", label: "Alpha" },
          { value: "b", label: "Beta" },
        ]}
      />,
    );
    const group = screen.getByRole("group", { name: "Status" });
    expect(group).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Beta" })).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByRole("button", { name: "Alpha" })).toHaveAttribute("aria-pressed", "false");
    await userEvent.click(screen.getByRole("button", { name: "Alpha" }));
    expect(onChange).toHaveBeenCalledWith("a");
  });
});

describe("RelativeTime", () => {
  it("shows the age, the exact time on hover and a machine-readable time, and moves on with the clock", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-03-10T12:00:00Z"));
    const iso = "2026-03-10T11:56:00Z";
    render(<RelativeTime iso={iso} />);
    const el = screen.getByText("4 min ago");
    expect(el.tagName).toBe("TIME");
    expect(el).toHaveAttribute("datetime", iso);
    expect(el).toHaveAttribute("title", new Date(iso).toLocaleString());
    act(() => void vi.advanceTimersByTime(3 * 60_000));
    expect(screen.getByText("7 min ago")).toBeInTheDocument();
  });
});
