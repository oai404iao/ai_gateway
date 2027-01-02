import { type UseFormReturn, Controller, useFieldArray } from "react-hook-form";
import { CalendarDays, Clock3, Plus, Trash2, WandSparkles } from "lucide-react";
import { toast } from "sonner";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "@/components/ui/field";
import { EmptyState } from "@/components/shared/empty-state";
import { Input } from "@/components/ui/input";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { DecimalField } from "@/components/shared/decimal-field";
import type { BillingWeekday } from "@/api/types";
import { useI18n } from "@/app/i18n";
import {
  ALL_WEEKDAYS,
  sameWeekdays,
  WEEKDAY_LABELS,
  WEEKEND,
  WORKDAYS,
  type PricingForm,
} from "./model-pricing-schema";

const weekdayPresets = [
  { label: "Every day", days: ALL_WEEKDAYS },
  { label: "Weekdays", days: WORKDAYS },
  { label: "Weekend", days: WEEKEND },
];

export function WeekdaySummary({ days }: { days: BillingWeekday[] }) {
  const { t } = useI18n();
  if (!days.length) return t("None");
  const preset = weekdayPresets.find((item) => sameWeekdays(days, item.days));
  return preset ? t(preset.label) : days.map((day) => t(WEEKDAY_LABELS[day].short)).join(", ");
}

export function PriceWindowsCard({
  form,
  watchedWindows,
}: {
  form: UseFormReturn<PricingForm>;
  watchedWindows: PricingForm["time_multipliers"];
}) {
  const { t } = useI18n();
  const windows = useFieldArray({
    control: form.control,
    name: "time_multipliers",
  });
  const timeWindowErrors = form.formState.errors.time_multipliers as
    | { message?: string; root?: { message?: string } }
    | undefined;
  const timeWindowCollectionError = timeWindowErrors?.message ?? timeWindowErrors?.root?.message;

  const applyDeepSeekPreset = () => {
    windows.replace([
      {
        label: t("DeepSeek peak 1"),
        weekdays: [...ALL_WEEKDAYS],
        start_time: "01:00",
        end_time: "04:00",
        multiplier: "2",
      },
      {
        label: t("DeepSeek peak 2"),
        weekdays: [...ALL_WEEKDAYS],
        start_time: "06:00",
        end_time: "10:00",
        multiplier: "2",
      },
    ]);
    toast.success(t("DeepSeek UTC peak windows filled"));
  };

  const addWindow = () => {
    windows.append({
      label: t("Price window {number}", { number: windows.fields.length + 1 }),
      weekdays: [...ALL_WEEKDAYS],
      start_time: "00:00",
      end_time: "01:00",
      multiplier: "1",
    });
  };

  return (
    <Card variant="section" className="min-w-0 lg:col-start-1 lg:row-start-3">
      <CardHeader>
        <CardTitle>{t("UTC peak and off-peak windows")}</CardTitle>
        <CardDescription>
          {t(
            "Windows repeat on selected UTC weekdays. Outside all windows the multiplier is 1. Start is inclusive and end is exclusive.",
          )}
        </CardDescription>
        <div className="mt-2 flex flex-wrap gap-2">
          <Button type="button" variant="outline" size="sm" onClick={applyDeepSeekPreset}>
            <WandSparkles data-icon="inline-start" />
            {t("Use DeepSeek preset")}
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={windows.fields.length >= 32}
            onClick={addWindow}
          >
            <Plus data-icon="inline-start" />
            {t("Add window")}
          </Button>
        </div>
        {timeWindowCollectionError ? (
          <FieldError tabIndex={-1} data-window-error="">
            {t(timeWindowCollectionError)}
          </FieldError>
        ) : null}
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <Alert>
          <Clock3 data-icon="inline-start" />
          <AlertTitle>{t("DeepSeek reference")}</AlertTitle>
          <AlertDescription>
            {t(
              "The preset treats stored base prices as off-peak prices and applies 2× during 01:00–04:00 and 06:00–10:00 UTC.",
            )}
          </AlertDescription>
        </Alert>
        {windows.fields.length === 0 ? (
          <EmptyState
            media={<CalendarDays />}
            title={t("No time-based pricing")}
            description={t("The base prices apply all week with multiplier 1.")}
            actions={
              <Button type="button" variant="outline" onClick={addWindow}>
                <Plus data-icon="inline-start" />
                {t("Add first price window")}
              </Button>
            }
          />
        ) : (
          windows.fields.map((window, index) => {
            const errors = form.formState.errors.time_multipliers?.[index];
            const selectedWeekdays = watchedWindows[index]?.weekdays ?? [];
            const windowLabel =
              watchedWindows[index]?.label || t("Price window {number}", { number: index + 1 });
            return (
              <Card key={window.id} size="sm">
                <CardHeader>
                  <CardTitle className="wrap-anywhere">{windowLabel}</CardTitle>
                  <CardAction className="flex items-center gap-2">
                    <Badge variant="secondary">
                      <WeekdaySummary days={selectedWeekdays} />
                    </Badge>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon-sm"
                      aria-label={t("Remove {label}", { label: windowLabel })}
                      onClick={() => windows.remove(index)}
                    >
                      <Trash2 />
                    </Button>
                  </CardAction>
                </CardHeader>
                <CardContent className="flex flex-col gap-5">
                  <FieldGroup className="grid gap-5 md:grid-cols-2">
                    <Field data-invalid={Boolean(errors?.label)}>
                      <FieldLabel htmlFor={`time_window_${index}_label`}>{t("Label")}</FieldLabel>
                      <Input
                        id={`time_window_${index}_label`}
                        aria-invalid={Boolean(errors?.label)}
                        {...form.register(`time_multipliers.${index}.label`)}
                      />
                      {errors?.label ? (
                        <FieldError>{t(errors.label.message ?? "")}</FieldError>
                      ) : null}
                    </Field>
                    <Controller
                      control={form.control}
                      name={`time_multipliers.${index}.multiplier`}
                      render={({ field, fieldState }) => (
                        <DecimalField
                          label={t("Window multiplier")}
                          value={field.value}
                          onChange={field.onChange}
                          error={fieldState.error ? t(fieldState.error.message ?? "") : undefined}
                          required
                        />
                      )}
                    />
                    <Field data-invalid={Boolean(errors?.start_time)}>
                      <FieldLabel htmlFor={`time_window_${index}_start`}>
                        {t("Start time (UTC)")}
                      </FieldLabel>
                      <Input
                        id={`time_window_${index}_start`}
                        type="time"
                        step={60}
                        aria-invalid={Boolean(errors?.start_time)}
                        {...form.register(`time_multipliers.${index}.start_time`)}
                      />
                      {errors?.start_time ? (
                        <FieldError>{t(errors.start_time.message ?? "")}</FieldError>
                      ) : null}
                    </Field>
                    <Field data-invalid={Boolean(errors?.end_time)}>
                      <FieldLabel htmlFor={`time_window_${index}_end`}>
                        {t("End time (UTC)")}
                      </FieldLabel>
                      <Input
                        id={`time_window_${index}_end`}
                        type="time"
                        step={60}
                        aria-invalid={Boolean(errors?.end_time)}
                        {...form.register(`time_multipliers.${index}.end_time`)}
                      />
                      {errors?.end_time ? (
                        <FieldError>{t(errors.end_time.message ?? "")}</FieldError>
                      ) : null}
                    </Field>
                  </FieldGroup>
                  <Controller
                    control={form.control}
                    name={`time_multipliers.${index}.weekdays`}
                    render={({ field, fieldState }) => (
                      <FieldSet data-invalid={Boolean(fieldState.error)}>
                        <FieldLegend variant="label">{t("Applicable UTC weekdays")}</FieldLegend>
                        <FieldDescription>
                          {t(
                            "For an overnight window, weekdays identify the UTC day on which the window starts.",
                          )}
                        </FieldDescription>
                        <ToggleGroup
                          multiple
                          variant="outline"
                          size="sm"
                          value={field.value}
                          onValueChange={(value) => field.onChange(value as BillingWeekday[])}
                          aria-label={t("Applicable UTC weekdays")}
                          aria-invalid={Boolean(fieldState.error)}
                          className="flex-wrap"
                        >
                          {ALL_WEEKDAYS.map((weekday) => (
                            <ToggleGroupItem
                              key={weekday}
                              value={weekday}
                              aria-label={t(WEEKDAY_LABELS[weekday].long)}
                            >
                              {t(WEEKDAY_LABELS[weekday].short)}
                            </ToggleGroupItem>
                          ))}
                        </ToggleGroup>
                        <div className="flex flex-wrap gap-1">
                          {weekdayPresets.map(({ label, days }) => (
                            <Button
                              key={label}
                              type="button"
                              variant="ghost"
                              size="xs"
                              onClick={() => field.onChange([...days])}
                            >
                              {t(label)}
                            </Button>
                          ))}
                        </div>
                        {fieldState.error ? (
                          <FieldError>{t(fieldState.error.message ?? "")}</FieldError>
                        ) : null}
                      </FieldSet>
                    )}
                  />
                  <FieldDescription>
                    {t("This multiplier applies to the entire base cost.")}
                  </FieldDescription>
                </CardContent>
              </Card>
            );
          })
        )}
      </CardContent>
    </Card>
  );
}
