import type { ModelSyncSource } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { MODEL_SYNC_SOURCES } from "@/lib/billing-mode";

export function CatalogSource({
  value,
  disabled,
  onChange,
}: {
  value: ModelSyncSource;
  disabled: boolean;
  onChange: (source: ModelSyncSource) => void;
}) {
  const { t } = useI18n();
  return (
    <ToggleGroup
      aria-label={t("Catalog source")}
      variant="outline"
      size="sm"
      className="flex-wrap"
      value={[value]}
      disabled={disabled}
      onValueChange={([id]) => {
        const source = MODEL_SYNC_SOURCES.find((option) => option.id === id);
        if (source) onChange(source.id);
      }}
    >
      {MODEL_SYNC_SOURCES.map((option) => (
        <ToggleGroupItem key={option.id} value={option.id}>
          {option.label}
        </ToggleGroupItem>
      ))}
    </ToggleGroup>
  );
}
