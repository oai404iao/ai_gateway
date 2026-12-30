import { lazy, Suspense } from "react";
import { useSearchParams } from "react-router";
import { AdminListPage } from "@/features/admin/components/admin-list-page";
import { useUpstreamCredentials } from "@/features/admin/api";
import { StatusBadge } from "@/components/shared/status-badge";
import { useI18n } from "@/app/i18n";
import { PageHeader } from "@/components/shared/page-header";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Skeleton } from "@/components/ui/skeleton";
import { useProviders, supportsStaticCredential } from "@/features/admin/providers/api";
import { TransportLabel } from "@/features/admin/providers/transport-field";
import { CredentialDetailPage } from "./credential-detail-page";

const OAuthCredentials = lazy(() => import("@/features/admin/providers/oauth/credentials-page"));

export function CredentialsPage() {
  const [params, setParams] = useSearchParams();
  const query = useUpstreamCredentials();
  const providers = useProviders();
  const { t } = useI18n();
  const available = providers.data ?? [];
  const missing = [...new Set(query.data?.map((credential) => credential.provider_kind))].filter(
    (id) => !available.some((item) => item.id === id),
  );
  const provider = params.get("provider") ?? available[0]?.id ?? missing[0] ?? "";
  const selected = available.find((item) => item.id === provider);
  if (providers.isLoading) return <Skeleton className="h-40 w-full" />;
  if (providers.error) return <p role="alert">{t("Provider registry unavailable.")}</p>;
  return (
    <div className="flex min-w-0 flex-col gap-6">
      <PageHeader
        title={t("Upstream credentials")}
        description={t(
          "Reusable upstream identities. Rotating a credential updates every referencing channel.",
        )}
      />
      <Tabs
        value={provider}
        onValueChange={(value) =>
          setParams((current) => {
            const next = new URLSearchParams(current);
            next.set("provider", String(value));
            next.delete("page");
            return next;
          })
        }
        className="min-w-0"
      >
        <TabsList aria-label={t("Provider")} className="h-auto min-h-9 max-w-full flex-wrap">
          {available.map((item) => (
            <TabsTrigger key={item.id} value={item.id}>
              {t(item.display_name)}
            </TabsTrigger>
          ))}
          {missing.map((id) => (
            <TabsTrigger key={id} value={id}>
              {id} · {t("Unavailable")}
            </TabsTrigger>
          ))}
        </TabsList>
        {available.map((item) => (
          <TabsContent key={item.id} value={item.id} className="min-w-0">
            {supportsStaticCredential(item) && (
              <AdminListPage
                embedded
                title={`${item.display_name} · ${t("Credentials")}`}
                query={{
                  ...query,
                  data: query.data?.filter(
                    (credential) =>
                      credential.provider_kind === item.id && credential.kind !== "oauth",
                  ),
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
                    initialProvider={item.id}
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
                    key: "transport",
                    header: t("Transport"),
                    render: (credential) => <TransportLabel value={credential.transport_kind} />,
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
            )}
            {item.credential_kinds.includes("oauth") && (
              <Suspense fallback={<Skeleton className="h-40 w-full" />}>
                <OAuthCredentials provider={item} />
              </Suspense>
            )}
          </TabsContent>
        ))}
        {!selected && (
          <div role="status">
            <p>
              {provider} · {t("Unavailable")}
            </p>
            {query.data
              ?.filter((item) => item.provider_kind === provider)
              .map((item) => (
                <p key={item.id}>{item.name}</p>
              ))}
          </div>
        )}
      </Tabs>
    </div>
  );
}
