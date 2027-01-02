import { z } from "zod";
import { isFutureDateTimeLocal } from "@/lib/dates";

const keySchema = z
  .object({
    name: z.string().min(1, "Name is required.").max(100),
    expires_at: z.string().optional(),
    allowed_group_ids: z.array(z.string()),
    allowed_channel_ids: z.array(z.string()),
    requests_per_minute: z.number().int().positive().nullable(),
    max_concurrent_requests: z.number().int().positive().nullable(),
    quota_limit_amount: z
      .string()
      .regex(/^\d+(?:\.\d+)?$/, "Enter a non-negative amount.")
      .nullable(),
  })
  .refine(
    ({ allowed_group_ids, allowed_channel_ids }) =>
      allowed_group_ids.length > 0 || allowed_channel_ids.length > 0,
    {
      path: ["allowed_group_ids"],
      message: "Pick at least one channel group or channel.",
    },
  );

export const createSchema = keySchema.safeExtend({
  expires_at: keySchema.shape.expires_at.refine(
    isFutureDateTimeLocal,
    "Expiry must be a valid future date and time.",
  ),
});
export const editSchema = keySchema.safeExtend({ status: z.enum(["active", "disabled"]) });
export type CreateValues = z.infer<typeof createSchema>;
export type EditValues = z.infer<typeof editSchema>;

export const emptyKeyValues: CreateValues = {
  name: "",
  expires_at: "",
  allowed_group_ids: [],
  allowed_channel_ids: [],
  requests_per_minute: null,
  max_concurrent_requests: null,
  quota_limit_amount: null,
};
