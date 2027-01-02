import { get, useFormState, useWatch, type Control } from "react-hook-form";
import { useI18n } from "@/app/i18n";
import { settingsLabels } from "./settings-labels";
import type { SystemSettingsValues } from "./system-settings-schema";

export function SettingsChanges({ control }: { control: Control<SystemSettingsValues> }) {
  const { t } = useI18n();
  const values = useWatch({ control });
  const { defaultValues: original } = useFormState({ control });
  const changes = Object.entries(settingsLabels).flatMap(([field, label]) => {
    const before: unknown = get(original, field),
      after: unknown = get(values, field);
    return JSON.stringify(before) === JSON.stringify(after) ? [] : [{ label, before, after }];
  });
  if (!changes.length) return null;
  const display = (value: unknown) =>
    typeof value === "boolean" ? t(value ? "Yes" : "No") : String(value);
  return (
    <aside
      aria-label={t("Pending settings changes")}
      className="min-w-0 border-t bg-muted/25 px-3 py-3 xl:border-t-0 xl:border-l"
    >
      <h2 className="text-sm font-semibold">{t("Pending settings changes")}</h2>
      <ul className="mt-2 grid divide-y text-xs">
        {changes.map(({ label, before, after }) => (
          <li key={label} className="grid gap-1 py-2">
            <span>{t(label)}</span>
            {["number", "boolean"].includes(typeof before) && typeof after === typeof before ? (
              <span>
                <del className="text-muted-foreground">{display(before)}</del> →{" "}
                <strong>
                  {typeof after === "number" && !Number.isFinite(after) ? "—" : display(after)}
                </strong>
              </span>
            ) : (
              <span className="text-muted-foreground">{t("Modified")}</span>
            )}
          </li>
        ))}
      </ul>
      <p className="mt-2 text-xs text-muted-foreground">
        {t("Changes apply to new requests once published.")}
      </p>
    </aside>
  );
}
