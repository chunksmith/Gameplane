import { describe, it, expect, vi, beforeEach } from "vitest";
import { http, HttpResponse } from "msw";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { server } from "@/test/server";
import { renderWithQuery } from "@/test/render";
import { EffortPicker, ModelPicker } from "./ModelPicker";

describe("ModelPicker", () => {
  beforeEach(() => {
    server.use(http.put("/ai/model", () => new HttpResponse(null, { status: 204 })));
  });

  it("shows the current model", () => {
    renderWithQuery(<ModelPicker value={{ model: "claude-sonnet-5-6", effort: "high" }} onChange={vi.fn()} />);
    expect(screen.getByRole("button", { name: /Model/ })).toHaveTextContent("Sonnet 5.6");
  });

  it("falls back to the model label for a model outside the picker", () => {
    renderWithQuery(<ModelPicker value={{ model: "claude-fable-5-2", effort: "high" }} onChange={vi.fn()} />);
    expect(screen.getByRole("button", { name: /Model/ })).toHaveTextContent("Claude Fable 5.2");
  });

  it("picks a model and keeps the effort", async () => {
    const onChange = vi.fn();
    renderWithQuery(<ModelPicker value={{ model: "claude-sonnet-5-6", effort: "high" }} onChange={onChange} />);
    await userEvent.click(screen.getByRole("button", { name: /Model/ }));
    expect(screen.getByText("Most capable")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("option", { name: /Haiku 5.5/ }));
    expect(onChange).toHaveBeenCalledWith({ model: "claude-haiku-5-5", effort: "high" });
  });

  it("offers only the models the server lists and saves the pick", async () => {
    let saved: unknown;
    server.use(
      http.put("/ai/model", async ({ request }) => {
        saved = await request.json();
        return new HttpResponse(null, { status: 204 });
      }),
    );
    const onChange = vi.fn();
    renderWithQuery(<ModelPicker value={{ model: "claude-sonnet-5-6", effort: "high" }} onChange={onChange} models={["claude-sonnet-5-6", "gpt-6.3-astra"]} />);
    await userEvent.click(screen.getByRole("button", { name: /Model/ }));
    expect(screen.queryByRole("option", { name: /Haiku 5.5/ })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("option", { name: /GPT-6.3 Astra/ }));
    expect(onChange).toHaveBeenCalledWith({ model: "gpt-6.3-astra", effort: "high" });
    await waitFor(() => expect(saved).toEqual({ model: "gpt-6.3-astra" }));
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
    renderWithQuery(<EffortPicker value={{ model: "claude-sonnet-5-6", effort: "high" }} onChange={onChange} />);
    expect(screen.getByRole("button", { name: /Effort/ })).toHaveTextContent("High");
    await userEvent.click(screen.getByRole("button", { name: /Effort/ }));
    await userEvent.click(screen.getByRole("option", { name: "Max" }));
    expect(onChange).toHaveBeenCalledWith({ model: "claude-sonnet-5-6", effort: "max" });
    await waitFor(() => expect(saved).toEqual({ effort: "max" }));
  });
});
