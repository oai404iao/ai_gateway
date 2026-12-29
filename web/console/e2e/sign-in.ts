import { expect, type Page } from "@playwright/test";

export async function signIn(
  page: Page,
  { email = "admin@example.com", password = "correct-horse-battery-staple" } = {},
) {
  await page.goto("/login");
  const emailInput = page.getByLabel(/email/i);
  await expect(emailInput).toBeVisible();
  await emailInput.fill(email);
  await page.getByLabel(/^password$/i).fill(password);
  await page.getByRole("button", { name: /sign in/i }).click();
}
