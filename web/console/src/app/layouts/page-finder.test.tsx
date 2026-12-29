import { useState } from "react";
import { MemoryRouter, useLocation } from "react-router";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { STORAGE_KEY, useI18n } from "@/app/i18n";
import { I18nProvider } from "@/app/i18n-provider";
import { ThemeProvider, useTheme } from "@/app/theme";
import { Toaster } from "@/components/ui/sonner";
import { server } from "@/test/msw";
import { PageFinder } from "./page-finder";

function LocationProbe() {
  const { pathname, search } = useLocation();
  const { theme } = useTheme();
  const { locale } = useI18n();
  return (
    <div>
      <output data-testid="location">{`${pathname}${search}`}</output>
      <output data-testid="theme">{theme}</output>
      <output data-testid="locale">{locale}</output>
    </div>
  );
}

function Harness({ admin = true, initialPath = "/" }: { admin?: boolean; initialPath?: string }) {
  const [open, setOpen] = useState(true);
  const [queryClient] = useState(
    () =>
      new QueryClient({
        defaultOptions: {
          queries: { retry: false },
          mutations: { retry: false },
        },
      }),
  );

  return (
    <QueryClientProvider client={queryClient}>
      <I18nProvider>
        <ThemeProvider>
          <MemoryRouter initialEntries={[initialPath]}>
            <LocationProbe />
            <PageFinder admin={admin} open={open} onOpenChange={setOpen} />
            <Toaster />
          </MemoryRouter>
        </ThemeProvider>
      </I18nProvider>
    </QueryClientProvider>
  );
}

beforeEach(() => {
  localStorage.removeItem("console-theme");
  localStorage.setItem(STORAGE_KEY, "en-US");
});

afterEach(() => {
  cleanup();
  localStorage.removeItem("console-theme");
  localStorage.removeItem(STORAGE_KEY);
  document.documentElement.classList.remove("dark");
  document.documentElement.lang = "en-US";
});

describe("PageFinder (Command Palette 2.0)", () => {
  it("filters pages and navigates to the selected page", async () => {
    const user = userEvent.setup();
    render(<Harness admin={false} />);

    const input = await screen.findByPlaceholderText("Search pages, entities, or commands…");
    await user.type(input, "subscription quotas");

    const option = await screen.findByRole("option", { name: /Subscription quotas/i });
    await user.click(option);

    await waitFor(() => {
      expect(screen.getByTestId("location")).toHaveTextContent("/quotas");
    });
  });

  it("offers a direct request log jump when a UUID is entered", async () => {
    const user = userEvent.setup();
    const requestId = "123e4567-e89b-12d3-a456-426614174000";

    server.use(http.get("/console/v1/search", () => HttpResponse.json({ items: [] })));

    render(<Harness admin={true} />);

    const input = await screen.findByPlaceholderText("Search pages, entities, or commands…");
    await user.type(input, requestId);

    const directOption = await screen.findByRole("option", { name: /Open request log/i });
    expect(directOption).toHaveTextContent(requestId);
    await user.click(directOption);

    await waitFor(() => {
      expect(screen.getByTestId("location")).toHaveTextContent(
        `/admin/request-logs?id=${requestId}`,
      );
    });
  });

  it("routes non-admin UUID direct jump to /usage/request-logs", async () => {
    const user = userEvent.setup();
    const requestId = "123e4567-e89b-12d3-a456-426614174000";

    render(<Harness admin={false} />);

    const input = await screen.findByPlaceholderText("Search pages, entities, or commands…");
    await user.type(input, requestId);

    const directOption = await screen.findByRole("option", { name: /Open request log/i });
    await user.click(directOption);

    await waitFor(() => {
      expect(screen.getByTestId("location")).toHaveTextContent(
        `/usage/request-logs?id=${requestId}`,
      );
    });
  });

  it("executes theme and language quick actions", async () => {
    const user = userEvent.setup();
    render(<Harness admin={false} />);

    const input = await screen.findByPlaceholderText("Search pages, entities, or commands…");
    await user.type(input, "Dark theme");
    const darkOption = await screen.findByRole("option", { name: /Switch to Dark theme/i });
    await user.click(darkOption);

    await waitFor(() => {
      expect(screen.getByTestId("theme")).toHaveTextContent("dark");
    });

    // Re-mount fresh harness to test language toggle
    cleanup();
    render(<Harness admin={false} />);
    const input2 = await screen.findByPlaceholderText("Search pages, entities, or commands…");
    await user.type(input2, "Switch language");
    const langOption = await screen.findByRole("option", { name: /Switch language/i });
    await user.click(langOption);

    await waitFor(() => {
      expect(screen.getByTestId("locale")).toHaveTextContent("zh-CN");
    });
  });

  it("queries /console/v1/search for admins and navigates to live entity results", async () => {
    const user = userEvent.setup();
    let capturedQuery = "";

    server.use(
      http.get("/console/v1/search", ({ request }) => {
        capturedQuery = new URL(request.url).searchParams.get("q") ?? "";
        return HttpResponse.json({
          items: [
            {
              kind: "model",
              id: "11111111-1111-1111-1111-111111111111",
              title: "gpt-5.4",
              subtitle: "OpenAI flagship model",
              href: "/admin/models/11111111-1111-1111-1111-111111111111",
            },
            {
              kind: "user",
              id: "22222222-2222-2222-2222-222222222222",
              title: "Alice Admin",
              subtitle: "alice@example.com",
              href: "/admin/users/22222222-2222-2222-2222-222222222222",
            },
          ],
        });
      }),
    );

    render(<Harness admin={true} />);

    const input = await screen.findByPlaceholderText("Search pages, entities, or commands…");
    await user.type(input, "gpt");

    const modelOption = await screen.findByRole("option", { name: /gpt-5\.4/i });
    expect(capturedQuery).toBe("gpt");
    expect(modelOption).toHaveTextContent("OpenAI flagship model");
    expect(modelOption).toHaveTextContent("Model");

    await user.click(modelOption);

    await waitFor(() => {
      expect(screen.getByTestId("location")).toHaveTextContent(
        "/admin/models/11111111-1111-1111-1111-111111111111",
      );
    });
  });
});
