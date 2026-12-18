import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { Chip } from "./Chip";
import { Dialog } from "./Dialog";
import { Field } from "./Field";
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
