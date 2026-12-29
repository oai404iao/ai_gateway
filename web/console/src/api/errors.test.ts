import { describe, expect, it } from "vitest";
import { ApiError, readApiError } from "@/api/errors";

describe("ApiError", () => {
  it("treats both 409 and 412 as conflicts", () => {
    expect(new ApiError(409, "conflict").isConflict).toBe(true);
    expect(new ApiError(412, "precondition_failed").isConflict).toBe(true);
    expect(new ApiError(422, "validation_error").isConflict).toBe(false);
  });

  it("preserves optional fieldErrors and details while remaining backwards compatible", () => {
    const basic = new ApiError(400, "bad_request", "Bad request");
    expect(basic.fieldErrors).toBeUndefined();
    expect(basic.details).toBeUndefined();

    const rich = new ApiError(422, "validation_error", "Invalid input", {
      fieldErrors: { name: "required" },
      details: { retryable: false },
    });
    expect(rich.fieldErrors).toEqual({ name: "required" });
    expect(rich.details).toEqual({ retryable: false });
  });
});

describe("readApiError", () => {
  it("parses error code, field_errors, and details from JSON responses", async () => {
    const response = new Response(
      JSON.stringify({
        error: "validation_failed",
        field_errors: { email: "invalid format", ignored: 123 },
        details: { resource: "user", conflicts: ["email"] },
      }),
      { status: 422, headers: { "Content-Type": "application/json" } },
    );

    const err = await readApiError(response);
    expect(err.status).toBe(422);
    expect(err.code).toBe("validation_failed");
    expect(err.fieldErrors).toEqual({ email: "invalid format" });
    expect(err.details).toEqual({ resource: "user", conflicts: ["email"] });
  });

  it("falls back cleanly for non-JSON error responses", async () => {
    const response = new Response("upstream timeout", {
      status: 504,
      statusText: "Gateway Timeout",
    });

    const err = await readApiError(response);
    expect(err.status).toBe(504);
    expect(err.code).toBe("Gateway Timeout");
    expect(err.fieldErrors).toBeUndefined();
    expect(err.details).toBeUndefined();
  });
});
it.each([
  ["unknown", "Commit outcome unknown"],
  ["pending", "Committed but not applied"],
  ["not_committed", "Not committed"],
])("explains configuration outcome %s", async (outcome, text) => {
  const response = Response.json(
    { error: "operation failed" },
    { status: 503, headers: { "X-Configuration-Outcome": outcome } },
  );
  expect((await readApiError(response)).message).toContain(text);
});
