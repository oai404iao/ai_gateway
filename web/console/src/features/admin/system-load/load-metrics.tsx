import { useI18n } from "@/app/i18n";
import { formatPercentValue } from "@/lib/formatters";
import {
  Card,
  CardHeader,
  CardContent,
  CardAction,
  CardDescription,
  CardTitle,
} from "@/components/ui/card";
import { Badge } from "@/components/ui/badge";
import { Progress } from "@/components/ui/progress";

function pressureStatus(value: number | null): {
  label: string;
  variant: React.ComponentProps<typeof Badge>["variant"];
} {
  if (value === null) return { label: "Unavailable", variant: "secondary" };
  if (value >= 90) return { label: "Critical", variant: "destructive" };
  if (value >= 70) return { label: "Elevated", variant: "warning" };
  return { label: "Normal", variant: "success" };
}

export function MetricCard({
  title,
  value,
  description,
  percent,
}: {
  title: string;
  value?: string;
  description: string;
  percent: number | null;
}) {
  const { t } = useI18n();
  const status = pressureStatus(percent);
  return (
    <Card size="sm">
      <CardHeader>
        <CardDescription>{title}</CardDescription>
        {percent !== null && (
          <CardAction>
            <Badge variant={status.variant}>{t(status.label)}</Badge>
          </CardAction>
        )}
      </CardHeader>
      <CardContent className="flex flex-col gap-2">
        <CardTitle className="text-2xl tabular-nums">
          {value ?? (percent === null ? t("Usage unavailable") : formatPercentValue(percent))}
        </CardTitle>
        {percent !== null ? (
          <Progress aria-label={title} value={Math.min(100, Math.max(0, percent))} />
        ) : null}
        <CardDescription className="text-xs">{description}</CardDescription>
      </CardContent>
    </Card>
  );
}

export function UtilizationRow({
  label,
  description,
  percent,
  value,
  children,
}: {
  label: string;
  description: string;
  percent: number | null;
  value?: string;
  children?: React.ReactNode;
}) {
  const { t } = useI18n();
  const status = pressureStatus(percent);
  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-col gap-1">
          <span className="font-medium">{label}</span>
          <span className="text-xs text-muted-foreground">{description}</span>
        </div>
        <div className="flex items-center gap-2">
          {value && <span className="text-sm tabular-nums">{value}</span>}
          <Badge variant={status.variant}>{t(status.label)}</Badge>
        </div>
      </div>
      {percent !== null && <Progress aria-label={label} value={percent} />}
      {children}
    </div>
  );
}

export function MetricRow({
  label,
  value,
  description,
}: {
  label: string;
  value: React.ReactNode;
  description?: string;
}) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-3">
      <div className="flex min-w-0 grow basis-36 flex-col gap-1">
        <span className="font-medium">{label}</span>
        {description && <span className="text-xs text-muted-foreground">{description}</span>}
      </div>
      <span className="text-sm font-medium tabular-nums">{value}</span>
    </div>
  );
}
