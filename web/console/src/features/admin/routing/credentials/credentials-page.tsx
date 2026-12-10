import { lazy, Suspense } from "react";
import { useSearchParams } from "react-router";
import { AdminListPage } from "@/features/admin/components/admin-list-page";
import { useUpstreamCredentials } from "@/features/admin/api";
import { StatusBadge } from "@/components/shared/status-badge";
import { useI18n } from "@/app/i18n";
import { PageHeader } from "@/components/shared/page-header";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Skeleton } from "@/components/ui/skeleton";
import { useConnectorPlugins } from "@/features/admin/connectors/api";
import { CredentialDetailPage } from "./credential-detail-page";

const CodexCredentials = lazy(
  () => import("@/features/admin/providers/codex-oauth/codex-oauth-page"),
);

export function CredentialsPage() {
  const [params, setParams] = useSearchParams();
  const query = useUpstreamCredentials();
  const connectors = useConnectorPlugins();
  const { t } = useI18n();
  const connector = params.get("connector") ?? "general";
  return (
    <div className="flex min-w-0 flex-col gap-6">
      <PageHeader
        title={t("Upstream credentials")}
        description={t(
          "Reusable upstream identities. Rotating a credential updates every referencing channel.",
        )}
      />
      <Tabs
        value={connector}
        onValueChange={(value) =>
          setParams((current) => {
            const next = new URLSearchParams(current);
            next.set("connector", String(value));
            next.delete("page");
            return next;
          })
        }
        className="min-w-0"
      >
        <TabsList aria-label={t("Connector")} className="min-h-9">
          {connectors.data ? (
            connectors.data.map((item) => (
              <TabsTrigger key={item.id} value={item.id}>
                {item.id === "general" ? t("General") : item.id === "codex" ? "Codex" : item.id}
              </TabsTrigger>
            ))
          ) : (
            <TabsTrigger value="general">{t("General")}</TabsTrigger>
          )}
        </TabsList>
        {connectors.data
          ?.filter((item) => item.id !== "codex")
          .map((item) => (
            <TabsContent key={item.id} value={item.id} className="min-w-0">
              <AdminListPage
                embedded
                title={
                  item.id === "general"
                    ? t("General credentials")
                    : `${item.id} · ${t("Upstream credentials")}`
                }
                query={{
                  ...query,
                  data: query.data?.filter((credential) => credential.connector_kind === item.id),
                }}
                rowKey={(credential) => credential.id}
                rowName={(credential) => credential.name}
                createLabel={t("New credential")}
                renderEditor={(credential, { close }) => (
                  <CredentialDetailPage
                    key={credential.id}
                    id={credential.id}
                    embedded
                    onDone={close}
                  />
                )}
                renderCreator={({ close }) => (
                  <CredentialDetailPage
                    key={`new-${item.id}`}
                    id="new"
                    embedded
                    initialConnector={item.id}
                    onDone={close}
                  />
                )}
                columns={[
                  { key: "name", header: t("Name"), render: (credential) => credential.name },
                  {
                    key: "kind",
                    header: t("Authentication type"),
                    render: (credential) =>
                      credential.provider_managed
                        ? "OAuth"
                        : credential.kind === "bearer"
                          ? "Bearer"
                          : t("Custom header"),
                  },
                  {
                    key: "channels",
                    header: t("Channels"),
                    render: (credential) => credential.channel_ids.length,
                  },
                  {
                    key: "enabled",
                    header: t("Enabled"),
                    render: (credential) => <StatusBadge value={credential.enabled} />,
                  },
                ]}
              />
            </TabsContent>
          ))}
        <TabsContent value="codex" className="min-w-0">
          <Suspense fallback={<Skeleton className="h-40 w-full" />}>
            <CodexCredentials />
          </Suspense>
        </TabsContent>
      </Tabs>
    </div>
  );
}
