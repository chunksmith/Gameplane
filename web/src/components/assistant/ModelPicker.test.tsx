import { describe, it, expect, vi } from "vitest";
import { http, HttpResponse } from "msw";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { server } from "@/test/server";
import { renderWithQuery } from "@/test/render";
import { EffortPicker, ModelPicker } from "./ModelPicker";

describe("ModelPicker", () => {
  it("shows the current model", () => {
    render(<ModelPicker value={{ model: "claude-sonnet-5-5", effort: "high" }} onChange={vi.fn()} />);
    expect(screen.getByRole("button", { name: /Model/ })).toHaveTextContent("Sonnet 5.5");
  });

  it("falls back to the model label for a model outside the picker", () => {
    render(<ModelPicker value={{ model: "claude-fable-5-1", effort: "high" }} onChange={vi.fn()} />);
    expect(screen.getByRole("button", { name: /Model/ })).toHaveTextContent("Claude Fable 5.1");
  });

  it("picks a model and keeps the effort", async () => {
    const onChange = vi.fn();
    render(<ModelPicker value={{ model: "claude-sonnet-5-5", effort: "high" }} onChange={onChange} />);
    await userEvent.click(screen.getByRole("button", { name: /Model/ }));
    expect(screen.getByText("Most capable")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("option", { name: /Haiku 5.5/ }));
    expect(onChange).toHaveBeenCalledWith({ model: "claude-haiku-5-5", effort: "high" });
  });
});

describe("EffortPicker", () => {
  it("picks an effort and saves it for the user", async () => {
    let saved: unknown;
    server.use(
      http.put("/ai/effort", async ({ request }) => {
        saved = await request.json();
        return new HttpResponse(null, { status: 204 });
      }),
    );
    const onChange = vi.fn();
    renderWithQuery(<EffortPicker value={{ model: "claude-sonnet-5-5", effort: "high" }} onChange={onChange} />);
    expect(screen.getByRole("button", { name: /Effort/ })).toHaveTextContent("High");
    await userEvent.click(screen.getByRole("button", { name: /Effort/ }));
    await userEvent.click(screen.getByRole("option", { name: "Max" }));
    expect(onChange).toHaveBeenCalledWith({ model: "claude-sonnet-5-5", effort: "max" });
    await waitFor(() => expect(saved).toEqual({ effort: "max" }));
  });
});
