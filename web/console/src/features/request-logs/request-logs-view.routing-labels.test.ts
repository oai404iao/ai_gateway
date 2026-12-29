import { describe, expect, it } from "vitest";
import { translateFor } from "@/app/i18n";
import { exclusion, routingLabel, routingStop, stopReason } from "./routing-labels";

describe("RequestLogsView", () => {
  it("distinguishes routing stops, retry stops and request-only channel restrictions", () => {
    const blocked = routingLabel(routingStop, "client_not_allowed");
    const failed = routingLabel(stopReason, "session_routing_unavailable");
    const restricted = routingLabel(exclusion, "session_locked");
    expect([blocked, failed, restricted]).toEqual([
      "Client not allowed",
      "Session routing unavailable",
      "This request requires another channel",
    ]);
    expect([blocked, failed, restricted].map((key) => translateFor("zh-CN", key))).toEqual([
      "渠道不允许此客户端",
      "会话路由不可用",
      "本次请求必须使用其他渠道",
    ]);
    expect(routingLabel(routingStop, "constructor")).toBe("Unknown");
    expect(routingLabel(stopReason, "unrecognized_reason")).toBe("Unknown");
  });
});
