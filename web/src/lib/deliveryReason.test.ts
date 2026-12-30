import { describe, expect, it } from "vitest";

import { formatDeliverySkipReason } from "./deliveryReason";

describe("formatDeliverySkipReason", () => {
  it("maps base skip reason codes", () => {
    expect(formatDeliverySkipReason("not_triggered")).toBe("未命中触发条件");
    expect(formatDeliverySkipReason("workflow_handled")).toBe("workflow 已处理，无需模型");
    expect(formatDeliverySkipReason("")).toBe("-");
  });

  it("explains workflow skip details", () => {
    expect(formatDeliverySkipReason("workflow_handled: no designated reviewers")).toContain("未指定评审人");
    expect(formatDeliverySkipReason("workflow_handled: checks not successful: failure")).toContain("检查未通过（failure）");
    expect(formatDeliverySkipReason("workflow_handled: waiting confirmation from alice")).toContain("alice");
    expect(formatDeliverySkipReason("workflow_handled: custom detail")).toContain("custom detail");
  });
});
