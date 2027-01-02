import { useState } from "react";
import { useI18n } from "@/app/i18n";
import { LocalDateTimeInput } from "@/components/shared/local-date-time-input";
import {
  ApiKeyFilterCombobox,
  UserFilterCombobox,
} from "@/components/shared/entity-filter-comboboxes";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/ui/spinner";
import { Field, FieldGroup, FieldLabel } from "@/components/ui/field";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { useAdminApiKey } from "@/entities/users";
import { useRoutingGroups, useLogicalChannels } from "@/entities/routing";
import { formatDateTime } from "@/lib/dates";
import { resourceLabels } from "@/lib/resource-labels";
import { toast } from "sonner";
import type { CostStatisticsFilters, CostStatisticsScope } from "./api";
import {
  entityFilters,
  filterDraft,
  quickRangeFilters,
  toFilters,
  type QuickRange,
} from "./cost-statistics-helpers";

export function CostFilters({
  scope,
  initialRange,
  filters,
  isFetching,
  onApply,
}: {
  scope: CostStatisticsScope;
  initialRange: QuickRange | null;
  filters: CostStatisticsFilters;
  isFetching: boolean;
  onApply: (filters: CostStatisticsFilters) => void;
}) {
  const [draft, setDraft] = useState(() => filterDraft(filters));
  const [quickRange, setQuickRange] = useState(initialRange);
  const isSystemView = scope === "system";
  const channels = useLogicalChannels(isSystemView);
  const channelGroups = useRoutingGroups(isSystemView);
  const selectedAdminKey = useAdminApiKey(isSystemView && draft.api_key_id ? draft.api_key_id : "");
  const { t } = useI18n();

  const channelGroupNames = new Map(
    (channelGroups.data ?? []).map((group) => [group.id, group.name]),
  );
  const channelOptions = (channels.data ?? [])
    .map((channel) => ({
      id: channel.id,
      name: `${channelGroupNames.get(channel.group_id) ?? t("Unavailable channel group")} · ${channel.name}`,
    }))
    .sort((left, right) => left.name.localeCompare(right.name));
  const channelLabels = resourceLabels(channelOptions);

  const apply = () => {
    const next = toFilters(draft, filters);
    if (!next) {
      toast.error(t("Enter a valid statistics time range."));
      return;
    }
    const startedAt = new Date(next.started_after).getTime();
    const endedAt = new Date(next.started_before).getTime();
    if (startedAt >= endedAt) {
      toast.error(t("The start time must be before the end time."));
      return;
    }
    const maxDays = next.granularity === "hour" ? 31 : 366;
    if (endedAt - startedAt > maxDays * 24 * 60 * 60 * 1000) {
      toast.error(
        t("The selected {granularity} range cannot exceed {days} days.", {
          granularity: t(next.granularity === "hour" ? "hourly" : "daily"),
          days: maxDays,
        }),
      );
      return;
    }
    onApply(next);
  };

  const applyRange = (range: QuickRange, clear = false) => {
    const next = { ...quickRangeFilters(range), ...(!clear && entityFilters(draft)) };
    setDraft(filterDraft(next));
    setQuickRange(range);
    onApply(next);
  };

  const active = [
    filters.user_id && t("User"),
    filters.api_key_id && t("API key"),
    filters.channel_id && t("Channel"),
  ].filter(Boolean);
  return (
    <div className="@container flex min-w-0 flex-col gap-3 rounded-xl border p-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <ToggleGroup
          value={quickRange ? [quickRange] : []}
          onValueChange={(values) => {
            const value = values[0];
            if (value === "today" || value === "this_week" || value === "this_month")
              applyRange(value);
          }}
          variant="outline"
          spacing={0}
          aria-label={t("Quick range")}
          size="sm"
          className="max-w-full"
        >
          {(
            [
              ["today", "Today"],
              ["this_week", "This week"],
              ["this_month", "This month"],
            ] as const
          ).map(([value, label]) => (
            <ToggleGroupItem key={value} value={value} aria-label={t(label)}>
              {t(label)}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
        <span className="text-xs text-muted-foreground tabular-nums">
          {formatDateTime(filters.started_after, true)} –{" "}
          {formatDateTime(filters.started_before, true)} ·{" "}
          {t(filters.granularity === "hour" ? "Hourly" : "Daily")} ·{" "}
          {Intl.DateTimeFormat().resolvedOptions().timeZone}
        </span>
      </div>
      <details>
        <summary className="cursor-pointer text-sm font-medium focus-visible:outline-ring">
          {t("Filters")}
          {active.length > 0 && (
            <span className="ml-2 text-xs text-muted-foreground">
              {t("Applied filters")}: {active.join(" · ")}
            </span>
          )}
        </summary>
        <form
          className="pt-3"
          onSubmit={(event) => {
            event.preventDefault();
            apply();
          }}
        >
          <FieldGroup className="grid gap-4 @2xl:grid-cols-2 @4xl:grid-cols-3">
            {(
              [
                ["started_after", "From"],
                ["started_before", "To"],
              ] as const
            ).map(([key, label]) => (
              <LocalDateTimeInput
                key={key}
                id={`statistics_${key}`}
                required
                label={t(label)}
                value={draft[key]}
                onValueChange={(value) => {
                  setQuickRange(null);
                  setDraft({ ...draft, [key]: value });
                }}
              />
            ))}
            <Field>
              <FieldLabel>{t("Granularity")}</FieldLabel>
              <ToggleGroup
                value={[draft.granularity]}
                onValueChange={(values) => {
                  const value = values[0];
                  if (value === "hour" || value === "day") {
                    setQuickRange(null);
                    setDraft((current) => ({
                      ...current,
                      granularity: value,
                    }));
                  }
                }}
                variant="outline"
                spacing={0}
                aria-label={t("Granularity")}
              >
                <ToggleGroupItem value="hour" aria-label={t("Hourly")}>
                  {t("Hourly")}
                </ToggleGroupItem>
                <ToggleGroupItem value="day" aria-label={t("Daily")}>
                  {t("Daily")}
                </ToggleGroupItem>
              </ToggleGroup>
            </Field>
            {isSystemView ? (
              <Field>
                <FieldLabel htmlFor="statistics_user">{t("User")}</FieldLabel>
                <UserFilterCombobox
                  id="statistics_user"
                  ariaLabel={t("User")}
                  value={draft.user_id}
                  onValueChange={(userId) => {
                    setDraft((current) => ({
                      ...current,
                      user_id: userId,
                      api_key_id:
                        current.api_key_id &&
                        (!userId || selectedAdminKey.data?.data.user_id === userId)
                          ? current.api_key_id
                          : "",
                    }));
                  }}
                />
              </Field>
            ) : null}
            <Field>
              <FieldLabel htmlFor="statistics_api_key">{t("API key")}</FieldLabel>
              <ApiKeyFilterCombobox
                id="statistics_api_key"
                ariaLabel={t("API key")}
                scope={scope}
                userId={isSystemView ? draft.user_id : undefined}
                value={draft.api_key_id}
                onValueChange={(apiKeyId) =>
                  setDraft((current) => ({
                    ...current,
                    api_key_id: apiKeyId,
                  }))
                }
              />
            </Field>
            {isSystemView ? (
              <Field>
                <FieldLabel htmlFor="statistics_channel">{t("Channel")}</FieldLabel>
                <Select
                  value={draft.channel_id || "__all__"}
                  onValueChange={(value) =>
                    setDraft((current) => ({
                      ...current,
                      channel_id: value === "__all__" ? "" : value,
                    }))
                  }
                >
                  <SelectTrigger id="statistics_channel">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectGroup>
                      <SelectItem value="__all__">{t("All channels")}</SelectItem>
                      {draft.channel_id &&
                        !channelOptions.some((channel) => channel.id === draft.channel_id) && (
                          <SelectItem value={draft.channel_id} disabled>
                            {t("Unavailable")}
                          </SelectItem>
                        )}
                      {channelOptions.map((channel) => (
                        <SelectItem key={channel.id} value={channel.id}>
                          {channelLabels.get(channel.id)}
                        </SelectItem>
                      ))}
                    </SelectGroup>
                  </SelectContent>
                </Select>
              </Field>
            ) : null}
            <Field className="justify-end">
              <FieldLabel className="sr-only">{t("Filter actions")}</FieldLabel>
              <div className="flex gap-2">
                <Button type="submit" disabled={isFetching}>
                  {isFetching ? <Spinner data-icon="inline-start" /> : null}
                  {t("Apply")}
                </Button>
                <Button variant="outline" type="button" onClick={() => applyRange("today", true)}>
                  {t("Clear")}
                </Button>
              </div>
            </Field>
          </FieldGroup>
        </form>
      </details>
    </div>
  );
}
