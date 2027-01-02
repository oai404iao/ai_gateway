import { Field, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";

interface LocalDateTimeInputProps {
  id: string;
  label: string;
  value: string;
  onValueChange: (value: string) => void;
  className?: string;
  required?: boolean;
}

export function LocalDateTimeInput({
  id,
  label,
  value,
  onValueChange,
  className,
  required = false,
}: LocalDateTimeInputProps) {
  const [date, time = ""] = value.split("T");
  return (
    <Field className={className}>
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <div className="flex flex-wrap gap-2 tabular-nums">
        <Input
          id={id}
          type="date"
          className="flex-[2_1_9rem]"
          required={required || !!time}
          value={date}
          onChange={(event) => {
            const next = event.target.value;
            onValueChange(next ? `${next}T${time || "00:00:00"}` : "");
          }}
        />
        <Input
          type="text"
          aria-label={`${label} (HH:mm:ss)`}
          className="flex-[1_1_6.5rem]"
          placeholder="HH:mm:ss"
          pattern="([01][0-9]|2[0-3]):[0-5][0-9](:[0-5][0-9])?"
          required={required || !!date}
          value={time}
          onChange={(event) => {
            const next = event.target.value;
            onValueChange(date || next ? `${date}T${next}` : "");
          }}
        />
      </div>
    </Field>
  );
}
