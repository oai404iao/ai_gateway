import type { ReactNode } from "react";
import { useFormContext, useWatch } from "react-hook-form";
import { useI18n } from "@/app/i18n";
import { Field, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  RoutingTargetFields,
  type RoutingTargetChannel,
  type RoutingTargetGroup,
} from "@/components/shared/routing-target-fields";
import { DecimalField, NullableNumberField } from "@/components/shared/decimal-field";
import type { CreateValues } from "./api-key-schema";

const validateChange = { shouldDirty: true, shouldValidate: true };

export function ApiKeyFields({
  groups,
  channels,
  policyEnabled,
  optionsError,
  children,
}: {
  groups: RoutingTargetGroup[];
  channels: RoutingTargetChannel[];
  policyEnabled?: boolean;
  optionsError?: string;
  children?: ReactNode;
}) {
  const { t } = useI18n();
  const {
    control,
    register,
    setValue,
    formState: { errors },
  } = useFormContext<CreateValues>();
  const [
    selectedGroupIds,
    selectedChannelIds,
    requestsPerMinute,
    maxConcurrentRequests,
    quotaLimitAmount,
  ] = useWatch({
    control,
    name: [
      "allowed_group_ids",
      "allowed_channel_ids",
      "requests_per_minute",
      "max_concurrent_requests",
      "quota_limit_amount",
    ],
  });
  const targetError = errors.allowed_group_ids?.message ?? errors.allowed_channel_ids?.message;

  return (
    <>
      <Field data-invalid={Boolean(errors.name)}>
        <FieldLabel htmlFor="name">{t("Name")}</FieldLabel>
        <Input id="name" aria-invalid={Boolean(errors.name)} {...register("name")} />
        {errors.name ? <FieldError>{t(errors.name.message ?? "")}</FieldError> : null}
      </Field>
      {children}
      <Field data-invalid={Boolean(errors.expires_at)}>
        <FieldLabel htmlFor="expires_at">{t("Expires at (optional)")}</FieldLabel>
        <Input
          id="expires_at"
          type="datetime-local"
          aria-invalid={Boolean(errors.expires_at)}
          {...register("expires_at")}
        />
        {errors.expires_at ? <FieldError>{t(errors.expires_at.message ?? "")}</FieldError> : null}
      </Field>

      {optionsError && <FieldError className="col-span-full">{optionsError}</FieldError>}
      <div className="col-span-full">
        <RoutingTargetFields
          groups={groups}
          channels={channels}
          selectedGroupIds={selectedGroupIds}
          selectedChannelIds={selectedChannelIds}
          onChange={(groupIds, channelIds) => {
            setValue("allowed_group_ids", groupIds, validateChange);
            setValue("allowed_channel_ids", channelIds, validateChange);
          }}
          legend={t("API Key Policy targets")}
          description={
            policyEnabled === false
              ? t("Ask an administrator to assign an active API key policy.")
              : undefined
          }
          error={targetError ? t(targetError) : undefined}
        />
      </div>

      <NullableNumberField
        id="requests_per_minute"
        label={t("Requests / minute")}
        value={requestsPerMinute}
        onChange={(value) => setValue("requests_per_minute", value, validateChange)}
        error={errors.requests_per_minute?.message && t(errors.requests_per_minute.message)}
      />
      <NullableNumberField
        id="max_concurrent_requests"
        label={t("Max concurrent requests")}
        value={maxConcurrentRequests}
        onChange={(value) => setValue("max_concurrent_requests", value, validateChange)}
        error={errors.max_concurrent_requests?.message && t(errors.max_concurrent_requests.message)}
      />
      <DecimalField
        id="quota_limit_amount"
        label={t("Quota limit amount")}
        value={quotaLimitAmount}
        onChange={(value) => setValue("quota_limit_amount", value || null, validateChange)}
        error={errors.quota_limit_amount?.message && t(errors.quota_limit_amount.message)}
        description={t("Leave blank for no per-key quota limit.")}
      />
    </>
  );
}
