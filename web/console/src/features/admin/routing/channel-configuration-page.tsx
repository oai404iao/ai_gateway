import { useSearchParams } from "react-router";
import { useI18n } from "@/app/i18n";
import { PageHeader } from "@/components/shared/page-header";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { CapabilitiesPage } from "./capabilities/capabilities-page";
import { GroupsPage } from "./groups/groups-page";
import { LogicalChannelsPage } from "./logical-channels/logical-channels-page";

export function ChannelConfigurationPage() {
  const { t } = useI18n();
  const [params, setParams] = useSearchParams();
  const rawView = params.get("view");
  const view =
    rawView === "groups" ? "groups" : rawView === "capabilities" ? "capabilities" : "channels";

  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("Channel configuration")} />
      <Tabs
        value={view}
        onValueChange={(value) =>
          setParams((current) => {
            const next = new URLSearchParams(current);
            next.set("view", String(value));
            next.delete("page");
            next.delete("edit");
            return next;
          })
        }
      >
        <TabsList className="max-w-full overflow-x-auto">
          <TabsTrigger value="channels">{t("Logical channels")}</TabsTrigger>
          <TabsTrigger value="groups">{t("Group configuration")}</TabsTrigger>
          <TabsTrigger value="capabilities">{t("All channel capabilities")}</TabsTrigger>
        </TabsList>
        <TabsContent value="groups">
          <GroupsPage embedded />
        </TabsContent>
        <TabsContent value="channels" className="flex flex-col gap-6">
          <LogicalChannelsPage embedded />
        </TabsContent>
        <TabsContent value="capabilities" className="flex flex-col gap-6">
          <CapabilitiesPage embedded />
        </TabsContent>
      </Tabs>
    </div>
  );
}
