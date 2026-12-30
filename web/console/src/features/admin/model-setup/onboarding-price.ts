import type { AdvancedBilling, ControlPlaneModel, ModelOnboardingInput } from "@/api/types";
import type { BaseRates } from "@/features/admin/models/model-pricing-schema";

export type Quote = BaseRates & { advanced_billing?: AdvancedBilling };
export type PricedSelection = {
  name: string;
  source?: string;
  quote: Quote;
  model: ModelOnboardingInput["model"];
};
export const existingSelection = (model: ControlPlaneModel): PricedSelection => ({
  name: model.source_model_id,
  quote: model,
  model: { existing: { id: model.id, updated_at: model.updated_at } },
});
