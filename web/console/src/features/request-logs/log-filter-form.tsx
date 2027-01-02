import { useState } from "react";
import { Search, X } from "lucide-react";
import type { AdminRequestLogQuery } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { LocalDateTimeInput } from "@/components/shared/local-date-time-input";
import {
  ApiKeyFilterCombobox,
  UserFilterCombobox,
} from "@/components/shared/entity-filter-comboboxes";
import { Button } from "@/components/ui/button";
import {
  Combobox,
  ComboboxContent,
  ComboboxEmpty,
  ComboboxInput,
  ComboboxItem,
  ComboboxList,
} from "@/components/ui/combobox";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Spinner } from "@/components/ui/spinner";
import { useAdminApiKey } from "@/entities/users";
import { useModelOptions } from "./api";
import { formatDateTimeLocalInput } from "@/lib/dates";
import {
  API_FORMATS,
  API_OPERATIONS,
  apiFormatLabel,
  apiOperationLabel,
  outcomeLabel,
} from "@/lib/permissions";
import { cn } from "@/lib/utils";
import {
  BRIDGE_REASON,
  DISPATCHES,
  dispatchLabel,
  emptyFilters,
  filterDraft,
  LIMITS,
  OUTCOMES,
  toQuery,
  type RequestLogFilterDraft,
} from "./request-logs-filters";

function FilterSelect<T extends string>({
  id,
  label,
  allLabel,
  value,
  options,
  optionLabel,
  onChange,
}: {
  id: string;
  label: string;
  allLabel: string;
  value: T | "";
  options: readonly T[];
  optionLabel: (value: T) => string;
  onChange: (value: T | "") => void;
}) {
  return (
    <Field>
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <Select
        value={value || "__all__"}
        onValueChange={(next) => onChange(options.find((option) => option === next) ?? "")}
      >
        <SelectTrigger id={id} className="w-full">
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          <SelectGroup>
            <SelectItem value="__all__">{allLabel}</SelectItem>
            {options.map((option) => (
              <SelectItem key={option} value={option}>
                {optionLabel(option)}
              </SelectItem>
            ))}
          </SelectGroup>
        </SelectContent>
      </Select>
    </Field>
  );
}

interface LogFilterFormProps {
  scope: "own" | "system";
  filters: AdminRequestLogQuery;
  filtersOpen: boolean;
  isFetching: boolean;
  onApply: (next: AdminRequestLogQuery) => void;
  onClear: () => void;
}

export function LogFilterForm({
  scope,
  filters,
  filtersOpen,
  isFetching,
  onApply,
  onClear,
}: LogFilterFormProps) {
  const { t } = useI18n();
  const isSystemView = scope === "system";
  const [draft, setDraft] = useState(() => filterDraft(filters));
  const modelOptions = useModelOptions(filtersOpen);
  const draftAdminKey = useAdminApiKey(isSystemView && draft.api_key_id ? draft.api_key_id : "")
    .data?.data;

  const updateDraft = (partial: Partial<RequestLogFilterDraft>) => {
    setDraft((previous) => ({ ...previous, ...partial }));
  };

  const applyFilters = () => {
    const next = toQuery(draft);
    for (const key of ["started_after", "started_before"] as const) {
      if (draft[key] === formatDateTimeLocalInput(filters[key], true)) next[key] = filters[key];
    }
    onApply(next);
  };

  return (
    <form
      className="flex flex-col gap-4"
      onSubmit={(event) => {
        event.preventDefault();
        applyFilters();
      }}
    >
      <FieldGroup className="grid gap-3 @lg:grid-cols-2 @3xl:grid-cols-3 @5xl:grid-cols-7">
        {isSystemView ? (
          <Field>
            <FieldLabel htmlFor="request-log-user">{t("User")}</FieldLabel>
            <UserFilterCombobox
              id="request-log-user"
              ariaLabel={t("User")}
              value={draft.user_id}
              onValueChange={(userId) => {
                updateDraft({
                  user_id: userId,
                  api_key_id:
                    draft.api_key_id && (!userId || draftAdminKey?.user_id === userId)
                      ? draft.api_key_id
                      : "",
                });
              }}
            />
          </Field>
        ) : null}
        <Field>
          <FieldLabel htmlFor="request-log-api-key">{t("API key")}</FieldLabel>
          <ApiKeyFilterCombobox
            id="request-log-api-key"
            ariaLabel={t("API key")}
            scope={scope}
            userId={isSystemView ? draft.user_id : undefined}
            value={draft.api_key_id}
            onValueChange={(apiKeyId) => updateDraft({ api_key_id: apiKeyId })}
          />
        </Field>
        <Field className={cn(!isSystemView && "@5xl:col-span-2")}>
          <FieldLabel htmlFor="request-log-model">{t("Requested model")}</FieldLabel>
          <Combobox
            items={modelOptions.data ?? []}
            inputValue={draft.model}
            value={draft.model || null}
            onInputValueChange={(model) => updateDraft({ model })}
          >
            <ComboboxInput
              id="request-log-model"
              aria-label={t("Requested model")}
              aria-describedby="request-log-model-help"
              placeholder={t("All models")}
              spellCheck={false}
            />
            <ComboboxContent>
              <ComboboxEmpty>
                {modelOptions.isLoading
                  ? t("Loading…")
                  : modelOptions.isError
                    ? t("Unavailable")
                    : t("No matching suggestions")}
              </ComboboxEmpty>
              <ComboboxList>
                {(model: string) => (
                  <ComboboxItem key={model} value={model}>
                    {model}
                  </ComboboxItem>
                )}
              </ComboboxList>
            </ComboboxContent>
          </Combobox>
          <FieldDescription id="request-log-model-help">
            {t("Choose a priced model or enter the exact model ID from the request.")}
          </FieldDescription>
        </Field>
        <FilterSelect
          id="request-log-format"
          label={t("API format")}
          allLabel={t("All formats")}
          value={draft.api_format}
          options={API_FORMATS}
          optionLabel={apiFormatLabel}
          onChange={(api_format) => updateDraft({ api_format })}
        />
        <FilterSelect
          id="request-log-operation"
          label={t("Operation")}
          allLabel={t("All operations")}
          value={draft.api_operation}
          options={API_OPERATIONS}
          optionLabel={apiOperationLabel}
          onChange={(api_operation) => updateDraft({ api_operation })}
        />
        <FilterSelect
          id="request-log-outcome"
          label={t("Outcome")}
          allLabel={t("All outcomes")}
          value={draft.outcome}
          options={OUTCOMES}
          optionLabel={outcomeLabel}
          onChange={(outcome) => updateDraft({ outcome })}
        />
        <FilterSelect
          id="request-log-billing"
          label={t("Billing")}
          allLabel={t("All billing")}
          value={draft.billed}
          options={["true", "false"] as const}
          optionLabel={(value) => t(value === "true" ? "Billed" : "Unbilled")}
          onChange={(billed) => updateDraft({ billed })}
        />
        <FilterSelect
          id="request-log-dispatch"
          label={t("Dispatch")}
          allLabel={t("All")}
          value={draft.dispatch}
          options={DISPATCHES}
          optionLabel={dispatchLabel}
          onChange={(dispatch) => updateDraft({ dispatch })}
        />
        {(["bridge_reason", "bridge_finish_reason"] as const).map((key) => (
          <Field key={key} className="@5xl:col-span-3">
            <FieldLabel htmlFor={`request-log-${key}`}>
              {t(key === "bridge_reason" ? "Bridge decision" : "Retention failure")}
            </FieldLabel>
            <Input
              id={`request-log-${key}`}
              value={draft[key]}
              pattern={BRIDGE_REASON.source}
              placeholder={t("Exact reason code")}
              autoCapitalize="none"
              spellCheck={false}
              onChange={(event) => updateDraft({ [key]: event.target.value })}
            />
          </Field>
        ))}
        <LocalDateTimeInput
          id="request-log-started-after"
          label={t("From")}
          className="@5xl:col-span-2"
          value={draft.started_after}
          onValueChange={(started_after) => updateDraft({ started_after })}
        />
        <LocalDateTimeInput
          id="request-log-started-before"
          label={t("To")}
          className="@5xl:col-span-2"
          value={draft.started_before}
          onValueChange={(started_before) => updateDraft({ started_before })}
        />
        <Field>
          <FieldLabel htmlFor="request-log-limit">{t("Rows per page")}</FieldLabel>
          <Select
            value={String(draft.limit)}
            onValueChange={(value) =>
              updateDraft({ limit: Number(value) as RequestLogFilterDraft["limit"] })
            }
          >
            <SelectTrigger id="request-log-limit" className="w-full">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectGroup>
                {LIMITS.map((value) => (
                  <SelectItem key={value} value={String(value)}>
                    {t("{count} per page", { count: value })}
                  </SelectItem>
                ))}
              </SelectGroup>
            </SelectContent>
          </Select>
        </Field>
        <Field className="justify-end @5xl:col-span-2">
          <FieldLabel className="sr-only">{t("Filter actions")}</FieldLabel>
          <div className="flex min-w-0 flex-wrap gap-2">
            <Button type="submit" className="flex-1" disabled={isFetching}>
              {isFetching ? (
                <Spinner data-icon="inline-start" />
              ) : (
                <Search data-icon="inline-start" />
              )}
              {t("Apply")}
            </Button>
            <Button
              type="button"
              variant="outline"
              className="flex-1"
              onClick={() => {
                setDraft(emptyFilters);
                onClear();
              }}
            >
              <X data-icon="inline-start" />
              {t("Clear")}
            </Button>
          </div>
        </Field>
      </FieldGroup>
    </form>
  );
}
