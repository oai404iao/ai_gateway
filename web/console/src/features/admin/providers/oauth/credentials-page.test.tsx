import { parseOAuthImportDocuments } from "./import";
import { PROVIDERS, SUBSCRIPTION } from "@/test/fixtures";
import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { BrowserRouter } from "react-router";
import { AppProviders } from "@/app/providers";
import { AppRouter } from "@/app/router";
import type {
  RoutingGroupView,
  OAuthCredentialExportBundle,
  OAuthCredentialExportInput,
  OAuthCredentialImportInput,
  OAuthCredentialUpdateInput,
  OAuthCredentialView,
  OAuthCompleteInput,
  OAuthStartInput,
} from "@/api/types";
import { PROXY, ROUTING_GROUP } from "@/test/fixtures";
import { seedAuthenticatedSession, server } from "@/test/msw";

const GROUP_ID = "00000000-0000-0000-0000-00000000c001";
const CREDENTIAL_ID = "00000000-0000-0000-0000-00000000c002";
const FLOW_ID = "00000000-0000-0000-0000-00000000c003";

const CODEX_GROUP: RoutingGroupView = {
  ...ROUTING_GROUP,
  id: GROUP_ID,
  name: "Codex subscriptions",
};

const CREDENTIAL: OAuthCredentialView = {
  provider_kind: "codex",
  id: CREDENTIAL_ID,
  channel_ids: [],
  label: "Personal Plus",
  email: "codex@example.test",
  account_id: "account-123",
  user_id: "user-123",
  plan_type: "plus",
  is_fedramp: false,
  access_token_expires_at: "2026-07-29T15:00:00.000Z",
  last_refreshed_at: "2026-07-29T12:00:00.000Z",
  quota_threshold_percent: 95,
  session_identity_mapping_enabled: true,
  auth_status: "valid",
  last_error_code: null,
  last_error_summary: null,
  proxy_id: null,
  transport_kind: "rust",
  enabled: true,
  available_models: ["gpt-5-codex"],
  created_at: "2026-07-29T12:00:00.000Z",
  updated_at: "2026-07-29T12:00:00.000Z",
};

function renderPage(provider = "codex") {
  window.history.replaceState({}, "", `/admin/routing/upstream-credentials?provider=${provider}`);
  render(
    <AppProviders>
      <BrowserRouter>
        <AppRouter />
      </BrowserRouter>
    </AppProviders>,
  );
}

function baseHandlers(credentials: OAuthCredentialView[]) {
  return [
    http.get("/console/v1/routing/upstream-credentials/:id/quota", () =>
      HttpResponse.json({
        fresh_until: "2099-01-01T00:00:00Z",
        snapshot: {
          observed_at: CREDENTIAL.updated_at,
          benefits: [
            {
              id: "reset",
              status: "available",
              scope: {},
              kind: "quota_reset",
              available_count: 2,
            },
          ],
        },
      }),
    ),
    http.get("/console/v1/routing/groups/:id", () =>
      HttpResponse.json(CODEX_GROUP, {
        headers: { ETag: `"${CODEX_GROUP.updated_at}"` },
      }),
    ),
    http.get("/console/v1/routing/upstream-credentials/oauth", () =>
      HttpResponse.json(credentials),
    ),
  ];
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("OAuthPage", () => {
  it("omits quota guidance and actions when quota queries are unsupported", async () => {
    seedAuthenticatedSession();
    server.use(
      ...baseHandlers([CREDENTIAL]),
      http.get("/console/v1/system/providers", () =>
        HttpResponse.json([
          { ...PROVIDERS[1], capabilities: { ...PROVIDERS[1].capabilities, quota_read: false } },
        ]),
      ),
    );
    renderPage();
    expect(await screen.findByText(CREDENTIAL.label)).toBeVisible();
    expect(
      screen.queryByText(/queries not supported|upstream feedback|Quota snapshots guide/i),
    ).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /refresh quota/i })).not.toBeInTheDocument();
  });
  it("isolates a subscription and only exposes supported maintenance actions", async () => {
    seedAuthenticatedSession();
    server.use(
      ...baseHandlers([
        CREDENTIAL,
        {
          ...CREDENTIAL,
          id: "another-id",
          label: "Team subscription",
          provider_kind: SUBSCRIPTION.id,
        },
      ]),
      http.get("/console/v1/system/providers", () =>
        HttpResponse.json([...PROVIDERS, SUBSCRIPTION]),
      ),
    );
    renderPage(SUBSCRIPTION.id);
    expect(
      await screen.findByRole("button", { name: "Refresh quota for Team subscription" }),
    ).toBeEnabled();
    expect(
      screen.getByRole("button", { name: "Refresh token for Team subscription" }),
    ).toBeEnabled();
    expect(screen.queryByText(CREDENTIAL.label)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /reset quota|import/i })).not.toBeInTheDocument();
    expect(screen.queryByText(/reset credits|available models/i)).not.toBeInTheDocument();
  });
  it("manages detached credentials without reading a routing group", async () => {
    seedAuthenticatedSession();
    const groupReads: string[] = [];
    const recordGroupRead = ({ request }: { request: Request }) => {
      groupReads.push(new URL(request.url).pathname);
      return HttpResponse.json({ error: "not_found" }, { status: 404 });
    };
    server.use(
      http.get("/console/v1/routing/groups", recordGroupRead),
      http.get("/console/v1/routing/groups/:id", recordGroupRead),
    );
    renderPage();

    expect(await screen.findByText("No OAuth credentials")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Connect account" })).toBeEnabled();
    expect(screen.queryByRole("button", { name: "Back to groups" })).not.toBeInTheDocument();
    expect(groupReads).toEqual([]);
  });

  it("renders personal credentials without a workspace account id", async () => {
    seedAuthenticatedSession();
    server.use(
      ...baseHandlers([
        {
          ...CREDENTIAL,
          email: "free@example.test",
          account_id: null,
          plan_type: "free",
        },
      ]),
    );
    renderPage();

    expect(await screen.findByText("Personal Plus")).toBeInTheDocument();
    expect(screen.getByText("Personal account")).toBeVisible();
    expect(screen.queryByText("Workspace account-123")).not.toBeInTheDocument();
  });

  it("names the outbound proxy and keeps workspace and member IDs in account details", async () => {
    seedAuthenticatedSession();
    const user = userEvent.setup();
    server.use(...baseHandlers([{ ...CREDENTIAL, proxy_id: PROXY.id }]));
    renderPage();
    const row = within(await screen.findByRole("row", { name: /Personal Plus/ }));
    expect(screen.getByRole("columnheader", { name: "Transport" })).toBeVisible();
    expect(row.getByRole("cell", { name: "Rust" })).toBeVisible();
    expect(screen.getByRole("columnheader", { name: "Outbound proxy" })).toBeVisible();
    expect(await row.findByText(PROXY.name)).toBeVisible();
    expect(row.getByText("Workspace account-123")).not.toBeVisible();
    await user.click(row.getByText("Workspace account"));
    expect(row.getByText("Workspace account-123")).toBeVisible();
    expect(row.getByText("Member user-123")).toBeVisible();
  });

  it("shows reported history without estimating cost or missing boundaries", async () => {
    seedAuthenticatedSession();
    server.use(
      ...baseHandlers([CREDENTIAL]),
      http.get("/console/v1/routing/upstream-credentials/:id/quota/history", () =>
        HttpResponse.json({
          periods: [
            {
              resource_id: "model-alpha",
              period_end: CREDENTIAL.updated_at,
              observed_at: CREDENTIAL.updated_at,
              unit: { kind: "ratio" },
              used_ratio: "0.96",
            },
            {
              resource_id: "monthly",
              period_start: CREDENTIAL.updated_at,
              observed_at: CREDENTIAL.updated_at,
              unit: { kind: "credit", credit_id: "points" },
              used: "4.7500",
              capacity: "10.0000",
            },
          ],
        }),
      ),
    );
    const user = userEvent.setup();
    renderPage();
    await user.click(
      await screen.findByRole("button", { name: "View quota history for Personal Plus" }),
    );
    const dialog = within(await screen.findByRole("dialog"));
    expect(await dialog.findByText("96% used")).toBeVisible();
    expect(dialog.getByText("4.75 / 10 points")).toBeVisible();
    expect(dialog.getAllByText("—")).toHaveLength(6);
    expect(dialog.queryByText(/USD/)).not.toBeInTheDocument();
  });
  it("does not retry an unconfirmed redemption or offer it again while status is unknown", async () => {
    seedAuthenticatedSession();
    const requests: unknown[] = [];
    const path = `/console/v1/routing/upstream-credentials/${CREDENTIAL_ID}/quota`;
    server.use(...baseHandlers([CREDENTIAL]));
    server.use(
      http.get(path, () =>
        HttpResponse.json({
          fresh_until: "2099-01-01T00:00:00Z",
          snapshot: {
            observed_at: CREDENTIAL.updated_at,
            benefits: [
              {
                id: "reset",
                status: requests.length ? "unknown" : "available",
                scope: {},
                kind: "quota_reset",
                available_count: 1,
              },
            ],
          },
        }),
      ),
      http.post(`${path}/reset`, async ({ request }) => {
        requests.push(await request.json());
        return HttpResponse.json({
          outcome: "unknown",
          quota_refreshed: false,
          windows_reset: 0,
          correlation_id: FLOW_ID,
        });
      }),
    );
    const user = userEvent.setup();
    renderPage();
    const reset = await screen.findByRole("button", {
      name: "Reset quota with a credit for Personal Plus",
    });
    await user.click(reset);
    const confirm = await screen.findByRole("alertdialog");
    expect(requests).toEqual([]);
    await user.click(within(confirm).getByRole("button", { name: "Consume reset credit" }));
    await screen.findByText(/Redemption unconfirmed/);
    expect(await screen.findByText(/Quota reset · 1 · unknown/)).toBeVisible();
    expect(reset).toBeDisabled();
    expect(requests).toEqual([{ confirm: true, benefit_id: "reset" }]);
  });
  it("shows credential action tooltips on focus and dismisses them on blur", async () => {
    seedAuthenticatedSession();
    server.use(...baseHandlers([CREDENTIAL]));
    renderPage();

    await screen.findByText("Personal Plus");

    for (const label of [
      "View quota history for Personal Plus",
      "Edit Personal Plus",
      "Reset quota with a credit for Personal Plus",
      "Refresh quota for Personal Plus",
      "Refresh token for Personal Plus",
      "Delete Personal Plus",
    ]) {
      const button = screen.getByRole("button", { name: label });
      fireEvent.focus(button);
      expect(
        await screen.findByText(label, {
          selector: '[data-slot="tooltip-content"]',
        }),
      ).toBeVisible();
      fireEvent.blur(button);
      await waitFor(() =>
        expect(
          screen.queryByText(label, {
            selector: '[data-slot="tooltip-content"]',
          }),
        ).not.toBeInTheDocument(),
      );
    }
  });

  it("edits credential settings without displaying or submitting weight", async () => {
    seedAuthenticatedSession();
    let updateInput: OAuthCredentialUpdateInput | undefined;
    const bound = { ...CREDENTIAL, proxy_id: PROXY.id };
    server.use(
      ...baseHandlers([bound]),
      http.get("/console/v1/routing/upstream-credentials/oauth/:id", () =>
        HttpResponse.json(bound, {
          headers: { ETag: `"${CREDENTIAL.updated_at}"` },
        }),
      ),
      http.put("/console/v1/routing/upstream-credentials/oauth/:id", async ({ request }) => {
        updateInput = (await request.json()) as OAuthCredentialUpdateInput;
        return HttpResponse.json({
          id: CREDENTIAL_ID,
          correlation_id: "00000000-0000-0000-0000-00000000c013",
        });
      }),
    );
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Edit Personal Plus" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).queryByLabelText("Weight")).not.toBeInTheDocument();
    expect(await within(dialog).findByText(/Authentication valid/)).toBeVisible();
    const transport = within(dialog).getByRole("combobox", { name: "Transport" });
    expect(transport).toHaveTextContent("Rust");
    await user.click(transport);
    await user.click(await screen.findByRole("option", { name: "System default" }));
    const proxy = within(dialog).getByRole("combobox", { name: "Outbound proxy" });
    expect(proxy).toHaveAccessibleDescription(/all linked channels.*Direct removes the proxy/i);
    expect(proxy).toHaveTextContent(PROXY.name);
    await user.click(proxy);
    await user.click(await screen.findByRole("option", { name: "Direct" }));
    await user.click(within(dialog).getByRole("button", { name: "Save changes" }));

    await waitFor(() =>
      expect(updateInput).toEqual({
        label: "Personal Plus",
        enabled: true,
        transport_kind: null,
        proxy_id: null,
        quota_threshold_percent: 95,
        session_identity_mapping_enabled: true,
      }),
    );
    expect(updateInput).not.toHaveProperty("weight");
  });

  it("starts PKCE authorization without opening a tab and submits the copied callback URL", async () => {
    seedAuthenticatedSession();
    const authorizationUrl =
      "https://auth.openai.com/oauth/authorize?client_id=client&state=state-value";
    let startInput: OAuthStartInput | undefined;
    let completeInput: OAuthCompleteInput | undefined;
    const open = vi.spyOn(window, "open").mockImplementation(() => null);
    server.use(
      ...baseHandlers([]),
      http.get("/console/v1/system/providers", () =>
        HttpResponse.json([...PROVIDERS, SUBSCRIPTION]),
      ),
      http.post(
        "/console/v1/routing/upstream-credentials/test_subscription/oauth/flows",
        async ({ request }) => {
          startInput = (await request.json()) as OAuthStartInput;
          return HttpResponse.json(
            {
              flow_id: FLOW_ID,
              authorization_url: authorizationUrl,
              expires_at: "2026-07-29T13:15:00.000Z",
            },
            { status: 201 },
          );
        },
      ),
      http.post(
        "/console/v1/routing/upstream-credentials/test_subscription/oauth/flows/:id/complete",
        async ({ request }) => {
          completeInput = (await request.json()) as OAuthCompleteInput;
          return HttpResponse.json(
            {
              id: CREDENTIAL_ID,
              correlation_id: "00000000-0000-0000-0000-00000000c004",
            },
            { status: 201 },
          );
        },
      ),
    );
    const user = userEvent.setup();
    renderPage(SUBSCRIPTION.id);

    await user.click(await screen.findByRole("button", { name: "Connect account" }));
    await user.type(screen.getByLabelText("Label"), "Personal Plus");
    expect(screen.queryByLabelText("Weight")).not.toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: "Outbound proxy" })).toHaveAccessibleDescription(
      /existing credentials keep their proxy/i,
    );
    const transport = screen.getByRole("combobox", { name: "Transport" });
    expect(transport).toHaveTextContent("System default");
    expect(transport).toHaveAccessibleDescription(/existing credentials keep their transport/i);
    await user.click(transport);
    await user.click(await screen.findByRole("option", { name: "Go" }));
    await user.click(screen.getByRole("button", { name: "Start authorization" }));

    await waitFor(() => expect(startInput?.label).toBe("Personal Plus"));
    expect(startInput).toMatchObject({
      transport_kind: "go",
      proxy_id: null,
      quota_threshold_percent: 95,
    });
    expect(startInput).not.toHaveProperty("weight");
    expect(open).not.toHaveBeenCalled();

    await user.click(await screen.findByRole("button", { name: "Open authorization page" }));
    expect(open).toHaveBeenCalledWith(authorizationUrl, "_blank", "noopener,noreferrer");

    const callbackUrl = "http://localhost:1455/auth/callback?code=code-value&state=state-value";
    await user.type(screen.getByLabelText("Callback URL"), callbackUrl);
    await user.click(screen.getByRole("button", { name: "Complete connection" }));

    await waitFor(() => expect(completeInput).toEqual({ callback_url: callbackUrl }));
  });

  it("uses the selected transport when validating and importing tokens", async () => {
    seedAuthenticatedSession();
    let input: OAuthCredentialImportInput | undefined;
    server.use(
      ...baseHandlers([]),
      http.post("/console/v1/routing/upstream-credentials/oauth", async ({ request }) => {
        input = (await request.json()) as OAuthCredentialImportInput;
        return HttpResponse.json({ id: CREDENTIAL_ID }, { status: 201 });
      }),
    );
    const user = userEvent.setup();
    renderPage();
    await user.click(await screen.findByRole("button", { name: "Import tokens" }));
    const transport = screen.getByRole("combobox", { name: "Transport" });
    expect(transport).toHaveTextContent("System default");
    await user.click(transport);
    await user.click(await screen.findByRole("option", { name: "Rust" }));
    await user.type(screen.getByLabelText("Label"), "Imported");
    await user.type(screen.getByLabelText("Access token"), "access");
    await user.type(screen.getByLabelText("Refresh token"), "refresh");
    await user.click(screen.getByRole("button", { name: "Validate and import" }));
    await waitFor(() => expect(input?.transport_kind).toBe("rust"));
  });

  it.each(["selected", "all"] as const)(
    "confirms and downloads %s native credentials as JSON",
    async (mode) => {
      seedAuthenticatedSession();
      let exportInput: OAuthCredentialExportInput | undefined;
      const ids = mode === "all" ? [] : [CREDENTIAL_ID];
      const createObjectUrl = vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:codex-export");
      const revokeObjectUrl = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => undefined);
      const downloads: { href: string; filename: string }[] = [];
      vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
        this: HTMLAnchorElement,
      ) {
        downloads.push({ href: this.href, filename: this.download });
      });
      server.use(
        ...baseHandlers(
          mode === "all"
            ? [CREDENTIAL]
            : [
                CREDENTIAL,
                {
                  ...CREDENTIAL,
                  id: "00000000-0000-0000-0000-00000000c004",
                  label: "Unselected credential",
                },
              ],
        ),
        http.post("/console/v1/routing/upstream-credentials/oauth/export", async ({ request }) => {
          exportInput = (await request.json()) as OAuthCredentialExportInput;
          if (
            exportInput.credential_ids.length !== ids.length ||
            ids.some((id, index) => id !== exportInput?.credential_ids[index])
          ) {
            return HttpResponse.json({ error: "unexpected_credential_selection" }, { status: 400 });
          }
          return HttpResponse.json({
            type: "ai-gateway-oauth-credentials",
            version: 4,
            exported_at: "2026-07-30T12:00:00.000Z",
            proxies: [],
            credentials: [
              {
                provider_kind: "codex",
                provider_data: { workspace: "primary" },
                label: CREDENTIAL.label,
                email: CREDENTIAL.email,
                account_id: CREDENTIAL.account_id,
                user_id: CREDENTIAL.user_id,
                plan_type: CREDENTIAL.plan_type,
                is_fedramp: false,
                id_token: "secret-id",
                access_token: "secret-access",
                refresh_token: "secret-refresh",
                proxy_key: null,
                transport_kind: CREDENTIAL.transport_kind,
                quota_threshold_percent: 95,
                enabled: true,
              },
            ],
          } satisfies OAuthCredentialExportBundle);
        }),
      );
      const user = userEvent.setup();
      renderPage();

      if (mode === "selected") {
        await user.click(await screen.findByRole("checkbox", { name: "Select Personal Plus" }));
        await user.click(screen.getByRole("button", { name: "Export selected (1)" }));
      } else {
        await user.click(await screen.findByRole("button", { name: "Export credentials" }));
      }
      const confirmation = screen.getByRole("alertdialog");
      expect(
        within(confirmation).getByText(/contains raw ID, access, refresh, and proxy credentials/),
      ).toBeVisible();
      expect(exportInput).toBeUndefined();
      await user.click(within(confirmation).getByRole("button", { name: `Export ${mode}` }));

      expect(await screen.findByText("OAuth credentials exported.")).toBeVisible();
      expect(exportInput).toEqual({
        provider_kind: CREDENTIAL.provider_kind,
        credential_ids: ids,
        version: 4,
        include_proxies: true,
      });
      expect(createObjectUrl).toHaveBeenCalledTimes(1);
      const [blob] = createObjectUrl.mock.calls[0];
      if (!(blob instanceof Blob)) throw new Error("Expected an export Blob");
      expect(blob.type).toBe("application/json");
      const { type, version, credentials } = JSON.parse(
        await blob.text(),
      ) as OAuthCredentialExportBundle;
      expect({
        type,
        version,
        identities: credentials.map(({ label, email, account_id }) => ({
          label,
          email,
          account_id,
        })),
      }).toEqual({
        type: "ai-gateway-oauth-credentials",
        version: 4,
        identities: [
          { label: "Personal Plus", email: "codex@example.test", account_id: "account-123" },
        ],
      });
      const roundTrip = parseOAuthImportDocuments([
        { name: "oauth.json", content: await blob.text() },
      ]);
      expect(roundTrip.credentials[0]).toMatchObject({
        provider_kind: "codex",
        transport_kind: "rust",
        provider_data: { workspace: "primary" },
        label: "Personal Plus",
        selected: true,
      });
      const { id_token, access_token, refresh_token } = credentials[0];
      expect(
        id_token === "secret-id" &&
          access_token === "secret-access" &&
          refresh_token === "secret-refresh",
      ).toBe(true);
      expect(downloads).toEqual([
        {
          href: "blob:codex-export",
          filename: expect.stringMatching(/^codex-credentials-\d{4}-\d{2}-\d{2}\.json$/),
        },
      ]);
      expect(revokeObjectUrl).toHaveBeenCalledWith("blob:codex-export");
    },
  );

  it("confirms credential deletion and sends If-Match", async () => {
    seedAuthenticatedSession();
    let ifMatch = "";
    server.use(
      ...baseHandlers([CREDENTIAL]),
      http.delete("/console/v1/routing/upstream-credentials/oauth/:id", ({ request }) => {
        ifMatch = request.headers.get("if-match") ?? "";
        return HttpResponse.json({
          id: CREDENTIAL_ID,
          correlation_id: "00000000-0000-0000-0000-00000000c006",
        });
      }),
    );
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Delete Personal Plus" }));
    await user.click(screen.getByRole("button", { name: "Delete credential" }));

    await waitFor(() => expect(ifMatch).toBe(`"${CREDENTIAL.updated_at}"`));
  });
});
