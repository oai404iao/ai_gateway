import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { I18nProvider } from "@/app/i18n-provider";
import {
  RoutingTargetFields,
  type RoutingTargetChannel,
  type RoutingTargetGroup,
} from "@/components/shared/routing-target-fields";

const GROUPS: RoutingTargetGroup[] = [
  {
    id: "chat-later",
    name: "chat-later",
    enabled: true,
  },
  {
    id: "images-disabled",
    name: "images-disabled",
    enabled: false,
  },
  {
    id: "responses",
    name: "responses",
    enabled: true,
  },
  {
    id: "chat-first",
    name: "chat-first",
    enabled: true,
  },
];

const CHANNELS: RoutingTargetChannel[] = [
  {
    id: "channel-enabled",
    channel_group_id: "chat-first",
    channel_group_name: "chat-first",
    channel_group_enabled: true,
    name: "channel-enabled",
    enabled: true,
    auto_disabled: false,
  },
  {
    id: "channel-disabled",
    channel_group_id: "hidden-disabled-group",
    channel_group_name: "hidden-disabled-group",
    channel_group_enabled: false,
    name: "channel-disabled",
    enabled: true,
    auto_disabled: false,
  },
];

function Harness() {
  const [groupIds, setGroupIds] = useState<string[]>([]);
  const [channelIds, setChannelIds] = useState<string[]>([]);
  return (
    <RoutingTargetFields
      groups={GROUPS}
      channels={CHANNELS}
      selectedGroupIds={groupIds}
      selectedChannelIds={channelIds}
      onChange={(nextGroupIds, nextChannelIds) => {
        setGroupIds(nextGroupIds);
        setChannelIds(nextChannelIds);
      }}
    />
  );
}

function DegradedRoutingHarness() {
  const [groupIds, setGroupIds] = useState<string[]>([]);
  const [channelIds, setChannelIds] = useState<string[]>([]);
  return (
    <RoutingTargetFields
      groups={GROUPS.map((group) =>
        group.id === "images-disabled" ? { ...group, model_capable: false } : group,
      )}
      channels={CHANNELS.map((channel) =>
        channel.id === "channel-disabled" ? { ...channel, model_capable: false } : channel,
      )}
      selectedGroupIds={groupIds}
      selectedChannelIds={channelIds}
      allowUnavailableSelection
      onChange={(nextGroupIds, nextChannelIds) => {
        setGroupIds(nextGroupIds);
        setChannelIds(nextChannelIds);
      }}
    />
  );
}

describe("RoutingTargetFields", () => {
  it("selects logical targets without format labels or per-format IDs", async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    render(
      <I18nProvider>
        <RoutingTargetFields
          groups={[
            {
              id: "mixed-group",
              name: "Mixed group",
              enabled: true,
            },
          ]}
          channels={[
            {
              id: "logical",
              name: "Logical channel",
              channel_group_id: "mixed-group",
              channel_group_name: "Mixed group",
              channel_group_enabled: true,
              enabled: true,
              auto_disabled: false,
            },
          ]}
          selectedGroupIds={[]}
          selectedChannelIds={[]}
          onChange={onChange}
        />
      </I18nProvider>,
    );
    expect(screen.queryByText(/Responses|Images|Chat Completions/)).not.toBeInTheDocument();
    const group = screen.getAllByRole("checkbox", { name: "Mixed group" });
    expect(group).toHaveLength(1);
    await user.click(group[0]!);
    expect(onChange).toHaveBeenLastCalledWith(["mixed-group"], []);
    await user.click(screen.getByRole("button", { name: /Show individual channels/ }));
    const channel = screen.getAllByRole("checkbox", { name: "Logical channel (Mixed group)" });
    expect(channel).toHaveLength(1);
    await user.click(channel[0]!);
    expect(onChange).toHaveBeenLastCalledWith([], ["logical"]);
  });

  it("groups and sorts targets, hides disabled targets, and keeps channels advanced", async () => {
    const user = userEvent.setup();
    render(
      <I18nProvider>
        <Harness />
      </I18nProvider>,
    );

    const groupCheckboxes = screen
      .getAllByRole("checkbox")
      .filter((checkbox) => checkbox.getAttribute("aria-label"));
    expect(groupCheckboxes.map((checkbox) => checkbox.getAttribute("aria-label"))).toEqual([
      "chat-first",
      "chat-later",
      "responses",
    ]);
    expect(screen.queryByText("Priority")).not.toBeInTheDocument();
    expect(screen.queryByRole("checkbox", { name: "images-disabled" })).not.toBeInTheDocument();
    expect(
      screen.queryByRole("checkbox", {
        name: "channel-enabled (chat-first)",
      }),
    ).not.toBeInTheDocument();

    await user.click(screen.getByText("chat-first"));
    expect(screen.getByText("1 groups selected")).toBeInTheDocument();
    await user.click(screen.getByText("chat-first"));

    await user.click(screen.getByRole("button", { name: "Show individual channels (1)" }));
    expect(
      screen.getByRole("checkbox", {
        name: "channel-enabled (chat-first)",
      }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("checkbox", {
        name: "channel-disabled (hidden-disabled-group)",
      }),
    ).not.toBeInTheDocument();

    await user.click(screen.getByRole("checkbox", { name: "Show disabled targets (2)" }));
    expect(screen.getByRole("checkbox", { name: "images-disabled" })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    expect(
      screen.getByRole("checkbox", {
        name: "channel-disabled (hidden-disabled-group)",
      }),
    ).toHaveAttribute("aria-disabled", "true");
  });

  it("keeps group and direct channel selections independent", async () => {
    const user = userEvent.setup();
    render(
      <I18nProvider>
        <Harness />
      </I18nProvider>,
    );
    await user.click(screen.getByRole("button", { name: /Show individual channels/ }));
    const channel = screen.getByRole("checkbox", { name: "channel-enabled (chat-first)" });
    const group = screen.getByRole("checkbox", { name: "chat-first" });
    await user.click(channel);
    await user.click(group);
    expect(channel).toBeChecked();
    await user.click(channel);
    expect(group).toBeChecked();
    expect(channel).not.toBeChecked();
    await user.click(channel);
    await user.click(group);
    expect(channel).toBeChecked();
    expect(group).not.toBeChecked();
  });

  it("allows administrators to select unavailable or model-incompatible targets", async () => {
    const user = userEvent.setup();
    render(
      <I18nProvider>
        <DegradedRoutingHarness />
      </I18nProvider>,
    );

    await user.click(screen.getByRole("checkbox", { name: "Show disabled targets (2)" }));
    const disabledGroup = screen.getByRole("checkbox", {
      name: "images-disabled",
    });
    expect(disabledGroup).not.toBeDisabled();
    await user.click(disabledGroup);
    expect(screen.getByText("1 groups selected")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Show individual channels (2)" }));
    const disabledChannel = screen.getByRole("checkbox", {
      name: "channel-disabled (hidden-disabled-group)",
    });
    expect(disabledChannel).not.toBeDisabled();
    expect(screen.getAllByText("Model unavailable")).toHaveLength(2);
  });
});
